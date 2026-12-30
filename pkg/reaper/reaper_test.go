package reaper

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/el-j/run-zero/pkg/driver"
	"github.com/el-j/run-zero/pkg/github"
	"github.com/el-j/run-zero/pkg/state"
)

type mockDriver struct {
	driver.RunnerDriver
	stopped  []string
	stopFunc func(string) error
}

// WorkerActive finds no worker process in any runner.
func (m *mockDriver) WorkerActive(context.Context, state.RunnerInfo) (active, known bool) {
	return false, true
}

func (m *mockDriver) ListRunners(context.Context) ([]state.RunnerInfo, error) { return nil, nil }

func (m *mockDriver) StopRunner(ctx context.Context, id string) error {
	if m.stopFunc != nil {
		return m.stopFunc(id)
	}
	m.stopped = append(m.stopped, id)
	return nil
}

func TestClassify(t *testing.T) {
	timeouts := Timeouts{
		IdleSeconds:         600,
		UnregisteredSeconds: 180,
		BusySeconds:         7200,
	}

	// 1. Not registered, conclusive, past grace period
	if act := Classify(200, 200, 200, false, nil, true, timeouts); act != ActionReapUnregistered {
		t.Errorf("expected ReapUnregistered, got %s", act)
	}
	// 2. Not registered, inconclusive
	if act := Classify(200, 200, 200, false, nil, false, timeouts); act != ActionKeep {
		t.Errorf("expected Keep for inconclusive, got %s", act)
	}

	// 3. Registered & busy
	busyReg := &Registration{Busy: true}
	if act := Classify(1000, 1000, 1000, false, busyReg, true, timeouts); act != ActionKeep {
		t.Errorf("expected Keep for busy runner within limit, got %s", act)
	}
	if act := Classify(8000, 8000, 8000, false, busyReg, true, timeouts); act != ActionCheckStaleBusy {
		t.Errorf("expected CheckStaleBusy, got %s", act)
	}

	// 4. Registered & idle
	idleReg := &Registration{Busy: false}
	if act := Classify(300, 300, 300, false, idleReg, true, timeouts); act != ActionKeep {
		t.Errorf("expected Keep for idle runner within timeout, got %s", act)
	}
	if act := Classify(700, 700, 700, false, idleReg, true, timeouts); act != ActionReapIdle {
		t.Errorf("expected ReapIdle, got %s", act)
	}
}

func TestReconcileLocalRunners(t *testing.T) {
	d := &mockDriver{}
	reaper := NewReaper(d, nil, Timeouts{})

	createdOld := time.Unix(1000, 0).UTC().Format(time.RFC3339)
	createdNew := time.Unix(1900, 0).UTC().Format(time.RFC3339)

	runners := []state.RunnerInfo{
		{ID: "r-unreg", Name: "runzero-unreg", CreatedAt: &createdOld},
		{ID: "r-idle-standby", Name: "runzero-idle-1", CreatedAt: &createdOld},
		{ID: "r-idle-reap", Name: "runzero-idle-2", CreatedAt: &createdOld},
		{ID: "r-fresh", Name: "runzero-fresh", CreatedAt: &createdNew},
	}

	registrations := map[string]Registration{
		"runzero-idle-1": {Name: "runzero-idle-1", Busy: false},
		"runzero-idle-2": {Name: "runzero-idle-2", Busy: false},
		"runzero-fresh":  {Name: "runzero-fresh", Busy: false},
	}

	reaper.ReconcileLocalRunners(context.Background(), runners[:3], registrations, map[string]bool{"": true}, 1000, 1) // idle or missing from here on
	reaped := reaper.ReconcileLocalRunners(context.Background(), runners, registrations, map[string]bool{"": true}, 2000, 1)

	if len(reaped) != 2 {
		t.Fatalf("expected 2 reaped runners (r-unreg, r-idle-reap), got %d: %v", len(reaped), reaped)
	}
	if reaped[0] != "r-unreg" || reaped[1] != "r-idle-reap" {
		t.Errorf("unexpected reaped list: %v", reaped)
	}
	if len(d.stopped) != 2 {
		t.Errorf("expected 2 stops executed on driver, got %d", len(d.stopped))
	}
}

func TestScopes(t *testing.T) {
	if RepoScope("owner/repo") != "repos/owner/repo" {
		t.Errorf("unexpected repo scope")
	}
	if OrgScope("my-org") != "orgs/my-org" {
		t.Errorf("unexpected org scope")
	}
}

func TestReaper_Reconcile_EmptyRunners(t *testing.T) {
	d := &mockDriver{}
	r := NewReaper(d, nil, Timeouts{})
	reaped := r.Reconcile(context.Background(), nil, 0)
	if len(reaped) != 0 {
		t.Errorf("expected 0 reaped, got %d", len(reaped))
	}
}

// A registry listing only counts for the repo it was fetched from: a runner whose
// own repo listing failed (or was never fetched) must not be reaped as
// "unregistered" just because another repo's listing succeeded.
func TestReconcileLocalRunners_ConclusiveOnlyForListedRepo(t *testing.T) {
	d := &mockDriver{}
	reaper := NewReaper(d, nil, Timeouts{})

	created := time.Unix(1000, 0).UTC().Format(time.RFC3339)
	runners := []state.RunnerInfo{
		{ID: "r-unlisted", Name: "runzero-a", TargetRepo: "el-j/landing", CreatedAt: &created},
		{ID: "r-listed", Name: "runzero-b", TargetRepo: "el-j/herbful", CreatedAt: &created},
	}

	var reaped []string
	for _, now := range []float64{1000, 2000} {
		reaped = reaper.ReconcileLocalRunners(context.Background(), runners, map[string]Registration{},
			map[string]bool{"el-j/herbful": true}, now, 0)
	}

	if len(reaped) != 1 || reaped[0] != "r-listed" {
		t.Fatalf("expected only r-listed reaped, got %v", reaped)
	}
}

func TestReconcileLocalRunners_FirstSeenFallback(t *testing.T) {
	d := &mockDriver{}
	reaper := NewReaper(d, nil, Timeouts{UnregisteredSeconds: 100})

	runners := []state.RunnerInfo{
		{ID: "r-nocreated", Name: "runzero-nocreated", TargetRepo: "el-j/herbful", CreatedAt: nil},
	}

	// First cycle at time 1000: firstSeen recorded as 1000 (age 0), kept
	reaped := reaper.ReconcileLocalRunners(context.Background(), runners, map[string]Registration{},
		map[string]bool{"el-j/herbful": true}, 1000, 0)
	if len(reaped) != 0 {
		t.Fatalf("expected 0 reaped on first cycle, got %v", reaped)
	}

	// Second cycle at time 1200: age = 200 > 100 (UnregisteredSeconds), reaped
	reaped = reaper.ReconcileLocalRunners(context.Background(), runners, map[string]Registration{},
		map[string]bool{"el-j/herbful": true}, 1200, 0)
	if len(reaped) != 1 || reaped[0] != "r-nocreated" {
		t.Fatalf("expected r-nocreated reaped on second cycle, got %v", reaped)
	}
}

// Without a GitHub client no repo listing is conclusive, so the reaper must not
// tear down a runner it cannot confirm is unregistered.
func TestReconcile_WithoutGitHubClientReapsNothing(t *testing.T) {
	created := time.Unix(1000, 0).UTC().Format(time.RFC3339)
	runners := []state.RunnerInfo{{ID: "r1", Name: "runzero-a", TargetRepo: "el-j/herbful", CreatedAt: &created}}

	if got := NewReaper(&mockDriver{}, nil, Timeouts{}).Reconcile(context.Background(), runners, 0); len(got) != 0 {
		t.Fatalf("expected nothing reaped without a GitHub client, got %v", got)
	}
}

func TestReconcileLocalRunners_StopsWithNameFallback(t *testing.T) {
	var stopCalls []string
	drv := &mockDriver{
		stopFunc: func(id string) error {
			stopCalls = append(stopCalls, id)
			if id == "r-id" {
				return fmt.Errorf("fail")
			}
			return nil
		},
	}
	r := NewReaper(drv, nil, Timeouts{IdleSeconds: 600, UnregisteredSeconds: 10})
	created := time.Unix(1000, 0).UTC().Format(time.RFC3339)
	runners := []state.RunnerInfo{{ID: "r-id", Name: "runner-name", TargetRepo: "o/r", CreatedAt: &created}}
	r.ReconcileLocalRunners(context.Background(), runners, map[string]Registration{}, map[string]bool{"o/r": true}, 1000, 0)
	reaped := r.ReconcileLocalRunners(context.Background(), runners, map[string]Registration{}, map[string]bool{"o/r": true}, 1050, 0)
	if len(reaped) != 1 || reaped[0] != "r-id" {
		t.Fatalf("expected r-id reaped, got %v", reaped)
	}
	if len(stopCalls) != 2 || stopCalls[0] != "r-id" || stopCalls[1] != "runner-name" {
		t.Fatalf("expected stop by id and fallback by name, got %v", stopCalls)
	}
}

type mockCmdExecutor struct {
	runFunc func(ctx context.Context, name string, args ...string) ([]byte, error)
	calls   [][]string
}

func (m *mockCmdExecutor) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	m.calls = append(m.calls, append([]string{name}, args...))
	if m.runFunc != nil {
		return m.runFunc(ctx, name, args...)
	}
	return nil, nil
}

func (m *mockCmdExecutor) LookPath(file string) (string, error) {
	return file, nil
}

func TestReapOrphanedEmulators(t *testing.T) {
	ctx := context.Background()
	mock := &mockCmdExecutor{}
	r := NewReaper(&mockDriver{}, nil, Timeouts{})
	r.SetExecutor(mock)
	r.ObserveJobs(map[string][]state.QueuedJob{"": nil}, nil)

	// 1. When an active runner is running an android job, emulators are kept
	activeRunners := []state.RunnerInfo{{Name: "runzero-android-job1"}}
	if err := r.ReapOrphanedEmulators(ctx, activeRunners); err != nil {
		t.Fatal(err)
	}
	if len(mock.calls) != 0 {
		t.Fatalf("expected no pkill calls when android runner active, got %d", len(mock.calls))
	}

	// 2. When no android runner active, pkill is called
	noAndroidRunners := []state.RunnerInfo{{Name: "runzero-linux-job2"}}
	if err := r.ReapOrphanedEmulators(ctx, noAndroidRunners); err != nil {
		t.Fatal(err)
	}
	if len(mock.calls) != 2 || mock.calls[1][0] != "pkill" {
		t.Fatalf("expected pkill call, got: %v", mock.calls)
	}

	// 3. Without an executor nothing on the host is touched: pkill would hit the
	// emulators of whoever runs the tests.
	if r := NewReaper(nil, nil, Timeouts{}); r.exec != nil || r.ReapOrphanedEmulators(ctx, noAndroidRunners) != nil {
		t.Fatal("a new reaper must not be able to run commands")
	}
}

// The busy timeout runs from when GitHub first called the runner busy, not from
// its creation: a standby runner may be hours old when it gets its job.
func TestReconcileLocalRunners_BusyTimeoutStartsWithTheJob(t *testing.T) {
	d := &mockDriver{}
	r := NewReaper(d, nil, Timeouts{IdleSeconds: 300, UnregisteredSeconds: 180, BusySeconds: 7200})
	created := time.Unix(1000, 0).UTC().Format(time.RFC3339)
	runners := []state.RunnerInfo{{ID: "s", Name: "runzero-s", TargetRepo: "o/r", CreatedAt: &created}}
	start := 1000 + 3*3600.0
	now := start
	r.Now = func() time.Time { return time.Unix(int64(now), 0) }
	for i, step := range []struct {
		reg    *Registration
		listed bool
		after  float64
		reaped int
	}{
		{&Registration{Status: "online"}, true, 0, 0},
		{&Registration{Status: "online", Busy: true}, true, 10, 0}, // picks up a job, 3 h old
		{&Registration{Status: "online", Busy: true}, true, 7000, 0},
		{nil, false, 7100, 0}, // a failed listing does not restart the clock
		{&Registration{Status: "online", Busy: true}, true, 7210, 0},
		{&Registration{Status: "online", Busy: true}, true, 7211, 0}, // from here on it is looked for a worker
		{&Registration{Status: "online", Busy: true}, true, 7330, 0},
		{&Registration{Status: "online", Busy: true}, true, 7331, 1},
	} {
		now = start + step.after
		regs := map[string]Registration{}
		if step.reg != nil {
			regs["runzero-s"] = *step.reg
		}
		reaped := r.ReconcileLocalRunners(context.Background(), runners, regs, map[string]bool{"o/r": step.listed}, now, 1)
		if len(reaped) != step.reaped {
			t.Fatalf("step %d: reaped %v, want %d", i, reaped, step.reaped)
		}
	}
}

// GitHub lists at most fullRunnerPage registrations: a runner missing from a
// full page may just be on the next one.
func TestReconcile_TruncatedListingIsNotConclusive(t *testing.T) {
	created := time.Unix(1000, 0).UTC().Format(time.RFC3339)
	runners := []state.RunnerInfo{{ID: "m", Name: "runzero-m", TargetRepo: "o/r", CreatedAt: &created}}
	for n, want := range map[int]int{fullRunnerPage - 1: 1, fullRunnerPage: 0} {
		page := make([]string, n)
		for i := range page {
			page[i] = fmt.Sprintf(`{"id":%d,"name":"other%d","status":"online"}`, i+1, i)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"runners":[%s]}`, strings.Join(page, ","))
		}))
		r := NewReaper(&mockDriver{}, github.NewClient("t", srv.URL, srv.Client()), Timeouts{})
		r.SetExecutor(&mockCmdExecutor{})
		now := time.Now()
		r.Now = func() time.Time { return now }
		r.Reconcile(context.Background(), runners, 0)
		now = now.Add(time.Hour)
		if reaped := r.Reconcile(context.Background(), runners, 0); len(reaped) != want {
			t.Errorf("%d registrations listed: reaped %v, want %d", n, reaped, want)
		}
		srv.Close()
	}
}

// The standby exemption from idle reaping is not spent on a manually started runner.
func TestReconcileLocalRunners_ManualRunnerIsNotStandby(t *testing.T) {
	r := NewReaper(&mockDriver{}, nil, Timeouts{IdleSeconds: 300, UnregisteredSeconds: 180, BusySeconds: 7200})
	manual, standby := driver.ManualRunnerName("o/r", "amd64", "m"), driver.StandbyRunnerName("o/r", "amd64", "s")
	runners := []state.RunnerInfo{{ID: "m", Name: manual, TargetRepo: "o/r"}, {ID: "s", Name: standby, TargetRepo: "o/r"}}
	regs := map[string]Registration{manual: {Status: "online"}, standby: {Status: "online"}}
	listed := map[string]bool{"o/r": true}
	r.ReconcileLocalRunners(context.Background(), runners, regs, listed, 1000, 1)
	if got := r.ReconcileLocalRunners(context.Background(), runners, regs, listed, 1301, 1); len(got) != 1 || got[0] != "m" {
		t.Fatalf("reaped %v, want the manual runner", got)
	}
}
