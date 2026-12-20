package marketing

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/n0ko/autoresearch/internal/config"
	"github.com/n0ko/autoresearch/internal/guardrails"
)

// TestDraftStoreHasNoOutwardMethod is the package's central safety test. The
// marketing loop must never be able to transmit content to an outward channel.
// It asserts that DraftStore exposes no method whose name suggests publishing,
// sending, posting, or transmitting. If someone adds such a method, this fails.
func TestDraftStoreHasNoOutwardMethod(t *testing.T) {
	forbidden := []string{"publish", "send", "post", "transmit", "broadcast", "push", "deliver", "tweet", "upload"}
	typ := reflect.TypeOf(&DraftStore{})
	for i := 0; i < typ.NumMethod(); i++ {
		name := strings.ToLower(typ.Method(i).Name)
		for _, bad := range forbidden {
			if strings.Contains(name, bad) {
				t.Errorf("DraftStore has outward-sounding method %q (contains %q): the marketing loop must only produce drafts", typ.Method(i).Name, bad)
			}
		}
	}
}

// TestAppendForcesPendingReview proves the loop cannot self-approve its output.
func TestAppendForcesPendingReview(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drafts.jsonl")
	store := NewDraftStore(path)

	// Even a caller that tries to mark its own draft approved is overridden.
	err := store.Append(Draft{Channel: "blog", Title: "Hi", Body: "There", Status: StatusApproved})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}

	got, err := store.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 draft, got %d", len(got))
	}
	if got[0].Status != StatusPendingReview {
		t.Errorf("Append must force pending_review, got %q", got[0].Status)
	}
}

// TestSetStatusOnlyAcceptsReviewDecisions proves SetStatus cannot be used to
// smuggle a draft back into pending or to any non-review state.
func TestSetStatusOnlyAcceptsReviewDecisions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drafts.jsonl")
	store := NewDraftStore(path)
	if err := store.Append(Draft{Channel: "blog", Title: "A", Body: "B"}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	drafts, _ := store.ReadAll()
	id := drafts[0].ID

	if err := store.SetStatus(id, StatusPendingReview); err == nil {
		t.Error("SetStatus must reject pending_review (only approved/rejected allowed)")
	}
	if err := store.SetStatus(id, StatusApproved); err != nil {
		t.Errorf("SetStatus approved: %v", err)
	}

	drafts, _ = store.ReadAll()
	if drafts[0].Status != StatusApproved {
		t.Errorf("want approved, got %q", drafts[0].Status)
	}
}

// TestFingerprintStableAndDistinct checks the content hash is deterministic and
// distinguishes different copy.
func TestFingerprintStableAndDistinct(t *testing.T) {
	a := FingerprintContent("blog", "T", "B")
	b := FingerprintContent("blog", "T", "B")
	if a != b {
		t.Errorf("fingerprint not stable: %s != %s", a, b)
	}
	c := FingerprintContent("blog", "T", "different")
	if a == c {
		t.Error("different body must yield different fingerprint")
	}
}

// fakeGen is a DraftGenerator that returns a scripted sequence of drafts, then
// repeats the last one (to exercise dedupe).
type fakeGen struct {
	out []DraftContent
	n   int
}

func (f *fakeGen) Generate(_ context.Context, _ DraftRequest) (*DraftContent, error) {
	if f.n >= len(f.out) {
		return &f.out[len(f.out)-1], nil
	}
	c := f.out[f.n]
	f.n++
	return &c, nil
}

// errGen always fails, to exercise the failure path.
type errGen struct{}

func (errGen) Generate(_ context.Context, _ DraftRequest) (*DraftContent, error) {
	return nil, errors.New("boom")
}

// TestEngineStoresDraftsAndDedupes runs the loop with a generator that produces
// two distinct drafts then repeats them; the loop must store two drafts and skip
// the repeats, and every stored draft must be pending_review.
func TestEngineStoresDraftsAndDedupes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drafts.jsonl")
	store := NewDraftStore(path)
	cfg := &config.Config{Iterations: 6, MaxConsecutiveFailures: 100, MaxTotalCrashes: 100}
	guard := guardrails.New(cfg)

	gen := &fakeGen{out: []DraftContent{
		{Channel: "blog", Title: "One", Body: "first"},
		{Channel: "blog", Title: "Two", Body: "second"},
	}}

	eng := NewEngine(gen, store, guard, nil, "blog")
	// Drain events so the buffered channel never blocks.
	go func() {
		for range eng.Events() {
		}
	}()

	if err := eng.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	drafts, err := store.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(drafts) != 2 {
		t.Fatalf("want 2 stored drafts (dedupe must drop repeats), got %d", len(drafts))
	}
	for _, d := range drafts {
		if d.Status != StatusPendingReview {
			t.Errorf("stored draft must be pending_review, got %q", d.Status)
		}
	}
}

// TestEngineFailurePathDoesNotStore proves a generator error stores no draft and
// is counted as a failure (so the guard can halt a persistently failing loop).
func TestEngineFailurePathDoesNotStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drafts.jsonl")
	store := NewDraftStore(path)
	cfg := &config.Config{Iterations: 3, MaxConsecutiveFailures: 5, MaxTotalCrashes: 5}
	guard := guardrails.New(cfg)

	eng := NewEngine(errGen{}, store, guard, nil, "blog")
	go func() {
		for range eng.Events() {
		}
	}()

	if err := eng.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	drafts, _ := store.ReadAll()
	if len(drafts) != 0 {
		t.Errorf("failed generation must store no draft, got %d", len(drafts))
	}
	if guard.Stats().TotalCrashes == 0 {
		t.Error("failed generation must count as a crash/failure")
	}
}
