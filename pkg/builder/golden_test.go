package builder

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestBuild_ReplacesTheBaseAndLeavesNothingElse(t *testing.T) {
	b, o := orbRig(t, armBase, armStaging, armStaging, armBase+"-previous", "other")
	old := o.id(armBase)
	if built, err := b.BuildBaseImage(bg, "arm64"); err != nil || !built {
		t.Fatal(built, err)
	}
	if got := o.names(); got != "other,"+armBase || o.id(armBase) == old || b.IsStale("arm64") {
		t.Fatalf("VMs %s", got)
	}
	if o.called("orbctl create -a arm64 -u runner --cpus 2 --memory 4G ubuntu:24.04 "+armStaging) != 1 {
		t.Errorf("the build must be limited: %v", o.calls)
	}
	for _, key := range []string{"cpu", "memory_mib"} {
		if o.called("orbctl config set machine."+armStaging+"."+key+" 0") != 1 {
			t.Errorf("clones would inherit the %s limit", key)
		}
	}
	if o.vms[1].State != "stopped" {
		t.Error("the base must not keep running")
	}
}

func TestBuild_LimitsAreConfigurable(t *testing.T) {
	t.Setenv("RUNZERO_BUILD_CPUS", "6")
	t.Setenv("RUNZERO_BUILD_MEMORY", "12G")
	b, o := orbRig(t)
	_, _ = b.BuildBaseImage(bg, "arm64")
	if o.called("orbctl create -a arm64 -u runner --cpus 6 --memory 12G") != 1 {
		t.Error(o.calls)
	}
	b = NewGoldenBuilder(Config{StateDir: t.TempDir(), CPUs: "3", Memory: "5G"}, o)
	_, _ = b.BuildBaseImage(bg, "amd64")
	if o.called("orbctl create -a amd64 -u runner --cpus 3 --memory 5G") != 1 {
		t.Error(o.calls)
	}
	setVar(t, &provisionTimeout, provisionTimeout)
	t.Setenv("RUNZERO_PROVISION_TIMEOUT", "2h")
	NewGoldenBuilder(Config{}, o)
	if provisionTimeout != 2*time.Hour {
		t.Error(provisionTimeout)
	}
	t.Setenv("RUNZERO_PROVISION_TIMEOUT", "0s")
	NewGoldenBuilder(Config{}, o)
	if provisionTimeout != 2*time.Hour {
		t.Error("a zero timeout must be ignored")
	}
}

// However a build ends, its staging VM is gone and the old base still there.
func TestBuild_AFailureLeavesNoStagingVMAndTheOldBase(t *testing.T) {
	const provisioning = "orb -m " + armStaging + " -u runner bash"
	for name, c := range map[string]struct {
		fail map[string]string
		want string
	}{
		"create":      {map[string]string{"orbctl create": "no IP address"}, "failed creating staging VM " + armStaging + ": exit status 1: no IP address"},
		"provision":   {map[string]string{provisioning: "lost connection"}, "provisioning failed on " + armStaging + ": exit status 1: lost connection"},
		"free name":   {map[string]string{"orbctl rename " + armBase: "locked"}, "failed renaming " + armBase + " to " + armBase + "-previous: exit status 1: locked"},
		"take name":   {map[string]string{"orbctl rename " + armStaging: "locked"}, "failed renaming " + armStaging},
		"lost config": {map[string]string{"orbctl config": "x", "orbctl rename " + armStaging: "locked"}, "locked"},
	} {
		b, o := orbRig(t, armBase)
		base := o.id(armBase)
		o.fail = c.fail
		built, err := b.BuildBaseImage(bg, "arm64")
		if built || !errors.Is(err, errOrb) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v %v", name, built, err)
		}
		if o.names() != armBase || o.id(armBase) != base || !b.IsStale("arm64") {
			t.Errorf("%s: left %s", name, o.names())
		}
	}
}

func TestBuild_PromotionNeedsTheVMList(t *testing.T) {
	b, o := orbRig(t, armBase)
	o.add(armStaging, "running")
	o.fail["orbctl list"] = ""
	if err := b.PromoteStaging(bg, armStaging, armBase); err == nil || !strings.Contains(err.Error(), "could not list VMs") {
		t.Fatal(err)
	}
	o.fail = map[string]string{"orbctl delete": "busy"}
	o.add(armBase+"-previous", "stopped")
	if err := b.PromoteStaging(bg, armStaging, armBase); err == nil || !strings.Contains(err.Error(), "could not delete every VM") {
		t.Fatal(err)
	}
	if o.called("orbctl rename") != 0 {
		t.Fatal("renamed without knowing what is there")
	}
}

func TestBuild_TimeoutsAndCancelCleanUp(t *testing.T) {
	setVar(t, &orbctlCreateTimeout, time.Hour)
	setVar(t, &provisionTimeout, time.Hour)
	block := func(prefix string) func(context.Context, string) error {
		return func(ctx context.Context, line string) error {
			if strings.HasPrefix(line, prefix) {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}
	}
	b, o := orbRig(t)
	o.add(armStaging, "running")
	orbctlCreateTimeout = 10 * time.Millisecond
	o.hook = block("orbctl create")
	if _, err := b.BuildBaseImage(bg, "arm64"); err == nil || !strings.Contains(err.Error(), "orbctl create timed out after 10ms") || o.names() != "" {
		t.Fatalf("%v, left %q", err, o.names())
	}
	orbctlCreateTimeout, provisionTimeout = time.Hour, 10*time.Millisecond
	o.hook = block("orb -m " + armStaging + " -u runner bash")
	if _, err := b.BuildBaseImage(bg, "arm64"); err == nil || !strings.Contains(err.Error(), "timed out after 10ms") || o.names() != "" {
		t.Fatalf("%v, left %q", err, o.names())
	}
	if o.called("orb -m "+armStaging+" -u runner tail -n 200 /home/runner/provision.log") != 1 {
		t.Error("the log must be read before the VM is deleted")
	}
	provisionTimeout = time.Hour
	ctx, cancel := context.WithTimeout(bg, 20*time.Millisecond)
	defer cancel()
	if _, err := b.BuildBaseImage(ctx, "arm64"); err == nil || !strings.Contains(err.Error(), "was interrupted") || o.names() != "" {
		t.Fatalf("%v, left %q", err, o.names())
	}
}

// The provisioning script logs to a file in the VM, which dies with the VM.
func TestBuild_ProvisionErrorCarriesTheLog(t *testing.T) {
	b, o := orbRig(t)
	o.fail["orb -m "+armStaging+" -u runner bash"] = "from orb"
	o.fail["orb -m "+armStaging+" -u runner tail"] = ""
	_, err := b.BuildBaseImage(bg, "arm64")
	if err == nil || !strings.Contains(err.Error(), "from orb") || !strings.Contains(err.Error(), "could not be read: exit status 1") {
		t.Fatal(err)
	}
	m := NewBuildManager(b, o, nil, nil)
	t.Setenv("HOST_VM_BRIDGE_URL", "")
	log := strings.Repeat("a line of the log\n", 300) + "E: Unable to fetch some archives"
	delete(o.fail, "orb -m "+armStaging+" -u runner tail")
	o.hook = func(_ context.Context, line string) error {
		if strings.Contains(line, " tail ") {
			return errors.New(log)
		}
		return nil
	}
	if _, err := m.TriggerBuild(bg, ImageBuildRequest{Target: "vm", Arch: "arm64"}); err != nil {
		t.Fatal(err)
	}
	p := waitBuild(t, m, string(StatusFailed))
	if !strings.HasPrefix(p.Error, "Failed building vm (arm64): provisioning failed on ") || !strings.Contains(p.Error, "E: Unable to fetch some archives") || len(p.Error) > maxErrorDetail+300 {
		t.Fatalf("%d bytes: %s", len(p.Error), p.Error)
	}
	if n := strings.Count(strings.Join(p.LogLines, "\n"), "[PROVISION] a line of the log"); n < 299 {
		t.Fatalf("%d log lines", n)
	}
}

func TestExecOutputSuffix(t *testing.T) {
	long := strings.Repeat("x", 100) + "\n" + strings.Repeat("y", maxErrorDetail-1)
	for in, want := range map[string]string{
		" \n": "", " a\n": ": a",
		strings.Repeat("z", maxErrorDetail): ": " + strings.Repeat("z", maxErrorDetail),
		long:                                ": [...] " + strings.Repeat("y", maxErrorDetail-1),
		"é" + strings.Repeat("z", maxErrorDetail-1): ": [...] " + strings.Repeat("z", maxErrorDetail-1),
	} {
		if got := execOutputSuffix([]byte(in)); got != want {
			t.Errorf("%.20q: got %.40q (%d), want %.40q (%d)", in, got, len(got), want, len(want))
		}
	}
}

func TestBuild_RefusesWhileLeftoversRemain(t *testing.T) {
	b, o := orbRig(t, armStaging)
	o.fail["orbctl delete"] = "machine is locked"
	if _, err := b.BuildBaseImage(bg, "arm64"); err == nil || !strings.Contains(err.Error(), "machine is locked") || o.called("orbctl create") != 0 {
		t.Fatal(err)
	}
	b, o = orbRig(t)
	o.hook = func(_ context.Context, line string) error {
		if strings.HasPrefix(line, "orbctl create") {
			o.fail["orbctl list"] = "" // OrbStack goes away
			return errOrb
		}
		return nil
	}
	if _, err := b.BuildBaseImage(bg, "arm64"); err == nil || !strings.Contains(err.Error(), "failed creating") || !strings.Contains(err.Error(), "could not list VMs to delete") {
		t.Fatalf("both failures must show: %v", err)
	}
}

func TestCleanInterrupted(t *testing.T) {
	b, o := orbRig(t, armStaging, "runzero-vm-base-amd64", armStaging, "runzero-vm-base-amd64-building", armBase+"-previous", "job")
	unlock, ok, err := b.tryLockBuilds()
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	if got := b.CleanInterrupted(bg); got != nil || o.called("orbctl") != 0 {
		t.Fatalf("a build is running, but cleaned %v", got)
	}
	unlock()
	if got := b.CleanInterrupted(bg); len(got) != 3 {
		t.Fatalf("cleaned %v", got)
	}
	if (vmInfo{Name: "n"}).ref() != "n" || (vmInfo{ID: "i", Name: "n"}).ref() != "i" {
		t.Error("names are not unique, IDs are")
	}
	if got := o.names(); got != "runzero-vm-base-amd64,"+armBase+",job" {
		t.Fatalf("left %s", got)
	}
}

// Stopping a staging VM fails the build in it with a bare "exit status 1".
func TestEnsureBaseImagesStopped_SparesARunningBuild(t *testing.T) {
	b, o := orbRig(t)
	o.add(armBase, "running")
	o.add(armStaging, "running")
	o.add("job", "running")
	if got, err := b.EnsureBaseImagesStopped(bg); err != nil || len(got) != 1 || got[0] != armBase || o.vms[1].State != "running" {
		t.Fatalf("%v %v %+v", got, err, o.vms)
	}
}

// Two builds of one image (two daemons, the bridge and the CLI, ...) used to
// delete each other's staging VM.
func TestBuild_ConcurrentRequestsJoin(t *testing.T) {
	setVar(t, &lockPollInterval, time.Millisecond)
	b1, o := orbRig(t)
	b2 := NewGoldenBuilder(b1.cfg, o)
	release := make(chan struct{})
	o.hook = func(_ context.Context, line string) error {
		if strings.HasPrefix(line, "orb -m") {
			<-release
		}
		return nil
	}
	var wg sync.WaitGroup
	built := make([]bool, 2)
	errs := make([]error, 2)
	for i, b := range []*GoldenBuilder{b1, b2} {
		wg.Add(1)
		go func() { defer wg.Done(); built[i], errs[i] = b.BuildBaseImage(bg, "arm64") }()
	}
	waitFor(t, "the first build", func() bool { return o.called("orbctl create") == 1 })
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if built[0] == built[1] || errs[0] != nil || errs[1] != nil || o.called("orbctl create") != 1 || o.names() != armBase {
		t.Fatalf("built %v, errors %v, %d creates, VMs %s", built, errs, o.called("orbctl create"), o.names())
	}
}

func TestBuildLock_WaitsAndFails(t *testing.T) {
	setVar(t, &lockPollInterval, time.Millisecond)
	b, _ := orbRig(t)
	unlock, _, _ := b.tryLockBuilds()
	ctx, cancel := context.WithTimeout(bg, 30*time.Millisecond)
	defer cancel()
	if _, err := b.BuildBaseImage(ctx, "arm64"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if e := <-b.Events(); !strings.Contains(e.Detail, "Waiting for another image build") || len(b.Events()) != 0 {
		t.Fatalf("%+v, then %d more", e, len(b.Events()))
	}
	unlock()

	file := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(file, nil, 0o600)
	t.Setenv("RUNZERO_LOCK_DIR", filepath.Join(file, "sub"))
	if _, err := b.BuildBaseImage(bg, "arm64"); err == nil || !strings.Contains(err.Error(), "build lock") {
		t.Fatal(err)
	}
	m := NewBuildManager(b, &mockExecutor{}, nil, nil)
	if err := m.buildContainerImage(bg, "arm64"); err == nil || !strings.Contains(err.Error(), "build lock") {
		t.Fatal(err)
	}
	dir := t.TempDir()
	_ = os.Mkdir(filepath.Join(dir, "image-build.lock"), 0o700)
	t.Setenv("RUNZERO_LOCK_DIR", dir)
	if _, ok, err := b.tryLockBuilds(); ok || err == nil {
		t.Fatal("a directory cannot be the lock file")
	}
}

// Some file systems cannot lock at all. Waiting for that to change never ends.
func TestBuildLock_OnlyWaitsForAnotherHolder(t *testing.T) {
	setVar(t, &lockPollInterval, time.Millisecond)
	b, _ := orbRig(t)
	for err, waits := range map[error]bool{syscall.EWOULDBLOCK: true, syscall.ENOTSUP: false, syscall.ENOLCK: false} {
		setVar(t, &flock, func(int, int) error { return err })
		ctx, cancel := context.WithTimeout(bg, 200*time.Millisecond)
		_, got := b.lockBuilds(ctx, nil)
		cancel()
		if errors.Is(got, context.DeadlineExceeded) != waits || (!waits && (!errors.Is(got, err) || !strings.Contains(got.Error(), "RUNZERO_LOCK_DIR"))) {
			t.Errorf("%v: %v", err, got)
		}
	}
}

func TestLockDir(t *testing.T) {
	t.Setenv("RUNZERO_LOCK_DIR", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	if got := lockDir("state"); !strings.HasPrefix(got, home) || filepath.Base(got) != "runzero" {
		t.Error(got)
	}
	t.Setenv("HOME", filepath.Join(os.DevNull, "x"))
	if got := lockDir("state"); got != "state" {
		t.Error("an unwritable home must not stop builds: " + got)
	}
	t.Setenv("HOME", "")
	if got := lockDir("state"); got != "state" {
		t.Error(got)
	}
}

func TestFailures_BackOffPerContent(t *testing.T) {
	b, _ := orbRig(t)
	it := ImageBuildItem{Kind: "vm", Arch: "arm64"}
	boom := errors.New("boom")
	for i, want := range []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 16 * time.Hour, 24 * time.Hour, 24 * time.Hour} {
		if err := b.noteOutcome(it, "v1", boom); err != nil {
			t.Fatal(err)
		}
		f, ok := b.failureOf("vm", "arm64", "v1")
		if d := time.Until(f.RetryAt); !ok || f.Count != i+1 || f.Error != "boom" || d > want || d < want-time.Minute {
			t.Fatalf("failure %d: %+v, retry in %s, want %s", i+1, f, d, want)
		}
	}
	if _, ok := b.failureOf("vm", "arm64", "v2"); ok {
		t.Error("a changed script is worth a try")
	}
	if _, ok := b.failureOf("vm", "amd64", "v1"); ok {
		t.Error("the other architecture did not fail")
	}
	_ = b.noteOutcome(it, "v2", boom)
	if f, ok := b.failureOf("vm", "arm64", "v2"); !ok || f.Count != 1 {
		t.Errorf("%+v", f)
	}
	images := []InfrastructureImageStatus{{Arch: "arm64", Status: "stale"}, {Arch: "amd64", Status: "missing"}, {Arch: "arm64", Status: "ready"}}
	_ = b.noteOutcome(it, b.stampValue(), boom)
	b.annotateFailures("vm", "", images)
	if images[0].LastError != "boom" || images[0].RetryAt == "" || images[1].LastError != "" || images[2].LastError != "" {
		t.Errorf("%+v", images)
	}
	_ = b.noteOutcome(it, "v2", nil)
	if len(b.failures()) != 0 {
		t.Error("a success clears the failure")
	}

	_ = os.WriteFile(b.failuresPath(), []byte("null"), 0o600)
	if err := b.noteOutcome(it, "v1", boom); err != nil || len(b.failures()) != 1 {
		t.Errorf("an empty record is one without failures: %v", err)
	}

	file := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(file, nil, 0o600)
	b.cfg.StateDir = filepath.Join(file, "sub")
	if b.noteOutcome(it, "", boom) == nil || b.noteOutcome(it, "", nil) != nil {
		t.Error("an unwritable state directory only matters when there is something to write")
	}
	b.cfg.StateDir = t.TempDir()
	_ = os.Mkdir(b.failuresPath()+".tmp", 0o700)
	if b.noteOutcome(it, "", boom) == nil {
		t.Error("expected a write error")
	}
}

func runBash(t *testing.T, home, script string) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// The retry helper and the error trap are what turn "exit status 1" into a cause.
func TestProvisionScript_RetriesAndNamesTheFailingCommand(t *testing.T) {
	dir := t.TempDir()
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stub("sudo", "exit 0")
	stub("flaky", `echo x >> "$COUNT"; [ "$(wc -l < "$COUNT")" -ge "$OK_AT" ]`)
	run := func(okAt string) (string, error) {
		count := filepath.Join(t.TempDir(), "count")
		cmd := exec.Command("bash", "-c", robustnessSnippet+"\nretry flaky\necho went on")
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "RUNZERO_RETRY_DELAY=0", "COUNT="+count, "OK_AT="+okAt)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run("5"); err != nil || !strings.Contains(out, "Attempt 4 failed") || !strings.Contains(out, "went on") {
		t.Fatalf("%v: %s", err, out)
	}
	if out, err := run("6"); err == nil || !strings.Contains(out, "Giving up after 5 attempts: flaky") || !strings.Contains(out, "FAILED (exit 1)") || strings.Contains(out, "went on") {
		t.Fatalf("%v: %s", err, out)
	}
	script := FullProvisionScript("amd64", "", "echo tools")
	if out, err := exec.Command("bash", "-n", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, want := range []string{"retry sudo ./bin/installdependencies.sh", "retry sudo apt-get update", "--retry-all-errors", "for p in libicu-dev"} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q", want)
		}
	}
	if strings.Contains(FullProvisionScript("amd64", "", " "), "for p in") {
		t.Error("without the toolchain its packages are not expected")
	}
}
