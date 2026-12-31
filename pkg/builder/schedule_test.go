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
	"sync/atomic"
	"testing"
	"time"
)

// startupRig is a manager whose two golden VMs are missing and whose builds are
// recorded instead of run.
func startupRig(t *testing.T) (m *BuildManager, ins *ImageInspector, built func() []string) {
	t.Helper()
	t.Setenv("HOST_VM_BRIDGE_URL", "")
	setVar(t, &idlePollInterval, time.Millisecond)
	setVar(t, &reconcilePollInterval, time.Millisecond)
	b, o := orbRig(t)
	o.fail["docker"] = "" // container images: unknown
	m = NewBuildManager(b, o, nil, nil)
	var mu sync.Mutex
	var items []string
	m.runItem = func(_ context.Context, it ImageBuildItem) error {
		mu.Lock()
		defer mu.Unlock()
		items = append(items, it.Kind+"/"+it.Arch)
		return nil
	}
	return m, NewImageInspector(b, o), func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(items) }
}

func TestStartupBuilds_WaitForRunningJobs(t *testing.T) {
	m, ins, built := startupRig(t)
	var busy atomic.Bool
	busy.Store(true)
	m.SetBusyCheck(busy.Load)
	done := make(chan error, 1)
	go func() { _, err := m.ReconcileOnStartup(bg, ins, "both"); done <- err }()
	time.Sleep(20 * time.Millisecond)
	if len(built()) != 0 || m.GetActiveBuild() != nil {
		t.Fatal("built while a job was running")
	}
	// The operator does not have to wait.
	if _, err := m.TriggerBuild(bg, ImageBuildRequest{Target: "container", Arch: "arm64"}); err != nil {
		t.Fatal(err)
	}
	waitBuild(t, m, string(StatusReady))
	inner := m.runItem
	m.runItem = func(ctx context.Context, it ImageBuildItem) error { busy.Store(true); return inner(ctx, it) }
	busy.Store(false)
	waitFor(t, "the first image", func() bool { return len(built()) == 2 })
	time.Sleep(20 * time.Millisecond)
	if len(built()) != 2 {
		t.Fatal("the second image did not wait for the job that came in")
	}
	busy.Store(false)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the second image", func() bool { return len(built()) == 3 })
	<-m.done
}

func TestStartupBuilds_DoNotWaitForever(t *testing.T) {
	m, ins, built := startupRig(t)
	setVar(t, &idleWaitMax, 20*time.Millisecond)
	m.SetBusyCheck(func() bool { return true })
	if _, err := m.ReconcileOnStartup(bg, ins, "arm64"); err != nil {
		t.Fatal(err)
	}
	<-m.done
	if len(built()) != 1 {
		t.Fatal(built())
	}
	setVar(t, &idleWaitMax, time.Hour)
	m.held = map[string]time.Time{} // the image is still missing: forget that it was backed off
	_ = os.Remove(m.gb.failuresPath())
	ctx, cancel := context.WithTimeout(bg, 20*time.Millisecond)
	defer cancel()
	if _, err := m.ReconcileOnStartup(ctx, ins, "arm64"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestStartupBuilds_BackOffAfterAFailure(t *testing.T) {
	m, ins, _ := startupRig(t)
	var logs []string
	m.logHook = func(l string) { logs = append(logs, l) }
	fails := true
	n := 0
	m.runItem = func(context.Context, ImageBuildItem) error {
		n++
		if fails {
			return errors.New("mirror down")
		}
		return nil
	}
	start := func() {
		if _, err := m.ReconcileOnStartup(bg, ins, "arm64"); err != nil {
			t.Fatal(err)
		}
		<-m.done
	}
	start()
	start()
	if n != 1 || !strings.Contains(strings.Join(logs, "\n"), "not rebuilding vm/arm64 before") || strings.Contains(strings.Join(logs, "\n"), "up to date") {
		t.Fatalf("built %d times; %v", n, logs)
	}
	if im := ins.Inspect(bg).VMImages[0]; im.LastError != "mirror down" || im.RetryAt == "" || im.Status != "missing" {
		t.Fatalf("%+v", im)
	}
	// Once due, it is tried again; by hand, at any time.
	all := m.gb.failures()
	f := all["vm/arm64"]
	f.RetryAt = time.Now().Add(-time.Second)
	data, _ := json.Marshal(map[string]buildFailure{"vm/arm64": f})
	_ = os.WriteFile(m.gb.failuresPath(), data, 0o600)
	start()
	if n != 2 {
		t.Fatal("not retried when due")
	}
	fails = false
	if _, err := m.TriggerBuild(bg, ImageBuildRequest{Target: "vm", Arch: "arm64"}); err != nil {
		t.Fatal(err)
	}
	<-m.done
	if n != 3 || len(m.gb.failures()) != 0 {
		t.Fatalf("%d builds, failures %v", n, m.gb.failures())
	}
	if strings.Contains(strings.Join(logs, "\n"), "Could not record") {
		t.Errorf("complains although it recorded: %v", logs)
	}
	file := filepath.Join(t.TempDir(), "f")
	_ = os.WriteFile(file, nil, 0o600)
	m.gb.cfg.StateDir, fails = file, true
	_, _ = m.TriggerBuild(bg, ImageBuildRequest{Target: "vm", Arch: "arm64"})
	<-m.done
	if !strings.Contains(strings.Join(logs, "\n"), "Could not record the outcome") {
		t.Error("silent about an unwritable state directory")
	}
}

func TestReconcileOnStartup_RemovesLeftovers(t *testing.T) {
	for _, leftover := range []bool{true, false} {
		m, ins, _ := startupRig(t)
		var logs strings.Builder
		m.logHook = func(line string) { logs.WriteString(line + "\n") }
		if leftover {
			m.exec.(*fakeOrb).add(armStaging, "running")
		}
		if _, err := m.ReconcileOnStartup(bg, ins, "arm64"); err != nil {
			t.Fatal(err)
		}
		<-m.done
		if names := m.exec.(*fakeOrb).names(); names != "" || !strings.Contains(logs.String(), "Starting build") {
			t.Fatal(names, logs.String())
		}
		if strings.Contains(logs.String(), "left behind") != leftover {
			t.Errorf("leftover %v, but the log says: %s", leftover, logs.String())
		}
	}
}

// A cancelled build cleans up before the process may exit, and is no failure.
func TestShutdown_WaitsForTheCleanUp(t *testing.T) {
	t.Setenv("HOST_VM_BRIDGE_URL", "")
	b, o := orbRig(t)
	m := NewBuildManager(b, o, nil, nil)
	m.Shutdown(bg) // nothing to do
	m = NewBuildManager(b, o, nil, nil)
	o.hook = func(ctx context.Context, line string) error {
		if strings.HasPrefix(line, "orb -m") {
			<-ctx.Done()
		}
		return nil
	}
	if _, err := m.TriggerBuild(bg, ImageBuildRequest{Target: "vm", Arch: "arm64"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "provisioning", func() bool { return o.names() == armStaging })
	expiredCtx, cancel := context.WithCancel(bg)
	cancel()
	m.Shutdown(expiredCtx) // does not hang
	m.Shutdown(bg)
	if o.names() != "" || len(b.failures()) != 0 {
		t.Fatalf("left %q, failures %v", o.names(), b.failures())
	}
}

// buildingBridge is a bridge that is busy with another build at first.
type buildingBridge struct {
	mu     sync.Mutex
	posts  int
	first  ImageBuildProgress // the build that is already running
	second ImageBuildProgress
}

func (b *buildingBridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case r.Method == http.MethodPost:
		b.posts++
		if b.posts == 1 {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"a build is already in progress (id: first)"}`))
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"build_id":"second"}`))
	case strings.HasSuffix(r.URL.Path, "/first"):
		_ = json.NewEncoder(w).Encode(b.first)
	case strings.HasSuffix(r.URL.Path, "/second"):
		_ = json.NewEncoder(w).Encode(b.second)
	default:
		http.NotFound(w, r)
	}
}

// The bridge's running build used to be taken for ours whatever it built.
func TestBridge_AnotherBuildIsNotOurs(t *testing.T) {
	fastPoll(t)
	arm, amd := ImageBuildItem{Kind: "vm", Arch: "arm64"}, ImageBuildItem{Kind: "vm", Arch: "amd64"}
	for name, c := range map[string]struct {
		first ImageBuildProgress
		posts int
		err   string
	}{
		"other arch":        {ImageBuildProgress{Status: "ready", Items: []ImageBuildItem{arm}}, 2, ""},
		"container":         {ImageBuildProgress{Status: "ready", Items: []ImageBuildItem{{Kind: "container", Arch: "amd64"}}}, 2, ""},
		"other failed":      {ImageBuildProgress{Status: "failed", Error: "x", Items: []ImageBuildItem{arm}}, 2, ""},
		"failed before it":  {ImageBuildProgress{Status: "failed", Error: "x", Items: []ImageBuildItem{arm, amd}}, 2, ""},
		"includes it":       {ImageBuildProgress{Status: "ready", Items: []ImageBuildItem{arm, amd}, CurrentIndex: 1}, 1, ""},
		"failed at it":      {ImageBuildProgress{Status: "failed", Error: "Failed building vm (amd64): out of disk", Items: []ImageBuildItem{arm, amd}, CurrentIndex: 1}, 1, "out of disk"},
		"failed, old index": {ImageBuildProgress{Status: "failed", Error: "y", Items: []ImageBuildItem{amd}, CurrentIndex: 1}, 1, "y"},
	} {
		b := &buildingBridge{first: c.first, second: ImageBuildProgress{Status: "ready"}}
		srv := httptest.NewServer(b)
		m, _ := newTestManager(t, nil)
		err := m.buildVMImageViaBridge(bg, srv.URL, "amd64")
		if (err == nil) != (c.err == "") || (err != nil && err.Error() != c.err) {
			t.Errorf("%s: %v, want %q", name, err, c.err)
		}
		if b.posts != c.posts {
			t.Errorf("%s: %d build requests, want %d", name, b.posts, c.posts)
		}
		srv.Close()
	}
}

// A restarted bridge has forgotten the build; waiting for it would never end.
func TestBridge_LostBuildFails(t *testing.T) {
	fastPoll(t)
	gone := bridgeStub(t, "b1", []func(http.ResponseWriter, *http.Request){http.NotFound}, nil)
	m, _ := newTestManager(t, nil)
	if err := m.buildVMImageViaBridge(bg, gone.URL, "arm64"); err == nil || !strings.Contains(err.Error(), "no longer knows build b1") {
		t.Fatal(err)
	}
	setVar(t, &bridgeLostAfter, 20*time.Millisecond)
	broken := bridgeStub(t, "b1", []func(http.ResponseWriter, *http.Request){func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(502) }}, nil)
	if err := m.buildVMImageViaBridge(bg, broken.URL, "arm64"); err == nil || !strings.Contains(err.Error(), "lost contact") || !strings.Contains(err.Error(), "502") {
		t.Fatal(err)
	}
	bad := bridgeStub(t, "bad\u007fid", []func(http.ResponseWriter, *http.Request){http.NotFound}, nil)
	if err := m.buildVMImageViaBridge(bg, bad.URL, "arm64"); err == nil || !strings.Contains(err.Error(), "lost contact") {
		t.Fatal(err)
	}
}

// Containers and VMs are built by two processes that may share no file system.
func TestContainerBuild_WaitsForTheBridge(t *testing.T) {
	fastPoll(t)
	fakeDocker(t, "exit 0")
	var polls atomic.Int32
	status := "building"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if polls.Add(1) > 2 && status == "building" {
			_, _ = w.Write([]byte(`{"active_build":{"status":"ready"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"active_build":{"status":"building"}}`))
	}))
	defer srv.Close()
	t.Setenv("HOST_VM_BRIDGE_URL", srv.URL)
	m, _ := newTestManager(t, nil)
	var logs []string
	m.logHook = func(l string) { logs = append(logs, l) }
	if err := m.buildContainerImage(bg, "arm64"); err != nil || polls.Load() != 4 { // the last time with the lock taken

		t.Fatal(err, polls.Load())
	}
	if n := strings.Count(strings.Join(logs, "\n"), "Waiting for the host bridge"); n != 1 {
		t.Errorf("said so %d times", n)
	}
	status = "forever"
	setVar(t, &bridgePollInterval, time.Hour)
	ctx, cancel := context.WithTimeout(bg, 30*time.Millisecond)
	defer cancel()
	m.waitForBridge(ctx)
	if ctx.Err() == nil {
		t.Error("did not wait")
	}
	srv.Close()
	m.waitForBridge(bg) // no bridge, no build
}

func TestContainerBuild_WaitsForTheLock(t *testing.T) {
	setVar(t, &lockPollInterval, time.Millisecond)
	fakeDocker(t, "exit 0")
	t.Setenv("HOST_VM_BRIDGE_URL", "none")
	b, o := orbRig(t)
	unlock, _, _ := b.tryLockBuilds()
	var waiting atomic.Bool
	m := NewBuildManager(b, o, func(l string) {
		if strings.Contains(l, "Waiting for another image build") {
			waiting.Store(true)
		}
	}, nil)
	done := make(chan error, 1)
	go func() { done <- m.buildContainerImage(bg, "arm64") }()
	waitFor(t, "the wait", waiting.Load)
	select {
	case err := <-done:
		t.Fatalf("two image builds at once: %v", err)
	default:
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
