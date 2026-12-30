package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/el-j/run-zero/pkg/driver"
	"github.com/el-j/run-zero/pkg/reaper"
	"github.com/el-j/run-zero/pkg/routing"
	"github.com/el-j/run-zero/pkg/scheduling"
	"github.com/el-j/run-zero/pkg/state"
)

// takenJob is a queued job run-zero serves; hostedLabel is the GitHub-hosted
// label its runner must carry, or "".
type takenJob struct {
	state.QueuedJob
	hostedLabel string
}

// takenJobs returns the queued jobs of repo that run-zero takes, as decided
// when they were collected this cycle.
func (s *Scaler) takenJobs(repo string, jobs []state.QueuedJob) []takenJob {
	var taken []takenJob
	for _, j := range jobs {
		if j.Status != "queued" {
			continue
		}
		d := s.routes[j.ID].decision
		if d.Reason == "" { // not collected through routeRepoJobs
			d = s.routeJob(j, repo)
		}
		if d.Take {
			taken = append(taken, takenJob{QueuedJob: j, hostedLabel: d.HostedLabel})
		}
	}
	return taken
}

// runningJobs maps the name of each runner executing a job to that job's ID,
// across all repos.
func runningJobs(jobsByRepo map[string][]state.QueuedJob) map[string]int64 {
	running := make(map[string]int64)
	for _, jobs := range jobsByRepo {
		for _, j := range jobs {
			if j.Status == "in_progress" && j.RunnerName != nil {
				running[*j.RunnerName] = j.ID
			}
		}
	}
	return running
}

// runnerServingJob returns the active runner already assigned to job, or nil.
// GitHub hands a job to any runner with matching labels, so a runner spawned
// for job may be executing another one and does not count: one the active jobs
// name (see runningJobs), or one missing from them, when only GitHub's busy flag
// tells.
func (s *Scaler) runnerServingJob(active []state.RunnerInfo, job state.QueuedJob, running map[string]int64) *state.RunnerInfo {
	for i := range active {
		if id, busy := running[active[i].Name]; busy && id != job.ID {
			continue
		}
		if jobMatchesRunner(job, &active[i]) && !s.steadilyBusy(active[i].Name) {
			return &active[i]
		}
	}
	return nil
}

// steadilyBusy reports whether GitHub keeps calling a runner busy.
func (s *Scaler) steadilyBusy(name string) bool {
	return s.reaper != nil && s.reaper.SteadilyBusy(name)
}

// runnerServesAny reports whether r is assigned to one of jobs.
func runnerServesAny(r *state.RunnerInfo, jobs []state.QueuedJob) bool {
	return slices.ContainsFunc(jobs, func(j state.QueuedJob) bool { return jobMatchesRunner(j, r) })
}

// runnerKey identifies a runner within one cycle.
func runnerKey(r *state.RunnerInfo) string { return r.ID + "/" + r.Name }

// spareRunnerFor returns an idle runner GitHub can hand job of repo to, or nil:
// one no other queued job counts on because it was spawned without a job, its
// own job went elsewhere, or GitHub calls it idle. Runners whose own job is
// queued are claimed before this is asked.
func (s *Scaler) spareRunnerFor(ctx context.Context, active []state.RunnerInfo, repo string, job state.QueuedJob, jobs []state.QueuedJob, running map[string]int64) *state.RunnerInfo {
	for i := range active {
		r := &active[i]
		if _, busy := running[r.Name]; busy || s.claimed[runnerKey(r)] {
			continue
		}
		if (!jobless(r) && !lostItsJob(r, jobs) && !s.onlineIdle(r.Name)) || s.steadilyBusy(r.Name) {
			continue
		}
		if s.canServe(ctx, r, repo, job) {
			return r
		}
	}
	return nil
}

// canServe reports whether GitHub can hand job of repo to r: r is registered
// for repo and carries every label the job asks for. A container is not enough
// for a job that needs a VM, although GitHub may still hand it over.
func (s *Scaler) canServe(ctx context.Context, r *state.RunnerInfo, repo string, job state.QueuedJob) bool {
	return r.TargetRepo == repo && routing.Serves(s.runnerLabels(r), job.Labels) &&
		(driver.BackendKind(r.Backend) != driver.KindDocker || !driver.IsVMBackend(s.resolveJobBackend(ctx, repo, job)))
}

// uncoveredJobFor reports whether a queued job run-zero takes, and no active
// runner is assigned to, can be served by r.
func (s *Scaler) uncoveredJobFor(ctx context.Context, r *state.RunnerInfo, active []state.RunnerInfo, allJobs []state.QueuedJob) bool {
	running := runningJobs(map[string][]state.QueuedJob{"": allJobs})
	return slices.ContainsFunc(allJobs, func(j state.QueuedJob) bool {
		return len(s.takenJobs(j.Repo, []state.QueuedJob{j})) == 1 &&
			s.runnerServingJob(active, j, running) == nil && s.canServe(ctx, r, j.Repo, j)
	})
}

// jobless reports whether r was spawned without a job.
func jobless(r *state.RunnerInfo) bool { return r.JobID == nil && r.RunID == nil }

// isStandby reports whether r belongs to the standby pool: spawned without a
// job, and not started by the user.
func isStandby(r *state.RunnerInfo) bool { return jobless(r) && !driver.IsManualRunner(r.Name) }

// lostItsJob reports whether the job r was spawned for runs on another runner.
func lostItsJob(r *state.RunnerInfo, jobs []state.QueuedJob) bool {
	return r.JobID != nil && slices.ContainsFunc(jobs, func(j state.QueuedJob) bool {
		return j.ID == *r.JobID && j.RunnerName != nil && *j.RunnerName != "" && *j.RunnerName != r.Name
	})
}

// registration returns what GitHub last reported about a runner.
func (s *Scaler) registration(name string) (reaper.Registration, bool) {
	if s.reaper == nil {
		return reaper.Registration{}, false
	}
	return s.reaper.Registration(name)
}

// onlineIdle reports whether GitHub last called a runner online without a job.
func (s *Scaler) onlineIdle(name string) bool {
	reg, ok := s.registration(name)
	return ok && !reg.Busy && reg.Status != "offline"
}

// runnerLabels returns the labels GitHub matches jobs for r against: the
// registered ones, else those it was spawned with (a standby runner's when
// that is unknown) plus the OS and architecture labels GitHub adds itself.
func (s *Scaler) runnerLabels(r *state.RunnerInfo) []string {
	if reg, ok := s.registration(r.Name); ok && len(reg.Labels) > 0 {
		return reg.Labels
	}
	labels := s.spawnLabels[r.Name]
	if labels == nil {
		labels = []string{"self-hosted", "local", r.TargetArch}
	}
	platform := r.Platform
	if platform == "" {
		platform = scheduling.PlatformLinux
	}
	if platform == scheduling.PlatformMacOS {
		// Registered without GitHub's default labels.
		return append(slices.Clone(labels), platform)
	}
	arch := r.TargetArch
	if arch == "amd64" {
		arch = "x64"
	}
	return append(slices.Clone(labels), platform, arch)
}

// scaleUp spawns runners for queued jobs run-zero takes and no runner covers
// yet, by repo priority, up to MaxRunners. Jobs left to GitHub are skipped.
func (s *Scaler) scaleUp(ctx context.Context, active []state.RunnerInfo, tracked []string, jobsByRepo map[string][]state.QueuedJob) []state.RunnerInfo {
	s.claimed = make(map[string]bool)
	s.tokens = make(map[string]string)
	if s.state.GetSnapshot().AutoscalerStatus == "paused" || s.driver == nil {
		return active
	}
	running := runningJobs(jobsByRepo)
	repos := s.unpausedRepos(tracked)

	// Runners spawned for a queued job are spoken for before any job may count
	// on a spare one.
	waiting := make(map[string][]takenJob)
	for _, repo := range repos {
		for _, tj := range s.takenJobs(repo, jobsByRepo[repo]) {
			if r := s.runnerServingJob(active, tj.QueuedJob, running); r != nil {
				s.claimed[runnerKey(r)] = true
			} else {
				waiting[repo] = append(waiting[repo], tj)
			}
		}
	}
	for _, repo := range repos {
		for _, tj := range waiting[repo] {
			if r := s.spareRunnerFor(ctx, active, repo, tj.QueuedJob, jobsByRepo[repo], running); r != nil {
				s.claimed[runnerKey(r)] = true
				continue
			}
			active = s.serveJob(ctx, active, repo, tj, jobsByRepo, running)
		}
	}
	return active
}

// serveJob spawns a runner for one uncovered job if its platform is supported
// and has, or can be given, a free slot.
func (s *Scaler) serveJob(ctx context.Context, active []state.RunnerInfo, repo string, tj takenJob, jobsByRepo map[string][]state.QueuedJob, running map[string]int64) []state.RunnerInfo {
	job := tj.QueuedJob
	jobPlatform := scheduling.JobPlatform(job.Labels)
	targetArch := s.resolveJobArch(job, repo)
	if !s.driverSupports(jobPlatform, targetArch) {
		s.state.AppendLog(fmt.Sprintf("[Autoscaler] ⏳ Job %s needs %s; no %s driver is configured", job.Name, scheduling.PlatformDisplayName(jobPlatform), scheduling.PlatformDisplayName(jobPlatform)))
		return active
	}
	if s.isPlatformAtCapacity(active, jobPlatform) {
		if s.spawnBlocked(s.resolveJobBackend(ctx, repo, job) + "/" + targetArch) {
			return active // the freed slot could not be used
		}
		active = s.makeRoom(ctx, active, repo, job.Name, jobPlatform, jobsByRepo, running)
		if s.isPlatformAtCapacity(active, jobPlatform) {
			return active
		}
	}
	info := s.spawnForJob(ctx, repo, job, tj.hostedLabel)
	if info == nil {
		return active
	}
	s.claimed[runnerKey(info)] = true
	return append(active, *info)
}

// makeRoom stops idle runners no queued job counts on until platform has a free
// slot for a job of repo, so that a standby pool filling MAX_RUNNERS never
// starves a waiting job. Runners the user started stay. An idle runner that could
// serve the job itself never gets here: spareRunnerFor counts on it.
func (s *Scaler) makeRoom(ctx context.Context, active []state.RunnerInfo, repo, jobName, platform string, jobsByRepo map[string][]state.QueuedJob, running map[string]int64) []state.RunnerInfo {
	kept := slices.Clone(active)
	for i := 0; i < len(kept) && s.isPlatformAtCapacity(kept, platform); {
		r := &kept[i]
		_, busy := running[r.Name]
		_, polled := jobsByRepo[r.TargetRepo]
		if busy || s.claimed[runnerKey(r)] || driver.IsManualRunner(r.Name) || !samePlatform(r.Platform, platform) ||
			(!isStandby(r) && !polled) || !s.evictIdle(ctx, *r, repo, "to make room for job "+jobName) {
			i++
			continue
		}
		kept = slices.Delete(kept, i, i+1)
	}
	return kept
}

// samePlatform reports whether a runner platform ("" means Linux) is platform.
func samePlatform(runner, platform string) bool {
	if runner == "" {
		runner = scheduling.PlatformLinux
	}
	return strings.EqualFold(runner, platform)
}

// evictIdle stops a runner GitHub confirms is idle and logs why. Its successor
// is for successorRepo and needs a registration token: without one, r stays.
func (s *Scaler) evictIdle(ctx context.Context, r state.RunnerInfo, successorRepo, why string) bool {
	if !s.onlineIdle(r.Name) || !s.holdToken(ctx, successorRepo) || !s.reaper.EvictIdle(ctx, r) {
		return false
	}
	s.state.AppendLog(fmt.Sprintf("[Autoscaler] 🔁 Stopped idle runner '%s' for %s %s", r.Name, r.TargetRepo, why))
	return true
}

// holdToken makes sure a registration token for repo is at hand for the rest of
// this cycle (GitHub accepts one for several runners). It asks at most once per
// cycle; a failure is logged and pauses spawns for this repo only.
func (s *Scaler) holdToken(ctx context.Context, repo string) bool {
	if token, asked := s.tokens[repo]; asked {
		return token != ""
	}
	key := "token/" + repo
	if s.spawnBlocked(key) {
		return false
	}
	token, err := s.ghClient.CreateRegistrationToken(ctx, repo, s.conf().Org)
	s.tokens[repo] = token
	if err != nil {
		s.state.AppendLog(fmt.Sprintf("[Autoscaler] ❌ Failed to get registration token for %s: %v", repo, err))
		s.noteSpawnFailure(ctx, key, "", err)
		return false
	}
	delete(s.spawnBackoff, key)
	return true
}

// recoverStaleJobs flags in-progress jobs whose runner is gone and has the
// reaper cancel and re-run their runs.
func (s *Scaler) recoverStaleJobs(ctx context.Context, active []state.RunnerInfo, allJobs []state.QueuedJob) {
	if s.reaper == nil {
		return
	}
	stale := s.reaper.RecoverStaleJobs(ctx, active, allJobs)
	for i := range allJobs {
		allJobs[i].StaleReason = stale[allJobs[i].ID]
	}
}

// markIdle returns active with the runners GitHub reports online without a job
// marked idle. One that lost its job to another runner no longer shows it.
func (s *Scaler) markIdle(active []state.RunnerInfo, allJobs []state.QueuedJob) []state.RunnerInfo {
	marked := slices.Clone(active)
	for i := range marked {
		r := &marked[i]
		if !s.onlineIdle(r.Name) || runnerServesAny(r, allJobs) {
			continue
		}
		r.Idle = true
		r.JobID, r.RunID, r.JobURL, r.RunURL, r.JobName, r.WorkflowName = nil, nil, nil, nil, nil, nil
	}
	return marked
}
