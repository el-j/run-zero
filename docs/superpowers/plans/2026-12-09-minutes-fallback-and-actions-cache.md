# Minutes-aware runner mode and local Actions cache — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** run-zero takes GitHub-hosted-label jobs of private repos only when Actions minutes are low (or the user forces it), switchable from CLI and dashboard, with a local `actions/cache` and a guarantee that no job is ever left stale.

**Architecture:** A pure decision function (`pkg/routing`) runs in the scaler before the existing `scheduling.Plan` container-vs-VM policy. "Take" spawns an ephemeral runner that also carries the hosted label (e.g. `ubuntu-latest`); "Leave" spawns nothing. Every queued job is re-decided every cycle, with a grace timer that flips an un-picked Leave job to Take. Mode and threshold live in `pkg/settings` (persisted to `.env`), exposed via `/api/settings`, the CLI and the Settings panel.

**Tech Stack:** Go (`pkg/daemon`, `pkg/github`, `pkg/settings`, `pkg/api`, `cmd/runzero`), TypeScript web UI (`web/src`), docker-compose.

**Spec:** `docs/superpowers/specs/2026-12-09-minutes-fallback-and-actions-cache-design.md`

## Global Constraints

- No workflow edits, no `vars.*` in `runs-on`; workflows stay `runs-on: ubuntu-latest`.
- Modes: `auto` (default), `zero`, `github`. Env/settings names: `RUNNER_MODE`, `MINUTES_THRESHOLD`, `MINUTES_ON_UNKNOWN` (`take` default | `leave`), `MINUTES_MARGIN_PERCENT` (default 10), `LEAVE_GRACE` seconds (default 90), `IDLE_TTL` seconds (default 300).
- Private repos only in `auto`; public repos are Left unless mode is `zero`.
- Jobs with only self-hosted labels are always taken (unchanged behaviour).
- `scheduling.Backend` (container vs VM) is not modified.
- A busy runner is never stopped by a mode change.
- Coding conventions: tests beside code, table tests, mutation tests for new packages, no AI attribution in commits.

## Review Focus

- Billing endpoint returns 403/404 or the account is on a plan with no included minutes: must hit `MINUTES_ON_UNKNOWN`, not crash (Task 2, 4).
- Minutes hit zero while a Leave job is already queued: it must be taken within `LEAVE_GRACE` (Task 5).
- Mode switched to `github` while jobs are queued/running: queued ones are Left, running ones finish (Task 5).
- Autoscaler restarts mid-queue: decisions rebuild from GitHub, no job orphaned (Task 5).
- A spawned runner loses the label race and idles: reaped after `IDLE_TTL`, dashboard shows idle (Task 5).
- Cache key collision between two repos: must not cross-read (Task 8).

---

### Task 1: Spike — verify the label-claim mechanism (gates everything)

**Files:**
- Create: `docs/superpowers/spikes/2026-12-09-label-claim.md` (results)

- [ ] **Step 1:** On a throwaway private repo with `runs-on: ubuntu-latest`, register a self-hosted runner with labels `self-hosted,ubuntu-latest`, dispatch the workflow, record which pool takes it with minutes available and with the runner offline.
- [ ] **Step 2:** With a $0 spending limit and minutes exhausted, dispatch again with the runner online, then with it offline; record whether the job waits or fails and how fast.
- [ ] **Step 3:** Set the cache URL environment on that runner and record whether `actions/cache@v4` and `actions/setup-node` caching hit a local cache server.
- [ ] **Step 4:** Write the results and a go/no-go. **If steps 1 or 2 fail, stop and return to the user.** Commit the note.

### Task 2: Billing source and minutes model

**Files:**
- Modify: `pkg/github/registration.go` (`GetActionsBilling`), `pkg/state/models.go` (`ActionsBilling`)
- Test: `pkg/github/registration_test.go`

**Interfaces:**
- Produces: `state.ActionsBilling` gains `MinutesRemaining int`, `AsOf time.Time`, `Source string`; `(*Client).GetActionsBilling(ctx, owner, org) (*state.ActionsBilling, error)` unchanged signature.

- [ ] **Step 1:** Failing tests: `TestGetActionsBilling_NewEndpoint`, `TestGetActionsBilling_FallsBackToLegacy` (new endpoint 404 → legacy used), `TestGetActionsBilling_RemainingFloorsAtZero`, `TestGetActionsBilling_BothFail_ReturnsError`.
- [ ] **Step 2:** Run `go test ./pkg/github -run GetActionsBilling` → FAIL.
- [ ] **Step 3:** Implement: try the current billing usage endpoint, fall back to `/settings/billing/actions`; `MinutesRemaining = max(0, Included - Used)`; set `AsOf` and `Source`.
- [ ] **Step 4:** Tests PASS. Commit `feat(github): normalise Actions billing, add new endpoint with legacy fallback`.

### Task 3: Decision function

**Files:**
- Create: `pkg/routing/routing.go`, `pkg/routing/doc.go`
- Test: `pkg/routing/routing_test.go`, `pkg/routing/mutation_test.go`

**Interfaces:**
- Produces:
  ```go
  type Mode string // ModeAuto, ModeZero, ModeGitHub
  type Policy struct {
      Mode Mode; Threshold, MarginPercent int; OnUnknown string
      Billing *state.ActionsBilling; Now time.Time; BillingMaxAge time.Duration
      WasZero bool // previous decision, for hysteresis
  }
  type Job struct { Private bool; Labels []string }
  type Decision struct { Take bool; HostedLabel string; Reason string }
  func Decide(p Policy, j Job) Decision
  func HostedLabel(labels []string) string // "" when none of ubuntu-*/macos-*/windows-*
  ```

- [ ] **Step 1:** Failing table tests `TestDecide`: each mode; `auto` at `remaining == threshold` (Take) and `threshold+1` (Leave); hysteresis (`WasZero` stays Take until `> threshold + margin`); public repo Left in `auto`, Taken in `zero`; self-hosted-only labels always Take; nil/stale billing follows `OnUnknown` with reason `billing-unknown`; every Decision has a non-empty `Reason`.
- [ ] **Step 2:** Run → FAIL. **Step 3:** Implement. **Step 4:** PASS, plus mutation test file mirroring other packages. Commit `feat(routing): minutes-aware take/leave decision`.

### Task 4: Config, settings, API

**Files:**
- Modify: `pkg/config/types.go`, `pkg/config/config.go`, `pkg/config/validation_test.go`, `pkg/settings/manager.go`, `pkg/api/handlers_settings.go`, `pkg/api/handlers_settings_apply.go`, `.env.example` (if present), `README.md` env table
- Test: `pkg/config/*_test.go`, `pkg/settings/settings_test.go`, `pkg/api/settings_test.go`

**Interfaces:**
- Consumes: `routing.Mode`.
- Produces: `Config.RunnerMode string`, `MinutesThreshold, MinutesMarginPercent, LeaveGrace, IdleTTL int`, `MinutesOnUnknown string`; `SettingsUpdate.RunnerMode/MinutesThreshold/MinutesOnUnknown *…`; JSON `runner_mode`, `minutes_threshold`, `minutes_on_unknown` in `SettingsPayload`; GET `/api/settings` and `/api/status` expose mode and a `routing` block (`mode`, `minutes_remaining`, `effective` = `github|run-zero`, `billing_ok`).

- [ ] **Step 1:** Failing tests: invalid mode rejected (HTTP 400, config error), negative threshold rejected, value persisted to `.env` and reloaded, subscribers notified, spec drift test passes with the new fields.
- [ ] **Step 2–4:** Implement following the `AutoRouteVM` pattern in each file; default `auto` / threshold 0 / `take`. Run `go test ./pkg/config ./pkg/settings ./pkg/api`. Commit `feat(settings): runner mode and minutes threshold`.

### Task 5: Scaler integration and no-stale guarantees

**Files:**
- Modify: `pkg/daemon/scale_cycle.go` (`collectActiveJobs`, `scaleUp`, `spawnForJob`, `runnerSpec`), `pkg/daemon/autoscaler.go` (billing refresh), `pkg/driver/types.go` (`RunnerSpec.ExtraLabels`), `pkg/driver/docker.go`, VM drivers, `pkg/state/models.go` (`QueuedJob.RouteReason`, `FirstSeenQueued`), `pkg/reaper/*` (idle TTL)
- Create: `pkg/daemon/routing.go` (glue: builds `routing.Policy` from live config + `state` billing, remembers `WasZero`, tracks per-job first-seen)
- Test: `pkg/daemon/routing_test.go`, `pkg/daemon/scale_cycle_test.go`, `pkg/reaper/reaper_test.go`

**Interfaces:**
- Consumes: `routing.Decide`, `Config` fields from Task 4, repo privacy from the GitHub repo listing (add `Private bool` to the repo struct if missing).
- Produces: `(*Scaler).routeJob(job state.QueuedJob, repo string) routing.Decision`; spawned runners carry `Decision.HostedLabel` in `RUNNER_LABELS`; `QueuedJob.RouteReason` shown in the dashboard.

- [ ] **Step 1:** Failing tests, each named for its guarantee:
  - `TestScaleUp_LeaveSpawnsNothing`, `TestScaleUp_TakeAddsHostedLabel`.
  - `TestQueuedJobsAreRedecidedEveryCycle` (flip mode `github`→`zero` with a queued job → runner spawned next cycle).
  - `TestLeaveJobFlipsToTakeAfterGrace` (job queued longer than `LEAVE_GRACE`, minutes now 0).
  - `TestModeChangeNeverStopsBusyRunner`.
  - `TestIdleHostedRunnerReapedAfterIdleTTL` (lost label race).
  - `TestRestartRebuildsDecisionsFromQueue` (new `Scaler` with empty memory, same queued jobs → same decisions, no duplicate runner for a job already served via `runnerServingJob`).
  - `TestInProgressJobWithoutRunnerIsFlaggedStale` (job in progress on GitHub, no runner heartbeat → surfaced; re-run requested through the existing workflow-action API when permitted).
  - `TestUnknownBillingFollowsOnUnknown`.
- [ ] **Step 2:** Run `go test ./pkg/daemon ./pkg/reaper` → FAIL.
- [ ] **Step 3:** Implement. `collectActiveJobs` must also return queued jobs whose labels are hosted labels (today it likely filters on self-hosted; verify and extend). Reuse the #139 stuck-job handling for the stale check; do not add a second mechanism. Billing refresh shortens to 60 s when within 2× threshold.
- [ ] **Step 4:** PASS; run full `go test ./...`. Commit `feat(daemon): route hosted-label jobs by minutes, never leave a job stale`.

### Task 6: CLI

**Files:**
- Create: `cmd/runzero/mode_cmd.go`
- Modify: `cmd/runzero/main.go` (add `case "mode"`)
- Test: `cmd/runzero/mode_cmd_test.go`

**Interfaces:**
- Consumes: `/api/settings` (GET/POST) from Task 4.
- Produces: `func runMode(args []string, stdout, stderr io.Writer) int` — `runzero mode` / `runzero mode status` prints mode, threshold, minutes remaining, effective runner; `runzero mode auto|zero|github`; flags `--threshold N`, `--on-unknown take|leave`, `--api URL` (default from `.env` port), `--config`. Exit 0 ok, 2 bad value, 1 unreachable API (message tells the user the stack is not running).

- [ ] **Step 1:** Failing tests with an `httptest` server: status output, set mode, bad mode → exit 2 and nothing POSTed, unreachable → exit 1.
- [ ] **Step 2–4:** Implement, run `go test ./cmd/runzero`, update `README.md` CLI table. Commit `feat(cli): runzero mode`.

### Task 7: Dashboard

**Files:**
- Modify: `web/src/components/SettingsPanel.ts`, `web/src/components/Header.ts`, `web/src/types/api.ts`, `web/src/render/*` (queue/history rows show `route_reason`)
- Test: `web/src/components/SettingsPanel.test.ts`, `web/src/components/small.test.ts`

**Interfaces:** Consumes `runner_mode`, `minutes_threshold`, `minutes_on_unknown`, `routing` block from Task 4.

- [ ] **Step 1:** Failing tests: Settings panel renders the three-way mode control and threshold input and posts the changed fields only; header chip text `auto · 412 min left · GitHub` / `… · run-zero`; billing-unknown shows a warning chip; reason shown on a queued row.
- [ ] **Step 2–4:** Implement following existing panel patterns; `pnpm test` in `web/`. Commit `feat(webui): runner mode control and minutes status`.

### Task 8: Local Actions cache

**Files:**
- Modify: `docker-compose.yml` (new `actions-cache` service, volume under `HOST_CACHE_DIR`), `pkg/driver/docker.go` and VM drivers (cache env on runners), `pkg/config/*` (`ACTIONS_CACHE_ENABLED`, default on when `CACHE_ENABLED`), `pkg/cache/stats.go` (report its size), `web/src/components/CachePanel.ts`, `mk/cache.mk` (`cache-smoke`)
- Modify: `examples/workflows/runzero-cache-canary.yml` (add an `actions/cache` step with a hit marker)
- Test: `pkg/driver/docker_test.go`, `pkg/cache/cache_test.go`, e2e in `test/e2e`

**Interfaces:** Consumes the server and env names confirmed in Task 1 step 3. Runners get the cache URL env only when `ACTIONS_CACHE_ENABLED`; compose service is optional and off when caching is off.

- [ ] **Step 1:** Failing tests: runner env contains the cache URL when enabled and not when disabled (container and VM specs); stats include the cache dir; **`TestCacheKeysAreRepoScoped`** — two repos with the same key do not read each other's entries (verify against the server's scoping; if it is not scoped, document and add a per-repo key namespace at the runner env level).
- [ ] **Step 2–4:** Implement; `make cache-smoke` covers the new service. E2E: the canary's second run reports a cache hit. Commit `feat(cache): local actions/cache server for run-zero runners`.

### Task 9: Docs and end-to-end proof

**Files:**
- Modify: `README.md`, `website/src/components/docs/DocsCaching.astro`, `ACTIONS_BILLING_HOWTO.md`, `TRACEABILITY.md`
- Test: `make e2e`

- [ ] **Step 1:** Document modes, thresholds, the `ubuntu-latest` label claim and its limits, the billing token permission, the cache behaviour on GitHub vs run-zero.
- [ ] **Step 2:** Run `go test ./...`, `pnpm test` in `web/`, `make e2e`; all green. Fix, do not skip.
- [ ] **Step 3:** Commit `docs: runner mode and actions cache`. Local commits only; ask before pushing (project git flow).

---

## Self-review notes

- Spec coverage: modes/threshold/hysteresis/unknown (T3, T4), billing endpoint (T2), labels and pre-warm (T5; **pre-warm of idle hosted-label runners near threshold is part of T5's `topUpStandby` change**), CLI/UI (T6, T7), cache (T8), no-stale (T5), spike (T1).
- `on_unknown` default `take` is the assistant's call; the user has not yet answered.
