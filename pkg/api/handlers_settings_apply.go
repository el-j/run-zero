package api

import (
	"fmt"
	"maps"
	"strconv"

	"github.com/el-j/run-zero/pkg/config"
	"github.com/el-j/run-zero/pkg/state"
)

// prepareSettingsUpdate returns the settings to save for p. It refuses what the
// daemon would not load at its next start.
func prepareSettingsUpdate(cfg *config.Config, p *SettingsPayload) (map[string]string, error) {
	if err := validateSettings(p); err != nil {
		return nil, err
	}
	if err := config.ValidateRouting(p.RunnerMode, p.MinutesThreshold, p.MinutesOnUnknown, p.ActionsIncludedMinutes); err != nil {
		return nil, err
	}

	u := make(map[string]string)
	next := *cfg
	applySettingsFields(u, &next, p)

	env := config.MapEnv(maps.Clone(u))
	if p.MinRunners != nil || p.MaxRunners != nil { // one may clash with the other's current value
		env["MIN_RUNNERS"], env["MAX_RUNNERS"] = strconv.Itoa(next.MinRunners), strconv.Itoa(next.MaxRunners)
	}
	if _, err := config.LoadConfig(env); err != nil {
		return nil, err
	}
	return u, nil
}

// applySettingsInMemory is only called with the settings mutex held, so nobody
// else writes cfg and it may be read directly.
func applySettingsInMemory(cfg *config.Config, st *state.State, p *SettingsPayload) {
	if p.MaxRunners != nil {
		st.SetMaxRunners(*p.MaxRunners)
	}
	if p.MaxRunnersMacOS != nil || p.MaxRunnersWindows != nil {
		mac := cfg.MaxRunnersMacOS
		if p.MaxRunnersMacOS != nil {
			mac = *p.MaxRunnersMacOS
		}
		win := cfg.MaxRunnersWindows
		if p.MaxRunnersWindows != nil {
			win = *p.MaxRunnersWindows
		}
		st.SetPlatformLimits(mac, win)
	}
	cfg.Update(func(c *config.Config) { applySettingsFields(make(map[string]string), c, p) })
}

func applySettingsFields(u map[string]string, cfg *config.Config, p *SettingsPayload) {
	applyInt(u, "MAX_RUNNERS", &cfg.MaxRunners, p.MaxRunners)
	applyInt(u, "MAX_RUNNERS_MACOS", &cfg.MaxRunnersMacOS, p.MaxRunnersMacOS)
	applyInt(u, "MAX_RUNNERS_WINDOWS", &cfg.MaxRunnersWindows, p.MaxRunnersWindows)
	applyInt(u, "MIN_RUNNERS", &cfg.MinRunners, p.MinRunners)
	applyInt(u, "RUNNER_CPUS", &cfg.RunnerCPUs, p.RunnerCPUs)          // 0 = automatic
	applyString(u, "RUNNER_MEMORY", &cfg.RunnerMemory, p.RunnerMemory) // "" = automatic
	applyInt(u, "POLL_INTERVAL", &cfg.PollInterval, p.PollInterval)
	applyBool(u, "AUTO_DISCOVER_REPOS", &cfg.AutoDiscover, p.AutoDiscover)
	applyBool(u, "AUTO_ROUTE_VM", &cfg.AutoRouteVM, p.AutoRouteVM)
	applyBool(u, "PROXIES_ENABLED", &cfg.ProxiesEnabled, p.ProxiesEnabled)
	applyBool(u, "CACHE_ENABLED", &cfg.CacheEnabled, p.CacheEnabled)
	applyBool(u, "ACTIONS_CACHE_ENABLED", &cfg.ActionsCacheEnabled, p.ActionsCacheEnabled)
	applyString(u, "RUNNER_BACKEND", &cfg.RunnerBackend, p.RunnerBackend)
	applyString(u, "RUNNER_ARCH", &cfg.RunnerArch, p.RunnerArch)
	applyString(u, "NATIVE_ARCH_OVERRIDE", &cfg.NativeArchOverride, p.NativeArchOverride)
	applyString(u, "HOST_CACHE_DIR", &cfg.HostCacheDir, p.HostCacheDir)
	applyString(u, "RUNNER_MODE", &cfg.RunnerMode, p.RunnerMode)
	applyInt(u, "MINUTES_THRESHOLD", &cfg.MinutesThreshold, p.MinutesThreshold)
	applyString(u, "MINUTES_ON_UNKNOWN", &cfg.MinutesOnUnknown, p.MinutesOnUnknown)
	applyInt(u, "ACTIONS_INCLUDED_MINUTES", &cfg.ActionsIncludedMinutes, p.ActionsIncludedMinutes)
	applyString(u, "ACCESS_TOKEN", &cfg.AccessToken, nonEmpty(p.AccessToken))
}

// validateSettings checks each number in the payload on its own.
func validateSettings(p *SettingsPayload) error {
	if p.MaxRunners != nil && *p.MaxRunners < 1 {
		return fmt.Errorf("max_runners must be >= 1")
	}
	if p.MinRunners != nil && *p.MinRunners < 0 {
		return fmt.Errorf("min_runners must be >= 0")
	}
	if p.RunnerCPUs != nil && *p.RunnerCPUs < 0 {
		return fmt.Errorf("runner_cpus must be >= 0")
	}
	if p.PollInterval != nil && (*p.PollInterval < 1 || *p.PollInterval > 3600) {
		return fmt.Errorf("poll_interval must be between 1 and 3600")
	}
	if p.MaxRunnersMacOS != nil && (*p.MaxRunnersMacOS < 0 || *p.MaxRunnersMacOS > 2) {
		return fmt.Errorf("max_runners_macos must be between 0 and 2")
	}
	if p.MaxRunnersWindows != nil && *p.MaxRunnersWindows < 0 {
		return fmt.Errorf("max_runners_windows must be >= 0")
	}
	return nil
}

// applyInt, applyBool and applyString set *dst and record the .env update when
// the payload carries a value (v != nil).
func applyInt(u map[string]string, key string, dst, v *int) {
	if v != nil {
		*dst = *v
		u[key] = strconv.Itoa(*v)
	}
}

func applyBool(u map[string]string, key string, dst, v *bool) {
	if v != nil {
		*dst = *v
		u[key] = strconv.FormatBool(*v)
	}
}

func applyString(u map[string]string, key string, dst, v *string) {
	if v != nil {
		*dst = *v
		u[key] = *v
	}
}

// nonEmpty treats an empty string as "not provided".
func nonEmpty(v *string) *string {
	if v == nil || *v == "" {
		return nil
	}
	return v
}
