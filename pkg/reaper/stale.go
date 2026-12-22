package reaper

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/el-j/run-zero/pkg/state"
)

const (
	// staleAfter is how long an in-progress job may be without its runner
	// before the registration is checked, and the pause between cancel attempts.
	staleAfter = 2 * time.Minute
	// recoveryWindow is how long a cancelled run is awaited before giving up on its re-run.
	recoveryWindow = time.Hour
	// maxAutoAttempts stops re-running a run that keeps losing its runner, e.g.
	// a job that exhausts the host's memory every time.
	maxAutoAttempts = 3
	// fullRunnerPage is the size of one registration listing; a full one may
	// be truncated, so a runner missing from it proves nothing.
	fullRunnerPage = 100
)

// recovery tracks one run that lost a runner: cancel it, then re-run its failed jobs.
type recovery struct {
	repo       string
	attempt    int // run attempt that lost its runner
	since      time.Time
	lastCancel time.Time
	cancelled  bool
	runners    map[string]bool // dead runners
}

// RecoverStaleJobs finds in-progress jobs whose run-zero runner is gone: no
// local runner of that name for staleAfter, and GitHub does not report it
// online either. Their run is cancelled and its failed jobs are re-run. It
// returns why each such job is stale, by job ID. jobs are the active jobs of
// this cycle.
func (r *Reaper) RecoverStaleJobs(ctx context.Context, localRunners []state.RunnerInfo, jobs []state.QueuedJob) map[int64]string {
	if r.ghClient == nil {
		return nil
	}
	local := make(map[string]bool, len(localRunners))
	for _, runner := range localRunners {
		local[runner.Name] = true
	}
	stale := make(map[int64]string)
	missing := make(map[int64]time.Time)
	activeRuns := make(map[int64]bool)
	listings := make(map[string]map[string]string)
	for _, j := range jobs {
		activeRuns[j.RunID] = true
		if j.Status != "in_progress" || j.RunnerName == nil || !strings.HasPrefix(*j.RunnerName, "runzero-") {
			continue
		}
		if rec := r.recoveries[j.RunID]; rec != nil && rec.cancelled && rec.runners[*j.RunnerName] {
			stale[j.ID] = r.recoverRun(ctx, j)
			continue
		}
		if local[*j.RunnerName] {
			continue
		}
		since, ok := r.missingSince[j.ID]
		if !ok {
			since = r.now()
		}
		if r.now().Sub(since) >= staleAfter {
			switch r.heartbeat(ctx, j.Repo, *j.RunnerName, listings) {
			case "offline":
				stale[j.ID] = r.recoverRun(ctx, j)
			case "online": // served by another run-zero host
				since = r.now()
			}
		}
		missing[j.ID] = since
	}
	r.missingSince = missing
	r.rerunRecovered(ctx, activeRuns)
	return stale
}

// heartbeat reports whether GitHub sees runner name of repo "online" or
// "offline" (also when it is no longer registered), or "" when it cannot tell.
// listings caches each repo's runner statuses for one pass.
func (r *Reaper) heartbeat(ctx context.Context, repo, name string, listings map[string]map[string]string) string {
	statuses, ok := listings[repo]
	if !ok {
		if regs, err := r.ghClient.ListRunners(ctx, repo, ""); err == nil {
			statuses = make(map[string]string, len(regs))
			for _, reg := range regs {
				statuses[reg.Name] = reg.Status
			}
		}
		listings[repo] = statuses
	}
	if status, ok := statuses[name]; ok {
		return status
	}
	if statuses == nil || len(statuses) >= fullRunnerPage {
		return ""
	}
	return "offline"
}

// recoverRun cancels the run of job j, whose runner is dead, and notes it for
// a re-run of its failed jobs. It returns the explanation shown to the user.
func (r *Reaper) recoverRun(ctx context.Context, j state.QueuedJob) string {
	rec := r.recoveries[j.RunID]
	if rec == nil {
		rec = &recovery{repo: j.Repo, since: r.now(), runners: make(map[string]bool)}
		if j.RunAttempt != nil {
			rec.attempt = *j.RunAttempt
		}
		r.recoveries[j.RunID] = rec
	}
	rec.runners[*j.RunnerName] = true

	if !rec.cancelled && (rec.lastCancel.IsZero() || r.now().Sub(rec.lastCancel) >= staleAfter) {
		rec.lastCancel = r.now()
		if err := r.ghClient.TriggerWorkflowAction(ctx, j.Repo, j.RunID, "cancel"); err != nil {
			r.logf("[Reaper] ⚠️ Could not cancel run #%d orphaned on dead runner %s (%s): %v", j.RunID, *j.RunnerName, j.Repo, err)
		} else {
			rec.cancelled = true
			r.logf("[Reaper] 🧟 Cancelled run #%d: job %q was orphaned on dead runner %s (%s)", j.RunID, j.Name, *j.RunnerName, j.Repo)
		}
	}
	switch {
	case !rec.cancelled:
		return "runner is gone and the run could not be cancelled; cancel and re-run it on GitHub"
	case rec.attempt >= maxAutoAttempts:
		return fmt.Sprintf("runner is gone; run cancelled, not re-run after %d attempts", rec.attempt)
	}
	return "runner is gone; run cancelled, failed jobs will be re-run"
}

// rerunRecovered re-runs the failed jobs of recovered runs that have finished.
// GitHub rejects a re-run while the run is still being cancelled, so runs with
// active jobs wait.
func (r *Reaper) rerunRecovered(ctx context.Context, activeRuns map[int64]bool) {
	for id, rec := range r.recoveries {
		if r.now().Sub(rec.since) > recoveryWindow {
			delete(r.recoveries, id)
			r.logf("[Reaper] ⚠️ Run #%d (%s) lost its runner and did not finish in time; re-run it from the dashboard", id, rec.repo)
			continue
		}
		if activeRuns[id] {
			continue
		}
		run, err := r.ghClient.GetWorkflowRun(ctx, rec.repo, id)
		if err != nil || run.Status != "completed" {
			continue
		}
		delete(r.recoveries, id)
		// Leave it alone when someone re-ran or cancelled it, or it passed after all.
		if run.RunAttempt > rec.attempt || run.Conclusion == "success" || (run.Conclusion == "cancelled" && !rec.cancelled) {
			continue
		}
		if rec.attempt >= maxAutoAttempts {
			r.logf("[Reaper] ⚠️ Run #%d (%s) lost its runner on attempt %d; not re-running it again", id, rec.repo, rec.attempt)
			continue
		}
		if err := r.ghClient.TriggerWorkflowAction(ctx, rec.repo, id, "rerun-failed"); err != nil {
			r.logf("[Reaper] ⚠️ Could not re-run the failed jobs of run #%d (%s), re-run it from the dashboard: %v", id, rec.repo, err)
			continue
		}
		r.logf("[Reaper] 🔁 Re-running the failed jobs of run #%d (%s), which lost its runner", id, rec.repo)
	}
}
