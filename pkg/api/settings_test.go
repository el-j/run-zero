package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/el-j/run-zero/pkg/config"
	"github.com/el-j/run-zero/pkg/state"
)

// A field the client leaves out stays as it is, also in the saved overrides, and
// an empty or zero size goes back to the automatic one.
func TestSettings_SizingIsOnlyChangedWhenSent(t *testing.T) {
	t.Setenv("RUNZERO_STATE_DIR", t.TempDir())
	cfg := &config.Config{MaxRunners: 4}
	h := handleSettings(cfg, state.NewState(4, "t", nil))
	for _, c := range []struct {
		body, memory string
		cpus         int
		saved        string
	}{
		{`{"runner_mode":"zero"}`, "", 0, "RUNNER_MODE=zero"},
		{`{"runner_memory":"8G","runner_cpus":4}`, "8G", 4, "RUNNER_CPUS=4,RUNNER_MEMORY=8G,RUNNER_MODE=zero"},
		{`{"runner_mode":"auto"}`, "8G", 4, "RUNNER_CPUS=4,RUNNER_MEMORY=8G,RUNNER_MODE=auto"},
		{`{"runner_memory":"","runner_cpus":0}`, "", 0, "RUNNER_CPUS=0,RUNNER_MEMORY=,RUNNER_MODE=auto"},
	} {
		expectCode(t, do(h, http.MethodPost, "/", c.body), http.StatusOK)
		if cfg.RunnerMemory != c.memory || cfg.RunnerCPUs != c.cpus {
			t.Errorf("%s: memory %q, cpus %d", c.body, cfg.RunnerMemory, cfg.RunnerCPUs)
		}
		data, err := os.ReadFile(config.SettingsOverridesPath())
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Fields(string(data))
		sort.Strings(lines)
		if got := strings.Join(lines, ","); got != c.saved {
			t.Errorf("%s: saved %s, want %s", c.body, got, c.saved)
		}
	}
	expectCode(t, do(h, http.MethodPost, "/", `{"runner_cpus":-1}`), http.StatusBadRequest)
}

func TestServer_Settings(t *testing.T) {
	srv, cfg, _, _, _ := setupTestServer(t)
	defer func() { _ = srv.Shutdown(context.Background()) }()

	addr := srv.Addr()
	url := "http://" + addr + "/api/settings"

	resp, err := http.Get(url)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/settings failed: %v", err)
	}

	newMax := 8
	newMin := 2
	newPoll := 15
	payload := SettingsPayload{
		MaxRunners:   &newMax,
		MinRunners:   &newMin,
		PollInterval: &newPoll,
	}
	body, _ := json.Marshal(payload)
	respPost, err := http.Post(url, "application/json", bytes.NewReader(body))
	if err != nil || respPost.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/settings failed: %v, code=%d", err, respPost.StatusCode)
	}
	if cfg.MaxRunners != 8 || cfg.MinRunners != 2 || cfg.PollInterval != 15 {
		t.Errorf("expected updated config values, got max=%d, min=%d, poll=%d", cfg.MaxRunners, cfg.MinRunners, cfg.PollInterval)
	}

	badMax := 0
	badBody, _ := json.Marshal(SettingsPayload{MaxRunners: &badMax})
	respBadMax, _ := http.Post(url, "application/json", bytes.NewReader(badBody))
	if respBadMax.StatusCode != http.StatusBadRequest {
		t.Errorf("expected 400 for max_runners < 1, got %d", respBadMax.StatusCode)
	}

	badMin := 10
	badBody2, _ := json.Marshal(SettingsPayload{MinRunners: &badMin})
	respBadMin, _ := http.Post(url, "application/json", bytes.NewReader(badBody2))
	if respBadMin.StatusCode != http.StatusBadRequest {
		t.Errorf("expected 400 for min > max, got %d", respBadMin.StatusCode)
	}

	negMin := -1
	badBodyNeg, _ := json.Marshal(SettingsPayload{MinRunners: &negMin})
	respBadNeg, _ := http.Post(url, "application/json", bytes.NewReader(badBodyNeg))
	if respBadNeg.StatusCode != http.StatusBadRequest {
		t.Errorf("expected 400 for min < 0, got %d", respBadNeg.StatusCode)
	}

	badPoll := 5000
	badBody3, _ := json.Marshal(SettingsPayload{PollInterval: &badPoll})
	respBadPoll, _ := http.Post(url, "application/json", bytes.NewReader(badBody3))
	if respBadPoll.StatusCode != http.StatusBadRequest {
		t.Errorf("expected 400 for poll > 3600, got %d", respBadPoll.StatusCode)
	}

	autoDisc := false
	autoRoute := false
	proxies := false
	cache := false
	otherPayload := SettingsPayload{
		AutoDiscover:   &autoDisc,
		AutoRouteVM:    &autoRoute,
		ProxiesEnabled: &proxies,
		CacheEnabled:   &cache,
	}
	otherBody, _ := json.Marshal(otherPayload)
	respOther, _ := http.Post(url, "application/json", bytes.NewReader(otherBody))
	if respOther.StatusCode != http.StatusOK {
		t.Errorf("expected 200 for other fields update, got %d", respOther.StatusCode)
	}

	respBadJSON, _ := http.Post(url, "application/json", strings.NewReader("bad-json{"))
	if respBadJSON.StatusCode != http.StatusBadRequest {
		t.Errorf("expected 400 for bad json, got %d", respBadJSON.StatusCode)
	}

	reqDel, _ := http.NewRequest(http.MethodDelete, url, nil)
	respDel, _ := http.DefaultClient.Do(reqDel)
	if respDel.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("expected 405 on DELETE, got %d", respDel.StatusCode)
	}
}

// Settings the daemon would refuse to start with are neither saved nor applied,
// also when they only clash with a value the payload does not carry.
func TestSettings_RejectsWhatTheDaemonWouldNotLoad(t *testing.T) {
	t.Setenv("RUNZERO_STATE_DIR", t.TempDir())
	cfg := &config.Config{MinRunners: 3, MaxRunners: 4}
	h := handleSettings(cfg, state.NewState(4, "t", nil))
	for body, want := range map[string]string{
		`{"max_runners":2}`:                   "MIN_RUNNERS=3 cannot exceed MAX_RUNNERS=2",
		`{"min_runners":5}`:                   "MIN_RUNNERS=5 cannot exceed MAX_RUNNERS=4",
		`{"min_runners":6,"max_runners":5}`:   "MIN_RUNNERS=6 cannot exceed MAX_RUNNERS=5",
		`{"runner_backend":"floppy"}`:         "RUNNER_BACKEND",
		`{"poll_interval":0,"max_runners":9}`: "poll_interval",
	} {
		rec := do(h, http.MethodPost, "/", body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d %s, want 400 with %q", body, rec.Code, rec.Body.String(), want)
		}
		if _, err := os.Stat(config.SettingsOverridesPath()); err == nil {
			t.Fatalf("%s: saved", body)
		}
		if cfg.MinRunners != 3 || cfg.MaxRunners != 4 || cfg.RunnerBackend != "" {
			t.Fatalf("%s: applied: %+v", body, cfg)
		}
	}
	expectCode(t, do(h, http.MethodPost, "/", `{"min_runners":2,"max_runners":2}`), http.StatusOK)
	expectCode(t, do(h, http.MethodPost, "/", `{"max_runners":3}`), http.StatusOK)
}
