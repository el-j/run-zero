package cachehealth

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	probeTTL     = 30 * time.Second
	probeTimeout = 2500 * time.Millisecond
	maxPageBytes = 1 << 20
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
}

// Monitor probes the proxies and sizes the cache folders, caching both.
type Monitor struct {
	Proxies []Proxy
	// Host, when set, replaces the compose-service / host.docker.internal /
	// localhost candidates (the CACHE_PROXY_HOST override).
	Host   string
	Client Doer
	Now    func() time.Time
	// FolderBudget bounds one folder-size computation.
	FolderBudget Budget

	mu       sync.Mutex
	probed   time.Time
	statuses []ProxyStatus

	fmu      sync.Mutex
	sizedAt  time.Time
	sizedDir string
	sized    FolderSizes

	nmu   sync.Mutex
	notes map[string][]string
}

// New returns a Monitor for the default proxies. getenv reads CACHE_PROXY_HOST.
func New(client Doer, getenv func(string) string) *Monitor {
	return &Monitor{
		Proxies:      DefaultProxies(),
		Host:         getenv("CACHE_PROXY_HOST"),
		Client:       client,
		Now:          time.Now,
		FolderBudget: DefaultBudget(),
		notes:        map[string][]string{},
	}
}

// DefaultClient is the HTTP client used in production: no redirects, no proxy.
func DefaultClient() Doer {
	return &http.Client{
		Timeout:       probeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
	}
}

// Statuses probes every proxy (cached for 30s) and returns them in order.
func (m *Monitor) Statuses(ctx context.Context) []ProxyStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.statuses != nil && m.Now().Sub(m.probed) < probeTTL {
		return append([]ProxyStatus(nil), m.statuses...)
	}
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
	m.statuses = out
	m.probed = m.Now()
	return append([]ProxyStatus(nil), out...)
}

func (m *Monitor) probe(ctx context.Context, p Proxy) ProxyStatus {
	st := ProxyStatus{Name: p.Name, Software: p.Software, Port: p.Port}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	for _, base := range p.bases(m.Host) {
		start := m.Now()
		body, ok := m.get(ctx, base+p.Path, p.Name == "apt")
		if !ok {
			continue
		}
		ms := m.Now().Sub(start).Milliseconds()
		st.Reachable, st.LatencyMs = true, &ms
		if p.Name == "apt" {
			if rate, err := AptHitRate(body); err == nil {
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

// Down returns the names of the proxies that were unreachable at the last probe.
func (m *Monitor) Down(ctx context.Context) []string {
	var down []string
	for _, s := range m.Statuses(ctx) {
		if !s.Reachable {
			down = append(down, s.Name)
		}
	}
	return down
}

// NoteSpawn records that the runner was started while the given proxies were
// unreachable. An empty list records nothing.
func (m *Monitor) NoteSpawn(runner string, down []string) {
	if len(down) == 0 {
		return
	}
	m.nmu.Lock()
	defer m.nmu.Unlock()
	m.notes[runner] = append([]string(nil), down...)
}

// SpawnNote lists a live runner that was started while a proxy was down.
type SpawnNote struct {
	Runner      string   `json:"runner"`
	ProxiesDown []string `json:"proxies_down"`
}

// notesFor returns the notes of the live runners and forgets the rest.
func (m *Monitor) notesFor(live []string) []SpawnNote {
	alive := make(map[string]bool, len(live))
	for _, n := range live {
		alive[n] = true
	}
	m.nmu.Lock()
	defer m.nmu.Unlock()
	out := []SpawnNote{}
	for name, down := range m.notes {
		if !alive[name] {
			delete(m.notes, name)
			continue
		}
		out = append(out, SpawnNote{Runner: name, ProxiesDown: down})
	}
	slices.SortFunc(out, func(a, b SpawnNote) int { return strings.Compare(a.Runner, b.Runner) })
	return out
}
