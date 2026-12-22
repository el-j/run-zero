package api

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"net/http/httptest"

	"github.com/el-j/run-zero/pkg/config"
	"github.com/el-j/run-zero/pkg/state"
)

// Every handler reads the configuration while the dashboard changes it; the
// race detector fails this test when one reads it unguarded.
func TestHandlersReadConfigWhileSettingsChange(t *testing.T) {
	t.Setenv("RUNZERO_STATE_DIR", t.TempDir())
	cfg, err := config.LoadConfig(config.MapEnv{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.HostCacheDir = t.TempDir()
	st := state.NewState(5, "", nil)
	settings := handleSettings(cfg, st)
	cached, status := handleCache(cfg, st), handleStatusAndFleet(cfg, st)
	call := func(h http.HandlerFunc, method, body string) int {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(method, "/", strings.NewReader(body)))
		_, _ = io.Copy(io.Discard, rec.Body)
		return rec.Code
	}
	update := `{"max_runners":7,"runner_mode":"zero","minutes_threshold":9,"runner_backend":"docker","runner_cpus":2,"host_cache_dir":"` + cfg.HostCacheDir + `"}`
	var wg sync.WaitGroup
	for _, f := range []func() int{
		func() int { return call(settings, http.MethodPost, update) },
		func() int { return call(settings, http.MethodGet, "") },
		func() int { return call(status, http.MethodGet, "") },
		func() int { return call(cached, http.MethodGet, "") },
		func() int { withRouting(cfg, st, state.Event{Data: st.GetSnapshot()}); return http.StatusOK },
		func() int {
			buildManualSpec(cfg, RunnerActionPayload{}, "o/r", "amd64", "t")
			return http.StatusOK
		},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				if code := f(); code != http.StatusOK {
					t.Errorf("status %d", code)
				}
			}
		}()
	}
	wg.Wait()
}
