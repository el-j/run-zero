package builder

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const ampBase = "runzero-vm-base-amd64"

// healRig has a fresh arm64 base and a stale amd64 one (no stamp); runItem
// records what is built and calls hook for each item.
func healRig(t *testing.T, hook func(o *fakeOrb, it ImageBuildItem) error) (m *BuildManager, ins *ImageInspector, o *fakeOrb, built func() []string) {
	t.Helper()
	t.Setenv("HOST_VM_BRIDGE_URL", "")
	setVar(t, &idlePollInterval, time.Millisecond)
	setVar(t, &reconcilePollInterval, time.Millisecond)
	b, o := orbRig(t, armBase, ampBase)
	o.fail["docker"] = ""
	_ = b.WriteStamp("arm64")
	m = NewBuildManager(b, o, nil, nil)
	var mu sync.Mutex
	var items []string
	m.runItem = func(_ context.Context, it ImageBuildItem) error {
		mu.Lock()
		items = append(items, it.Kind+"/"+it.Arch)
		mu.Unlock()
		return hook(o, it)
	}
	return m, NewImageInspector(b, o), o, func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(items) }
}

func (o *fakeOrb) remove(name string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.vms = slices.DeleteFunc(o.vms, func(v vmInfo) bool { return v.Name == name })
}

// The base that vanished during a one-image plan is built by the next plan.
func TestReconcileOnStartup_PlansAgainAfterASingleImage(t *testing.T) {
	m, ins, _, built := healRig(t, func(o *fakeOrb, it ImageBuildItem) error {
		if it.Arch == "amd64" {
			o.remove(armBase) // deleted outside RunZero meanwhile
		}
		return nil
	})
	if _, err := m.ReconcileOnStartup(bg, ins, "both"); err != nil {
		t.Fatal(err)
	}
	if got := built(); !slices.Equal(got, []string{"vm/amd64", "vm/arm64"}) {
		t.Fatalf("built %v", got)
	}
}

// A failed build ends the plan: it is not planned again.
func TestReconcileOnStartup_StopsAfterAFailedSingleImage(t *testing.T) {
	m, ins, _, built := healRig(t, func(o *fakeOrb, it ImageBuildItem) error {
		o.remove(armBase)
		return errOrb
	})
	p, err := m.ReconcileOnStartup(bg, ins, "both")
	if err != nil || p == nil || p.Status != string(StatusFailed) || len(built()) != 1 {
		t.Fatalf("%+v %v %v", p, err, built())
	}
}

// The periodic check leaves stale images alone and builds the missing one.
func TestReconcileMissing_BuildsOnlyMissing(t *testing.T) {
	m, ins, o, built := healRig(t, func(*fakeOrb, ImageBuildItem) error { return nil })
	if p, err := m.ReconcileMissing(bg, ins, "both"); err != nil || p != nil || len(built()) != 0 {
		t.Fatalf("stale image built: %+v %v %v", p, err, built())
	}
	var logs []string
	m.logHook = func(l string) { logs = append(logs, l) }
	o.remove(armBase)
	p, err := m.ReconcileMissing(bg, ins, "both")
	if err != nil || p == nil || p.Trigger != "self-heal" || !slices.Equal(built(), []string{"vm/arm64"}) {
		t.Fatalf("%+v %v %v", p, err, built())
	}
	if !strings.Contains(strings.Join(logs, "\n"), "Self-heal check: 1 image(s)") {
		t.Errorf("%v", logs)
	}
}

// A failing build is not hammered: within the back-off nothing is started.
func TestReconcileMissing_RespectsBackOff(t *testing.T) {
	m, ins, o, built := healRig(t, func(*fakeOrb, ImageBuildItem) error { return errors.New("mirror down") })
	o.remove(armBase)
	var logs []string
	m.logHook = func(l string) { logs = append(logs, l) }
	for range 3 {
		if _, err := m.ReconcileMissing(bg, ins, "both"); err != nil {
			t.Fatal(err)
		}
		<-m.done
	}
	if len(built()) != 1 {
		t.Fatalf("built %v", built())
	}
	if strings.Contains(strings.Join(logs, "\n"), "not rebuilding") {
		t.Error("the periodic check should not repeat the back-off notice")
	}
}

// A build running meanwhile (by hand, say) is awaited, never overlapped.
func TestReconcileMissing_WaitsForARunningBuild(t *testing.T) {
	release := make(chan struct{})
	m, ins, o, built := healRig(t, func(*fakeOrb, ImageBuildItem) error { <-release; return nil })
	o.remove(armBase)
	if _, err := m.TriggerBuild(bg, ImageBuildRequest{Items: []ImageBuildItem{{Kind: "vm", Arch: "amd64"}}}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := m.ReconcileMissing(bg, ins, "both"); done <- err }()
	time.Sleep(20 * time.Millisecond)
	if len(built()) != 1 {
		t.Fatalf("overlapped: %v", built())
	}
	close(release)
	if err := <-done; err != nil || !slices.Equal(built(), []string{"vm/amd64", "vm/arm64"}) {
		t.Fatalf("%v %v", err, built())
	}
}

func TestReconcileMissing_EndsWithShutdown(t *testing.T) {
	m, ins, o, _ := healRig(t, func(*fakeOrb, ImageBuildItem) error { return nil })
	o.remove(armBase)
	m.Shutdown(bg)
	if _, err := m.ReconcileMissing(bg, ins, "both"); !errors.Is(err, ErrShuttingDown) {
		t.Fatal(err)
	}
}

func TestWaitsForIdle(t *testing.T) {
	for trigger, want := range map[string]bool{"startup": true, "self-heal": true, "manual": false, "": false} {
		if waitsForIdle(trigger) != want {
			t.Errorf("%q", trigger)
		}
	}
}

// The bridge logs the build under the trigger it was given, not as "manual",
// and its own start line is not mirrored next to the one logged here.
func TestBridgeBuild_CarriesTheTriggerAndMirrorsNoStartLine(t *testing.T) {
	fastPoll(t)
	var got ImageBuildRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&got)
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"build_id":"b1"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(ImageBuildProgress{Status: "ready", LogLines: []string{startLinePrefix + "b1 (trigger: self-heal)", "real line"}})
	}))
	defer srv.Close()
	m, _ := newTestManager(t, nil)
	m.activeBuild = &ImageBuildProgress{}
	var lines []string
	m.logHook = func(l string) { lines = append(lines, l) }
	ctx := context.WithValue(bg, triggerKey{}, "self-heal")
	if err := m.buildVMImageViaBridge(ctx, srv.URL, "arm64"); err != nil {
		t.Fatal(err)
	}
	if got.Trigger != "self-heal" {
		t.Errorf("trigger %q", got.Trigger)
	}
	if all := strings.Join(lines, "\n"); strings.Contains(all, startLinePrefix) || !strings.Contains(all, "real line") {
		t.Errorf("log: %s", all)
	}
	if triggerOf(bg) != "" {
		t.Error("trigger outside a build")
	}
}

func TestRunBuild_PutsTheTriggerInTheContext(t *testing.T) {
	m, _ := newTestManager(t, nil)
	got := make(chan string, 1)
	m.runItem = func(ctx context.Context, _ ImageBuildItem) error { got <- triggerOf(ctx); return nil }
	if _, err := m.TriggerBuild(bg, ImageBuildRequest{Target: "vm", Arch: "arm64", Trigger: "self-heal"}); err != nil {
		t.Fatal(err)
	}
	if tr := <-got; tr != "self-heal" {
		t.Errorf("%q", tr)
	}
}

// The operator's cancel sticks for the periodic check, also for the images the
// cancelled build had not reached; a manual build of one lifts it.
func TestReconcileMissing_LeavesCancelledImagesAlone(t *testing.T) {
	var m *BuildManager
	m, ins, o, built := healRig(t, func(*fakeOrb, ImageBuildItem) error { _ = m.CancelBuild(); return context.Canceled })
	o.remove(armBase)
	for range 3 {
		if _, err := m.ReconcileMissing(bg, ins, "both"); err != nil {
			t.Fatal(err)
		}
		<-m.done
	}
	if len(built()) != 1 {
		t.Fatalf("rebuilt after a cancel: %v", built())
	}
	// Not-yet-reached items of a cancelled build count as well.
	m.cancelled = map[string]bool{}
	m.runItem = func(context.Context, ImageBuildItem) error { _ = m.CancelBuild(); return context.Canceled }
	if _, err := m.TriggerBuild(bg, ImageBuildRequest{Items: []ImageBuildItem{{Kind: "vm", Arch: "arm64"}, {Kind: "vm", Arch: "amd64"}}}); err != nil {
		t.Fatal(err)
	}
	<-m.done
	if len(m.cancelled) != 2 {
		t.Fatalf("%v", m.cancelled)
	}
	m.runItem = func(context.Context, ImageBuildItem) error { return nil }
	if _, err := m.TriggerBuild(bg, ImageBuildRequest{Target: "vm", Arch: "arm64", Trigger: "manual"}); err != nil {
		t.Fatal(err)
	}
	<-m.done
	if m.cancelled["vm/arm64"] || !m.cancelled["vm/amd64"] {
		t.Errorf("%v", m.cancelled)
	}
}

// A build that succeeds although the image stays missing is not repeated every
// pass, with the failure file writable or not.
func TestReconcileMissing_BacksOffAfterASuccessThatChangedNothing(t *testing.T) {
	for _, writable := range []bool{true, false} {
		m, ins, o, built := healRig(t, func(*fakeOrb, ImageBuildItem) error { return nil })
		o.remove(armBase)
		if !writable {
			file := filepath.Join(t.TempDir(), "f")
			_ = os.WriteFile(file, nil, 0o600)
			m.gb.cfg.StateDir = file
		}
		for range 4 {
			if _, err := m.ReconcileMissing(bg, ins, "both"); err != nil {
				t.Fatal(err)
			}
			<-m.done
		}
		if len(built()) != 1 {
			t.Fatalf("writable %v: built %v", writable, built())
		}
		if _, ok := m.gb.failureOf("vm", "arm64", m.gb.contentOf("vm", "")); ok != writable {
			t.Errorf("writable %v: failure recorded %v", writable, ok)
		}
	}
}

// "Up to date" is said only when nothing was left out of the plan.
func TestReconcileOnStartup_DoesNotClaimUpToDateAfterBuildingTheStale(t *testing.T) {
	m, ins, _, built := healRig(t, func(*fakeOrb, ImageBuildItem) error { return nil })
	var logs []string
	m.logHook = func(l string) { logs = append(logs, l) }
	if _, err := m.ReconcileOnStartup(bg, ins, "both"); err != nil || len(built()) != 1 {
		t.Fatal(err, built())
	}
	if strings.Contains(strings.Join(logs, "\n"), "up to date") {
		t.Errorf("%v", logs)
	}
}

// A bridge build that was adopted may be another one: its start line is kept.
func TestMirrorBridgeProgress_KeepsTheStartLineOfAnAdoptedBuild(t *testing.T) {
	m, _ := newTestManager(t, nil)
	m.activeBuild = &ImageBuildProgress{}
	m.mirrorBridgeProgress(ImageBuildProgress{LogLines: []string{startLinePrefix + "b9"}}, 0, false)
	if len(m.activeBuild.LogLines) != 1 {
		t.Errorf("%v", m.activeBuild.LogLines)
	}
}
