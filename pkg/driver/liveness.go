package driver

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/el-j/run-zero/pkg/state"
)

// WorkerProber is implemented by drivers that can look inside a runner. The
// Actions runner has a Runner.Worker process exactly while it executes a job,
// so this is evidence that does not depend on GitHub at all.
type WorkerProber interface {
	// WorkerActive reports whether runner is executing a job. known is false
	// when that could not be found out, which says nothing either way.
	WorkerActive(ctx context.Context, runner state.RunnerInfo) (active, known bool)
}

// runnerLocator is implemented by drivers that hold runners in several places.
type runnerLocator interface {
	RunnerPresent(ctx context.Context, runner state.RunnerInfo) (present, known bool)
}

// Locate reports whether runner still exists, unfinished, on this host. known is
// false when a place that may hold it could not be asked: a failed listing is
// not an empty one.
func Locate(ctx context.Context, d RunnerDriver, runner state.RunnerInfo) (present, known bool) {
	if l, ok := d.(runnerLocator); ok {
		return l.RunnerPresent(ctx, runner)
	}
	present, err := holds(ctx, d, runner.Name)
	return present, err == nil
}

// holds reports whether d lists an unfinished runner called name.
func holds(ctx context.Context, d RunnerDriver, name string) (bool, error) {
	listed, err := d.ListRunners(ctx)
	return slices.ContainsFunc(listed, func(r state.RunnerInfo) bool { return r.Name == name && !IsFinished(r) }), err
}

// RunnerPresent asks the backend runner is recorded on, or, when that is not
// recorded, every one that may hold a runner of its name.
func (r *Router) RunnerPresent(ctx context.Context, runner state.RunnerInfo) (present, known bool) {
	owner := r.driverFor(runner.Backend)
	drivers := []RunnerDriver{owner}
	switch {
	case owner != nil:
	case runner.Backend != "":
		return false, false // that backend is not set up here (any more)
	case orbstackMachineName(runner.Name) != runner.Name:
		drivers = []RunnerDriver{r.dockerDriver} // no VM can have this name
	default:
		drivers = []RunnerDriver{r.dockerDriver, r.vmDriver, r.macosDriver, r.windowsDriver}
	}
	known = true
	for _, d := range drivers {
		if d == nil {
			continue
		}
		present, err := holds(ctx, d, runner.Name)
		if present {
			return true, true
		}
		// An engine that is not installed holds nothing, unless it did before.
		if err != nil && (owner != nil || !errors.Is(err, exec.ErrNotFound)) {
			known = false
		}
	}
	return false, known
}

// WorkerActive asks the driver runner is recorded on.
func (r *Router) WorkerActive(ctx context.Context, runner state.RunnerInfo) (active, known bool) {
	if p, ok := r.driverFor(runner.Backend).(WorkerProber); ok {
		return p.WorkerActive(ctx, runner)
	}
	return false, false
}

// WorkerActive reads the container's process list from the host.
func (d *DockerDriver) WorkerActive(ctx context.Context, runner state.RunnerInfo) (active, known bool) {
	out, err := d.executor.Run(ctx, "docker", "top", runner.Name, "-eo", "pid,args")
	if err != nil {
		return false, false
	}
	processes := strings.Split(strings.TrimSpace(string(out)), "\n")[1:] // below the header
	return strings.Contains(string(out), "Runner.Worker"), len(processes) > 0
}

// workerProbeScript prints worker=0 when a worker started from dir ("" means
// anywhere) runs, and worker=1 when none does. The brackets keep the pattern
// from matching the shell that runs it.
func workerProbeScript(dir string) string {
	return fmt.Sprintf(`pgrep -f %s >/dev/null 2>&1; echo "worker=$?"`, shellQuote(dir+"[R]unner[.]Worker"))
}

// probeGuest runs a worker probe script with the given command and reads its verdict.
func probeGuest(ctx context.Context, executor CmdExecutor, name string, args ...string) (active, known bool) {
	out, err := executor.Run(ctx, name, args...)
	verdict := wslText(out)
	active = verdict == "worker=0"
	if err != nil || (!active && verdict != "worker=1") {
		return false, false
	}
	return active, true
}

// WorkerActive looks for the worker in the VM. A VM that does not run is not
// entered, because that would boot it.
func (o *OrbStackDriver) WorkerActive(ctx context.Context, runner state.RunnerInfo) (active, known bool) {
	out, err := o.executor.Run(ctx, "orbctl", "list")
	if err != nil {
		return false, false
	}
	for _, vm := range parseOrbctlList(string(out)) {
		switch {
		case vm.Name != runner.Name:
		case vm.State != "running":
			return false, true
		default:
			return probeGuest(ctx, o.executor, "orb", "-m", runner.Name, "-u", "runner", "bash", "-c", workerProbeScript(""))
		}
	}
	return false, false
}

// WorkerActive looks for the worker in the VM.
func (m *MultipassDriver) WorkerActive(ctx context.Context, runner state.RunnerInfo) (active, known bool) {
	return probeGuest(ctx, m.executor, "multipass", "exec", runner.Name, "--", "bash", "-c", workerProbeScript(""))
}

// WorkerActive looks for the worker in the VM.
func (t *TartDriver) WorkerActive(ctx context.Context, runner state.RunnerInfo) (active, known bool) {
	return probeGuest(ctx, t.executor, "tart", "exec", runner.Name, "bash", "-c", workerProbeScript(""))
}

// WorkerActive looks for the runner's own worker, also in a shared distro.
func (w *WSLDriver) WorkerActive(ctx context.Context, runner state.RunnerInfo) (active, known bool) {
	return probeGuest(ctx, w.executor, "wsl.exe", "-d", w.distro(runner.Name), "-u", "runner", "--",
		"bash", "-c", workerProbeScript(w.home(runner.Name)+"/actions-runner/bin/"))
}

// WorkerActive looks for the worker in a Parallels VM; UTM cannot run commands
// in its guests.
func (w *WindowsDriver) WorkerActive(ctx context.Context, runner state.RunnerInfo) (active, known bool) {
	if w.hypervisor != HypervisorParallels {
		return false, false
	}
	return probeGuest(ctx, w.executor, "prlctl", "exec", runner.Name, "powershell", "-NoProfile", "-Command",
		"if (Get-Process Runner.Worker -ErrorAction SilentlyContinue) { 'worker=0' } else { 'worker=1' }")
}
