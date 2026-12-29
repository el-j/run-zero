package cachehealth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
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
	clk := &clock{t: time.Unix(1000, 0)}
	m := newMon(f, clk)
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
	if len(m.notes) != 2 {
		t.Error("a note of a runner not yet published must survive the grace period")
	}
	clk.add(noteGrace + time.Second)
	m.Report(ctx, true, "", []string{"r2", "ok-runner"})
	if len(m.notes) != 1 {
		t.Error("stale note not forgotten after the grace period")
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

func TestSetDefaultClient(t *testing.T) {
	fake := &fakeDoer{}
	SetDefaultClient(fake)
	if DefaultClient() != Doer(fake) {
		t.Error("override not returned")
	}
	SetDefaultClient(nil)
	if _, ok := DefaultClient().(*http.Client); !ok {
		t.Error("nil must restore the production client")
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
	// Exactly MaxEntries entries (directories included) fit; one more does not.
	if res := sizeFolders(treeFS(), Budget{MaxEntries: 9, MaxTime: time.Hour}, frozen); res.Partial {
		t.Errorf("9 entries within a budget of 9: %+v", res)
	}
	if res := sizeFolders(treeFS(), Budget{MaxEntries: 8, MaxTime: time.Hour}, frozen); !res.Partial {
		t.Error("9 entries over a budget of 8")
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

// hangDoer blocks until the request context ends, like a proxy that accepts
// the connection and never answers.
func hangDoer(pages map[string]fakeResp, hang ...string) *fakeDoer {
	for _, u := range hang {
		pages[u] = fakeResp{status: 200, wait: time.Hour}
	}
	return &fakeDoer{pages: pages}
}

func TestCancelledRequestDoesNotPoisonProbe(t *testing.T) {
	f := &fakeDoer{pages: allUp()}
	m := newMon(f, &clock{t: time.Unix(1000, 0)})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.Statuses(ctx) // a dashboard tab that went away mid-poll
	for _, s := range m.Statuses(context.Background()) {
		if !s.Reachable {
			t.Fatalf("%s cached as down after a cancelled request", s.Name)
		}
	}
}

func TestHangingCandidateDoesNotDelayAHealthyOne(t *testing.T) {
	pages := allUp()
	delete(pages, "http://athens:3000/")
	pages["http://localhost:49500/"] = fakeResp{status: 200}
	f := hangDoer(pages, "http://athens:3000/")
	m := newMon(f, &clock{t: time.Unix(1000, 0)})
	m.Proxies = []Proxy{DefaultProxies()[1]}
	start := time.Now()
	st := m.Statuses(context.Background())
	if !st[0].Reachable {
		t.Fatal("healthy localhost candidate not reached next to a hanging one")
	}
	if time.Since(start) > time.Second {
		t.Errorf("took %v: the healthy address waited for the hanging one", time.Since(start))
	}
}

func TestSlowButUsableProxyIsUp(t *testing.T) {
	// start.sh allows a proxy 3s in total; a lone address gets the whole budget.
	f := &fakeDoer{pages: map[string]fakeResp{"http://10.0.0.5:49500/": {status: 200, wait: 1200 * time.Millisecond}}}
	m := New(f, func(string) string { return "10.0.0.5" })
	m.Proxies = []Proxy{DefaultProxies()[1]}
	st := m.Statuses(context.Background())
	if !st[0].Reachable || st[0].LatencyMs == nil || *st[0].LatencyMs < 1000 {
		t.Errorf("1.2s proxy: %+v", st[0])
	}
}

func TestOldReadingIsUnknown(t *testing.T) {
	pages := allUp()
	delete(pages, "http://athens:3000/")
	c := &clock{t: time.Unix(1000, 0)}
	f := &fakeDoer{pages: pages}
	m := newMon(f, c)
	m.Statuses(context.Background()) // go is down
	if d := m.Down(context.Background()); len(d) != 1 {
		t.Fatalf("fresh reading: %v", d)
	}
	c.add(maxReadingAge) // exactly at the limit: still usable
	if d := m.Down(context.Background()); len(d) != 1 {
		t.Fatalf("reading at the limit: %v", d)
	}
	// 72 hours later the proxy is healthy again, but nobody has probed since.
	pages["http://athens:3000/"] = fakeResp{status: 200}
	c.add(72 * time.Hour)
	if d := m.Down(context.Background()); d != nil {
		t.Errorf("a 72h old outage must not become a note: %v", d)
	}
}

func TestRefreshStartsOnlyWhenStale(t *testing.T) {
	f := &fakeDoer{pages: allUp()}
	c := &clock{t: time.Unix(1000, 0)}
	m := newMon(f, c)
	m.Refresh()
	m.Statuses(context.Background())
	n := f.callCount()
	m.Refresh()
	m.Statuses(context.Background())
	if f.callCount() != n {
		t.Error("Refresh probed although the reading was fresh")
	}
	c.add(time.Minute)
	m.Refresh()
	m.Statuses(context.Background())
	if f.callCount() == n {
		t.Error("Refresh did not probe a stale reading")
	}
}

func TestStatusesNeverNil(t *testing.T) {
	m := newMon(&fakeDoer{}, &clock{})
	m.Proxies = nil
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := m.Statuses(ctx); got == nil {
		t.Error("nil statuses marshal as null")
	}
	if got := m.Report(context.Background(), true, "", nil); got.Proxies == nil {
		t.Error("report proxies must be [] not null")
	}
}

func TestHostValidationShapes(t *testing.T) {
	for _, good := range []string{"::1", "fe80::1", "my_host", "a.b-c.d", "10.0.0.5"} {
		if !validHost(good) {
			t.Errorf("%q rejected", good)
		}
	}
	for _, bad := range []string{"a..b", ".a", "a.", "[::1]", "-a", "a b"} {
		if validHost(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	if got := (Proxy{Port: 1, Path: "/"}).bases("::1"); got[0] != "http://[::1]:1" {
		t.Errorf("IPv6 base = %s", got[0])
	}
}

func TestDownNeverBlocksOnAHangingProxy(t *testing.T) {
	pages := allUp()
	f := hangDoer(pages, "http://athens:3000/")
	m := newMon(f, &clock{t: time.Unix(1000, 0)})
	start := time.Now()
	if d := m.Down(context.Background()); d != nil {
		t.Errorf("nothing is known yet, got %v", d)
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatalf("Down blocked for %v", time.Since(start))
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if d := m.Down(context.Background()); len(d) == 1 && d[0] == "go" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background refresh never reported the hanging proxy")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestDownIgnoresProxiesRunnersDoNotUse(t *testing.T) {
	pages := allUp()
	delete(pages, "http://docker-mirror:5000/v2/")
	m := newMon(&fakeDoer{pages: pages}, &clock{t: time.Unix(1000, 0)})
	m.Statuses(context.Background())
	if d := m.Down(context.Background()); len(d) != 0 {
		t.Errorf("registry mirror is not used by runners: %v", d)
	}
	rep := m.Report(context.Background(), true, "", nil)
	if rep.Warning != "" {
		t.Errorf("warning for a proxy runners do not use: %q", rep.Warning)
	}
	if rep.Proxies[3].Reachable {
		t.Error("the mirror row must still show as down")
	}
}

func TestNotesGraceAndCap(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	m := newMon(&fakeDoer{pages: allUp()}, c)
	m.NoteSpawn("new", []string{"go"})
	// Polled between the spawn and the fleet publishing it: not live yet.
	if got := m.notesFor(nil); len(got) != 0 || len(m.notes) != 1 {
		t.Fatalf("note dropped before the runner was published: %v %d", got, len(m.notes))
	}
	if got := m.notesFor([]string{"new"}); len(got) != 1 {
		t.Fatalf("note lost: %v", got)
	}
	c.add(maxNoteAge + time.Second)
	m.NoteSpawn("later", []string{"go"})
	if _, ok := m.notes["new"]; ok {
		t.Error("NoteSpawn must drop notes older than the maximum age")
	}
	for i := 0; i < maxNotes+50; i++ {
		c.add(time.Millisecond)
		m.NoteSpawn(fmt.Sprintf("r%d", i), []string{"go"})
		if len(m.notes) > maxNotes {
			t.Fatalf("notes over the cap after %d spawns: %d", i+1, len(m.notes))
		}
	}
	if _, ok := m.notes["r0"]; ok {
		t.Error("the oldest note must be evicted first")
	}
	if _, ok := m.notes["r50"]; !ok {
		t.Error("only the oldest notes may be evicted")
	}
	if len(m.notes) > maxNotes {
		t.Errorf("notes not capped: %d", len(m.notes))
	}
	if _, ok := m.notes[fmt.Sprintf("r%d", maxNotes+49)]; !ok {
		t.Error("the newest note must survive the cap")
	}
}

func TestAptReportEdgeCases(t *testing.T) {
	row := func(label, cells string) string {
		return `<tr><td class="coltitle">` + label + `</td>` + cells + `</tr>`
	}
	page := func(f, s string) string { return row("Data fetched:", f) + row("Data served:", s) }
	if r, err := AptHitRate(page("<td>150 MiB</td>", "<td>1,500 MiB</td>")); err != nil || r < 89.9 || r > 90.1 {
		t.Errorf("thousands separator: %v %v", r, err)
	}
	bad := map[string]string{
		"unreadable first cell":   page("<td>soon</td><td>1 MiB</td>", "<td>2 MiB</td>"),
		"two sizes in one cell":   page("<td>1 MiB 2 MiB</td>", "<td>4 MiB</td>"),
		"prefix junk":             page("<td>x1 MiB</td>", "<td>4 MiB</td>"),
		"trailing junk":           page("<td>1 MiB!</td>", "<td>4 MiB</td>"),
		"no cell after the label": `<td>Data fetched:</td>` + row("Data served:", "<td>4 MiB</td>"),
	}
	for name, p := range bad {
		if _, err := AptHitRate(p); err == nil {
			t.Errorf("%s: want n/a", name)
		}
	}
}

func TestProxyHostValidation(t *testing.T) {
	for _, bad := range []string{"10.0.0.5:49500", "http://host", "host/path", "a b", "-x"} {
		m := New(&fakeDoer{pages: allUp()}, func(string) string { return bad })
		if m.ConfigWarning == "" || m.Host != "" {
			t.Errorf("%q accepted: host=%q warning=%q", bad, m.Host, m.ConfigWarning)
		}
		rep := m.Report(context.Background(), true, "", nil)
		if !strings.Contains(rep.ConfigWarning, "CACHE_PROXY_HOST") {
			t.Errorf("%q: report has no config warning", bad)
		}
		if !rep.Proxies[0].Reachable {
			t.Errorf("%q: an invalid host must fall back to the defaults, not show everything down", bad)
		}
	}
	for _, good := range []string{"10.0.0.5", "host.docker.internal", "my-host"} {
		m := New(&fakeDoer{}, func(string) string { return good })
		if m.ConfigWarning != "" || m.Host != good {
			t.Errorf("%q rejected", good)
		}
	}
}

func TestFolderBudgetCountsDirectories(t *testing.T) {
	fsys := fstest.MapFS{}
	for i := 0; i < 20; i++ {
		fsys[fmt.Sprintf("npm/d%d/e/f", i)] = &fstest.MapFile{Mode: fs.ModeDir}
	}
	res := sizeFolders(fsys, Budget{MaxEntries: 10, MaxTime: time.Hour}, func() time.Time { return time.Unix(0, 0) })
	if !res.Partial {
		t.Error("a tree of empty directories must exhaust the entry budget")
	}
}

func TestNoteExactlyMaxAgeIsKept(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	m := newMon(&fakeDoer{}, c)
	m.NoteSpawn("a", []string{"go"})
	c.add(maxNoteAge)
	m.NoteSpawn("b", []string{"go"})
	if _, ok := m.notes["a"]; !ok {
		t.Error("a note exactly at the maximum age is still kept")
	}
}

func TestConcurrentCallersShareOneProbe(t *testing.T) {
	f := &fakeDoer{pages: allUp()}
	m := newMon(f, &clock{t: time.Unix(1000, 0)})
	m.Host = "h" // one candidate per proxy
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); m.Statuses(context.Background()) }()
	}
	wg.Wait()
	if n := f.callCount(); n != len(DefaultProxies()) {
		t.Errorf("%d requests for one refresh of %d proxies", n, len(DefaultProxies()))
	}
}
