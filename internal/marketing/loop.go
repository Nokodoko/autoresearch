package marketing

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/n0ko/autoresearch/internal/dedupe"
	"github.com/n0ko/autoresearch/internal/guardrails"
	"github.com/n0ko/autoresearch/internal/host"
	"github.com/n0ko/autoresearch/internal/ob1"
)

// DraftRequest is the context handed to a DraftGenerator for one tick.
type DraftRequest struct {
	Channel      string
	PriorHistory string // formatted OpenBrain history (empty if disabled)
	Iteration    int
}

// DraftContent is what a DraftGenerator returns: the copy to store as a draft.
type DraftContent struct {
	Channel string
	Title   string
	Body    string
}

// DraftGenerator produces draft copy. In production this is backed by an LLM;
// tests use a fake. It has no access to any channel — it can only return text.
type DraftGenerator interface {
	Generate(ctx context.Context, req DraftRequest) (*DraftContent, error)
}

// Engine runs the marketing loop: generate a draft, dedupe it, store it for
// human review, and record the outcome to OpenBrain. It never transmits anything.
type Engine struct {
	gen     DraftGenerator
	store   *DraftStore
	guard   *guardrails.Guard
	ob1     *ob1.Client // nil if OpenBrain integration disabled
	channel string
	hostID  string
	idx     *dedupe.Index
	events  chan Event
}

// Event is a loop event for observability.
type Event struct {
	Type      string // "draft", "skip", "done", "error"
	Iteration int
	Channel   string
	Title     string
	Error     string
}

// NewEngine builds a marketing-loop engine. ob1Client may be nil.
func NewEngine(gen DraftGenerator, store *DraftStore, guard *guardrails.Guard, ob1Client *ob1.Client, channel string) *Engine {
	hid := host.Detect().ID
	return &Engine{
		gen:     gen,
		store:   store,
		guard:   guard,
		ob1:     ob1Client,
		channel: channel,
		hostID:  hid,
		idx:     dedupe.NewIndexForHost(hid),
		events:  make(chan Event, 100),
	}
}

// Events returns the event channel for observability.
func (e *Engine) Events() chan Event { return e.events }

// Run drives the loop until the guard halts it or ctx is cancelled. Each tick
// produces at most one draft. Returns the last fatal error, if any.
func (e *Engine) Run(ctx context.Context) error {
	// Seed dedupe from already-stored drafts so a resumed run does not re-draft
	// copy that is already sitting in the review queue.
	if prior, err := e.store.ReadAll(); err == nil {
		for _, d := range prior {
			fp := d.Fingerprint
			if fp == "" {
				fp = FingerprintContent(d.Channel, d.Title, d.Body)
			}
			// Stored drafts are not measured outcomes; they are recorded as
			// "pending" so identical copy is skipped on a later tick.
			e.idx.Mark(fp, "pending")
		}
	}

	for {
		if err := e.guard.ShouldContinue(); err != nil {
			log.Printf("marketing: halting: %s", err)
			e.send(Event{Type: "done"})
			return nil
		}
		if ctx.Err() != nil {
			e.send(Event{Type: "done"})
			return ctx.Err()
		}

		iter := e.guard.Iteration()
		if err := e.tick(ctx, iter); err != nil {
			log.Printf("marketing: iteration %d error: %v", iter, err)
			e.guard.RecordFailure()
			e.send(Event{Type: "error", Iteration: iter, Error: err.Error()})
			continue
		}
	}
}

// tick runs one draft cycle.
func (e *Engine) tick(ctx context.Context, iter int) error {
	history := e.readHistory(ctx)

	content, err := e.gen.Generate(ctx, DraftRequest{
		Channel:      e.channel,
		PriorHistory: history,
		Iteration:    iter,
	})
	if err != nil {
		return fmt.Errorf("generating draft: %w", err)
	}

	channel := content.Channel
	if channel == "" {
		channel = e.channel
	}

	fp := FingerprintContent(channel, content.Title, content.Body)
	if e.idx.Seen(fp) {
		e.guard.RecordSkip()
		log.Printf("marketing: iteration %d SKIP (dedupe): copy %s already drafted", iter, fp[:12])
		e.send(Event{Type: "skip", Iteration: iter, Channel: channel})
		return nil
	}

	d := Draft{
		Timestamp:   time.Now().UTC(),
		Channel:     channel,
		Title:       content.Title,
		Body:        content.Body,
		Iteration:   iter,
		Fingerprint: fp,
		Host:        e.hostID,
	}
	// Append forces StatusPendingReview — the loop cannot self-approve.
	if err := e.store.Append(d); err != nil {
		return fmt.Errorf("storing draft: %w", err)
	}
	e.idx.Mark(fp, "pending")
	e.recordToOB1(ctx, d)
	e.guard.RecordSuccess()

	e.send(Event{Type: "draft", Iteration: iter, Channel: channel, Title: content.Title})
	return nil
}

func (e *Engine) send(ev Event) {
	select {
	case e.events <- ev:
	default:
	}
}

// readHistory returns prior marketing outcomes from OpenBrain (best-effort).
func (e *Engine) readHistory(ctx context.Context) string {
	if e.ob1 == nil {
		return ""
	}
	entries, err := e.ob1.ReadExperimentHistory(ctx, 20)
	if err != nil {
		log.Printf("marketing: ob1 read failed (continuing without history): %v", err)
		return ""
	}
	var out string
	for _, en := range entries {
		out += fmt.Sprintf("- iter %d %s: %s\n", en.Iteration, en.Status, en.Description)
	}
	return out
}

// recordToOB1 writes a draft outcome to OpenBrain (best-effort).
func (e *Engine) recordToOB1(ctx context.Context, d Draft) {
	if e.ob1 == nil {
		return
	}
	entry := ob1.ExperimentEntry{
		Iteration:   d.Iteration,
		MetricName:  "marketing_draft",
		MetricValue: 0,
		BestMetric:  0,
		Status:      string(d.Status),
		Description: fmt.Sprintf("%s: %s", d.Channel, d.Title),
		Timestamp:   d.Timestamp,
	}
	if err := e.ob1.WriteExperimentResult(ctx, entry); err != nil {
		log.Printf("marketing: ob1 write failed: %v", err)
	}
}
