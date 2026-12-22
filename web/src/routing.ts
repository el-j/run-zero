import type { RoutingStatus, SystemSettings } from "./api/client";
import { escapeHtml } from "./format";

/** Runner mode as stored in settings. */
export type RunnerMode = NonNullable<SystemSettings["runner_mode"]>;

/** One-line explanation shown under the mode control. */
export const MODE_HELP: Record<RunnerMode, string> = {
  auto: "Hosted-label jobs of private repos go to GitHub while Actions minutes remain above the threshold, then to run-zero. run-zero also takes a job GitHub has not started within LEAVE_GRACE (90 s by default).",
  zero: "run-zero takes every hosted-label job, whatever minutes remain.",
  github:
    "GitHub runs every hosted-label job. run-zero never takes one, however long it waits (LEAVE_GRACE does not apply).",
};

/** Shown under the mode explanation: what run-zero does not know about GitHub's behaviour yet. */
export const LABEL_CLAIM_NOTE =
  "Not verified yet: that GitHub hands ubuntu-latest jobs to a self-hosted runner carrying that label. Run the label-claim runbook in docs/superpowers/spikes before relying on it.";

/** Chip content for the header; `warn` marks unknown minutes or failing billing. */
export interface RoutingChip {
  text: string;
  warn: boolean;
  title: string;
}

/**
 * Describes the routing state for the header chip, or null without routing data.
 * Starts with where jobs go, so truncation cuts the least important part. Never
 * includes a number unless the minutes are known and the mode is auto. A daemon
 * that only saves the mode (no `active`) gets no claim about where jobs go.
 */
export function routingChip(r?: RoutingStatus): RoutingChip | null {
  if (!r) return null;
  if (!r.active) {
    const text = `mode not enforced · ${r.mode}`;
    return { text, warn: true, title: `${text} (this daemon only saves the mode; upgrade the run-zero stack)` };
  }
  const parts = [r.effective === "github" ? "GitHub" : "run-zero"];
  if (!r.billing_ok) parts.push("billing error");
  if (r.mode === "auto")
    parts.push(r.minutes_known ? `${r.minutes_remaining} min left` : "minutes unknown");
  parts.push(r.mode);
  const text = parts.join(" · ");
  return {
    text,
    warn: !r.billing_ok || (r.mode === "auto" && !r.minutes_known),
    title: `${text}${r.billing_ok ? "" : " (GitHub billing could not be read)"}`,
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

/** Warning badge for an in-progress job whose runner is gone; empty while it is alive. */
export function staleBadge(reason?: string): string {
  return reason
    ? `<span class="badge badge-warn font-mono" style="font-size: 10px;" title="${escapeHtml(reason)}">STALE</span> <span style="font-size: 11px; color: var(--solar);">${escapeHtml(reason)}</span>`
    : "";
}
