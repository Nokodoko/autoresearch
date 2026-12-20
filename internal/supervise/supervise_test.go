package supervise

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// noSleep makes RestartDelay effectively instant so tests don't wait.
func noSleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

func newTestOpts(t *testing.T) Options {
	t.Helper()
	dir := t.TempDir()
	return Options{
		HeartbeatPath:     filepath.Join(dir, "hb.json"),
		StopPath:          filepath.Join(dir, "STOP"),
		RestartDelay:      time.Millisecond,
		HeartbeatInterval: time.Millisecond,
		Sleep:             noSleep,
	}
}

func readHB(t *testing.T, path string) Heartbeat {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read heartbeat: %v", err)
	}
	var hb Heartbeat
	if err := json.Unmarshal(b, &hb); err != nil {
		t.Fatalf("unmarshal heartbeat: %v", err)
	}
	return hb
}

// A tick that returns nil is restarted; the supervisor keeps running until ctx
// is cancelled. We cancel after N ticks via the run func itself.
func TestRestartsOnCleanExit(t *testing.T) {
	opts := newTestOpts(t)
	var ticks atomic.Int32
	s := New(opts)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	run := func(ctx context.Context) error {
		if ticks.Add(1) >= 3 {
			cancel()
		}
		return nil
	}

	err := s.Run(ctx, run)
	if err != context.Canceled {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if got := ticks.Load(); got < 3 {
		t.Fatalf("want >=3 ticks, got %d", got)
	}
}

// A tick that returns an error is retried, not fatal.
func TestRetriesOnError(t *testing.T) {
	opts := newTestOpts(t)
	var ticks atomic.Int32
	s := New(opts)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	run := func(ctx context.Context) error {
		ticks.Add(1)
		cancel()
		return os.ErrPermission // any error
	}

	err := s.Run(ctx, run)
	if err != context.Canceled {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if ticks.Load() != 1 {
		t.Fatalf("want 1 tick, got %d", ticks.Load())
	}
}

// The stop file halts the supervisor with ErrStopped.
func TestKillSwitch(t *testing.T) {
	opts := newTestOpts(t)
	s := New(opts)

	if err := os.WriteFile(opts.StopPath, []byte("stop"), 0o644); err != nil {
		t.Fatal(err)
	}

	var ticks atomic.Int32
	run := func(ctx context.Context) error {
		ticks.Add(1)
		return nil
	}

	err := s.Run(context.Background(), run)
	if err != ErrStopped {
		t.Fatalf("want ErrStopped, got %v", err)
	}
	if ticks.Load() != 0 {
		t.Fatalf("stop file present: want 0 ticks, got %d", ticks.Load())
	}
}

// The stop file appearing mid-run halts after the current tick.
func TestKillSwitchMidRun(t *testing.T) {
	opts := newTestOpts(t)
	s := New(opts)

	var ticks atomic.Int32
	run := func(ctx context.Context) error {
		n := ticks.Add(1)
		if n == 2 {
			if err := os.WriteFile(opts.StopPath, []byte("stop"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return nil
	}

	err := s.Run(context.Background(), run)
	if err != ErrStopped {
		t.Fatalf("want ErrStopped, got %v", err)
	}
	if ticks.Load() != 2 {
		t.Fatalf("want 2 ticks before stop, got %d", ticks.Load())
	}
}

// MaxRestarts bounds the number of restarts after a tick ends.
func TestMaxRestarts(t *testing.T) {
	opts := newTestOpts(t)
	opts.MaxRestarts = 2
	s := New(opts)

	var ticks atomic.Int32
	run := func(ctx context.Context) error {
		ticks.Add(1)
		return nil
	}

	err := s.Run(context.Background(), run)
	if err != ErrMaxRestarts {
		t.Fatalf("want ErrMaxRestarts, got %v", err)
	}
	// ticks = 1 initial + 2 restarts = 3
	if ticks.Load() != 3 {
		t.Fatalf("want 3 ticks, got %d", ticks.Load())
	}
}

// TickBudget cancels a tick that overruns, then restarts.
func TestTickBudgetCancels(t *testing.T) {
	opts := newTestOpts(t)
	opts.TickBudget = 10 * time.Millisecond
	opts.MaxRestarts = 1
	s := New(opts)

	var sawCancel atomic.Bool
	run := func(ctx context.Context) error {
		<-ctx.Done() // block until budget cancels us
		sawCancel.Store(true)
		return ctx.Err()
	}

	err := s.Run(context.Background(), run)
	if err != ErrMaxRestarts {
		t.Fatalf("want ErrMaxRestarts, got %v", err)
	}
	if !sawCancel.Load() {
		t.Fatal("tick was never cancelled by budget")
	}
}

// The heartbeat file is written and reflects tick count.
func TestHeartbeatWritten(t *testing.T) {
	opts := newTestOpts(t)
	opts.MaxRestarts = 1
	s := New(opts)

	var ticks atomic.Int32
	run := func(ctx context.Context) error {
		ticks.Add(1)
		return nil
	}

	_ = s.Run(context.Background(), run)

	hb := readHB(t, opts.HeartbeatPath)
	if hb.PID != os.Getpid() {
		t.Fatalf("heartbeat pid=%d want %d", hb.PID, os.Getpid())
	}
	if hb.Ticks < 1 {
		t.Fatalf("heartbeat ticks=%d want >=1", hb.Ticks)
	}
	if hb.State != "restarting" && hb.State != "running" {
		t.Fatalf("unexpected state %q", hb.State)
	}
}

// Missing HeartbeatPath is a configuration error.
func TestRequiresHeartbeatPath(t *testing.T) {
	s := New(Options{})
	if err := s.Run(context.Background(), func(context.Context) error { return nil }); err == nil {
		t.Fatal("want error for missing HeartbeatPath")
	}
}
