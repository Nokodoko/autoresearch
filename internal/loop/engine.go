package loop

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/n0ko/autoresearch/internal/config"
	"github.com/n0ko/autoresearch/internal/dedupe"
	"github.com/n0ko/autoresearch/internal/eval"
	gitpkg "github.com/n0ko/autoresearch/internal/git"
	"github.com/n0ko/autoresearch/internal/guardrails"
	"github.com/n0ko/autoresearch/internal/host"
	"github.com/n0ko/autoresearch/internal/llm"
	"github.com/n0ko/autoresearch/internal/metrics"
	"github.com/n0ko/autoresearch/internal/ob1"
	"github.com/n0ko/autoresearch/internal/results"
	"github.com/n0ko/autoresearch/internal/runner"
)

// Event represents a loop event for TUI updates.
type Event struct {
	Type        string // "iteration_start", "proposal", "running", "result", "done", "error"
	Iteration   int
	Channel     int
	Status      string // "keep", "discard", "crash"
	Metric      float64
	BestMetric  float64
	Description string
	Error       string
}

// Engine runs the core optimization loop.
type Engine struct {
	cfg        *config.Config
	gitOps     *gitpkg.Ops
	resLog     *results.Log
	parser     *metrics.Parser
	runner     *runner.Runner
	provider   llm.Provider
	guard      *guardrails.Guard
	ob1Client  *ob1.Client // nil if ob1 integration disabled
	bestMetric float64
	events     chan Event
	dedupeIdx  *dedupe.Index
	hostID     string
	skipped    int
	targetFile string
	prepared   bool
	evalCh     *eval.Channel // nil = eval channel disabled
}

// NewEngine creates a new loop engine.
// ob1Client may be nil to disable OpenBrain integration.
func NewEngine(
	cfg *config.Config,
	gitOps *gitpkg.Ops,
	resLog *results.Log,
	parser *metrics.Parser,
	expRunner *runner.Runner,
	provider llm.Provider,
	guard *guardrails.Guard,
	ob1Client *ob1.Client,
) *Engine {
	return &Engine{
		cfg:        cfg,
		gitOps:     gitOps,
		resLog:     resLog,
		parser:     parser,
		runner:     expRunner,
		provider:   provider,
		guard:      guard,
		ob1Client:  ob1Client,
		bestMetric: metrics.WorstValue(cfg.Direction),
		events:     make(chan Event, 100),
		hostID:     host.Detect().ID,
		dedupeIdx:  dedupe.NewIndexForHost(host.Detect().ID),
	}
}

// EvalChannel returns the engine's evaluation channel, or nil if disabled.
func (e *Engine) EvalChannel() *eval.Channel {
	return e.evalCh
}

// EnableEvalChannel creates the evaluation channel if absent and returns it.
// It is idempotent: a second call returns the existing channel.
func (e *Engine) EnableEvalChannel() *eval.Channel {
	if e.evalCh == nil {
		e.evalCh = eval.NewChannel()
	}
	return e.evalCh
}

// Events returns the event channel for TUI updates.
func (e *Engine) Events() chan Event {
	return e.events
}

// Run executes the optimization loop until halted. It is Prepare followed by
// Step until the guard stops or ctx is cancelled.
func (e *Engine) Run(ctx context.Context) error {
	if err := e.Prepare(ctx); err != nil {
		return err
	}
	for {
		if err := e.guard.ShouldContinue(); err != nil {
			log.Printf("Halting: %s", err)
			e.sendEvent(Event{Type: "done", BestMetric: e.bestMetric})
			break
		}
		if ctx.Err() != nil {
			log.Println("Context cancelled, halting loop")
			e.sendEvent(Event{Type: "done", BestMetric: e.bestMetric})
			break
		}
		if err := e.Step(ctx); err != nil {
			log.Printf("Iteration error: %v", err)
			continue
		}
	}
	e.printSummary()
	return nil
}

// Prepare sets up the experiment branch, seeds the dedupe index from prior
// results, and runs the baseline (iteration 0). It is idempotent: a second
// call is a no-op. Run calls it; the resident server calls it once at startup
// so the engine's live state (bestMetric, dedupe index) is established before
// any prompt drives a Step.
func (e *Engine) Prepare(ctx context.Context) error {
	if e.prepared {
		return nil
	}
	if err := e.setupBranch(); err != nil {
		return fmt.Errorf("setting up branch: %w", err)
	}
	e.targetFile = e.cfg.TargetFile
	if e.targetFile == "" {
		e.targetFile = e.cfg.Script
	}
	if prior, err := e.resLog.ReadAll(); err == nil {
		e.dedupeIdx.Seed(prior)
	}
	log.Printf("Starting autoresearch loop: metric=%s, direction=%s, backend=%s",
		e.cfg.Metric, e.cfg.Direction, e.cfg.LLMBackend)
	if err := e.runBaseline(ctx, e.targetFile); err != nil {
		return fmt.Errorf("baseline run: %w", err)
	}
	e.prepared = true
	return nil
}

// Step runs a single optimization iteration against the engine's live state,
// advancing the guard's iteration counter. It returns the iteration's error
// (already recorded as a failure) so the caller can log it; the loop keeps
// going regardless. The resident server calls Step once per inbound prompt.
// It must be called after Prepare and never concurrently (the resident's busy
// guard guarantees single ownership).
func (e *Engine) Step(ctx context.Context) error {
	if !e.prepared {
		return fmt.Errorf("engine not prepared: call Prepare before Step")
	}
	iteration := e.guard.Iteration()
	e.sendEvent(Event{Type: "iteration_start", Iteration: iteration})
	if err := e.runIteration(ctx, e.targetFile, iteration); err != nil {
		e.guard.RecordFailure()
		e.sendEvent(Event{Type: "error", Iteration: iteration, Error: err.Error()})
		return err
	}
	return nil
}

// Status renders the engine's live state as a one-line summary, for a resident
// prompt that asks for status without running an iteration.
func (e *Engine) Status() string {
	return fmt.Sprintf("metric=%s best=%.6f iteration=%d skipped=%d prepared=%t",
		e.cfg.Metric, e.bestMetric, e.guard.Iteration(), e.skipped, e.prepared)
}

// EvalReport renders the X/Y transfer diagnostic (Recurva §5.4) as one line:
// the mean method-visible metric, the mean sealed held-out metric, and their
// gap over the paired iterations. It reads the sealed Y channel, so it is a
// retention/diagnostics surface — never feed it back to the method. With the
// channel disabled or no paired records it says so.
func (e *Engine) EvalReport() string {
	if e.evalCh == nil {
		return "eval: channel disabled"
	}
	t := eval.Diagnose(e.evalCh.Visible(), e.evalCh.Sealed())
	if t.N == 0 {
		return "eval: no paired X/Y records yet"
	}
	return fmt.Sprintf("eval: n=%d meanX=%.6f meanY=%.6f gap=%.6f", t.N, t.MeanX, t.MeanY, t.Gap)
}

// runBaseline runs the script as-is to establish the baseline metric.
func (e *Engine) runBaseline(ctx context.Context, targetFile string) error {
	log.Println("Running baseline experiment...")
	e.sendEvent(Event{Type: "running", Iteration: 0, Description: "baseline"})

	result := e.runner.Run(ctx)
	if result.Crashed() {
		return fmt.Errorf("baseline crashed: %v\nOutput: %s", result.Err, truncate(result.Output, 500))
	}

	metricVal, err := e.parser.Parse(result.Output)
	if err != nil {
		return fmt.Errorf("baseline metric not found: %w\nOutput: %s", err, truncate(result.Output, 500))
	}

	e.bestMetric = metricVal
	log.Printf("Baseline %s: %.6f", e.cfg.Metric, metricVal)

	commit, _ := e.gitOps.CurrentCommit()
	r := results.Result{
		Timestamp:    time.Now().UTC(),
		Iteration:    0,
		Commit:       commit,
		MetricName:   e.cfg.Metric,
		MetricValue:  metricVal,
		BestMetric:   metricVal,
		Status:       "keep",
		DurationSecs: result.Duration.Seconds(),
		Description:  "baseline",
		Host:         e.hostID,
	}
	e.resLog.Append(r)
	e.writeToOB1(ctx, r)
	e.guard.RecordSuccess()

	e.sendEvent(Event{
		Type: "result", Iteration: 0, Status: "keep",
		Metric: metricVal, BestMetric: metricVal, Description: "baseline",
	})

	return nil
}

// runIteration runs a single optimization iteration.
func (e *Engine) runIteration(ctx context.Context, targetFile string, iteration int) error {
	// 1. Build context
	loopCtx, err := BuildContext(e.gitOps, e.resLog, e.ob1Client, targetFile, e.cfg.WorkDir, iteration, e.bestMetric, e.cfg.Metric)
	if err != nil {
		return fmt.Errorf("building context: %w", err)
	}

	// 2. Get LLM proposal
	e.sendEvent(Event{Type: "proposal", Iteration: iteration})

	proposal, err := e.provider.Propose(ctx, llm.ProposalRequest{
		FileContents:    loopCtx.FileContents,
		PastResults:     loopCtx.PastResults,
		MetricName:      e.cfg.Metric,
		MetricDirection: e.cfg.Direction,
		BestMetric:      e.bestMetric,
		OB1History:      loopCtx.OB1History,
	})
	if err != nil {
		return fmt.Errorf("LLM proposal: %w", err)
	}

	log.Printf("Iteration %d: %s", iteration, proposal.Description)

	// 2b. Dedupe: skip a proposal whose target-file content has already been
	// tried and did not improve. bestMetric is monotonic, so identical content
	// cannot improve a now-equal-or-better bar; skipping it cannot skip an
	// improvement. The iteration counter still advances (RecordSkip) so a run
	// that keeps hitting dedupe terminates rather than spinning.
	fp := dedupe.Fingerprint(proposal.NewContent)
	if e.dedupeIdx.ShouldSkip(fp) {
		e.skipped++
		e.guard.RecordSkip()
		log.Printf("Iteration %d SKIP (dedupe): content %s already tried and did not improve", iteration, fp[:12])
		e.sendEvent(Event{Type: "result", Iteration: iteration, Status: "skip", BestMetric: e.bestMetric, Description: proposal.Description})
		return nil
	}

	// 3. Apply the change
	if err := gitpkg.ApplyFileContent(e.cfg.WorkDir, proposal.TargetFile, proposal.NewContent); err != nil {
		return fmt.Errorf("applying change: %w", err)
	}

	// Commit the change before running
	commitMsg := fmt.Sprintf("autoresearch iter %d: %s", iteration, proposal.Description)
	commit, err := e.gitOps.Commit(commitMsg)
	if err != nil {
		e.gitOps.ResetHard()
		return fmt.Errorf("committing change: %w", err)
	}

	// 4. Run experiment
	e.sendEvent(Event{Type: "running", Iteration: iteration, Description: proposal.Description})

	expResult := e.runner.Run(ctx)

	// 5. Parse metric
	if expResult.Crashed() {
		log.Printf("Iteration %d CRASHED: %v", iteration, expResult.Err)
		e.gitOps.RevertLastCommit()

		r := results.Result{
			Timestamp:    time.Now().UTC(),
			Iteration:    iteration,
			Commit:       commit,
			MetricName:   e.cfg.Metric,
			MetricValue:  0,
			BestMetric:   e.bestMetric,
			Status:       "crash",
			DurationSecs: expResult.Duration.Seconds(),
			Description:  proposal.Description,
			Error:        truncate(fmt.Sprintf("%v", expResult.Err), 200),
			Fingerprint:  fp,
			Host:         e.hostID,
		}
		e.resLog.Append(r)
		e.dedupeIdx.Mark(fp, "crash")
		e.writeToOB1(ctx, r)
		e.guard.RecordFailure()

		e.sendEvent(Event{
			Type: "result", Iteration: iteration, Status: "crash",
			BestMetric: e.bestMetric, Description: proposal.Description,
		})
		return nil
	}

	metricVal, err := e.parser.Parse(expResult.Output)
	if err != nil {
		log.Printf("Iteration %d: metric not found, treating as crash", iteration)
		e.gitOps.RevertLastCommit()

		r := results.Result{
			Timestamp:    time.Now().UTC(),
			Iteration:    iteration,
			Commit:       commit,
			MetricName:   e.cfg.Metric,
			MetricValue:  0,
			BestMetric:   e.bestMetric,
			Status:       "crash",
			DurationSecs: expResult.Duration.Seconds(),
			Description:  proposal.Description,
			Error:        err.Error(),
			Fingerprint:  fp,
			Host:         e.hostID,
		}
		e.resLog.Append(r)
		e.dedupeIdx.Mark(fp, "crash")
		e.writeToOB1(ctx, r)
		e.guard.RecordFailure()

		e.sendEvent(Event{
			Type: "result", Iteration: iteration, Status: "crash",
			BestMetric: e.bestMetric, Description: proposal.Description,
		})
		return nil
	}

	// 6. Decide: keep or discard
	improved := e.parser.IsBetterByThreshold(metricVal, e.bestMetric, e.guard.Threshold())
	status := "discard"
	prevBest := e.bestMetric
	secondOpinionMetric := 0.0

	if improved {
		status = "keep"
		e.bestMetric = metricVal
		log.Printf("Iteration %d KEEP: %s = %.6f (improved)", iteration, e.cfg.Metric, metricVal)
	} else {
		e.gitOps.RevertLastCommit()
		log.Printf("Iteration %d DISCARD: %s = %.6f (no improvement over %.6f)",
			iteration, e.cfg.Metric, metricVal, e.bestMetric)
	}

	// 6b. Second-opinion re-check (Recurva Finding 3): a single noisy
	// measurement is a weak basis for adoption, so an improving candidate is
	// re-measured once and kept only if the re-measurement independently
	// clears the same bar. A crash, an unparseable re-run, or a re-measured
	// value that is not better flips the decision to discard and reverts the
	// commit exactly like the normal discard path.
	if e.cfg.SecondOpinion && improved {
		recheck := e.runner.Run(ctx)
		recheckVal, recheckErr := 0.0, error(nil)
		if !recheck.Crashed() {
			recheckVal, recheckErr = e.parser.Parse(recheck.Output)
		}
		if recheckErr != nil || !e.parser.IsBetterByThreshold(recheckVal, prevBest, e.guard.Threshold()) {
			log.Printf("Iteration %d DISCARD (second opinion): re-measured %.6f", iteration, recheckVal)
			status = "discard"
			e.bestMetric = prevBest
			e.gitOps.RevertLastCommit()
		} else {
			secondOpinionMetric = recheckVal
			log.Printf("Iteration %d KEEP (second opinion confirmed): %.6f", iteration, recheckVal)
		}
	}

	r := results.Result{
		Timestamp:           time.Now().UTC(),
		Iteration:           iteration,
		Commit:              commit,
		MetricName:          e.cfg.Metric,
		MetricValue:         metricVal,
		BestMetric:          e.bestMetric,
		Status:              status,
		DurationSecs:        expResult.Duration.Seconds(),
		Description:         proposal.Description,
		Fingerprint:         fp,
		Host:                e.hostID,
		SecondOpinionMetric: secondOpinionMetric,
	}
	e.resLog.Append(r)
	e.dedupeIdx.Mark(fp, status)
	e.writeToOB1(ctx, r)
	e.guard.RecordSuccess()

	if e.evalCh != nil {
		e.evalCh.AppendX(eval.Record{
			Iteration:   iteration,
			Metric:      metricVal,
			Status:      status,
			Description: proposal.Description,
			Timestamp:   time.Now().UTC(),
		})
		// Y is sealed from the method (Recurva X/Y separation): a held-out
		// re-measurement used only for retention/diagnostics, never shown to
		// the method. Best-effort: a crash or unparseable re-run skips Y.
		if yResult := e.runner.Run(ctx); !yResult.Crashed() {
			if yMetric, err := e.parser.Parse(yResult.Output); err == nil {
				e.evalCh.AppendY(eval.Record{
					Iteration:   iteration,
					Metric:      yMetric,
					Status:      status,
					Description: proposal.Description,
					Timestamp:   time.Now().UTC(),
				})
			}
		}
	}

	e.sendEvent(Event{
		Type: "result", Iteration: iteration, Status: status,
		Metric: metricVal, BestMetric: e.bestMetric, Description: proposal.Description,
	})

	return nil
}

func (e *Engine) setupBranch() error {
	if e.gitOps.BranchExists(e.cfg.Branch) {
		return e.gitOps.CheckoutBranch(e.cfg.Branch)
	}
	return e.gitOps.CreateBranch(e.cfg.Branch)
}

func (e *Engine) sendEvent(ev Event) {
	select {
	case e.events <- ev:
	default:
		// Don't block if nobody is listening
	}
}

func (e *Engine) printSummary() {
	allResults, _ := e.resLog.ReadAll()
	stats := results.ComputeStats(allResults, e.cfg.Direction)

	fmt.Println("\n--- autoresearch summary ---")
	fmt.Printf("Total iterations: %d\n", stats.Total)
	fmt.Printf("Kept: %d | Discarded: %d | Crashed: %d\n", stats.Kept, stats.Discarded, stats.Crashed)
	fmt.Printf("Keep rate: %.1f%%\n", stats.KeepRate*100)
	fmt.Printf("Best %s: %.6f\n", e.cfg.Metric, e.bestMetric)
	if stats.Total > 1 {
		fmt.Printf("Baseline: %.6f\n", stats.BaselineMetric)
		fmt.Printf("Total improvement: %.6f (%.2f%%)\n", stats.Improvement, stats.ImprovementPct*100)
	}
}

// writeToOB1 writes an experiment result to OpenBrain (best-effort).
// If the ob1 client is nil or the write fails, it logs a warning and continues.
func (e *Engine) writeToOB1(ctx context.Context, r results.Result) {
	if e.ob1Client == nil {
		return
	}
	entry := ob1.ExperimentEntry{
		Iteration:   r.Iteration,
		Channel:     r.Channel,
		MetricName:  r.MetricName,
		MetricValue: r.MetricValue,
		BestMetric:  r.BestMetric,
		Status:      r.Status,
		Description: r.Description,
		Commit:      r.Commit,
		Branch:      e.cfg.Branch,
		Timestamp:   r.Timestamp,
	}
	if err := e.ob1Client.WriteExperimentResult(ctx, entry); err != nil {
		log.Printf("ob1: failed to write result: %v", err)
	}
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
