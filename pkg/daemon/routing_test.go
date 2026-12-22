package daemon

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/el-j/run-zero/pkg/config"
	"github.com/el-j/run-zero/pkg/driver"
	"github.com/el-j/run-zero/pkg/github"
	"github.com/el-j/run-zero/pkg/routing"
	"github.com/el-j/run-zero/pkg/state"
)

const hostedJob = `[{"id":1,"run_id":101,"name":"build","status":"queued","labels":["ubuntu-latest"]}]`

// namedDriver recovers job IDs of listed runners like the real drivers do.
type namedDriver struct{ *mockDriver }

func (d *namedDriver) SpawnRunner(ctx context.Context, spec driver.RunnerSpec) (*state.RunnerInfo, error) {
	info, err := d.mockDriver.SpawnRunner(ctx, spec)
	if err == nil {
		last := &d.runners[len(d.runners)-1]
		last.JobID, last.RunID = spec.JobID, spec.RunID
	}
	return info, err
}

type routingRig struct {
	*Scaler
	gh  *fakeGH
	drv *namedDriver
	st  *state.State
	now time.Time
}

func routingCfg(mode string) *config.Config {
	cfg := baseCfg("o/r")
	cfg.RunnerMode = mode
	cfg.MinutesThreshold = 50
	cfg.MinutesOnUnknown = "take"
	cfg.MinutesMarginPercent = 10
	cfg.LeaveGrace = 90
	return cfg
}

// newRoutingRig is a scaler for the private repo o/r with the given queued jobs,
// remaining minutes (of 1000; negative means unknown) and a settable clock.
func newRoutingRig(t *testing.T, cfg *config.Config, jobs string, remaining int) *routingRig {
	t.Helper()
	routes := queuedRoutes("o/r", jobs)
	routes["/repos/o/r"] = `{"full_name":"o/r","private":true}`
	f, gh := newFakeGH(t, routes)
	rig := &routingRig{gh: f, drv: &namedDriver{&mockDriver{}}, now: time.Now()}
	rig.Scaler, rig.st = newTestScaler(t, cfg, gh, rig.drv, nil, "o/r")
	rig.Scaler.now = func() time.Time { return rig.now }
	if remaining >= 0 {
		rig.setMinutes(remaining)
	}
	return rig
}

func (r *routingRig) setMinutes(remaining int) {
	r.st.SetActionsBilling(&state.ActionsBilling{IncludedMinutes: 1000, MinutesRemaining: remaining, MinutesKnown: true, AsOf: r.now})
}

// cycle runs one scale cycle and waits for its background history sweep, which
// shares the clock and the scripted routes.
func (r *routingRig) cycle() {
	r.ScaleCycle(context.Background())
	for r.historyRunning.Load() {
		time.Sleep(time.Millisecond)
	}
}

// reason is the route reason the dashboard shows for its only job.
func (r *routingRig) reason(t *testing.T) string {
	t.Helper()
	jobs := r.st.GetSnapshot().QueuedJobs
	if len(jobs) != 1 {
		t.Fatalf("want 1 published job, got %+v", jobs)
	}
	return jobs[0].RouteReason
}

func (r *routingRig) want(t *testing.T, spawned int, reason string) {
	t.Helper()
	if len(r.drv.spawned) != spawned {
		t.Fatalf("spawned %d runners, want %d", len(r.drv.spawned), spawned)
	}
	if got := r.reason(t); got != reason {
		t.Fatalf("route reason %q, want %q", got, reason)
	}
}

func TestScaleUp_LeaveSpawnsNothing(t *testing.T) {
	r := newRoutingRig(t, routingCfg("auto"), hostedJob, 500)
	r.cycle()
	r.want(t, 0, "minutes-ok")
	if r.gh.hit("POST /repos/o/r/actions/runners/registration-token") != 0 {
		t.Error("a left job must not cost a registration token")
	}
	if j := r.st.GetSnapshot().QueuedJobs[0]; j.QueuePosition != nil || j.WaitingReason != nil {
		t.Errorf("a left job does not wait for our capacity: %+v", j)
	}
}

func TestScaleUp_TakeAddsHostedLabel(t *testing.T) {
	r := newRoutingRig(t, routingCfg("auto"), hostedJob, 50)
	r.cycle()
	r.want(t, 1, "minutes-low")
	if got := r.drv.spawned[0].ExtraLabels; !slices.Equal(got, []string{"ubuntu-latest"}) {
		t.Errorf("ExtraLabels = %v", got)
	}
	r.cycle()
	r.want(t, 1, "minutes-low") // its runner serves it: no duplicate

	r = newRoutingRig(t, routingCfg("github"), `[{"id":1,"run_id":101,"status":"queued","labels":["self-hosted"]}]`, 500)
	r.cycle()
	r.want(t, 1, "self-hosted-only")
	if got := r.drv.spawned[0].ExtraLabels; got != nil {
		t.Errorf("a self-hosted job gets no hosted label, got %v", got)
	}
}

func TestScaleUp_HostedPlusCustomLabelIsTaken(t *testing.T) {
	r := newRoutingRig(t, routingCfg("github"), `[{"id":1,"run_id":101,"status":"queued","labels":["ubuntu-latest","gpu"]}]`, 500)
	r.cycle()
	r.want(t, 1, "custom-label")
	if labels := r.drv.spawned[0].RegistrationLabels(); !slices.Contains(labels, "gpu") || !slices.Contains(labels, "ubuntu-latest") {
		t.Errorf("runner cannot match the job: %v", labels)
	}
}

func TestQueuedJobsAreRedecidedEveryCycle(t *testing.T) {
	r := newRoutingRig(t, routingCfg("github"), hostedJob, 0)
	r.cycle()
	r.want(t, 0, "mode:github")
	r.cfg.RunnerMode = "zero"
	r.cycle()
	r.want(t, 1, "mode:zero")
}

func TestLeaveJobFlipsToTakeAfterGrace(t *testing.T) {
	r := newRoutingRig(t, routingCfg("auto"), hostedJob, 500)
	r.cycle()
	r.now = r.now.Add(90*time.Second - time.Nanosecond)
	r.cycle()
	r.want(t, 0, "minutes-ok")
	r.now = r.now.Add(time.Nanosecond)
	r.cycle()
	r.want(t, 1, "leave-grace-expired")
	if got := r.drv.spawned[0].ExtraLabels; !slices.Equal(got, []string{"ubuntu-latest"}) {
		t.Errorf("ExtraLabels = %v", got)
	}

	// Minutes running out flips it at once, without waiting for the grace.
	r = newRoutingRig(t, routingCfg("auto"), hostedJob, 500)
	r.cycle()
	r.setMinutes(0)
	r.cycle()
	r.want(t, 1, "minutes-low")
}

func TestLeaveGraceNeverOverridesGitHubModeOrPublicRepo(t *testing.T) {
	r := newRoutingRig(t, routingCfg("github"), hostedJob, 0)
	r.cycle()
	r.now = r.now.Add(time.Hour)
	r.cycle()
	r.want(t, 0, "mode:github")

	r = newRoutingRig(t, routingCfg("auto"), hostedJob, 0)
	r.gh.routes["/repos/o/r"] = `{"private":false}`
	r.cycle()
	r.now = r.now.Add(time.Hour)
	r.cycle()
	r.want(t, 0, "public-repo")
	r.cfg.RunnerMode = "zero"
	r.cycle()
	r.want(t, 1, "mode:zero")
}

func TestUnknownVisibilityLeavesUntilKnown(t *testing.T) {
	r := newRoutingRig(t, routingCfg("auto"), hostedJob, 0)
	r.gh.codes["/repos/o/r"] = http.StatusInternalServerError
	r.cycle()
	r.want(t, 0, "visibility-unknown")
	r.visibility["o/r"] = true // learned later, e.g. from discovery
	r.cycle()
	r.want(t, 1, "minutes-low") // a failed lookup keeps the last known value
}

// A token that may not read the repo must not strand its jobs, but a repo known
// to be public stays with GitHub.
func TestUnreadableVisibilityIsTakenAfterGraceAndLogged(t *testing.T) {
	const failed = "Could not read the visibility of o/r"
	count := func(st *state.State) (n int) {
		for _, l := range st.GetLogs() {
			if strings.Contains(l.Message, failed) {
				n++
			}
		}
		return n
	}
	r := newRoutingRig(t, routingCfg("auto"), hostedJob, 0)
	r.gh.codes["/repos/o/r"] = http.StatusForbidden
	r.cycle()
	r.now = r.now.Add(github.VisibilityRetry - time.Nanosecond)
	r.cycle()
	r.want(t, 0, "visibility-unknown")
	if n := count(r.st); n != 1 {
		t.Errorf("failure logged %d times within one retry window", n)
	}
	r.now = r.now.Add(time.Nanosecond)
	r.cycle()
	if n := count(r.st); n != 2 {
		t.Errorf("failure logged %d times after a retry window, want 2", n)
	}
	r.now = r.now.Add(time.Hour)
	r.setMinutes(0)
	r.cycle()
	r.want(t, 1, "leave-grace-expired")

	r = newRoutingRig(t, routingCfg("auto"), hostedJob, 0)
	r.gh.codes["/repos/o/r"] = http.StatusForbidden
	r.visibility["o/r"] = false
	r.cycle()
	r.now = r.now.Add(time.Hour)
	r.cycle()
	r.want(t, 0, "public-repo")
}

// GitHub may hand job 1's runner to another job; job 1 then needs a new one.
// In ORG mode that other job can belong to another repo.
func TestScaleUp_RunnerBusyWithAnotherJobDoesNotServeItsOwn(t *testing.T) {
	for _, otherRepo := range []string{"o/r", "o/other"} {
		r := newRoutingRig(t, routingCfg("zero"), hostedJob, 500)
		r.cycle()
		runner := r.drv.spawned[0].Name
		labels := []string{"ubuntu-latest"}
		job1 := state.QueuedJob{ID: 1, RunID: 101, Repo: "o/r", Status: "queued", Labels: labels}
		job2 := state.QueuedJob{ID: 2, RunID: 102, Repo: otherRepo, Status: "in_progress", Labels: labels, RunnerName: &runner}
		jobs := map[string][]state.QueuedJob{"o/r": {job1}}
		jobs[otherRepo] = append(jobs[otherRepo], job2)

		active := r.scaleUp(context.Background(), r.CollectRunners(context.Background()), []string{"o/r", "o/other"}, jobs)
		if len(r.drv.spawned) != 2 || *r.drv.spawned[1].JobID != 1 {
			t.Fatalf("%s: want a second runner for job 1, got %+v", otherRepo, r.drv.spawned)
		}
		r.scaleUp(context.Background(), active, []string{"o/r", "o/other"}, jobs)
		if len(r.drv.spawned) != 2 {
			t.Fatalf("%s: duplicate runner for job 1", otherRepo)
		}
	}
}

func TestGraceClockSurvivesFailedPollsButIsForgottenEventually(t *testing.T) {
	r := newRoutingRig(t, routingCfg("auto"), hostedJob, 500)
	r.cycle()
	const runs = "/repos/o/r/actions/runs?status=queued"
	r.gh.codes[runs] = http.StatusInternalServerError
	r.now = r.now.Add(routeMemory)
	r.cycle()
	if len(r.routes) != 1 {
		t.Fatal("a failed poll must not restart the grace clock")
	}
	r.now = r.now.Add(time.Nanosecond)
	r.cycle()
	if len(r.routes) != 0 {
		t.Fatalf("job unseen for longer than routeMemory still tracked: %+v", r.routes)
	}
}

func TestModeChangeNeverStopsBusyRunner(t *testing.T) {
	r := newRoutingRig(t, routingCfg("zero"), hostedJob, 500)
	r.cycle()
	r.want(t, 1, "mode:zero")
	r.gh.routes["/repos/o/r/actions/runs/101/jobs"] = `{"jobs":[{"id":1,"run_id":101,"status":"in_progress","labels":["ubuntu-latest"],"runner_name":"` + r.drv.spawned[0].Name + `"}]}`
	r.cfg.RunnerMode = "github"
	r.cycle()
	r.want(t, 1, "mode:zero") // a running job keeps the reason it was routed by
	if len(r.drv.stopped) != 0 || len(r.st.GetSnapshot().Runners) != 1 {
		t.Fatalf("mode change stopped a busy runner: %v", r.drv.stopped)
	}
}

func TestRestartRebuildsDecisionsFromQueue(t *testing.T) {
	jobs := `[{"id":1,"run_id":101,"status":"queued","labels":["ubuntu-latest"]},
		{"id":2,"run_id":101,"status":"queued","labels":["ubuntu-latest"]}]`
	cfg := routingCfg("auto")
	cfg.MaxRunners = 1 // only the first job gets a runner before the restart
	r := newRoutingRig(t, cfg, jobs, 10)
	r.cycle()
	if len(r.drv.spawned) != 1 {
		t.Fatalf("spawned %d before restart", len(r.drv.spawned))
	}

	cfg.MaxRunners = 5
	restarted, st := newTestScaler(t, cfg, r.ghClient, r.drv, nil, "o/r")
	st.SetActionsBilling(r.st.GetSnapshot().ActionsBilling)
	restarted.ScaleCycle(context.Background())
	if len(r.drv.spawned) != 2 || *r.drv.spawned[1].JobID != 2 {
		t.Fatalf("want exactly one new runner, for job 2: %+v", r.drv.spawned)
	}
	for _, j := range st.GetSnapshot().QueuedJobs {
		if j.RouteReason != "minutes-low" {
			t.Errorf("job %d: reason %q after restart", j.ID, j.RouteReason)
		}
	}

	// A left job is still known after a restart; only its grace clock restarts.
	r = newRoutingRig(t, routingCfg("auto"), hostedJob, 500)
	r.cycle()
	r.now = r.now.Add(89 * time.Second)
	clear(r.routes)
	r.cycle()
	r.now = r.now.Add(89 * time.Second)
	r.cycle()
	r.want(t, 0, "minutes-ok")
	r.now = r.now.Add(time.Second)
	r.cycle()
	r.want(t, 1, "leave-grace-expired")
}

func TestUnknownBillingFollowsOnUnknown(t *testing.T) {
	r := newRoutingRig(t, routingCfg("auto"), hostedJob, -1)
	r.cycle()
	r.want(t, 1, "billing-unknown")

	cfg := routingCfg("auto")
	cfg.MinutesOnUnknown = "leave"
	r = newRoutingRig(t, cfg, hostedJob, -1)
	r.cycle()
	r.want(t, 0, "billing-unknown")
	r.now = r.now.Add(90 * time.Second)
	r.cycle()
	r.want(t, 1, "leave-grace-expired")

	// Billing older than three refresh intervals counts as unknown.
	r = newRoutingRig(t, routingCfg("auto"), hostedJob, 500)
	r.now = r.now.Add(900 * time.Second)
	r.cycle()
	r.want(t, 0, "minutes-ok")
	r = newRoutingRig(t, routingCfg("auto"), hostedJob, 500)
	r.now = r.now.Add(901 * time.Second)
	r.cycle()
	r.want(t, 1, "billing-unknown")
}

func TestRouteJob_HysteresisRemembersTheLastMinutesDecision(t *testing.T) {
	r := newRoutingRig(t, routingCfg("auto"), hostedJob, 100)
	r.visibility = map[string]bool{"o/r": true}
	job := state.QueuedJob{ID: 1, Labels: []string{"ubuntu-latest"}}
	step := func(minutes int, want string) {
		t.Helper()
		r.setMinutes(minutes)
		if got := r.routeJob(job, "o/r").Reason; got != want {
			t.Errorf("%d minutes: %q, want %q", minutes, got, want)
		}
	}
	step(100, routing.ReasonMinutesOK) // inside the margin, coming from above
	step(50, routing.ReasonMinutesLow)
	step(150, routing.ReasonMinutesLow) // inside the margin, coming from below
	r.routeJob(state.QueuedJob{ID: 2, Labels: []string{"ubuntu-latest"}}, "o/public")
	step(150, routing.ReasonMinutesLow) // other repos do not reset it
	step(151, routing.ReasonMinutesOK)
	step(150, routing.ReasonMinutesOK)
}

// A runner without the hosted label (standby, or busy with a self-hosted job)
// cannot serve a hosted-label job, and a hosted job's runner does not cover a
// self-hosted one; counting either would leave a job waiting for nothing.
func TestScaleUp_HostedAndSelfHostedCoverageIsSeparate(t *testing.T) {
	r := newRoutingRig(t, routingCfg("zero"), hostedJob, 500)
	r.drv.runners = []state.RunnerInfo{{ID: "standby", Name: "standby", Status: "running", TargetRepo: "o/r"}}
	r.cycle()
	r.want(t, 1, "mode:zero")

	r = newRoutingRig(t, routingCfg("zero"), hostedJob, 500)
	r.cycle()
	r.gh.routes["/repos/o/r/actions/runs/101/jobs"] = `{"jobs":[
		{"id":1,"run_id":101,"status":"in_progress","labels":["ubuntu-latest"]},
		{"id":2,"run_id":101,"status":"queued","labels":["self-hosted"]}]}`
	r.cycle()
	if len(r.drv.spawned) != 2 || *r.drv.spawned[1].JobID != 2 {
		t.Fatalf("the hosted job's runner must not cover the self-hosted job: %+v", r.drv.spawned)
	}
}

func TestDiscoverAndSync_BillingUsesAllowanceAndSpeedsUpNearThreshold(t *testing.T) {
	const path = "/users/me/settings/billing/actions"
	for _, c := range []struct {
		name          string
		used, seconds int
		interval      int
		want          bool
	}{
		{"near threshold refreshes after 60s", 900, 60, 300, true},
		{"near threshold waits 60s", 900, 59, 300, false},
		{"just above 2x keeps the interval", 899, 60, 300, false},
		{"a shorter configured interval wins", 900, 30, 30, true},
	} {
		cfg := routingCfg("auto")
		cfg.Owner = "me"
		cfg.ActionsIncludedMinutes = 1000
		cfg.ActionsBillingRefreshInterval = c.interval
		r := newRoutingRig(t, cfg, `[]`, -1)
		r.gh.routes[path] = `{"total_minutes_used":` + strconv.Itoa(c.used) + `}`
		r.DiscoverAndSync(context.Background())
		b := r.st.GetSnapshot().ActionsBilling
		if b == nil || !b.MinutesKnown || b.MinutesRemaining != 1000-c.used {
			t.Fatalf("%s: allowance not applied: %+v", c.name, b)
		}
		before := r.gh.hit("GET " + path)
		r.now = r.lastBilling.Add(time.Duration(c.seconds) * time.Second)
		r.DiscoverAndSync(context.Background())
		if got := r.gh.hit("GET "+path) > before; got != c.want {
			t.Errorf("%s: refreshed = %v", c.name, got)
		}
	}
}

func TestFailedBillingRequestsBackOffAndAreLoggedOncePerAttempt(t *testing.T) {
	const legacy, usage = "/users/me/settings/billing/actions", "/users/me/settings/billing/usage/summary"
	cfg := routingCfg("auto")
	cfg.Owner = "me"
	cfg.ActionsIncludedMinutes = 1000
	cfg.ActionsBillingRefreshInterval = 300
	r := newRoutingRig(t, cfg, `[]`, -1)
	r.gh.codes[legacy], r.gh.codes[usage] = 404, 404
	start := r.now
	logged := func() (n int) {
		for _, l := range r.st.GetLogs() {
			if strings.Contains(l.Message, "Could not read the Actions minutes") {
				n++
				if strings.Contains(l.Message, "\n") {
					t.Errorf("a log entry must be one line: %q", l.Message)
				}
			}
		}
		return n
	}
	at := func(seconds, attempts int) {
		t.Helper()
		r.now = start.Add(time.Duration(seconds) * time.Second)
		r.refreshBilling(context.Background())
		if hits := r.gh.hit("GET " + legacy); hits != attempts || logged() != attempts {
			t.Errorf("after %d s: %d attempts, %d logged, want %d", seconds, hits, logged(), attempts)
		}
	}
	at(0, 1)
	at(10, 1)
	at(59, 1)
	at(60, 2) // 1 minute later, then 2, 4 and at most the refresh interval
	at(179, 2)
	at(180, 3)
	at(419, 3)
	at(420, 4)
	at(719, 4)
	at(720, 5)
	at(1019, 5)

	// Reading them again ends the backoff: the next failure starts at a minute.
	r.gh.codes[legacy] = 0
	r.gh.routes[legacy] = `{"total_minutes_used":100}`
	r.now = start.Add(1020 * time.Second)
	r.refreshBilling(context.Background())
	if b := r.st.GetSnapshot().ActionsBilling; b == nil || b.MinutesRemaining != 900 || logged() != 5 {
		t.Fatalf("billing must be read again: %+v, %d logged", b, logged())
	}
	r.gh.codes[legacy] = 404
	r.now = start.Add(1320 * time.Second)
	r.refreshBilling(context.Background())
	r.now = r.now.Add(time.Minute)
	r.refreshBilling(context.Background())
	if logged() != 7 {
		t.Errorf("the backoff must restart at a minute, %d logged", logged())
	}
}

// With REPOS alone there is no account to ask, which is not a failure to log.
func TestBillingWithoutAnAccountIsNotLogged(t *testing.T) {
	r := newRoutingRig(t, routingCfg("auto"), `[]`, -1)
	before := len(r.st.GetLogs())
	r.refreshBilling(context.Background())
	if logs := r.st.GetLogs(); len(logs) != before {
		t.Errorf("unexpected log: %+v", logs[before:])
	}
}
