package dedupe

import (
	"sync"
	"testing"

	"github.com/n0ko/autoresearch/internal/results"
)

func TestFingerprintStableAndDistinct(t *testing.T) {
	a := Fingerprint("hello")
	b := Fingerprint("hello")
	c := Fingerprint("hello ")
	if a != b {
		t.Fatal("same content must hash equal")
	}
	if a == c {
		t.Fatal("different content must hash differently")
	}
	if len(a) != 64 {
		t.Fatalf("want sha256 hex (64), got %d", len(a))
	}
}

func TestSkipNonImproving(t *testing.T) {
	fp := Fingerprint("bad config")
	idx := BuildIndex([]results.Result{
		{Fingerprint: fp, Status: "discard"},
	})
	if !idx.ShouldSkip(fp) {
		t.Fatal("a discarded fingerprint must be skipped")
	}
}

// R4: a crash or conflict is NOT evidence of inferior performance — a
// fingerprint whose only outcome was a crash must remain re-proposable.
func TestCrashAndConflictNotSkipped(t *testing.T) {
	for _, st := range []string{"crash", "conflict"} {
		fp := Fingerprint("x" + st)
		idx := BuildIndex([]results.Result{{Fingerprint: fp, Status: st}})
		if idx.ShouldSkip(fp) {
			t.Fatalf("status %q must NOT be skipped: an unmeasured outcome is not evidence", st)
		}
	}
}

// R4: a discard IS a measured outcome and must be skipped.
func TestDiscardIsSkipped(t *testing.T) {
	fp := Fingerprint("measured worse")
	idx := BuildIndex([]results.Result{{Fingerprint: fp, Status: "discard"}})
	if !idx.ShouldSkip(fp) {
		t.Fatal("a measured discard must be skipped")
	}
}

// R4: a keep fingerprint is never skipped.
func TestKeepNeverSkipped(t *testing.T) {
	fp := Fingerprint("kept content")
	idx := BuildIndex([]results.Result{{Fingerprint: fp, Status: "keep"}})
	if idx.ShouldSkip(fp) {
		t.Fatal("a keep fingerprint must never be skipped")
	}
}

// Soundness: a fingerprint that ever improved is NEVER skipped, even if the same
// content also appears as a discard elsewhere. This is the property that makes
// dedupe safe — it can never skip an improvement.
func TestNeverSkipImprover(t *testing.T) {
	fp := Fingerprint("good config")
	idx := BuildIndex([]results.Result{
		{Fingerprint: fp, Status: "discard"},
		{Fingerprint: fp, Status: "keep"}, // improved later
	})
	if idx.ShouldSkip(fp) {
		t.Fatal("an ever-improving fingerprint must never be skipped")
	}
}

// Results with no fingerprint (recorded before dedupe existed) are ignored, so
// enabling dedupe never skips anything it has no evidence about.
func TestEmptyFingerprintIgnored(t *testing.T) {
	idx := BuildIndex([]results.Result{
		{Fingerprint: "", Status: "discard"},
	})
	if idx.ShouldSkip("") {
		t.Fatal("empty fingerprint must never be skipped")
	}
	if idx.Seen("") {
		t.Fatal("empty fingerprint must not be marked seen")
	}
}

func TestMarkLive(t *testing.T) {
	idx := NewIndex()
	fp := Fingerprint("cfg")
	if idx.ShouldSkip(fp) {
		t.Fatal("unseen fingerprint must not skip")
	}
	idx.Mark(fp, "discard")
	if !idx.ShouldSkip(fp) {
		t.Fatal("after Mark(discard) it must skip")
	}
	// A later improvement overrides the non-improving mark.
	idx.Mark(fp, "keep")
	if idx.ShouldSkip(fp) {
		t.Fatal("after Mark(keep) it must never skip")
	}
}

// R4: Mark with an unmeasured status (crash/conflict) records nothing — the
// content stays re-proposable.
func TestMarkCrashRecordsNothing(t *testing.T) {
	idx := NewIndex()
	fp := Fingerprint("cfg")
	idx.Mark(fp, "crash")
	if idx.ShouldSkip(fp) {
		t.Fatal("Mark(crash) must not make a fingerprint skippable")
	}
	idx.Mark(fp, "conflict")
	if idx.ShouldSkip(fp) {
		t.Fatal("Mark(conflict) must not make a fingerprint skippable")
	}
}

// The monotonic-bar argument: once content is a non-improver against bestMetric,
// a higher bestMetric cannot make it improve. Marking it non-improving once is
// sufficient forever.
func TestNonImprovingIsPermanent(t *testing.T) {
	idx := NewIndex()
	fp := Fingerprint("cfg")
	idx.Mark(fp, "discard")
	// Simulate bestMetric rising across many iterations; the skip decision is
	// independent of bestMetric, which is exactly the safety property.
	for i := 0; i < 100; i++ {
		if !idx.ShouldSkip(fp) {
			t.Fatalf("non-improver must stay skipped at iteration %d", i)
		}
	}
}

// Host-scoping: a non-improver recorded on host A must NOT suppress the same
// content on host B, where the metric is not comparable and it might improve.
func TestHostScopedSkip(t *testing.T) {
	fp := Fingerprint("cfg")
	all := []results.Result{
		{Fingerprint: fp, Status: "discard", Host: "monty"},
	}
	// Index on cai ignores monty's result: the content is not skipped here.
	cai := BuildIndexForHostOn("cai", all)
	if cai.ShouldSkip(fp) {
		t.Fatal("cross-host non-improver must not skip on a different host")
	}
	// Index on monty does skip it: same host, same evidence.
	monty := BuildIndexForHostOn("monty", all)
	if !monty.ShouldSkip(fp) {
		t.Fatal("same-host non-improver must skip")
	}
}

// An un-stamped (pre-G3) result has an empty host and never matches a host-scoped
// index, so enabling host-scoping never skips anything from an unknown host.
func TestUnstampedNeverSkipsHostIndex(t *testing.T) {
	fp := Fingerprint("cfg")
	idx := BuildIndexForHostOn("monty", []results.Result{
		{Fingerprint: fp, Status: "discard", Host: ""},
	})
	if idx.ShouldSkip(fp) {
		t.Fatal("un-stamped result must not justify a skip on a host-scoped index")
	}
}

// BuildIndexForHostOn is a test helper: seed an index scoped to hostID from all.
func BuildIndexForHostOn(hostID string, all []results.Result) *Index {
	idx := NewIndexForHost(hostID)
	idx.Seed(all)
	return idx
}

// Concurrency: the parallel orchestrator hits the index from many goroutines.
// Run with -race.
func TestConcurrentAccess(t *testing.T) {
	idx := NewIndex()
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			fp := Fingerprint("cfg")
			idx.ShouldSkip(fp)
			if n%2 == 0 {
				idx.Mark(fp, "discard")
			} else {
				idx.Mark(fp, "keep")
			}
			idx.Seen(fp)
		}(i)
	}
	wg.Wait()
}
