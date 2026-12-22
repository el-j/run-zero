import { describe, expect, it } from "vitest";
import { parseMinutes, routeReasonBadge, routingChanges, routingChip } from "./routing";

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
