import { describe, expect, it } from "vitest";
import { parseMinutes, routeReasonBadge, routingChanges, routingChip, staleBadge } from "./routing";

describe("parseMinutes", () => {
  it.each([
    ["0", 0],
    ["412", 412],
    ["-1", null],
    ["1.5", null],
    ["abc", null],
    ["", null],
    ["  ", null],
  ])("parses %j as %j", (raw, want) => expect(parseMinutes(raw)).toBe(want));
});

describe("routingChanges", () => {
  const form = { mode: "auto", threshold: "50", onUnknown: "take", included: "" };
  const cur = { runner_mode: "auto" as const, minutes_threshold: 50, minutes_on_unknown: "take" as const };

  it("returns nothing when nothing changed, and treats missing keys as defaults", () => {
    expect(routingChanges(cur, form)).toEqual({ changes: {} });
    expect(routingChanges({}, { ...form, threshold: "" })).toEqual({ changes: {} });
  });

  it("returns only the changed fields", () => {
    expect(routingChanges(cur, { ...form, mode: "zero", onUnknown: "leave", included: "100" })).toEqual({
      changes: { runner_mode: "zero", minutes_on_unknown: "leave", actions_included_minutes: 100 },
    });
  });

  it("rejects negative, malformed and cleared numbers", () => {
    expect(routingChanges(cur, { ...form, threshold: "-5" })).toEqual({ error: "minutes threshold must be a number >= 0" });
    expect(routingChanges(cur, { ...form, threshold: "" })).toEqual({ error: "minutes threshold must be a number >= 0" });
    expect(routingChanges(cur, { ...form, included: "-1" })).toEqual({ error: "plan allowance must be a number >= 0" });
  });
});

describe("routingChanges with missing values", () => {
  const cur = { runner_mode: "auto", minutes_threshold: 50, minutes_on_unknown: "take", actions_included_minutes: 2000 } as const;
  it("treats null or undefined raw values as unchanged", () => {
    expect(routingChanges(cur, { mode: "zero", threshold: null, onUnknown: undefined, included: null })).toEqual({
      changes: { runner_mode: "zero" },
    });
    expect(parseMinutes(null)).toBeNull();
    expect(parseMinutes(undefined)).toBeNull();
  });
});

describe("routingChip and routeReasonBadge", () => {
  it("is null without routing and escapes reasons", () => {
    expect(routingChip(undefined)).toBeNull();
    expect(routeReasonBadge(undefined)).toBe("");
    expect(routeReasonBadge("<b>")).toContain("&lt;b&gt;");
  });
});

describe("routingChip", () => {
  const base = { mode: "auto", threshold: 50, on_unknown: "take", billing_ok: true, active: true, minutes_known: true, minutes_remaining: 412, effective: "github" } as const;

  it("leads with where jobs go, then the minutes", () => {
    expect(routingChip(base)).toEqual({ text: "GitHub · 412 min left · auto", warn: false, title: "GitHub · 412 min left · auto" });
    expect(routingChip({ ...base, minutes_remaining: 38, effective: "run-zero" })!.text).toBe("run-zero · 38 min left · auto");
  });

  it("does not claim a runner when the daemon only saves the mode", () => {
    for (const active of [false, undefined as unknown as boolean]) {
      const text = "mode not enforced · auto";
      expect(routingChip({ ...base, active })).toEqual({ text, warn: true, title: `${text} (this daemon only saves the mode; upgrade the run-zero stack)` });
    }
  });

  it("shows the forced modes without a number", () => {
    expect(routingChip({ ...base, mode: "zero", effective: "run-zero" })!.text).toBe("run-zero · zero");
    expect(routingChip({ ...base, mode: "github", minutes_known: false })).toMatchObject({ text: "GitHub · github", warn: false });
  });

  it("never shows a number when minutes are unknown, and warns", () => {
    expect(routingChip({ ...base, minutes_remaining: 0, minutes_known: false, effective: "run-zero" })).toMatchObject({ text: "run-zero · minutes unknown · auto", warn: true });
  });

  it("warns when billing could not be read, in every mode", () => {
    expect(routingChip({ ...base, billing_ok: false, minutes_known: false })).toEqual({
      text: "GitHub · billing error · minutes unknown · auto",
      warn: true,
      title: "GitHub · billing error · minutes unknown · auto (GitHub billing could not be read)",
    });
    expect(routingChip({ ...base, mode: "zero", billing_ok: false, effective: "run-zero" })!.warn).toBe(true);
  });
});

describe("staleBadge", () => {
  it("is empty for a live job and escapes the reason", () => {
    expect(staleBadge(undefined)).toBe("");
    expect(staleBadge("runner <gone>")).toContain("runner &lt;gone&gt;");
    expect(staleBadge("x")).toContain("STALE");
  });
});
