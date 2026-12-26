package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/el-j/run-zero/pkg/state"
)

const (
	topBusy = "PID   COMMAND\n10    /bin/bash ./start.sh\n11    /home/runner/actions-runner/bin/Runner.Listener run\n12    /home/runner/actions-runner/bin/Runner.Worker spawnclient 149 152\n"
	topIdle = "PID   COMMAND\n10    /bin/bash ./start.sh\n11    /home/runner/actions-runner/bin/Runner.Listener run\n"
)

func TestDockerDriver_WorkerActive(t *testing.T) {
	for name, c := range map[string]struct {
		out           string
		err           error
		active, known bool
	}{
		"job running":  {topBusy, nil, true, true},
		"idle":         {topIdle, nil, false, true},
		"no processes": {"PID   COMMAND\n", nil, false, false},
		"empty":        {"", nil, false, false},
		"docker fails": {topBusy, errors.New("daemon busy"), false, false},
	} {
		ex := &recordingExec{replies: []reply{{"docker top runzero-x -eo pid,args", c.out, c.err}}}
		active, known := NewDockerDriver(ex, nil, "", "").WorkerActive(context.Background(), state.RunnerInfo{ID: "x", Name: "runzero-x"})
		if active != c.active || known != c.known {
			t.Errorf("%s: active=%v known=%v (calls %v)", name, active, known, ex.calls)
		}
	}
}

// Every VM driver looks for the worker with a script that prints its verdict,
// so that a failing exec is never mistaken for "no worker".
func TestVMDrivers_WorkerActive(t *testing.T) {
	const vm = "runzero-x"
	for name, c := range map[string]struct {
		prober func(CmdExecutor) WorkerProber
		prefix string
		list   []reply
	}{
		"orbstack": {func(e CmdExecutor) WorkerProber { return NewOrbStackDriver(e, nil, "") }, "orb -m runzero-x -u runner bash -c",
			[]reply{{"orbctl list", "runzero-x running ubuntu\n", nil}}},
		"multipass": {func(e CmdExecutor) WorkerProber { return NewMultipassDriver(e, nil, "") }, "multipass exec runzero-x -- bash -c", nil},
		"tart":      {func(e CmdExecutor) WorkerProber { return NewTartDriver(e, nil, "") }, "tart exec runzero-x bash -c", nil},
		"wsl own":   {func(e CmdExecutor) WorkerProber { return NewWSLDriver(e, nil, "", "base.tar", "") }, "wsl.exe -d runzero-x -u runner -- bash -c", nil},
		"wsl":       {func(e CmdExecutor) WorkerProber { return NewWSLDriver(e, nil, "Ubuntu", "", "") }, "wsl.exe -d Ubuntu -u runner -- bash -c", nil},
		"parallels": {func(e CmdExecutor) WorkerProber { return NewWindowsDriver(e, nil, "", HypervisorParallels) }, "prlctl exec runzero-x powershell", nil},
	} {
		for out, want := range map[string][2]bool{
			"worker=0\n": {true, true}, "worker=1\r\n": {false, true}, "worker=127\n": {false, false}, "": {false, false},
		} {
			ex := &recordingExec{replies: append([]reply{{c.prefix, out, nil}}, c.list...)}
			active, known := c.prober(ex).WorkerActive(context.Background(), state.RunnerInfo{Name: vm})
			if [2]bool{active, known} != want {
				t.Errorf("%s: %q gives active=%v known=%v, want %v (%v)", name, out, active, known, want, ex.calls)
			}
		}
		ex := &recordingExec{replies: append([]reply{{c.prefix, "worker=1", errors.New("exec failed")}}, c.list...)}
		if active, known := c.prober(ex).WorkerActive(context.Background(), state.RunnerInfo{Name: vm}); active || known {
			t.Errorf("%s: a failed exec says nothing, got active=%v known=%v", name, active, known)
		}
	}
	if _, known := NewWindowsDriver(&recordingExec{}, nil, "", HypervisorUTM).WorkerActive(context.Background(), state.RunnerInfo{Name: vm}); known {
		t.Error("UTM cannot run commands in the guest")
	}
}

// `orb -m` boots a stopped machine: asking a VM that has just finished its job
// would bring it back to life.
func TestOrbStack_WorkerActiveNeverBootsAVM(t *testing.T) {
	for name, c := range map[string]struct {
		list  reply
		known bool
	}{
		"stopped":  {reply{"orbctl list", "runzero-x stopped ubuntu\n", nil}, true},
		"gone":     {reply{"orbctl list", "runzero-y running ubuntu\n", nil}, false},
		"unlisted": {reply{"orbctl list", "", errors.New("orbstack is busy")}, false},
	} {
		ex := &recordingExec{replies: []reply{c.list, {"orb -m", "worker=0", nil}}}
		active, known := NewOrbStackDriver(ex, nil, "").WorkerActive(context.Background(), state.RunnerInfo{Name: "runzero-x"})
		if active || known != c.known || strings.Contains(strings.Join(ex.calls, "\n"), "orb -m") {
			t.Errorf("%s: active=%v known=%v, calls %v", name, active, known, ex.calls)
		}
	}
}

// Runners share one WSL distro: another one's worker is not this one's.
func TestWSLSharedDistro_WorkerProbeIsPerRunner(t *testing.T) {
	ex := &recordingExec{}
	NewWSLDriver(ex, nil, "Ubuntu", "", "").WorkerActive(context.Background(), state.RunnerInfo{Name: "runzero-x"})
	if len(ex.calls) != 1 || !strings.Contains(ex.calls[0], "/home/runner/runzero-x/actions-runner/bin/[R]unner[.]Worker") {
		t.Fatalf("calls %v", ex.calls)
	}
}

func TestWorkerProbeScript_FindsARealProcess(t *testing.T) {
	if _, err := exec.LookPath("pgrep"); err != nil {
		t.Skip("no pgrep")
	}
	dir := t.TempDir() // keeps other runners' workers on this machine out of the pattern
	probe := func() string {
		out, err := exec.Command("bash", "-c", workerProbeScript(dir+"/")).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := probe(); got != "worker=1" {
		t.Fatalf("no worker: %q (the probe must not find itself)", got)
	}
	worker := exec.Command("bash", "-c", "read -r _", dir+"/Runner.Worker", "spawnclient")
	stdin, err := worker.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close(); _ = worker.Wait() }()
	if got := probe(); got != "worker=0" {
		t.Fatalf("worker running: %q", got)
	}
}

type probingDriver struct {
	dummyDriver
	active, known bool
}

func (p *probingDriver) WorkerActive(context.Context, state.RunnerInfo) (bool, bool) {
	return p.active, p.known
}

func TestRouter_WorkerActiveAsksTheRunnersBackend(t *testing.T) {
	r := NewPlatformRouter(&probingDriver{active: true, known: true}, &probingDriver{known: true}, &dummyDriver{}, &probingDriver{active: true, known: true}, "auto", false, nil)
	for backend, want := range map[string][2]bool{
		"docker": {true, true}, "orbstack": {false, true}, "tart": {false, false}, "": {false, false},
		HypervisorParallels: {true, true}, HypervisorUTM: {true, true},
	} {
		active, known := r.WorkerActive(context.Background(), state.RunnerInfo{Backend: backend})
		if [2]bool{active, known} != want {
			t.Errorf("%q: active=%v known=%v, want %v", backend, active, known, want)
		}
	}
}

func TestLocate(t *testing.T) {
	const dockerName, vmName = "runzero-j1-r2-arm64-o__r-abc", "runzero-j1-r2-arm64-o-r-abc"
	lists := func(name, st string) *dummyDriver {
		return &dummyDriver{listFunc: func() ([]state.RunnerInfo, error) { return []state.RunnerInfo{{Name: name, State: st}}, nil }}
	}
	fails := &dummyDriver{listFunc: func() ([]state.RunnerInfo, error) { return nil, errors.New("timeout") }}
	absent := &dummyDriver{listFunc: func() ([]state.RunnerInfo, error) { return nil, fmt.Errorf("list: %w", exec.ErrNotFound) }}
	for name, c := range map[string]struct {
		d              RunnerDriver
		runner         state.RunnerInfo
		present, known bool
	}{
		"running":                          {lists(dockerName, "running"), state.RunnerInfo{Name: dockerName}, true, true},
		"exited":                           {lists(dockerName, "exited"), state.RunnerInfo{Name: dockerName}, false, true},
		"gone":                             {lists("other", "running"), state.RunnerInfo{Name: dockerName}, false, true},
		"list failed":                      {fails, state.RunnerInfo{Name: dockerName}, false, false},
		"router: docker holds it":          {NewRouter(lists(dockerName, "running"), fails, "", true, nil), state.RunnerInfo{Name: dockerName, Backend: "docker"}, true, true},
		"router: docker failed":            {NewRouter(fails, lists("x", "running"), "", true, nil), state.RunnerInfo{Name: dockerName, Backend: "docker"}, false, false},
		"router: other backend failed":     {NewRouter(lists("x", "running"), fails, "", true, nil), state.RunnerInfo{Name: dockerName, Backend: "docker"}, false, true},
		"router: own CLI missing":          {NewRouter(absent, nil, "", true, nil), state.RunnerInfo{Name: dockerName, Backend: "docker"}, false, false},
		"router: unknown, not a VM name":   {NewRouter(lists("x", "running"), fails, "", true, nil), state.RunnerInfo{Name: dockerName}, false, true},
		"router: unknown, may be a VM":     {NewRouter(lists("x", "running"), fails, "", true, nil), state.RunnerInfo{Name: vmName}, false, false},
		"router: unknown, engine absent":   {NewRouter(lists("x", "running"), absent, "", true, nil), state.RunnerInfo{Name: vmName}, false, true},
		"router: unknown, found in the VM": {NewRouter(fails, lists(vmName, "running"), "", true, nil), state.RunnerInfo{Name: vmName}, true, true},
		"router: own engine not set up":    {NewRouter(lists("x", "running"), nil, "", true, nil), state.RunnerInfo{Name: vmName, Backend: "orbstack"}, false, false},
		"router: unknown backend":          {NewRouter(lists("x", "running"), nil, "", true, nil), state.RunnerInfo{Name: vmName, Backend: "podman"}, false, false},
		"router: no docker":                {NewRouter(nil, lists("x", "running"), "", true, nil), state.RunnerInfo{Name: dockerName}, false, true},
	} {
		if present, known := Locate(context.Background(), c.d, c.runner); present != c.present || known != c.known {
			t.Errorf("%s: present=%v known=%v, want %v %v", name, present, known, c.present, c.known)
		}
	}
}

func TestBridgeDriver_Liveness(t *testing.T) {
	code, body := 200, `{"active":true,"known":true}`
	var asked state.RunnerInfo
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/drivers/orbstack/worker" {
			_ = json.NewDecoder(r.Body).Decode(&asked)
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	b := NewBridgeDriver(srv.URL, "orbstack", "", srv.Client())
	runner := state.RunnerInfo{ID: "x", Name: "runzero-x"}
	if active, known := b.WorkerActive(context.Background(), runner); !active || !known || asked.Name != "runzero-x" {
		t.Errorf("active=%v known=%v asked=%+v", active, known, asked)
	}
	// A bridge from before this endpoint existed answers 404.
	code, body = 404, `{"error":"Endpoint not found"}`
	if active, known := b.WorkerActive(context.Background(), runner); active || known {
		t.Error("an old bridge knows nothing")
	}
	code, body = 200, `garbage`
	if active, known := b.WorkerActive(context.Background(), runner); active || known {
		t.Error("garbage says nothing")
	}
	// A listing that failed on the host is not an empty fleet: its VMs would look dead.
	for _, c := range []struct {
		code int
		body string
	}{{500, `{"error":"orbctl list failed"}`}, {401, `{"error":"Unauthorized"}`}, {200, `{"error":"half"}`}, {500, `{}`}} {
		code, body = c.code, c.body
		if _, err := b.ListRunners(context.Background()); err == nil {
			t.Errorf("%d %s: no error", c.code, c.body)
		}
	}
	srv.Close()
	if _, known := b.WorkerActive(context.Background(), runner); known {
		t.Error("an unreachable bridge knows nothing")
	}
	if _, known := NewBridgeDriver("http://[::1", "orbstack", "", nil).WorkerActive(context.Background(), runner); known {
		t.Error("a bad URL knows nothing")
	}
}

// Logs and job matching use the name the VM really has, not the requested one.
func TestBridgeDriver_SpawnReturnsTheMachineName(t *testing.T) {
	name := `"runzero-real"`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"runner_id":"vm-1","name":%s}`, name)
	}))
	defer srv.Close()
	b := NewBridgeDriver(srv.URL, "orbstack", "", srv.Client())
	info, err := b.SpawnRunner(context.Background(), RunnerSpec{Name: "runzero-j1-r2-arm64-el-j__herbful-abc"})
	if err != nil || info.Name != "runzero-real" {
		t.Fatalf("%+v %v", info, err)
	}
	name = `""` // an older bridge does not say
	info, err = b.SpawnRunner(context.Background(), RunnerSpec{Name: "runzero-j1-r2-arm64-el-j__herbful-abc"})
	if err != nil || info.Name != "runzero-j1-r2-arm64-el-j-herbful-abc" {
		t.Fatalf("%+v %v", info, err)
	}
}

// Stopping a finished runner cleans up its run's helper containers by name. A
// sibling that cannot be inspected may be a live runner of the same run.
func TestDockerDriver_StopRunnerSparesSiblingsItCannotInspect(t *testing.T) {
	ex := &recordingExec{replies: []reply{
		{"docker ps -aq --filter label=runzero.id=", "", nil},
		{"docker ps -aq --filter name=77", "sib1\n", nil},
		{"docker inspect sib1", "", errors.New("daemon busy")},
		{"docker rm -f runzero-j1-r77-arm64-o__r-a", "removed", nil},
	}}
	if err := NewDockerDriver(ex, nil, "", "").StopRunner(context.Background(), "runzero-j1-r77-arm64-o__r-a"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ex.calls, "\n"); !strings.Contains(got, "docker inspect sib1") || strings.Contains(got, "stop -t 3 sib1") || strings.Contains(got, "rm -f sib1") {
		t.Fatalf("calls:\n%s", got)
	}
}
