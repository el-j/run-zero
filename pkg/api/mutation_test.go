package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/el-j/run-zero/pkg/cache"
	"github.com/el-j/run-zero/pkg/config"
	"github.com/el-j/run-zero/pkg/github"
	"github.com/el-j/run-zero/pkg/state"
)

func serve(h http.HandlerFunc, method, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(method, "/", strings.NewReader(body)))
	return rec
}

func TestHandleCache_UsesConfiguredDirectory(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "npm"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "npm", "a"), make([]byte, 10), 0o644)
	cache.InvalidateStatsCache()

	var stats cache.CacheStats
	_ = json.Unmarshal(serve(handleCache(&config.Config{HostCacheDir: dir}, nil), http.MethodGet, "").Body.Bytes(), &stats)
	if stats.TotalBytes != 10 {
		t.Fatalf("got %+v", stats)
	}
}

func TestHandleCachePurge_PurgesTheRequestedCategoryOfTheConfiguredDir(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []string{"npm", "pip"} {
		_ = os.MkdirAll(filepath.Join(dir, c), 0o755)
		_ = os.WriteFile(filepath.Join(dir, c, "a"), []byte("x"), 0o644)
	}
	st := state.NewState(1, "t", nil)
	serve(handleCachePurge(&config.Config{HostCacheDir: dir}, st), http.MethodPost, `{"category":"npm"}`)

	if _, err := os.Stat(filepath.Join(dir, "npm", "a")); !os.IsNotExist(err) {
		t.Error("the npm cache must be purged")
	}
	if _, err := os.Stat(filepath.Join(dir, "pip", "a")); err != nil {
		t.Error("other categories must survive")
	}
	logs := st.GetLogs()
	if !strings.HasSuffix(logs[len(logs)-1].Message, "Purged cache: npm") {
		t.Errorf("unexpected log %q", logs[len(logs)-1].Message)
	}
}

func TestHandleCachePurge_ReportsFailures(t *testing.T) {
	linked := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(linked, "npm")); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		dir, body string
		status    int
		message   string
	}{
		"category cannot be deleted": {linked, `{"category":"npm"}`, http.StatusInternalServerError, "outside the cache directory"},
		"path traversal":             {t.TempDir(), `{"category":"../x"}`, http.StatusBadRequest, "unknown cache"},
		"absolute path":              {t.TempDir(), `{"category":"/etc"}`, http.StatusBadRequest, "unknown cache"},
		"empty category":             {t.TempDir(), `{"category":""}`, http.StatusBadRequest, "category, repo or all"},
		"repo without a name":        {t.TempDir(), `{"repo":".."}`, http.StatusBadRequest, "unknown cache"},
		"cache directory is missing": {filepath.Join(t.TempDir(), "gone"), `{"all":true}`, http.StatusInternalServerError, "gone"},
		"malformed body":             {t.TempDir(), `{"all":`, http.StatusBadRequest, "Invalid JSON"},
		"no scope":                   {t.TempDir(), `{}`, http.StatusBadRequest, "category, repo or all"},
		"no body":                    {t.TempDir(), ``, http.StatusBadRequest, "Invalid JSON"},
	} {
		t.Run(name, func(t *testing.T) {
			st := state.NewState(1, "t", nil)
			rec := serve(handleCachePurge(&config.Config{HostCacheDir: tc.dir}, st), http.MethodPost, tc.body)

			var body struct {
				OK    bool   `json:"ok"`
				Error string `json:"error"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if rec.Code != tc.status || body.OK || !strings.Contains(body.Error, tc.message) {
				t.Errorf("got %d %s", rec.Code, rec.Body)
			}
			for _, l := range st.GetLogs() {
				if strings.Contains(l.Message, "Purged cache") {
					t.Errorf("a failed purge must not be logged as done: %q", l.Message)
				}
			}
			if tc.status == http.StatusInternalServerError && !strings.Contains(lastLog(st), tc.message) {
				t.Errorf("the failure must be logged, last log is %q", lastLog(st))
			}
		})
	}
}

func TestHandleCachePurge_NamesThePurgedRepo(t *testing.T) {
	st := state.NewState(1, "t", nil)
	rec := serve(handleCachePurge(&config.Config{HostCacheDir: t.TempDir()}, st), http.MethodPost, `{"repo":"o/r"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"cleared":["o/r"]`) || !strings.HasSuffix(lastLog(st), "Purged cache: o/r") {
		t.Errorf("got %d %s, log %q", rec.Code, rec.Body, lastLog(st))
	}
}

func lastLog(st *state.State) string {
	logs := st.GetLogs()
	if len(logs) == 0 {
		return ""
	}
	return logs[len(logs)-1].Message
}

func TestHandleSettings_ReportsWhetherATokenIsConfigured(t *testing.T) {
	for token, want := range map[string]bool{"tok": true, "": false} {
		var body map[string]any
		_ = json.Unmarshal(serve(handleSettings(&config.Config{AccessToken: token}, state.NewState(1, "t", nil)), http.MethodGet, "").Body.Bytes(), &body)
		settings, _ := body["settings"].(map[string]any)
		if settings == nil {
			settings = body
		}
		if settings["access_token_configured"] != want {
			t.Errorf("token %q: got %v", token, settings["access_token_configured"])
		}
	}
}

func TestHandleRepoPriority_KeepsGivenListsAndDefaultsMissingOnes(t *testing.T) {
	st := state.NewState(1, "t", nil)
	pm, _ := github.NewPriorityManager("", nil, nil)
	var body struct{ Priority, Paused []string }
	_ = json.Unmarshal(serve(handleRepoPriority(st, pm), http.MethodPost, `{"priority":["o/a"],"paused":["o/b"]}`).Body.Bytes(), &body)
	if len(body.Priority) != 1 || len(body.Paused) != 1 {
		t.Fatalf("given lists must be kept: %+v", body)
	}
	prio, paused := pm.GetState()
	if len(prio) != 1 || prio[0] != "o/a" || len(paused) != 1 || paused[0] != "o/b" {
		t.Fatalf("priority manager not updated: prio=%v paused=%v", prio, paused)
	}
	_ = json.Unmarshal(serve(handleRepoPriority(st, pm), http.MethodPost, `{}`).Body.Bytes(), &body)
	if body.Priority == nil || body.Paused == nil || len(body.Priority) != 0 {
		t.Fatalf("missing lists must become empty lists: %+v", body)
	}
}

func TestHandleWorkflowAction_RejectsRunIDZero(t *testing.T) {
	if rec := serve(handleWorkflowAction(state.NewState(1, "t", nil)), http.MethodPost, `{"repo":"o/r","run_id":0,"action":"rerun"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestValidateAndApplySettings_AcceptsLimitValues(t *testing.T) {
	one, zero, four, max := 1, 0, 4, 3600
	for _, p := range []SettingsPayload{
		{MaxRunners: &one}, {MinRunners: &zero}, {MinRunners: &four}, {PollInterval: &one}, {PollInterval: &max},
		{MaxRunnersMacOS: &zero}, {MaxRunnersWindows: &zero},
	} {
		if _, err := prepareSettingsUpdate(&config.Config{MaxRunners: 4}, &p); err != nil {
			t.Errorf("%+v rejected: %v", p, err)
		}
	}
	cfg := &config.Config{MaxRunners: 4}
	st := state.NewState(4, "t", nil)
	if _, err := prepareSettingsUpdate(cfg, &SettingsPayload{RunnerCPUs: &one}); err != nil {
		t.Fatalf("RUNNER_CPUS=1 must validate: %v", err)
	}
	applySettingsInMemory(cfg, st, &SettingsPayload{RunnerCPUs: &one})
	if cfg.RunnerCPUs != 1 {
		t.Fatalf("RUNNER_CPUS=1 must apply: %d", cfg.RunnerCPUs)
	}
}

func TestStopRunnerWithFallback_RetriesByName(t *testing.T) {
	var stopped []string
	rd := &actDriver{stopFunc: func(id string) error {
		stopped = append(stopped, id)
		if id == "runner-abc" {
			return nil
		}
		return errors.New("unknown id")
	}}
	st := state.NewState(1, "t", nil)
	st.UpdateFleet([]state.RunnerInfo{{ID: "abc", Name: "runner-abc"}}, nil)
	if err := stopRunnerWithFallback(context.Background(), rd, st, "abc"); err != nil || len(stopped) != 2 || stopped[1] != "runner-abc" {
		t.Fatalf("err %v, stopped %v", err, stopped)
	}
}

func TestRandomHex(t *testing.T) {
	old := randRead
	defer func() { randRead = old }()
	randRead = func(b []byte) (int, error) { copy(b, []byte{1, 2, 3}); return len(b), nil }
	if got := randomHex(3); got != "010203" {
		t.Fatalf("got %q", got)
	}
	randRead = func([]byte) (int, error) { return 0, errors.New("no entropy") }
	if got := randomHex(3); len(got) > 6 {
		t.Fatalf("fallback must stay within 6 hex digits, got %q", got)
	}
}

func TestLaunchBridgeTerminal_Status300IsAFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMultipleChoices)
		_, _ = w.Write([]byte(`{"terminal_launched":true}`))
	}))
	defer srv.Close()
	t.Setenv("HOST_VM_BRIDGE_URL", srv.URL)
	if launchBridgeTerminal(httptest.NewRequest(http.MethodPost, "/", nil), RunnerActionPayload{}, "r", "docker") {
		t.Fatal("HTTP 300 from the bridge must not count as launched")
	}
}

func TestStopRunnerWithFallback_NeverStopsAnotherRunner(t *testing.T) {
	var stopped []string
	rd := &actDriver{stopFunc: func(id string) error {
		stopped = append(stopped, id)
		if id == "abc" {
			return errors.New("unknown id")
		}
		return nil
	}}
	st := state.NewState(2, "t", nil)
	st.UpdateFleet([]state.RunnerInfo{{ID: "other", Name: "other-name"}, {ID: "abc", Name: "runner-abc"}}, nil)
	_ = stopRunnerWithFallback(context.Background(), rd, st, "abc")
	for _, s := range stopped {
		if s == "other-name" {
			t.Fatalf("stopped an unrelated runner: %v", stopped)
		}
	}
}

// The default MAX_RUNNERS (4) would allow it; the one in effect does not.
func TestPrepareSettings_ChecksMinRunnersAgainstTheCurrentMax(t *testing.T) {
	three := 3
	if _, err := prepareSettingsUpdate(&config.Config{MaxRunners: 2}, &SettingsPayload{MinRunners: &three}); err == nil {
		t.Error("min_runners 3 accepted with MAX_RUNNERS=2")
	}
}

func TestApplySettings_PublishesPlatformLimitsWhenOneIsSent(t *testing.T) {
	one := 1
	for _, c := range []struct {
		p        SettingsPayload
		mac, win int
	}{
		{SettingsPayload{MaxRunnersMacOS: &one}, 1, 2},
		{SettingsPayload{MaxRunnersWindows: &one}, 2, 1},
	} {
		st := state.NewState(4, "t", nil)
		applySettingsInMemory(&config.Config{MaxRunnersMacOS: 2, MaxRunnersWindows: 2}, st, &c.p)
		if snap := st.GetSnapshot(); snap.MaxRunnersMacOS != c.mac || snap.MaxRunnersWindows != c.win {
			t.Errorf("limits %d/%d, want %d/%d", snap.MaxRunnersMacOS, snap.MaxRunnersWindows, c.mac, c.win)
		}
	}
}

func TestRoutingStatus_BillingIsStaleAfterThreeRefreshIntervals(t *testing.T) {
	for _, c := range []struct {
		interval int
		age      time.Duration
		ok       bool
	}{
		{100, 200 * time.Second, true}, {100, 400 * time.Second, false}, {0, time.Hour, true},
	} {
		st := state.NewState(4, "t", nil)
		st.SetActionsBilling(&state.ActionsBilling{MinutesKnown: true, AsOf: time.Now().Add(-c.age)})
		if got := routingStatus(&config.Config{ActionsBillingRefreshInterval: c.interval}, st).BillingOK; got != c.ok {
			t.Errorf("refreshed every %d s, %s old: billing_ok = %v", c.interval, c.age, got)
		}
	}
}
