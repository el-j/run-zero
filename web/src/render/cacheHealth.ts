import { dom } from "../dom";
import { escapeHtml } from "../format";
import type { CacheHealth } from "../api/client";

type Proxy = CacheHealth["proxies"][number];

function proxyRow(p: Proxy): string {
  const dot = p.reachable ? "ok" : "down";
  const latency = p.reachable && p.latency_ms != null ? `${p.latency_ms} ms` : "unreachable";
  const rate =
    p.hit_rate_pct == null
      ? `<span class="cache-health-na" title="This proxy does not expose a hit rate without side effects">n/a</span>`
      : `<span title="${escapeHtml(p.hit_rate_basis ?? "")}">${p.hit_rate_pct.toFixed(1)}%</span>`;
  return `<tr class="cache-health-row ${dot}">
    <td><span class="cache-health-dot ${dot}"></span>${escapeHtml(p.name)}
      <span class="cache-health-sw">${escapeHtml(p.software)}</span></td>
    <td class="font-mono">:${p.port}</td>
    <td class="font-mono">${latency}</td>
    <td class="font-mono">${rate}</td>
  </tr>`;
}

function foldersHtml(folders: CacheHealth["folders"]): string {
  if (!folders.available) {
    return `<div class="cache-health-note">Cache folders are not visible to the daemon (HOST_CACHE_DIR unset or not mounted).</div>`;
  }
  const items = folders.folders
    .map(
      (f) =>
        `<li><span>${escapeHtml(f.name)}</span><span class="font-mono">${f.partial ? "at least " : ""}${escapeHtml(f.human)}</span></li>`,
    )
    .join("");
  const note = folders.partial
    ? `<div class="cache-health-note">Size scan stopped at its time/entry budget; sizes are lower bounds and some folders may be missing.</div>`
    : "";
  return `<ul class="cache-health-folders">${items}</ul>${note}`;
}

function runnersHtml(notes: CacheHealth["runners_without_proxies"]): string {
  if (notes.length === 0) return "";
  const items = notes
    .map(
      (n) =>
        `<li><span class="font-mono">${escapeHtml(n.runner)}</span> started while ${escapeHtml(n.proxies_down.join(", "))} was down</li>`,
    )
    .join("");
  return `<div class="cache-health-sub">Runners without proxies</div><ul class="cache-health-runners">${items}</ul>`;
}

/**
 * Renders the proxy health panel: warning banner, one row per proxy, cache
 * folder sizes and the runners that were started while a proxy was down. The
 * DOM is only replaced when the markup changed, so a poll that finds nothing
 * new does not reset the reader's scroll or selection.
 *
 * @param stale - The last refresh failed; the reading shown is the previous one.
 */
export function renderCacheHealth(h: CacheHealth, stale = false): void {
  const body = dom.cacheHealthBody;
  if (!body) return;
  const staleNote = stale
    ? `<div class="cache-health-note" data-stale>Could not refresh proxy health; showing the last reading.</div>`
    : "";
  const config = h.config_warning
    ? `<div class="cache-health-note">${escapeHtml(h.config_warning)}</div>`
    : "";
  const banner = h.warning
    ? `<div class="cache-health-warn" role="status">${escapeHtml(h.warning)}</div>`
    : "";
  const off = h.enabled
    ? ""
    : `<div class="cache-health-note">Proxies are disabled (PROXIES_ENABLED=false): runners use the public registries.</div>`;
  setBody(
    body,
    `${staleNote}${config}${banner}${off}
    <table class="cache-health-table">
      <thead><tr><th scope="col">Proxy</th><th scope="col">Port</th><th scope="col">Latency</th><th scope="col">Hit rate</th></tr></thead>
      <tbody>${(h.proxies ?? []).map(proxyRow).join("")}</tbody>
    </table>
    <div class="cache-health-sub">Cache folders</div>
    ${foldersHtml(h.folders)}
    ${runnersHtml(h.runners_without_proxies)}`,
  );
}

/** Shows that proxy health could not be loaded and there is no earlier reading. */
export function renderCacheHealthError(): void {
  const body = dom.cacheHealthBody;
  if (!body) return;
  setBody(body, `<div class="cache-health-note">Proxy health is unavailable (the request failed).</div>`);
}

function setBody(body: HTMLElement, html: string): void {
  if (body.dataset.rendered === html) return;
  body.dataset.rendered = html;
  body.innerHTML = html;
}
