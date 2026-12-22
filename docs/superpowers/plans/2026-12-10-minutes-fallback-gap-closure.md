# Minutes fallback — gap closure Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Close every known gap left by Tasks 2, 3, 4, 6, 7 of the minutes-fallback feature that does not depend on the GitHub spike.

**Architecture:** Four small hardening tasks on the existing branch `feat/minutes-fallback`: backend correctness, CLI honesty, dashboard completeness, then a real-browser check. No new features, no spike-dependent work (Tasks 5, 8, 9 of the main plan stay open).

**Tech Stack:** Go (`pkg/settings`, `pkg/github`, `pkg/routing`, `pkg/state`, `cmd/runzero`), TypeScript web UI (`web/src`), Playwright MCP for the browser check.

**Spec:** `docs/superpowers/specs/2026-12-09-minutes-fallback-and-actions-cache-design.md`. Source of the gaps: the deferred-minor and carry-forward lines in `.superpowers/sdd/2026-12-09-minutes-fallback-and-actions-cache/progress.md`.

## Global Constraints

- Never show or print a number for remaining minutes when `minutes_known` is false.
- Invalid settings input leaves nothing mutated and nothing persisted (all fields, old and new).
- No workflow edits; no scope beyond the listed gaps; no new settings.
- Commits local only, no push, no AI attribution lines (user policy); pre-commit hook not bypassed.
- Existing public JSON names and CLI flags unchanged.

## Review Focus

- Atomic apply: a payload with one valid and one invalid field changes nothing in memory or `.env` (Task 1).
- An older daemon without the `routing` block must not make the CLI print invented values (Task 2).
- `route_reason` containing HTML must be escaped in every view (Task 3).
- Saving settings in non-auto mode must not throw (Task 3).

---

### Task 1: Backend correctness (settings atomicity, billing minors, routing nits, `route_reason` field)

**Files:**
- Modify: `pkg/settings/manager.go` (`Apply`), `pkg/github/registration.go` (`GetActionsBillingWithAllowance`), `pkg/routing/routing.go`, `pkg/routing/routing_test.go`, `pkg/state/models.go` (`QueuedJob`), `spec/main.tsp`, `web/src/types/api.ts`
- Test: `pkg/settings/minutes_test.go` (or the existing settings test file), `pkg/github/registration_test.go`, `pkg/routing/routing_test.go`

**Interfaces:**
- Produces: `state.QueuedJob.RouteReason string` with JSON `route_reason,omitempty` (populated later by main-plan Task 5; nothing sets it yet); `settings.Manager.Apply` becomes all-or-nothing for every field.

- [ ] **Step 1: Failing tests**
  - `TestApplyIsAtomicAcrossAllFields`: `{MaxRunners: 4, MaxRunnersMacOS: 5}` (second invalid) leaves `cfg.MaxRunners` unchanged and writes no `.env`; same for a valid `PollInterval` plus an invalid `RunnerMode`.
  - `TestGetActionsBilling_MatchesProductAndUnitCaseInsensitively` (API returns `Actions` / `Minutes`).
  - `TestGetActionsBilling_ContextCancelledSkipsFallback` (usage endpoint is never called; `errors.Is(err, context.Canceled)`).
  - `TestGetActionsBilling_BothFail_KeepsBothErrorsInChain` (`errors.Join`).
  - `TestGetActionsBilling_OrgScopePaths` asserting `/orgs/<org>/settings/billing/actions` and `/organizations/<org>/settings/billing/usage/summary` plus `product=Actions` and that `year`/`month` equal the injected clock's UTC values.
  - `TestGetActionsBilling_LegacyZeroIncludedNoOverride_TriesUsage` (legacy 200 with `included_minutes: 0`, no override → usage endpoint consulted).
  - `TestGetActionsBilling_OverrideSetsPaidMinutes`: in the override case `TotalPaidMinutesUsed` equals the summed `netQuantity`.
  - JSON test: `QueuedJob{RouteReason:"minutes-low"}` serialises `route_reason`; empty omits it.
- [ ] **Step 2:** Run `go test ./pkg/settings ./pkg/github ./pkg/state` → FAIL on the new tests.
- [ ] **Step 3: Implement.** `Apply`: validate every supplied field first (all existing range checks plus `ValidateRouting`), then assign all and write `.env` once; no early return after the first assignment. Billing: `strings.EqualFold` for product and unit; skip the usage fallback when `ctx.Err() != nil`; return `errors.Join(legacyErr, usageErr)` when both fail; legacy 200 with `included_minutes == 0` and no override falls through to the usage endpoint; set `TotalPaidMinutesUsed` from net in the override case. Routing: delete the dead `base < 1` clamp, drop the `d := c.p` alias, add tests for a negative threshold and a future `AsOf` (treated as fresh). Add `RouteReason` to `QueuedJob`, spec and TS types.
- [ ] **Step 4:** `go test ./...` and the web type-check pass. Commit `fix: atomic settings apply, billing edge cases, route_reason field`.

### Task 2: CLI honesty and docs

**Files:**
- Modify: `cmd/runzero/mode_cmd.go`, `cmd/runzero/doc.go`
- Test: `cmd/runzero/mode_cmd_test.go`

**Interfaces:** Consumes the Task 1 JSON unchanged. Produces: `runzero mode status` exits 1 with `daemon returned no routing info; upgrade the run-zero stack` when the `routing` key is absent or its `effective` is empty.

- [ ] **Step 1: Failing tests**
  - `TestModeStatusOldDaemonNoRoutingBlock` → exit 1, stderr contains `no routing info`, stdout empty.
  - `TestModeStatusUnknownMinutes`: stdout contains the line `Minutes remaining:  unknown` and does not contain `Minutes remaining:  0`.
  - `TestModeStatusWithSettingFlagRejected` (`status --threshold 5` → exit 2, nothing POSTed).
  - `TestModeTwoModesRejected` (`zero auto` → exit 2, nothing POSTed).
  - `TestModeStatusBodyIsSizeLimited` (a >1 MiB body fails cleanly, exit 1).
- [ ] **Step 2:** `go test ./cmd/runzero -run Mode` → FAIL.
- [ ] **Step 3: Implement.** Decode `Routing` as `*modeRouting`; nil or empty `Effective` → exit 1 with the message above; `io.LimitReader` (1 MiB) on the GET decode; list `mode` and `parity` in `doc.go`.
- [ ] **Step 4:** `go test ./...` passes. Commit `fix(cli): never invent routing values, tighten tests, document mode`.

### Task 3: Dashboard completeness

**Files:**
- Modify: `web/src/render/runs.ts`, `web/src/components/SettingsPanel.ts`, `web/src/components/Header.ts`, `web/src/routing.ts`, `web/src/settings.ts`, `web/src/layout/fragments/dialogs-and-toast.html`
- Test: `web/src/render/runs.test.ts`, `web/src/components/SettingsPanel.test.ts`, `web/src/components/small.test.ts`, `web/src/settings.test.ts`, `web/src/routing.test.ts`

**Interfaces:** Consumes `routeReasonBadge(reason?: string): string` from `web/src/routing.ts` (already escapes) and `QueuedJob.route_reason` from Task 1's generated types.

- [ ] **Step 1: Failing tests**
  - `runs.ts`: a run containing a queued job with `route_reason` shows the badge; one without shows none; a reason `<img onerror=x>` is rendered escaped.
  - `SettingsPanel`: saving with mode `zero` (threshold input disabled) does not throw and posts only `runner_mode`.
  - `routing.routingChanges` tolerates `null`/missing raw values.
  - `Header` chip `title` is escaped (`mode` containing `"` does not break the attribute).
  - Live settings dialog: the radio group has `role="radiogroup"` with an accessible name, `#runner-mode-help` is referenced by `aria-describedby`, and a short note appears next to the disabled threshold input ("Only used in Auto mode"); `for` attributes link the new labels.
  - Opening the dialog captures the "changed fields" baseline once; a `loadSettings()` call while the dialog is open does not change which fields are posted.
- [ ] **Step 2:** `pnpm test` in `web/` → FAIL on the new tests.
- [ ] **Step 3: Implement** with `routeReasonBadge` in the grouped view and the fixes above; reuse `routing.ts`, do not duplicate logic. Keep the unmounted components (not in scope to delete).
- [ ] **Step 4:** web tests, type-check, lint and build pass as the pre-commit hook runs them. Commit `fix(webui): route reason in grouped view, settings robustness and accessibility`.

### Task 4: Real-browser verification

**Files:**
- Create: `docs/superpowers/spikes/2026-12-10-dashboard-browser-check.md` (results, with what was seen)

- [ ] **Step 1:** Start the dashboard against the repo's e2e harness (`test/e2e/harness/main.go`; see `E2E_TESTING.md` and `mk/website.mk` for how `make e2e` boots it; if it cannot serve the new routing data, serve a stub `/api/fleet` and `/api/settings` with the documented shapes). Stop every process you start.
- [ ] **Step 2:** With Playwright, check: chip text for `auto` with known minutes, `auto` with unknown minutes (no number anywhere on the page), `zero` and `github`; the settings dialog shows the three modes, saving a changed threshold posts only that field, a server 400 message appears and the dialog stays open; a queued job with a `route_reason` shows the badge in the queue, jobs and grouped views; the billing panel never shows 2000.
- [ ] **Step 3:** Save screenshots under the scratchpad, summarise findings and any defect in the results file. Defects found here are reported, not silently fixed in this task. Commit the results file.

### Task 5: Fix the defects the browser check found

Source: `docs/superpowers/spikes/2026-12-10-dashboard-browser-check.md` (defects D1-D4; read it for steps, screenshots and expected vs actual).

**Files:**
- Modify: `web/src/render/runs.ts` (`renderGroupedCompleted*`), `web/src/settings.ts`, `web/src/layout/fragments/dialogs-and-toast.html`, `web/src/layout/fragments/ambient-and-header.html`, `web/src/styles/theme.css` (and any toast/dialog styles file it uses)
- Test: `web/src/render/runs.test.ts`, `web/src/settings.test.ts`, plus any layout/fragment test pattern already in the repo

**Interfaces:** consumes `routeReasonBadge` from `web/src/routing.ts`; no backend changes.

- [ ] **Step 1: Failing tests**
  - D2: grouped Done and Failed views (cards and table) show the badge when `route_reason` is present, none when absent, and escape hostile text.
  - D1: a settings save that fails (server 400, or client-side validation) shows its message in an element that is visible above the dialog: assert the message is rendered inside the dialog itself (an inline error region with `role="alert"`) in addition to or instead of the toast, and that the dialog stays open.
  - D3/D4 are visual: add a test where practical (e.g. the chip lives in a container that wraps or truncates, or a CSS-class assertion), otherwise fix by CSS and verify in Step 4.
- [ ] **Step 2:** Run `pnpm test` in `web/` -> FAIL on the new tests.
- [ ] **Step 3: Implement.** D1: inline `role="alert"` error region inside the settings dialog, cleared on the next edit or save, so the message never depends on toast stacking. D2: add `routeReasonBadge` to the Done/Failed grouped renderers, reusing the same helper. D3: make the header chip not overlap the IMAGES/TELEMETRY buttons and version badge at 1024, 1280 and 1440 px (let the header wrap, or move the chip to its own row/flex item with `min-width: 0` and ellipsis; pick the least invasive option matching the existing header layout). D4: make the mode radios and help text wrap within the dialog at 390 px.
- [ ] **Step 4:** Re-serve the built dashboard with stubbed API as in the browser check and confirm each defect is gone at 390, 1024, 1280 and 1440 px (screenshots in the scratchpad); append a "Re-check" section to the browser check results file with PASS/FAIL per defect. Commit `fix(webui): visible settings errors, route reason in completed runs, header and dialog layout`.

---

## Self-review

- Coverage: partial-apply gap (T1), `route_reason` field and grouped view (T1, T3), browser check (T4), Task 2 minors (T1), Task 3 nits (T1), Task 6 minors (T2), Task 7 minors (T3). Left open on purpose: unmounted `Header.ts`/`SettingsPanel.ts` deletion, `AsOf` pointer type, and everything spike-dependent.
- Names consistent: `RouteReason` / `route_reason`, `routeReasonBadge`, `modeRouting`.
