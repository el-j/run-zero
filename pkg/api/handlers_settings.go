package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/el-j/run-zero/pkg/config"
	"github.com/el-j/run-zero/pkg/settings"
	"github.com/el-j/run-zero/pkg/state"
)

// SettingsPayload is the JSON body of POST /api/settings; nil fields are left unchanged.
type SettingsPayload struct {
	AccessTokenConfigured *bool   `json:"access_token_configured,omitempty"`
	AccessToken           *string `json:"access_token,omitempty"`
	Owner                 *string `json:"owner,omitempty"`
	Org                   *string `json:"org,omitempty"`
	AutoDiscover          *bool   `json:"auto_discover,omitempty"`
	ActiveDays            *int    `json:"active_days,omitempty"`
	RunnerBackend         *string `json:"runner_backend,omitempty"`
	AutoRouteVM           *bool   `json:"auto_route_vm,omitempty"`
	RunnerArch            *string `json:"runner_arch,omitempty"`
	MinRunners            *int    `json:"min_runners,omitempty"`
	MaxRunners            *int    `json:"max_runners,omitempty"`
	MaxRunnersMacOS       *int    `json:"max_runners_macos,omitempty"`
	MaxRunnersWindows     *int    `json:"max_runners_windows,omitempty"`
	RunnerCPUs            *int    `json:"runner_cpus,omitempty"`
	RunnerMemory          *string `json:"runner_memory,omitempty"`
	RepoPriority          *string `json:"repo_priority,omitempty"`
	PollInterval          *int    `json:"poll_interval,omitempty"`
	DiscoveryInterval     *int    `json:"discovery_interval,omitempty"`
	ProxiesEnabled        *bool   `json:"proxies_enabled,omitempty"`
	CacheEnabled          *bool   `json:"cache_enabled,omitempty"`
	// ActionsCacheEnabled is experimental and opt-in: it patches new runners.
	ActionsCacheEnabled    *bool   `json:"actions_cache_enabled,omitempty"`
	HostCacheDir           *string `json:"host_cache_dir,omitempty"`
	NativeArchOverride     *string `json:"native_arch_override,omitempty"`
	RunnerMode             *string `json:"runner_mode,omitempty"`
	MinutesThreshold       *int    `json:"minutes_threshold,omitempty"`
	MinutesOnUnknown       *string `json:"minutes_on_unknown,omitempty"`
	ActionsIncludedMinutes *int    `json:"actions_included_minutes,omitempty"`
}

func handleSettings(live *config.Config, st *state.State) http.HandlerFunc {
	var mu sync.Mutex // one update at a time: they share a file and the config
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			cfg := live.Snapshot()
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"access_token_configured":  cfg.AccessToken != "",
				"owner":                    cfg.Owner,
				"org":                      cfg.Org,
				"auto_discover":            cfg.AutoDiscover,
				"active_days":              cfg.ActiveDays,
				"runner_backend":           cfg.RunnerBackend,
				"auto_route_vm":            cfg.AutoRouteVM,
				"runner_arch":              cfg.RunnerArch,
				"min_runners":              cfg.MinRunners,
				"max_runners":              cfg.MaxRunners,
				"max_runners_macos":        cfg.MaxRunnersMacOS,
				"max_runners_windows":      cfg.MaxRunnersWindows,
				"runner_cpus":              cfg.RunnerCPUs,
				"runner_memory":            cfg.RunnerMemory,
				"repo_priority":            cfg.RepoPriority,
				"poll_interval":            cfg.PollInterval,
				"discovery_interval":       cfg.DiscoveryInterval,
				"proxies_enabled":          cfg.ProxiesEnabled,
				"cache_enabled":            cfg.CacheEnabled,
				"actions_cache_enabled":    cfg.ActionsCacheEnabled,
				"host_cache_dir":           cfg.HostCacheDir,
				"native_arch_override":     cfg.NativeArchOverride,
				"runner_mode":              cfg.RunnerMode,
				"minutes_threshold":        cfg.MinutesThreshold,
				"minutes_on_unknown":       cfg.MinutesOnUnknown,
				"actions_included_minutes": cfg.ActionsIncludedMinutes,
			})
		case http.MethodPost:
			var p SettingsPayload
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
				writeError(w, http.StatusBadRequest, "Invalid JSON payload")
				return
			}
			mu.Lock()
			defer mu.Unlock()
			envUp, err := prepareSettingsUpdate(live, &p)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			// Persist first: a failed write leaves the running configuration as it was.
			// Saved in the persistent state dir (not ./.env, which in the container
			// is thrown away on restart); loaded over the environment at startup.
			if err := settings.UpdateDotEnv(config.SettingsOverridesPath(), envUp); err != nil {
				st.AppendLog(fmt.Sprintf("[Go Engine] ⚠️ Settings could not be saved: %v", err))
				writeError(w, http.StatusInternalServerError, "Settings could not be saved: "+err.Error())
				return
			}
			applySettingsInMemory(live, st, &p)
			st.AppendLog("[Go Engine] ⚙️ Updated runtime system settings (saved to " + config.SettingsOverridesPath() + ").")
			writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "message": "Settings updated successfully"})
		default:
			writeError(w, http.StatusMethodNotAllowed, "Method not allowed")
		}
	}
}
