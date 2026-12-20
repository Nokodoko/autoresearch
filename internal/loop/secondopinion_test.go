package loop

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/n0ko/autoresearch/internal/config"
	"github.com/n0ko/autoresearch/internal/git"
	"github.com/n0ko/autoresearch/internal/guardrails"
	"github.com/n0ko/autoresearch/internal/llm"
	"github.com/n0ko/autoresearch/internal/metrics"
	"github.com/n0ko/autoresearch/internal/results"
	"github.com/n0ko/autoresearch/internal/runner"
)

// newSecondOpinionEngine builds an Engine with SecondOpinion enabled in a
// temp git repo whose run.sh is the given script, mirroring TestAutoResearch.
// The results log lives OUTSIDE the repo: the engine's discard path is
// reset --hard HEAD~1, which would otherwise truncate the committed log and
// erase the rows the assertions read back.
func newSecondOpinionEngine(t *testing.T, script string) (*Engine, *git.Ops, *results.Log, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init"}, {"config", "user.name", "Test"}, {"config", "user.email", "test@example.org"}, {"add", "run.sh"}, {"commit", "-m", "baseline"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	log, err := results.NewLog(filepath.Join(t.TempDir(), "results.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	cfg := &config.Config{WorkDir: dir, Script: "run.sh", Branch: "trial", Metric: "score", Direction: "maximize", Threshold: 0, SecondOpinion: true}
	gitOps := git.NewOps(dir)
	e := NewEngine(cfg, gitOps, log, metrics.NewParser(`score:(\d+)`, cfg.Direction),
		runner.New("sh", cfg.Script, 10*time.Second, dir), &scoreProposal{}, guardrails.New(cfg), nil)
	return e, gitOps, log, dir
}

// fixedProposal is a provider that always proposes the same file content.
type fixedProposal struct{ content string }

func (*fixedProposal) Name() string { return "fixed" }

func (p *fixedProposal) Propose(context.Context, llm.ProposalRequest) (*llm.Proposal, error) {
	return &llm.Proposal{TargetFile: "run.sh", NewContent: p.content, Description: "fixed"}, nil
}

// TestSecondOpinionDiscardsOnRecheckFailure makes the first run print a high
// score and the re-check run print a low one: the candidate must be discarded,
// bestMetric must stay at the baseline, and HEAD must be back at the baseline
// commit.
func TestSecondOpinionDiscardsOnRecheckFailure(t *testing.T) {
	// The proposal replaces run.sh, so the counter must live outside the work
	// dir (dir is a t.TempDir, so it is cleaned up). The candidate script
	// measures 99 on its first run and 1 on its second, so the re-check
	// disagrees with the first measurement.
	counter := filepath.Join(t.TempDir(), "counter")
	candidate := "#!/bin/sh\nn=$(cat " + counter + " 2>/dev/null || echo 0)\nn=$((n+1))\necho $n > " + counter + "\nif [ $n -eq 1 ]; then echo score:99; else echo score:1; fi\n"
	e, gitOps, log, _ := newSecondOpinionEngine(t, "#!/bin/sh\necho score:10\n")
	e.provider = &fixedProposal{content: candidate}
	if err := e.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	baseCommit, err := gitOps.CurrentCommit()
	if err != nil {
		t.Fatal(err)
	}
	// The candidate measures 99 first and 1 on the re-check: discarded. The
	// first Step is a control that makes the baseline script's content
	// non-improving, so the fixed candidate content is not dedupe-skipped.
	if err := e.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := e.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The second Step re-proposes the same content, which dedupe now skips
	// (it was measured as a non-improver), so the discard is asserted on the
	// first candidate row.
	rows, err := log.ReadAll()
	if err != nil || len(rows) != 2 {
		t.Fatalf("results log = %v (err %v), want baseline+1 rows", rows, err)
	}
	r := rows[1]
	if r.Status != "discard" {
		t.Fatalf("status = %q, want discard after failed second opinion", r.Status)
	}
	if r.MetricValue != 99 {
		t.Fatalf("MetricValue = %v, want 99 (first measurement)", r.MetricValue)
	}
	if e.bestMetric != 10 {
		t.Fatalf("bestMetric = %v, want 10 (baseline)", e.bestMetric)
	}
	head, err := gitOps.CurrentCommit()
	if err != nil {
		t.Fatal(err)
	}
	if head != baseCommit {
		t.Fatalf("HEAD = %s, want baseline commit %s", head, baseCommit)
	}
}

// TestSecondOpinionKeepsOnConfirmation makes every run print the same high
// score: the re-check confirms and the candidate is kept with bestMetric
// updated and the re-measured value recorded on the result.
func TestSecondOpinionKeepsOnConfirmation(t *testing.T) {
	e, gitOps, log, _ := newSecondOpinionEngine(t, "#!/bin/sh\necho score:10\n")
	e.provider = &fixedProposal{content: "#!/bin/sh\necho score:99\n"}
	if err := e.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	baseCommit, err := gitOps.CurrentCommit()
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := log.ReadAll()
	if err != nil || len(rows) != 2 {
		t.Fatalf("results log = %v (err %v), want baseline+1 rows", rows, err)
	}
	r := rows[1]
	if r.Status != "keep" {
		t.Fatalf("status = %q, want keep after confirmed second opinion", r.Status)
	}
	if r.MetricValue != 99 || r.BestMetric != 99 {
		t.Fatalf("MetricValue/BestMetric = %v/%v, want 99/99", r.MetricValue, r.BestMetric)
	}
	if r.SecondOpinionMetric != 99 {
		t.Fatalf("SecondOpinionMetric = %v, want 99", r.SecondOpinionMetric)
	}
	if e.bestMetric != 99 {
		t.Fatalf("bestMetric = %v, want 99", e.bestMetric)
	}
	head, err := gitOps.CurrentCommit()
	if err != nil {
		t.Fatal(err)
	}
	if head == baseCommit {
		t.Fatal("HEAD still at baseline commit; candidate should be kept")
	}
}
