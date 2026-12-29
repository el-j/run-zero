package cachehealth

import (
	"context"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	probeTTL     = 30 * time.Second
	probeTimeout = 2500 * time.Millisecond
	// maxReadingAge: an older reading says nothing about the proxy now, so it
	// is treated as unknown rather than as up or down.
	maxReadingAge = 90 * time.Second
	noteGrace     = 2 * time.Minute
	maxNoteAge    = 24 * time.Hour
	maxNotes      = 256
	maxPageBytes  = 1 << 20
)

// Doer is the part of http.Client the probes use; tests inject a fake.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// ProxyStatus is the state of one proxy at the last probe.
type ProxyStatus struct {
	Name      string `json:"name"`
	Software  string `json:"software"`
	Port      int    `json:"port"`
	Reachable bool   `json:"reachable"`
	// LatencyMs is nil when the proxy was not reachable.
	LatencyMs *int64 `json:"latency_ms,omitempty"`
	// HitRatePct is nil ("n/a") when the proxy does not expose one cheaply.
	HitRatePct *float64 `json:"hit_rate_pct,omitempty"`
	// HitRateBasis says what HitRatePct measures.
	HitRateBasis string `json:"hit_rate_basis,omitempty"`

	// runnerFacing is whether runners are pointed at this proxy.
	runnerFacing bool
}

// Monitor probes the proxies and sizes the cache folders, caching both.
type Monitor struct {
	Proxies []Proxy
	// Host, when set, replaces the compose-service / host.docker.internal /
	// localhost candidates (the CACHE_PROXY_HOST override).
	Host string
	// ConfigWarning is set when CACHE_PROXY_HOST was invalid and ignored.
	ConfigWarning string
	Client        Doer
	Now           func() time.Time
	// FolderBudget bounds one folder-size computation.
	FolderBudget Budget

	mu       sync.Mutex
	probed   time.Time
	statuses []ProxyStatus
	inflight chan struct{}

	fmu      sync.Mutex
	sizedAt  time.Time
	sizedDir string
	sized    FolderSizes

	nmu   sync.Mutex
	notes map[string]note
}

// New returns a Monitor for the default proxies. getenv reads CACHE_PROXY_HOST.
func New(client Doer, getenv func(string) string) *Monitor {
	m := &Monitor{
		Proxies:      DefaultProxies(),
		Client:       client,
		Now:          time.Now,
		FolderBudget: DefaultBudget(),
		notes:        map[string]note{},
	}
	if host := getenv("CACHE_PROXY_HOST"); validHost(host) {
		m.Host = host
	} else if host != "" {
		m.ConfigWarning = "CACHE_PROXY_HOST=" + host + " is not a bare host name or IP address (no scheme, port, path or empty label); ignored, probing the default addresses"
	}
	return m
}

var hostLabel = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_-]*[A-Za-z0-9_])?$`)

// validHost accepts the empty string (no override), an IP literal or a dotted
// host name whose labels are all non-empty.
func validHost(h string) bool {
	if h == "" || net.ParseIP(h) != nil {
		return true
	}
	return !slices.ContainsFunc(strings.Split(h, "."), func(l string) bool { return !hostLabel.MatchString(l) })
}

// clientOverride replaces the production client; set by SetDefaultClient.
var clientOverride Doer

// SetDefaultClient replaces the client DefaultClient returns. Tests of
// packages that start a daemon call it from init so they never probe the real
// proxies; nil restores the production client.
func SetDefaultClient(d Doer) { clientOverride = d }

// DefaultClient is the HTTP client used in production: no redirects, no proxy.
func DefaultClient() Doer {
	if clientOverride != nil {
		return clientOverride
	}
	return &http.Client{
		Timeout:       probeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
	}
}

// Statuses returns the proxy states in order. A reading younger than 30s is
// served from the cache; otherwise one shared probe runs on its own context,
// so a caller that gives up (a closed dashboard tab) neither aborts nor
// poisons it. A caller whose ctx ends first gets the previous reading, which
// is nil when nothing has been probed yet.
func (m *Monitor) Statuses(ctx context.Context) []ProxyStatus {
	m.mu.Lock()
	if m.fresh() {
		defer m.mu.Unlock()
		return m.copyStatuses()
	}
	done := m.startRefresh()
	stale := m.copyStatuses()
	m.mu.Unlock()
	select {
	case <-done:
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.copyStatuses()
	case <-ctx.Done():
		return stale
	}
}

func (m *Monitor) fresh() bool {
	return m.statuses != nil && m.Now().Sub(m.probed) < probeTTL
}

// copyStatuses never returns nil, so the JSON is [] and not null.
func (m *Monitor) copyStatuses() []ProxyStatus { return append([]ProxyStatus{}, m.statuses...) }

// startRefresh starts a probe unless one is running and returns the channel
// that closes when it is done. The caller holds m.mu.
func (m *Monitor) startRefresh() <-chan struct{} {
	if m.inflight != nil {
		return m.inflight
	}
	done := make(chan struct{})
	m.inflight = done
	go func() {
		out := m.probeAll(context.Background())
		m.mu.Lock()
		m.statuses, m.probed, m.inflight = out, m.Now(), nil
		m.mu.Unlock()
		close(done)
	}()
	return done
}

func (m *Monitor) probeAll(ctx context.Context) []ProxyStatus {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out := make([]ProxyStatus, len(m.Proxies))
	var wg sync.WaitGroup
	for i, p := range m.Proxies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = m.probe(ctx, p)
		}()
	}
	wg.Wait()
	return out
}

type attempt struct {
	ok      bool
	body    string
	latency int64
}

// probe tries every address of p at once, each with the whole probe budget (a
// slow but usable proxy must not be marked down, and a hanging address must not
// delay a healthy one). The first address that answers wins.
func (m *Monitor) probe(ctx context.Context, p Proxy) ProxyStatus {
	st := ProxyStatus{Name: p.Name, Software: p.Software, Port: p.Port, runnerFacing: p.RunnerFacing}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	bases := p.bases(m.Host)
	results := make(chan attempt, len(bases))
	for _, base := range bases {
		go func() {
			start := m.Now()
			body, ok := m.get(ctx, base+p.Path, p.Name == "apt")
			results <- attempt{ok, body, m.Now().Sub(start).Milliseconds()}
		}()
	}
	for range bases {
		a := <-results
		if !a.ok {
			continue
		}
		st.Reachable, st.LatencyMs = true, &a.latency
		if p.Name == "apt" {
			if rate, err := AptHitRate(a.body); err == nil {
				st.HitRatePct = &rate
				st.HitRateBasis = "bytes served from cache since the proxy started"
			}
		}
		return st
	}
	return st
}

// get reports whether url answered with a status below 400. The body is read
// only when wantBody is set.
func (m *Monitor) get(ctx context.Context, url string, wantBody bool) (string, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", false
	}
	resp, err := m.Client.Do(req)
	if err != nil {
		return "", false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusBadRequest {
		return "", false
	}
	if !wantBody {
		return "", true
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes))
	return string(b), true
}

// Refresh starts a background probe when the last reading is older than 30s.
// It never waits; call it from loops that want a recent reading to exist.
func (m *Monitor) Refresh() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.fresh() {
		m.startRefresh()
	}
}

// Down returns the proxies runners are pointed at that were unreachable at the
// last probe. It never waits. A reading older than 90s (or none yet) counts as
// unknown, so nothing is reported, and a background refresh is started.
func (m *Monitor) Down(context.Context) []string {
	m.Refresh()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.statuses == nil || m.Now().Sub(m.probed) > maxReadingAge {
		return nil
	}
	return downNames(m.statuses)
}

func downNames(statuses []ProxyStatus) []string {
	var down []string
	for _, s := range statuses {
		if !s.Reachable && s.runnerFacing {
			down = append(down, s.Name)
		}
	}
	return down
}

type note struct {
	down []string
	at   time.Time
}

// NoteSpawn records that the runner was started while the given proxies were
// unreachable. An empty list records nothing. Notes older than a day are
// dropped and at most 256 are kept, oldest first out.
func (m *Monitor) NoteSpawn(runner string, down []string) {
	if len(down) == 0 {
		return
	}
	now := m.Now()
	m.nmu.Lock()
	defer m.nmu.Unlock()
	for name, n := range m.notes {
		if now.Sub(n.at) > maxNoteAge {
			delete(m.notes, name)
		}
	}
	for len(m.notes) >= maxNotes {
		oldest := ""
		for name, n := range m.notes {
			if oldest == "" || n.at.Before(m.notes[oldest].at) {
				oldest = name
			}
		}
		delete(m.notes, oldest)
	}
	m.notes[runner] = note{down: slices.Clone(down), at: now}
}

// SpawnNote lists a live runner that was started while a proxy was down.
type SpawnNote struct {
	Runner      string   `json:"runner"`
	ProxiesDown []string `json:"proxies_down"`
}

// notesFor returns the notes of the live runners. A note of a runner that is
// not live is kept for a grace period (the fleet publishes a new runner a
// moment after it spawned) and dropped after that.
func (m *Monitor) notesFor(live []string) []SpawnNote {
	alive := make(map[string]bool, len(live))
	for _, n := range live {
		alive[n] = true
	}
	now := m.Now()
	m.nmu.Lock()
	defer m.nmu.Unlock()
	out := []SpawnNote{}
	for name, n := range m.notes {
		switch {
		case alive[name]:
			out = append(out, SpawnNote{Runner: name, ProxiesDown: n.down})
		case now.Sub(n.at) > noteGrace:
			delete(m.notes, name)
		}
	}
	slices.SortFunc(out, func(a, b SpawnNote) int { return strings.Compare(a.Runner, b.Runner) })
	return out
}
