import { beforeEach, describe, expect, it, vi } from "vitest";
import { jsonResponse, mountDashboard, stubFetch } from "../test/helpers";
import { initDom, dom } from "./dom";
import { loadSettings } from "./data";
import { state } from "./state";
import { openSettingsModal, saveSettings } from "./settings";

const toasts = () =>
  [...(document.getElementById("toast-container")?.children ?? [])] as HTMLElement[];
const toast = () => toasts().at(-1)?.textContent ?? "";
const toastIsError = () => toasts().at(-1)?.style.borderColor === "var(--crimson)";
const full = {
  max_runners: 7,
  min_runners: 2,
  runner_cpus: 4,
  runner_memory: "8G",
  runner_backend: "vm",
  runner_arch: "arm64",
  auto_route_vm: true,
  native_arch_override: "on",
  poll_interval: 20,
  discovery_interval: 600,
  cache_enabled: true,
  actions_cache_enabled: true,
  proxies_enabled: true,
  host_cache_dir: "/c",
};

function addOption(sel: HTMLSelectElement | null, ...values: string[]) {
  for (const v of values) sel!.add(new Option(v, v));
}

beforeEach(() => {
  mountDashboard();
  addOption(dom.selectRunnerBackend, "vm", "auto");
  addOption(dom.selectRunnerArch, "arm64", "both");
  addOption(dom.selectNativeOverride, "on", "off");
});

describe("openSettingsModal", () => {
  it("fills the form and opens the dialog", async () => {
    stubFetch(() => jsonResponse(full));
    await openSettingsModal();
    expect(dom.inputMaxRunners!.value).toBe("7");
    expect(dom.inputMinRunners!.value).toBe("2");
    expect(dom.selectRunnerArch!.value).toBe("arm64");
    expect(dom.selectNativeOverride!.value).toBe("on");
    expect(dom.checkboxActionsCacheEnabled!.checked).toBe(true);
    expect(dom.checkboxProxiesEnabled!.checked).toBe(true);
    expect(dom.inputRunnerMemory!.value).toBe("8G");
    expect(dom.selectRunnerBackend!.value).toBe("vm");
    expect(dom.checkboxAutoRouteVm!.checked).toBe(true);
    expect(dom.inputCacheDir!.value).toBe("/c");
    expect(dom.settingsModal!.open).toBe(true);
  });

  it.each([
    ["orbstack-vm", "orbstack"],
    ["hybrid", "auto"],
    ["wsl", "wsl2"],
    ["docker", "docker"],
  ])("shows the saved backend %s as %s and leaves it alone on save", async (saved, shown) => {
    stubFetch(() => jsonResponse({ ...full, runner_backend: saved }));
    await openSettingsModal();
    expect(dom.selectRunnerBackend!.value).toBe(shown);
    const f = stubFetch(() => jsonResponse({ success: true }));
    dom.inputMinRunners!.value = "1";
    await saveSettings();
    const post = f.mock.calls.find((c) => c[1]?.method === "POST")!;
    expect(JSON.parse(post[1]!.body as string)).toEqual({ min_runners: 1 });
  });

  it("labels the local Actions cache as experimental and leaves it off by default", async () => {
    stubFetch(() => jsonResponse({}));
    await openSettingsModal();
    const box = document.getElementById("checkbox-actions-cache-enabled") as HTMLInputElement;
    expect(box.checked).toBe(false);
    expect(box.closest("label")!.textContent).toContain("EXPERIMENTAL, OPT-IN");
    const help = document.getElementById(box.getAttribute("aria-describedby")!)!.textContent!;
    expect(help).toContain("patches the runner");
    expect(help).toContain("not verified");
  });

  it("applies defaults for an empty config", async () => {
    stubFetch(() => jsonResponse({}));
    await openSettingsModal();
    expect(dom.inputMaxRunners!.value).toBe("3");
    expect(dom.inputRunnerCpus!.value).toBe("0");
    expect(dom.inputRunnerMemory!.value).toBe("");
    expect(dom.selectRunnerBackend!.value).toBe("auto");
    expect(dom.selectRunnerArch!.value).toBe("both");
    expect(dom.selectNativeOverride!.value).toBe("off");
    expect(dom.inputPollInterval!.value).toBe("10");
    expect(dom.inputDiscoveryInterval!.value).toBe("300");
    expect(dom.inputCacheDir!.value).toBe("");
  });

  it("tolerates missing inputs", async () => {
    for (const el of document.querySelectorAll("#settings-modal input, #settings-modal select"))
      el.remove();
    initDom();
    stubFetch(() => jsonResponse(full));
    await openSettingsModal();
    expect(dom.settingsModal!.open).toBe(true);
  });

  it("does nothing without the dialog", async () => {
    document.body.innerHTML = "";
    initDom();
    const f = stubFetch(() => jsonResponse(full));
    await openSettingsModal();
    expect(f).not.toHaveBeenCalled();
  });

  it("reports load failures", async () => {
    stubFetch(() => jsonResponse({}, { ok: false, status: 500 }));
    await openSettingsModal();
    expect(toast()).toContain("Failed to load settings");
    expect(toastIsError()).toBe(true);
    expect(toasts()[0].textContent).toBe("Loading configuration...");
  });
});

describe("saveSettings", () => {
  const save = async () => {
    const f = stubFetch(() => jsonResponse({ success: true }));
    await saveSettings();
    return JSON.parse(f.mock.calls.find((c) => c[1]?.method === "POST")![1]!.body as string);
  };

  it("posts nothing the user did not change, whatever is unset", async () => {
    for (const settings of [full, {}, { ...full, runner_memory: "", runner_cpus: 0 }]) {
      stubFetch(() => jsonResponse(settings));
      await openSettingsModal();
      expect(await save()).toEqual({});
    }
  });

  it("posts only the changed field, and an emptied memory as empty", async () => {
    stubFetch(() => jsonResponse(full));
    await openSettingsModal();
    dom.inputRunnerMemory!.value = "";
    expect(await save()).toEqual({ runner_memory: "" });
    stubFetch(() => jsonResponse(full));
    await openSettingsModal();
    dom.checkboxCacheEnabled!.checked = false;
    expect(await save()).toEqual({ cache_enabled: false });
  });

  it("does not overwrite a setting changed elsewhere while the dialog is open", async () => {
    stubFetch(() => jsonResponse(full));
    await openSettingsModal();
    stubFetch(() => jsonResponse({ ...full, max_runners: 9 }));
    await loadSettings();
    dom.inputMinRunners!.value = "1";
    expect(await save()).toEqual({ min_runners: 1 });
  });

  it("posts every changed form value and refreshes", async () => {
    stubFetch(() => jsonResponse({ auto_route_vm: false }));
    await openSettingsModal();
    dom.inputMaxRunners!.value = "7";
    dom.inputMinRunners!.value = "2";
    dom.inputRunnerCpus!.value = "4";
    dom.inputRunnerMemory!.value = "8G";
    dom.selectRunnerBackend!.value = "vm";
    dom.selectRunnerArch!.value = "arm64";
    dom.checkboxAutoRouteVm!.checked = true;
    dom.selectNativeOverride!.value = "on";
    dom.inputPollInterval!.value = "20";
    dom.inputDiscoveryInterval!.value = "600";
    dom.checkboxCacheEnabled!.checked = true;
    dom.checkboxActionsCacheEnabled!.checked = true;
    dom.checkboxProxiesEnabled!.checked = true;
    dom.inputCacheDir!.value = "/c";
    const f = stubFetch(() => jsonResponse({ success: true }));
    await saveSettings();
    const post = f.mock.calls.find((c) => c[1]?.method === "POST")!;
    expect(JSON.parse(post[1]!.body as string)).toEqual(full);
    expect(dom.settingsModal!.open).toBe(false);
    expect(toast()).toContain("Settings updated");
    expect(toastIsError()).toBe(false);
    expect(toasts().map((t) => t.textContent)).toContain("Applying configuration update...");
    // Reloads the settings and the fleet afterwards.
    const gets = f.mock.calls
      .filter((c) => !c[1]?.method || c[1].method === "GET")
      .map((c) => String(c[0]));
    expect(gets.some((u) => u.endsWith("/api/settings"))).toBe(true);
    expect(gets.some((u) => u.endsWith("/api/fleet"))).toBe(true);
  });

  it("omits optional fields whose inputs are missing", async () => {
    for (const el of document.querySelectorAll("#settings-modal input, #settings-modal select")) {
      if (!["input-max-runners", "input-min-runners"].includes(el.id)) el.remove();
    }
    initDom();
    stubFetch(() => jsonResponse(full));
    await openSettingsModal();
    dom.inputMaxRunners!.value = "1";
    dom.inputMinRunners!.value = "0";
    const f = stubFetch(() => jsonResponse({ success: true }));
    await saveSettings();
    const post = f.mock.calls.find((c) => c[1]?.method === "POST")!;
    expect(JSON.parse(post[1]!.body as string)).toEqual({ max_runners: 1, min_runners: 0 });
  });

  it("reports failures", async () => {
    stubFetch(() => jsonResponse({}, { ok: false }));
    await saveSettings();
    expect(toast()).toContain("Failed to save settings");
    expect(toastIsError()).toBe(true);
  });

  it("trims the memory and cache directory", async () => {
    dom.inputMaxRunners!.value = "1";
    dom.inputMinRunners!.value = "0";
    dom.inputRunnerMemory!.value = "  8G ";
    dom.inputCacheDir!.value = " /cache  ";
    const f = stubFetch(() => jsonResponse({ success: true }));
    await saveSettings();
    const body = JSON.parse(f.mock.calls.find((c) => c[1]?.method === "POST")![1]!.body as string);
    expect(body.runner_memory).toBe("8G");
    expect(body.host_cache_dir).toBe("/cache");
  });

  it("does not save without the dialog", async () => {
    const f = stubFetch(() => jsonResponse({}));
    (dom as { settingsModal: HTMLDialogElement | null }).settingsModal = null;
    await saveSettings();
    expect(f).not.toHaveBeenCalled();
  });

  it("bails out when required elements are missing", async () => {
    const f = stubFetch(() => jsonResponse({}));
    dom.inputMinRunners!.remove();
    initDom();
    await saveSettings();
    dom.settingsModal!.remove();
    initDom();
    await saveSettings();
    expect(f).not.toHaveBeenCalled();
  });
});

describe("runner mode and minutes in the dialog", () => {
  const routed = { ...full, runner_mode: "auto", minutes_threshold: 50, minutes_on_unknown: "take", actions_included_minutes: 2000 };
  const posted = (f: ReturnType<typeof stubFetch>) => {
    const c = f.mock.calls.find((x) => x[1]?.method === "POST");
    return c ? JSON.parse(c[1]!.body as string) : undefined;
  };
  const pickMode = (m: string) => {
    const r = document.querySelector<HTMLInputElement>(`input[name="runner_mode"][value="${m}"]`)!;
    r.checked = true;
    r.dispatchEvent(new Event("change", { bubbles: true }));
  };

  it("fills the mode controls and explanation from the settings", async () => {
    stubFetch(() => jsonResponse({ ...routed, runner_mode: "zero" }));
    await openSettingsModal();
    expect(document.querySelector<HTMLInputElement>('input[name="runner_mode"]:checked')!.value).toBe("zero");
    expect(dom.inputMinutesThreshold!.value).toBe("50");
    expect(dom.inputMinutesThreshold!.disabled).toBe(true);
    expect(dom.selectMinutesOnUnknown!.value).toBe("take");
    expect(dom.inputActionsIncluded!.value).toBe("2000");
    expect(dom.runnerModeHelp!.textContent).toContain("run-zero");
    pickMode("auto");
    expect(dom.inputMinutesThreshold!.disabled).toBe(false);
    expect(dom.runnerModeHelp!.textContent).toContain("minutes remain");
  });

  it("says the hosted-label claim is unverified while run-zero may claim it", async () => {
    stubFetch(() => jsonResponse(routed));
    await openSettingsModal();
    expect(dom.runnerModeNote!.textContent).toContain("Not verified yet");
    expect(dom.runnerModeNote!.hidden).toBe(false);
    pickMode("github");
    expect(dom.runnerModeNote!.hidden).toBe(true);
    expect(dom.runnerModeHelp!.textContent).toContain("LEAVE_GRACE does not apply");
  });

  it("tolerates a dialog without the explanation line", async () => {
    document.getElementById("runner-mode-help")?.remove();
    initDom();
    stubFetch(() => jsonResponse({ ...routed, minutes_on_unknown: "leave" }));
    await openSettingsModal();
    expect(dom.selectMinutesOnUnknown!.value).toBe("leave");
  });

  it("defaults the controls when the server omits the keys", async () => {
    stubFetch(() => jsonResponse(full));
    await openSettingsModal();
    expect(document.querySelector<HTMLInputElement>('input[name="runner_mode"]:checked')!.value).toBe("auto");
    expect(dom.selectMinutesOnUnknown!.value).toBe("take");
    expect(dom.inputActionsIncluded!.value).toBe("");
  });

  it("does not post the threshold when its input is disabled (non-auto mode)", async () => {
    stubFetch(() => jsonResponse(routed));
    await openSettingsModal();
    dom.inputMinutesThreshold!.value = "99";
    pickMode("zero");
    expect(dom.inputMinutesThreshold!.disabled).toBe(true);
    const f = stubFetch(() => jsonResponse({ success: true }));
    await saveSettings();
    expect(posted(f).runner_mode).toBe("zero");
    expect(posted(f)).not.toHaveProperty("minutes_threshold");
  });

  it("keeps the changed-fields baseline captured when the dialog opened", async () => {
    stubFetch(() => jsonResponse(routed));
    await openSettingsModal();
    // A background refresh overwrites state while the dialog is open.
    stubFetch(() => jsonResponse({ ...routed, runner_mode: "github", minutes_on_unknown: "leave" }));
    await loadSettings();
    expect(state.latestSettings!.runner_mode).toBe("github");
    pickMode("github");
    const f = stubFetch(() => jsonResponse({ success: true }));
    await saveSettings();
    expect(posted(f).runner_mode).toBe("github");
    expect(posted(f)).not.toHaveProperty("minutes_on_unknown");
  });

  it("posts only the changed routing fields", async () => {
    stubFetch(() => jsonResponse(routed));
    await openSettingsModal();
    let f = stubFetch(() => jsonResponse({ success: true }));
    await saveSettings();
    for (const k of ["runner_mode", "minutes_threshold", "minutes_on_unknown", "actions_included_minutes"])
      expect(posted(f)).not.toHaveProperty(k);
    stubFetch(() => jsonResponse(routed));
    await openSettingsModal();
    pickMode("github");
    dom.selectMinutesOnUnknown!.value = "leave";
    f = stubFetch(() => jsonResponse({ success: true }));
    await saveSettings();
    expect(posted(f).runner_mode).toBe("github");
    expect(posted(f).minutes_on_unknown).toBe("leave");
    expect(posted(f)).not.toHaveProperty("minutes_threshold");
  });

  it("posts a changed threshold and allowance as numbers", async () => {
    stubFetch(() => jsonResponse(routed));
    await openSettingsModal();
    dom.inputMinutesThreshold!.value = "0";
    dom.inputActionsIncluded!.value = "3000";
    const f = stubFetch(() => jsonResponse({ success: true }));
    await saveSettings();
    expect(posted(f).minutes_threshold).toBe(0);
    expect(posted(f).actions_included_minutes).toBe(3000);
  });

  it("blocks a negative value client-side and keeps the dialog open", async () => {
    stubFetch(() => jsonResponse(routed));
    await openSettingsModal();
    dom.inputMinutesThreshold!.value = "-1";
    const f = stubFetch(() => jsonResponse({ success: true }));
    await saveSettings();
    expect(posted(f)).toBeUndefined();
    expect(toast()).toContain("minutes threshold must be a number >= 0");
    expect(toastIsError()).toBe(true);
    expect(dom.settingsModal!.open).toBe(true);
  });

  it("shows the server's 400 message", async () => {
    stubFetch(() => jsonResponse(routed));
    await openSettingsModal();
    pickMode("zero");
    stubFetch(() => jsonResponse({ error: "bad runner_mode" }, { ok: false, status: 400 }));
    await saveSettings();
    expect(toast()).toContain("bad runner_mode");
    expect(toastIsError()).toBe(true);
  });
});

describe("inline error region in the settings dialog", () => {
  const routed = { ...full, runner_mode: "auto", minutes_threshold: 50, minutes_on_unknown: "take", actions_included_minutes: 2000 };
  const pickMode = (m: string) => {
    const r = document.querySelector<HTMLInputElement>(`input[name="runner_mode"][value="${m}"]`)!;
    r.checked = true;
    r.dispatchEvent(new Event("change", { bubbles: true }));
  };
  const region = () => document.querySelector<HTMLElement>("#settings-modal [role='alert']");

  it("shows the server's 400 message inside the dialog, which stays open", async () => {
    stubFetch(() => jsonResponse(routed));
    await openSettingsModal();
    pickMode("zero");
    stubFetch(() => jsonResponse({ error: "bad runner_mode" }, { ok: false, status: 400 }));
    await saveSettings();
    expect(region()).not.toBeNull();
    expect(region()!.hidden).toBe(false);
    expect(region()!.textContent).toContain("bad runner_mode");
    expect(dom.settingsModal!.open).toBe(true);
  });

  it("scrolls to an error, not when it clears one", async () => {
    const scroll = vi.spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {});
    stubFetch(() => jsonResponse(routed));
    await openSettingsModal();
    expect(scroll).not.toHaveBeenCalled();
    dom.inputMinutesThreshold!.value = "-1";
    await saveSettings();
    expect(scroll.mock.contexts).toEqual([region()]);
    expect(scroll).toHaveBeenCalledWith({ block: "nearest" });
  });

  it("shows a client-side validation message inside the dialog", async () => {
    stubFetch(() => jsonResponse(routed));
    await openSettingsModal();
    dom.inputMinutesThreshold!.value = "-1";
    stubFetch(() => jsonResponse({ success: true }));
    await saveSettings();
    expect(region()!.textContent).toContain("minutes threshold must be a number >= 0");
    expect(region()!.hidden).toBe(false);
  });

  it("renders the message as text, not HTML", async () => {
    stubFetch(() => jsonResponse(routed));
    await openSettingsModal();
    pickMode("zero");
    stubFetch(() => jsonResponse({ error: "<img src=x onerror=alert(1)>" }, { ok: false, status: 400 }));
    await saveSettings();
    expect(region()!.querySelector("img")).toBeNull();
    expect(region()!.textContent).toContain("<img src=x");
  });

  it("clears on the next edit and on the next save, and on reopening", async () => {
    stubFetch(() => jsonResponse(routed));
    await openSettingsModal();
    dom.inputMinutesThreshold!.value = "-1";
    await saveSettings();
    expect(region()!.hidden).toBe(false);
    document.getElementById("settings-form")!.dispatchEvent(new Event("input", { bubbles: true }));
    expect(region()!.hidden).toBe(true);
    expect(region()!.textContent).toBe("");

    await saveSettings();
    expect(region()!.hidden).toBe(false);
    dom.inputMinutesThreshold!.value = "10";
    stubFetch(() => jsonResponse({ success: true }));
    await saveSettings();
    expect(region()!.hidden).toBe(true);

    dom.inputMinutesThreshold!.value = "-1";
    await saveSettings();
    await openSettingsModal();
    expect(region()!.hidden).toBe(true);
  });
});

describe("settings dialog accessibility", () => {
  const modal = () => document.getElementById("settings-modal")!;

  it("labels the mode radio group and links its help text", () => {
    const group = modal().querySelector('[role="radiogroup"]')!;
    expect(group).not.toBeNull();
    const name = group.getAttribute("aria-labelledby");
    expect(name ? document.getElementById(name)?.textContent?.trim() : group.getAttribute("aria-label")).toBeTruthy();
    expect(group.getAttribute("aria-describedby")).toBe("runner-mode-help runner-mode-note");
    expect(document.getElementById("runner-mode-help")).not.toBeNull();
  });

  it("associates labels with the new controls", () => {
    for (const id of ["input-minutes-threshold", "select-minutes-on-unknown", "input-actions-included"])
      expect(modal().querySelector(`label[for="${id}"]`), id).not.toBeNull();
  });

  it("notes that the threshold is only used in Auto mode and updates it on change", async () => {
    stubFetch(() => jsonResponse({ ...full, runner_mode: "zero" }));
    await openSettingsModal();
    const note = document.getElementById("minutes-threshold-note")!;
    expect(dom.inputMinutesThreshold!.getAttribute("aria-describedby")).toBe("minutes-threshold-note");
    expect(note.textContent).toContain("Only used in Auto mode");
    expect(note.hidden).toBe(false);
    const auto = document.querySelector<HTMLInputElement>('input[name="runner_mode"][value="auto"]')!;
    auto.checked = true;
    auto.dispatchEvent(new Event("change", { bubbles: true }));
    expect(note.hidden).toBe(true);
  });
});

describe("settings dialog without optional markup", () => {
  const openWithout = async (...ids: string[]) => {
    for (const id of ids) document.getElementById(id)?.remove();
    initDom();
    stubFetch(() => jsonResponse(full));
    await openSettingsModal();
  };

  it("opens when the settings form element is missing", async () => {
    document.getElementById("settings-form")!.id = "renamed-form";
    stubFetch(() => jsonResponse(full));
    await openSettingsModal();
    expect(dom.settingsModal!.open).toBe(true);
  });

  it("tolerates a missing inline error region when reporting a save error", async () => {
    await openWithout("settings-error");
    dom.inputMinutesThreshold!.value = "-1";
    stubFetch(() => jsonResponse({ success: true }));
    await saveSettings();
    expect(toast()).toContain("minutes threshold must be a number >= 0");
    expect(toastIsError()).toBe(true);
  });

  it("tolerates a missing threshold note", async () => {
    await openWithout("minutes-threshold-note");
    expect(dom.settingsModal!.open).toBe(true);
  });

  it("tolerates a missing label-claim note", async () => {
    await openWithout("runner-mode-note");
    expect(dom.runnerModeNote).toBeNull();
    expect(dom.settingsModal!.open).toBe(true);
  });
});

describe("saving without an opened baseline", () => {
  const load = async () => {
    vi.resetModules();
    const helpers = await import("../test/helpers");
    helpers.mountDashboard();
    const fresh = {
      settings: await import("./settings"),
      state: (await import("./state")).state,
      dom: (await import("./dom")).dom,
      helpers,
    };
    return fresh;
  };

  it("falls back to the last loaded settings", async () => {
    const { settings, state: st, dom: d, helpers } = await load();
    st.latestSettings = { ...full, runner_mode: "zero" };
    d.inputMaxRunners!.value = "7";
    d.inputMinRunners!.value = "2";
    const f = helpers.stubFetch(() => helpers.jsonResponse({ success: true }));
    await settings.saveSettings();
    const body = JSON.parse(f.mock.calls.find((x) => x[1]?.method === "POST")![1]!.body as string);
    expect(body).toHaveProperty("runner_mode", "auto");
  });

  it("falls back to empty settings when nothing was ever loaded", async () => {
    const { settings, state: st, dom: d, helpers } = await load();
    expect(st.latestSettings).toBeNull();
    d.inputMaxRunners!.value = "7";
    d.inputMinRunners!.value = "2";
    const f = helpers.stubFetch(() => helpers.jsonResponse({ success: true }));
    await settings.saveSettings();
    expect(f.mock.calls.some((x) => x[1]?.method === "POST")).toBe(true);
  });
});
