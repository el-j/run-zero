package reaper

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
}

func newStaleRig(t *testing.T) *staleRig {
	s := &staleRig{runners: `[]`, cancel: 202, rerun: 201, calls: map[string]int{}, clock: time.Unix(1e9, 0), runnerRef: "runzero-dead", attempt: 1,
		run: `{"status":"completed","conclusion":"cancelled","run_attempt":1}`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls[r.Method+" "+r.URL.Path]++
		body := ""
		switch {
		case strings.HasSuffix(r.URL.Path, "/cancel"):
			w.WriteHeader(s.cancel)
			return
		case strings.HasSuffix(r.URL.Path, "/rerun-failed-jobs"):
			w.WriteHeader(s.rerun)
			return
		case strings.HasSuffix(r.URL.Path, "/runners"):
			if s.runners != "" {
				body = `{"runners":` + s.runners + `}`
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
	return s
}

// pass runs one recovery pass after d, with the job in progress or gone.
func (s *staleRig) pass(d time.Duration, inProgress bool, local ...state.RunnerInfo) string {
	s.clock = s.clock.Add(d)
	var jobs []state.QueuedJob
	if inProgress {
		jobs = []state.QueuedJob{{ID: 1, RunID: 55, Name: "build", Repo: "o/r", Status: "in_progress", RunnerName: &s.runnerRef, RunAttempt: &s.attempt}}
	}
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
	if s.pass(0, true) != "" || s.pass(staleAfter-1, true) != "" || len(s.calls) != 0 {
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
	if s.pass(staleAfter-1, true) != "" || s.pass(1, true) == "" {
		t.Error("an online runner must restart the wait, an offline one is stale")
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
		if got := r.observe("a", step.reg, step.conclusive, step.now); got != step.idle {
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
