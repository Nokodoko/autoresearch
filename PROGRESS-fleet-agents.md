# Progress — fleet_agents gap analysis (G1–G6)

Status: G1, G2, G3 implemented + tested (race-clean), **committed** on branch
`feat/fleet-agents-loop` (commit `90e9693`), split cleanly from the operator's
WIP (which remains uncommitted in the working tree). G4 blocked. G5 = no-op
(premise false). G6 not started. Authored 2026-12-19 in session
`1796824509069072111-10161ad6`. Specs live in the icarus tree:
`SPEC/fleet_agents/` and `SPEC/fleet_bus/` (branch `feat/fleet-agents`, worktree
`/home/n0ko/Programs/ai/icarus-wt/fleet-agents`).

## Commit split (done)

The operator's WIP (`internal/llm/provider.go`, `internal/llm/claude_cli.go`, a
`claude-cli` hunk in `config.go`/`main.go`, and a `branchName` `%s/exp-`→`%s-exp-`
change in `orchestrator.go`) was interleaved with my hunks. Split method: stage
purely-mine files whole; for the 3 mixed files, revert only the operator's
identified lines, stage, then restore their working version. Result: commit
`90e9693` contains only my changes; the operator's WIP is still uncommitted in
the working tree and the combined tree builds. NOTE: `internal/results/log.go`
(where I added `Host`/`Fingerprint`) is gitignored (`results/` rule) and NOT
tracked at HEAD — a pre-existing repo property (HEAD's own engine.go imports it),
so a clean clone of this repo does not build regardless of this commit.
(The pre-split working-tree backup under `/tmp/ar-wip-backup/` was removed after
the split was verified; the operator's WIP is intact in the working tree.)

**Gitignore fix (commit `a822355`):** the unanchored `results/` pattern matched
the Go source package `internal/results/` (imported by HEAD's `engine.go`), so a
clean clone did not build. Anchored the repo-root runtime/build dirs (`/results/`,
`/worktrees/`, `/queue/`, `/dev/`, `/build/`, `/dist/`, `/wheels/`) and tracked
`internal/results/`. Verified by cloning `feat/fleet-agents-loop` to a clean dir:
`go build ./...` OK and the four new packages' tests pass from the clone.

## G6 — marketing loop (DONE, commit `5193175`)

New `internal/marketing/` (separate loop, not an autoresearch instance, per the
spec). Reuses `guardrails`, `dedupe`, `host`, `ob1`. Output is **drafts only**.

Safety invariant is structural, not a comment:
- `DraftStore` has no publish/send/post method; `Append` forces
  `StatusPendingReview` so the loop cannot self-approve.
- `TestDraftStoreHasNoOutwardMethod` fails if an outward method is ever added;
  `TestAppendForcesPendingReview` proves self-approval is impossible.
- Dedupe skips copy already in the review queue.

6 tests, `-race` clean. **CLI wiring deferred**: `cmd/autoresearch/main.go`
carries the operator's uncommitted WIP, so a `marketing` subcommand is left for
a clean-tree edit.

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

---

## UPDATE (same session, later) — fleet_bus B-series + resident seat (option B)

The G4/G6 lines above are now STALE. Current state:

**Two branches, two modules** (they cannot import each other — `internal/` is
module-private; `github.com/Nokodoko/icarus` vs `github.com/n0ko/autoresearch`):

- **icarus** worktree `/home/n0ko/Programs/ai/icarus-wt/fleet-agents`, branch
  `feat/fleet-agents`: `683316ee` (B0 task-thread bus) → `4afc1aac` (B2 seat
  registration) → `4365f15c` (step 2 loop client). Package `internal/fleetbus/`.
- **autoresearch** worktree `/home/n0ko/Programs/autoresearch-wt/obs`, branch
  `feat/fleet-agents-obs` (superset of `feat/fleet-agents-loop`): `9930262`
  (observability: marketing/drafts CLI) → `3ead57c` (resident unix-socket
  server) → `f3b4a44` (serve subcommand). Packages `internal/resident/`,
  `internal/marketing/`.

**G6 is DONE** (not "not started"): `internal/marketing/` drafts-only loop,
commit `5193175` on `feat/fleet-agents-loop` (now in obs branch). Safety
invariant enforced structurally + by reflection test (`DraftStore` has no
outward method; Append forces pending_review).

**G4 is UNBLOCKED and mostly DONE via option B** (stateful resident loop, not
cold-start exec). The chain:
- B0: task-bound messaging over coms hub (`internal/fleetbus/bus.go`).
- B2: a loop registers as a named seat with a model pin, heartbeats, answers
  task-bound prompts, deregisters (`internal/fleetbus/seat.go`).
- step 1: `internal/resident/` unix-socket server; busy guard = single-owner
  (a concurrent prompt is refused with ErrBusy, not queued).
- step 1b: `autoresearch serve` builds the engine ONCE, `Prepare`s it, answers
  prompts from LIVE state (`status`/`best`) or runs one `Step` per prompt.
  `Engine.Run` factored into `Prepare`+`Step`. Verified end-to-end (baseline
  runs, socket serves, status prompt returns live best).
- step 2: `internal/fleetbus/loopclient.go` — a Seat's PromptHandler dials the
  resident socket and forwards. Wire contract re-declared (cross-module),
  pinned by `TestLoopClientWireContract`.

**NOT yet done:** no live-hub integration (all seat/client tests use fakes, no
real coms-serve bound to a fleet project); the Step-on-prompt path needs a live
LLM (covered structurally, not by a real iteration-over-socket run); B1 (WS
transport) and B3 (draft/approval human gate on the bus) not built.

**Do NOT `git commit -a` in the autoresearch MAIN checkout** — operator WIP
(provider.go, claude_cli.go, config.go/main.go claude-cli hunks, orchestrator.go
branchName) is uncommitted there. All my work is in the two worktrees above.

## Verify commands (B-series)

```
# icarus side
cd /home/n0ko/Programs/ai/icarus-wt/fleet-agents
go build ./... && go test -race ./internal/fleetbus/
# autoresearch side
cd /home/n0ko/Programs/autoresearch-wt/obs
go build ./... && go test -race ./internal/resident/ ./internal/marketing/
```
