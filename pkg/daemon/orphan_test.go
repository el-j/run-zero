package daemon

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/el-j/run-zero/pkg/reaper"
)

const (
	jobAPath   = "/repos/o/r/actions/jobs/1"
	plainLabel = `"self-hosted","local"`
)

func queuedAs(id int, name, labels string) string {
	return fmt.Sprintf(`{"id":%d,"run_id":101,"name":%q,"status":"queued","labels":[%s]}`, id, name, labels)
}

func runningOn(id int, runner string) string {
	return fmt.Sprintf(`{"id":%d,"run_id":101,"status":"in_progress","labels":[%s],"runner_name":%q}`, id, plainLabel, runner)
}

func (r *routingRig) setJobList(jobs ...string) { r.setJobs(`[` + strings.Join(jobs, ",") + `]`) }

// swapped is a full fleet of two whose runners were spawned for the plain jobs
// A (1) and B (2). GitHub then gave A to B's runner x, which leaves A's runner y
// idle, and the daemon was restarted. The jobs GitHub lists are up to the test.
func swapped(t *testing.T) (r *routingRig, x, y string) {
	t.Helper()
	cfg := standbyCfg("auto", 0, 2)
	cfg.RunnerBackend, cfg.AutoRouteVM, cfg.VMTriggerLabels = "auto", true, []string{"e2e"}
	r = newReaperRig(t, cfg, `[]`, 500)
	r.setJobList(queuedAs(1, "A", plainLabel), queuedAs(2, "B", plainLabel))
	r.cycle()
	if len(r.drv.spawned) != 2 {
		t.Fatalf("spawned %d runners for two jobs", len(r.drv.spawned))
	}
	for i := range r.drv.runners {
		r.drv.runners[i].Backend = r.drv.spawned[i].Backend
	}
	x, y = r.spawnedFor(2).Name, r.spawnedFor(1).Name
	r.reaper = reaper.NewReaper(r.drv, r.ghClient, reaperTimeouts(cfg))
	r.reaper.SetExecutor(noExec{})
	r.reaper.Now = r.clock
	clear(r.spawnLabels)
	r.register(x)
	return r, x, y
}

func (r *routingRig) wantFleet(t *testing.T, stopped, spawned int) {
	t.Helper()
	if len(r.drv.stopped) != stopped || len(r.drv.spawned) != spawned {
		t.Fatalf("stopped %v, spawned %d; want %d and %d", r.drv.stopped, len(r.drv.spawned), stopped, spawned)
	}
}

// B is served by y, whatever GitHub says became of A: y must be neither
// stopped to make room for B nor reaped and replaced by an identical runner.
func TestOrphanedRunnerServesTheJobWhoseRunnerWasTaken(t *testing.T) {
	b := queuedAs(2, "B", plainLabel)
	t.Run("A runs on x", func(t *testing.T) {
		r, x, _ := swapped(t)
		r.setJobList(runningOn(1, x), b)
		for range 3 {
			r.cycle()
		}
		r.wantFleet(t, 0, 2)
	})
	t.Run("A runs, its runner is not named yet", func(t *testing.T) {
		r, _, _ := swapped(t)
		r.setJobList(runningOn(1, ""), b)
		for range 3 { // x is steadily busy from the second cycle on
			r.cycle()
		}
		r.wantFleet(t, 0, 2)
	})
	t.Run("A is gone and cannot be looked up", func(t *testing.T) {
		r, x, _ := swapped(t)
		r.setJobList(runningOn(3, x), b)
		r.gh.codes[jobAPath] = http.StatusInternalServerError
		for range 3 {
			r.cycle()
		}
		r.wantFleet(t, 0, 2)
	})
	t.Run("A completed on x", func(t *testing.T) {
		r, x, _ := swapped(t)
		r.setJobList(runningOn(3, x), b)
		r.gh.routes[jobAPath] = `{"id":1,"status":"completed","runner_name":"` + x + `"}`
		for range 3 {
			r.cycle()
		}
		r.wantFleet(t, 0, 2)

		// B runs elsewhere too: nothing waits for y.
		r.setJobList(runningOn(3, x), runningOn(2, "someone-else"))
		r.cycle()
		r.wantFleet(t, 1, 2)
	})
}

// A runner that lacks a label of the waiting job, or is a container when the
// job needs a VM, is no cover: at capacity it makes room.
func TestOrphanedRunnerThatCannotServeTheJobMakesRoom(t *testing.T) {
	for name, b := range map[string]string{
		"label": queuedAs(2, "B", plainLabel+`,"gpu"`),
		"VM":    queuedAs(2, "e2e", plainLabel),
	} {
		for _, completed := range []bool{false, true} {
			r, x, _ := swapped(t)
			if completed {
				r.setJobList(runningOn(3, x), b)
				r.gh.routes[jobAPath] = `{"id":1,"status":"completed","runner_name":"` + x + `"}`
			} else {
				r.setJobList(runningOn(1, x), b)
			}
			r.cycle()
			r.cycle()
			if len(r.drv.stopped) != 1 || len(r.drv.spawned) != 3 {
				t.Errorf("%s, A completed=%v: stopped %v, spawned %d", name, completed, r.drv.stopped, len(r.drv.spawned))
			}
		}
	}
}

// One spare runner covers one job.
func TestOrphanedRunnerCoversOneJob(t *testing.T) {
	r, _, _ := swapped(t)
	r.cfg.MaxRunners = 5
	r.setJobList(runningOn(1, ""), queuedAs(2, "B", plainLabel), queuedAs(3, "C", plainLabel))
	r.cycle()
	r.cycle() // x is steadily busy: B counts on y, C needs a runner
	r.wantFleet(t, 0, 3)
}

// y stays with A while A is queued, so B needs a runner of its own.
func TestRunnerWhoseJobIsStillQueuedIsNoSpare(t *testing.T) {
	r, x, _ := swapped(t)
	r.cfg.MaxRunners = 5
	r.setJobList(queuedAs(1, "A", plainLabel), runningOn(3, x), queuedAs(2, "B", plainLabel))
	r.cycle()
	r.cycle()
	r.wantFleet(t, 0, 3)
}

// Without a runner name y may be the one running A: only a runner GitHub calls
// online and idle covers another job.
func TestOrphanedRunnerCoversOnlyWhenOnlineAndIdle(t *testing.T) {
	for _, state := range []string{"busy", "offline", "unregistered"} {
		r, x, y := swapped(t)
		r.cfg.MaxRunners = 5
		r.setJobList(runningOn(1, ""), runningOn(3, x), queuedAs(2, "B", plainLabel))
		switch state {
		case "busy":
			r.register(x, y)
		case "offline":
			r.gh.routes[runnersPath] = strings.ReplaceAll(r.gh.routes[runnersPath], "online", "offline")
		case "unregistered":
			r.gh.routes[runnersPath] = `{"runners":[]}`
		}
		r.cycle()
		if len(r.drv.stopped) != 0 || len(r.drv.spawned) != 3 {
			t.Errorf("%s: stopped %v, spawned %d, want a runner for B", state, r.drv.stopped, len(r.drv.spawned))
		}
	}
}

// Once A is over, y is only kept for a job that needs it.
func TestOrphanedRunnerOfAFinishedJobIsStoppedWhenNothingNeedsIt(t *testing.T) {
	for name, jobs := range map[string]func(x string) []string{
		"job has its runner": func(string) []string { return []string{queuedAs(2, "B", plainLabel)} },
		"job is left to GitHub": func(x string) []string {
			return []string{runningOn(2, x), queuedAs(4, "D", `"ubuntu-latest"`)}
		},
	} {
		r, x, _ := swapped(t)
		r.register()
		if name == "job is left to GitHub" { // y could serve it
			r.gh.routes[runnersPath] = strings.ReplaceAll(r.gh.routes[runnersPath], `{"name":"Linux"}`, `{"name":"Linux"},{"name":"ubuntu-latest"}`)
		}
		r.setJobList(jobs(x)...)
		r.gh.routes[jobAPath] = `{"id":1,"status":"completed","runner_name":"someone-else"}`
		r.cycle()
		r.cycle()
		if len(r.drv.stopped) != 1 || r.drv.stopped[0] != r.spawnedFor(1).ID || len(r.drv.spawned) != 2 {
			t.Errorf("%s: stopped %v, spawned %d", name, r.drv.stopped, len(r.drv.spawned))
		}
	}
}
