package reaper

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/el-j/run-zero/pkg/github"
	"github.com/el-j/run-zero/pkg/state"
)

// staleRig scripts GitHub for one job in progress on runner runzero-dead of o/r.
type staleRig struct {
	*Reaper
	runners   string // registration listing; "" fails
	run       string // GET run body; "" fails
	cancel    int    // status codes
	rerun     int
	calls     map[string]int
	logs      []string
	clock     time.Time
	runnerRef string
	attempt   int
	siblings  []state.QueuedJob
	onCancel  func()
	listed    []state.QueuedJob                         // the jobs of the last pass
	fresh     func([]state.QueuedJob) []state.QueuedJob // changes them for a look at the run alone
	jobTotal  int                                       // more than are served: the listing is truncated
}

func newStaleRig(t *testing.T) *staleRig {
	s := &staleRig{runners: `[]`, cancel: 202, rerun: 201, calls: map[string]int{}, clock: time.Unix(1e9, 0), runnerRef: "runzero-dead", attempt: 1,
		run: `{"status":"completed","conclusion":"cancelled","run_attempt":1}`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls[r.Method+" "+r.URL.Path]++
		body := ""
		switch {
		case strings.HasSuffix(r.URL.Path, "/cancel"):
			if s.onCancel != nil {
				s.onCancel()
			}
			w.WriteHeader(s.cancel)
			return
		case strings.HasSuffix(r.URL.Path, "/rerun-failed-jobs"):
			w.WriteHeader(s.rerun)
			return
		case strings.HasSuffix(r.URL.Path, "/runners"):
			if s.runners != "" {
				body = `{"runners":` + s.runners + `}`
			}
		case strings.HasSuffix(r.URL.Path, "/runs/55/jobs"):
			if body = `{"jobs":[]}`; r.URL.Query().Get("page") == "1" {
				body = s.runJobs()
			}
		case strings.HasSuffix(r.URL.Path, "/runs/55"):
			body = s.run
		}
		if body == "" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	s.Reaper = NewReaper(&mockDriver{}, github.NewClient("t", srv.URL, srv.Client()), Timeouts{})
	s.Now = func() time.Time { return s.clock }
	s.Logf = func(f string, a ...any) { s.logs = append(s.logs, fmt.Sprintf(f, a...)) }
	hostZombies(s.Reaper)
	return s
}

// runJobs is GitHub's answer when asked for the jobs of run 55, "" to fail.
func (s *staleRig) runJobs() string {
	jobs := slices.Clone(s.listed)
	if s.fresh != nil {
		if jobs = s.fresh(jobs); jobs == nil {
			return ""
		}
	}
	jobs = slices.DeleteFunc(jobs, func(j state.QueuedJob) bool { return j.RunID != 55 })
	data, _ := json.Marshal(map[string]any{"total_count": max(s.jobTotal, len(jobs)), "jobs": jobs})
	return string(data)
}

// pass runs one recovery pass after d, with the job in progress or gone.
func (s *staleRig) pass(d time.Duration, inProgress bool, local ...state.RunnerInfo) string {
	s.clock = s.clock.Add(d)
	var jobs []state.QueuedJob
	if inProgress {
		jobs = []state.QueuedJob{{ID: 1, RunID: 55, Name: "build", Repo: "o/r", Status: "in_progress", RunnerName: &s.runnerRef, RunAttempt: &s.attempt}}
		jobs = append(jobs, s.siblings...)
	}
	s.listed = jobs
	return s.RecoverStaleJobs(context.Background(), local, jobs)[1]
}

func (s *staleRig) cancels() int { return s.calls["POST /repos/o/r/actions/runs/55/cancel"] }
func (s *staleRig) reruns() int  { return s.calls["POST /repos/o/r/actions/runs/55/rerun-failed-jobs"] }
func (s *staleRig) lastLog() string {
	if len(s.logs) == 0 {
		return ""
	}
	return s.logs[len(s.logs)-1]
}

func TestRecoverStaleJobs_CancelsThenRerunsOnce(t *testing.T) {
	s := newStaleRig(t)
	if s.pass(0, true) != "" || s.pass(staleAfter-1, true) != "" || s.cancels() != 0 {
		t.Fatalf("too early: %v", s.calls)
	}
	if got := s.pass(1, true); !strings.Contains(got, "will be re-run") || s.cancels() != 1 {
		t.Fatalf("%q %v", got, s.calls)
	}
	if got := s.pass(staleAfter, true); got == "" || s.cancels() != 1 || s.reruns() != 0 {
		t.Fatalf("%q %v", got, s.calls)
	}
	s.run = `{"status":"in_progress"}`
	s.pass(1, false)
	s.run = ""
	s.pass(1, false)
	if s.reruns() != 0 {
		t.Fatal("re-run before the run completed")
	}
	s.run = `{"status":"completed","conclusion":"cancelled","run_attempt":1}`
	s.pass(1, false)
	s.pass(1, false)
	if s.reruns() != 1 || !strings.Contains(s.lastLog(), "Re-running the failed jobs of run #55") {
		t.Fatalf("%v %v", s.calls, s.logs)
	}
}

func TestRecoverStaleJobs_LeavesLiveAndForeignRunnersAlone(t *testing.T) {
	full := make([]string, fullRunnerPage)
	for i := range full {
		full[i] = fmt.Sprintf(`{"name":"r%d","status":"online"}`, i)
	}
	for name, c := range map[string]struct {
		setup func(*staleRig)
		local []state.RunnerInfo
	}{
		"local":          {func(*staleRig) {}, []state.RunnerInfo{{Name: "runzero-dead"}}},
		"online":         {func(s *staleRig) { s.runners = `[{"name":"runzero-dead","status":"online"}]` }, nil},
		"unreadable":     {func(s *staleRig) { s.runners = "" }, nil},
		"truncated page": {func(s *staleRig) { s.runners = "[" + strings.Join(full, ",") + "]" }, nil},
		"not ours":       {func(s *staleRig) { s.runnerRef = "GitHub Actions 1" }, nil},
	} {
		s := newStaleRig(t)
		c.setup(s)
		s.pass(0, true, c.local...)
		if got := s.pass(staleAfter, true, c.local...); got != "" || s.cancels() != 0 {
			t.Errorf("%s: %q, %v", name, got, s.calls)
		}
	}
	// An online reading restarts the wait.
	s := newStaleRig(t)
	s.runners = `[{"name":"runzero-dead","status":"online"}]`
	s.pass(0, true)
	s.pass(staleAfter, true)
	s.runners = `[{"name":"runzero-dead","status":"offline"}]`
	if s.pass(staleAfter, true) != "" || s.pass(staleAfter-1, true) != "" || s.pass(1, true) == "" {
		t.Error("a runner is stale once GitHub has called it offline for staleAfter")
	}
	// While online it is not listed again on every pass.
	s = newStaleRig(t)
	s.runners = `[{"name":"runzero-dead","status":"online"}]`
	s.pass(0, true)
	s.pass(staleAfter-1, true)
	if n := s.calls["GET /repos/o/r/actions/runners"]; n != 1 {
		t.Errorf("%d listings, want 1", n)
	}
	s.pass(1, true)
	if n := s.calls["GET /repos/o/r/actions/runners"]; n != 2 {
		t.Errorf("%d listings, want 2", n)
	}
	if NewReaper(nil, nil, Timeouts{}).RecoverStaleJobs(context.Background(), nil, nil) != nil {
		t.Error("no GitHub client, nothing to say")
	}
}

func TestRecoverStaleJobs_CancelDenied(t *testing.T) {
	s := newStaleRig(t)
	s.cancel = http.StatusForbidden
	s.pass(0, true)
	got := s.pass(staleAfter, true)
	s.pass(staleAfter-1, true)
	if !strings.Contains(got, "could not be cancelled") || s.cancels() != 1 || !strings.Contains(s.lastLog(), "Could not cancel run #55") {
		t.Fatalf("%q %v %v", got, s.calls, s.logs)
	}
	s.pass(1, true)
	if s.cancels() != 2 {
		t.Fatal("the cancel is retried after a pause")
	}
	// The user cancelled it instead: their decision stands.
	s.pass(1, false)
	if s.reruns() != 0 {
		t.Fatal("re-ran a run the user cancelled")
	}
}

func TestRecoverStaleJobs_WhenNotToRerun(t *testing.T) {
	for run, attempt := range map[string]int{
		`{"status":"completed","conclusion":"success","run_attempt":1}`:   1,
		`{"status":"completed","conclusion":"cancelled","run_attempt":2}`: 1,
		`{"status":"completed","conclusion":"cancelled","run_attempt":3}`: 3,
	} {
		s := newStaleRig(t)
		s.run, s.attempt = run, attempt
		s.pass(0, true)
		got := s.pass(staleAfter, true)
		s.pass(1, false)
		if s.reruns() != 0 || len(s.recoveries) != 0 {
			t.Errorf("%s: re-run or still pending", run)
		}
		if limit := strings.Contains(got, "not re-run after 3 attempts"); limit != (attempt == 3) {
			t.Errorf("%s: %q", run, got)
		}
	}
	s := newStaleRig(t)
	s.attempt, s.run = 2, `{"status":"completed","conclusion":"failure","run_attempt":2}`
	s.rerun = http.StatusForbidden
	s.pass(0, true)
	s.pass(staleAfter, true)
	s.pass(1, false)
	if s.reruns() != 1 || !strings.Contains(s.lastLog(), "Could not re-run") {
		t.Fatalf("%v %v", s.calls, s.logs)
	}
}

// A re-run GitHub fails to start is tried again, after a pause, for as long as
// the recovery lasts; until then it stays on file.
func TestRecoverStaleJobs_RetriesAFailedRerun(t *testing.T) {
	lost := func(t *testing.T, run string) *staleRig {
		s := newStaleRig(t)
		if err := s.LoadRecoveries(filepath.Join(t.TempDir(), "recoveries.json")); err != nil {
			t.Fatal(err)
		}
		s.run, s.rerun = run, http.StatusBadGateway
		s.pass(0, true)
		s.pass(staleAfter, true)
		s.pass(1, false)
		if data, _ := os.ReadFile(s.recoveryFile); s.reruns() != 1 || !strings.Contains(string(data), `"55"`) {
			t.Fatalf("not kept: %v %s", s.calls, data)
		}
		return s
	}
	const cancelled = `{"status":"completed","conclusion":"cancelled","run_attempt":1}`

	s := lost(t, cancelled)
	s.rerun = http.StatusCreated
	s.pass(staleAfter-1, false)
	if s.reruns() != 1 {
		t.Fatal("retried without a pause")
	}
	s.pass(1, false)
	s.pass(staleAfter, false)
	if s.reruns() != 2 || len(s.recoveries) != 0 || !strings.Contains(s.lastLog(), "Re-running the failed jobs of run #55") {
		t.Fatalf("%v %v", s.calls, s.logs)
	}

	// GitHub started the re-run although it answered with an error.
	s = lost(t, cancelled)
	s.run = `{"status":"in_progress","run_attempt":2}`
	s.runners, s.runnerRef, s.attempt = `[{"name":"runzero-new","status":"online"}]`, "runzero-new", 2
	s.pass(staleAfter, true)
	if s.reruns() != 1 || len(s.recoveries) != 0 {
		t.Fatalf("%v %v", s.calls, s.recoveries)
	}

	// GitHub still shows the attempt that lost its runner as running.
	s = lost(t, cancelled)
	s.run = `{"status":"in_progress","run_attempt":1}`
	if s.pass(staleAfter, true); s.reruns() != 1 {
		t.Fatal("asked for a re-run of a run that is still going")
	}

	// It never works: also when the run ended without having been cancelled.
	for _, denied := range []bool{false, true} {
		s = lost(t, cancelled)
		s.recoveries[55].Cancelled = !denied
		s.run = `{"status":"completed","conclusion":"failure","run_attempt":1}`
		for range recoveryWindow / staleAfter {
			s.pass(staleAfter, false)
		}
		if n := s.reruns(); n < 25 || len(s.recoveries) != 0 || !strings.Contains(s.lastLog(), "did not finish in time; re-run it from the dashboard") {
			t.Fatalf("%d re-runs, %v", n, s.logs)
		}
	}
}

func TestRecoverStaleJobs_GivesUpEventually(t *testing.T) {
	s := newStaleRig(t)
	s.run = `{"status":"in_progress"}`
	s.pass(0, true)
	s.pass(staleAfter, true)
	s.pass(recoveryWindow, false)
	if len(s.recoveries) != 1 {
		t.Fatal("gave up too early")
	}
	s.pass(1, false)
	if len(s.recoveries) != 0 || !strings.Contains(s.lastLog(), "did not finish in time") {
		t.Fatalf("%v", s.logs)
	}
}

func TestObserveAndEvictIdle(t *testing.T) {
	r := NewReaper(&mockDriver{}, nil, Timeouts{})
	online, busy, offline := &Registration{Status: "online"}, &Registration{Status: "online", Busy: true}, &Registration{Status: "offline"}
	for i, step := range []struct {
		reg        *Registration
		conclusive bool
		now, idle  float64
	}{
		{online, true, 100, 0}, {online, true, 110, 10}, {nil, false, 115, 0}, {online, true, 120, 20},
		{busy, true, 130, 0}, {online, true, 140, 0}, {online, true, 145, 5}, {offline, true, 150, 0}, {online, true, 160, 0},
		{nil, true, 170, 0}, {online, true, 180, 0},
	} {
		if got, _ := r.observe("a", step.reg, step.conclusive, step.now); got != step.idle {
			t.Errorf("step %d: idle %v, want %v", i, got, step.idle)
		}
	}
	runner := state.RunnerInfo{ID: "a", Name: "a"}
	ctx := context.Background()
	for _, reg := range []*Registration{busy, offline} {
		r.observe("a", reg, true, 200)
		if r.EvictIdle(ctx, runner) {
			t.Errorf("evicted %+v", reg)
		}
	}
	r.observe("a", busy, true, 201)
	if r.SteadilyBusy("a") {
		t.Error("one busy pass is not steady")
	}
	r.observe("a", busy, true, 202)
	if !r.SteadilyBusy("a") {
		t.Error("two busy passes are")
	}
	r.observe("a", online, true, 203)
	if reg, ok := r.Registration("a"); !ok || reg.Busy || !r.EvictIdle(ctx, runner) || r.EvictIdle(ctx, runner) {
		t.Error("an idle runner is evicted, once")
	}
}

func TestReconcile_IdleRunnerIsDeregisteredBeforeItIsStopped(t *testing.T) {
	code := http.StatusUnprocessableEntity
	deletes := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes++
			w.WriteHeader(code)
			return
		}
		_, _ = w.Write([]byte(`{"runners":[{"id":7,"name":"runzero-a","status":"online"},{"id":8,"name":"runzero-b","status":"online"}]}`))
	}))
	defer srv.Close()
	d := &mockDriver{}
	r := NewReaper(d, github.NewClient("t", srv.URL, srv.Client()), Timeouts{IdleSeconds: 60})
	r.SetExecutor(&mockCmdExecutor{})
	now := time.Now()
	r.Now = func() time.Time { return now }
	job := int64(1)
	// The standby exemption is for runners without a job of their own only.
	runners := []state.RunnerInfo{{ID: "a", Name: "runzero-a", TargetRepo: "o/r", JobID: &job}, {ID: "b", Name: "runzero-b", TargetRepo: "o/r"}}
	r.Reconcile(context.Background(), runners, 1)
	now = now.Add(61 * time.Second)
	if got := r.Reconcile(context.Background(), runners, 1); len(got) != 0 || len(d.stopped) != 0 || deletes != 1 {
		t.Fatalf("GitHub refused, so the runner is busy: reaped %v, stopped %v, %d deletes", got, d.stopped, deletes)
	}
	code = http.StatusNoContent
	if got := r.Reconcile(context.Background(), runners, 1); len(got) != 1 || got[0] != "a" || deletes != 2 {
		t.Fatalf("reaped %v with %d deletes", got, deletes)
	}
	r.Reconcile(context.Background(), runners[1:], 1)
	if _, ok := r.Registration("runzero-a"); ok {
		t.Fatal("gone runner still remembered")
	}
}

// Cancelling a run would kill its healthy jobs, so it waits for them.
func TestRecoverStaleJobs_HoldsTheCancelForLiveSiblings(t *testing.T) {
	hosted, remote, localName, dead := "GitHub Actions 3", "runzero-remote", "runzero-local", "runzero-dead2"
	job := func(name *string) state.QueuedJob {
		return state.QueuedJob{ID: 2, RunID: 55, Repo: "o/r", Status: "in_progress", RunnerName: name}
	}
	local := state.RunnerInfo{Name: localName}
	for name, sibling := range map[string]state.QueuedJob{"hosted": job(&hosted), "other host": job(&remote), "local": job(&localName), "unnamed": job(nil)} {
		s := newStaleRig(t)
		s.runners = `[{"name":"runzero-remote","status":"online"}]`
		s.siblings = []state.QueuedJob{sibling}
		s.pass(0, true, local)
		if got := s.pass(staleAfter, true, local); !strings.Contains(got, "waiting for the run's other jobs") || s.cancels() != 0 {
			t.Fatalf("%s: %q, %d cancels", name, got, s.cancels())
		}
		s.pass(recoveryWindow+1, true, local) // a long sibling does not make it give up
		// GitHub fails the lost job itself and the run ends: its failed jobs are re-run.
		s.run = `{"status":"completed","conclusion":"failure","run_attempt":1}`
		s.pass(1, false)
		if s.cancels() != 0 || s.reruns() != 1 {
			t.Fatalf("%s: %v", name, s.calls)
		}
	}
	// Siblings that are queued, done with, in other runs or equally lost do not hold it.
	other := job(&hosted)
	other.RunID = 56
	queued := job(nil)
	queued.Status = "queued"
	s := newStaleRig(t)
	s.siblings = []state.QueuedJob{other, queued, job(&dead)}
	s.pass(0, true)
	s.pass(staleAfter, true)
	if s.cancels() != 1 {
		t.Fatalf("cancelled %d times", s.cancels())
	}
	// Once the sibling is over the held cancel goes out.
	s = newStaleRig(t)
	s.siblings = []state.QueuedJob{job(&hosted)}
	s.pass(0, true)
	s.pass(staleAfter, true)
	s.siblings = nil
	s.pass(1, true)
	if s.cancels() != 1 {
		t.Fatal("held cancel never sent")
	}
}

func TestRecoverStaleJobs_ForgetsARunnerThatComesBack(t *testing.T) {
	s := newStaleRig(t)
	hosted := "GitHub Actions 3"
	s.siblings = []state.QueuedJob{{ID: 2, RunID: 55, Repo: "o/r", Status: "in_progress", RunnerName: &hosted}}
	s.pass(0, true)
	s.pass(staleAfter, true)
	s.runners = `[{"name":"runzero-dead","status":"online"}]`
	if got := s.pass(1, true); got != "" {
		t.Fatalf("still stale: %q", got)
	}
	s.run = `{"status":"completed","conclusion":"failure","run_attempt":1}`
	s.pass(1, false)
	if s.reruns() != 0 {
		t.Fatal("re-ran a run whose failure has nothing to do with a lost runner")
	}
}

func TestReconcile_OfflineBlipOfALiveLocalRunnerIsHarmless(t *testing.T) {
	gh, calls := zombieGitHub(t, http.StatusAccepted, 0)
	d := &liveDriver{known: true} // no worker process
	r := NewReaper(d, gh, Timeouts{IdleSeconds: 600, UnregisteredSeconds: 180, BusySeconds: 7200})
	r.SetExecutor(&mockCmdExecutor{})
	now := time.Now()
	r.Now = func() time.Time { return now }
	created := now.Add(-time.Hour).UTC().Format(time.RFC3339)
	local := []state.RunnerInfo{{ID: "x", Name: "runzero-zombie", TargetRepo: "o/z", CreatedAt: &created}}
	r.Reconcile(context.Background(), local, 0)
	now = now.Add(staleAfter)
	r.Reconcile(context.Background(), local, 0)
	for _, c := range *calls {
		if strings.HasSuffix(c, "/cancel") || strings.HasPrefix(c, "DELETE") {
			t.Errorf("%s while the runner is alive locally", c)
		}
	}
	if len(d.stopped) != 0 {
		t.Error("stopped for a short offline blip")
	}
	now = now.Add(61 * time.Second)
	r.Reconcile(context.Background(), local, 0)
	if len(d.stopped) != 0 {
		t.Error("GitHub still calls it busy: one look inside is not enough")
	}
	now = now.Add(staleAfter)
	r.Reconcile(context.Background(), local, 0)
	if len(d.stopped) != 1 {
		t.Error("offline for longer than the limit and without a worker: it is dead")
	}
}

// restart replaces the reaper with a fresh one reading the same state file.
func (s *staleRig) restart(t *testing.T, file string) {
	t.Helper()
	old := s.Reaper
	s.Reaper = NewReaper(old.driver, old.ghClient, Timeouts{})
	s.Now, s.Logf = old.Now, old.Logf
	hostZombies(s.Reaper)
	if err := s.LoadRecoveries(file); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveriesSurviveARestart(t *testing.T) {
	for name, c := range map[string]struct {
		attempt, reruns int
	}{"re-run": {1, 1}, "attempt cap": {maxAutoAttempts, 0}} {
		file := filepath.Join(t.TempDir(), "state", "recoveries.json")
		s := newStaleRig(t)
		s.attempt = c.attempt
		s.run = fmt.Sprintf(`{"status":"completed","conclusion":"cancelled","run_attempt":%d}`, c.attempt)
		s.restart(t, file) // no file yet
		savedFirst := false
		s.onCancel = func() {
			data, _ := os.ReadFile(file)
			savedFirst = strings.Contains(string(data), `"55"`) && strings.Contains(string(data), `"cancelled": true`)
		}
		s.pass(0, true)
		s.pass(staleAfter, true)
		if !savedFirst {
			t.Fatalf("%s: not saved before the cancel", name)
		}
		s.clock = s.clock.Add(2 * recoveryWindow) // the daemon was down for long
		s.restart(t, file)
		s.pass(0, false)
		if s.reruns() != c.reruns {
			t.Fatalf("%s: %d re-runs, want %d", name, s.reruns(), c.reruns)
		}
		s.restart(t, file)
		if len(s.recoveries) != 0 {
			t.Fatalf("%s: finished recovery still saved", name)
		}
	}
}

// dieBeforeTheCancel restarts the reaper from the state it leaves when the
// daemon dies between saving a recovery and learning that the cancel came through.
func (s *staleRig) dieBeforeTheCancel(t *testing.T, file string) {
	t.Helper()
	s.recoveries[55].Sent = false
	s.saveRecoveries()
	s.restart(t, file)
}

// No cancel is known to have been sent: nothing claims it was, and a runner that
// comes back takes its job along.
func TestRestartedRecoveryWithoutASentCancel(t *testing.T) {
	hosted := "GitHub Actions 3"
	sibling := []state.QueuedJob{{ID: 2, RunID: 55, Repo: "o/r", Status: "in_progress", RunnerName: &hosted}}
	restarted := func() *staleRig {
		file := filepath.Join(t.TempDir(), "recoveries.json")
		s := newStaleRig(t)
		s.restart(t, file)
		s.pass(0, true)
		s.pass(staleAfter, true)
		s.dieBeforeTheCancel(t, file)
		s.siblings = sibling
		return s
	}

	s := restarted()
	s.pass(0, true)
	if got := s.pass(staleAfter, true); !strings.Contains(got, "waiting for the run's other jobs") || s.cancels() != 1 {
		t.Fatalf("held back: %q, %d cancels", got, s.cancels())
	}
	s.pass(recoveryWindow+1, true)
	if s.pass(1, true); len(s.recoveries) != 1 {
		t.Fatal("gave up while the run's other jobs go on")
	}

	s = restarted()
	s.runners = `[{"name":"runzero-dead","status":"online"}]`
	if got := s.pass(1, true); got != "" || len(s.recoveries) != 0 {
		t.Fatalf("runner is back: %q, %d recoveries", got, len(s.recoveries))
	}
	s.run = `{"status":"completed","conclusion":"failure","run_attempt":1}`
	if s.pass(1, false); s.reruns() != 0 {
		t.Fatal("re-ran a run that never lost its runner")
	}
}

// The cancel came through, so the run must be re-run, runner back or not.
func TestRestartedRecoveryWithASentCancelIsKept(t *testing.T) {
	file := filepath.Join(t.TempDir(), "recoveries.json")
	s := newStaleRig(t)
	s.restart(t, file)
	s.pass(0, true)
	s.pass(staleAfter, true)
	s.restart(t, file)
	s.runners = `[{"name":"runzero-dead","status":"online"}]`
	local := state.RunnerInfo{Name: "runzero-dead"}
	if got := s.pass(1, true, local); got != "" || s.cancels() != 1 {
		t.Fatalf("%q, %d cancels", got, s.cancels())
	}
	if s.pass(1, false); s.reruns() != 1 {
		t.Fatal("the cancelled run was not re-run")
	}
}

// The daemon may die between saving a recovery and cancelling the run.
func TestRestartedRecoverySendsTheCancelAgain(t *testing.T) {
	file := filepath.Join(t.TempDir(), "recoveries.json")
	s := newStaleRig(t)
	s.restart(t, file)
	s.pass(0, true)
	s.pass(staleAfter, true)
	s.dieBeforeTheCancel(t, file)
	if s.pass(1, true) != "" || s.cancels() != 1 {
		t.Fatal("a restarted reaper checks the runner again first")
	}
	s.cancel = http.StatusInternalServerError
	if got := s.pass(staleAfter, true); !strings.Contains(got, "could not be cancelled") || s.cancels() != 2 {
		t.Fatalf("%q, cancelled %d times, want 2", got, s.cancels())
	}
	s.pass(1, false) // the first cancel had come through after all
	if s.reruns() != 1 {
		t.Fatal("not re-run")
	}
}

func TestLoadRecoveries_Unusable(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "recoveries.json")
	s := newStaleRig(t)
	if s.LoadRecoveries(dir) == nil {
		t.Error("a directory is not a state file")
	}
	for content, wantErr := range map[string]bool{`{`: true, `{"55":null}`: false, `{"55":{"repo":"o/r"}}`: false} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.LoadRecoveries(file); (err != nil) != wantErr {
			t.Errorf("%s: %v", content, err)
		}
	}
	if replaceFile(filepath.Join(dir, "gone\x00"), nil) == nil {
		t.Error("an unwritable file must be reported")
	}
	if err := os.WriteFile(file, []byte(`{"1":{"runners":{"a":true}},"2":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.LoadRecoveries(file); err != nil || !s.recoveries[1].Runners["a"] || s.recoveries[2].Runners == nil {
		t.Errorf("dead runners not restored: %v", err)
	}
	// A recovery that cannot be saved is still carried out, and logged.
	s = newStaleRig(t)
	if err := s.LoadRecoveries(filepath.Join(file, "sub")); err == nil {
		t.Error("a path below a file cannot be read")
	}
	s.pass(0, true)
	s.pass(staleAfter, true)
	if s.cancels() != 1 || !strings.Contains(strings.Join(s.logs, "\n"), "Could not save") {
		t.Fatalf("%v", s.logs)
	}
}

// Someone re-ran the run, and the new attempt lost its runner as well.
func TestRecoverStaleJobs_NewAttemptIsANewRecovery(t *testing.T) {
	s := newStaleRig(t)
	s.pass(0, true)
	s.pass(staleAfter, true)
	s.attempt, s.runnerRef = 2, "runzero-dead2"
	s.pass(1, true)
	s.pass(staleAfter, true)
	s.run = `{"status":"completed","conclusion":"cancelled","run_attempt":2}`
	s.pass(1, false)
	if s.cancels() != 2 || s.reruns() != 1 {
		t.Fatalf("%v", s.calls)
	}
}

// The lost job was failed by GitHub, its repo is not polled, the run goes on.
func TestHeldRecoveryLastsAsLongAsTheRun(t *testing.T) {
	hosted := "GitHub Actions 3"
	for run, kept := range map[string]bool{`{"status":"in_progress"}`: true, "": false} {
		s := newStaleRig(t)
		s.siblings = []state.QueuedJob{{ID: 2, RunID: 55, Repo: "o/r", Status: "in_progress", RunnerName: &hosted}}
		s.pass(0, true)
		s.pass(staleAfter, true)
		s.run = run
		s.pass(recoveryWindow+1, false)
		if (len(s.recoveries) == 1) != kept {
			t.Errorf("run %q: kept = %v, want %v", run, !kept, kept)
		}
	}
}

func TestPresenceIsForgottenAfterTheRecoveryWindow(t *testing.T) {
	s := newStaleRig(t)
	s.noteOffline("runzero-x")
	s.pass(recoveryWindow, false)
	if len(s.presences) != 1 {
		t.Error("forgotten too early")
	}
	s.pass(1, false)
	if len(s.presences) != 0 {
		t.Error("never forgotten")
	}
	if NewReaper(nil, nil, Timeouts{}).timeouts != DefaultTimeouts() {
		t.Error("no timeouts given: the defaults apply")
	}
}

// Jobs that could not be listed may be alive, so the run is not cancelled.
func TestRecoverStaleJobs_HoldsTheCancelWhileJobsAreUnlisted(t *testing.T) {
	s := newStaleRig(t)
	pass := func(incomplete bool) string {
		s.clock = s.clock.Add(staleAfter)
		s.listed = []state.QueuedJob{{ID: 1, RunID: 55, Repo: "o/r", Status: "in_progress", RunnerName: &s.runnerRef, RunAttempt: &s.attempt, RunIncomplete: incomplete}}
		return s.RecoverStaleJobs(context.Background(), nil, s.listed)[1]
	}
	pass(true)
	if got := pass(true); !strings.Contains(got, "waiting for the run's other jobs") || s.cancels() != 0 {
		t.Fatalf("%q, %d cancels", got, s.cancels())
	}
	if pass(false); s.cancels() != 1 {
		t.Fatalf("%d cancels, want 1", s.cancels())
	}
}

// The cycle's job list is some seconds old when the cancel goes out: a job that
// was queued in it may have been picked up since.
func TestRecoverStaleJobs_ListsTheRunsJobsAgainRightBeforeTheCancel(t *testing.T) {
	running := func(name *string) func([]state.QueuedJob) []state.QueuedJob {
		return func(jobs []state.QueuedJob) []state.QueuedJob {
			jobs[1].Status, jobs[1].RunnerName = "in_progress", name
			return jobs
		}
	}
	local, unknown, hosted, dead := "runzero-local", "runzero-new", "GitHub Actions 3", "runzero-dead"
	for name, c := range map[string]struct {
		fresh  func([]state.QueuedJob) []state.QueuedJob
		total  int
		cancel bool
	}{
		"still queued":             {nil, 0, true},
		"on the dead runner too":   {running(&dead), 0, true},
		"picked up by a local one": {running(&local), 0, false},
		"by one never judged":      {running(&unknown), 0, false},
		"by a hosted one":          {running(&hosted), 0, false},
		"by an unnamed one":        {running(nil), 0, false},
		"listing fails":            {func([]state.QueuedJob) []state.QueuedJob { return nil }, 0, false},
		"listing truncated":        {nil, 9, false},
		"lost job over":            {func(jobs []state.QueuedJob) []state.QueuedJob { return jobs[1:] }, 0, false},
	} {
		s := newStaleRig(t)
		s.siblings = []state.QueuedJob{{ID: 2, RunID: 55, Repo: "o/r", Status: "queued"}}
		s.fresh, s.jobTotal = c.fresh, c.total
		runner := state.RunnerInfo{Name: local}
		s.pass(0, true, runner)
		got := s.pass(staleAfter, true, runner)
		if (s.cancels() == 1) != c.cancel || strings.Contains(got, "waiting for the run's other jobs") == c.cancel {
			t.Errorf("%s: %q, %d cancels", name, got, s.cancels())
		}
		if c.cancel {
			continue
		}
		// It is held, not given up: once nothing else runs the cancel goes out.
		s.fresh, s.jobTotal = nil, 0
		if s.pass(time.Second, true, runner); s.cancels() != 1 {
			t.Errorf("%s: %d cancels after the hold", name, s.cancels())
		}
	}
}
