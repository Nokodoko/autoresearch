package loop

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

type scoreProposal struct{ score, step int }

func (*scoreProposal) Name() string { return "fixture" }

func (p *scoreProposal) Propose(context.Context, llm.ProposalRequest) (*llm.Proposal, error) {
	return &llm.Proposal{TargetFile: "run.sh", NewContent: fmt.Sprintf("# trial %d\necho score:%d\n", p.step, p.score), Description: "trial"}, nil
}

func TestAutoResearch(t *testing.T) {
	model, err := os.ReadFile("Optimization.lean")
	if err != nil {
		t.Fatal(err)
	}
	var proof strings.Builder
	proof.Write(model)
	for _, tc := range []struct {
		direction string
		threshold int
		scores    []int
	}{
		{"maximize", 2, []int{12, 13, 9, 16}},
		{"minimize", 2, []int{8, 7, 11, 4}},
		{"maximize", 0, []int{10, 11}},
		{"minimize", 0, []int{10, 9}},
	} {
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
		cfg := &config.Config{WorkDir: dir, Script: "run.sh", Branch: "trial", Metric: "score", Direction: tc.direction, Threshold: float64(tc.threshold)}
		provider := &scoreProposal{}
		e := NewEngine(cfg, git.NewOps(dir), log, metrics.NewParser(`score:(\d+)`, tc.direction),
			runner.New("sh", cfg.Script, 10*time.Second, dir), provider, guardrails.New(cfg), nil)
		if err := e.Prepare(t.Context()); err != nil {
			t.Fatal(err)
		}
		for i, score := range tc.scores {
			provider.score, provider.step = score, i+1
			if err := e.Step(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := log.ReadAll()
		if err != nil || len(rows) != len(tc.scores)+1 || rows[0].BestMetric != 10 {
			t.Fatalf("invalid trace: %v %v", rows, err)
		}
		for i, score := range tc.scores {
			r := rows[i+1]
			if r.Iteration != i+1 || r.MetricValue != float64(score) || (r.Status != "keep" && r.Status != "discard") || r.BestMetric != float64(int(r.BestMetric)) {
				t.Fatalf("invalid result: %+v", r)
			}
			fmt.Fprintf(&proof, "theorem %s_%d_%d : validStep %t (%d) (%d) (%d) %t (%d) = true := by decide\n",
				tc.direction, tc.threshold, i+1, tc.direction == "maximize", int(rows[i].BestMetric), score, tc.threshold, r.Status == "keep", int(r.BestMetric))
		}
	}
	if path := os.Getenv("AUTORESEARCH_LEAN_TRACE"); path != "" {
		if err := os.WriteFile(path, []byte(proof.String()), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
