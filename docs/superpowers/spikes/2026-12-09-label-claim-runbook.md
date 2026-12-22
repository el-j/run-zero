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

## Cache check (Task 8)

The local Actions cache is experimental and stays opt-in until every box is ticked. Background: `2026-12-22-actions-cache-server.md`. Setting `ACTIONS_RESULTS_URL` in the runner's `.env` does not work, because the runner overwrites it; run-zero patches the runner instead.

Set `ACTIONS_CACHE_ENABLED=true` in `.env`, run `make restart`, and use the throwaway repo.

- [ ] **Real GitHub job.** Run `examples/workflows/runzero-cache-canary.yml` twice. The second run prints `actions_cache_hit=true`, and `cache_requests_total` at `http://localhost:49508/metrics` rises during both runs (this also shows that GitHub's job token is accepted). Upload and download an artifact from a normal job and from a `container:` job.
- [ ] **Real `actions/cache` client.** The canary covers `actions/cache@v4`. Also run one `setup-*` action with `cache:` set, twice.
- [ ] **Compose service and smoke test.** `make start` starts `local-runner-actions-cache`, and `make cache-smoke` passes its three Actions cache checks. With the setting off, the service does not start.
- [ ] **Other backends.** Repeat the canary on each one you use: Windows (its patch has never been executed), Multipass, WSL2, Tart, Linux Docker Engine. The runner log says `Actions cache server connected`, or that it fell back to GitHub's cache.
- [ ] **Loopback reachability.** The port is published on `127.0.0.1`. On OrbStack, containers, VMs and containers inside VMs reached a loopback-bound port on 2026-12-22. For every other engine this is unverified: if its runner log shows the fallback, set `ACTIONS_CACHE_PUBLISH_ADDR` to the address of the bridge it uses, run `make restart` and repeat the canary. Until then those runners stay stock, which is safe but uses GitHub's cache.
- [ ] **Rebuilt images.** Rebuild the runner image and the golden VMs with the current `docker/actions-cache.sh` and `docker/start.sh`, then run the canary on both.

Then stop the server (`docker stop local-runner-actions-cache`) and run the canary again: new runners must use GitHub's cache and the job must pass.

## Decision

- B shows run-zero's runner can take `ubuntu-latest` jobs **and** D shows it takes them at zero minutes → **GO**.
- B shows jobs never reach the self-hosted runner → **NO-GO**, stop, back to design.
- C fails fast and E shows a job already failed cannot be rescued → GO still holds, but the pre-warm (runner online before minutes hit the threshold) becomes mandatory; the default threshold 50 exists for this.

Send the filled table back (or paste `gh run list -R <owner>/runzero-spike --json databaseId,conclusion,createdAt` output).
