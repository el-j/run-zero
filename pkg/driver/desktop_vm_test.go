package driver

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/el-j/run-zero/pkg/state"
)

// commands returns the calls m recorded, one string each.
func (m *mockExecutor) commands() []string {
	var out []string
	for _, c := range m.calls {
		out = append(out, strings.Join(c, " "))
	}
	return out
}

func TestWindowsDriver_NameImageArchAndSize(t *testing.T) {
	for name, c := range map[string]struct {
		spec       RunnerSpec
		clone, set string
		arch       string
	}{
		"defaults": {RunnerSpec{ID: "w1"},
			"prlctl clone win-base --name runzero-w1", "prlctl set runzero-w1 --cpus 4 --memsize 8192", "arm64"},
		"given": {RunnerSpec{ID: "w1", Name: "runzero-job", ImageName: "other", Arch: "x64", CPUs: 1, MemoryMB: 1},
			"prlctl clone other --name runzero-job", "prlctl set runzero-job --cpus 1 --memsize 1", "amd64"},
		"both": {RunnerSpec{ID: "w1", Arch: "both"},
			"prlctl clone win-base --name runzero-w1", "prlctl set runzero-w1 --cpus 4 --memsize 8192", "arm64"},
	} {
		mock := &mockExecutor{}
		info, err := NewWindowsDriver(mock, nil, "win-base", HypervisorParallels).SpawnRunner(context.Background(), c.spec)
		if err != nil || info.TargetArch != c.arch {
			t.Errorf("%s: %+v, %v", name, info, err)
		}
		if got := mock.commands(); got[0] != c.clone || got[1] != c.set {
			t.Errorf("%s: ran %q", name, got[:2])
		}
	}
}

func TestWindowsDriver_ListsWithItsOwnHypervisor(t *testing.T) {
	for hypervisor, want := range map[string]string{HypervisorParallels: "prlctl list -a", HypervisorUTM: "utmctl list"} {
		mock := &mockExecutor{}
		if _, err := NewWindowsDriver(mock, nil, "", hypervisor).ListRunners(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := mock.commands(); !slices.Equal(got, []string{want}) {
			t.Errorf("ran %q, want %q", got, want)
		}
	}
}

func TestTartDriver_NamesTheVM(t *testing.T) {
	for want, spec := range map[string]RunnerSpec{
		"tart clone base runzero-m1":  {ID: "m1"},
		"tart clone base runzero-job": {ID: "m1", Name: "runzero-job"},
	} {
		mock := &mockExecutor{}
		d := NewTartDriver(mock, nil, "base")
		d.hostArch = "arm64"
		if _, err := d.SpawnRunner(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		if got := mock.commands()[0]; got != want {
			t.Errorf("ran %q, want %q", got, want)
		}
	}
}

func TestDesktopVMLogs_Tail50UnlessAskedOtherwise(t *testing.T) {
	for tail, want := range map[int]string{-1: "50", 0: "50", 1: "1", 7: "7"} {
		mac, win := &mockExecutor{}, &mockExecutor{}
		_, _ = NewTartDriver(mac, nil, "").RunnerLogs(context.Background(), "a", tail)
		_, _ = NewWindowsDriver(win, nil, "", HypervisorParallels).RunnerLogs(context.Background(), "a", tail)
		if got := mac.commands()[0]; !strings.Contains(got, " -n "+want+" ") {
			t.Errorf("tail %d: ran %q", tail, got)
		}
		if got := win.commands()[0]; !strings.Contains(got, " -Tail "+want+" ") {
			t.Errorf("tail %d: ran %q", tail, got)
		}
	}
}

func TestRouter_PlatformDriversListsLinuxWhenItHasADriver(t *testing.T) {
	docker, vm := NewDockerDriver(&mockExecutor{}, nil, "", ""), NewOrbStackDriver(&mockExecutor{}, nil, "")
	for want, r := range map[string]*Router{
		"docker":          NewRouter(docker, nil, "", false, nil),
		"orbstack":        NewRouter(nil, vm, "", false, nil),
		"docker,orbstack": NewRouter(docker, vm, "", false, nil),
	} {
		if got := r.PlatformDrivers()["linux"]; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if got := NewRouter(nil, nil, "", false, nil).PlatformDrivers(); len(got) != 0 {
		t.Errorf("no drivers, got %v", got)
	}
}

type failingStop struct{ dummyDriver }

func (failingStop) StopRunner(context.Context, string) error { return errors.New("no") }

func TestRouter_StopRunnerReportsTheOnlyDriversError(t *testing.T) {
	d := &failingStop{}
	for name, r := range map[string]*Router{
		"macos":   NewPlatformRouter(nil, nil, d, nil, "", false, nil),
		"windows": NewPlatformRouter(nil, nil, nil, d, "", false, nil),
	} {
		if err := r.StopRunner(context.Background(), "x"); err == nil || err.Error() != "no" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

type askedForLogs struct {
	dummyDriver
	out   string
	asked int
}

func (d *askedForLogs) RunnerLogs(context.Context, string, int) (string, error) {
	d.asked++
	if d.out == "" {
		return "", errors.New("no logs")
	}
	return d.out, nil
}

func TestRouter_RunnerLogsAsksEveryDriverOnceAfterTheRecordedOne(t *testing.T) {
	docker := &askedForLogs{dummyDriver: dummyDriver{backend: "docker"}, out: "from docker"}
	vm := &askedForLogs{dummyDriver: dummyDriver{backend: "orbstack"}}
	store := NewInstanceStore("")
	store.Register(state.RunnerInfo{ID: "r1", Name: "r1", Backend: "orbstack"})
	r := NewRouter(docker, vm, "", false, store)

	if out, err := r.RunnerLogs(context.Background(), "r1", 5); err != nil || out != "from docker" || vm.asked != 1 {
		t.Fatalf("got %q, %v; the recorded driver was asked %d times", out, err, vm.asked)
	}
	docker.out = ""
	if _, err := r.RunnerLogs(context.Background(), "r1", 5); err == nil || vm.asked != 2 || docker.asked != 2 {
		t.Fatalf("err %v; asked vm %d, docker %d times", err, vm.asked, docker.asked)
	}
}
