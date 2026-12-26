package reaper

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/el-j/run-zero/pkg/github"
	"github.com/el-j/run-zero/pkg/state"
)

// zombieGitHub serves one offline-but-busy runzero runner for repo o/z whose
// run 55 holds an in-progress job on it.
func zombieGitHub(t *testing.T, cancelCode, runsCode int) (*github.Client, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.URL.Path == "/repos/o/z/actions/runners":
			_, _ = w.Write([]byte(`{"total_count":2,"runners":[{"id":9,"name":"runzero-zombie","status":"offline","busy":true},{"id":10,"name":"nas","status":"offline"}]}`))
		case r.URL.Path == "/repos/o/z/actions/runs" && runsCode != 0:
			w.WriteHeader(runsCode)
		case r.URL.Path == "/repos/o/z/actions/runs" && r.URL.Query().Get("status") == "in_progress":
			_, _ = w.Write([]byte(`{"workflow_runs":[{"id":55,"name":"CI"},{"id":56,"name":"CI"}]}`))
		case r.URL.Path == "/repos/o/z/actions/runs":
			_, _ = w.Write([]byte(`{"workflow_runs":[]}`))
		case r.URL.Path == "/repos/o/z/actions/runs/55/jobs":
			_, _ = w.Write([]byte(`{"jobs":[
				{"id":1,"run_id":55,"name":"build","status":"in_progress","runner_name":"runzero-zombie"},
				{"id":2,"run_id":55,"name":"lint","status":"in_progress","runner_name":"runzero-zombie"}]}`))
		case r.URL.Path == "/repos/o/z/actions/runs/56/jobs":
			_, _ = w.Write([]byte(`{"jobs":[
				{"id":3,"run_id":56,"name":"other","status":"in_progress","runner_name":"runzero-alive"},
				{"id":4,"run_id":56,"name":"waiting","status":"queued"}]}`))
		case strings.HasSuffix(r.URL.Path, "/cancel"):
			w.WriteHeader(cancelCode)
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return github.NewClient("t", srv.URL, srv.Client()), &calls
}

// hostZombies lets the runners these tests call dead have run on this host.
func hostZombies(r *Reaper) {
	for _, name := range []string{"runzero-zombie", "runzero-z9", "runzero-z10", "runzero-dead", "runzero-dead2"} {
		r.NoteHosted(state.RunnerInfo{Name: name})
	}
}

func reconcileZombie(t *testing.T, gh *github.Client) []string {
	t.Helper()
	var logs []string
	r := NewReaper(&mockDriver{}, gh, Timeouts{})
	r.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	reconcileOverStaleAfter(r, func() {
		if len(logs) != 0 {
			t.Errorf("acted on a short offline blip: %v", logs)
		}
	})
	return logs
}

// reconcileOverStaleAfter runs one pass, then between, then a pass staleAfter
// later. Another runner of the repo is alive locally; the zombie is not.
func reconcileOverStaleAfter(r *Reaper, between func()) {
	r.SetExecutor(&mockCmdExecutor{})
	hostZombies(r)
	now := time.Now()
	r.Now = func() time.Time { return now }
	local := []state.RunnerInfo{{ID: "x", Name: "runzero-alive", TargetRepo: "o/z"}}
	r.Reconcile(context.Background(), local, 0)
	between()
	now = now.Add(staleAfter)
	r.Reconcile(context.Background(), local, 0)
}

func TestReconcile_CancelsJobsOrphanedOnZombieRunner(t *testing.T) {
	gh, calls := zombieGitHub(t, http.StatusAccepted, 0)
	logs := reconcileZombie(t, gh)

	cancelAt, deleteAt := -1, -1
	cancels := 0
	for i, c := range *calls {
		switch c {
		case "POST /repos/o/z/actions/runs/55/cancel":
			cancels++
			cancelAt = i
		case "DELETE /repos/o/z/actions/runners/9":
			deleteAt = i
		case "POST /repos/o/z/actions/runs/56/cancel":
			t.Error("run 56 is not on the zombie runner and must not be cancelled")
		}
	}
	if cancels != 1 {
		t.Fatalf("expected run 55 cancelled once, got %d (calls %v)", cancels, *calls)
	}
	if deleteAt < cancelAt {
		t.Fatalf("registration must be deleted after the cancel (calls %v)", *calls)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "Cancelled run #55") {
		t.Fatalf("unexpected logs %v", logs)
	}
}

func TestReconcile_ZombieCancelFailureIsLogged(t *testing.T) {
	gh, _ := zombieGitHub(t, http.StatusInternalServerError, 0)
	if logs := reconcileZombie(t, gh); len(logs) != 1 || !strings.Contains(logs[0], "Could not cancel run #55") {
		t.Fatalf("unexpected logs %v", logs)
	}
}

func TestReconcile_ZombieJobListingFailureIsTolerated(t *testing.T) {
	gh, calls := zombieGitHub(t, http.StatusAccepted, http.StatusInternalServerError)
	r := NewReaper(&mockDriver{}, gh, Timeouts{}) // no Logf: logging must be optional
	reconcileOverStaleAfter(r, func() {})
	for _, c := range *calls {
		if strings.HasSuffix(c, "/cancel") {
			t.Fatalf("nothing can be cancelled when jobs cannot be listed: %v", *calls)
		}
	}
}

// A zombie may wait for other jobs of its run for hours; its repo's jobs are
// not listed on every pass meanwhile.
func TestReconcile_ZombieJobsAreListedSparingly(t *testing.T) {
	gh, calls := zombieGitHub(t, http.StatusInternalServerError, 0)
	r := NewReaper(&mockDriver{}, gh, Timeouts{})
	r.SetExecutor(&mockCmdExecutor{})
	hostZombies(r)
	now := time.Now()
	r.Now = func() time.Time { return now }
	local := []state.RunnerInfo{{ID: "x", Name: "runzero-alive", TargetRepo: "o/z"}}
	listed := func() (n int) {
		for _, c := range *calls {
			if c == "GET /repos/o/z/actions/runs/56/jobs" { // run 55 is also looked at before a cancel
				n++
			}
		}
		return n
	}
	for _, step := range []struct {
		after time.Duration
		want  int
	}{{0, 0}, {staleAfter, 1}, {staleAfter - 1, 1}, {1, 2}} {
		now = now.Add(step.after)
		r.Reconcile(context.Background(), local, 0)
		if got := listed(); got != step.want {
			t.Fatalf("after %s: jobs listed %d times, want %d", step.after, got, step.want)
		}
	}
	for _, c := range *calls {
		if c == "DELETE /repos/o/z/actions/runners/10" {
			t.Fatal("deleted a runner that is not run-zero's")
		}
	}
}

// GitHub refuses to delete a busy runner, and a zombie may stay busy for hours
// while its run waits for other jobs: the delete is retried with pauses.
func TestReconcile_RefusedRunnerDeletionBacksOff(t *testing.T) {
	deletes := map[string]int{}
	status := "offline"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes[r.URL.Path]++
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		_, _ = fmt.Fprintf(w, `{"runners":[{"id":9,"name":"runzero-z9","status":%q,"busy":true},{"id":10,"name":"runzero-z10","status":"offline"}]}`, status)
	}))
	defer srv.Close()
	r := NewReaper(&mockDriver{}, github.NewClient("t", srv.URL, srv.Client()), Timeouts{})
	r.SetExecutor(&mockCmdExecutor{})
	hostZombies(r)
	now := time.Now()
	r.Now = func() time.Time { return now }
	local := []state.RunnerInfo{{ID: "x", Name: "runzero-alive", TargetRepo: "o/z"}}
	for i, step := range []struct {
		after       time.Duration
		status      string
		want, other int // deletes of runner 9 and of runner 10
	}{
		{0, "offline", 0, 0}, {staleAfter, "offline", 1, 1}, {1, "offline", 1, 1}, {staleAfter - 2, "offline", 1, 1}, {1, "offline", 2, 2},
		{1, "online", 2, 2}, {1, "offline", 2, 2}, {staleAfter, "offline", 3, 3},
	} {
		now, status = now.Add(step.after), step.status
		r.Reconcile(context.Background(), local, 0)
		got, other := deletes["/repos/o/z/actions/runners/9"], deletes["/repos/o/z/actions/runners/10"]
		if got != step.want || other != step.other {
			t.Fatalf("step %d: deleted %d and %d times, want %d and %d", i, got, other, step.want, step.other)
		}
	}
}
