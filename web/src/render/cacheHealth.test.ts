import { beforeEach, describe, expect, it } from "vitest";
import { mountDashboard } from "../../test/helpers";
import { dom, initDom } from "../dom";
import type { CacheHealth } from "../api/client";
import { renderCacheHealth, renderCacheHealthError } from "./cacheHealth";

const base = (over: Partial<CacheHealth> = {}): CacheHealth => ({
  enabled: true,
  proxies: [
    { name: "npm", software: "Verdaccio", port: 49501, reachable: true, latency_ms: 7 },
    {
      name: "apt",
      software: "apt-cacher-ng",
      port: 49503,
      reachable: true,
      latency_ms: 12,
      hit_rate_pct: 92.8,
      hit_rate_basis: "bytes served from cache",
    },
    { name: "go", software: "Athens", port: 49500, reachable: false },
  ],
  folders: { available: true, folders: [{ name: "npm", bytes: 10, human: "10 B" }] },
  runners_without_proxies: [],
  ...over,
});

const html = () => dom.cacheHealthBody!.innerHTML;
const text = () => dom.cacheHealthBody!.textContent!;

beforeEach(() => {
  mountDashboard();
});

describe("renderCacheHealth", () => {
  it("lists proxies with status, port, latency and hit rate", () => {
    renderCacheHealth(base());
    const rows = dom.cacheHealthBody!.querySelectorAll("tbody tr");
    expect(rows).toHaveLength(3);
    expect(rows[0].classList.contains("ok")).toBe(true);
    expect(rows[0].textContent).toContain(":49501");
    expect(rows[0].textContent).toContain("7 ms");
    expect(rows[0].querySelector(".cache-health-na")!.textContent).toBe("n/a");
    expect(rows[1].textContent).toContain("92.8%");
    expect(rows[1].innerHTML).toContain('title="bytes served from cache"');
    expect(rows[2].classList.contains("down")).toBe(true);
    expect(rows[2].textContent).toContain("unreachable");
    expect(rows[2].querySelector(".cache-health-dot.down")).not.toBeNull();
  });

  it("falls back to an empty basis tooltip", () => {
    const h = base();
    h.proxies = [{ name: "apt", software: "x", port: 1, reachable: true, hit_rate_pct: 50 }];
    renderCacheHealth(h);
    expect(html()).toContain('title=""');
    expect(text()).toContain("50.0%");
  });

  it("shows unreachable for a reachable proxy without a latency", () => {
    const h = base();
    h.proxies = [{ name: "npm", software: "x", port: 1, reachable: true }];
    renderCacheHealth(h);
    expect(text()).toContain("unreachable");
  });

  it("shows the warning banner only when a proxy is down", () => {
    renderCacheHealth(base({ warning: "Proxy unreachable: go <b>" }));
    const warn = dom.cacheHealthBody!.querySelector(".cache-health-warn")!;
    expect(warn.getAttribute("role")).toBe("status");
    expect(warn.textContent).toBe("Proxy unreachable: go <b>");
    renderCacheHealth(base());
    expect(dom.cacheHealthBody!.querySelector(".cache-health-warn")).toBeNull();
  });

  it("says when proxies are disabled", () => {
    renderCacheHealth(base({ enabled: false }));
    expect(text()).toContain("Proxies are disabled");
    renderCacheHealth(base());
    expect(text()).not.toContain("Proxies are disabled");
  });

  it("lists folder sizes, marking partial sizes and an exhausted budget", () => {
    renderCacheHealth(base());
    expect(text()).toContain("10 B");
    expect(text()).not.toContain("at least");
    expect(text()).not.toContain("lower bounds");
    renderCacheHealth(
      base({
        folders: {
          available: true,
          partial: true,
          folders: [{ name: "go-pkg", bytes: 5, human: "5 B", partial: true }],
        },
      }),
    );
    expect(text()).toContain("at least 5 B");
    expect(text()).toContain("lower bounds");
  });

  it("explains missing cache folders", () => {
    renderCacheHealth(base({ folders: { available: false, folders: [] } }));
    expect(text()).toContain("not visible to the daemon");
  });

  it("lists runners that started while a proxy was down", () => {
    renderCacheHealth(base());
    expect(text()).not.toContain("Runners without proxies");
    renderCacheHealth(
      base({ runners_without_proxies: [{ runner: "zero-1", proxies_down: ["go", "npm"] }] }),
    );
    expect(text()).toContain("Runners without proxies");
    expect(text()).toContain("zero-1 started while go, npm was down");
  });

  it("does nothing without the panel", () => {
    document.getElementById("cache-health-body")!.remove();
    initDom();
    expect(() => renderCacheHealth(base())).not.toThrow();
  });

  it("renders exactly the expected text, with nothing between the parts", () => {
    const h = base({
      folders: {
        available: true,
        folders: [
          { name: "npm", bytes: 10, human: "10 B" },
          { name: "go-pkg", bytes: 20, human: "20 B" },
        ],
      },
      runners_without_proxies: [
        { runner: "a", proxies_down: ["go"] },
        { runner: "b", proxies_down: ["npm"] },
      ],
    });
    renderCacheHealth(h);
    const squash = (el: Element) => el.textContent!.replace(/\s+/g, " ").trim();
    expect(squash(dom.cacheHealthBody!.querySelector("tbody")!)).toBe(
      "npm Verdaccio :49501 7 ms n/a apt apt-cacher-ng :49503 12 ms 92.8% go Athens :49500 unreachable n/a",
    );
    expect(squash(dom.cacheHealthBody!.querySelector(".cache-health-folders")!)).toBe(
      "npm10 Bgo-pkg20 B",
    );
    expect(squash(dom.cacheHealthBody!.querySelector(".cache-health-runners")!)).toBe(
      "a started while go was downb started while npm was down",
    );
    expect(squash(dom.cacheHealthBody!)).toBe(
      "ProxyPortLatencyHit rate npm Verdaccio :49501 7 ms n/a apt apt-cacher-ng :49503 12 ms 92.8% go Athens :49500 unreachable n/a Cache folders npm10 Bgo-pkg20 B Runners without proxiesa started while go was downb started while npm was down",
    );
    renderCacheHealth(base({ folders: { available: true, folders: [] } }));
    expect(squash(dom.cacheHealthBody!)).toBe(
      "ProxyPortLatencyHit rate npm Verdaccio :49501 7 ms n/a apt apt-cacher-ng :49503 12 ms 92.8% go Athens :49500 unreachable n/a Cache folders",
    );
    expect(dom.cacheHealthBody!.querySelectorAll(".cache-health-note")).toHaveLength(0);
  });

  it("marks column headers with a scope", () => {
    renderCacheHealth(base());
    const ths = dom.cacheHealthBody!.querySelectorAll("th");
    expect(ths).toHaveLength(4);
    ths.forEach((th) => expect(th.getAttribute("scope")).toBe("col"));
  });

  it("shows a config warning and a stale marker only when set", () => {
    renderCacheHealth(base());
    expect(text()).not.toContain("CACHE_PROXY_HOST");
    expect(dom.cacheHealthBody!.querySelector("[data-stale]")).toBeNull();
    renderCacheHealth(base({ config_warning: "CACHE_PROXY_HOST=x:1 is invalid" }), true);
    expect(text()).toContain("CACHE_PROXY_HOST=x:1 is invalid");
    expect(dom.cacheHealthBody!.querySelector("[data-stale]")!.textContent).toContain(
      "showing the last reading",
    );
    renderCacheHealth(base());
    expect(dom.cacheHealthBody!.querySelector("[data-stale]")).toBeNull();
  });

  it("only touches the DOM when the markup changed", () => {
    renderCacheHealth(base());
    const table = dom.cacheHealthBody!.querySelector("table");
    renderCacheHealth(base());
    expect(dom.cacheHealthBody!.querySelector("table")).toBe(table);
    renderCacheHealth(base({ enabled: false }));
    expect(dom.cacheHealthBody!.querySelector("table")).not.toBe(table);
  });

  it("renders an error state, once", () => {
    renderCacheHealthError();
    expect(text()).toContain("Proxy health is unavailable");
    const note = dom.cacheHealthBody!.firstElementChild;
    renderCacheHealthError();
    expect(dom.cacheHealthBody!.firstElementChild).toBe(note);
  });

  it("the error state does nothing without the panel", () => {
    document.getElementById("cache-health-body")!.remove();
    initDom();
    expect(() => renderCacheHealthError()).not.toThrow();
  });

  it("tolerates a null proxy list from the API", () => {
    renderCacheHealth(base({ proxies: null as unknown as CacheHealth["proxies"] }));
    expect(dom.cacheHealthBody!.querySelectorAll("tbody tr")).toHaveLength(0);
    expect(text()).toContain("Cache folders");
  });
});
