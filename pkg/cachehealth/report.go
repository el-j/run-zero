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
	// ConfigWarning is set when CACHE_PROXY_HOST is invalid.
	ConfigWarning string `json:"config_warning,omitempty"`
	// Warning is set when a proxy is unreachable.
	Warning string      `json:"warning,omitempty"`
	Folders FolderSizes `json:"folders"`
	// RunnersWithoutProxies lists live runners that were started while a proxy
	// was down, going by the last probe when it spawned; a probe older than 90s
	// counts as unknown, so nothing is recorded.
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
	r.ConfigWarning = m.ConfigWarning
	if down := downNames(r.Proxies); enabled && len(down) > 0 {
		r.Warning = "Proxy unreachable: " + strings.Join(down, ", ") +
			". Runners started now may fall back to the public registries or fail to fetch."
	}
	return r
}
