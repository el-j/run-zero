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

// Apply validates and mutates the live config, notifies listeners, and updates .env.
func (m *Manager) Apply(update SettingsUpdate) (*config.Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	cfg := m.cfg

	// Phase 1: validate every supplied field. Nothing is mutated here.
	if err := config.ValidateRouting(update.RunnerMode, update.MinutesThreshold, update.MinutesOnUnknown, update.ActionsIncludedMinutes); err != nil {
		return nil, err
	}
	if update.MaxRunners != nil && *update.MaxRunners < 1 {
		return nil, fmt.Errorf("max_runners must be >= 1")
	}
	if update.MaxRunnersMacOS != nil && (*update.MaxRunnersMacOS < 0 || *update.MaxRunnersMacOS > 2) {
		return nil, fmt.Errorf("max_runners_macos must be between 0 and 2")
	}
	if update.MaxRunnersWindows != nil && *update.MaxRunnersWindows < 0 {
		return nil, fmt.Errorf("max_runners_windows must be >= 0")
	}
	if update.MinRunners != nil {
		if *update.MinRunners < 0 {
			return nil, fmt.Errorf("min_runners must be >= 0")
		}
		// Compare against the max_runners that will be in effect after this update.
		effMax := cfg.MaxRunners
		if update.MaxRunners != nil {
			effMax = *update.MaxRunners
		}
		if *update.MinRunners > effMax {
			return nil, fmt.Errorf("min_runners cannot exceed max_runners")
		}
	}
	if update.PollInterval != nil && (*update.PollInterval < 1 || *update.PollInterval > 3600) {
		return nil, fmt.Errorf("poll_interval must be between 1 and 3600")
	}

	// Phase 2: assign everything and collect the .env updates.
	dotEnvUpdates := make(map[string]string)
	if update.MaxRunners != nil {
		cfg.MaxRunners = *update.MaxRunners
		dotEnvUpdates["MAX_RUNNERS"] = strconv.Itoa(*update.MaxRunners)
	}
	if update.MaxRunnersMacOS != nil {
		cfg.MaxRunnersMacOS = *update.MaxRunnersMacOS
		dotEnvUpdates["MAX_RUNNERS_MACOS"] = strconv.Itoa(*update.MaxRunnersMacOS)
	}
	if update.MaxRunnersWindows != nil {
		cfg.MaxRunnersWindows = *update.MaxRunnersWindows
		dotEnvUpdates["MAX_RUNNERS_WINDOWS"] = strconv.Itoa(*update.MaxRunnersWindows)
	}
	if update.MinRunners != nil {
		cfg.MinRunners = *update.MinRunners
		dotEnvUpdates["MIN_RUNNERS"] = strconv.Itoa(*update.MinRunners)
	}
	if update.PollInterval != nil {
		cfg.PollInterval = *update.PollInterval
		dotEnvUpdates["POLL_INTERVAL"] = strconv.Itoa(*update.PollInterval)
	}
	if update.AutoDiscover != nil {
		cfg.AutoDiscover = *update.AutoDiscover
		dotEnvUpdates["AUTO_DISCOVER_REPOS"] = strconv.FormatBool(*update.AutoDiscover)
	}
	if update.AutoRouteVM != nil {
		cfg.AutoRouteVM = *update.AutoRouteVM
		dotEnvUpdates["AUTO_ROUTE_VM"] = strconv.FormatBool(*update.AutoRouteVM)
	}
	if update.ProxiesEnabled != nil {
		cfg.ProxiesEnabled = *update.ProxiesEnabled
		dotEnvUpdates["PROXIES_ENABLED"] = strconv.FormatBool(*update.ProxiesEnabled)
	}
	if update.CacheEnabled != nil {
		cfg.CacheEnabled = *update.CacheEnabled
		dotEnvUpdates["CACHE_ENABLED"] = strconv.FormatBool(*update.CacheEnabled)
	}
	if update.RunnerMode != nil {
		cfg.RunnerMode = *update.RunnerMode
		dotEnvUpdates["RUNNER_MODE"] = *update.RunnerMode
	}
	if update.MinutesThreshold != nil {
		cfg.MinutesThreshold = *update.MinutesThreshold
		dotEnvUpdates["MINUTES_THRESHOLD"] = strconv.Itoa(*update.MinutesThreshold)
	}
	if update.MinutesOnUnknown != nil {
		cfg.MinutesOnUnknown = *update.MinutesOnUnknown
		dotEnvUpdates["MINUTES_ON_UNKNOWN"] = *update.MinutesOnUnknown
	}
	if update.ActionsIncludedMinutes != nil {
		cfg.ActionsIncludedMinutes = *update.ActionsIncludedMinutes
		dotEnvUpdates["ACTIONS_INCLUDED_MINUTES"] = strconv.Itoa(*update.ActionsIncludedMinutes)
	}

	// UpdateDotEnv does nothing without a path or updates.
	_ = UpdateDotEnv(m.envPath, dotEnvUpdates)

	for _, sub := range m.subscribers {
		sub(cfg)
	}

	return cfg, nil
}
