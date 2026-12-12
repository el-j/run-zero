# Minutes-aware runner mode and local Actions cache — design

Date: 2026-12-09 · Status: draft for approval

## Intent

Private-repo workflows should run on GitHub-hosted runners while the account has Actions minutes, and on run-zero only when the minutes are (nearly) gone. The mode must be changeable from the CLI and the dashboard. When run-zero runs a job, `actions/cache` must hit run-zero's own cache, so nothing is downloaded again on every run.

## Hard constraint (from el-j)

**No workflow edits, ever.** No `vars.*` in `runs-on`, no per-repo changes. run-zero decides on its side.

## Goals

- Three modes, one setting: `auto` (default), `zero` (always run-zero), `github` (never run-zero).
- `auto` switches on remaining minutes with a configurable threshold, with hysteresis so it doesn't flap.
- The existing container-vs-VM policy (`pkg/scheduling.Backend`) is untouched and runs *after* the new take-or-leave decision.
- CLI command and dashboard control edit the same persisted setting (`pkg/settings`).
- Dashboard shows mode, remaining minutes, and why the last jobs were taken or left.
- Jobs run by run-zero get Actions cache hits from a local cache server.

## Non-goals

- Editing workflows, or moving a queued job between pools (GitHub does not allow it).
- Cloud-provider autoscaling or billing for minutes.
- Public repos (hosted minutes are free there); they are left to GitHub in `auto`.

## Anti-goals

- A job left to GitHub with no minutes and no runner coming: it must not sit queued or fail while run-zero could have taken it.
- Mode flapping around the threshold.
- Silent fallback when billing cannot be read: unreadable billing must be visible and have a defined behaviour.

## Approaches considered

1. **Claim the hosted label (chosen).** Workflows keep `runs-on: ubuntu-latest`. When run-zero should take a job, it registers its ephemeral runner with the extra label `ubuntu-latest` (alongside `self-hosted,local,<arch>`). When it should not, it spawns nothing and GitHub's pool serves the job. Cost: depends on GitHub assigning a hosted-label job to a self-hosted runner carrying that label, which is unverified (see Spike).
2. **Keep `[self-hosted, local]` workflows and delegate back.** Impossible: only self-hosted runners can run those jobs, and `runs-on` cannot be changed after queueing.
3. **Cancel and re-dispatch under another label.** Needs workflow edits and leaves duplicate runs. Rejected.

Jobs whose labels are already `self-hosted`-only are always taken by run-zero, as today; the mode applies only to jobs asking for a GitHub-hosted label.

## Design

### 1. Decision layer (new `pkg/routing`, runs before `scheduling.Backend`)

`Decide(mode, billing, threshold, job) → {Take|Leave, reason}`

- Job asks for a GitHub-hosted label (`ubuntu-*`, `macos-*`, `windows-*`) and the repo is private → mode applies. Public repo → Leave unless mode `zero`.
- `zero` → Take. `github` → Leave. `auto` → Take if `minutes_remaining <= threshold`, else Leave.
- Hysteresis: switch to run-zero at `<= threshold`; back to GitHub only at `> threshold + margin` (default margin 10% of the plan).
- Billing unknown or stale (older than 3× refresh interval): configurable `on_unknown` = `take` (default, because it never strands a job) or `leave`. Dashboard shows a warning either way.
- Every decision carries a reason string, stored with the job like the existing VM-routing reason.

### 2. Minutes source (`pkg/github/registration.go`)

- The current `/settings/billing/actions` endpoint is being retired by GitHub. Add the newer usage endpoint as primary and keep the old one as fallback; normalise both into `ActionsBilling` plus `MinutesRemaining` (included minus used, floor 0).
- Billing refresh moves to a short interval (default 60 s) while within 2× threshold of switching.
- Mid-month reset is handled by simply re-reading; no local accounting.

### 3. Runner registration

- Labels are set per spawned ephemeral runner (`RUNNER_LABELS` in `pkg/driver/docker.go`, `docker/start.sh`; VM drivers likewise). Add the requested hosted label to that list for Take decisions only.
- Pre-warm: when `auto` is within one threshold-margin of switching, keep `MIN_RUNNERS` idle runners online *with* the hosted label so a job that would otherwise fail on empty minutes finds a runner already present.

### 4. Settings, CLI, dashboard

- New fields in `settings.SettingsUpdate`: `RunnerMode`, `MinutesThreshold`, `MinutesOnUnknown`; persisted to `.env` like the others.
- CLI: `runzero mode [auto|zero|github]`, `runzero mode --threshold N`, `runzero mode status` (talks to the autoscaler's API, so it works against the running stack; rejects bad values with exit code 2).
- Dashboard: a mode switch and threshold field in the Settings panel; a status chip in the header (`auto · 412 min left · GitHub` / `run-zero`); decision reason on queued and history rows. Reuses the existing settings API and `SettingsPanel`.

### 5. Local Actions cache

- Add a cache server to the compose stack speaking the `actions/cache` protocol (v2 Twirp service), backed by a persistent volume on the host cache directory. Choose an existing open-source server rather than writing one; the builder verifies protocol coverage for `actions/cache@v4`+ and `setup-*` built-in caching.
- Point runners at it by setting the cache URL environment in container and VM runners. Applies to all jobs run by run-zero, whatever the mode.
- Jobs that run on GitHub's runners are unaffected and keep GitHub's cache. Cache keys are namespaced per repo so repos cannot read each other's caches.
- Eviction by size and age, shown in the existing Cache panel and `make cache-size`.

### 6. No stale jobs (requirement from el-j: "very important")

A job is *stale* if it is queued or in progress with no runner that can finish it. Guarantees:

- **Every queued job is re-decided every poll** against the current mode and minutes, not only at first sight. A job left to GitHub that is still queued after `LEAVE_GRACE` (default 90 s, i.e. GitHub is not picking it up, e.g. minutes ran out) is flipped to Take. A mode change in the CLI or dashboard applies to already-queued jobs immediately.
- **A runner is never torn down mid-job** by a mode switch; only idle runners are removed.
- **Ephemeral runners that registered but never got a job** (the label race lost to GitHub) are reaped after `IDLE_TTL` (default 5 min) so they cannot sit online forever, and the dashboard shows them as idle, not busy.
- **Run-zero jobs with no heartbeat** (runner gone, job still "in progress" on GitHub) are detected by the reconciler and the run is reported in the dashboard as stale and re-queued via the GitHub re-run-failed-jobs API where allowed; otherwise flagged for the user. Existing stuck-job handling from #139 is reused, not duplicated.
- **Autoscaler restart** rebuilds decisions from GitHub's queue, so nothing depends on in-memory state.
- Tests: mode flips with queued jobs, minutes hitting zero while a Leave job waits, lost label race, killed runner mid-job, restart mid-queue.

## Spike (first task; gates the rest)

On a throwaway private repo with a `runs-on: ubuntu-latest` workflow:

1. Register a runner with labels `self-hosted,ubuntu-latest` and see whether it gets the job when online, and whether GitHub's pool still wins races when both are available.
2. With the account at zero minutes (or a $0 spending limit), see whether a queued `ubuntu-latest` job waits for an online matching runner, or fails first.
3. Confirm the cache server is actually used when the runner's cache URL is overridden.

If step 1 or 2 fails, this design does not work as written and we come back here before building more. No fallback exists that satisfies the no-workflow-edits constraint.

## Testing

- `Decide` table tests: every mode, threshold edges, hysteresis, unknown billing, public vs private, hosted vs self-hosted labels.
- Settings round-trip and validation (CLI + API), including bad values.
- Autoscaler tests: no spawn on Leave, labelled spawn on Take, pre-warm, no flapping across a threshold crossing.
- Billing normalisation tests for both endpoints and their failure modes.
- Web: Settings panel and header chip tests, same pattern as existing `SettingsPanel.test.ts`.
- E2E: extend `make e2e` and the cache canary so the second run hits the local cache.
- Mutation tests for `pkg/routing`, as for the other packages.

## Left to the builder

Which cache server; exact new settings and env names; where the CLI reads the API address; margin default; wording in the UI.

## Open decision for el-j

`on_unknown` default: `take` (my pick; jobs never get stranded, but may use run-zero while minutes remain) or `leave`.
