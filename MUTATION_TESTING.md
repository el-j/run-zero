# Mutation Testing

Line coverage says code ran; mutation testing says a test would notice if it
were wrong. [gremlins](https://github.com/go-gremlins/gremlins) changes the Go
code one operator at a time (`<` to `<=`, `==` to `!=`, `+` to `-`, …) and
re-runs the package's tests. A mutant the tests catch is **killed**; one they
miss **lived**, meaning some behaviour is not pinned by any test.

## Running it

```bash
make mutate                        # every Go package, fails below 97% efficacy
gremlins unleash --workers 1 --timeout-coefficient 30 ./pkg/driver   # one package
```

`make mutate` runs one package at a time with one worker. With several
workers the slower packages (`pkg/daemon`, `pkg/driver`, `pkg/github`) time
out instead of finishing, which hides surviving mutants. It is too slow for
every commit, so CI runs it weekly and on demand
([`mutation.yml`](./.github/workflows/mutation.yml)); `make check` keeps the
100% line-coverage gate on every commit.

The gate is **test efficacy** (killed ÷ (killed + lived)) per package,
`MUTATION_EFFICACY` in [`mk/go.mk`](./mk/go.mk), currently 97%.
[`scripts/mutate.sh`](./scripts/mutate.sh) computes it from the summary gremlins
prints: gremlins 0.6.0 ignores its `--threshold-efficacy` flag and succeeds
whatever the score. All packages run before the gate fails, and those named in
`MUTATION_REPORT_ONLY` are only reported.

## Current result

Every Go package passes the gate, so `MUTATION_REPORT_ONLY` is empty. The
known survivors below are **equivalent mutants** (changes no input can tell
apart from the original) or depend on the exact instant of a clock.

| Location | Why it cannot be killed |
|---|---|
| `github/client.go` quota check, `rl.Limit > 0` → `>= 0` | Differs only for a limit of 0 with a reset in the future, which GitHub never reports |
| `github/priority.go`, `p2 < p1` → `<=` | The two priorities are always distinct |
| `github/reconciler.go`, priority, time and job-ID ordering (`<` → `<=`) | Each comparison only runs on values already known to differ |
| `github/registration.go`, `includedOverride > 0` → `>= 0` | An override of 0 replaces 0 with 0 |
| `builder/reconcile.go`, build order (`<` → `<=`) | No two images to build have the same rank |
| `builder/manager.go`, `parseInProgressID`, `j < 0` → `<= 0` | An empty id is returned either way |
| `api/routing_status.go`, `now.Sub(b.AsOf) <= maxAge` → `<` | Differs only at the exact nanosecond the age limit is reached |
| `cache/stats.go`, `< 30*time.Second` → `<=` | Differs only for a cache aged exactly 30 s to the nanosecond |

Mutants reported as **not covered** are not counted in efficacy. They are
either constants (for example `5 * time.Second` in a `var` or `const`), which
Go's coverage profile does not track, or conditions in `switch` cases that
gremlins maps to no covered block although `go test -cover` shows them run.

## Keeping it at 100%

When a mutant lives, prefer, in order:

1. **A test that pins the behaviour** — usually a missing boundary
   (exactly at a limit) or an untested branch.
2. **Simpler code**, when the mutant is equivalent because the code is
   redundant: `min`/`max` instead of a clamp, dropping a guard the callee
   already performs, removing a dead write. This removed most equivalent
   mutants so far.
3. **Documenting it above**, only when neither applies.

Tests that exist mainly to kill mutants live in each package's
`mutation_test.go`.

## Dashboard (TypeScript)

The dashboard is gated by Vitest with 100% statement, branch, function and
line coverage (`web/vite.config.ts`) on every commit, and mutation-tested with
[Stryker](https://stryker-mutator.io/) weekly and on demand:

```bash
make mutate-web          # or: cd web && pnpm run mutate
```

The run takes about 25 minutes, writes an HTML report to
`web/reports/mutation/index.html`, and keeps an incremental result in
`web/reports/stryker-incremental.json`. Later runs only retest mutants in
changed code. Both files are git-ignored. The weekly
[`mutation.yml`](./.github/workflows/mutation.yml) job uploads the report as
an artifact.

`web/stryker.config.mjs` points `tsconfigFile` at a file that does not exist.
Stryker rewrites the sandbox's tsconfig through the TypeScript JS API, which
TypeScript 7 no longer ships, and our tsconfig has nothing to rewrite.

### Current result

Every module the dashboard uses scores **100%**. The whole of `web/src`
scores about **94%** (first run: 72.47%), and the `break` threshold is 93.

The remaining survivors (213 at that run, which still included the since
deleted `Header` and `SettingsPanel`) are all in components that nothing in
the app imports: `CapacityMeter`, `CachePanel`, `PriorityManager`,
`QueueView` and `RunnerFleet` in `web/src/components/`. The
`render/` modules replaced them. Only `BuildImagesModal` is
used, and it scores 100%.

How the live code got there:

- **Snapshots of rendered markup.** Each renderer's cards, table rows and
  empty states are snapshotted, with the clock and locale fixed by
  `pinClockAndLocale()` in `web/test/helpers.ts`, so they match on every
  machine.
- **Order tests for every sort key** in both directions, with tie-breakers
  checked in either input order (a sort only compares some pairs).
- **Checks after the fact, not inside mocks.** An `expect` inside a mocked
  call is swallowed when the code under test catches errors.
- **Simpler code where a survivor was redundant:** shared `describe()`
  helpers instead of per-view copies, sort keys compared as pairs instead of
  concatenated strings, and guards that never changed a result removed.

Run with `--force` to check a result: incremental mode can keep a stale
result for module-level constants.
