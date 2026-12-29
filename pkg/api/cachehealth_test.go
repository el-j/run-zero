package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/el-j/run-zero/pkg/cachehealth"
	"github.com/el-j/run-zero/pkg/state"
)

// offlineProbe refuses every proxy probe, so no API test reaches a real proxy.
type offlineProbe struct{}

func (offlineProbe) Do(*http.Request) (*http.Response, error) {
	return nil, errors.New("offline in tests")
}

func init() { cachehealth.SetDefaultClient(offlineProbe{}) }

func TestCacheHealthEndpoint(t *testing.T) {
	srv, _, st, _, _ := setupTestServer(t)
	defer func() { _ = srv.Shutdown(context.Background()) }()
	st.UpdateFleet([]state.RunnerInfo{{Name: "r1"}, {Name: "r2"}}, nil)
	srv.CacheHealth().NoteSpawn("r1", []string{"go"})
	srv.CacheHealth().NoteSpawn("old", []string{"npm"})

	resp, err := http.Get("http://" + srv.Addr() + "/api/cache/health")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET failed: %v %v", err, resp)
	}
	defer func() { _ = resp.Body.Close() }()
	var rep cachehealth.Report
	if err := json.NewDecoder(resp.Body).Decode(&rep); err != nil {
		t.Fatal(err)
	}
	if !rep.Enabled || len(rep.Proxies) != 6 || rep.Proxies[0].Reachable {
		t.Errorf("proxies: %+v", rep.Proxies)
	}
	if !strings.Contains(rep.Warning, "public registries") {
		t.Errorf("warning = %q", rep.Warning)
	}
	if len(rep.RunnersWithoutProxies) != 1 || rep.RunnersWithoutProxies[0].Runner != "r1" {
		t.Errorf("notes = %+v", rep.RunnersWithoutProxies)
	}

	bad, _ := http.Post("http://"+srv.Addr()+"/api/cache/health", "application/json", nil)
	if bad.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d", bad.StatusCode)
	}
}
