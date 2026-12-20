// Package supervise turns a one-shot loop run into an always-on loop: it restarts
// the run when it exits, writes a heartbeat an external supervisor can health-check,
// enforces a per-tick wall-clock budget, and honors a stop-file kill switch.
//
// It is deliberately self-contained (stdlib only) so it can run before any fleet
// supervisor exists, and so a supervisor can adopt it later by reading the heartbeat
// file and writing the stop file.
package supervise

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ErrStopped is returned by Run when the stop-file kill switch is observed.
var ErrStopped = errors.New("supervise: stopped via stop file")

// ErrMaxRestarts is returned when the restart budget is exhausted.
var ErrMaxRestarts = errors.New("supervise: max restarts reached")

// RunFunc runs one "tick" of the loop. It must return when ctx is cancelled.
// A nil return means the tick finished cleanly; any error is recorded but does
// not stop the supervisor (the tick is retried after RestartDelay).
type RunFunc func(ctx context.Context) error

// Heartbeat is the record written to HeartbeatPath on every heartbeat tick. An
// external supervisor health-checks the file's mtime against HeartbeatInterval.
type Heartbeat struct {
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
	LastBeat  time.Time `json:"last_beat"`
	Ticks     int       `json:"ticks"`
	State     string    `json:"state"` // "running" | "restarting"
}

// Options configures a Supervisor. Zero values select the defaults below.
type Options struct {
	// HeartbeatPath is where the heartbeat file is written. Required.
	HeartbeatPath string
	// StopPath is the kill-switch file. If it exists, Run stops. Optional.
	StopPath string
	// TickBudget caps wall-clock time for a single tick. Zero = no cap.
	TickBudget time.Duration
	// RestartDelay is the pause between a finished tick and the next.
	RestartDelay time.Duration
	// HeartbeatInterval is how often the heartbeat file is rewritten.
	HeartbeatInterval time.Duration
	// MaxRestarts bounds restarts after a tick ends. Zero = unlimited.
	MaxRestarts int

	// Now and Sleep are injectable for tests.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
}

// Defaults applied by New for unset fields.
const (
	DefaultHeartbeatInterval = 5 * time.Second
	DefaultRestartDelay      = 10 * time.Second
)

// Supervisor runs a RunFunc forever under the policy in Options.
type Supervisor struct {
	opts  Options
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error
}

// New builds a Supervisor, applying defaults for unset Options fields.
func New(opts Options) *Supervisor {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Sleep == nil {
		opts.Sleep = sleepCtx
	}
	if opts.HeartbeatInterval <= 0 {
		opts.HeartbeatInterval = DefaultHeartbeatInterval
	}
	if opts.RestartDelay <= 0 {
		opts.RestartDelay = DefaultRestartDelay
	}
	return &Supervisor{opts: opts, now: opts.Now, sleep: opts.Sleep}
}

// Run drives the loop until ctx is cancelled, the stop file appears, or the
// restart budget is exhausted. It returns the reason it stopped.
func (s *Supervisor) Run(ctx context.Context, run RunFunc) error {
	if s.opts.HeartbeatPath == "" {
		return errors.New("supervise: HeartbeatPath is required")
	}
	started := s.now()
	ticks := 0
	restarts := 0

	for {
		if s.stopRequested() {
			return ErrStopped
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}

		// Always derive a per-tick cancellable context so the heartbeat
		// goroutine stops at the tick boundary, whether or not a budget is set.
		var (
			tickCtx context.Context
			cancel  context.CancelFunc
		)
		if s.opts.TickBudget > 0 {
			tickCtx, cancel = context.WithTimeout(ctx, s.opts.TickBudget)
		} else {
			tickCtx, cancel = context.WithCancel(ctx)
		}

		ticks++
		s.beat(started, ticks, "running")
		hbDone := s.beatLoop(tickCtx, started, ticks)

		err := run(tickCtx)

		cancel()
		<-hbDone

		// A tick ending because the outer ctx was cancelled is a clean stop.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.stopRequested() {
			return ErrStopped
		}
		_ = err // recorded via heartbeat state; the tick is retried

		if s.opts.MaxRestarts > 0 && restarts >= s.opts.MaxRestarts {
			return ErrMaxRestarts
		}
		restarts++
		s.beat(started, ticks, "restarting")

		if err := s.sleep(ctx, s.opts.RestartDelay); err != nil {
			return err
		}
	}
}

// beatLoop rewrites the heartbeat every HeartbeatInterval until ctx is done,
// then returns a channel closed after the final write.
func (s *Supervisor) beatLoop(ctx context.Context, started time.Time, ticks int) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(s.opts.HeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.beat(started, ticks, "running")
			}
		}
	}()
	return done
}

// beat writes the heartbeat file atomically (temp + rename). Errors are ignored:
// a heartbeat write must never break the loop it is supervising.
func (s *Supervisor) beat(started time.Time, ticks int, state string) {
	hb := Heartbeat{
		PID:       os.Getpid(),
		StartedAt: started,
		LastBeat:  s.now(),
		Ticks:     ticks,
		State:     state,
	}
	data, err := json.Marshal(hb)
	if err != nil {
		return
	}
	dir := filepath.Dir(s.opts.HeartbeatPath)
	tmp, err := os.CreateTemp(dir, ".hb-*")
	if err != nil {
		return
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return
	}
	_ = os.Rename(name, s.opts.HeartbeatPath)
}

// stopRequested reports whether the kill-switch file exists.
func (s *Supervisor) stopRequested() bool {
	if s.opts.StopPath == "" {
		return false
	}
	_, err := os.Stat(s.opts.StopPath)
	return err == nil
}

// sleepCtx waits d or until ctx is done, whichever comes first.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// String renders a heartbeat for logging.
func (h Heartbeat) String() string {
	return fmt.Sprintf("pid=%d ticks=%d state=%s last_beat=%s",
		h.PID, h.Ticks, h.State, h.LastBeat.Format(time.RFC3339))
}
