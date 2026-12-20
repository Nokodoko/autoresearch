# Progress — fleet_agents gap analysis (G1–G6)

Status: G1, G2, G3 implemented + tested (race-clean), **uncommitted**. G4 blocked.
G5 = no-op (premise false). G6 not started. Authored 2026-12-19 in session
`1796824509069072111-10161ad6`. Specs live in the icarus tree:
`SPEC/fleet_agents/` and `SPEC/fleet_bus/` (branch `feat/fleet-agents`, worktree
`/home/n0ko/Programs/ai/icarus-wt/fleet-agents`).

## Why uncommitted

This repo carries the operator's own uncommitted WIP (`internal/llm/provider.go`,
`internal/parallel/orchestrator.go`, `internal/llm/claude_cli.go`, and a
`claude-cli` hunk in `config.go`/`main.go`). `orchestrator.go` now mixes the
operator's WIP with my dedupe/host hunks, so a clean commit needs `git add -p`
splitting. Do not `git commit -a`.

## G1 — always-on wrapper (DONE)

New `internal/supervise/` (stdlib-only, 8 tests, `-race` clean):
`Supervisor.Run(ctx, RunFunc)` = restart-on-exit + per-tick wall-clock budget +
stop-file kill switch + max-restarts + atomic heartbeat file. `Now`/`Sleep`
injectable. Wired behind `run --always-on` (+ `--tick-budget`, `--restart-delay`,
`--max-restarts`); component construction moved into `runOnce(cfg, ctx)` so each
tick restarts from clean state. Config: `AlwaysOn`, `TickBudget` (6h),
`RestartDelay` (1m), `MaxRestarts`, `HeartbeatPath`, `StopPath`; always-on forces
TUI off. Verified end-to-end (heartbeat JSON, max-restarts exit).

Note: `ra` (global_harness supervisor) does NOT exist in code — G1 is the
self-contained equivalent; `ra` can adopt it later via the heartbeat/stop files.

## G2 — dedupe (DONE)

New `internal/dedupe/` (9 tests, `-race` clean): `Fingerprint(content)` = SHA-256;
thread-safe `Index` (ShouldSkip/Mark/Seed/Seen). Wired into BOTH loop paths
(`loop/engine.go` single-threaded, `parallel/orchestrator.go` default Parallel=5):
skip a proposal whose content already ran and didn't improve; stamp `Fingerprint`
on every result. `guardrails.RecordSkip()` advances the iteration counter (so a
dedupe-heavy run terminates) but is neither success nor failure.

Soundness (test `TestNeverSkipImprover`): the loop's keep rule already assumes a
single run's metric is deterministic; under that assumption content that didn't
improve a monotonic `bestMetric` can't improve it later, so skipping a prior
non-improver can't skip an improvement. A fingerprint that ever `keep`ed is never
skipped. Pre-dedupe entries (empty fingerprint) are ignored.

## G3 — host-relative metrics (DONE)

New `internal/host/` (3 tests): `Detect()` → cached `Info{Hostname,GPU,ID}` (GPU
via nvidia-smi, best-effort); `SameHost(a,b)` — empty ID never matches.
`results.Result.Host` field (omitempty). `dedupe.Index` is now **host-scoped**
(`NewIndexForHost`); `Seed` ignores other-host + un-stamped results. Both engines
stamp `Host` and build the index with `NewIndexForHost(host.Detect().ID)`.

Closes G2's real hole: a non-improver on host A no longer suppresses the same
content on host B. CAVEAT: the motivating premise (identical content yields a
*different* metric across hosts) is ASSUMED, not measured this session — no
cross-host benchmark was run. The host-scoping is sound regardless (skip decision
depends only on same-host evidence).

Did NOT implement the fuzzy "per-host budget calibration" half of G3 — needs a
calibration benchmark + normalization model not derivable from current code.

## G4 — bus seat (BLOCKED)

Publish kept improvements as `kind:result` on a task thread. Depends on
`fleet_bus`, which is spec-only (no implementation). Blocked until the bus exists.

## G5 — factor the loop core (NO-OP, premise false)

The loop core is ALREADY metric/domain-agnostic. Evidence: grep
`val_bpb|train.py|nanochat|H100|minute|.py|cuda|torch` in `loop/engine.go` → no
matches; all domain values flow through `cfg.*` (Metric, MetricPattern regex,
TargetFile, Script, RunCommand, Direction, Threshold). A second loop (gpu-kernels)
needs only a different config, no code change. `train.py`/`val_bpb` appear only in
`*_test.go` fixtures and README/program.md. No refactor written — that would be
formalism for its own sake.

## G6 — marketing loop (NOT STARTED)

Separate loop (not an autoresearch instance): reuses ob1 memory + guardrail
pattern; metric = channel growth; output = DRAFTS needing human approval.

## Verify commands

```
cd /home/n0ko/Programs/autoresearch
go build ./... && go vet ./...
go test ./internal/supervise/ ./internal/dedupe/ ./internal/host/ \
        ./internal/results/ ./internal/guardrails/ -race
```
