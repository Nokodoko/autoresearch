package loop

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/n0ko/autoresearch/internal/config"
	"github.com/n0ko/autoresearch/internal/git"
	"github.com/n0ko/autoresearch/internal/guardrails"
	"github.com/n0ko/autoresearch/internal/metrics"
	"github.com/n0ko/autoresearch/internal/results"
	"github.com/n0ko/autoresearch/internal/runner"
)

func TestEvalChannel(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte("echo score:10\n"), 0600); err != nil {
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
	cfg := &config.Config{WorkDir: dir, Script: "run.sh", Branch: "trial", Metric: "score", Direction: "maximize", Threshold: 0}
	provider := &scoreProposal{score: 12, step: 1}
	e := NewEngine(cfg, git.NewOps(dir), log, metrics.NewParser(`score:(\d+)`, cfg.Direction),
		runner.New("sh", cfg.Script, 10*time.Second, dir), provider, guardrails.New(cfg), nil)
	ch := e.EnableEvalChannel()
	if e.EnableEvalChannel() != ch {
		t.Fatal("EnableEvalChannel not idempotent")
	}
	if e.EvalChannel() != ch {
		t.Fatal("EvalChannel does not return the enabled channel")
	}
	if err := e.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := e.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	vis := ch.Visible()
	if len(vis) != 1 || vis[0].Iteration != 1 {
		t.Fatalf("Visible = %+v, want one record at iteration 1", vis)
	}
	if vis[0].Metric != 12 || vis[0].Status != "keep" {
		t.Fatalf("Visible record = %+v, want metric 12 keep", vis[0])
	}
	if y := ch.Sealed(); len(y) > 1 {
		t.Fatalf("Sealed = %+v, want 0 or 1 records", y)
	} else if len(y) == 1 && (y[0].Iteration != 1 || y[0].Metric != 12) {
		t.Fatalf("Sealed record = %+v, want iteration 1 metric 12", y[0])
	}
	rows, err := log.ReadAll()
	if err != nil || len(rows) != 2 {
		t.Fatalf("results log = %v (err %v), want baseline+1 rows", rows, err)
	}
}
