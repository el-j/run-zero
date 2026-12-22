# Dashboard browser check: runner mode UI (2026-12-10)

Real Chromium (Playwright 1.x from `website/node_modules`) against the built dashboard (`web/dist`, served by
`vite preview` on 127.0.0.1:49606). Every `/api/*` call was stubbed in the browser with `page.route`
(`/api/stream` aborted, as `website/e2e/dashboard.spec.js` does). No `.env`, no token, no GitHub, no running stack.
Stub shapes follow `pkg/api/routing_status.go`, `pkg/state/models.go` (`ActionsBilling`) and `handlers_settings.go`.
Branch `feat/minutes-fallback`, commit 3227213 plus the build of that tree.

Screenshots and scripts live in `/private/tmp/claude-501/s/308942665910/scratchpad/` (scratch, not committed):
`check.mjs`, `check2.mjs`, `check3.mjs`, `chip-<case>-<1280|390>.png`, `settings-*.png`, `reason-*.png`, `header-*.png`.

## Results

| # | Scenario | Result | Evidence |
|---|----------|--------|----------|
| 1 | Chip, auto, 412 left, effective GitHub | PASS | `auto · 412 min left · GitHub`, title `Runner mode: auto`; billing panel Included Remaining `412m` (`chip-auto_known_412_github-1280.png`) |
| 2 | Chip, auto, 38 left, effective run-zero | PASS | `auto · 38 min left · run-zero` |
| 3 | Chip, auto, minutes unknown | PASS | `auto · minutes unknown · run-zero`, `badge-warn`; chip, title and panel contain no allowance number (panel: Included `--`, Remaining `unknown`); only digits near "m" are the stubbed used-minutes (`250m`, `0m`) |
| 4 | Chip, mode zero | PASS | `zero · run-zero`, no number even though minutes were known |
| 5 | Chip, mode github | PASS | `github · GitHub` |
| 6 | Chip, billing_ok false | PASS | `... · billing error`, `badge-warn`, title `GitHub billing could not be read`; also with unknown minutes |
| 7 | Billing panel never shows 2000 when unknown | PASS | `actions_billing` without `included_minutes`/`minutes_known`, with and without a routing block: Included `--`, Remaining `unknown`, page text has no `2000`/`2,000` |
| 8 | Billing panel shows real remaining when known | PASS | known 412 and 38 shown as `412m`/`38m`; Included `2,000m` appears only because the stub supplied `included_minutes: 2000` |
| 9 | Settings dialog: three radios + help text | PASS | Auto / Always run-zero / Always GitHub; help text changes per mode (`settings-github-1280-dialog.png`) |
| 10 | Threshold disabled + "Only used in Auto mode" in zero/github | PASS | on load in zero and github, and after switching live: input `disabled`, note visible; in auto enabled and note hidden |
| 11 | Keyboard operability | PASS | focus on a radio, ArrowDown/Right/Up move the selection and update help/threshold state; Tab leaves the group to "If minutes are unknown" (skips the disabled threshold); Shift+Tab returns to the radio |
| 12 | Threshold-only change posts only that routing field | PASS | POST routing keys: `{"minutes_threshold":50}` only. Caveat: the non-routing settings (`max_runners`, `min_runners`, `runner_cpus`, ... 12 keys) are always posted, as before this feature. Mode-only change posts `runner_mode` only; saving with no change in zero/github posts no routing key |
| 13 | Server 400 message visible to the user | FAIL | see D1: message is created but covered by the open modal |
| 14 | Dialog stays open after 400 | PASS | `#settings-modal.open === true` after the 400 and after a client-side "must be a number >= 0" error (no POST sent) |
| 15 | Chip updates after successful save | PASS | switch to Always GitHub, save, stub reflects it, chip becomes `github · GitHub`, dialog closes |
| 16 | route_reason badge, queue view | PASS | `minutes-low` badge on queued job (cards and table) |
| 17 | route_reason badge, jobs (Done/Failed) view, Jobs mode | PASS | badge on completed job |
| 18 | route_reason badge, grouped Runs mode, queue | PASS | badge inside the stacked job of the run card |
| 19 | route_reason badge, grouped Runs mode, Done/Failed | FAIL | see D2 |
| 20 | Hostile route_reason escaped | PASS | badge `innerHTML` is `&lt;img src=x onerror=alert(1)&gt;`, text is the literal string, 0 `<img>` in badges, no dialog event fired |
| 21 | Job without route_reason shows no badge | PASS | no badge for `q-none`/`c-none` |
| 22 | Console errors/warnings | PASS | only stub-induced: `net::ERR_FAILED` from the deliberately aborted `/api/stream`, one expected `400` resource line. No JS exceptions. Once, with an incomplete `/api/cache` stub (`{}`), the app logged "Could not refresh cache stats ... reading 'map'" (my stub, not a defect) |
| 23 | Chip layout at 1280 desktop | FAIL | see D3 |
| 24 | Chip at 390 mobile | PASS | chip sits in the header menu (hamburger), inside the viewport (x=25, w=197), no page overflow; hidden until opened |
| 25 | Settings dialog layout at 1280 | PASS | radios on one row, help line, two-column threshold/unknown fields (`settings-auto-1280-dialog.png`) |
| 26 | Settings dialog layout at 390 | FAIL | see D4 (minor) |
| 27 | Real backend (Go handlers, real billing) | NOT-CHECKED | only stubs were used |

Totals: 22 PASS, 4 FAIL, 1 NOT-CHECKED.

## Defects found

**D1 (medium): the 400 error message is hidden behind the settings dialog.**
Steps: open Settings, change the threshold, stub `POST /api/settings` to return `400 {"error":"..."}`, click Save.
Expected: the server message is readable while the dialog stays open.
Actual: the dialog stays open and a toast `Failed to save settings: <message>` is added, but the toast container is
outside the modal `<dialog>`, which sits in the top layer: `elementFromPoint` at the toast centre returns
`#settings-modal`, and the screenshot (`settings-400-1280.png`) shows only a dimmed shape at the bottom right.
The same applies to the client-side error (`minutes threshold must be a number >= 0`). The user sees no feedback.
Affects the existing save-error path too, not only routing fields. Fix idea: show errors inside the dialog
(an `aria-live` line) or render the toast container with `popover`/inside the dialog.

**D2 (medium): grouped Done/Failed (Runs mode) never shows the route_reason badge.**
Steps: stub `completed_jobs` with a job carrying `route_reason: "minutes-low"`, switch to Done & Failed, choose "Runs".
Expected: badge, as in the queue grouped view.
Actual: no badge in cards or table. `renderGroupedCompletedCards` and `renderGroupedCompletedTable`
(`web/src/render/runs.ts` ~264-341) do not call `routeReasonBadge`; the queue grouped renderers and the flat
completed renderers (`jobs.ts` lines 47, 101) do. Screenshot `reason-runs-jobs.png`.

**D3 (medium): the header chip overlaps other header items at desktop widths.**
Steps: load the dashboard at 1024, 1280 or 1440 px wide with a `routing` block (`auto · minutes unknown · run-zero · billing error`, or the shorter forms).
Expected: no overlap.
Actual: `#stat-routing` overlaps the IMAGES and TELEMETRY buttons (and the version badge), at 1024, 1280 and 1440 px
(`header-1280-routingtrue.png`, `header-1440-routingtrue.png`; measured with bounding boxes). Without the chip the
header already has a smaller Version/IMAGES overlap (pre-existing), so the header row is out of room; the chip makes it worse.

**D4 (minor): the mode radios are clipped at 390 px.**
Steps: open Settings at 390 px.
Expected: "Always GitHub" and the help text fully visible.
Actual: the radio row is 444 px wide in a 351 px dialog, so "Always GitHub" and the help text are cut off at the
right edge (`settings-mobile-routing.png`). The dialog also scrolls horizontally (scrollWidth 469 vs 351), which is
independent of the new row (same with the row hidden), so the dialog overflow is pre-existing; the radio row just does not wrap.

## Observations (not defects)

- The Queue and Done tabs hide jobs with hosted labels (`ubuntu-latest`, ...) unless "GitHub-Hosted" is toggled on
  (default Off; `isGitHubHostedJob`). Jobs the router sends to run-zero because minutes are low are exactly hosted-label
  jobs, so by default their `minutes-low` badge is not visible until the toggle is on. The badge checks above ran with
  the toggle on (`runzero_show_github_hosted=true`); with the default, the queue showed no badge for hosted-label jobs.
  Product decision, worth confirming.
- The threshold input does not look visibly dimmed when disabled in the screenshots; it is `disabled` in the DOM and
  skipped by Tab. Cosmetic.

## Not verified

- The real Go backend (`routing_status.go` output, settings validation, real 400 text) and the real GitHub billing
  endpoints: only hand-written stubs were used, so shape drift between stubs and server is not excluded.
- SSE updates (`/api/stream` was aborted, the page showed "RECONNECTING"); the chip's persistence across stream
  snapshots without a `routing` block was not exercised in the browser.
- Browsers other than Chromium; screen readers; the unmounted `Header.ts`/`SettingsPanel.ts` components.
- Table view of the Done/Failed grouped runs mode was checked only through the code, not visually.

## Re-check (2026-12-10, after the fixes in "fix(webui): visible settings errors, ...")

Same method: `pnpm build` in `web/`, `vite preview` on 127.0.0.1:49707 (stopped afterwards, no listener left), every
`/api/*` call stubbed with `page.route` (`/api/stream` aborted), real Chromium from `website/node_modules`, widths
390, 1024, 1280 and 1440. No `.env`, token, GitHub or real stack. Scripts and screenshots in
`/private/tmp/claude-501/s/308942665910/scratchpad/` (`check5.mjs`, `dlg5.mjs`, `after-*.png`, `before-header-*.png`).

| Defect | Result | Evidence |
|--------|--------|----------|
| D1 settings error invisible | PASS | After a stubbed `400 {"error":"runner_mode must be one of ..."}`, `#settings-error` (`role="alert"`) holds the message, is not hidden, `elementFromPoint` at its centre returns the region itself (not the dialog backdrop), the dialog stays open, and the region clears on the next input. Same at all four widths (`after-dialog-error-<w>.png`). The toast is still raised and still hidden behind the modal. |
| D2 route_reason in grouped Done/Failed | PASS | With `route_reason` on completed jobs, Runs mode shows the badge in cards and table at all widths; a hostile reason `<img src=x onerror=alert(1)>` is shown as text (0 `<img>` inside badges, no dialog event) (`after-completed-runs-{cards,table}-<w>.png`). |
| D3 header chip overlap | PASS | Longest chip text (`auto · minutes unknown · GitHub · billing error`) measured by bounding boxes: before, overlaps with IMAGES/TELEMETRY/version at 1024, 1280, 1440 (`before-header-*.png`); after, 0 overlaps at 390 (menu open), 1024, 1280 and 1440 (`after-header-<w>.png`). Also 0 overlaps without the chip (`nochip-header-<w>.png`), which removes the pre-existing Version/IMAGES overlap. The header now wraps to two rows at 1024-1440 (stats row, then buttons). 390 px: hamburger menu opens, chip inside the menu, no horizontal page overflow. |
| D4 radios clipped at 390 | PASS | At 390 the dialog `scrollWidth` equals `clientWidth` (351), radio labels end at x=255 and the help text at x=346, inside the dialog edge 371 (`after-dialog-mode-390.png`). |

Residual: the chip is truncated with an ellipsis above 260 px (full text stays in the `title`); the header is two rows
tall at 1024-1440 even without the chip (it was a single, overlapping, row at 1280 and below).

### Re-check, fix round 1 (header logo regression)

Review found the logo icon squashed at 1280/1440 px with the chip shown (wrapping `.header-right` kept its full
max-content width and `.header-left` shrank). Fixed with `flex-shrink: 0` on `.header-left` and `flex: 1 1 0` on
`.header-right` (wrap rules now apply at 901-1640 px). Also fixed: `#stat-routing { display: block }` overrode the
`hidden` attribute, showing an empty chip when no routing block exists (`#stat-routing[hidden] { display: none }`).
Wider check (`check6.mjs`): widths 390, 768, 1024, 1280, 1440, 1920 x chip absent / known / unknown / long
(`auto · minutes unknown · run-zero · billing error`) x two stub states = 48 cases, bounding boxes of logo icon,
brand title/subtitle, connection badge, stat boxes, chip, version badge, all action buttons and the menu toggle:
0 overlaps, 0 items off-screen, logo icon square (36x36 from 901 px, 30/26 in the existing mobile sizes). Screenshots
were also read by eye (`fix-reconnecting-<chip>-<w>.png`). D3 stays PASS. Limitation: the "connected" state could not be
reached with stubs (SSE stub still shows RECONNECTING), so only that state was verified. The header remains two rows at
1024-1640 px (96 px at 1440, 113 at 1280, was one overlapping row); a single row does not fit with the chip, and even
without the chip it overlapped Version/IMAGES at 1440, so wrapping was kept for the whole range.

### Final fix wave (saved-not-enforced wording, hidden ROUTING box)

Same method: `pnpm build`, `vite preview` on 127.0.0.1:49707 (stopped afterwards, no listener left), every `/api/*`
call stubbed, `/api/stream` aborted, Chromium from `website/node_modules`, no token, no GitHub, no real stack. Script
`check7.mjs`, screenshots in `/private/tmp/claude-501/s/308942665910/scratchpad/` (`final-*.png`, `final-dialog-note-1280.png`).
Widths 1024, 1280, 1440 x routing absent / known / unknown / long (`... · not enforced yet · billing error`) / zero /
active-long = 18 cases, bounding boxes of logo, brand, connection badge, stat boxes, chip, version, buttons:
0 overlaps, 0 items off-screen, logo icon 36x36. Header height unchanged from the earlier re-check (96 px at 1440,
113 at 1280, 151 at 1024 with a chip).
- Chip texts with `active: false`: `zero · saved, not enforced yet`, `auto · 412 min left · not enforced yet`,
  `auto · minutes unknown · not enforced yet` (no digit when minutes are unknown). The auto variants are ellipsized
  (`clipped=true`); the full text is in the `title`. `zero · saved, not enforced yet` fits.
- No routing block: the whole `.header-routing-box` is hidden (not visible, 0 size), no empty ROUTING label.
- Settings dialog shows `Saved, but takes effect only once the scaler integration ships.` (visible) while routing is
  not active.
