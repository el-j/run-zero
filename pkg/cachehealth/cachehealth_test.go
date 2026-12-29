package cachehealth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
)

// fakeDoer answers by URL; unknown URLs fail like a refused connection.
type fakeDoer struct {
	mu    sync.Mutex
	pages map[string]fakeResp
	calls []string
}

type fakeResp struct {
	status int
	body   string
	wait   time.Duration
}

func (f *fakeDoer) Do(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.calls = append(f.calls, r.URL.String())
	resp, ok := f.pages[r.URL.String()]
	f.mu.Unlock()
	if !ok {
		return nil, errors.New("connection refused")
	}
	if resp.wait > 0 {
		select {
		case <-time.After(resp.wait):
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	return &http.Response{StatusCode: resp.status, Body: io.NopCloser(strings.NewReader(resp.body))}, nil
}

func (f *fakeDoer) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

const aptPage = `<table><tr><td class="coltitle">Data fetched:</td>
<td><img src="data:image/png;base64,AAA/+==" width=17> 177 MiB</td>
<td><img width=43> 1.9 GiB</td></tr>
<tr><td class="coltitle">Data served:</td>
<td><img width=250> 2.4 GiB</td><td><img width=250> 10 GiB</td></tr></table>`

func newMon(f *fakeDoer, c *clock) *Monitor {
	m := New(f, func(string) string { return "" })
	m.Client = f
	m.Now = c.now
	return m
}

func allUp() map[string]fakeResp {
	pages := map[string]fakeResp{}
	for _, p := range DefaultProxies() {
		pages[p.bases("")[0]+p.Path] = fakeResp{status: 200}
	}
	pages["http://apt-cacher:3142/acng-report.html"] = fakeResp{status: 200, body: aptPage}
	return pages
}

func TestAptHitRate(t *testing.T) {
	rate, err := AptHitRate(aptPage)
	if err != nil || rate < 92.7 || rate > 92.9 {
		t.Fatalf("rate = %v, %v", rate, err)
	}
	cases := map[string]string{
		"garbage":        "<html>nothing</html>",
		"empty":          "",
		"no served":      `<td>Data fetched:</td><td>1 MiB</td></tr>`,
		"zero served":    `<td>Data fetched:</td><td>0 B</td></tr><td>Data served:</td><td>0 B</td></tr>`,
		"fetched>served": `<td>Data fetched:</td><td>5 MiB</td></tr><td>Data served:</td><td>1 MiB</td></tr>`,
		"no unit cell":   `<td>Data fetched:</td><td>soon</td></tr><td>Data served:</td><td>1 MiB</td></tr>`,
		"bad number":     `<td>Data fetched:</td><td>1.2.3 MiB</td></tr><td>Data served:</td><td>1 MiB</td></tr>`,
	}
	for name, page := range cases {
		if _, err := AptHitRate(page); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if r, err := AptHitRate(`<td>Data fetched:</td><td>0 B</td></tr><td>Data served:</td><td>2 KiB</td></tr>`); err != nil || r != 100 {
		t.Errorf("all cached = %v %v", r, err)
	}
}

func TestStatusesAllUp(t *testing.T) {
	f := &fakeDoer{pages: allUp()}
	m := newMon(f, &clock{t: time.Unix(1000, 0)})
	st := m.Statuses(context.Background())
	if len(st) != 6 {
		t.Fatalf("got %d proxies", len(st))
	}
	for _, s := range st {
		if !s.Reachable || s.LatencyMs == nil {
			t.Errorf("%s not reachable", s.Name)
		}
		if s.Name == "apt" && (s.HitRatePct == nil || s.HitRateBasis == "") {
			t.Errorf("apt hit rate missing: %+v", s)
		}
		if s.Name != "apt" && (s.HitRatePct != nil || s.HitRateBasis != "") {
			t.Errorf("%s must report n/a, got %+v", s.Name, s)
		}
	}
	if d := m.Down(context.Background()); len(d) != 0 {
		t.Errorf("down = %v", d)
	}
}

func TestProxyDownFallsThroughCandidates(t *testing.T) {
	pages := allUp()
	delete(pages, "http://verdaccio:4873/")
	pages["http://localhost:49501/"] = fakeResp{status: 200} // third candidate
	delete(pages, "http://athens:3000/")                     // go: all candidates fail
	pages["http://devpi:3141/+api"] = fakeResp{status: 503}  // error status = down
	pages["http://apt-cacher:3142/acng-report.html"] = fakeResp{status: 200, body: "garbage"}
	f := &fakeDoer{pages: pages}
	m := newMon(f, &clock{t: time.Unix(1000, 0)})
	got := map[string]ProxyStatus{}
	for _, s := range m.Statuses(context.Background()) {
		got[s.Name] = s
	}
	if !got["npm"].Reachable {
		t.Error("npm should be reachable via localhost")
	}
	if got["go"].Reachable || got["go"].LatencyMs != nil {
		t.Errorf("go should be down: %+v", got["go"])
	}
	if got["pip"].Reachable {
		t.Error("503 must count as down")
	}
	if !got["apt"].Reachable || got["apt"].HitRatePct != nil {
		t.Errorf("malformed apt report must be reachable with n/a: %+v", got["apt"])
	}
	down := m.Down(context.Background())
	if strings.Join(down, ",") != "go,pip" {
		t.Errorf("down = %v", down)
	}
}

func TestHostOverride(t *testing.T) {
	pages := map[string]fakeResp{"http://10.0.0.5:49500/": {status: 200}}
	f := &fakeDoer{pages: pages}
	m := New(f, func(k string) string {
		if k == "CACHE_PROXY_HOST" {
			return "10.0.0.5"
		}
		return ""
	})
	var go_ ProxyStatus
	for _, s := range m.Statuses(context.Background()) {
		if s.Name == "go" {
			go_ = s
		}
	}
	if !go_.Reachable {
		t.Error("override host not used")
	}
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "http://10.0.0.5:") {
			t.Errorf("unexpected candidate %s", c)
		}
	}
}

func TestSlowProxyTimesOut(t *testing.T) {
	pages := allUp()
	pages["http://athens:3000/"] = fakeResp{status: 200, wait: time.Minute}
	f := &fakeDoer{pages: pages}
	m := newMon(f, &clock{t: time.Unix(1000, 0)})
	m.Proxies = []Proxy{DefaultProxies()[1]}
	start := time.Now()
	st := m.Statuses(context.Background())
	if time.Since(start) > 10*time.Second {
		t.Fatal("probe did not time out")
	}
	if st[0].Reachable {
		t.Error("slow proxy must be reported down")
	}
}

func TestProbeCachedFor30s(t *testing.T) {
	f := &fakeDoer{pages: allUp()}
	c := &clock{t: time.Unix(1000, 0)}
	m := newMon(f, c)
	m.Statuses(context.Background())
	n := f.callCount()
	c.add(29 * time.Second)
	m.Statuses(context.Background())
	if f.callCount() != n {
		t.Fatal("probed again inside the TTL")
	}
	c.add(2 * time.Second)
	m.Statuses(context.Background())
	if f.callCount() == n {
		t.Fatal("did not re-probe after the TTL")
	}
}

func TestGetBadRequestURL(t *testing.T) {
	m := newMon(&fakeDoer{}, &clock{})
	if _, ok := m.get(context.Background(), "http://bad host/\x7f", false); ok {
		t.Error("invalid URL must fail")
	}
}

func TestNotesAndReport(t *testing.T) {
	pages := allUp()
	delete(pages, "http://athens:3000/")
	f := &fakeDoer{pages: pages}
	m := newMon(f, &clock{t: time.Unix(1000, 0)})
	ctx := context.Background()
	m.NoteSpawn("ok-runner", nil)
	m.NoteSpawn("r2", []string{"go"})
	m.NoteSpawn("gone", []string{"go", "npm"})
	rep := m.Report(ctx, true, "", []string{"r2", "ok-runner"})
	if !strings.Contains(rep.Warning, "go") || !strings.Contains(rep.Warning, "public registries") {
		t.Errorf("warning = %q", rep.Warning)
	}
	if len(rep.RunnersWithoutProxies) != 1 || rep.RunnersWithoutProxies[0].Runner != "r2" {
		t.Errorf("notes = %+v", rep.RunnersWithoutProxies)
	}
	if len(m.notes) != 1 {
		t.Error("stale note not forgotten")
	}
	if rep.Folders.Available {
		t.Error("no cache dir configured")
	}
	// Sorting of notes.
	m.NoteSpawn("a", []string{"go"})
	rep = m.Report(ctx, false, "", []string{"a", "r2"})
	if rep.Warning != "" {
		t.Error("warning must not show when proxies are disabled")
	}
	if rep.RunnersWithoutProxies[0].Runner != "a" || rep.RunnersWithoutProxies[1].Runner != "r2" {
		t.Errorf("unsorted: %+v", rep.RunnersWithoutProxies)
	}
}

func TestReportHealthyHasNoWarning(t *testing.T) {
	m := newMon(&fakeDoer{pages: allUp()}, &clock{t: time.Unix(1000, 0)})
	if rep := m.Report(context.Background(), true, "", nil); rep.Warning != "" || rep.RunnersWithoutProxies == nil {
		t.Errorf("%+v", rep)
	}
}

func treeFS() fstest.MapFS {
	return fstest.MapFS{
		"npm/a":           {Data: make([]byte, 100)},
		"npm/sub/b":       {Data: make([]byte, 50)},
		"go-pkg/c":        {Data: make([]byte, 10)},
		"loose-file":      {Data: []byte("x")},
		"empty/dir/.keep": {Data: nil},
	}
}

func TestSizeFolders(t *testing.T) {
	c := &clock{t: time.Unix(0, 0)}
	res := sizeFolders(treeFS(), DefaultBudget(), c.now)
	if !res.Available || res.Partial || len(res.Folders) != 3 {
		t.Fatalf("%+v", res)
	}
	if res.Folders[0].Name != "empty" || res.Folders[1].Name != "go-pkg" || res.Folders[2].Bytes != 150 || res.Folders[2].Human != "150 B" {
		t.Errorf("%+v", res.Folders)
	}
}

func TestSizeFoldersEntryBudget(t *testing.T) {
	c := &clock{t: time.Unix(0, 0)}
	res := sizeFolders(treeFS(), Budget{MaxEntries: 1, MaxTime: time.Hour}, c.now)
	if !res.Partial || len(res.Folders) == 0 {
		t.Fatalf("%+v", res)
	}
	last := res.Folders[len(res.Folders)-1]
	_ = last
	partials := 0
	for _, f := range res.Folders {
		if f.Partial {
			partials++
		}
	}
	if partials != 1 {
		t.Errorf("exactly one folder should be partial: %+v", res.Folders)
	}
}

func TestSizeFoldersTimeBudget(t *testing.T) {
	c := &clock{t: time.Unix(0, 0)}
	tick := func() time.Time { c.add(time.Second); return c.now() }
	res := sizeFolders(treeFS(), Budget{MaxEntries: 1000, MaxTime: 2 * time.Second}, tick)
	if !res.Partial {
		t.Fatalf("time budget not enforced: %+v", res)
	}
}

func TestFoldersCachedForFiveMinutes(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string, n int) {
		t.Helper()
		if err := writeFile(dir+"/"+name, n); err != nil {
			t.Fatal(err)
		}
	}
	mk("npm/a", 10)
	c := &clock{t: time.Unix(1000, 0)}
	m := newMon(&fakeDoer{}, c)
	if got := m.Folders(dir).Folders[0].Bytes; got != 10 {
		t.Fatalf("size = %d", got)
	}
	mk("npm/b", 5)
	c.add(4 * time.Minute)
	if got := m.Folders(dir).Folders[0].Bytes; got != 10 {
		t.Fatalf("recomputed inside TTL: %d", got)
	}
	c.add(2 * time.Minute)
	if got := m.Folders(dir).Folders[0].Bytes; got != 15 {
		t.Fatalf("not recomputed after TTL: %d", got)
	}
	other := t.TempDir()
	if got := m.Folders(other); !got.Available || len(got.Folders) != 0 {
		t.Errorf("a different dir must not reuse the cache: %+v", got)
	}
	if got := m.Folders(dir + "/missing"); got.Available {
		t.Error("missing dir must be unavailable")
	}
	if got := m.Folders(""); got.Available || got.Folders == nil {
		t.Errorf("unset dir: %+v", got)
	}
}

func TestDefaultClient(t *testing.T) {
	if DefaultClient() == nil {
		t.Fatal("nil client")
	}
	c := DefaultClient().(*http.Client)
	if err := c.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Errorf("redirect policy: %v", err)
	}
}

func writeFile(path string, n int) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, make([]byte, n), 0o644)
}

func TestBoundaries(t *testing.T) {
	// Everything fetched, nothing from cache: 0%, a valid reading.
	if r, err := AptHitRate(`<td>Data fetched:</td><td>1 MiB</td></tr><td>Data served:</td><td>1 MiB</td></tr>`); err != nil || r != 0 {
		t.Errorf("fetched == served: %v %v", r, err)
	}
	if b := DefaultBudget(); b.MaxEntries != 200_000 || b.MaxTime != 3*time.Second {
		t.Errorf("budget = %+v", b)
	}
	frozen := func() time.Time { return time.Unix(0, 0) }
	// Exactly MaxEntries files fit; one more does not.
	if res := sizeFolders(treeFS(), Budget{MaxEntries: 4, MaxTime: time.Hour}, frozen); res.Partial {
		t.Errorf("4 files within a budget of 4: %+v", res)
	}
	if res := sizeFolders(treeFS(), Budget{MaxEntries: 3, MaxTime: time.Hour}, frozen); !res.Partial {
		t.Error("4 files over a budget of 3")
	}
	// Reaching the deadline exactly is still inside the budget.
	if res := sizeFolders(treeFS(), Budget{MaxEntries: 100, MaxTime: 0}, frozen); res.Partial {
		t.Errorf("deadline not yet passed: %+v", res)
	}
}

func TestTTLBoundaries(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	f := &fakeDoer{pages: allUp()}
	m := newMon(f, c)
	m.Statuses(context.Background())
	n := f.callCount()
	c.add(probeTTL)
	m.Statuses(context.Background())
	if f.callCount() == n {
		t.Error("a probe exactly 30s old must be refreshed")
	}

	dir := t.TempDir()
	if err := writeFile(dir+"/npm/a", 1); err != nil {
		t.Fatal(err)
	}
	m.Folders(dir)
	if err := writeFile(dir+"/npm/b", 1); err != nil {
		t.Fatal(err)
	}
	c.add(folderTTL)
	if got := m.Folders(dir).Folders[0].Bytes; got != 2 {
		t.Errorf("sizes exactly 5m old must be recomputed, got %d", got)
	}
}

func TestStatus400IsDown(t *testing.T) {
	pages := map[string]fakeResp{"http://athens:3000/": {status: 400}}
	m := newMon(&fakeDoer{pages: pages}, &clock{t: time.Unix(1, 0)})
	m.Proxies = []Proxy{DefaultProxies()[1]}
	if m.Statuses(context.Background())[0].Reachable {
		t.Error("HTTP 400 must count as down")
	}
}
