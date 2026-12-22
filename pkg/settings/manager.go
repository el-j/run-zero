package settings

import (
	"fmt"
	"strconv"
	"sync"

	"github.com/el-j/run-zero/pkg/config"
)

// SettingsUpdate holds fields that can be updated dynamically at runtime.
type SettingsUpdate struct {
	AccessToken       *string
	Owner             *string
	Org               *string
	AutoDiscover      *bool
	ActiveDays        *int
	RunnerBackend     *string
	AutoRouteVM       *bool
	RunnerArch        *string
	MinRunners        *int
	MaxRunners        *int
	MaxRunnersMacOS   *int
	MaxRunnersWindows *int
	PollInterval      *int
	DiscoveryInterval *int
	ProxiesEnabled    *bool
	CacheEnabled      *bool
	HostCacheDir      *string
	// RunnerMode is auto, zero or github.
	RunnerMode *string
	// MinutesThreshold is the remaining-minutes cutoff for auto mode (>= 0).
	MinutesThreshold *int
	// MinutesOnUnknown is take or leave.
	MinutesOnUnknown *string
	// ActionsIncludedMinutes overrides the plan allowance (>= 0, 0 = unset).
	ActionsIncludedMinutes *int
}

// Manager coordinates live in-memory settings mutation and disk persistence.
type Manager struct {
	mu          sync.RWMutex
	cfg         *config.Config
	envPath     string
	subscribers []func(*config.Config)
}

// NewManager creates a dynamic settings manager.
func NewManager(cfg *config.Config, envPath string) *Manager {
	return &Manager{
		cfg:         cfg,
		envPath:     envPath,
		subscribers: make([]func(*config.Config), 0),
	}
}

// Get returns the current live config.
func (m *Manager) Get() *config.Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

// Subscribe registers a listener invoked when configuration changes.
func (m *Manager) Subscribe(fn func(*config.Config)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.subscribers = append(m.subscribers, fn)
}

// validateUpdate checks every supplied field against the current config
// without mutating anything.
func validateUpdate(cfg *config.Config, update SettingsUpdate) error {
	if err := config.ValidateRouting(update.RunnerMode, update.MinutesThreshold, update.MinutesOnUnknown, update.ActionsIncludedMinutes); err != nil {
		return err
	}
	if update.MaxRunners != nil && *update.MaxRunners < 1 {
		return fmt.Errorf("max_runners must be >= 1")
	}
	if update.MaxRunnersMacOS != nil && (*update.MaxRunnersMacOS < 0 || *update.MaxRunnersMacOS > 2) {
		return fmt.Errorf("max_runners_macos must be between 0 and 2")
	}
	if update.MaxRunnersWindows != nil && *update.MaxRunnersWindows < 0 {
		return fmt.Errorf("max_runners_windows must be >= 0")
	}
	if update.MinRunners != nil {
		if *update.MinRunners < 0 {
			return fmt.Errorf("min_runners must be >= 0")
		}
		// Compare against the max_runners that will be in effect after this update.
		effMax := cfg.MaxRunners
		if update.MaxRunners != nil {
			effMax = *update.MaxRunners
		}
		if *update.MinRunners > effMax {
			return fmt.Errorf("min_runners cannot exceed max_runners")
		}
	}
	if update.PollInterval != nil && (*update.PollInterval < 1 || *update.PollInterval > 3600) {
		return fmt.Errorf("poll_interval must be between 1 and 3600")
	}
	return nil
}

// Apply validates and mutates the live config, notifies listeners, and updates .env.
func (m *Manager) Apply(update SettingsUpdate) (*config.Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	cfg := m.cfg

	// Phase 1: validate every supplied field. Nothing is mutated here.
	if err := validateUpdate(cfg, update); err != nil {
		return nil, err
	}

	// Phase 2: collect the new values and the .env updates; the live config is untouched.
	type assign func()
	var assigns []assign
	dotEnvUpdates := make(map[string]string)
	setInt := func(key string, dst *int, v *int) {
		if v != nil {
			val := *v
			assigns = append(assigns, func() { *dst = val })
			dotEnvUpdates[key] = strconv.Itoa(val)
		}
	}
	setBool := func(key string, dst *bool, v *bool) {
		if v != nil {
			val := *v
			assigns = append(assigns, func() { *dst = val })
			dotEnvUpdates[key] = strconv.FormatBool(val)
		}
	}
	setString := func(key string, dst *string, v *string) {
		if v != nil {
			val := *v
			assigns = append(assigns, func() { *dst = val })
			dotEnvUpdates[key] = val
		}
	}
	setInt("MAX_RUNNERS", &cfg.MaxRunners, update.MaxRunners)
	setInt("MAX_RUNNERS_MACOS", &cfg.MaxRunnersMacOS, update.MaxRunnersMacOS)
	setInt("MAX_RUNNERS_WINDOWS", &cfg.MaxRunnersWindows, update.MaxRunnersWindows)
	setInt("MIN_RUNNERS", &cfg.MinRunners, update.MinRunners)
	setInt("POLL_INTERVAL", &cfg.PollInterval, update.PollInterval)
	setBool("AUTO_DISCOVER_REPOS", &cfg.AutoDiscover, update.AutoDiscover)
	setBool("AUTO_ROUTE_VM", &cfg.AutoRouteVM, update.AutoRouteVM)
	setBool("PROXIES_ENABLED", &cfg.ProxiesEnabled, update.ProxiesEnabled)
	setBool("CACHE_ENABLED", &cfg.CacheEnabled, update.CacheEnabled)
	setString("RUNNER_MODE", &cfg.RunnerMode, update.RunnerMode)
	setInt("MINUTES_THRESHOLD", &cfg.MinutesThreshold, update.MinutesThreshold)
	setString("MINUTES_ON_UNKNOWN", &cfg.MinutesOnUnknown, update.MinutesOnUnknown)
	setInt("ACTIONS_INCLUDED_MINUTES", &cfg.ActionsIncludedMinutes, update.ActionsIncludedMinutes)

	// Phase 3: persist first (a no-op without a path or updates); only a
	// successful write is followed by the in-memory change, so memory and .env
	// cannot diverge and a failure mutates nothing.
	if err := UpdateDotEnv(m.envPath, dotEnvUpdates); err != nil {
		return nil, fmt.Errorf("settings could not be saved to %s (nothing changed): %w", m.envPath, err)
	}
	for _, a := range assigns {
		a()
	}

	for _, sub := range m.subscribers {
		sub(cfg)
	}

	return cfg, nil
}
