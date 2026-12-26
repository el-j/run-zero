package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/el-j/run-zero/pkg/config"
	"github.com/el-j/run-zero/pkg/driver"
	"github.com/el-j/run-zero/pkg/reaper"
	"github.com/el-j/run-zero/pkg/state"
)

const (
	jobsPath    = "/repos/o/r/actions/runs/101/jobs"
	runnersPath = "/repos/o/r/actions/runners"
)

type noExec struct{}

func (noExec) Run(context.Context, string, ...string) ([]byte, error) { return nil, nil }
func (noExec) LookPath(file string) (string, error)                   { return file, nil }

// newReaperRig is a routing rig whose reaper sees the registrations set by register.
func newReaperRig(t *testing.T, cfg *config.Config, jobs string, remaining int) *routingRig {
	t.Helper()
	cfg.IdleTTL = 300
	r := newRoutingRig(t, cfg, jobs, remaining)
	r.reaper = reaper.NewReaper(r.drv, r.ghClient, reaperTimeouts(cfg))
	r.reaper.SetExecutor(noExec{})
	r.reaper.Now = r.clock
	return r
}

// register makes GitHub report every local runner online with the labels it was
// spawned with, busy when named in busy.
func (r *routingRig) register(busy ...string) {
	type label struct {
		Name string `json:"name"`
	}
	type reg struct {
		ID     int     `json:"id"`
		Name   string  `json:"name"`
		Status string  `json:"status"`
		Busy   bool    `json:"busy"`
		Labels []label `json:"labels"`
	}
	regs := []reg{}
	for i, runner := range r.drv.runners {
		labels := []label{{"self-hosted"}, {"Linux"}, {"X64"}}
		for _, spec := range r.drv.spawned {
			if spec.Name == runner.Name {
				for _, l := range spec.RegistrationLabels() {
					labels = append(labels, label{l})
				}
			}
		}
		regs = append(regs, reg{i + 1, runner.Name, "online", slices.Contains(busy, runner.Name), labels})
	}
	body, _ := json.Marshal(map[string]any{"runners": regs})
	r.gh.mu.Lock()
	defer r.gh.mu.Unlock()
	r.gh.routes[runnersPath] = string(body)
}

func (r *routingRig) setJobs(jobs string) {
	r.gh.mu.Lock()
	defer r.gh.mu.Unlock()
	r.gh.routes[jobsPath] = `{"jobs":` + jobs + `}`
}

func (r *routingRig) later(d time.Duration) {
	r.now = r.now.Add(d)
	if b := r.st.GetSnapshot().ActionsBilling; b != nil {
		r.setMinutes(b.MinutesRemaining)
	}
}

func (r *routingRig) spawnedFor(jobID int64) *driver.RunnerSpec {
	for i := range r.drv.spawned {
		if s := &r.drv.spawned[i]; s.JobID != nil && *s.JobID == jobID {
			return s
		}
	}
	return nil
}

func standbyCfg(mode string, minRunners, maxRunners int) *config.Config {
	cfg := routingCfg(mode)
	cfg.MinRunners, cfg.MaxRunners = minRunners, maxRunners
	return cfg
}

// lostRace is a rig whose only runner was spawned for job 1, which GitHub then
// ran on its own pool.
func lostRace(t *testing.T) (*routingRig, string) {
	r := newReaperRig(t, routingCfg("zero"), hostedJob, 500)
	r.cycle()
	r.setJobs(`[{"id":1,"run_id":101,"status":"in_progress","labels":["ubuntu-latest"],"runner_name":"GitHub Actions 7"}]`)
	return r, r.drv.spawned[0].Name
}

func TestIdleHostedRunnerReapedAfterIdleTTL(t *testing.T) {
	r, _ := lostRace(t)
	r.later(time.Hour) // a slow boot does not count as idle time
	r.register()
	r.cycle()
	snap := r.st.GetSnapshot()
	if len(snap.Runners) != 1 || !snap.Runners[0].Idle || snap.Runners[0].JobID != nil || snap.Runners[0].RunURL != nil || snap.BusyRunners != 0 {
		t.Fatalf("a runner that lost its job must show as idle: %+v busy=%d", snap.Runners, snap.BusyRunners)
	}
	r.later(300 * time.Second)
	r.cycle()
	if len(r.drv.stopped) != 0 {
		t.Fatal("reaped before IDLE_TTL was over")
	}
	r.later(time.Second)
	r.cycle()
	if len(r.drv.stopped) != 1 || len(r.drv.spawned) != 1 {
		t.Fatalf("stopped %v, spawned %d", r.drv.stopped, len(r.drv.spawned))
	}
}

func TestBusyRunnerSurvivesIdleTTL(t *testing.T) {
	// Busy with a job outside the listed ones: only GitHub's Busy flag tells.
	r, name := lostRace(t)
	r.register(name)
	for range 3 {
		r.cycle()
		r.later(301 * time.Second)
	}
	if len(r.drv.stopped) != 0 || r.st.GetSnapshot().Runners[0].Idle {
		t.Fatalf("busy runner stopped or shown idle: %v", r.drv.stopped)
	}

	// It takes a job between the listing and the stop: GitHub refuses to
	// deregister it, so it is not stopped.
	r, _ = lostRace(t)
	r.register()
	r.gh.codes[runnersPath+"/1"] = http.StatusUnprocessableEntity
	r.cycle()
	r.later(301 * time.Second)
	r.cycle()
	if len(r.drv.stopped) != 0 {
		t.Fatal("stopped a runner GitHub says is executing a job")
	}
}

// The job a runner was spawned for is over, but ran elsewhere: the runner may
// be executing another job by now.
func TestRunnerWhoseJobRanElsewhereIsStoppedOnlyWhenIdle(t *testing.T) {
	for _, busy := range []bool{true, false} {
		r, name := lostRace(t)
		if busy {
			r.register(name)
		} else {
			r.register()
		}
		r.cycle()
		r.setJobs(`[]`)
		r.gh.routes["/repos/o/r/actions/jobs/1"] = `{"id":1,"status":"completed","runner_name":"GitHub Actions 7"}`
		r.cycle()
		if stopped := len(r.drv.stopped) == 1; stopped == busy {
			t.Errorf("busy=%v: stopped=%v", busy, stopped)
		}
	}
	// The runner that ran the job is stopped without asking.
	r, name := lostRace(t)
	r.setJobs(`[]`)
	r.gh.routes["/repos/o/r/actions/jobs/1"] = `{"id":1,"status":"completed","runner_name":"` + name + `"}`
	r.cycle()
	if len(r.drv.stopped) != 1 {
		t.Error("finished runner kept")
	}
}

func TestInProgressJobWithoutRunnerIsFlaggedStale(t *testing.T) {
	r := newReaperRig(t, routingCfg("zero"), hostedJob, 500)
	r.cycle()
	name := r.drv.spawned[0].Name
	r.setJobs(`[{"id":1,"run_id":101,"name":"build","status":"in_progress","labels":["ubuntu-latest"],"runner_name":"` + name + `"}]`)
	r.register(name)
	r.cycle()
	r.drv.runners = nil // killed mid-job
	r.register()

	stale := func() string { return r.st.GetSnapshot().QueuedJobs[0].StaleReason }
	r.cycle()
	r.later(2*time.Minute - time.Second)
	r.cycle()
	if stale() != "" || r.gh.hit("POST /repos/o/r/actions/runs/101/") != 0 {
		t.Fatal("flagged before the runner was missing for long enough")
	}
	r.later(time.Second)
	r.cycle()
	if stale() == "" || r.gh.hit("POST /repos/o/r/actions/runs/101/cancel") != 1 {
		t.Fatalf("not flagged and cancelled: %q %v", stale(), r.gh.hits)
	}
	r.cycle()
	if stale() == "" || r.gh.hit("POST /repos/o/r/actions/runs/101/cancel") != 1 {
		t.Fatal("must stay flagged without cancelling twice")
	}
	r.setJobs(`[]`)
	r.gh.routes["/repos/o/r/actions/runs/101"] = `{"id":101,"status":"completed","conclusion":"cancelled"}`
	r.cycle()
	r.cycle()
	if n := r.gh.hit("POST /repos/o/r/actions/runs/101/rerun-failed-jobs"); n != 1 {
		t.Fatalf("failed jobs re-run %d times, want once", n)
	}
}

// A standby pool that fills MAX_RUNNERS must not starve a taken job it cannot serve.
func TestTakenJobAtCapacityEvictsIdleStandby(t *testing.T) {
	custom := `[{"id":1,"run_id":101,"name":"build","status":"queued","labels":["self-hosted","gpu"]}]`
	hosted24 := `[{"id":1,"run_id":101,"name":"build","status":"queued","labels":["ubuntu-24.04"]}]`
	for _, c := range []struct {
		name, mode, jobs string
		remaining        int
		wait             time.Duration
	}{
		{"zero mode", "zero", hosted24, 500, 0},
		{"custom label", "zero", custom, 500, 0},
		{"grace expired", "auto", hosted24, 500, 90 * time.Second},
	} {
		r := newReaperRig(t, standbyCfg(c.mode, 3, 2), `[]`, c.remaining)
		r.cycle()
		if len(r.drv.runners) != 2 {
			t.Fatalf("%s: standby pool has %d runners", c.name, len(r.drv.runners))
		}
		r.setJobs(c.jobs)
		r.cycle() // still booting: not registered, so not known to be idle
		if len(r.drv.stopped) != 0 {
			t.Fatalf("%s: stopped a runner not known to be idle", c.name)
		}
		r.register()
		r.later(c.wait)
		r.cycle()
		if len(r.drv.stopped) != 1 || r.spawnedFor(1) == nil || len(r.drv.runners) != 2 {
			t.Fatalf("%s: stopped %v, runners %+v", c.name, r.drv.stopped, r.drv.runners)
		}
		r.register()
		r.cycle()
		if len(r.drv.stopped) != 1 {
			t.Fatalf("%s: evicted again for a job that has its runner", c.name)
		}
	}
}

func TestEvictionSparesBusyAndSpokenForRunners(t *testing.T) {
	job := func(id int, label string) string {
		return fmt.Sprintf(`{"id":%d,"run_id":101,"name":"j%d","status":"queued","labels":["self-hosted",%q]}`, id, id, label)
	}
	t.Run("busy or backing off", func(t *testing.T) {
		r := newReaperRig(t, standbyCfg("zero", 1, 1), `[]`, 500)
		r.cycle()
		standby := r.drv.spawned[0].Name
		r.register(standby)
		r.setJobs(`[` + job(1, "gpu") + `]`)
		r.cycle()
		r.register()
		r.setJobs(`[` + job(1, "gpu") + `,{"id":9,"run_id":101,"status":"in_progress","labels":["self-hosted"],"runner_name":"` + standby + `"}]`)
		r.cycle()
		r.setJobs(`[` + job(1, "gpu") + `]`)
		r.spawnBackoff = map[string]spawnBackoff{}
		for _, a := range []string{"amd64", "arm64"} {
			for _, b := range []string{"docker", "auto", "orbstack-vm", "orbstack"} {
				r.spawnBackoff[b+"/"+a] = spawnBackoff{until: time.Now().Add(time.Hour)}
			}
		}
		r.cycle()
		if len(r.drv.stopped) != 0 {
			t.Fatalf("stopped %v", r.drv.stopped)
		}
	})
	t.Run("standby another job counts on", func(t *testing.T) {
		r := newReaperRig(t, standbyCfg("zero", 1, 1), `[]`, 500)
		r.cycle()
		r.register()
		r.setJobs(`[` + job(1, "local") + `,` + job(2, "gpu") + `]`)
		r.cycle()
		if len(r.drv.stopped) != 0 {
			t.Fatal("evicted the standby job 1 waits for")
		}
	})
	t.Run("repo that could not be polled, other platforms", func(t *testing.T) {
		r := newReaperRig(t, standbyCfg("zero", 0, 1), `[]`, 500)
		id := int64(5)
		active := []state.RunnerInfo{{ID: "a", Name: "a", TargetRepo: "o/other", JobID: &id}, {ID: "m", Name: "m", TargetRepo: "o/r", Platform: "macos"}}
		if got := r.makeRoom(context.Background(), active, "o/r", "x", "linux", map[string][]state.QueuedJob{"o/r": nil}, nil); len(got) != 2 {
			t.Fatalf("evicted: %+v", got)
		}
	})
}

// A standby runner only covers jobs whose labels it carries.
func TestStandbyCoversOnlyJobsItsLabelsMatch(t *testing.T) {
	for labels, spawns := range map[string]int{
		`["self-hosted"]`:                    0,
		`["Self-Hosted","linux"]`:            0,
		`["self-hosted","gpu"]`:              1,
		`["self-hosted","ubuntu-latest"]`:    1,
		`["self-hosted","local","4cpu-8gb"]`: 1,
	} {
		r := newRoutingRig(t, routingCfg("auto"), `[{"id":1,"run_id":101,"status":"queued","labels":`+labels+`}]`, 500)
		r.drv.runners = []state.RunnerInfo{{ID: "s", Name: "s", Status: "running", TargetRepo: "o/r", TargetArch: "amd64"}}
		r.cycle()
		if len(r.drv.spawned) != spawns {
			t.Errorf("%s: spawned %d, want %d", labels, len(r.drv.spawned), spawns)
		}
	}
	s := &Scaler{}
	if got := s.runnerLabels(&state.RunnerInfo{TargetArch: "amd64", Platform: "windows"}); !slices.Contains(got, "x64") || !slices.Contains(got, "windows") || slices.Contains(got, "linux") {
		t.Errorf("implicit labels: %v", got)
	}
}

// A runner executing another job is no cover for a self-hosted-label job, while
// one whose own job went elsewhere is.
func TestSelfHostedJobIsNotCoveredByBusyRunner(t *testing.T) {
	const queued2 = `{"id":2,"run_id":101,"status":"queued","labels":["self-hosted"]}`
	const queued1 = `{"id":1,"run_id":101,"status":"queued","labels":["self-hosted"]}`
	running := func(id int, runner string) string {
		return fmt.Sprintf(`{"id":%d,"run_id":101,"status":"in_progress","labels":["self-hosted"],"runner_name":%q}`, id, runner)
	}
	r := newReaperRig(t, routingCfg("auto"), `[`+queued1+`]`, 500)
	r.cycle()
	first := r.drv.spawned[0].Name
	r.setJobs(`[` + queued1 + `,` + running(3, first) + `]`)
	r.register(first)
	r.cycle()
	if len(r.drv.spawned) != 2 {
		t.Fatalf("job 1 waits for a runner busy with job 3: %d spawned", len(r.drv.spawned))
	}
	second := r.drv.spawned[1].Name

	// Job 1 runs elsewhere, so its second runner is free for job 2.
	r.setJobs(`[` + running(1, "someone-else") + `,` + running(3, first) + `,` + queued2 + `]`)
	r.register(first)
	r.cycle()
	if len(r.drv.spawned) != 2 {
		t.Fatal("the idle runner covers job 2")
	}
	// Unless GitHub keeps calling it busy with something not listed.
	r.register(first, second)
	r.cycle()
	if len(r.drv.spawned) != 2 {
		t.Fatal("one busy reading may just be job 2 starting")
	}
	r.cycle()
	if len(r.drv.spawned) != 3 {
		t.Fatal("job 2 waits for a runner that stays busy")
	}
}

func (r *routingRig) claiming() (n int) {
	for _, runner := range r.drv.runners {
		for _, spec := range r.drv.spawned {
			if spec.Name == runner.Name && slices.Contains(spec.RegistrationLabels(), "ubuntu-latest") {
				n++
			}
		}
	}
	return n
}

func TestStandbyIsPrewarmedWithTheHostedLabelBeforeSwitching(t *testing.T) {
	r := newReaperRig(t, standbyCfg("auto", 2, 5), `[]`, 151) // threshold 50 + 10% of 1000
	r.cycle()
	if len(r.drv.runners) != 2 || r.claiming() != 0 {
		t.Fatalf("above the margin: %d runners, %d claim the hosted label", len(r.drv.runners), r.claiming())
	}
	r.register()
	r.setMinutes(150)
	r.cycle()
	if len(r.drv.runners) != 2 || r.claiming() != 2 {
		t.Fatalf("within the margin: %d runners, %d claim the hosted label", len(r.drv.runners), r.claiming())
	}
	r.register()
	r.cycle()
	if len(r.drv.spawned) != 4 {
		t.Fatalf("the pool must be stable, spawned %d", len(r.drv.spawned))
	}

	// Minutes hit zero with a job waiting: a runner is already there for it.
	r.setMinutes(0)
	r.setJobs(hostedJob)
	r.cycle()
	if r.spawnedFor(1) != nil {
		t.Fatal("the pre-warmed runner serves the job")
	}
	if len(r.drv.runners) != 3 {
		t.Fatalf("the pool is refilled once a job counts on one of its runners, got %d", len(r.drv.runners))
	}

	// After the monthly reset the hosted label is given up again.
	r.setJobs(`[]`)
	r.setMinutes(900)
	r.register(r.drv.runners[0].Name)
	r.cycle()
	if r.claiming() != 1 || !slices.ContainsFunc(r.drv.runners, func(i state.RunnerInfo) bool { return i.Name == r.drv.spawned[2].Name }) {
		t.Fatalf("only the busy runner may keep the label, %d do", r.claiming())
	}
}

func TestPrewarmPicksReposWhoseJobsWouldBeTaken(t *testing.T) {
	for _, c := range []struct {
		mode    string
		private bool
		want    int
	}{{"auto", true, 1}, {"auto", false, 0}, {"zero", false, 1}, {"github", true, 0}} {
		r := newReaperRig(t, standbyCfg(c.mode, 1, 5), `[]`, 0)
		r.gh.routes["/repos/o/r"] = fmt.Sprintf(`{"private":%v}`, c.private)
		r.cycle()
		if len(r.drv.runners) != 1 || r.claiming() != c.want {
			t.Errorf("%s private=%v: %d runners, %d claiming", c.mode, c.private, len(r.drv.runners), r.claiming())
		}
	}
}

func TestSpawnLabelsAreForgottenWithTheRunner(t *testing.T) {
	r := newRoutingRig(t, routingCfg("zero"), hostedJob, 500)
	r.cycle()
	if got := strings.Join(r.spawnLabels[r.drv.spawned[0].Name], ","); !strings.Contains(got, "ubuntu-latest") {
		t.Fatalf("spawn labels %q", got)
	}
	r.drv.runners = nil
	r.setJobs(`[]`)
	r.cycle()
	if len(r.spawnLabels) != 0 {
		t.Fatalf("leaked %v", r.spawnLabels)
	}
}

func TestRunnerLabelsPreferTheRegisteredOnes(t *testing.T) {
	// A runner found after a restart: only GitHub knows what it registered with.
	for labels, want := range map[string]bool{`[{"name":"self-hosted"},{"name":"gpu"}]`: true, `[]`: false} {
		r := newReaperRig(t, routingCfg("auto"), `[]`, 500)
		r.drv.runners = []state.RunnerInfo{{ID: "s", Name: "s", Status: "running", TargetRepo: "o/r", TargetArch: "arm64"}}
		r.gh.routes[runnersPath] = `{"runners":[{"id":1,"name":"s","status":"online","labels":` + labels + `}]}`
		r.cycle()
		got := r.runnerLabels(&r.drv.runners[0])
		if slices.Contains(got, "gpu") != want || slices.Contains(got, "local") == want {
			t.Errorf("registered %s: %v", labels, got)
		}
	}
}

func TestLostItsJob(t *testing.T) {
	id, other, mine, none := int64(1), "other", "r", ""
	r := &state.RunnerInfo{Name: mine, JobID: &id}
	for _, c := range []struct {
		job  state.QueuedJob
		want bool
	}{
		{state.QueuedJob{ID: 1, RunnerName: &other}, true},
		{state.QueuedJob{ID: 2, RunnerName: &other}, false},
		{state.QueuedJob{ID: 1, RunnerName: &mine}, false},
		{state.QueuedJob{ID: 1, RunnerName: &none}, false},
		{state.QueuedJob{ID: 1}, false},
	} {
		if got := lostItsJob(r, []state.QueuedJob{c.job}); got != c.want {
			t.Errorf("%+v: %v", c.job, got)
		}
	}
	if lostItsJob(&state.RunnerInfo{}, []state.QueuedJob{{}}) {
		t.Error("a standby runner has no job to lose")
	}
}

func TestNoStandbyPoolCostsNoLookups(t *testing.T) {
	r := newReaperRig(t, standbyCfg("auto", 0, 5), `[]`, 0)
	r.cycle()
	if len(r.drv.spawned) != 0 || slices.Contains(r.gh.hits, "GET /repos/o/r") {
		t.Fatalf("MIN_RUNNERS=0 must not look at repos: %v", r.gh.hits)
	}
}

// Only the run is known to be over: that settles it for a runner bound to the
// run, not for one whose job could not be read.
func TestCompletedRunStopsOnlyRunnersBoundToIt(t *testing.T) {
	r, name := lostRace(t)
	r.setJobs(`[]`)
	r.gh.routes["/repos/o/r/actions/runs/101"] = `{"id":101,"status":"completed"}`
	r.gh.codes["/repos/o/r/actions/jobs/1"] = http.StatusInternalServerError
	r.register(name)
	r.cycle()
	if len(r.drv.stopped) != 0 {
		t.Fatal("stopped a runner that may be busy with another job")
	}
	r.drv.runners[0].JobID = nil
	r.cycle()
	if len(r.drv.stopped) != 1 {
		t.Fatal("runner of a finished run kept")
	}
}

// GitHub keeps calling job 1's runner busy although job 1 is still queued: it
// executes a job missing from the listed ones, and job 1 needs another runner.
func TestQueuedJobIsNotServedByItsSteadilyBusyRunner(t *testing.T) {
	r := newReaperRig(t, routingCfg("zero"), hostedJob, 500)
	r.cycle()
	r.register(r.drv.spawned[0].Name)
	r.cycle()
	if len(r.drv.spawned) != 1 {
		t.Fatal("one busy reading may just be job 1 starting")
	}
	r.cycle()
	if len(r.drv.spawned) != 2 {
		t.Fatalf("job 1 waits for a runner busy with something else: %d spawned", len(r.drv.spawned))
	}
	r.register(r.drv.spawned[0].Name)
	r.cycle()
	if len(r.drv.spawned) != 2 {
		t.Fatal("duplicate runner for job 1")
	}
}

func TestStandbyIsNotEvictedWhenNoReplacementCanBeSpawned(t *testing.T) {
	const token = "/repos/o/r/actions/runners/registration-token"
	t.Run("for a job, without a token", func(t *testing.T) {
		r := newReaperRig(t, standbyCfg("zero", 1, 1), `[]`, 500)
		r.cycle()
		r.register()
		r.setJobs(`[{"id":1,"run_id":101,"name":"build","status":"queued","labels":["self-hosted","gpu"]}]`)
		r.gh.codes[token] = http.StatusForbidden
		r.cycle()
		if len(r.drv.stopped) != 0 {
			t.Fatal("evicted a standby although no token could be had")
		}
		delete(r.gh.codes, token)
		clear(r.spawnBackoff) // the failure paused the repo
		before := r.gh.hit("POST " + token)
		r.cycle()
		if len(r.drv.stopped) != 1 || r.spawnedFor(1) == nil || r.gh.hit("POST "+token) != before+1 {
			t.Fatalf("stopped %v, %d tokens", r.drv.stopped, r.gh.hit("POST "+token)-before)
		}
	})
	t.Run("in the pool", func(t *testing.T) {
		r := newReaperRig(t, standbyCfg("auto", 2, 2), `[]`, 500)
		r.cycle()
		r.register()
		r.setMinutes(0)
		r.gh.codes[token] = http.StatusForbidden
		r.cycle()
		delete(r.gh.codes, token)
		r.spawnBackoff = map[string]spawnBackoff{}
		for _, a := range []string{"amd64", "arm64"} {
			r.spawnBackoff["docker/"+a] = spawnBackoff{until: time.Now().Add(time.Hour)}
		}
		r.cycle()
		if len(r.drv.stopped) != 0 {
			t.Fatal("emptied the pool without being able to refill it")
		}
		clear(r.spawnBackoff)
		r.cycle()
		if len(r.drv.stopped) != 2 || r.claiming() != 2 {
			t.Fatalf("stopped %v, %d claiming", r.drv.stopped, r.claiming())
		}
	})
}

// The race detector fails this test when the scaler reads the settings the
// dashboard changes unguarded.
func TestScaleCycleWhileSettingsChange(t *testing.T) {
	cfg := standbyCfg("auto", 1, 3)
	r := newReaperRig(t, cfg, hostedJob, 500)
	done, stop := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				cfg.Update(func(c *config.Config) {
					c.MaxRunners, c.MaxRunnersMacOS, c.MaxRunnersWindows, c.MinRunners = 3+i%2, 1, 1, 1
					c.RunnerCPUs, c.RunnerMemory, c.PollInterval = 2, "2g", 10
					c.RunnerMode, c.MinutesThreshold, c.MinutesOnUnknown = "auto", 50, "take"
					c.AutoDiscover, c.AutoRouteVM, c.ProxiesEnabled, c.CacheEnabled = false, false, false, false
					c.RunnerBackend, c.RunnerArch, c.ActionsIncludedMinutes = "docker", "amd64", 1000
				})
			}
		}
	}()
	for range 5 {
		r.cycle()
		r.nextCycleDelay()
	}
	close(stop)
	<-done
}

// Each evicted standby needs the token of the repo its own successor is for.
func TestReplaceStandbyChecksEachSuccessorsRepo(t *testing.T) {
	for cursor, evicted := range map[int]int{0: 1, 1: 0} {
		r := newReaperRig(t, standbyCfg("auto", 2, 2), `[]`, 500)
		r.cycle()
		r.register()
		r.cycle()
		r.gh.codes["/repos/o/b/actions/runners/registration-token"] = http.StatusForbidden
		r.standbyCursor = cursor
		kept, ready := r.replaceStandby(context.Background(), slices.Clone(r.drv.runners), []string{"o/r", "o/b"}, true)
		if len(kept) != 2-evicted || ready != 0 || len(r.drv.stopped) != evicted {
			t.Errorf("cursor %d: kept %d, ready %d, stopped %v", cursor, len(kept), ready, r.drv.stopped)
		}
	}
}

func TestFleetShowsThePlatformLimits(t *testing.T) {
	cfg := routingCfg("auto")
	cfg.MaxRunnersMacOS, cfg.MaxRunnersWindows = 1, 7
	r := newReaperRig(t, cfg, `[]`, 500)
	r.cycle()
	if snap := r.st.GetSnapshot(); snap.MaxRunnersMacOS != 1 || snap.MaxRunnersWindows != 7 {
		t.Fatalf("limits %d/%d", snap.MaxRunnersMacOS, snap.MaxRunnersWindows)
	}
}

// An idle container is no cover for a job that needs a VM, even when its labels
// match; an idle VM is.
func TestContainerStandbyDoesNotCoverAVMJob(t *testing.T) {
	for _, c := range []struct {
		job, backend string
		spawns       int
	}{
		{"build", "docker", 0},
		{"e2e", "docker", 1},
		{"e2e", "orbstack", 0},
	} {
		cfg := routingCfg("auto")
		cfg.RunnerBackend, cfg.AutoRouteVM, cfg.VMTriggerLabels = "auto", true, []string{"e2e"}
		r := newRoutingRig(t, cfg, `[{"id":1,"run_id":101,"name":"`+c.job+`","status":"queued","labels":["self-hosted"]}]`, 500)
		r.drv.runners = []state.RunnerInfo{{ID: "s", Name: "s", Status: "running", TargetRepo: "o/r", TargetArch: "amd64", Backend: c.backend}}
		r.cycle()
		if len(r.drv.spawned) != c.spawns || (c.spawns == 1 && r.drv.spawned[0].Backend != "orbstack") {
			t.Errorf("job %s, idle %s runner: spawned %+v, want %d", c.job, c.backend, r.drv.spawned, c.spawns)
		}
	}
}

// A runner started from the dashboard is not part of the standby pool: it is
// neither replaced nor evicted nor counted, but may still serve a job.
func TestManuallyStartedRunnerIsNotStandby(t *testing.T) {
	manual := state.RunnerInfo{ID: "m", Name: driver.ManualRunnerName("o/r", "amd64", "m"), Status: "running", TargetRepo: "o/r", TargetArch: "amd64"}

	r := newReaperRig(t, standbyCfg("zero", 1, 2), `[]`, 500) // the pool wants ubuntu-latest runners
	r.drv.runners = []state.RunnerInfo{manual}
	r.register()
	r.cycle()
	r.register()
	r.cycle()
	if len(r.drv.stopped) != 0 || len(r.drv.spawned) != 1 {
		t.Fatalf("stopped %v, spawned %d, want the manual runner and one standby", r.drv.stopped, len(r.drv.spawned))
	}
	if driver.IsManualRunner(r.drv.spawned[0].Name) {
		t.Fatalf("standby runner is named %s", r.drv.spawned[0].Name)
	}

	r = newReaperRig(t, standbyCfg("zero", 0, 1), `[{"id":1,"run_id":101,"name":"b","status":"queued","labels":["self-hosted","gpu"]}]`, 500)
	r.drv.runners = []state.RunnerInfo{manual}
	r.register()
	r.cycle()
	r.cycle()
	if len(r.drv.stopped) != 0 {
		t.Fatal("evicted a manually started runner for a job")
	}

	r = newReaperRig(t, standbyCfg("zero", 0, 2), `[{"id":1,"run_id":101,"name":"b","status":"queued","labels":["self-hosted"]}]`, 500)
	r.drv.runners = []state.RunnerInfo{manual}
	r.register()
	r.cycle()
	if len(r.drv.spawned) != 0 {
		t.Fatal("a matching idle runner covers the job, whoever started it")
	}
}
