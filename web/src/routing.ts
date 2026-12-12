import type { RoutingStatus, SystemSettings } from "./api/client";
import { escapeHtml } from "./format";

/** Runner mode as stored in settings. */
export type RunnerMode = NonNullable<SystemSettings["runner_mode"]>;

/** Mode options in display order. */
export const RUNNER_MODES: { value: RunnerMode; label: string }[] = [
  { value: "auto", label: "Auto" },
  { value: "zero", label: "Always run-zero" },
  { value: "github", label: "Always GitHub" },
];

/** One-line explanation shown under the mode control. */
export const MODE_HELP: Record<RunnerMode, string> = {
  auto: "Hosted-label jobs go to GitHub while Actions minutes remain above the threshold, then to run-zero.",
  zero: "run-zero takes every hosted-label job, whatever minutes remain.",
  github: "GitHub runs every hosted-label job; run-zero leaves them alone.",
};

/** Shown in the settings dialog while the scaler does not act on the saved mode. */
export const NOT_ENFORCED_NOTE = "Saved, but takes effect only once the scaler integration ships.";

/** Chip content for the header; `warn` marks unknown minutes or failing billing. */
export interface RoutingChip {
  text: string;
  warn: boolean;
  title: string;
}

/**
 * Describes the routing state for the header chip, or null without routing data.
 * Never includes a number unless the minutes are known and the mode is auto.
 */
export function routingChip(r?: RoutingStatus): RoutingChip | null {
  if (!r) return null;
  let text: string;
  if (r.active) {
    const where = r.effective === "github" ? "GitHub" : "run-zero";
    if (r.mode !== "auto") text = `${r.mode} · ${where}`;
    else if (r.minutes_known) text = `auto · ${r.minutes_remaining} min left · ${where}`;
    else text = `auto · minutes unknown · ${where}`;
  } else {
    // Not enforced (or a daemon that omits `active`): never claim where jobs run.
    if (r.mode !== "auto") text = `${r.mode} · saved, not enforced yet`;
    else if (r.minutes_known) text = `auto · ${r.minutes_remaining} min left · not enforced yet`;
    else text = `auto · minutes unknown · not enforced yet`;
  }
  const unknown = r.mode === "auto" && !r.minutes_known;
  if (!r.billing_ok) text += " · billing error";
  return {
    text,
    warn: unknown || !r.billing_ok,
    title: r.billing_ok
      ? `Runner mode: ${r.mode}${r.active ? "" : " (saved, not enforced by the scaler yet)"}`
      : "GitHub billing could not be read",
  };
}

/** Parses a non-negative whole number; null when blank, negative or not a number. */
export function parseMinutes(raw: string | null | undefined): number | null {
  if (raw == null) return null;
  const n = Number(raw);
  return raw.trim() !== "" && Number.isInteger(n) && n >= 0 ? n : null;
}

/** Raw values of the four routing controls; a missing value (disabled control) means unchanged. */
export interface RoutingForm {
  mode?: string | null;
  threshold?: string | null;
  onUnknown?: string | null;
  included?: string | null;
}

/**
 * Compares the form with the loaded settings and returns only what changed.
 *
 * @returns The changed fields, or an error message for a negative or malformed number.
 */
export function routingChanges(
  current: SystemSettings,
  form: RoutingForm,
): { changes: SystemSettings } | { error: string } {
  const changes: SystemSettings = {};
  if (form.mode != null && form.mode !== (current.runner_mode ?? "auto"))
    changes.runner_mode = form.mode as RunnerMode;
  if (form.onUnknown != null && form.onUnknown !== (current.minutes_on_unknown ?? "take"))
    changes.minutes_on_unknown = form.onUnknown as "take" | "leave";
  const numbers = [
    ["minutes_threshold", "minutes threshold", form.threshold, current.minutes_threshold],
    ["actions_included_minutes", "plan allowance", form.included, current.actions_included_minutes],
  ] as const;
  for (const [key, label, raw, was] of numbers) {
    if (raw == null || raw.trim() === String(was ?? "")) continue;
    const n = parseMinutes(raw);
    if (n === null) return { error: `${label} must be a number >= 0` };
    changes[key] = n;
  }
  return { changes };
}

/** Small muted badge with the router's reason for a job; empty when the backend gave none. */
export function routeReasonBadge(reason?: string): string {
  return reason
    ? `<span class="route-reason-badge font-mono" title="Routing decision">${escapeHtml(reason)}</span>`
    : "";
}
