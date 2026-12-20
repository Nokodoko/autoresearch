package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/n0ko/autoresearch/internal/config"
	"github.com/n0ko/autoresearch/internal/git"
	"github.com/n0ko/autoresearch/internal/guardrails"
	"github.com/n0ko/autoresearch/internal/llm"
	"github.com/n0ko/autoresearch/internal/loop"
	"github.com/n0ko/autoresearch/internal/marketing"
	"github.com/n0ko/autoresearch/internal/metrics"
	"github.com/n0ko/autoresearch/internal/ob1"
	"github.com/n0ko/autoresearch/internal/parallel"
	"github.com/n0ko/autoresearch/internal/resident"
	"github.com/n0ko/autoresearch/internal/results"
	"github.com/n0ko/autoresearch/internal/runner"
	"github.com/n0ko/autoresearch/internal/supervise"
	"github.com/n0ko/autoresearch/internal/tui"
	"github.com/spf13/cobra"
)

var version = "0.2.0"

func main() {
	rootCmd := &cobra.Command{
		Use:     "autoresearch",
		Short:   "Self-improving optimization loop",
		Long:    "autoresearch wraps any experiment script and iteratively optimizes a scalar metric using LLM-proposed code changes.",
		Version: version,
	}

	// --- run command ---
	var runCfgPath string
	runCmd := &cobra.Command{
		Use:   "run",
		Short: "Execute the optimization loop",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runLoop(cmd, runCfgPath)
		},
	}
	runFlags := runCmd.Flags()
	runFlags.StringP("script", "s", "", "Path to experiment script (required)")
	runFlags.StringP("metric", "m", "", "Metric name to parse from output (required)")
	runFlags.StringP("branch", "b", "", "Git branch for experiments")
	runFlags.IntP("iterations", "i", 0, "Max iterations (0 = unlimited)")
	runFlags.Float64P("threshold", "t", 0.0, "Min improvement to commit")
	runFlags.Bool("second-opinion", false, "Re-measure a candidate before keeping it (second-opinion adoption re-check)")
	runFlags.IntP("parallel", "p", config.DefaultParallel, "Parallel experiment channels")
	runFlags.Duration("timeout", config.DefaultTimeout, "Max time per experiment")
	runFlags.String("llm-backend", config.DefaultLLMBackend, "LLM provider: claude, openai, llamacpp, claude-cli")
	runFlags.String("llm-model", "", "Model name/path")
	runFlags.String("direction", config.DefaultDirection, "Optimization direction: minimize or maximize")
	runFlags.String("target-file", "", "File the LLM should modify")
	runFlags.StringVarP(&runCfgPath, "config", "c", "", "Path to config file")
	runFlags.Bool("no-tui", false, "Disable TUI dashboard")
	runFlags.String("run-command", "", "Command to run the script")
	runFlags.Bool("dry-run", false, "Propose changes but don't execute")
	runFlags.Bool("always-on", false, "Run forever: restart on exit, heartbeat, stop-file kill switch, per-tick budget")
	runFlags.Duration("tick-budget", 0, "Wall-clock cap per always-on tick (0 = config default)")
	runFlags.Duration("restart-delay", 0, "Pause between always-on ticks (0 = config default)")
	runFlags.Int("max-restarts", 0, "Max always-on restarts (0 = unlimited)")

	// --- init command ---
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize .autoresearch/ directory",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runInit()
		},
	}

	// --- status command ---
	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Show current experiment status",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runStatus()
		},
	}

	// --- results command ---
	resultsCmd := &cobra.Command{
		Use:   "results",
		Short: "Show experiment results",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runResults(cmd)
		},
	}
	resultsCmd.Flags().IntP("last", "n", 10, "Show last N results")
	resultsCmd.Flags().Bool("best", false, "Show best result only")
	resultsCmd.Flags().String("export", "", "Export format: json, csv, tsv")

	// --- marketing command (drafts-only loop, G6) ---
	var mktCfgPath string
	marketingCmd := &cobra.Command{
		Use:   "marketing",
		Short: "Run the marketing draft loop (produces drafts for human review; never publishes)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runMarketing(cmd, mktCfgPath)
		},
	}
	mktFlags := marketingCmd.Flags()
	mktFlags.String("channel", "", "Marketing channel (default from config)")
	mktFlags.IntP("iterations", "i", 0, "Max drafts to generate (0 = config/unlimited)")
	mktFlags.String("llm-backend", "", "LLM provider: claude, openai, llamacpp, claude-cli")
	mktFlags.String("llm-model", "", "Model name/path")
	mktFlags.Bool("always-on", false, "Run forever: restart on exit, heartbeat, stop-file kill switch")
	mktFlags.Duration("tick-budget", 0, "Wall-clock cap per always-on tick")
	mktFlags.Duration("restart-delay", 0, "Pause between always-on ticks")
	mktFlags.Int("max-restarts", 0, "Max always-on restarts (0 = unlimited)")
	mktFlags.StringVarP(&mktCfgPath, "config", "c", "", "Path to config file")

	// --- drafts command (view the marketing draft store) ---
	draftsCmd := &cobra.Command{
		Use:   "drafts",
		Short: "Show marketing drafts awaiting human review",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDrafts(cmd)
		},
	}
	draftsCmd.Flags().String("status", "", "Filter by status: pending_review, approved, rejected")
	draftsCmd.Flags().IntP("last", "n", 20, "Show last N drafts")

	// --- serve command (resident stateful loop, B2 option B) ---
	var serveCfgPath string
	serveCmd := &cobra.Command{
		Use:   "serve",
		Short: "Run as a resident server: build the loop once, answer prompts over a unix socket",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runServe(cmd, serveCfgPath)
		},
	}
	serveFlags := serveCmd.Flags()
	serveFlags.StringP("script", "s", "", "Path to experiment script (required)")
	serveFlags.StringP("metric", "m", "", "Metric name to parse from output (required)")
	serveFlags.StringP("branch", "b", "", "Git branch for experiments")
	serveFlags.String("socket", "", "Unix socket path (0 = config default)")
	serveFlags.String("llm-backend", "", "LLM provider: claude, openai, llamacpp")
	serveFlags.String("llm-model", "", "Model name/path")
	serveFlags.StringVarP(&serveCfgPath, "config", "c", "", "Path to config file")
	serveFlags.Bool("eval-channel", false, "Record method-visible X and sealed held-out Y feedback per iteration")

	rootCmd.AddCommand(runCmd, initCmd, statusCmd, resultsCmd, marketingCmd, draftsCmd, serveCmd)

	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

func runLoop(cmd *cobra.Command, cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	// Override config with flags (flags take precedence)
	flags := cmd.Flags()
	if v, _ := flags.GetString("script"); v != "" {
		cfg.Script = v
	}
	if v, _ := flags.GetString("metric"); v != "" {
		cfg.Metric = v
		if cfg.MetricPattern == "" {
			cfg.MetricPattern = fmt.Sprintf(config.DefaultMetricPatternTemplate, v)
		}
	}
	if v, _ := flags.GetString("branch"); v != "" {
		cfg.Branch = v
	}
	if flags.Changed("iterations") {
		cfg.Iterations, _ = flags.GetInt("iterations")
	}
	if flags.Changed("threshold") {
		cfg.Threshold, _ = flags.GetFloat64("threshold")
	}
	if v, _ := flags.GetBool("second-opinion"); v {
		cfg.SecondOpinion = true
	}
	if flags.Changed("parallel") {
		cfg.Parallel, _ = flags.GetInt("parallel")
	}
	if flags.Changed("timeout") {
		cfg.Timeout, _ = flags.GetDuration("timeout")
	}
	if v, _ := flags.GetString("llm-backend"); flags.Changed("llm-backend") {
		cfg.LLMBackend = v
	}
	if v, _ := flags.GetString("llm-model"); v != "" {
		cfg.LLMModel = v
	}
	if v, _ := flags.GetString("direction"); flags.Changed("direction") {
		cfg.Direction = v
	}
	if v, _ := flags.GetString("target-file"); v != "" {
		cfg.TargetFile = v
	}
	if v, _ := flags.GetBool("no-tui"); v {
		cfg.TUI = false
		cfg.NoTUI = true
	}
	if v, _ := flags.GetString("run-command"); v != "" {
		cfg.RunCommand = v
	}
	if v, _ := flags.GetBool("dry-run"); v {
		cfg.DryRun = true
	}
	if v, _ := flags.GetBool("always-on"); v {
		cfg.AlwaysOn = true
	}
	if flags.Changed("tick-budget") {
		cfg.TickBudget, _ = flags.GetDuration("tick-budget")
	}
	if flags.Changed("restart-delay") {
		cfg.RestartDelay, _ = flags.GetDuration("restart-delay")
	}
	if flags.Changed("max-restarts") {
		cfg.MaxRestarts, _ = flags.GetInt("max-restarts")
	}

	// Default branch name with timestamp
	if cfg.Branch == "" {
		cfg.Branch = fmt.Sprintf("autoresearch/%s", time.Now().Format("20060102-150405"))
	}

	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := cfg.EnsureDirs(); err != nil {
		return err
	}

	// Set up context with signal handling
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		fmt.Println("\nReceived shutdown signal, finishing current experiment...")
		cancel()
	}()

	// runOnce builds a fresh set of components and runs one tick of the loop.
	// In always-on mode the supervisor calls it again after each tick, so a
	// restart starts from clean state (fresh baseline, fresh best metric) rather
	// than resuming a possibly-corrupted in-memory engine.
	runOnce := func(ctx context.Context) error {
		return runOnce(cfg, ctx)
	}

	if cfg.AlwaysOn {
		sup := supervise.New(supervise.Options{
			HeartbeatPath: cfg.HeartbeatPath,
			StopPath:      cfg.StopPath,
			TickBudget:    cfg.TickBudget,
			RestartDelay:  cfg.RestartDelay,
			MaxRestarts:   cfg.MaxRestarts,
		})
		fmt.Printf("always-on: heartbeat=%s stop=%s tick_budget=%s restart_delay=%s max_restarts=%d\n",
			cfg.HeartbeatPath, cfg.StopPath, cfg.TickBudget, cfg.RestartDelay, cfg.MaxRestarts)
		return sup.Run(ctx, runOnce)
	}

	return runOnce(ctx)
}

// engineBundle is the assembled single-threaded loop plus the collaborators a
// caller may need (the parallel orchestrator wants gitOps and ob1Client). The
// caller owns resLog and must Close it.
type engineBundle struct {
	engine    *loop.Engine
	resLog    *results.Log
	gitOps    *git.Ops
	ob1Client *ob1.Client
}

// buildEngine constructs the loop components. It is shared by runOnce (single
// tick) and runServe (resident) so the two never drift in how an engine is
// assembled.
func buildEngine(cfg *config.Config, ctx context.Context) (*engineBundle, error) {
	gitOps := git.NewOps(cfg.WorkDir)
	resLog, err := results.NewLog(cfg.ResultsLog)
	if err != nil {
		return nil, fmt.Errorf("initializing results log: %w", err)
	}

	metricParser := metrics.NewParser(cfg.MetricPattern, cfg.Direction)
	expRunner := runner.New(cfg.RunCommand, cfg.Script, cfg.Timeout, cfg.WorkDir)
	guard := guardrails.New(cfg)

	provider, err := llm.NewProvider(cfg)
	if err != nil {
		resLog.Close()
		return nil, fmt.Errorf("initializing LLM provider: %w", err)
	}

	var ob1Client *ob1.Client
	if cfg.OB1URL != "" {
		ob1Client = ob1.NewClient(cfg.OB1URL, cfg.OB1APIKey, cfg.Branch)
		if err := ob1Client.Ping(ctx); err != nil {
			fmt.Printf("Warning: OpenBrain (ob1) unreachable at %s: %v\n", cfg.OB1URL, err)
			fmt.Println("Continuing without ob1 integration.")
			ob1Client = nil
		} else {
			fmt.Printf("Connected to OpenBrain at %s\n", cfg.OB1URL)
		}
	}

	return &engineBundle{
		engine:    loop.NewEngine(cfg, gitOps, resLog, metricParser, expRunner, provider, guard, ob1Client),
		resLog:    resLog,
		gitOps:    gitOps,
		ob1Client: ob1Client,
	}, nil
}

// runOnce constructs the loop components and runs a single tick.
func runOnce(cfg *config.Config, ctx context.Context) error {
	b, err := buildEngine(cfg, ctx)
	if err != nil {
		return err
	}
	defer b.resLog.Close()
	engine := b.engine

	// Run parallel or single-threaded
	if cfg.Parallel > 1 {
		orch := parallel.NewOrchestrator(cfg, engine, b.gitOps, b.resLog, b.ob1Client)
		if cfg.TUI {
			app := tui.NewApp(cfg, orch.Events())
			return app.RunWithOrchestrator(ctx, orch)
		}
		return orch.Run(ctx)
	}

	// Single-threaded mode
	if cfg.TUI {
		app := tui.NewApp(cfg, engine.Events())
		return app.RunWithEngine(ctx, engine)
	}
	return engine.Run(ctx)
}

// runServe runs the loop as a resident server: it builds the engine once,
// prepares it (baseline + dedupe seed), then answers prompts over a unix
// socket. Because the engine is built once and never rebuilt, its live state
// (bestMetric, dedupe index) survives across prompts — the property that
// distinguishes this from a cold-start exec. Resident mode is single-threaded
// (Parallel forced to 1): the busy guard makes the engine single-owner, and
// the parallel orchestrator has its own lifecycle that does not fit a
// one-handler-at-a-time server.
func runServe(cmd *cobra.Command, cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	flags := cmd.Flags()
	if v, _ := flags.GetString("script"); v != "" {
		cfg.Script = v
	}
	if v, _ := flags.GetString("metric"); v != "" {
		cfg.Metric = v
		if cfg.MetricPattern == "" {
			cfg.MetricPattern = fmt.Sprintf(config.DefaultMetricPatternTemplate, v)
		}
	}
	if v, _ := flags.GetString("branch"); v != "" {
		cfg.Branch = v
	}
	if v, _ := flags.GetString("socket"); v != "" {
		cfg.ResidentSock = v
	}
	if v, _ := flags.GetString("llm-backend"); v != "" {
		cfg.LLMBackend = v
	}
	if v, _ := flags.GetString("llm-model"); v != "" {
		cfg.LLMModel = v
	}
	if v, _ := flags.GetBool("eval-channel"); v {
		cfg.EvalChannel = true
	}
	cfg.Resident = true
	cfg.Parallel = 1

	if cfg.Branch == "" {
		cfg.Branch = fmt.Sprintf("autoresearch/%s", time.Now().Format("20060102-150405"))
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := cfg.EnsureDirs(); err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		fmt.Println("\nReceived shutdown signal, closing resident server...")
		cancel()
	}()

	b, err := buildEngine(cfg, ctx)
	if err != nil {
		return err
	}
	defer b.resLog.Close()

	if err := b.engine.Prepare(ctx); err != nil {
		return fmt.Errorf("resident prepare: %w", err)
	}
	if cfg.EvalChannel {
		b.engine.EnableEvalChannel()
	}

	handler := func(ctx context.Context, req resident.Request) (string, error) {
		switch req.Prompt {
		case "status", "best", "":
			return b.engine.Status(), nil
		case "eval":
			// Retention/diagnostics surface: it reads the sealed Y channel and
			// is answered to the caller, never fed back to the method.
			return b.engine.EvalReport(), nil
		default:
			if err := b.engine.Step(ctx); err != nil {
				return "", fmt.Errorf("iteration failed: %w", err)
			}
			return "stepped; " + b.engine.Status(), nil
		}
	}

	srv, err := resident.NewServer(cfg.ResidentSock, handler)
	if err != nil {
		return err
	}
	if err := srv.Listen(); err != nil {
		return err
	}
	defer srv.Close()
	fmt.Printf("resident: listening on %s (engine prepared: %s)\n", cfg.ResidentSock, b.engine.Status())
	return srv.Serve(ctx)
}

// runMarketing runs the marketing draft loop. It builds an LLM-backed generator,
// a draft store, and the loop engine, then runs it (optionally supervised). The
// loop only ever writes drafts with status pending_review; nothing here publishes.
func runMarketing(cmd *cobra.Command, cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	flags := cmd.Flags()
	if v, _ := flags.GetString("channel"); v != "" {
		cfg.MarketingChannel = v
	}
	if flags.Changed("iterations") {
		cfg.Iterations, _ = flags.GetInt("iterations")
	}
	if v, _ := flags.GetString("llm-backend"); v != "" {
		cfg.LLMBackend = v
	}
	if v, _ := flags.GetString("llm-model"); v != "" {
		cfg.LLMModel = v
	}
	if v, _ := flags.GetBool("always-on"); v {
		cfg.AlwaysOn = true
	}
	if flags.Changed("tick-budget") {
		cfg.TickBudget, _ = flags.GetDuration("tick-budget")
	}
	if flags.Changed("restart-delay") {
		cfg.RestartDelay, _ = flags.GetDuration("restart-delay")
	}
	if flags.Changed("max-restarts") {
		cfg.MaxRestarts, _ = flags.GetInt("max-restarts")
	}

	if err := cfg.EnsureDirs(); err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		fmt.Println("\nReceived shutdown signal, finishing current draft...")
		cancel()
	}()

	runOnce := func(ctx context.Context) error {
		return runMarketingOnce(cfg, ctx)
	}

	if cfg.AlwaysOn {
		sup := supervise.New(supervise.Options{
			HeartbeatPath: cfg.HeartbeatPath,
			StopPath:      cfg.StopPath,
			TickBudget:    cfg.TickBudget,
			RestartDelay:  cfg.RestartDelay,
			MaxRestarts:   cfg.MaxRestarts,
		})
		fmt.Printf("marketing always-on: heartbeat=%s stop=%s drafts=%s\n",
			cfg.HeartbeatPath, cfg.StopPath, cfg.DraftsFile)
		return sup.Run(ctx, runOnce)
	}
	return runOnce(ctx)
}

// runMarketingOnce builds fresh marketing components and runs one tick.
func runMarketingOnce(cfg *config.Config, ctx context.Context) error {
	provider, err := llm.NewProvider(cfg)
	if err != nil {
		return fmt.Errorf("initializing LLM provider: %w", err)
	}

	store := marketing.NewDraftStore(cfg.DraftsFile)
	guard := guardrails.New(cfg)

	var ob1Client *ob1.Client
	if cfg.OB1URL != "" {
		ob1Client = ob1.NewClient(cfg.OB1URL, cfg.OB1APIKey, "marketing")
		if err := ob1Client.Ping(ctx); err != nil {
			fmt.Printf("Warning: OpenBrain (ob1) unreachable at %s: %v\n", cfg.OB1URL, err)
			ob1Client = nil
		}
	}

	gen := marketing.NewLLMGenerator(provider)
	engine := marketing.NewEngine(gen, store, guard, ob1Client, cfg.MarketingChannel)

	// Stream events so the operator sees each draft/skip as it happens.
	done := make(chan struct{})
	go func() {
		for ev := range engine.Events() {
			switch ev.Type {
			case "draft":
				fmt.Printf("draft #%d [%s] %q -> %s (pending review)\n", ev.Iteration, ev.Channel, ev.Title, cfg.DraftsFile)
			case "skip":
				fmt.Printf("skip #%d [%s] (dedupe)\n", ev.Iteration, ev.Channel)
			case "error":
				fmt.Printf("error #%d: %s\n", ev.Iteration, ev.Error)
			}
		}
		close(done)
	}()

	err = engine.Run(ctx)
	<-done
	return err
}

// runDrafts prints the marketing draft store, optionally filtered by status.
func runDrafts(cmd *cobra.Command) error {
	cfg, err := config.Load("")
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	store := marketing.NewDraftStore(cfg.DraftsFile)
	drafts, err := store.ReadAll()
	if err != nil {
		return fmt.Errorf("reading drafts: %w", err)
	}

	statusFilter, _ := cmd.Flags().GetString("status")
	last, _ := cmd.Flags().GetInt("last")

	var shown []marketing.Draft
	for _, d := range drafts {
		if statusFilter != "" && string(d.Status) != statusFilter {
			continue
		}
		shown = append(shown, d)
	}
	if last > 0 && last < len(shown) {
		shown = shown[len(shown)-last:]
	}

	if len(shown) == 0 {
		fmt.Println("No drafts.")
		return nil
	}

	for _, d := range shown {
		fmt.Printf("#%-4d %-14s [%s] %s\n", d.Iteration, d.Status, d.Channel, d.Title)
		fmt.Printf("      id=%s  %s\n", d.ID, d.Timestamp.Format(time.RFC3339))
	}
	fmt.Printf("\n%d draft(s). Approve/reject by editing status in %s (a human action; the loop never does this).\n",
		len(shown), cfg.DraftsFile)
	return nil
}

func runInit() error {
	cfg := &config.Config{}
	cfg.WorkDir, _ = os.Getwd()
	cfg.ConfigDir = config.DefaultConfigDir
	cfg.WorktreeDir = config.DefaultWorktreeDir

	if err := cfg.EnsureDirs(); err != nil {
		return err
	}

	// Write default config
	defaultConfig := `# autoresearch configuration
script: ""           # Path to experiment script (required)
metric: ""           # Metric name to parse from output (required)
direction: minimize  # minimize or maximize
branch: ""           # Git branch (auto-generated if empty)
run_command: ""      # Command prefix (e.g., "uv run", "python")
target_file: ""      # File the LLM modifies (auto-detect if empty)

# Execution
iterations: 0        # 0 = unlimited
threshold: 0.0       # Min improvement to commit
parallel: 5          # Parallel experiment channels
timeout: 10m         # Max time per experiment

# LLM
llm_backend: claude  # claude, openai, llamacpp
llm_model: ""        # Empty = provider default
llm_temperature: 0.7

# Guard rails
max_consecutive_failures: 10
max_total_crashes: 20

# TUI
tui: true

# OpenBrain integration (optional)
# ob1_url: "http://localhost:8200"  # uncomment to enable
# ob1_api_key: ""                    # or set AUTORESEARCH_OB1_API_KEY env var
`
	cfgPath := config.DefaultConfigFile
	if _, err := os.Stat(cfgPath); err == nil {
		fmt.Printf("Config already exists at %s\n", cfgPath)
		return nil
	}
	if err := os.WriteFile(cfgPath, []byte(defaultConfig), 0o644); err != nil {
		return fmt.Errorf("writing default config: %w", err)
	}

	fmt.Printf("Initialized .autoresearch/ directory\n")
	fmt.Printf("  Config: %s\n", cfgPath)
	fmt.Printf("  Results: %s (created on first run)\n", config.DefaultResultsFile)
	fmt.Printf("  Worktrees: %s/\n", config.DefaultWorktreeDir)
	return nil
}

func runStatus() error {
	cfg, err := config.Load("")
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	resLog, err := results.NewLog(cfg.ResultsLog)
	if err != nil {
		return fmt.Errorf("opening results log: %w", err)
	}
	defer resLog.Close()

	all, err := resLog.ReadAll()
	if err != nil {
		return fmt.Errorf("reading results: %w", err)
	}

	if len(all) == 0 {
		fmt.Println("No experiments have been run yet.")
		return nil
	}

	stats := results.ComputeStats(all, cfg.Direction)
	fmt.Printf("Experiments: %d total (%d keep, %d discard, %d crash)\n",
		stats.Total, stats.Kept, stats.Discarded, stats.Crashed)
	fmt.Printf("Keep rate: %.1f%%\n", stats.KeepRate*100)
	fmt.Printf("Best %s: %.6f\n", all[0].MetricName, stats.BestMetric)
	if stats.Total > 1 {
		fmt.Printf("Baseline: %.6f\n", all[0].MetricValue)
		fmt.Printf("Improvement: %.6f (%.2f%%)\n", stats.Improvement, stats.ImprovementPct*100)
	}
	return nil
}

func runResults(cmd *cobra.Command) error {
	cfg, err := config.Load("")
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	resLog, err := results.NewLog(cfg.ResultsLog)
	if err != nil {
		return fmt.Errorf("opening results log: %w", err)
	}
	defer resLog.Close()

	showBest, _ := cmd.Flags().GetBool("best")
	last, _ := cmd.Flags().GetInt("last")

	if showBest {
		best, err := resLog.BestResult(cfg.Direction)
		if err != nil {
			return err
		}
		fmt.Printf("#%d  %s  %.6f  %s\n", best.Iteration, best.Status, best.MetricValue, best.Description)
		return nil
	}

	all, err := resLog.ReadAll()
	if err != nil {
		return err
	}

	start := 0
	if last > 0 && last < len(all) {
		start = len(all) - last
	}

	for _, r := range all[start:] {
		fmt.Printf("#%-4d %-8s %.6f  %s\n", r.Iteration, r.Status, r.MetricValue, r.Description)
	}
	return nil
}
