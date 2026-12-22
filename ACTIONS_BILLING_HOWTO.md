# GitHub Actions Billing Setup HOWTO

This guide lets RunZero read your real Actions minutes from GitHub's billing API. Two things use them:

- the dashboard's Actions minutes panel;
- the default [runner mode](README.md#-runner-mode) `auto`, which sends jobs with a GitHub-hosted label to
  GitHub while minutes remain and to run-zero when they are low.

**Without billing access the minutes are unknown, and `auto` then takes every private hosted-label job**
(`MINUTES_ON_UNKNOWN=take`). Set `MINUTES_ON_UNKNOWN=leave` to leave them to GitHub first instead. That GitHub hands
such jobs to a self-hosted runner carrying the label is unverified until the
[label-claim runbook](docs/superpowers/spikes/2026-12-09-label-claim-runbook.md) has been run.

## 1. Choose Your Billing Scope

- Personal account tracking: set `OWNER=<your-username>` and keep `ORG=` empty.
- Organization tracking: set `ORG=<your-org>`.

RunZero tries these endpoints in order:

| | Personal owner | Organization |
|---|---|---|
| 1. Legacy, reports the plan's allowance | `GET /users/{owner}/settings/billing/actions` | `GET /orgs/{org}/settings/billing/actions` |
| 2. Usage summary, reports used minutes but no allowance | `GET /users/{owner}/settings/billing/usage/summary` | `GET /organizations/{org}/settings/billing/usage/summary` |

GitHub's current REST documentation lists only the second one. It does not say how many minutes your plan includes, so
set `ACTIONS_INCLUDED_MINUTES` (step 3). Otherwise the remaining minutes stay unknown until GitHub reports
that the allowance is spent.

## 2. Create a Token with Correct Permissions

Use a Personal Access Token and place it in `.env` as `ACCESS_TOKEN=...`.

Fine-grained token, by GitHub's
[permission list](https://docs.github.com/en/rest/authentication/permissions-required-for-fine-grained-personal-access-tokens):

| Purpose | Permission |
|---|---|
| Register and remove runners | Repository *Administration: write*; in org mode, organization *Self-hosted runners: write* |
| Read the queue, cancel and re-run runs | Repository *Actions: write* |
| Actions minutes, personal account | User *Plan: read* |
| Actions minutes, organization | Organization *Administration: read*; you must be an organization administrator |

Classic token: `repo`, plus `admin:org` for org runners. GitHub's documentation names no classic scope for the
billing endpoints, and we have not tested which one is needed. Check the result with step 5.

Without billing access, RunZero shows no numbers: the panel stays at `Waiting for billing sync...` and the
header reads `billing error`.

## 3. Update .env

```env
ACCESS_TOKEN=ghp_xxx
OWNER=your-username
# ORG=your-org-name

# Optional: refresh cadence for minutes panel in seconds
ACTIONS_BILLING_REFRESH_INTERVAL=300

# Your plan's included minutes, e.g. 2000. Needed when GitHub reports only the used minutes.
ACTIONS_INCLUDED_MINUTES=2000
```

Near the threshold (at most twice `MINUTES_THRESHOLD` remaining) the minutes are refreshed at least every 60 seconds.

## 4. Restart and Verify

```bash
docker compose build autoscaler
make restart
```

Open dashboard: `http://localhost:49505`

Check panel: `GitHub Actions Minutes`

- `Live billing synced from GitHub API.` means permissions are correct.
- `Waiting for billing sync...` that does not go away means billing could not be read: update the token's permissions and
  restart. The log says why (`Could not read the Actions minutes`). RunZero retries after 1, 2, 4, ... minutes, at most
  every `ACTIONS_BILLING_REFRESH_INTERVAL`.
- Remaining minutes `unknown` although billing is synced: set `ACTIONS_INCLUDED_MINUTES`.

`runzero mode status` shows the same minutes and where hosted-label jobs go now.

## 5. API-level Verification (Optional)

```bash
curl -sS http://localhost:49505/api/status | node -e 'let d="";process.stdin.on("data",c=>d+=c);process.stdin.on("end",()=>{const j=JSON.parse(d);console.log(JSON.stringify(j.actions_billing ?? {}, null, 2));});'
```

Expected fields when successful:

- `total_minutes_used`
- `total_paid_minutes_used`
- `included_minutes`
- `minutes_known`: `true` when the remaining minutes could be determined
- `minutes_remaining`: only meaningful when `minutes_known` is `true`
- `as_of`: when this was read
- `source`: `legacy` or `usage`, the endpoint that answered

Fields that are zero or false are left out. An empty object means that billing was never read.
