import { client, type SystemSettings } from "./api/client";
import { loadSettings, refreshState } from "./data";
import { dom } from "./dom";
import { state } from "./state";
import { MODE_HELP, LABEL_CLAIM_NOTE, routingChanges, type RunnerMode } from "./routing";
import { showToast } from "./ui";

/** Settings as loaded when the dialog opened; the "changed fields" baseline, unaffected by later refreshes. */
let routingBaseline: SystemSettings | null = null;

/** The form as filled when the dialog opened. Only fields that differ from it are saved, so a default shown for an unset value is not stored. */
let formBaseline: SystemSettings = {};

/**
 * Loads the settings into the form inputs and opens the settings dialog.
 */
export async function openSettingsModal() {
  const { settingsModal, inputMaxRunners, inputMinRunners, inputRunnerCpus, inputRunnerMemory, selectRunnerBackend, selectRunnerArch, checkboxAutoRouteVm, selectNativeOverride, inputPollInterval, inputDiscoveryInterval, checkboxCacheEnabled, checkboxActionsCacheEnabled, checkboxProxiesEnabled, inputCacheDir } = dom;
  if (!settingsModal) return;
  showToast("Loading configuration...");
  setSettingsError();
  const form = document.getElementById("settings-form");
  if (form) form.oninput = () => setSettingsError();
  try {
    const s = await client.getSettings();
    state.latestSettings = s;
    routingBaseline = { ...s };
    if (inputMaxRunners) inputMaxRunners.value = String(s.max_runners ?? 3);
    if (inputMinRunners) inputMinRunners.value = String(s.min_runners ?? 0);
    if (inputRunnerCpus) inputRunnerCpus.value = String(s.runner_cpus ?? 0);
    if (inputRunnerMemory) inputRunnerMemory.value = s.runner_memory || "";
    if (selectRunnerBackend) selectRunnerBackend.value = backendOption(selectRunnerBackend, s.runner_backend || "auto");
    if (selectRunnerArch) selectRunnerArch.value = s.runner_arch || "both";
    if (checkboxAutoRouteVm) checkboxAutoRouteVm.checked = Boolean(s.auto_route_vm);
    if (selectNativeOverride) selectNativeOverride.value = s.native_arch_override || "off";
    if (inputPollInterval) inputPollInterval.value = String(s.poll_interval ?? 10);
    if (inputDiscoveryInterval) inputDiscoveryInterval.value = String(s.discovery_interval ?? 300);
    if (checkboxCacheEnabled) checkboxCacheEnabled.checked = Boolean(s.cache_enabled);
    if (checkboxActionsCacheEnabled) checkboxActionsCacheEnabled.checked = Boolean(s.actions_cache_enabled);
    if (checkboxProxiesEnabled) checkboxProxiesEnabled.checked = Boolean(s.proxies_enabled);
    if (inputCacheDir) inputCacheDir.value = s.host_cache_dir || "";
    fillRoutingControls(s);
    formBaseline = readForm();
    settingsModal.showModal();
  } catch (err) {
    showToast(`Failed to load settings: ${(err as Error).message}`, true);
  }
}

/** The option that stands for a saved backend, which may be an alias such as "orbstack-vm". */
const backendOption = (select: HTMLSelectElement, saved: string) =>
  [...select.options].find((o) => o.dataset.aliases?.split(" ").includes(saved))?.value ?? saved;

/** The current values of the form, without the runner mode and minutes controls. */
function readForm(): SystemSettings {
  const { inputMaxRunners, inputMinRunners, inputRunnerCpus, inputRunnerMemory, selectRunnerBackend, selectRunnerArch, checkboxAutoRouteVm, selectNativeOverride, inputPollInterval, inputDiscoveryInterval, checkboxCacheEnabled, checkboxActionsCacheEnabled, checkboxProxiesEnabled, inputCacheDir } = dom;
  return {
    max_runners: inputMaxRunners ? parseInt(inputMaxRunners.value, 10) : undefined,
    min_runners: inputMinRunners ? parseInt(inputMinRunners.value, 10) : undefined,
    runner_cpus: inputRunnerCpus ? parseInt(inputRunnerCpus.value, 10) || 0 : undefined,
    runner_memory: inputRunnerMemory ? inputRunnerMemory.value.trim() : undefined,
    runner_backend: selectRunnerBackend ? selectRunnerBackend.value : undefined,
    runner_arch: selectRunnerArch ? selectRunnerArch.value : undefined,
    auto_route_vm: checkboxAutoRouteVm ? checkboxAutoRouteVm.checked : undefined,
    native_arch_override: selectNativeOverride ? selectNativeOverride.value : undefined,
    poll_interval: inputPollInterval ? parseInt(inputPollInterval.value, 10) : undefined,
    discovery_interval: inputDiscoveryInterval
      ? parseInt(inputDiscoveryInterval.value, 10)
      : undefined,
    cache_enabled: checkboxCacheEnabled ? checkboxCacheEnabled.checked : undefined,
    actions_cache_enabled: checkboxActionsCacheEnabled ? checkboxActionsCacheEnabled.checked : undefined,
    proxies_enabled: checkboxProxiesEnabled ? checkboxProxiesEnabled.checked : undefined,
    host_cache_dir: inputCacheDir ? inputCacheDir.value.trim() : undefined,
  };
}

/** Shows (or, with no message, clears) the inline error region of the settings dialog. */
function setSettingsError(message = "") {
  const region = document.getElementById("settings-error");
  if (!region) return;
  region.textContent = message;
  region.hidden = !message;
  if (message) region.scrollIntoView?.({ block: "nearest" });
}

/** Reports a failed save: inline in the dialog (the toast alone sits behind the modal) and as a toast. */
function reportSaveError(message: string) {
  setSettingsError(message);
  showToast(`Failed to save settings: ${message}`, true);
}

/** The mode radio buttons of the settings dialog. */
const modeRadios = () =>
  [...document.querySelectorAll<HTMLInputElement>('#settings-form input[name="runner_mode"]')];

/** Applies the selected mode to the threshold input and the explanation line. */
function syncMode(mode: RunnerMode) {
  const { inputMinutesThreshold, runnerModeHelp } = dom;
  const thresholdNote = document.getElementById("minutes-threshold-note");
  if (inputMinutesThreshold) inputMinutesThreshold.disabled = mode !== "auto";
  if (thresholdNote) thresholdNote.hidden = mode === "auto";
  if (runnerModeHelp) runnerModeHelp.textContent = MODE_HELP[mode];
  const { runnerModeNote } = dom;
  if (runnerModeNote) {
    runnerModeNote.textContent = LABEL_CLAIM_NOTE;
    runnerModeNote.hidden = mode === "github"; // run-zero claims nothing then
  }
}

/** Fills the runner mode and minutes controls and binds the mode change handler. */
function fillRoutingControls(s: SystemSettings) {
  const { inputMinutesThreshold, selectMinutesOnUnknown, inputActionsIncluded } = dom;
  const mode = s.runner_mode ?? "auto";
  for (const r of modeRadios()) {
    r.checked = r.value === mode;
    r.onchange = () => syncMode(r.value as RunnerMode);
  }
  if (inputMinutesThreshold) inputMinutesThreshold.value = String(s.minutes_threshold ?? "");
  if (selectMinutesOnUnknown) selectMinutesOnUnknown.value = s.minutes_on_unknown ?? "take";
  if (inputActionsIncluded) inputActionsIncluded.value = String(s.actions_included_minutes ?? "");
  syncMode(mode);
}

/**
 * Submits the settings form to the API, then refreshes settings and fleet state.
 */
export async function saveSettings() {
  const { settingsModal, inputMaxRunners, inputMinRunners } = dom;
  if (!settingsModal) return;
  if (!inputMaxRunners || !inputMinRunners) return;

  const form = readForm();
  const payload = Object.fromEntries(
    Object.entries(form).filter(([key, value]) => !Object.is(value, formBaseline[key as keyof SystemSettings])),
  ) as SystemSettings;

  // Routing fields are posted only when they differ from what was loaded.
  // The baseline is the snapshot taken when the dialog opened, not state.latestSettings,
  // which a background refresh may overwrite while the dialog is open.
  // A disabled threshold (non-auto mode) counts as unchanged, as in a form submit.
  const routing = routingChanges(routingBaseline ?? state.latestSettings ?? {}, {
    mode: modeRadios().find((r) => r.checked)?.value ?? "auto",
    threshold: dom.inputMinutesThreshold?.disabled ? null : (dom.inputMinutesThreshold?.value ?? ""),
    onUnknown: dom.selectMinutesOnUnknown?.value ?? "take",
    included: dom.inputActionsIncluded?.value ?? "",
  });
  if ("error" in routing) {
    reportSaveError(routing.error);
    return;
  }
  Object.assign(payload, routing.changes);

  setSettingsError();
  showToast("Applying configuration update...");
  try {
    await client.updateSettings(payload);
    settingsModal.close();
    showToast("✓ Settings updated successfully (.env updated)");
    loadSettings();
    refreshState();
  } catch (err) {
    reportSaveError((err as Error).message);
  }
}
