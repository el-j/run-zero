# Spike: can a self-hosted runner claim `ubuntu-latest` jobs? — runbook

Date: 2026-12-09 · Gates Tasks 5 and 8 of `docs/superpowers/plans/2026-12-09-minutes-fallback-and-actions-cache.md`.
Needs a **throwaway private repo** on the account whose minutes run-zero should watch. Nothing here touches your real repos.

## Setup (once)

1. Create a private repo, e.g. `runzero-spike`, with `.github/workflows/spike.yml`:
   ```yaml
   name: spike
   on: workflow_dispatch
   jobs:
     probe:
       runs-on: ubuntu-latest
       steps:
         - run: echo "runner=$RUNNER_NAME os=$RUNNER_OS env=$ImageOS" ; uname -a
   ```
2. Get a short-lived registration token:
   `gh api -X POST repos/<owner>/runzero-spike/actions/runners/registration-token --jq .token`
3. On any Linux host or container (do not use run-zero for this), download the GitHub runner from the repo's Settings → Actions → Runners → New runner page, then:
   `./config.sh --url https://github.com/<owner>/runzero-spike --token <TOKEN> --labels ubuntu-latest --ephemeral --unattended --name spike-1`
   (label `self-hosted` is added automatically). Start it with `./run.sh`, or skip this step for the "runner offline" cases below.

## Experiments (record the result of each in a table at the end of this file)

| # | Minutes available? | Spike runner | Dispatch `spike` | Record |
|---|---|---|---|---|
| A | yes | offline | `gh workflow run spike.yml -R <owner>/runzero-spike` | runs on GitHub (expect) |
| B | yes | online | same, repeat 5 times | which pool takes each job (`runner=` line: `spike-1` vs `GitHub Actions N`) |
| C | no (see below) | offline | same | does it fail fast or queue? message and time |
| D | no | online (start it BEFORE dispatching) | same | does `spike-1` get it? |
| E | no | start the runner only AFTER dispatching, within 60 s | same | does the queued/failed job get picked up, or is it already failed? |

"No minutes" is hard to create: set the repo/org Actions **budget to $0** and use up the included minutes, or if you cannot, skip C–E and say so. In that case we rely on the pre-warm and grace-flip logic and treat C–E as unverified.

## GitHub behaviour the enforcement relies on

run-zero assumes both of these; neither has been verified. Record the answers with the experiments.

1. **GitHub refuses to deregister a busy runner.** run-zero deletes an idle runner's registration before it stops the runner, so a job that arrived in between is never killed. Change the probe step to `sleep 300`, and while `spike-1` executes it run
   `gh api -X DELETE repos/<owner>/runzero-spike/actions/runners/<id> -i` (`<id>` from `gh api repos/<owner>/runzero-spike/actions/runners`).
   Expected: HTTP 422 and the job carries on. If it returns 204, evicting idle runners is unsafe: set `MIN_RUNNERS=0` and report it.
2. **`rerun-failed-jobs` also covers cancelled jobs.** run-zero cancels a run whose runner died and then re-runs its failed jobs. Dispatch `spike` with the same `sleep 300`, cancel it with `gh run cancel <run>`, wait until it is completed, then run
   `gh api -X POST repos/<owner>/runzero-spike/actions/runs/<run>/rerun-failed-jobs -i`.
   Expected: HTTP 201 and the cancelled job runs again as attempt 2. If not, stale jobs are cancelled but not re-run: use "Re-run" in the dashboard and report it.

## Cache check (Task 8 input)

On the spike runner, before `./run.sh`, set `ACTIONS_RESULTS_URL` / `ACTIONS_CACHE_URL` to a local cache server (candidate: an open-source `actions/cache`-compatible server) in the runner's `.env` file and run a workflow with `actions/cache@v4` twice. Record whether the second run reports a cache hit from the local server and whether the runner honoured the override.

## Decision

- B shows run-zero's runner can take `ubuntu-latest` jobs **and** D shows it takes them at zero minutes → **GO**.
- B shows jobs never reach the self-hosted runner → **NO-GO**, stop, back to design.
- C fails fast and E shows a job already failed cannot be rescued → GO still holds, but the pre-warm (runner online before minutes hit the threshold) becomes mandatory; the default threshold 50 exists for this.

Send the filled table back (or paste `gh run list -R <owner>/runzero-spike --json databaseId,conclusion,createdAt` output).
