package config

import "sync"

// liveMu guards the running configuration, which the dashboard changes while
// the scaler and the API handlers read it.
var liveMu sync.RWMutex

// Snapshot returns a copy of the running configuration (zero when c is nil).
// Code that runs alongside the settings API reads a snapshot, never c itself.
func (c *Config) Snapshot() Config {
	if c == nil {
		return Config{}
	}
	liveMu.RLock()
	defer liveMu.RUnlock()
	return *c
}

// Update changes the running configuration.
func (c *Config) Update(change func(*Config)) {
	liveMu.Lock()
	defer liveMu.Unlock()
	change(c)
}
