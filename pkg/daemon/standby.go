package daemon

import (
	"context"

	"github.com/el-j/run-zero/pkg/routing"
	"github.com/el-j/run-zero/pkg/state"
)

// standbyHostedLabel is the GitHub-hosted label pre-warmed standby runners claim.
const standbyHostedLabel = "ubuntu-latest"

// topUpStandby keeps MIN_RUNNERS idle runners warm once queued jobs are served,
// so the next job starts without waiting for a spawn. Standby runners are
// spread round-robin across the tracked, unpaused repos in priority order (in
// ORG mode they register at org scope and serve any of the org's repos), and
// the pool never pushes the fleet past MAX_RUNNERS.
//
// While run-zero takes hosted-label jobs, or auto mode is within the margin of
// doing so, the pool is pre-warmed: it consists of runners that claim the
// hosted label, for the repos whose jobs would be taken. A job that would fail
// for lack of minutes then finds a runner already online.
func (s *Scaler) topUpStandby(ctx context.Context, active []state.RunnerInfo, tracked []string) []state.RunnerInfo {
	if s.driver == nil || s.conf().MinRunners <= 0 || s.state.GetSnapshot().AutoscalerStatus == "paused" {
		return active
	}
	repos, label := s.standbyTargets(ctx, tracked)
	if len(repos) == 0 {
		return active
	}

	active, ready := s.replaceStandby(ctx, active, repos, label != "")
	missing := s.conf().MinRunners - ready
	for ; missing > 0 && len(active) < s.conf().MaxRunners; missing-- {
		repo := repos[s.standbyCursor%len(repos)]
		s.standbyCursor++
		info := s.spawnRunner(ctx, repo, nil, label)
		if info == nil {
			break // backing off or GitHub/driver failure; retry next cycle
		}
		active = append(active, *info)
	}
	return active
}

// standbyTargets returns the repos standby runners register for and the hosted
// label they claim: the repos whose hosted-label jobs run-zero takes or is about
// to take, else every unpaused repo without such a label.
func (s *Scaler) standbyTargets(ctx context.Context, tracked []string) (repos []string, label string) {
	all := s.unpausedRepos(tracked)
	policy := s.routingPolicy()
	policy.WasZero = true // adds the margin to the threshold: about to switch counts
	for _, repo := range all {
		if policy.Mode != routing.ModeZero && policy.Mode != routing.ModeGitHub {
			s.readVisibility(ctx, repo)
		}
		if routing.Decide(policy, routing.Job{Private: s.visibility[repo], Labels: []string{standbyHostedLabel}}).Take {
			repos = append(repos, repo)
		}
	}
	if len(repos) > 0 {
		return repos, standbyHostedLabel
	}
	return all, ""
}

// replaceStandby stops idle standby runners that lack the hosted label while
// the pool is pre-warmed, or still claim it when it no longer is, and returns
// the remaining fleet and how many idle standby runners are as wanted. One that
// is busy, or that a queued job counts on, is no longer standing by. Nothing is
// stopped while its successor, for the next of repos, could not be spawned.
func (s *Scaler) replaceStandby(ctx context.Context, active []state.RunnerInfo, repos []string, prewarm bool) (kept []state.RunnerInfo, ready int) {
	evicted := 0
	for i := range active {
		r := &active[i]
		next := repos[(s.standbyCursor+evicted)%len(repos)]
		reg, _ := s.registration(r.Name)
		switch {
		case !isStandby(r) || reg.Busy || s.claimed[runnerKey(r)]:
		case routing.Serves(s.runnerLabels(r), []string{standbyHostedLabel}) == prewarm:
			ready++
		case !s.standbyBlocked(ctx, next) && s.evictIdle(ctx, *r, next, "to replace it in the standby pool"):
			evicted++
			continue
		}
		kept = append(kept, *r)
	}
	return kept, ready
}

// standbyBlocked reports whether spawning a standby runner for repo is backing off.
func (s *Scaler) standbyBlocked(ctx context.Context, repo string) bool {
	anyJob := state.QueuedJob{}
	return s.spawnBlocked(s.resolveJobBackend(ctx, repo, anyJob) + "/" + s.resolveJobArch(anyJob, repo))
}

// unpausedRepos lists the tracked repos that are not paused, by priority.
func (s *Scaler) unpausedRepos(tracked []string) []string {
	var repos []string
	for _, repo := range s.priorityMgr.SortRepos(tracked) {
		if !s.priorityMgr.IsPaused(repo) {
			repos = append(repos, repo)
		}
	}
	return repos
}
