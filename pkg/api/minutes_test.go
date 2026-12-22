package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/el-j/run-zero/pkg/config"
	"github.com/el-j/run-zero/pkg/state"
)

func postSettings(t *testing.T, url string, v interface{}) *http.Response {
	t.Helper()
	b, _ := json.Marshal(v)
	resp, err := http.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestSettingsRunnerModeAndMinutes(t *testing.T) {
	t.Setenv("RUNZERO_STATE_DIR", t.TempDir())
	srv, cfg, _, _, _ := setupTestServer(t)
	defer func() { _ = srv.Shutdown(t.Context()) }()
	url := "http://" + srv.Addr() + "/api/settings"

	mode, thr, unk, inc := "zero", 10, "leave", 500
	resp := postSettings(t, url, SettingsPayload{RunnerMode: &mode, MinutesThreshold: &thr, MinutesOnUnknown: &unk, ActionsIncludedMinutes: &inc})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("want 200, got %d", resp.StatusCode)
	}
	if cfg.RunnerMode != "zero" || cfg.MinutesThreshold != 10 || cfg.MinutesOnUnknown != "leave" || cfg.ActionsIncludedMinutes != 500 {
		t.Errorf("cfg not updated: %+v", cfg)
	}
	get, _ := http.Get(url)
	var body map[string]interface{}
	_ = json.NewDecoder(get.Body).Decode(&body)
	if body["runner_mode"] != "zero" || body["minutes_threshold"] != float64(10) || body["minutes_on_unknown"] != "leave" || body["actions_included_minutes"] != float64(500) {
		t.Errorf("GET /api/settings missing new fields: %v", body)
	}
}

func TestSettingsInvalidMinutesRejected(t *testing.T) {
	t.Setenv("RUNZERO_STATE_DIR", t.TempDir())
	srv, cfg, _, _, _ := setupTestServer(t)
	defer func() { _ = srv.Shutdown(t.Context()) }()
	url := "http://" + srv.Addr() + "/api/settings"

	bad, neg, unk := "bogus", -1, "maybe"
	for _, p := range []SettingsPayload{{RunnerMode: &bad}, {MinutesThreshold: &neg}, {MinutesOnUnknown: &unk}, {ActionsIncludedMinutes: &neg}} {
		if resp := postSettings(t, url, p); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("want 400 for %+v, got %d", p, resp.StatusCode)
		}
	}
	if cfg.RunnerMode != "auto" || cfg.MinutesThreshold != 50 {
		t.Errorf("cfg mutated: %+v", cfg)
	}
}

func TestStatusRoutingBlock(t *testing.T) {
	st := state.NewState(4, "t", nil)
	cfg := &config.Config{RunnerMode: "auto", MinutesThreshold: 50, MinutesOnUnknown: "take", ActionsBillingRefreshInterval: 300}
	get := func() map[string]interface{} {
		rec := do(handleStatusAndFleet(cfg, st), http.MethodGet, "/", "")
		var body map[string]interface{}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		r, _ := body["routing"].(map[string]interface{})
		if r == nil {
			t.Fatalf("no routing block: %v", body)
		}
		return r
	}
	r := get()
	if r["active"] != true {
		t.Errorf("the scaler enforces the mode, so active must be true: %v", r)
	}
	if r["mode"] != "auto" || r["billing_ok"] != false || r["effective"] != "run-zero" || r["on_unknown"] != "take" {
		t.Errorf("unknown billing + take: %v", r)
	}
	cfg.MinutesOnUnknown = "leave"
	if r = get(); r["effective"] != "github" {
		t.Errorf("unknown billing + leave: %v", r)
	}
	st.SetActionsBilling(&state.ActionsBilling{MinutesKnown: true, MinutesRemaining: 40, AsOf: time.Now()})
	r = get()
	if r["effective"] != "run-zero" || r["billing_ok"] != true || r["minutes_remaining"] != float64(40) || r["minutes_known"] != true || r["threshold"] != float64(50) {
		t.Errorf("low minutes: %v", r)
	}
	st.SetActionsBilling(&state.ActionsBilling{MinutesKnown: true, MinutesRemaining: 400, AsOf: time.Now()})
	if r = get(); r["effective"] != "github" {
		t.Errorf("ok minutes: %v", r)
	}
	// Inside the hysteresis margin the last decision stands, as in the scaler.
	st.SetActionsBilling(&state.ActionsBilling{IncludedMinutes: 1000, MinutesKnown: true, MinutesRemaining: 100, AsOf: time.Now()})
	cfg.MinutesMarginPercent = 10
	if r = get(); r["effective"] != "github" {
		t.Errorf("inside the margin, coming from above: %v", r)
	}
	st.SetRoutedToZero(true)
	if r = get(); r["effective"] != "run-zero" {
		t.Errorf("inside the margin, coming from below: %v", r)
	}
	cfg.RunnerMode = "zero"
	if r = get(); r["effective"] != "run-zero" {
		t.Errorf("zero mode: %v", r)
	}
}

func TestPrepareSettingsUpdateIsAtomic(t *testing.T) {
	cfg := &config.Config{MaxRunners: 4, PollInterval: 30, RunnerMode: "auto"}
	poll, bad, mr := 10, "bogus", 8
	u, err := prepareSettingsUpdate(cfg, &SettingsPayload{MaxRunners: &mr, PollInterval: &poll, RunnerMode: &bad})
	if err == nil || u != nil {
		t.Fatalf("expected error and no updates, got %v %v", u, err)
	}
	if cfg.MaxRunners != 4 || cfg.PollInterval != 30 || cfg.RunnerMode != "auto" {
		t.Errorf("cfg mutated on failed prepare: %+v", cfg)
	}
}
