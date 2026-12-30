package reaper

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/el-j/run-zero/pkg/github"
	"github.com/el-j/run-zero/pkg/state"
)

// liveDriver is a host whose runners and worker processes are scripted.
type liveDriver struct {
	mockDriver
	mu            sync.Mutex
	active, known bool
	hang          bool
	probes        int
	onProbe       func(n int)
	listed        []state.RunnerInfo
	listErr       error
}

func (d *liveDriver) WorkerActive(ctx context.Context, _ state.RunnerInfo) (active, known bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.probes++
	if d.onProbe != nil {
		d.onProbe(d.probes)
	}
	if d.hang {
		<-ctx.Done()
	}
	return d.active, d.known
}

func (d *liveDriver) ListRunners(context.Context) ([]state.RunnerInfo, error) {
	return d.listed, d.listErr
}

var limits = Timeouts{IdleSeconds: 600, UnregisteredSeconds: 180, BusySeconds: 7200}

// liveRig judges the local runner runzero-x, an hour old, with a scripted
// registration, job and worker.
type liveRig struct {
	*Reaper
	d       *liveDriver
	clock   time.Time
	logs    []string
	runner  state.RunnerInfo
	reg     *Registration
	listing bool              // the registration listing succeeds
	jobs    []state.QueuedJob // nil: the job listing fails
	partial bool              // the job listing misses some

	noEmulators bool // pgrep finds none
}

func newLiveRig() *liveRig {
	created := time.Unix(1e9-3600, 0).UTC().Format(time.RFC3339)
	l := &liveRig{d: &liveDriver{}, clock: time.Unix(1e9, 0), listing: true, jobs: []state.QueuedJob{},
		runner: state.RunnerInfo{ID: "x", Name: "runzero-x", TargetRepo: "o/r", Backend: "docker", CreatedAt: &created}}
	l.Reaper = NewReaper(l.d, nil, limits)
	l.Now = func() time.Time { return l.clock }
	l.Logf = func(f string, a ...any) { l.logs = append(l.logs, fmt.Sprintf(f, a...)) }
	return l
}

func (l *liveRig) onJob(steps int) {
	name := l.runner.Name
	l.jobs = []state.QueuedJob{{ID: 7, RunID: 55, Repo: "o/r", Status: "in_progress", RunnerName: &name, StepsCompleted: &steps}}
}

// after runs one pass d later and reports whether the runner was stopped.
func (l *liveRig) after(d time.Duration) bool {
	l.clock = l.clock.Add(d)
	jobs := map[string][]state.QueuedJob{}
	if l.jobs != nil {
		jobs["o/r"] = l.jobs
	}
	l.ObserveJobs(jobs, map[string]bool{"o/r": l.partial})
	regs := map[string]Registration{}
	if l.reg != nil {
		regs[l.runner.Name] = *l.reg
	}
	return len(l.ReconcileLocalRunners(context.Background(), []state.RunnerInfo{l.runner}, regs, map[string]bool{"o/r": l.listing}, float64(l.clock.Unix()), 0)) == 1
}

// survives runs a pass every 30 s for d.
func (l *liveRig) survives(d time.Duration) bool {
	for ; d > 0; d -= 30 * time.Second {
		if l.after(30 * time.Second) {
			return false
		}
	}
	return true
}

// A runner that works is never taken for unregistered or idle, whatever GitHub
// says about it and however old it is.
func TestClassify_NeverStopsAWorkingRunnerOnGitHubsWord(t *testing.T) {
	ages := []float64{0, 180, 181, 600, 601, 7200, 7201, 1e6}
	regs := []*Registration{nil, {}, {Status: "online"}, {Status: "offline"}, {Status: "online", Busy: true}, {Status: "offline", Busy: true}}
	for _, age := range ages {
		for _, idle := range ages {
			for _, busy := range ages {
				for _, reg := range regs {
					for _, conclusive := range []bool{true, false} {
						got := Classify(age, idle, busy, true, reg, conclusive, limits)
						want := ActionKeep
						if busy > 7200 {
							want = ActionCheckStaleBusy
						}
						if got != want {
							t.Fatalf("working, age %v idle %v busy %v reg %+v: %s, want %s", age, idle, busy, reg, got, want)
						}
						if reg != nil && reg.Busy && Classify(age, idle, busy, false, reg, conclusive, limits) == ActionReapIdle {
							t.Fatalf("a busy runner is not idle: age %v idle %v busy %v reg %+v", age, idle, busy, reg)
						}
						if reg == nil && !conclusive && Classify(age, idle, busy, false, reg, conclusive, limits) != ActionKeep {
							t.Fatal("a failed listing proves nothing")
						}
					}
				}
			}
		}
	}
}

func TestReconcile_AnyProofOfWorkKeepsTheRunner(t *testing.T) {
	offline := &Registration{Status: "offline"}
	for name, setup := range map[string]func(*liveRig){
		"worker runs, unregistered": func(l *liveRig) { l.d.active, l.d.known = true, true },
		"worker runs, offline":      func(l *liveRig) { l.d.active, l.d.known, l.reg = true, true, offline },
		"worker runs, idle":         func(l *liveRig) { l.d.active, l.d.known, l.reg = true, true, &Registration{Status: "online"} },
		"job, unregistered":         func(l *liveRig) { l.onJob(1) },
		"job, offline":              func(l *liveRig) { l.onJob(1); l.reg = offline },
		"job, idle":                 func(l *liveRig) { l.onJob(1); l.reg = &Registration{Status: "online"} },
		"busy, offline":             func(l *liveRig) { l.reg = &Registration{Status: "offline", Busy: true} },
		"nothing can be asked":      func(l *liveRig) { l.jobs = nil },
		"no probe, no job listed":   func(*liveRig) {},
		"no probe, some unlisted":   func(l *liveRig) { l.partial = true },
		"no probe, offline":         func(l *liveRig) { l.reg = offline },
	} {
		l := newLiveRig()
		setup(l)
		if !l.survives(100*time.Minute) || len(l.d.stopped) != 0 {
			t.Errorf("%s: stopped; %v", name, l.logs)
		}
		if len(l.logs) == 0 || len(l.logs) > 3 || !strings.Contains(l.logs[0], "Keeping runner runzero-x") {
			t.Errorf("%s: the veto must be logged, but not on every pass: %v", name, l.logs)
		}
	}
}

func TestReconcile_NotWorkingRunnersAreStillReaped(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(*liveRig)
		when  time.Duration // the last pass that keeps it
	}{
		"never registered":               {func(l *liveRig) { l.d.known = true }, 180 * time.Second},
		"never registered, no probe":     {func(*liveRig) {}, 7200 * time.Second},
		"offline":                        {func(l *liveRig) { l.reg, l.d.known = &Registration{Status: "offline"}, true }, 180 * time.Second},
		"no worker, jobs unlisted":       {func(l *liveRig) { l.jobs, l.d.known = nil, true }, 181*time.Second + staleAfter - 1},
		"no worker, some jobs unlisted":  {func(l *liveRig) { l.partial, l.d.known = true, true }, 181*time.Second + staleAfter - 1},
		"idle":                           {func(l *liveRig) { l.reg = &Registration{Status: "online"} }, 600 * time.Second},
		"zombie: busy, no worker":        {func(l *liveRig) { l.reg, l.d.known = &Registration{Status: "offline", Busy: true}, true }, 181*time.Second + staleAfter - 1},
		"zombie: job, no worker":         {func(l *liveRig) { l.onJob(1); l.d.known = true }, 181*time.Second + staleAfter - 1},
		"nothing can be asked, for ages": {func(l *liveRig) { l.jobs = nil }, 7200 * time.Second},
	} {
		l := newLiveRig()
		c.setup(l)
		l.after(0)
		if l.after(181 * time.Second); c.when < 181*time.Second {
			if len(l.d.stopped) != 1 {
				t.Errorf("%s: not reaped: %v", name, l.logs)
			}
			l = newLiveRig()
			c.setup(l)
			l.after(0)
			if l.after(c.when) {
				t.Errorf("%s: reaped at the limit", name)
			}
			continue
		}
		if l.after(c.when - 181*time.Second) {
			t.Errorf("%s: reaped too early: %v", name, l.logs)
		}
		if !l.after(time.Second) {
			t.Errorf("%s: never reaped: %v", name, l.logs)
		}
		if last := l.logs[len(l.logs)-1]; !strings.Contains(last, "Stopping runner runzero-x") || !strings.Contains(last, "worker") {
			t.Errorf("%s: no evidence in %q", name, last)
		}
	}
}

// Missing and offline run on one clock, which any online reading restarts and a
// failed listing does not.
func TestReconcile_FlappingRegistration(t *testing.T) {
	online, offline := &Registration{Status: "online"}, &Registration{Status: "offline"}
	l := newLiveRig()
	l.d.known = true
	for i, step := range []struct {
		reg     *Registration
		listing bool
		after   time.Duration
		stopped bool
	}{
		{nil, true, 0, false}, {offline, true, 100 * time.Second, false}, {online, true, 80 * time.Second, false},
		{nil, true, time.Hour, false}, {nil, false, 100 * time.Second, false}, {offline, true, 80 * time.Second, false}, {nil, true, time.Second, true},
	} {
		l.reg, l.listing = step.reg, step.listing
		if got := l.after(step.after); got != step.stopped {
			t.Fatalf("step %d: stopped=%v", i, got)
		}
	}
}

// "No worker" must hold for staleAfter before it outweighs GitHub's claim that
// a job runs: a single look may fall between two jobs.
func TestReconcile_NoWorkerMustLast(t *testing.T) {
	l := newLiveRig()
	l.reg, l.d.known = &Registration{Status: "offline", Busy: true}, true
	l.after(0)
	l.after(181 * time.Second)
	l.d.active = true
	l.after(staleAfter - time.Second)
	l.d.active = false
	if l.after(time.Minute) || l.after(staleAfter-probeTTL) {
		t.Fatal("the worker was just seen")
	}
	l.d.known = false
	if l.after(probeTTL) {
		t.Fatal("a failed probe is no proof")
	}
	l.d.known = true
	if l.after(10*time.Second) || l.after(staleAfter-1) {
		t.Fatal("a worker may have run while nobody could look")
	}
	if !l.after(1) {
		t.Fatal("a zombie must go")
	}
	// The same goes for a time in which there was no reason to look.
	l = newLiveRig()
	l.reg, l.d.known = &Registration{Status: "offline", Busy: true}, true
	l.after(0)
	l.after(181 * time.Second)
	l.reg = &Registration{Status: "online", Busy: true}
	l.after(time.Minute)
	l.reg = &Registration{Status: "offline", Busy: true}
	l.after(time.Second)
	if l.after(181*time.Second) || !l.after(staleAfter) {
		t.Fatal("it was back in between")
	}
}

// However long a job takes, GitHub's own limits end it: the busy timeout is for
// runners that verifiably have no worker.
func TestReconcile_BusyTimeout(t *testing.T) {
	for name, c := range map[string]struct {
		setup   func(*liveRig)
		stopped bool
	}{
		"flag only":                     {func(*liveRig) {}, false},
		"no worker":                     {func(l *liveRig) { l.d.known = true }, true},
		"no worker, job stuck":          {func(l *liveRig) { l.d.known = true; l.onJob(1) }, true},
		"worker, no such job listed":    {func(l *liveRig) { l.d.active, l.d.known = true, true }, false},
		"worker, job stuck":             {func(l *liveRig) { l.d.active, l.d.known = true, true; l.onJob(1) }, false},
		"worker, jobs unlisted":         {func(l *liveRig) { l.d.active, l.d.known = true, true; l.jobs = nil }, false},
		"no probe, job stuck":           {func(l *liveRig) { l.onJob(1) }, false},
		"no probe, job, listing failed": {func(l *liveRig) { l.jobs = nil }, false},
	} {
		l := newLiveRig()
		l.reg = &Registration{Status: "online", Busy: true}
		c.setup(l)
		l.after(0)
		if l.after(7200*time.Second) || l.after(time.Second) || l.after(staleAfter-1) {
			t.Errorf("%s: stopped before the worker was gone for long", name)
		}
		if got := l.after(1); got != c.stopped {
			t.Errorf("%s: stopped=%v; %v", name, got, l.logs)
		}
		if !c.stopped && !l.survives(12*time.Hour) {
			t.Errorf("%s: stopped in the end; %v", name, l.logs)
		}
	}
	l := newLiveRig()
	l.reg, l.d.known = &Registration{Status: "online", Busy: true}, true
	l.onJob(1)
	l.after(0)
	l.onJob(2)
	l.after(time.Hour)
	if l.after(time.Hour+time.Second) || l.after(time.Hour-time.Second) {
		t.Error("the job moved on 2 h ago, at the limit")
	}
	if !l.after(time.Second) {
		t.Error("the job is stuck and has no worker")
	}
}

func TestProbe_IsBoundedCachedAndSparing(t *testing.T) {
	l := newLiveRig()
	l.reg = &Registration{Status: "online"}
	l.after(0)
	l.after(600 * time.Second)
	if l.d.probes != 0 {
		t.Fatal("runners nobody wants to stop are not probed")
	}
	l.d.active, l.d.known = true, true
	l.after(time.Second)
	l.after(probeTTL - time.Second)
	if l.d.probes != 1 {
		t.Fatalf("%d probes, want 1", l.d.probes)
	}
	l.after(time.Second)
	if l.d.probes != 2 {
		t.Fatalf("%d probes, want 2", l.d.probes)
	}
	// A probe that hangs is given up on and says nothing.
	l.d.hang, l.probeTimeout = true, 10*time.Millisecond
	l.after(time.Minute)
	if w := l.workers["runzero-x"]; w.known || w.active {
		t.Fatalf("%+v", w)
	}
}

func TestWorking(t *testing.T) {
	ctx := context.Background()
	l := newLiveRig()
	l.reg = &Registration{Status: "online"}
	l.after(0)
	if why := l.MayBeWorking(ctx, l.runner); !strings.Contains(why, "could not be looked for") {
		t.Fatalf("nobody could look, but %q", why)
	}
	l.d.known = true
	l.clock = l.clock.Add(probeTTL)
	if why := l.MayBeWorking(ctx, l.runner); why != "" {
		t.Fatalf("idle, but %q", why)
	}
	l.onJob(1)
	l.after(time.Minute)
	if why := l.MayBeWorking(ctx, l.runner); !strings.Contains(why, "job #7") || l.EvictIdle(ctx, l.runner) {
		t.Fatalf("%q", why)
	}
	l.jobs = []state.QueuedJob{}
	l.d.active, l.d.known = true, true
	l.after(time.Second)
	l.clock = l.clock.Add(probeTTL)
	if why := l.MayBeWorking(ctx, l.runner); !strings.Contains(why, "worker") || l.EvictIdle(ctx, l.runner) || len(l.d.stopped) != 0 {
		t.Fatalf("%q %v", why, l.d.stopped)
	}
	l.d.active = false
	l.clock = l.clock.Add(probeTTL)
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	l.ghClient = github.NewClient("t", srv.URL, srv.Client())
	if l.EvictIdle(ctx, l.runner) {
		t.Fatal("it could not be deregistered, so it may have a job")
	}
	l.ghClient = nil
	if !l.EvictIdle(ctx, l.runner) {
		t.Fatal("the job is over")
	}
}

func TestReconcile_ForgetsGoneRunners(t *testing.T) {
	l := newLiveRig()
	l.after(0)
	l.after(181 * time.Second)
	if len(l.goneSince) != 1 || len(l.workers) != 1 {
		t.Fatalf("%v %v", l.goneSince, l.workers)
	}
	l.ReconcileLocalRunners(context.Background(), nil, nil, nil, 0, 0)
	if len(l.goneSince) != 0 || len(l.workers) != 0 {
		t.Errorf("%v %v", l.goneSince, l.workers)
	}
}

func TestObserveJobs_ForgetsOldJobsAndVetoes(t *testing.T) {
	l := newLiveRig()
	l.onJob(1)
	l.after(0)
	l.vetoed("a", "why")
	l.vetoed("a", "why")
	if len(l.logs) != 1 {
		t.Fatalf("%v", l.logs)
	}
	l.clock = l.clock.Add(recoveryWindow)
	l.ObserveJobs(nil, nil)
	if len(l.held) != 1 || len(l.vetoes) != 1 {
		t.Error("forgotten too early")
	}
	l.clock = l.clock.Add(1)
	l.ObserveJobs(nil, nil)
	if len(l.held) != 0 || len(l.vetoes) != 0 {
		t.Error("never forgotten")
	}
}

func TestRecoverStaleJobs_OnlyWhenTheRunnerIsGoneFromThisHost(t *testing.T) {
	for name, c := range map[string]struct {
		setup  func(*staleRig, *liveDriver)
		cancel bool
	}{
		"gone": {func(*staleRig, *liveDriver) {}, true},
		"exited": {func(_ *staleRig, d *liveDriver) {
			d.listed = []state.RunnerInfo{{Name: "runzero-dead", State: "exited"}}
		}, true},
		"still there": {func(_ *staleRig, d *liveDriver) {
			d.listed = []state.RunnerInfo{{Name: "runzero-dead", State: "running"}}
		}, false},
		"cannot tell":     {func(_ *staleRig, d *liveDriver) { d.listErr = errors.New("docker hangs") }, false},
		"no driver":       {func(s *staleRig, _ *liveDriver) { s.driver = nil }, true},
		"listing failing": {func(s *staleRig, _ *liveDriver) { s.runners = "" }, false},
	} {
		s, d := newStaleRig(t), &liveDriver{}
		s.driver = d
		c.setup(s, d)
		s.pass(0, true)
		s.pass(staleAfter, true)
		s.pass(staleAfter, true)
		if got := s.cancels() == 1; got != c.cancel {
			t.Errorf("%s: cancelled=%v %v", name, got, s.logs)
		}
		if vetoed := strings.Contains(strings.Join(s.logs, "\n"), "Not cancelling"); vetoed && len(s.logs) != 1 {
			t.Errorf("%s: %v", name, s.logs)
		}
	}
	// An online reading or a veto is undone by proof: once it is gone, it is recovered.
	s, d := newStaleRig(t), &liveDriver{listErr: errors.New("busy")}
	s.driver = d
	s.pass(0, true)
	s.pass(staleAfter, true)
	d.listErr = nil
	if s.pass(1, true) == "" || s.cancels() != 1 {
		t.Error("never recovered")
	}
}

// Steps that complete prove a runner alive, also one this host cannot see.
func TestRecoverStaleJobs_AMovingJobIsAlive(t *testing.T) {
	s := newStaleRig(t)
	job := state.QueuedJob{ID: 1, RunID: 55, Repo: "o/r", Status: "in_progress", RunnerName: &s.runnerRef, RunAttempt: &s.attempt}
	pass := func(d time.Duration) string {
		s.clock = s.clock.Add(d)
		s.ObserveJobs(map[string][]state.QueuedJob{"o/r": {job}}, nil)
		return s.RecoverStaleJobs(context.Background(), nil, []state.QueuedJob{job})[1]
	}
	pass(0)
	step := "test"
	job.CurrentStep = &step
	for _, d := range []time.Duration{time.Minute, time.Minute, time.Minute - 1} {
		if pass(d) != "" {
			t.Fatalf("%v", s.logs)
		}
	}
	if pass(1) == "" {
		t.Fatal("it stopped moving")
	}
}

// Another run-zero host's runner is absent here by nature, which says nothing
// about it: its own host recovers its jobs.
func TestRecoverStaleJobs_LeavesRunnersItNeverHostedAlone(t *testing.T) {
	for name, c := range map[string]struct {
		host   func(*staleRig)
		cancel bool
	}{
		"never here": {func(*staleRig) {}, false},
		"spawned":    {func(s *staleRig) { s.NoteHosted(state.RunnerInfo{Name: "runzero-other"}) }, true},
		"listed": {func(s *staleRig) {
			s.RecoverStaleJobs(context.Background(), []state.RunnerInfo{{Name: "runzero-other"}}, nil)
		}, true},
		"reconciled": {func(s *staleRig) {
			s.Reconcile(context.Background(), []state.RunnerInfo{{Name: "runzero-other", TargetRepo: "o/r"}}, 0)
		}, true},
	} {
		s := newStaleRig(t)
		s.runnerRef = "runzero-other"
		c.host(s)
		for range 30 { // an hour
			s.pass(staleAfter, true)
		}
		if got := s.cancels() == 1; got != c.cancel {
			t.Errorf("%s: cancelled=%v; %v", name, got, s.logs)
		}
	}
}

// A runner that dies while the daemon is down is still known to be ours.
func TestHostedRunnersSurviveARestart(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "state", "hosted.json")
	s := newStaleRig(t)
	if err := s.LoadHosted(file); err != nil {
		t.Fatal(err)
	}
	s.runnerRef = "runzero-other"
	s.NoteHosted(state.RunnerInfo{Name: "runzero-other", Backend: "orbstack"})
	restart := func() {
		old := s.Reaper
		s.Reaper = NewReaper(old.driver, old.ghClient, Timeouts{})
		s.Now, s.Logf = old.Now, old.Logf
		if err := s.LoadHosted(file); err != nil {
			t.Fatal(err)
		}
	}
	restart()
	if s.hosted["runzero-other"].Backend != "orbstack" {
		t.Fatalf("%+v", s.hosted)
	}
	s.pass(0, true)
	if s.pass(staleAfter, true) == "" || s.cancels() != 1 {
		t.Fatalf("not recovered: %v", s.logs)
	}
	// It is remembered while GitHub lists a job on it, and for hostedFor after.
	s.pass(hostedFor, true)
	s.pass(hostedFor, false)
	s.ObserveJobs(nil, nil)
	restart()
	if len(s.hosted) != 1 {
		t.Fatal("forgotten too early")
	}
	s.pass(hostedFor+1, false)
	s.ObserveJobs(nil, nil)
	restart()
	if len(s.hosted) != 0 {
		t.Fatal("never forgotten")
	}
	for content, wantErr := range map[string]bool{"{": true, "null": false, `{"runzero-a":{"backend":"docker"}}`: false} {
		_ = os.WriteFile(file, []byte(content), 0o600)
		if err := s.LoadHosted(file); (err != nil) != wantErr {
			t.Errorf("%s: %v", content, err)
		}
		s.NoteHosted(state.RunnerInfo{Name: "runzero-b"}) // must not panic
	}
	if s.LoadHosted(dir) == nil {
		t.Error("a directory is not a state file")
	}
	_ = os.WriteFile(filepath.Join(dir, "f"), nil, 0o600)
	s = newStaleRig(t)
	s.hostedFile = filepath.Join(dir, "f", "hosted.json")
	s.NoteHosted(state.RunnerInfo{Name: "runzero-c"})
	s.NoteHosted(state.RunnerInfo{Name: "runzero-d"})
	if len(s.logs) != 1 || !strings.Contains(s.logs[0], "Could not save") {
		t.Errorf("must be logged once: %v", s.logs)
	}
	now := time.Now()
	s = newStaleRig(t)
	s.hostedFile = file
	s.NoteHosted(state.RunnerInfo{Name: "runzero-e"})
	_ = os.Chtimes(file, now.Add(-time.Hour), now.Add(-time.Hour))
	s.NoteHosted(state.RunnerInfo{Name: "runzero-e"})
	if info, err := os.Stat(file); err != nil || now.Sub(info.ModTime()) < time.Minute {
		t.Error("written without a change")
	}
}

func TestCleanOfflineRunners_KeepsRegistrationsOfRunnersThatMayLive(t *testing.T) {
	for name, c := range map[string]struct {
		d       *liveDriver
		hosted  bool
		deletes int
	}{
		"gone":        {&liveDriver{}, true, 1},
		"still there": {&liveDriver{listed: []state.RunnerInfo{{Name: "runzero-z", State: "running"}}}, true, 0},
		"cannot tell": {&liveDriver{listErr: errors.New("hangs")}, true, 0},
		"other host":  {&liveDriver{}, false, 0},
	} {
		deletes, status := 0, "online"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				deletes++
				return
			}
			_, _ = fmt.Fprintf(w, `{"runners":[{"id":9,"name":"runzero-z","status":%q}]}`, status)
		}))
		r := NewReaper(c.d, github.NewClient("t", srv.URL, srv.Client()), Timeouts{})
		now := time.Unix(1e9, 0)
		r.Now = func() time.Time { return now }
		local := []state.RunnerInfo{{Name: "runzero-other", TargetRepo: "o/r"}}
		if c.hosted {
			r.NoteHosted(state.RunnerInfo{Name: "runzero-z"})
		}
		status = "offline"
		r.Reconcile(context.Background(), local, 0)
		now = now.Add(staleAfter)
		r.Reconcile(context.Background(), local, 0)
		if deletes != c.deletes {
			t.Errorf("%s: %d deletes, want %d", name, deletes, c.deletes)
		}
		srv.Close()
	}
}

// On a Linux host a container's emulator is a host process: pkill would hit the
// one a job is using. It takes proof that no runner is executing a job.
func TestReapOrphanedEmulators_NeedsProofThatNoJobRuns(t *testing.T) {
	for name, c := range map[string]struct {
		setup  func(*liveRig)
		killed bool
	}{
		"all idle":         {func(*liveRig) {}, true},
		"busy":             {func(l *liveRig) { l.reg = &Registration{Status: "online", Busy: true} }, false},
		"job":              {func(l *liveRig) { l.onJob(1) }, false},
		"another's job":    {func(l *liveRig) { l.onJob(1); l.runner.Name = "runzero-y" }, false},
		"job, none local":  {func(l *liveRig) { l.onJob(1); l.runner.Name = "" }, false},
		"worker":           {func(l *liveRig) { l.d.active = true }, false},
		"no probe":         {func(l *liveRig) { l.d.known = false }, false},
		"jobs unlisted":    {func(l *liveRig) { l.jobs = nil }, false},
		"some unlisted":    {func(l *liveRig) { l.partial = true }, false},
		"nothing left":     {func(l *liveRig) { l.noEmulators = true }, false},
		"an android job":   {func(l *liveRig) { l.runner.Name = "runzero-Android-x" }, false},
		"no runner at all": {func(l *liveRig) { l.runner.Name = "" }, true},
	} {
		l, ex := newLiveRig(), &mockCmdExecutor{}
		l.d.known = true
		c.setup(l)
		ex.runFunc = func(_ context.Context, cmd string, _ ...string) ([]byte, error) {
			if cmd == "pgrep" && l.noEmulators {
				return nil, errors.New("exit status 1")
			}
			return nil, nil
		}
		l.SetExecutor(ex)
		l.after(0)
		probes := l.d.probes
		runners := []state.RunnerInfo{l.runner}
		if l.runner.Name == "" {
			runners = nil
		}
		if err := l.ReapOrphanedEmulators(context.Background(), runners); err != nil {
			t.Fatal(err)
		}
		if got := slices.ContainsFunc(ex.calls, func(c []string) bool { return c[0] == "pkill" }); got != c.killed {
			t.Errorf("%s: emulators killed: %v", name, got)
		}
		if l.noEmulators && l.d.probes != probes {
			t.Error("runners are looked into although there is no emulator")
		}
	}
}

// A short busy timeout does not shorten the time without any evidence.
func TestReconcile_NoEvidenceHorizonIsFixed(t *testing.T) {
	l := newLiveRig()
	l.timeouts.BusySeconds = 600
	l.after(0)
	if l.after(noEvidenceAfter) {
		t.Error("stopped at the limit")
	}
	if !l.after(time.Second) {
		t.Error("never stopped")
	}
}

// Several runners are looked into and stopped one after the other: the look that
// justifies a stop must be the last thing before it.
func TestReconcile_LooksAgainRightBeforeEveryStop(t *testing.T) {
	for name, reg := range map[string]*Registration{
		"missing": nil, "offline": {Status: "offline"}, "zombie": {Status: "offline", Busy: true}, "idle": {Status: "online"}, "busy": {Status: "online", Busy: true},
	} {
		for _, picksUp := range []bool{false, true} {
			l := newLiveRig()
			l.reg, l.d.known = reg, true
			l.after(0)
			l.after(7201 * time.Second)
			if len(l.d.stopped) != 0 {
				l = newLiveRig()
				l.reg, l.d.known = reg, true
				l.after(0)
			}
			first := l.d.probes + 1
			l.d.onProbe = func(n int) { l.d.active = picksUp && n > first }
			if got := l.after(7201 * time.Second); got == picksUp {
				t.Errorf("%s, job picked up in between %v: stopped %v", name, picksUp, got)
			}
		}
	}
	l := newLiveRig()
	l.reg, l.d.known = &Registration{Status: "online"}, true
	l.after(0)
	_ = l.MayBeWorking(context.Background(), l.runner)
	l.d.active = true
	if l.EvictIdle(context.Background(), l.runner) {
		t.Error("evicted on an old look")
	}
}

// GitHub refuses to deregister a runner that executes a job.
func TestReconcile_OfflineRunnerIsDeregisteredBeforeItIsStopped(t *testing.T) {
	for name, c := range map[string]struct {
		known   bool
		code    int
		after   time.Duration
		stopped bool
	}{
		"accepted":                      {true, 204, 181 * time.Second, true},
		"refused":                       {true, 422, 181 * time.Second, false},
		"refused, long without worker":  {true, 422, 181*time.Second + staleAfter, true},
		"no probe, refused":             {false, 422, 5 * time.Hour, false},
		"no probe, accepted eventually": {false, 204, 5 * time.Hour, true},
	} {
		l := newLiveRig()
		deletes, stoppedAtDelete := 0, 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if deletes == 0 {
				stoppedAtDelete = len(l.d.stopped)
			}
			deletes++
			w.WriteHeader(c.code)
		}))
		l.ghClient = github.NewClient("t", srv.URL, srv.Client())
		l.reg, l.d.known = &Registration{ID: 9, Status: "offline"}, c.known
		l.after(0)
		stopped := false
		for d := time.Duration(0); d < c.after && !stopped; d += time.Second {
			stopped = l.after(time.Second)
		}
		if stopped != c.stopped || stoppedAtDelete != 0 || deletes == 0 {
			t.Errorf("%s: stopped %v, %d deletes, %d stopped before; %v", name, stopped, deletes, stoppedAtDelete, l.logs)
		}
		if limit := int(c.after/staleAfter) + 1; deletes > limit {
			t.Errorf("%s: asked GitHub %d times, want at most %d", name, deletes, limit)
		}
		srv.Close()
	}
}
