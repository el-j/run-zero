package driver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/el-j/run-zero/pkg/state"
)

func TestBridgeDriver_Methods(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/drivers/orbstack/spawn":
			_ = json.NewEncoder(w).Encode(map[string]string{"runner_id": "remote-orb-1"})
		case "/api/drivers/orbstack/runners":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"runners": []state.RunnerInfo{{ID: "remote-orb-1", Name: "orb-1"}},
			})
		case "/api/drivers/orbstack/stop", "/api/drivers/orbstack/cleanup":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	bd := NewBridgeDriver(srv.URL, "orbstack", "test-token", srv.Client())
	if bd.Backend() != "orbstack" {
		t.Fatalf("expected backend orbstack, got %s", bd.Backend())
	}

	info, err := bd.SpawnRunner(context.Background(), RunnerSpec{Name: "orb-1", Repo: "o/r"})
	if err != nil || info.ID != "remote-orb-1" {
		t.Fatalf("unexpected spawn result: info=%v, err=%v", info, err)
	}

	list, err := bd.ListRunners(context.Background())
	if err != nil || len(list) != 1 || list[0].ID != "remote-orb-1" {
		t.Fatalf("unexpected list result: list=%v, err=%v", list, err)
	}

	if err := bd.StopRunner(context.Background(), "remote-orb-1"); err != nil {
		t.Fatalf("unexpected stop error: %v", err)
	}

	if err := bd.CleanupAll(context.Background()); err != nil {
		t.Fatalf("unexpected cleanup error: %v", err)
	}
}

func TestBridgeDriver_TartServesMacOSWhenTheHostHasIt(t *testing.T) {
	answer, asked := `{"available_vm_drivers":["orbstack","tart"]}`, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			asked++
			_, _ = w.Write([]byte(answer))
			return
		}
		_, _ = w.Write([]byte(`{"runner_id":"m1"}`))
	}))
	defer srv.Close()

	b := NewBridgeDriver(srv.URL, KindTart, "", nil)
	if b.client.Timeout <= tartBootTimeout {
		t.Error("a request must outlast the boot of a macOS guest")
	}
	for _, arch := range []string{"", "both", "arm64"} {
		if !b.Supports("macos", arch) {
			t.Errorf("macos/%s must be supported", arch)
		}
	}
	if asked != 1 {
		t.Errorf("the answer must be kept: asked %d times", asked)
	}
	if b.Supports("macos", "amd64") || b.Supports("linux", "arm64") || b.Supports("", "") {
		t.Error("only macOS on arm64")
	}
	if p := b.SupportedPlatforms(); len(p) != 1 || p[0] != "macos" {
		t.Errorf("platforms %v", p)
	}
	info, err := b.SpawnRunner(context.Background(), RunnerSpec{Name: "m"})
	if err != nil || info.Platform != "macos" {
		t.Fatalf("info %+v, err %v", info, err)
	}

	// Asked again once the answer is old.
	answer = `{"available_vm_drivers":["orbstack"]}`
	b.readyAt = time.Now().Add(-bridgeReadyTTL)
	if b.Supports("macos", "arm64") {
		t.Error("no Tart on the host")
	}

	linux := NewBridgeDriver(srv.URL, "orbstack", "", nil)
	if !linux.Supports("linux", "arm64") || !linux.Supports("", "") || linux.Supports("macos", "arm64") {
		t.Error("OrbStack serves Linux only")
	}
	if p := linux.SupportedPlatforms(); len(p) != 1 || p[0] != "linux" {
		t.Errorf("platforms %v", p)
	}
	for _, url := range []string{"http://127.0.0.1:1", "http://bad host"} {
		if NewBridgeDriver(url, KindTart, "", nil).Supports("macos", "") {
			t.Errorf("%s cannot be ready", url)
		}
	}
}
