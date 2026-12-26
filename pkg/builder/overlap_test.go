package builder

import (
	"context"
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

// The first build is still cleaning up when the second one runs. Its end used to
// drop the second one's cancel function, so that could not be cancelled.
func TestCancelRetryCancel(t *testing.T) {
	b, o := orbRig(t)
	m := NewBuildManager(b, o, nil, nil)
	started, release := make(chan string, 2), make(chan struct{})
	m.runItem = func(ctx context.Context, it ImageBuildItem) error {
		started <- it.Arch
		<-ctx.Done()
		if it.Arch == "arm64" {
			<-release
		}
		return ctx.Err()
	}
	first, err := m.TriggerBuild(bg, ImageBuildRequest{Target: "vm", Arch: "arm64"})
	if err != nil {
		t.Fatal(err)
	}
	firstDone := m.done
	<-started
	_ = m.CancelBuild()
	second, err := m.TriggerBuild(bg, ImageBuildRequest{Target: "vm", Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if first.BuildID == second.BuildID {
		t.Errorf("two builds called %s", first.BuildID)
	}
	secondDone := m.done
	release <- struct{}{}
	<-firstDone
	_ = m.CancelBuild()
	select {
	case <-secondDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the second build cannot be cancelled")
	}
}

// Shutdown waits for a build cancelled before, whose clean-up still runs, and
// for the one started since. After it nothing new starts.
func TestShutdown_WaitsForEveryBuild(t *testing.T) {
	b, o := orbRig(t)
	m := NewBuildManager(b, o, nil, nil)
	release, started := make(chan struct{}), make(chan struct{}, 2)
	m.runItem = func(ctx context.Context, it ImageBuildItem) error {
		started <- struct{}{}
		<-ctx.Done()
		if it.Arch == "arm64" {
			<-release
		}
		return ctx.Err()
	}
	for _, arch := range []string{"arm64", "amd64"} {
		if _, err := m.TriggerBuild(bg, ImageBuildRequest{Target: "vm", Arch: arch}); err != nil {
			t.Fatal(err)
		}
		<-started
		_ = m.CancelBuild()
	}
	ctx, cancel := context.WithTimeout(bg, 30*time.Millisecond)
	defer cancel()
	if m.Shutdown(ctx); ctx.Err() == nil {
		t.Fatal("did not wait for the first build")
	}
	close(release)
	m.Shutdown(bg)
	if _, err := m.TriggerBuild(bg, ImageBuildRequest{Target: "vm", Arch: "arm64"}); !errors.Is(err, ErrShuttingDown) {
		t.Fatalf("started a build during the shutdown: %v", err)
	}
}

// The bridge outlives the daemon: a restarted daemon follows its build further.
func TestShutdown_LeavesTheBridgesBuildAlone(t *testing.T) {
	fastPoll(t)
	for _, shutdown := range []bool{true, false} {
		var polls, cancels atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/cancel"):
				cancels.Add(1)
			case r.Method == http.MethodPost:
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte(`{"build_id":"b1"}`))
			default:
				polls.Add(1)
				_, _ = w.Write([]byte(`{"status":"building"}`))
			}
		}))
		m, _ := newTestManager(t, func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("no orbctl") })
		t.Setenv("HOST_VM_BRIDGE_URL", srv.URL)
		if _, err := m.TriggerBuild(bg, ImageBuildRequest{Target: "vm", Arch: "arm64"}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the bridge", func() bool { return polls.Load() > 0 })
		if shutdown {
			m.Shutdown(bg)
		} else {
			_ = m.CancelBuild()
			<-m.done
		}
		if got := cancels.Load() == 0; got != shutdown {
			t.Errorf("shutdown %v: %d cancels", shutdown, cancels.Load())
		}
		srv.Close()
	}
}

func TestStopTimeoutCoversTheCleanUp(t *testing.T) {
	if StopTimeout <= stopGrace {
		t.Errorf("waiting %s for a clean-up of up to %s", StopTimeout, stopGrace)
	}
	ctx, cancel := context.WithCancel(bg)
	longer, stop := outliving(ctx, 30*time.Millisecond)
	defer stop()
	cancel()
	time.Sleep(5 * time.Millisecond)
	if longer.Err() != nil {
		t.Error("ended at once")
	}
	select {
	case <-longer.Done():
	case <-time.After(5 * time.Second):
		t.Error("the clean-up is not bounded")
	}
}

// A cancel between the two renames must not leave the host without a base image.
func TestBuild_ACancelDoesNotInterruptThePromotion(t *testing.T) {
	b, o := orbRig(t, armBase)
	ctx, cancel := context.WithCancel(bg)
	o.hook = func(_ context.Context, line string) error {
		if strings.HasPrefix(line, "orbctl rename "+armStaging) {
			cancel()
		}
		return nil
	}
	if _, err := b.BuildBaseImage(ctx, "arm64"); err != nil || o.names() != armBase {
		t.Fatalf("%v, left %s", err, o.names())
	}
}

// The bridge's build may need the lock that the container build holds.
func TestContainerBuild_DoesNotHoldTheLockWhileItWaitsForTheBridge(t *testing.T) {
	fastPoll(t)
	setVar(t, &lockPollInterval, time.Millisecond)
	fakeDocker(t, "exit 0")
	b, o := orbRig(t)
	m := NewBuildManager(b, o, nil, nil)
	var mu sync.Mutex
	bridgeBuilds, polls := false, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		polls++
		// The second time it is asked, i.e. with the lock taken, it has a build
		// that wants the lock. It ends once it got it.
		if polls == 2 {
			bridgeBuilds = true
		}
		if bridgeBuilds {
			if unlock, ok, _ := b.tryLockBuilds(); ok {
				unlock()
				bridgeBuilds = false
			}
		}
		status := map[bool]string{true: "building", false: "ready"}[bridgeBuilds]
		_, _ = w.Write([]byte(`{"active_build":{"status":"` + status + `"}}`))
	}))
	defer srv.Close()
	t.Setenv("HOST_VM_BRIDGE_URL", srv.URL)
	ctx, cancel := context.WithTimeout(bg, 5*time.Second)
	defer cancel()
	if err := m.buildContainerImage(ctx, "arm64"); err != nil {
		t.Fatalf("deadlock: %v", err)
	}
	if polls < 4 {
		t.Errorf("only asked %d times", polls)
	}
	// Cancelled while the bridge builds on and on.
	forever := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"active_build":{"status":"building"}}`))
	}))
	defer forever.Close()
	t.Setenv("HOST_VM_BRIDGE_URL", forever.URL)
	ctx, cancel = context.WithTimeout(bg, 20*time.Millisecond)
	defer cancel()
	if err := m.buildContainerImage(ctx, "arm64"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

// Between two images of the startup check a job came in: a build by hand need
// not wait until it is over.
func TestStartupBuilds_GiveWayToAManualBuildWhileTheyWait(t *testing.T) {
	m, ins, built := startupRig(t)
	var busy atomic.Bool
	m.SetBusyCheck(busy.Load)
	inner := m.runItem
	m.runItem = func(ctx context.Context, it ImageBuildItem) error { busy.Store(true); return inner(ctx, it) }
	done := make(chan error, 1)
	go func() { _, err := m.ReconcileOnStartup(bg, ins, "both"); done <- err }()
	waitFor(t, "the first image", func() bool {
		p := m.GetActiveBuild()
		return len(built()) == 1 && p != nil && p.Status == string(StatusReady)
	})
	if p := m.GetActiveBuild(); len(p.Items) != 1 || !strings.Contains(strings.Join(p.LogLines, "\n"), "1 image(s) follow once the runners are idle") {
		t.Errorf("%+v", p)
	}
	if _, err := m.TriggerBuild(bg, ImageBuildRequest{Target: "container", Arch: "arm64"}); err != nil {
		t.Fatalf("a manual build has to wait for a waiting one: %v", err)
	}
	waitFor(t, "the manual build", func() bool { return slices.Contains(built(), "container/arm64") })
	time.Sleep(20 * time.Millisecond)
	if len(built()) != 2 {
		t.Fatalf("%v", built())
	}
	busy.Store(false)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	<-m.done
	if got := built(); len(got) != 3 || !strings.HasPrefix(got[2], "vm/") || got[2] == got[0] {
		t.Fatalf("each image once, also when it still looks stale: %v", got)
	}
}

// What the operator built meanwhile is not built again.
func TestStartupBuilds_PlanAgainAfterWaiting(t *testing.T) {
	m, ins, built := startupRig(t)
	var busy atomic.Bool
	busy.Store(true)
	waiting := make(chan struct{})
	var once sync.Once
	m.SetBusyCheck(func() bool { once.Do(func() { close(waiting) }); return busy.Load() })
	done := make(chan error, 1)
	go func() { _, err := m.ReconcileOnStartup(bg, ins, "arm64"); done <- err }()
	<-waiting
	o := m.exec.(*fakeOrb)
	o.mu.Lock()
	o.add(armBase, "stopped")
	o.mu.Unlock()
	_ = m.gb.WriteStamp("arm64")
	busy.Store(false)
	if err := <-done; err != nil || m.GetActiveBuild() != nil {
		t.Fatal(err, built())
	}
}

func TestStartupBuilds_EndWithTheDaemon(t *testing.T) {
	m, ins, _ := startupRig(t)
	ctx, cancel := context.WithCancel(bg)
	m.runItem = func(ctx context.Context, _ ImageBuildItem) error { cancel(); <-ctx.Done(); return ctx.Err() }
	if _, err := m.ReconcileOnStartup(ctx, ins, "both"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	m.Shutdown(bg)
	if _, err := m.ReconcileOnStartup(bg, ins, "both"); !errors.Is(err, ErrShuttingDown) {
		t.Fatal(err)
	}
}

// A clone of a base that kept its build limits would be slow for no visible reason.
func TestBuild_SaysWhenTheLimitsStay(t *testing.T) {
	b, o := orbRig(t)
	o.fail["orbctl config set machine."+armStaging+".memory_mib"] = "unknown key"
	t.Setenv("HOST_VM_BRIDGE_URL", "")
	m := NewBuildManager(b, o, nil, nil)
	if _, err := m.TriggerBuild(bg, ImageBuildRequest{Target: "vm", Arch: "arm64"}); err != nil {
		t.Fatal(err)
	}
	log := strings.Join(waitBuild(t, m, string(StatusReady)).LogLines, "\n")
	if strings.Count(log, "Could not remove the build's") != 1 || !strings.Contains(log, "memory_mib limit") || !strings.Contains(log, "unknown key") {
		t.Errorf("log: %s", log)
	}
	event := false
	for len(b.Events()) > 0 {
		event = strings.Contains((<-b.Events()).Detail, "memory_mib limit") || event
	}
	if !event {
		t.Error("no event")
	}
	delete(o.fail, "orbctl config set machine."+armStaging+".memory_mib")
	o.fail["orbctl config"] = ""
	b.SetWarn(nil) // must not panic
	_ = b.WriteStamp("amd64")
	if built, err := b.BuildBaseImage(bg, "amd64"); !built || err != nil {
		t.Fatal(err)
	}
}

// The toolchain script goes on after a failed nvm, which left an image without Node.
func TestProvisionScript_FailsWithoutNode(t *testing.T) {
	for name, c := range map[string]struct {
		nvm string
		ok  bool
	}{
		"node and npm": {"node() { echo v26; }; npm() { echo 11; }", true},
		"no npm":       {"node() { echo v26; }; npm() { return 127; }", false},
		"no node":      {"node() { return 127; }; npm() { echo 11; }", false},
		"no nvm":       {"", false},
	} {
		home := t.TempDir()
		if c.nvm != "" {
			_ = os.Mkdir(filepath.Join(home, ".nvm"), 0o755)
			_ = os.WriteFile(filepath.Join(home, ".nvm", "nvm.sh"), []byte(c.nvm+"\nfalse\n"), 0o600)
		}
		out, err := runBash(t, home, "set -eE\n"+nodeCheckSnippet+"\necho went on")
		if (err == nil) != c.ok || strings.Contains(out, "went on") != c.ok || strings.Contains(out, "Node.js is missing") == c.ok {
			t.Errorf("%s: %v: %s", name, err, out)
		}
	}
	script := FullProvisionScript("arm64", "", "echo tools")
	if check, tools := strings.Index(script, nodeCheckSnippet), strings.Index(script, "bash /tmp/runzero-provision-toolchain.sh"); check < tools {
		t.Error("not checked after the toolchain")
	}
	if strings.Contains(FullProvisionScript("arm64", "", ""), nodeCheckSnippet) {
		t.Error("without the toolchain there is no Node")
	}
}

// A failure ends the plan, as does the last image.
func TestStartupBuilds_EndAfterTheLastOrAFailure(t *testing.T) {
	for _, fails := range []bool{false, true} {
		m, ins, _ := startupRig(t)
		var n atomic.Int32
		m.runItem = func(context.Context, ImageBuildItem) error {
			if n.Add(1); fails {
				return errOrb
			}
			return nil
		}
		p, err := m.ReconcileOnStartup(bg, ins, "both")
		if err != nil || p == nil || len(p.Items) != 2 || (p.Status == string(StatusFailed)) != fails || (n.Load() == 1) != fails {
			t.Errorf("fails %v: %+v, %v, %d built", fails, p, err, n.Load())
		}
	}
}
