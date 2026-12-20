package results

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLogAppendAndRead(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "results.jsonl")

	log, err := NewLog(path)
	if err != nil {
		t.Fatalf("NewLog: %v", err)
	}
	defer log.Close()

	// Append results
	r1 := Result{
		Timestamp:   time.Now().UTC(),
		Iteration:   0,
		MetricName:  "val_bpb",
		MetricValue: 0.998,
		Status:      "keep",
		Description: "baseline",
	}
	r2 := Result{
		Timestamp:   time.Now().UTC(),
		Iteration:   1,
		MetricName:  "val_bpb",
		MetricValue: 0.995,
		Status:      "keep",
		Description: "increase LR",
	}
	r3 := Result{
		Timestamp:   time.Now().UTC(),
		Iteration:   2,
		MetricName:  "val_bpb",
		MetricValue: 1.002,
		Status:      "discard",
		Description: "switch activation",
	}

	for _, r := range []Result{r1, r2, r3} {
		if err := log.Append(r); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}

	// Read all
	all, err := log.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 results, got %d", len(all))
	}

	// Read last 2
	last, err := log.ReadLast(2)
	if err != nil {
		t.Fatalf("ReadLast: %v", err)
	}
	if len(last) != 2 {
		t.Fatalf("expected 2 results, got %d", len(last))
	}
	if last[0].Iteration != 1 {
		t.Errorf("expected iteration 1, got %d", last[0].Iteration)
	}

	// Best result
	best, err := log.BestResult("minimize")
	if err != nil {
		t.Fatalf("BestResult: %v", err)
	}
	if best.MetricValue != 0.995 {
		t.Errorf("expected best 0.995, got %f", best.MetricValue)
	}
}

func TestComputeStats(t *testing.T) {
	all := []Result{
		{Iteration: 0, MetricValue: 1.0, Status: "keep"},
		{Iteration: 1, MetricValue: 0.95, Status: "keep"},
		{Iteration: 2, MetricValue: 1.01, Status: "discard"},
		{Iteration: 3, MetricValue: 0.0, Status: "crash"},
		{Iteration: 4, MetricValue: 0.93, Status: "keep"},
	}

	stats := ComputeStats(all, "minimize")
	if stats.Total != 5 {
		t.Errorf("total: got %d, want 5", stats.Total)
	}
	if stats.Kept != 3 {
		t.Errorf("kept: got %d, want 3", stats.Kept)
	}
	if stats.Discarded != 1 {
		t.Errorf("discarded: got %d, want 1", stats.Discarded)
	}
	if stats.Crashed != 1 {
		t.Errorf("crashed: got %d, want 1", stats.Crashed)
	}
	if stats.BestMetric != 0.93 {
		t.Errorf("best: got %f, want 0.93", stats.BestMetric)
	}
}

func TestLogEmptyFile(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "empty.jsonl")

	// Create empty file
	os.WriteFile(path, []byte{}, 0o644)

	log, err := NewLog(path)
	if err != nil {
		t.Fatalf("NewLog: %v", err)
	}
	defer log.Close()

	all, err := log.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(all) != 0 {
		t.Errorf("expected 0 results, got %d", len(all))
	}
}

// R5: the review's case — baseline 4, kept 7, maximize must report
// improvement 3 and pct 0.75 (the old minimize-only math reported 0%).
func TestComputeStatsMaximize(t *testing.T) {
	all := []Result{
		{Iteration: 0, MetricValue: 4, Status: "keep"},
		{Iteration: 1, MetricValue: 7, Status: "keep"},
	}

	stats := ComputeStats(all, "maximize")
	if stats.BestMetric != 7 {
		t.Errorf("best: got %f, want 7", stats.BestMetric)
	}
	if stats.Improvement != 3 {
		t.Errorf("improvement: got %f, want 3", stats.Improvement)
	}
	if stats.ImprovementPct != 0.75 {
		t.Errorf("improvement pct: got %f, want 0.75", stats.ImprovementPct)
	}
}

// R5: maximize picks the LARGEST kept value, ignoring discards and crashes.
func TestComputeStatsMaximizeIgnoresNonKept(t *testing.T) {
	all := []Result{
		{Iteration: 0, MetricValue: 4, Status: "keep"},
		{Iteration: 1, MetricValue: 9, Status: "discard"},
		{Iteration: 2, MetricValue: 0, Status: "crash"},
		{Iteration: 3, MetricValue: 6, Status: "keep"},
	}

	stats := ComputeStats(all, "maximize")
	if stats.BestMetric != 6 {
		t.Errorf("best: got %f, want 6 (largest kept)", stats.BestMetric)
	}
	if stats.Improvement != 2 {
		t.Errorf("improvement: got %f, want 2", stats.Improvement)
	}
}

// R5: minimize keeps its original semantics (best = smallest kept value).
func TestComputeStatsMinimizeUnchanged(t *testing.T) {
	all := []Result{
		{Iteration: 0, MetricValue: 1.0, Status: "keep"},
		{Iteration: 1, MetricValue: 0.9, Status: "keep"},
		{Iteration: 2, MetricValue: 1.2, Status: "discard"},
	}

	stats := ComputeStats(all, "minimize")
	if stats.BestMetric != 0.9 {
		t.Errorf("best: got %f, want 0.9", stats.BestMetric)
	}
	if math.Abs(stats.Improvement-0.1) > 1e-9 {
		t.Errorf("improvement: got %f, want 0.1", stats.Improvement)
	}
	if math.Abs(stats.ImprovementPct-0.1) > 1e-9 {
		t.Errorf("improvement pct: got %f, want 0.1", stats.ImprovementPct)
	}
}

// R5: with no kept results, best falls back to the baseline in both directions.
func TestComputeStatsNoKeptFallsBackToBaseline(t *testing.T) {
	all := []Result{
		{Iteration: 0, MetricValue: 4, Status: "keep"},
		{Iteration: 1, MetricValue: 0, Status: "crash"},
	}

	for _, dir := range []string{"minimize", "maximize"} {
		stats := ComputeStats(all, dir)
		if stats.BestMetric != 4 {
			t.Errorf("%s: best: got %f, want baseline 4", dir, stats.BestMetric)
		}
		if stats.Improvement != 0 {
			t.Errorf("%s: improvement: got %f, want 0", dir, stats.Improvement)
		}
	}
}

// R5: BestResult must be direction-aware: maximize returns the largest kept
// value, minimize the smallest.
func TestBestResultDirectionAware(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "results.jsonl")

	lg, err := NewLog(path)
	if err != nil {
		t.Fatalf("NewLog: %v", err)
	}
	defer lg.Close()

	for _, r := range []Result{
		{Iteration: 0, MetricValue: 4, Status: "keep"},
		{Iteration: 1, MetricValue: 7, Status: "keep"},
		{Iteration: 2, MetricValue: 9, Status: "discard"},
	} {
		if err := lg.Append(r); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}

	best, err := lg.BestResult("maximize")
	if err != nil {
		t.Fatalf("BestResult(maximize): %v", err)
	}
	if best.MetricValue != 7 {
		t.Errorf("maximize best: got %f, want 7", best.MetricValue)
	}

	best, err = lg.BestResult("minimize")
	if err != nil {
		t.Fatalf("BestResult(minimize): %v", err)
	}
	if best.MetricValue != 4 {
		t.Errorf("minimize best: got %f, want 4", best.MetricValue)
	}
}
