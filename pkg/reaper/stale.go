package reaper

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/el-j/run-zero/pkg/github"
	"github.com/el-j/run-zero/pkg/state"
)

const (
	// runnerPrefix starts the name of every runner run-zero spawns.
	runnerPrefix = "runzero-"
	// staleAfter is how long GitHub must report a runner offline before it is
	// taken for dead, and the pause between attempts to cancel or re-run a run.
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

// RecoverStaleJobs finds in-progress jobs whose runner, one of this host, is dead: offline
// or unregistered on GitHub for staleAfter, its job at a standstill, and gone
// from this host, which is checked again right before the cancel. Their
// run is cancelled once no other job of it is alive, and its failed jobs are
// re-run. It returns why each such job is stale, by job ID. jobs are the active
// jobs of this cycle.
func (r *Reaper) RecoverStaleJobs(ctx context.Context, localRunners []state.RunnerInfo, jobs []state.QueuedJob) map[int64]string {
	if r.ghClient == nil {
		return nil
	}
	for name, p := range r.presences {
		if r.now().Sub(p.checked) > recoveryWindow {
			delete(r.presences, name)
		}
	}
	for _, runner := range localRunners {
		r.NoteHosted(runner)
	}
	stale := r.recoverJobs(ctx, runnerNames(localRunners), jobs)
	activeRuns := make(map[int64]bool)
	for _, j := range jobs {
		activeRuns[j.RunID] = true
	}
	r.rerunRecovered(ctx, activeRuns)
	return stale
}

// recoverJobs starts or continues the recovery of the jobs held by dead runners
// and returns the explanation for each, by job ID.
func (r *Reaper) recoverJobs(ctx context.Context, local map[string]bool, jobs []state.QueuedJob) map[int64]string {
	dead := make(map[string]bool)
	listings := make(map[string]map[string]string)
	for _, j := range jobs {
		name := runzeroRunner(j)
		if h, ours := r.hosted[name]; ours {
			h.seen = r.now()
			r.hosted[name] = h
		}
		if _, checked := dead[name]; checked || name == "" {
			continue
		}
		dead[name] = !local[name] && (r.recoveries[j.RunID].cancelling(name) ||
			(r.isDead(ctx, j.Repo, name, listings) && !r.moving(name) && r.gone(ctx, name)))
	}
	stale := make(map[int64]string)
	for _, j := range jobs {
		name := runzeroRunner(j)
		switch {
		case name == "":
		case dead[name]:
			stale[j.ID] = r.recoverRun(ctx, j, hasLiveSibling(j, jobs, dead), dead)
		case local[name] || r.online(name):
			r.runnerIsBack(j.RunID, name)
		}
	}
	return stale
}

// runzeroRunner returns the name of the run-zero runner executing j, or "".
func runzeroRunner(j state.QueuedJob) string {
	return runzeroName(j.Status, j.RunnerName)
}

func runzeroName(status string, runner *string) string {
	if status != "in_progress" || runner == nil || !strings.HasPrefix(*runner, runnerPrefix) {
		return ""
	}
	return *runner
}

// onlyDeadRunnersLeft asks GitHub again, right before the run of j is cancelled,
// for the run's jobs, and reports whether j is still in progress and every other
// one in progress is on a dead runner too. The list of this cycle may be older
// than a job that was picked up since.
func (r *Reaper) onlyDeadRunnersLeft(ctx context.Context, j state.QueuedJob, dead map[string]bool) bool {
	jobs, complete := r.ghClient.ListRunJobs(ctx, j.Repo, j.RunID)
	lost := false
	for _, o := range jobs {
		if o.Status == "in_progress" && !dead[runzeroName(o.Status, o.RunnerName)] {
			return false
		}
		lost = lost || (o.ID == j.ID && o.Status == "in_progress")
	}
	return complete && lost
}

// hasLiveSibling reports whether another job of j's run is, or may be, being
// executed. Cancelling the run would kill it. Only a runner known to be dead
// counts as such.
func hasLiveSibling(j state.QueuedJob, jobs []state.QueuedJob, dead map[string]bool) bool {
	return j.RunIncomplete || slices.ContainsFunc(jobs, func(o state.QueuedJob) bool {
		return o.RunID == j.RunID && o.Status == "in_progress" && !dead[runzeroRunner(o)]
	})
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

// recoverRun notes the run of job j, whose runner is dead, for a re-run of its
// failed jobs, and cancels it unless hold is set. It returns the explanation
// shown to the user.
// dead tells which runners are.
func (r *Reaper) recoverRun(ctx context.Context, j state.QueuedJob, hold bool, dead map[string]bool) string {
	attempt := 0
	if j.RunAttempt != nil {
		attempt = *j.RunAttempt
	}
	rec := r.recoveries[j.RunID]
	if rec == nil || attempt > rec.Attempt {
		rec = &recovery{Repo: j.Repo, Attempt: attempt, Runners: make(map[string]bool), since: r.now()}
		r.recoveries[j.RunID] = rec
	}
	if !rec.Runners[*j.RunnerName] {
		rec.Runners[*j.RunnerName] = true
		r.saveRecoveries()
	}
	if !hold && !rec.Sent && (rec.lastCancel.IsZero() || r.now().Sub(rec.lastCancel) >= staleAfter) {
		if hold = !r.onlyDeadRunnersLeft(ctx, j, dead); !hold {
			r.cancelRun(ctx, j, rec)
		}
	}
	switch {
	case !rec.Sent && hold:
		return "runner is gone; waiting for the run's other jobs before its failed jobs are re-run"
	case !rec.Sent:
		return "runner is gone and the run could not be cancelled; cancel and re-run it on GitHub"
	case rec.Attempt >= maxAutoAttempts:
		return fmt.Sprintf("runner is gone; run cancelled, not re-run after %d attempts", rec.Attempt)
	}
	return "runner is gone; run cancelled, failed jobs will be re-run"
}

// cancelRun cancels the run of job j. The intent is saved first: a daemon that
// dies right after the cancel must still know to re-run the run.
func (r *Reaper) cancelRun(ctx context.Context, j state.QueuedJob, rec *recovery) {
	rec.lastCancel = r.now()
	earlier := rec.Cancelled // by a daemon that died before it knew the outcome
	rec.Cancelled = true
	r.saveRecoveries()
	if err := r.ghClient.TriggerWorkflowAction(ctx, j.Repo, j.RunID, "cancel"); err != nil {
		rec.Cancelled = earlier // that cancel may have come through
		r.saveRecoveries()
		r.logf("[Reaper] ⚠️ Could not cancel run #%d orphaned on dead runner %s (%s): %v", j.RunID, *j.RunnerName, j.Repo, err)
		return
	}
	rec.Sent = true
	rec.since = r.now()
	r.saveRecoveries()
	r.logf("[Reaper] 🧟 Cancelled run #%d: job %q was orphaned on dead runner %s (%s): GitHub has not seen it for %s and it no longer exists on this host", j.RunID, j.Name, *j.RunnerName, j.Repo, staleAfter)
}

// rerunRecovered re-runs the failed jobs of recovered runs that have finished.
// GitHub rejects a re-run while the run is still being cancelled, so runs with
// active jobs wait. A re-run that could not be started is tried again until
// recoveryWindow has passed.
func (r *Reaper) rerunRecovered(ctx context.Context, activeRuns map[int64]bool) {
	for id, rec := range r.recoveries {
		running := activeRuns[id]
		if !running || !rec.lastRerun.IsZero() { // a failed re-run request may have worked after all
			run, err := r.ghClient.GetWorkflowRun(ctx, rec.Repo, id)
			running = err == nil && run.Status != "completed"
			if err == nil && (!running || run.RunAttempt > rec.Attempt) && r.finishRecovery(ctx, id, rec, run) {
				r.dropRecovery(id)
				continue
			}
		}
		if running && !rec.Sent {
			rec.since = r.now() // held back for its other jobs, however long they take
		}
		if r.now().Sub(rec.since) > recoveryWindow {
			r.dropRecovery(id)
			r.logf("[Reaper] ⚠️ Run #%d (%s) lost its runner and did not finish in time; re-run it from the dashboard", id, rec.Repo)
		}
	}
}

// finishRecovery re-runs the failed jobs of a completed run, unless someone
// re-ran or cancelled it, it passed after all, or it keeps losing its runner.
// It reports whether nothing is left to do: false means the re-run could not be
// started (yet).
func (r *Reaper) finishRecovery(ctx context.Context, id int64, rec *recovery, run *github.WorkflowRun) bool {
	if run.RunAttempt > rec.Attempt || run.Conclusion == "success" || (run.Conclusion == "cancelled" && !rec.Cancelled) {
		return true
	}
	if rec.Attempt >= maxAutoAttempts {
		r.logf("[Reaper] ⚠️ Run #%d (%s) lost its runner on attempt %d; not re-running it again", id, rec.Repo, rec.Attempt)
		return true
	}
	if !rec.lastRerun.IsZero() && r.now().Sub(rec.lastRerun) < staleAfter {
		return false
	}
	rec.lastRerun = r.now()
	if err := r.ghClient.TriggerWorkflowAction(ctx, rec.Repo, id, "rerun-failed"); err != nil {
		r.logf("[Reaper] ⚠️ Could not re-run the failed jobs of run #%d (%s), will retry: %v", id, rec.Repo, err)
		return false
	}
	r.logf("[Reaper] 🔁 Re-running the failed jobs of run #%d (%s), which lost its runner", id, rec.Repo)
	return true
}
