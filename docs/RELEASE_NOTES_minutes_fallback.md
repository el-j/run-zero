# Release notes: minutes fallback and Actions cache

`.github/workflows/release.yml` only lists commits. Copy these notes into the GitHub release.

## Before you rely on it

- **Not verified against real GitHub.** run-zero takes a job with `runs-on: ubuntu-latest` by registering a
  self-hosted runner with that label. That GitHub hands such jobs to it, also when no minutes are left, has
  only been tested against a fake API. Work through the
  [label-claim runbook](superpowers/spikes/2026-12-09-label-claim-runbook.md) in a throwaway repository first.
- The local Actions cache is **experimental, opt-in** (`ACTIONS_CACHE_ENABLED=true`) and has not been tried
  with real GitHub jobs either.

## What changes when you upgrade

- **New default `RUNNER_MODE=auto`.** Jobs of private repositories that ask for a GitHub-hosted label are left
  to GitHub while Actions minutes remain and taken by run-zero once they are low. One GitHub has not started
  within `LEAVE_GRACE` (90 s) is taken too. Such jobs of public repositories are always left to GitHub, except
  in `zero` mode.
- **Without billing access, `auto` takes all private hosted-label jobs.** Give the token
  [billing access](../ACTIONS_BILLING_HOWTO.md), or set `MINUTES_ON_UNKNOWN=leave`.
- **Runs that lose their runner are cancelled and re-run automatically** after about 2 minutes, up to run
  attempt 3. This includes a busy runner you stop in the dashboard. To end a job for good, cancel its run.
- **`RUNNER_MEMORY` may be stuck at 4G.** Earlier versions stored a 4 GB limit on every save in the settings
  dialog, whatever you changed. If you never wanted it, clear the memory field and save; empty means an equal
  share of the host's memory. The dialog now saves only what you changed.
- The settings API refuses values the daemon could not start with, such as a `max_runners` below
  `MIN_RUNNERS`.
- `docker-compose.yml` now passes these `.env` settings on; the container ignored them before:
  `RUNNER_BUSY_TIMEOUT_SECONDS`, `MAX_RUNNERS_MACOS`, `MAX_RUNNERS_WINDOWS`, `ACTIVE_REPO_DAYS`,
  `REPO_PRIORITY`.
- `RUNNER_BUSY_TIMEOUT_SECONDS` counts from when the runner became busy, not from when it was created.
- Standby runners are named `runzero-standby-*`. `runzero-manual-*` are the ones you start in the dashboard.

## API

- `/api/actions/clean-cache` answers `410 Gone`; use `POST /api/cache/purge`.
- Purging a cache reports an error when files could not be deleted. It used to report success.
