package parallel

import (
	"context"
	"fmt"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/n0ko/autoresearch/internal/config"
	"github.com/n0ko/autoresearch/internal/dedupe"
	gitpkg "github.com/n0ko/autoresearch/internal/git"
	"github.com/n0ko/autoresearch/internal/host"
	"github.com/n0ko/autoresearch/internal/llm"
	"github.com/n0ko/autoresearch/internal/loop"
	"github.com/n0ko/autoresearch/internal/metrics"
	"github.com/n0ko/autoresearch/internal/ob1"
	"github.com/n0ko/autoresearch/internal/results"
	"github.com/n0ko/autoresearch/internal/runner"
)

// ChannelResult holds the result of a single parallel experiment.
type ChannelResult struct {
	Channel     int
	Worktree    *gitpkg.Worktree
	MetricValue float64
	Status      string // "keep", "discard", "crash", "skip"
	Description string
	Duration    time.Duration
	Commit      string
	Error       error
	Fingerprint string
}

// Orchestrator manages parallel experiment execution.
type Orchestrator struct {
	cfg       *config.Config
	engine    *loop.Engine
	gitOps    *gitpkg.Ops
	resLog    *results.Log
	ob1Client *ob1.Client // nil if ob1 integration disabled
	events    chan loop.Event
	dedupeIdx *dedupe.Index
	hostID    string
}

// NewOrchestrator creates a parallel orchestrator.
// ob1Client may be nil to disable OpenBrain integration.
func NewOrchestrator(
	cfg *config.Config,
	engine *loop.Engine,
	gitOps *gitpkg.Ops,
	resLog *results.Log,
	ob1Client *ob1.Client,
) *Orchestrator {
	return &Orchestrator{
		cfg:       cfg,
		engine:    engine,
		gitOps:    gitOps,
		resLog:    resLog,
		ob1Client: ob1Client,
		events:    make(chan loop.Event, 100),
		hostID:    host.Detect().ID,
		dedupeIdx: dedupe.NewIndexForHost(host.Detect().ID),
	}
}

// Events returns the event channel for TUI updates.
func (o *Orchestrator) Events() chan loop.Event {
	return o.events
}

// Run executes the parallel optimization loop.
func (o *Orchestrator) Run(ctx context.Context) error {
	// Set up experiment branch
	if !o.gitOps.BranchExists(o.cfg.Branch) {
		if err := o.gitOps.CreateBranch(o.cfg.Branch); err != nil {
			return fmt.Errorf("creating branch: %w", err)
		}
	} else {
		if err := o.gitOps.CheckoutBranch(o.cfg.Branch); err != nil {
			return fmt.Errorf("checking out branch: %w", err)
		}
	}

	targetFile := o.cfg.TargetFile
	if targetFile == "" {
		targetFile = o.cfg.Script
	}

	bestMetric := metrics.WorstValue(o.cfg.Direction)
	parser := metrics.NewParser(o.cfg.MetricPattern, o.cfg.Direction)

	// Seed dedupe from prior results so a resumed run does not re-propose
	// content already known not to improve.
	if prior, err := o.resLog.ReadAll(); err == nil {
		o.dedupeIdx.Seed(prior)
	}

	provider, err := llm.NewProvider(o.cfg)
	if err != nil {
		return fmt.Errorf("creating LLM provider: %w", err)
	}

	// Run baseline
	log.Println("Running baseline experiment...")
	expRunner := runner.New(o.cfg.RunCommand, o.cfg.Script, o.cfg.Timeout, o.cfg.WorkDir)
	baselineResult := expRunner.Run(ctx)
	if baselineResult.Crashed() {
		return fmt.Errorf("baseline crashed: %v", baselineResult.Err)
	}

	baselineMetric, err := parser.Parse(baselineResult.Output)
	if err != nil {
		return fmt.Errorf("baseline metric not found: %w", err)
	}

	bestMetric = baselineMetric
	log.Printf("Baseline %s: %.6f", o.cfg.Metric, baselineMetric)

	commit, _ := o.gitOps.CurrentCommit()
	baselineResult_ := results.Result{
		Timestamp:    time.Now().UTC(),
		Iteration:    0,
		Commit:       commit,
		MetricName:   o.cfg.Metric,
		MetricValue:  baselineMetric,
		BestMetric:   baselineMetric,
		Status:       "keep",
		DurationSecs: baselineResult.Duration.Seconds(),
		Description:  "baseline",
		Host:         o.hostID,
	}
	o.resLog.Append(baselineResult_)
	o.writeToOB1(ctx, baselineResult_)

	// Main parallel loop
	iteration := 1
	maxIter := o.cfg.Iterations
	consecFailures := 0

	for {
		if ctx.Err() != nil {
			break
		}
		if maxIter > 0 && iteration > maxIter {
			break
		}
		if consecFailures >= o.cfg.MaxConsecutiveFailures {
			log.Printf("Halting: %d consecutive failures", consecFailures)
			break
		}

		log.Printf("--- Parallel iteration %d (%d channels) ---", iteration, o.cfg.Parallel)
		o.sendEvent(loop.Event{Type: "iteration_start", Iteration: iteration})

		// Dispatch parallel experiments
		channelResults := o.dispatchParallel(ctx, iteration, targetFile, bestMetric, parser, provider)

		// Process results: merge winners
		anyImprovement := false
		for _, cr := range channelResults {
			if cr.Status == "keep" && parser.IsBetterByThreshold(cr.MetricValue, bestMetric, o.cfg.Threshold) {
				// Merge this worktree
				if err := o.gitOps.MergeWorktree(cr.Worktree); err != nil {
					log.Printf("  Channel %d: merge conflict, skipping", cr.Channel)
					cr.Status = "conflict"
				} else {
					bestMetric = cr.MetricValue
					anyImprovement = true
					log.Printf("  Channel %d MERGED: %s = %.6f", cr.Channel, o.cfg.Metric, cr.MetricValue)
				}
			}

			// Log result
			crResult := results.Result{
				Timestamp:    time.Now().UTC(),
				Iteration:    iteration,
				Channel:      cr.Channel,
				Commit:       cr.Commit,
				MetricName:   o.cfg.Metric,
				MetricValue:  cr.MetricValue,
				BestMetric:   bestMetric,
				Status:       cr.Status,
				DurationSecs: cr.Duration.Seconds(),
				Description:  cr.Description,
				Worktree:     cr.Worktree.Path,
				Fingerprint:  cr.Fingerprint,
				Host:         o.hostID,
			}
			o.resLog.Append(crResult)
			o.dedupeIdx.Mark(cr.Fingerprint, cr.Status)
			o.writeToOB1(ctx, crResult)

			o.sendEvent(loop.Event{
				Type: "result", Iteration: iteration, Channel: cr.Channel,
				Status: cr.Status, Metric: cr.MetricValue, BestMetric: bestMetric,
				Description: cr.Description,
			})
		}

		// Cleanup worktrees
		o.gitOps.CleanupWorktrees(o.cfg.WorktreeDir)

		if anyImprovement {
			consecFailures = 0
		} else {
			consecFailures++
		}

		iteration++
	}

	o.sendEvent(loop.Event{Type: "done", BestMetric: bestMetric})
	o.printSummary(bestMetric)
	return nil
}

// dispatchParallel runs N experiments in parallel using worktrees.
func (o *Orchestrator) dispatchParallel(
	ctx context.Context,
	iteration int,
	targetFile string,
	bestMetric float64,
	parser *metrics.Parser,
	provider llm.Provider,
) []ChannelResult {
	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		results []ChannelResult
	)

	// Read current file contents for context
	fileContents := make(map[string]string)
	if content, err := gitpkg.ReadFileContent(o.cfg.WorkDir, targetFile); err == nil {
		fileContents[targetFile] = content
	}

	pastResults, _ := o.resLog.ReadAll()

	// Fetch ob1 experiment history (best-effort, shared across all channels).
	var ob1History string
	if o.ob1Client != nil {
		entries, err := o.ob1Client.ReadExperimentHistory(ctx, 50)
		if err != nil {
			log.Printf("ob1: failed to read experiment history: %v", err)
		} else {
			ob1History = ob1.FormatHistory(entries, o.cfg.Metric)
		}
	}

	for ch := 0; ch < o.cfg.Parallel; ch++ {
		wg.Add(1)
		go func(channel int) {
			defer wg.Done()

			branchName := fmt.Sprintf("%s-exp-%d-ch%d", o.cfg.Branch, iteration, channel)

			// Create worktree
			wt, err := o.gitOps.CreateWorktree(o.cfg.WorktreeDir, branchName)
			if err != nil {
				log.Printf("  Channel %d: worktree creation failed: %v", channel, err)
				mu.Lock()
				results = append(results, ChannelResult{
					Channel: channel, Status: "crash",
					Error: err, Worktree: &gitpkg.Worktree{},
				})
				mu.Unlock()
				return
			}

			// Get proposal from LLM
			proposal, err := provider.Propose(ctx, llm.ProposalRequest{
				FileContents:    fileContents,
				PastResults:     pastResults,
				MetricName:      o.cfg.Metric,
				MetricDirection: o.cfg.Direction,
				BestMetric:      bestMetric,
				OB1History:      ob1History,
			})
			if err != nil {
				log.Printf("  Channel %d: LLM proposal failed: %v", channel, err)
				mu.Lock()
				results = append(results, ChannelResult{
					Channel: channel, Status: "crash",
					Error: err, Worktree: wt, Description: "LLM proposal failed",
				})
				mu.Unlock()
				return
			}

			// Dedupe: skip a channel whose proposed content already ran and did
			// not improve. bestMetric is monotonic, so identical content cannot
			// improve a now-equal-or-better bar; skipping cannot skip an
			// improvement. The worktree is discarded without running.
			fp := dedupe.Fingerprint(proposal.NewContent)
			if o.dedupeIdx.ShouldSkip(fp) {
				log.Printf("  Channel %d: SKIP (dedupe) content %s already tried", channel, fp[:12])
				mu.Lock()
				results = append(results, ChannelResult{
					Channel: channel, Status: "skip",
					Worktree: wt, Description: proposal.Description,
				})
				mu.Unlock()
				return
			}

			// Apply change in worktree
			if err := gitpkg.ApplyFileContent(wt.Path, proposal.TargetFile, proposal.NewContent); err != nil {
				log.Printf("  Channel %d: apply failed: %v", channel, err)
				mu.Lock()
				results = append(results, ChannelResult{
					Channel: channel, Status: "crash",
					Error: err, Worktree: wt, Description: proposal.Description,
				})
				mu.Unlock()
				return
			}

			// Commit in worktree
			commitMsg := fmt.Sprintf("autoresearch iter %d ch%d: %s", iteration, channel, proposal.Description)
			commit, err := o.gitOps.CommitIn(wt.Path, commitMsg)
			if err != nil {
				log.Printf("  Channel %d: commit failed: %v", channel, err)
				mu.Lock()
				results = append(results, ChannelResult{
					Channel: channel, Status: "crash",
					Error: err, Worktree: wt, Description: proposal.Description,
				})
				mu.Unlock()
				return
			}

			// Run experiment in worktree
			expRunner := runner.New(o.cfg.RunCommand, o.cfg.Script, o.cfg.Timeout, wt.Path)
			o.sendEvent(loop.Event{
				Type: "running", Iteration: iteration, Channel: channel,
				Description: proposal.Description,
			})
			expResult := expRunner.RunIn(ctx, wt.Path)

			cr := ChannelResult{
				Channel:     channel,
				Worktree:    wt,
				Duration:    expResult.Duration,
				Commit:      commit,
				Description: proposal.Description,
				Fingerprint: fp,
			}

			if expResult.Crashed() {
				cr.Status = "crash"
				cr.Error = expResult.Err
			} else {
				metricVal, err := parser.Parse(expResult.Output)
				if err != nil {
					cr.Status = "crash"
					cr.Error = err
				} else {
					cr.MetricValue = metricVal
					if parser.IsBetter(metricVal, bestMetric) {
						cr.Status = "keep"
					} else {
						cr.Status = "discard"
					}
				}
			}

			mu.Lock()
			results = append(results, cr)
			mu.Unlock()

			log.Printf("  Channel %d: %s (%.6f) - %s", channel, cr.Status, cr.MetricValue, proposal.Description)
		}(ch)
	}

	wg.Wait()

	// Sort by metric (best first)
	sort.Slice(results, func(i, j int) bool {
		if parser.Direction() == "maximize" {
			return results[i].MetricValue > results[j].MetricValue
		}
		return results[i].MetricValue < results[j].MetricValue
	})

	return results
}

func (o *Orchestrator) sendEvent(ev loop.Event) {
	select {
	case o.events <- ev:
	default:
	}
}

// writeToOB1 writes an experiment result to OpenBrain (best-effort).
func (o *Orchestrator) writeToOB1(ctx context.Context, r results.Result) {
	if o.ob1Client == nil {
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
		Branch:      o.cfg.Branch,
		Timestamp:   r.Timestamp,
	}
	if err := o.ob1Client.WriteExperimentResult(ctx, entry); err != nil {
		log.Printf("ob1: failed to write result: %v", err)
	}
}

func (o *Orchestrator) printSummary(bestMetric float64) {
	allResults, _ := o.resLog.ReadAll()
	stats := results.ComputeStats(allResults, o.cfg.Direction)

	fmt.Println("\n--- autoresearch parallel summary ---")
	fmt.Printf("Total experiments: %d\n", stats.Total)
	fmt.Printf("Kept: %d | Discarded: %d | Crashed: %d\n", stats.Kept, stats.Discarded, stats.Crashed)
	fmt.Printf("Keep rate: %.1f%%\n", stats.KeepRate*100)
	fmt.Printf("Best %s: %.6f\n", o.cfg.Metric, bestMetric)
	if stats.Total > 1 {
		fmt.Printf("Baseline: %.6f\n", stats.BaselineMetric)
		fmt.Printf("Total improvement: %.6f (%.2f%%)\n", stats.Improvement, stats.ImprovementPct*100)
	}
}
