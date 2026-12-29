package cachehealth

import (
	"context"
	"strings"
)

// Report is the payload of GET /api/cache/health.
type Report struct {
	// Enabled mirrors PROXIES_ENABLED; when false runners are not pointed at
	// the proxies at all.
	Enabled bool          `json:"enabled"`
	Proxies []ProxyStatus `json:"proxies"`
	// Warning is set when a proxy is unreachable.
	Warning string      `json:"warning,omitempty"`
	Folders FolderSizes `json:"folders"`
	// RunnersWithoutProxies lists live runners that were started while a proxy
	// was down, as of the last probe (at most 30s old at spawn time).
	RunnersWithoutProxies []SpawnNote `json:"runners_without_proxies"`
}

// Report builds the health report. live holds the names of the runners that
// currently exist.
func (m *Monitor) Report(ctx context.Context, enabled bool, cacheDir string, live []string) Report {
	r := Report{
		Enabled:               enabled,
		Proxies:               m.Statuses(ctx),
		Folders:               m.Folders(cacheDir),
		RunnersWithoutProxies: m.notesFor(live),
	}
	if down := m.Down(ctx); enabled && len(down) > 0 {
		r.Warning = "Proxy unreachable: " + strings.Join(down, ", ") +
			". Runners started now silently fall back to the public registries."
	}
	return r
}
