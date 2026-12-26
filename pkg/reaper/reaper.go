package reaper

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/el-j/run-zero/pkg/driver"
	"github.com/el-j/run-zero/pkg/github"
	"github.com/el-j/run-zero/pkg/state"
)

// Reaper enforces idle timeouts, zombie runner pruning, and unregistered runner teardown.
type Reaper struct {
	driver    driver.RunnerDriver
	ghClient  *github.Client
	timeouts  Timeouts
	firstSeen map[string]float64
	// observed is what GitHub last reported about each local runner, by name.
	observed map[string]observation
	// presences is whether GitHub saw a runner online or offline, by name.
	presences map[string]presence
	// recoveries are the runs being cancelled and re-run after losing their runner,
	// by run ID, kept in recoveryFile (when set) across restarts.
	recoveries   map[int64]*recovery
	recoveryFile string
	// orphansListed is when a repo's jobs were last listed to find a zombie's, by repo.
	orphansListed map[string]time.Time
	// hosted are the runners that ran on this host, by name.
	// kept in hostedFile (when set) across restarts: the absence of any other
	// runner from this host means nothing.
	hosted     map[string]hostedRunner
	hostedFile string
	// goneSince is the unix time GitHub first called a local runner offline or
	// did not list it, by name; an online reading ends it.
	goneSince map[string]float64
	// held are the jobs GitHub says runners execute, by runner name, as of
	// jobsAt. jobRepos are the repos whose jobs could all be listed then; nil when
	// ObserveJobs was never called.
	held     map[string]heldJob
	jobRepos map[string]bool
	jobsAt   time.Time
	// workers is what the last look into each local runner showed, by name.
	workers      map[string]workerReading
	probeTimeout time.Duration
	// vetoes are the logged reasons for not stopping or cancelling something.
	vetoes map[string]veto
	// exec runs commands on the host; nil means none may be run.
	exec driver.CmdExecutor
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Logf, when set, receives notable actions such as cancelled zombie jobs.
	Logf func(format string, args ...any)
}

// NewReaper creates a self-healing reaper instance.
func NewReaper(d driver.RunnerDriver, ghClient *github.Client, timeouts Timeouts) *Reaper {
	if timeouts.IdleSeconds <= 0 {
		timeouts = DefaultTimeouts()
	}
	return &Reaper{
		driver:    d,
		ghClient:  ghClient,
		timeouts:  timeouts,
		firstSeen: make(map[string]float64),

		observed:   make(map[string]observation),
		presences:  make(map[string]presence),
		recoveries: make(map[int64]*recovery),

		orphansListed: make(map[string]time.Time),
		hosted:        make(map[string]hostedRunner),
		goneSince:     make(map[string]float64),
		held:          make(map[string]heldJob),
		workers:       make(map[string]workerReading),
		vetoes:        make(map[string]veto),
		probeTimeout:  probeTimeout,
	}
}

// SetExecutor lets the reaper run commands on the host through exec. Without
// it leftover emulators are not looked for.
func (r *Reaper) SetExecutor(exec driver.CmdExecutor) {
	r.exec = exec
}

// Reconcile executes a full reap pass across local active runners.
// It queries GitHub runner registrations for repos that have active runners,
// classifies each runner against registration and age timeouts, tears down
// orphaned/idle/stale runners via driver.StopRunner, and cleans up registrations from GitHub.
func (r *Reaper) Reconcile(
	ctx context.Context,
	localRunners []state.RunnerInfo,
	standbyCount int,
) []string {
	if len(localRunners) == 0 {
		return nil
	}

	registrations, conclusiveRepos := r.fetchRegistrations(ctx, localRunners)
	nowUnix := float64(r.now().Unix())
	reaped := r.ReconcileLocalRunners(ctx, localRunners, registrations, conclusiveRepos, nowUnix, standbyCount)
	r.deleteReapedRegistrations(ctx, localRunners, registrations, reaped)
	_ = r.ReapOrphanedEmulators(ctx, localRunners)
	return reaped
}

// fetchRegistrations lists GitHub runner registrations (by runner name) for
// every repo with a local runner, deleting dead offline runzero registrations on
// the way. conclusiveRepos records the repos whose listing succeeded and is not
// truncated: a runner may only be judged "unregistered" against its own repo's
// complete listing.
func (r *Reaper) fetchRegistrations(
	ctx context.Context,
	localRunners []state.RunnerInfo,
) (registrations map[string]Registration, conclusiveRepos map[string]bool) {
	registrations = make(map[string]Registration)
	conclusiveRepos = make(map[string]bool)
	if r.ghClient == nil {
		return registrations, conclusiveRepos
	}

	local := runnerNames(localRunners)
	repoMap := make(map[string]bool)
	for _, runner := range localRunners {
		if runner.TargetRepo != "" {
			repoMap[runner.TargetRepo] = true
		}
	}
	for repo := range repoMap {
		regs, err := r.ghClient.ListRunners(ctx, repo, "")
		if err != nil {
			continue
		}
		conclusiveRepos[repo] = len(regs) < fullRunnerPage
		for _, reg := range regs {
			registrations[reg.Name] = Registration{
				ID:     reg.ID,
				Name:   reg.Name,
				Status: reg.Status,
				Busy:   reg.Busy,
				Scope:  reg.Scope,
				Labels: reg.Labels,
			}
		}
		r.cleanOfflineRunners(ctx, repo, regs, local)
	}
	return registrations, conclusiveRepos
}

// cleanOfflineRunners deletes the registrations of runzero runners of this host
// that have been offline for staleAfter and no longer run here. A zombie (offline but
// still busy) holds an orphaned job, and GitHub refuses to delete a busy
// runner, so its job is cancelled first.
func (r *Reaper) cleanOfflineRunners(ctx context.Context, repo string, regs []github.RunnerRegistration, local map[string]bool) {
	var dead []github.RunnerRegistration
	zombies := false
	for _, reg := range regs {
		if !strings.HasPrefix(reg.Name, runnerPrefix) {
			continue
		}
		if reg.Status != "offline" {
			r.noteOnline(reg.Name, !local[reg.Name])
			continue
		}
		_, ours := r.hosted[reg.Name]
		if r.noteOffline(reg.Name) && !local[reg.Name] && ours {
			dead = append(dead, reg)
			zombies = zombies || reg.Busy
		}
	}
	if zombies {
		r.cancelOrphanedJobs(ctx, repo, local)
	}
	for _, reg := range dead {
		if r.deleteDue(reg.Name) && r.gone(ctx, reg.Name) {
			_ = r.ghClient.DeleteRunner(ctx, repo, "", reg.ID)
		}
	}
}

// cancelOrphanedJobs recovers the jobs of repo held by dead runners. The repo
// need not be tracked, so its jobs are listed here (compare RecoverStaleJobs),
// every staleAfter only: a recovery may wait for other jobs for hours.
func (r *Reaper) cancelOrphanedJobs(ctx context.Context, repo string, local map[string]bool) {
	if r.now().Sub(r.orphansListed[repo]) < staleAfter {
		return
	}
	r.orphansListed[repo] = r.now()
	jobs, err := r.ghClient.ListActiveJobs(ctx, repo)
	if err != nil && !errors.Is(err, github.ErrJobsIncomplete) { // a run's jobs say themselves if some are missing
		return
	}
	r.recoverJobs(ctx, local, jobs)
}

// now returns the current time on the reaper's clock.
func (r *Reaper) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Reaper) logf(format string, args ...any) {
	if r.Logf != nil {
		r.Logf(format, args...)
	}
}

// deleteReapedRegistrations removes the GitHub registration of every reaped runner.
func (r *Reaper) deleteReapedRegistrations(
	ctx context.Context,
	localRunners []state.RunnerInfo,
	registrations map[string]Registration,
	reaped []string,
) {
	if r.ghClient == nil || len(reaped) == 0 {
		return
	}
	reapedMap := make(map[string]bool)
	for _, id := range reaped {
		reapedMap[id] = true
	}
	for _, runner := range localRunners {
		if !reapedMap[runner.ID] && !reapedMap[runner.Name] {
			continue
		}
		if reg, ok := registrations[runner.Name]; ok {
			_ = r.ghClient.DeleteRunner(ctx, runner.TargetRepo, "", reg.ID)
		}
	}
}

// ReconcileLocalRunners evaluates local runners against GitHub registrations and reaps dead/idle runners.
// conclusiveRepos lists the repos whose registrations were fetched successfully.
func (r *Reaper) ReconcileLocalRunners(
	ctx context.Context,
	localRunners []state.RunnerInfo,
	registrations map[string]Registration,
	conclusiveRepos map[string]bool,
	nowUnix float64,
	standbyCount int,
) []string {
	standbyLeft := standbyCount
	var reapedIDs []string

	findings := make([]finding, len(localRunners))
	var suspects []state.RunnerInfo
	for i, runner := range localRunners {
		var regPtr *Registration
		if reg, ok := registrations[runner.Name]; ok {
			regPtr = &reg
		}
		f := r.examine(runner, regPtr, conclusiveRepos[runner.TargetRepo], nowUnix)
		if f.classify(false, r.timeouts) != ActionKeep {
			suspects = append(suspects, runner)
		}
		findings[i] = f
	}
	r.probe(ctx, suspects, probeTTL)

	for _, f := range findings {
		action := r.verdict(f)
		if action == ActionKeep {
			continue
		}
		// Stopping the runners before this one took time, and so may have finding
		// out about it: it may have picked up a job since.
		r.probe(ctx, []state.RunnerInfo{f.runner}, 0)
		if r.verdict(f) != action {
			continue
		}
		switch action {
		case ActionReapIdle:
			// Only standby runners are exempt: one spawned for a job that went
			// elsewhere, or started by hand, is not kept warm.
			if standbyLeft > 0 && f.runner.JobID == nil && f.runner.RunID == nil && !driver.IsManualRunner(f.runner.Name) {
				standbyLeft--
				continue
			}
			if !r.stopIdle(ctx, f.runner, f.reg.ID) {
				continue
			}
			delete(registrations, f.runner.Name) // already deregistered
		case ActionReapUnregistered:
			if f.reg != nil && r.deregister(ctx, f.runner, f.reg.ID) {
				delete(registrations, f.runner.Name)
			} else if f.reg != nil && !r.workerless(f.runner.Name) {
				r.vetoed("reap/"+f.runner.Name, "[Reaper] 🛡️ Keeping runner "+f.runner.Name+", which GitHub did not let go: "+r.evidence(f))
				continue
			}
			r.stop(ctx, f.runner)
		case ActionCheckStaleBusy:
			r.stop(ctx, f.runner)
		}
		r.logf("[Reaper] 🧹 Stopping runner %s (%s): %s", f.runner.Name, f.runner.TargetRepo, r.evidence(f))
		reapedIDs = append(reapedIDs, f.runner.ID)
	}

	r.forgetGoneRunners(localRunners)
	return reapedIDs
}

// runnerAge returns seconds since the runner was created, or since this reaper
// first saw it when the creation time is unknown.
func (r *Reaper) runnerAge(runner state.RunnerInfo, nowUnix float64) float64 {
	if runner.CreatedAt != nil {
		// A creation time in the future (clock skew) is not trusted.
		if t, err := time.Parse(time.RFC3339, *runner.CreatedAt); err == nil && float64(t.Unix()) <= nowUnix {
			return nowUnix - float64(t.Unix())
		}
	}
	key := runnerKey(runner)
	seen, ok := r.firstSeen[key]
	if !ok {
		seen = nowUnix
		r.firstSeen[key] = seen
	}
	return nowUnix - seen
}

// forgetGoneRunners drops what was remembered about runners that no longer exist.
func (r *Reaper) forgetGoneRunners(localRunners []state.RunnerInfo) {
	liveKeys := make(map[string]bool, len(localRunners))
	liveNames := make(map[string]bool, len(localRunners))
	for _, runner := range localRunners {
		liveKeys[runnerKey(runner)] = true
		liveNames[runner.Name] = true
	}
	for name := range r.observed {
		if !liveNames[name] {
			delete(r.observed, name)
		}
	}
	for name := range r.goneSince {
		if !liveNames[name] {
			delete(r.goneSince, name)
		}
	}
	for name := range r.workers {
		if !liveNames[name] {
			delete(r.workers, name)
		}
	}
	for k := range r.firstSeen {
		if !liveKeys[k] {
			delete(r.firstSeen, k)
		}
	}
}

func runnerKey(runner state.RunnerInfo) string {
	if runner.ID == "" {
		return runner.Name
	}
	return runner.ID
}

// ReapOrphanedEmulators terminates leftover qemu-system-* emulator processes
// when no runner is executing a job. On Linux those of containers are host
// processes too, so none are touched unless that is certain.
func (r *Reaper) ReapOrphanedEmulators(ctx context.Context, localRunners []state.RunnerInfo) error {
	if r.exec == nil {
		return nil
	}
	for _, runner := range localRunners {
		_, holdsJob := r.held[runner.Name]
		if holdsJob || !r.jobRepos[runner.TargetRepo] || r.observed[runner.Name].Busy || strings.Contains(strings.ToLower(runner.Name), "android") {
			return nil
		}
	}
	if _, err := r.exec.Run(ctx, "pgrep", "-f", "qemu-system-"); err != nil {
		return nil // there are none, so the runners need not be looked into
	}
	r.probe(ctx, localRunners, probeTTL)
	for _, runner := range localRunners {
		if w := r.workers[runner.Name]; w.active || !w.known {
			return nil
		}
	}
	_, err := r.exec.Run(ctx, "pkill", "-f", "qemu-system-")
	return err
}
