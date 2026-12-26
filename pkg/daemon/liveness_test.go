package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/el-j/run-zero/pkg/builder"
	"github.com/el-j/run-zero/pkg/driver"
	"github.com/el-j/run-zero/pkg/reaper"
	"github.com/el-j/run-zero/pkg/state"
)

// workerDriver scripts whether a runner's worker process runs.
type workerDriver struct {
	*namedDriver
	active, known bool
	listErr       error
}

func (d *workerDriver) ListRunners(ctx context.Context) ([]state.RunnerInfo, error) {
	if d.listErr != nil {
		return nil, d.listErr
	}
	return d.namedDriver.ListRunners(ctx)
}

func (d *workerDriver) WorkerActive(context.Context, state.RunnerInfo) (active, known bool) {
	return d.active, d.known
}

const (
	cycleEvery = 10 * time.Second
	cancelPath = "POST /repos/o/r/actions/runs/101/cancel"
	rerunPath  = "POST /repos/o/r/actions/runs/101/rerun-failed-jobs"
)

// chaosRig has one runner executing job 1 of run 101 as GitHub sees it at first.
type chaosRig struct {
	*routingRig
	host *workerDriver
	name string
}

func newChaosRig(t *testing.T) *chaosRig {
	t.Helper()
	c := &chaosRig{routingRig: newReaperRig(t, routingCfg("zero"), hostedJob, 500)}
	c.host = &workerDriver{namedDriver: c.drv, active: true, known: true}
	c.driver = c.host
	c.reaper = reaper.NewReaper(c.host, c.ghClient, reaperTimeouts(c.cfg))
	c.reaper.SetExecutor(noExec{})
	c.reaper.Now = c.clock
	c.reaper.Logf = func(f string, a ...any) { c.st.AppendLog(fmt.Sprintf(f, a...)) }
	c.cycle()
	c.name = c.drv.spawned[0].Name
	c.jobRunning()
	c.listing("online", http.StatusOK)
	c.cycle()
	return c
}

func (c *chaosRig) jobRunning() {
	c.setJobs(`[{"id":1,"run_id":101,"name":"build","status":"in_progress","labels":["ubuntu-latest"],"runner_name":"` + c.name + `"}]`)
}

// listing scripts the runner list: the runner's status, "" when it is missing.
func (c *chaosRig) listing(status string, code int) {
	body := `{"runners":[]}`
	if status != "" {
		body = `{"runners":[{"id":1,"name":"` + c.name + `","status":"` + status + `","busy":true}]}`
	}
	c.gh.mu.Lock()
	defer c.gh.mu.Unlock()
	c.gh.routes[runnersPath] = body
	c.gh.codes[runnersPath] = code
}

func (c *chaosRig) jobListing(code int) {
	c.gh.mu.Lock()
	defer c.gh.mu.Unlock()
	c.gh.codes["/repos/o/r/actions/runs?status=queued"] = code
	c.gh.codes["/repos/o/r/actions/runs?status=in_progress"] = code
}

// runJobs scripts the listing of the jobs of run 101, which its runs' listing
// does not show the failure of.
func (c *chaosRig) runJobs(code int, body string) {
	c.gh.mu.Lock()
	defer c.gh.mu.Unlock()
	c.gh.codes[jobsPath] = code
	c.gh.routes[jobsPath] = body
}

func (c *chaosRig) noProbe() { c.host.active, c.host.known = false, false }

func (c *chaosRig) run(d time.Duration, each func(i int)) {
	for i := range int(d / cycleEvery) {
		each(i)
		c.later(cycleEvery)
		c.cycle()
	}
}

func (c *chaosRig) assertUntouched(t *testing.T, name string) {
	t.Helper()
	if len(c.drv.stopped) != 0 || c.gh.hit(cancelPath) != 0 || c.gh.hit("DELETE "+runnersPath+"/1") != 0 {
		t.Fatalf("%s: a live job was killed: stopped %v, hits %v, log %v", name, c.drv.stopped, c.gh.hits, c.st.GetLogs())
	}
}

// #154: GitHub's runner list was wrong about busy runners for minutes, and
// run-zero stopped them and cancelled their runs.
func TestChaos_ARunnerExecutingAJobIsNeverStopped(t *testing.T) {
	lists := map[string]func(c *chaosRig, i int){
		"omitted": func(c *chaosRig, _ int) { c.listing("", 200) },
		"offline for 10 minutes": func(c *chaosRig, i int) {
			c.listing(map[bool]string{true: "offline", false: "online"}[i < 60], 200)
		},
		"flapping": func(c *chaosRig, i int) { c.listing([]string{"online", "offline", ""}[i/7%3], 200) },
		"failing":  func(c *chaosRig, i int) { c.listing("", []int{200, 502, 200, 500, 503}[i%5]) },
	}
	evidence := map[string]func(c *chaosRig, i int){
		"all":            func(*chaosRig, int) {},
		"job only":       func(c *chaosRig, _ int) { c.host.active, c.host.known = false, false },
		"worker only":    func(c *chaosRig, _ int) { c.jobListing(502) },
		"job list empty": func(c *chaosRig, _ int) { c.setJobs(`[]`) },
		"alternating": func(c *chaosRig, i int) {
			c.host.active, c.host.known = i%2 == 0, i%2 == 0
			c.jobListing([]int{502, 200}[i%2])
		},
		"job list empty, no probe": func(c *chaosRig, _ int) { c.setJobs(`[]`); c.noProbe() },
		"run's jobs fail":          func(c *chaosRig, _ int) { c.runJobs(502, ""); c.noProbe() },
		"run's jobs time out":      func(c *chaosRig, _ int) { c.runJobs(dropped, ""); c.noProbe() },
		"run's jobs truncated":     func(c *chaosRig, _ int) { c.runJobs(200, `{"total_count":2,"jobs":[]}`); c.noProbe() },
		"run's jobs flapping": func(c *chaosRig, i int) {
			c.runJobs([]int{502, 200, dropped}[i/5%3], `{"total_count":1,"jobs":[]}`)
			c.noProbe()
		},
		"neither can say": func(c *chaosRig, _ int) { c.host.active, c.host.known = false, false; c.jobListing(502) },
	}
	for list, breakList := range lists {
		for proof, weaken := range evidence {
			c := newChaosRig(t)
			c.run(15*time.Minute, func(i int) { breakList(c, i); weaken(c, i) })
			c.assertUntouched(t, list+"/"+proof)

			// The job ends: the runner is cleaned up and nothing is cancelled.
			c.host.active, c.host.known = false, true
			c.jobListing(200)
			c.runJobs(200, "")
			c.setJobs(`[]`)
			c.gh.routes["/repos/o/r/actions/jobs/1"] = `{"id":1,"status":"completed","runner_name":"` + c.name + `"}`
			c.listing("", 200)
			c.run(cycleEvery, func(int) {})
			if len(c.drv.stopped) != 1 || c.gh.hit(cancelPath) != 0 {
				t.Fatalf("%s/%s: after the job stopped=%v cancels=%d", list, proof, c.drv.stopped, c.gh.hit(cancelPath))
			}
		}
	}
}

// The host's own listing fails or is incomplete while GitHub calls the runner
// dead: nothing shows that it is.
func TestChaos_HostListingFailsToo(t *testing.T) {
	c := newChaosRig(t)
	c.listing("", 200)
	c.host.listErr = errors.New("docker hangs")
	c.run(15*time.Minute, func(int) {})
	c.assertUntouched(t, "host listing")
	c.host.listErr = nil
	c.run(time.Minute, func(int) {})
	c.assertUntouched(t, "host listing back")
}

func TestChaos_ADeadRunnersRunIsCancelledAndRerun(t *testing.T) {
	c := newChaosRig(t)
	c.drv.runners = nil // killed
	c.listing("offline", 200)
	c.run(3*time.Minute, func(int) {})
	if c.gh.hit(cancelPath) != 1 {
		t.Fatalf("cancelled %d times", c.gh.hit(cancelPath))
	}
	c.setJobs(`[]`)
	c.gh.routes["/repos/o/r/actions/runs/101"] = `{"id":101,"status":"completed","conclusion":"cancelled"}`
	c.run(time.Minute, func(int) {})
	if c.gh.hit(rerunPath) != 1 {
		t.Fatalf("re-run %d times", c.gh.hit(rerunPath))
	}
}

// A container that lives on without its worker is a dead runner too.
func TestChaos_AZombieIsReapedAndItsRunRecovered(t *testing.T) {
	c := newChaosRig(t)
	c.host.active = false
	c.listing("offline", 200)
	c.run(10*time.Minute, func(int) {})
	if len(c.drv.stopped) == 0 || c.gh.hit(cancelPath) != 1 {
		t.Fatalf("stopped %v, cancelled %d times", c.drv.stopped, c.gh.hit(cancelPath))
	}
}

func TestChaos_ARunnerThatNeverRegistersIsReaped(t *testing.T) {
	r := newReaperRig(t, routingCfg("zero"), hostedJob, 500)
	r.gh.routes[runnersPath] = `{"runners":[]}`
	for range 22 { // missing from the second cycle on, for over 180 s
		r.cycle()
		r.later(cycleEvery)
	}
	if len(r.drv.stopped) != 1 {
		t.Fatalf("stopped %v", r.drv.stopped)
	}
}

// A runner known by its run only may be on another job when that run is over.
func TestRunOnlyRunnerIsKeptWhileItWorks(t *testing.T) {
	c := newChaosRig(t)
	c.drv.runners[0].JobID = nil
	c.setJobs(`[]`)
	c.gh.routes["/repos/o/r/actions/runs/101"] = `{"id":101,"status":"completed","conclusion":"success"}`
	c.run(time.Minute, func(int) {})
	c.assertUntouched(t, "run only")
	c.noProbe()
	c.run(time.Minute, func(int) {})
	c.assertUntouched(t, "run only, no probe")
	c.host.known = true
	c.run(cycleEvery, func(int) {})
	if len(c.drv.stopped) != 1 {
		t.Fatal("finished runner kept")
	}
}

type renamingDriver struct{ *namedDriver }

func (d renamingDriver) SpawnRunner(ctx context.Context, spec driver.RunnerSpec) (*state.RunnerInfo, error) {
	info, err := d.namedDriver.SpawnRunner(ctx, spec)
	info.Name = "runzero-real-name"
	return info, err
}

func TestSpawnLogNamesTheRealMachine(t *testing.T) {
	r := newReaperRig(t, routingCfg("zero"), hostedJob, 500)
	r.driver = renamingDriver{r.drv}
	r.cycle()
	if !hasLog(r.st, "runner 'runzero-real-name' for o/r") {
		t.Fatal("the log names a machine that does not exist")
	}
}

// Image builds of the startup check wait while this says yes.
func TestMayBeBusy(t *testing.T) {
	r := newReaperRig(t, standbyCfg("zero", 1, 1), `[]`, 500)
	if !r.MayBeBusy() {
		t.Error("nothing is known before the first cycle")
	}
	r.cycle()
	r.register()
	r.cycle()
	if r.MayBeBusy() {
		t.Error("only an idle standby runner")
	}
	r.register(r.drv.spawned[0].Name)
	r.cycle()
	if !r.MayBeBusy() {
		t.Error("it has a job")
	}
}

func TestDaemon_StartupBuildsWaitForTheFleet(t *testing.T) {
	dir := t.TempDir() // a docker without any image
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	d := NewDaemon(baseCfg("o/r"), "test", "", "")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := d.buildMgr.ReconcileOnStartup(ctx, d.inspector, "arm64")
		done <- err
	}()
	for !hasLog(d.state, "Waiting for the running jobs") {
		select {
		case err := <-done:
			t.Fatalf("did not wait until it is known whether a job runs: %v", err)
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || d.buildMgr.GetActiveBuild() != nil {
		t.Fatalf("built anyway: %v", err)
	}
}

// Only runners of this host are missed when they are not here, also when they
// died before a cycle ever listed them.
func TestChaos_OnlyRunsOfOurOwnRunnersAreCancelled(t *testing.T) {
	for _, ours := range []bool{true, false} {
		r := newReaperRig(t, routingCfg("zero"), hostedJob, 500)
		r.gh.routes[runnersPath] = `{"runners":[]}`
		name := "runzero-of-another-host"
		if ours {
			r.cycle()
			name = r.drv.spawned[0].Name
			r.drv.runners = nil
		}
		r.setJobs(`[{"id":1,"run_id":101,"name":"build","status":"in_progress","labels":["ubuntu-latest"],"runner_name":"` + name + `"}]`)
		for range 90 { // 15 minutes
			r.cycle()
			r.later(cycleEvery)
		}
		if got := r.gh.hit(cancelPath) == 1; got != ours {
			t.Errorf("ours %v: cancelled %v", ours, got)
		}
	}
}

// A daemon that runs natively builds golden VMs itself.
func TestDaemon_StopLeavesNoStagingVM(t *testing.T) {
	dir := t.TempDir()
	vm := filepath.Join(dir, "vm")
	for name, script := range map[string]string{
		"orbctl": `case "$1" in
create) touch ` + vm + ` ;;
delete) rm ` + vm + ` ;;
list) if [ -e ` + vm + ` ]; then echo '[{"id":"1","name":"runzero-vm-base-arm64-building","state":"running"}]'; else echo '[]'; fi ;;
esac`,
		"orb": "exec sleep 60",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	d := NewDaemon(baseCfg("o/r"), "test", "", "")
	if _, err := d.buildMgr.TriggerBuild(context.Background(), builder.ImageBuildRequest{Target: "vm", Arch: "arm64"}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(vm); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no build")
		}
	}
	if err := d.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(vm); err == nil {
		t.Error("the staging VM outlives the daemon")
	}
	if _, err := d.buildMgr.TriggerBuild(context.Background(), builder.ImageBuildRequest{Target: "vm", Arch: "arm64"}); !errors.Is(err, builder.ErrShuttingDown) {
		t.Errorf("started another one: %v", err)
	}
}

// GitHub said itself that this runner's job is over, so nothing needs a look.
func TestRunnerWhoseJobIsOverIsStoppedWithoutALook(t *testing.T) {
	c := newChaosRig(t)
	c.noProbe()
	c.setJobs(`[]`)
	c.gh.routes["/repos/o/r/actions/jobs/1"] = `{"id":1,"run_id":101,"status":"completed","conclusion":"success","runner_name":"` + c.name + `"}`
	c.run(time.Minute, func(int) {})
	if len(c.drv.stopped) != 1 {
		t.Fatalf("stopped %v", c.drv.stopped)
	}
}

// One run whose jobs GitHub fails to list must not keep the others waiting.
func TestJobsOfOtherRunsAreServedWhenOneRunCannotBeListed(t *testing.T) {
	r := newReaperRig(t, routingCfg("zero"), hostedJob, 500)
	r.gh.routes["/repos/o/r/actions/runs?status=queued"] = `{"workflow_runs":[{"id":102,"status":"queued"},{"id":101,"status":"queued"}]}`
	r.gh.codes["/repos/o/r/actions/runs/102/jobs"] = http.StatusBadGateway
	r.cycle()
	if len(r.drv.spawned) != 1 {
		t.Fatalf("spawned %d", len(r.drv.spawned))
	}
}

// When GitHub fails to list the job a runner may have, one look without a worker
// process is not enough to stop it.
func TestRunnerWhoseJobsCannotBeListedNeedsMoreThanOneLook(t *testing.T) {
	c := newChaosRig(t)
	c.host.active = false
	c.runJobs(http.StatusBadGateway, `{}`)
	c.run(4*time.Minute, func(int) { c.listing("", http.StatusOK) })
	c.assertUntouched(t, "jobs of the run not listed")
	c.run(2*time.Minute, func(int) {})
	if len(c.drv.stopped) != 1 {
		t.Fatalf("dead runner kept: %v", c.drv.stopped)
	}
}
