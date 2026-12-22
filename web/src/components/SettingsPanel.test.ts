import { describe, expect, it, vi } from "vitest";
import { jsonResponse, stubFetch } from "../../test/helpers";
import { SettingsPanelComponent } from "./SettingsPanel";

const full = {
  max_runners: 5,
  max_runners_macos: 2,
  max_runners_windows: 2,
  min_runners: 1,
  runner_cpus: 2,
  runner_memory: "8G",
  runner_backend: "docker",
  auto_route_vm: true,
  runner_arch: "arm64",
  native_arch_override: "all",
  poll_interval: 7,
  discovery_interval: 60,
  cache_enabled: true,
  proxies_enabled: false,
  host_cache_dir: "/cache",
};

const setup = () => {
  const c = document.body.appendChild(document.createElement("div"));
  return { c, p: new SettingsPanelComponent(c) };
};
const flush = () => new Promise((r) => setTimeout(r, 0));
const field = (c: HTMLElement, n: string) => c.querySelector<HTMLInputElement>(`[name="${n}"]`)!;

describe("SettingsPanelComponent", () => {
  it("shows loading, then settings", async () => {
    stubFetch(() => jsonResponse(full));
    const { c, p } = setup();
    const done = p.load();
    expect(c.textContent).toContain("Loading runtime settings...");
    await done;
    expect(field(c, "max_runners").value).toBe("5");
    expect(field(c, "max_runners_macos").value).toBe("2");
    expect(field(c, "max_runners_windows").value).toBe("2");
    expect(field(c, "host_cache_dir").value).toBe("/cache");
    expect(c.querySelector<HTMLOptionElement>('option[value="docker"]')!.selected).toBe(true);
  });

  it("falls back to defaults and shows load errors", async () => {
    stubFetch(() => jsonResponse({}, { ok: false, status: 500, statusText: "Err" }));
    const { c, p } = setup();
    await p.load();
    expect(c.textContent).toContain("Failed to load settings: Failed to fetch settings: 500 Err");
    expect(field(c, "max_runners").value).toBe("3");
    expect(field(c, "max_runners_macos").value).toBe("2");
    expect(field(c, "max_runners_windows").value).toBe("2");
    expect(field(c, "runner_memory").value).toBe("4G");
    expect(field(c, "host_cache_dir").value).toBe("");
  });

  it("selects every backend and arch option", async () => {
    const backends = ["auto", "docker", "orbstack-vm", "tart", "utm", "parallels", "android", "wsl2", "multipass"];
    const arches = ["both", "arm64", "amd64"];
    for (const [i, b] of backends.entries()) {
      stubFetch(() =>
        jsonResponse({
          ...full,
          runner_backend: b,
          runner_arch: arches[i % 3],
          auto_route_vm: i % 2 === 0,
          cache_enabled: i % 2 === 1,
          proxies_enabled: i % 2 === 0,
          native_arch_override: i % 2 ? "" : "x",
          host_cache_dir: i % 2 ? "" : "/c",
        }),
      );
      const { c, p } = setup();
      await p.load();
      expect(c.querySelector<HTMLOptionElement>(`option[value="${b}"]`)!.selected).toBe(true);
      expect(c.querySelector<HTMLOptionElement>(`option[value="${arches[i % 3]}"]`)!.selected).toBe(true);
    }
  });

  it("saves settings with a rotated token", async () => {
    const calls: { url: string; init?: RequestInit }[] = [];
    stubFetch((url, init) => {
      calls.push({ url, init });
      return jsonResponse(full);
    });
    const { c, p } = setup();
    await p.load();
    field(c, "access_token").value = "  tok  ";
    c.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true }));
    await flush();
    await flush();
    const post = calls.find((x) => x.init?.method === "POST")!;
    const body = JSON.parse(post.init!.body as string);
    expect(body.access_token).toBe("tok");
    expect(body.auto_route_vm).toBe(true);
    expect(body.proxies_enabled).toBe(false);
    expect(c.textContent).toContain("✓ Settings applied live");
  });

  it("saves without a token and reports failures", async () => {
    const f = stubFetch(() => jsonResponse(full));
    const { c, p } = setup();
    await p.load();
    c.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true }));
    await flush();
    await flush();
    const post = f.mock.calls.find((x) => x[1]?.method === "POST")!;
    expect(JSON.parse(post[1]!.body as string).access_token).toBeUndefined();

    stubFetch(() => jsonResponse({ error: "nope" }, { ok: false }));
    c.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true }));
    await flush();
    await flush();
    expect(c.textContent).toContain("✗ Error saving settings: nope");
    vi.restoreAllMocks();
  });

  describe("runner mode and minutes", () => {
    const routed = { ...full, runner_mode: "auto", minutes_threshold: 50, minutes_on_unknown: "take", actions_included_minutes: 2000 };
    const submit = async (c: HTMLElement) => {
      c.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true }));
      await flush();
      await flush();
    };
    const postBody = (f: ReturnType<typeof stubFetch>) =>
      JSON.parse(f.mock.calls.find((x) => x[1]?.method === "POST")![1]!.body as string);

    it("renders the three modes, the threshold, unknown policy and allowance", async () => {
      stubFetch(() => jsonResponse(routed));
      const { c, p } = setup();
      await p.load();
      const modes = [...c.querySelectorAll<HTMLInputElement>('input[name="runner_mode"]')];
      expect(modes.map((m) => m.value)).toEqual(["auto", "zero", "github"]);
      expect(modes.find((m) => m.checked)!.value).toBe("auto");
      expect(c.textContent).toContain("Auto");
      expect(c.textContent).toContain("Always run-zero");
      expect(c.textContent).toContain("Always GitHub");
      expect(c.querySelector("#runner-mode-help")!.textContent).toContain("minutes remain");
      expect(field(c, "minutes_threshold").value).toBe("50");
      expect(field(c, "minutes_threshold").disabled).toBe(false);
      expect(field(c, "minutes_on_unknown").value).toBe("take");
      expect(field(c, "actions_included_minutes").value).toBe("2000");
    });

    it("preselects the leave policy", async () => {
      stubFetch(() => jsonResponse({ ...routed, minutes_on_unknown: "leave" }));
      const { c, p } = setup();
      await p.load();
      expect(field(c, "minutes_on_unknown").value).toBe("leave");
    });

    it("disables the threshold outside auto and updates the explanation", async () => {
      stubFetch(() => jsonResponse({ ...routed, runner_mode: "github" }));
      const { c, p } = setup();
      await p.load();
      expect(field(c, "minutes_threshold").disabled).toBe(true);
      expect(c.querySelector("#runner-mode-help")!.textContent).toContain("GitHub");
      const auto = c.querySelector<HTMLInputElement>('input[name="runner_mode"][value="auto"]')!;
      auto.checked = true;
      auto.dispatchEvent(new Event("change", { bubbles: true }));
      expect(field(c, "minutes_threshold").disabled).toBe(false);
      expect(c.querySelector("#runner-mode-help")!.textContent).toContain("minutes remain");
    });

    it("defaults when the server omits the new keys", async () => {
      stubFetch(() => jsonResponse(full));
      const { c, p } = setup();
      await p.load();
      expect(c.querySelector<HTMLInputElement>('input[name="runner_mode"]:checked')!.value).toBe("auto");
      expect(field(c, "minutes_on_unknown").value).toBe("take");
      expect(field(c, "actions_included_minutes").value).toBe("");
    });

    it("saves without loaded settings, posting only fields that differ from the defaults", async () => {
      const f = stubFetch((_url, init) => (init?.method === "POST" ? jsonResponse(routed) : jsonResponse({}, { ok: false, status: 500 })));
      const { c, p } = setup();
      await p.load();
      await submit(c);
      expect(postBody(f)).not.toHaveProperty("runner_mode");
    });

    it("posts none of the new fields when nothing changed", async () => {
      const f = stubFetch(() => jsonResponse(routed));
      const { c, p } = setup();
      await p.load();
      await submit(c);
      const body = postBody(f);
      for (const k of ["runner_mode", "minutes_threshold", "minutes_on_unknown", "actions_included_minutes"])
        expect(body).not.toHaveProperty(k);
    });

    it("posts only the changed new fields", async () => {
      const f = stubFetch(() => jsonResponse(routed));
      const { c, p } = setup();
      await p.load();
      const zero = c.querySelector<HTMLInputElement>('input[name="runner_mode"][value="zero"]')!;
      zero.checked = true;
      field(c, "minutes_on_unknown").value = "leave";
      await submit(c);
      const body = postBody(f);
      expect(body.runner_mode).toBe("zero");
      expect(body.minutes_on_unknown).toBe("leave");
      expect(body).not.toHaveProperty("minutes_threshold");
      expect(body).not.toHaveProperty("actions_included_minutes");
    });

    it("saves in zero mode with the threshold input disabled without throwing", async () => {
      const f = stubFetch(() => jsonResponse(routed));
      const { c, p } = setup();
      await p.load();
      const zero = c.querySelector<HTMLInputElement>('input[name="runner_mode"][value="zero"]')!;
      zero.checked = true;
      zero.dispatchEvent(new Event("change", { bubbles: true }));
      expect(field(c, "minutes_threshold").disabled).toBe(true);
      await submit(c);
      expect(postBody(f).runner_mode).toBe("zero");
      expect(postBody(f)).not.toHaveProperty("minutes_threshold");
      expect(c.textContent).not.toContain("Error saving");
    });

    it("posts a changed threshold and allowance as numbers", async () => {
      const f = stubFetch(() => jsonResponse(routed));
      const { c, p } = setup();
      await p.load();
      field(c, "minutes_threshold").value = "0";
      field(c, "actions_included_minutes").value = "3000";
      await submit(c);
      const body = postBody(f);
      expect(body.minutes_threshold).toBe(0);
      expect(body.actions_included_minutes).toBe(3000);
    });

    it("blocks a negative threshold or allowance before posting", async () => {
      const f = stubFetch(() => jsonResponse(routed));
      const { c, p } = setup();
      await p.load();
      field(c, "minutes_threshold").value = "-5";
      await submit(c);
      expect(f.mock.calls.some((x) => x[1]?.method === "POST")).toBe(false);
      expect(c.textContent).toContain("✗ Error saving settings: minutes threshold must be a number >= 0");
      field(c, "minutes_threshold").value = "50";
      field(c, "actions_included_minutes").value = "-1";
      await submit(c);
      expect(f.mock.calls.some((x) => x[1]?.method === "POST")).toBe(false);
      expect(c.textContent).toContain("plan allowance must be a number >= 0");
    });

    it("shows the server's 400 message", async () => {
      stubFetch((_url, init) =>
        init?.method === "POST" ? jsonResponse({ error: "minutes_threshold must be >= 0" }, { ok: false, status: 400 }) : jsonResponse(routed),
      );
      const { c, p } = setup();
      await p.load();
      field(c, "minutes_threshold").value = "10";
      await submit(c);
      expect(c.textContent).toContain("✗ Error saving settings: minutes_threshold must be >= 0");
    });
  });
});
