package reaper

import (
	"context"
	"time"

	"github.com/el-j/run-zero/pkg/state"
)

// presence is whether GitHub last saw a runner online or offline.
type presence struct {
	offlineSince time.Time // zero while online
	checked      time.Time
	elsewhere    bool      // seen online without being listed locally
	lastDelete   time.Time // last attempt to delete its registration while offline
}

// noteOnline records that GitHub sees runner name online.
func (r *Reaper) noteOnline(name string, elsewhere bool) {
	r.presences[name] = presence{checked: r.now(), elsewhere: elsewhere}
}

// noteOffline records that GitHub sees runner name offline, or not at all, and
// reports whether it has for staleAfter: a shorter blip proves nothing.
func (r *Reaper) noteOffline(name string) bool {
	p := r.presences[name]
	if p.offlineSince.IsZero() {
		p.offlineSince = r.now()
	}
	p.checked, p.elsewhere = r.now(), false
	r.presences[name] = p
	return r.now().Sub(p.offlineSince) >= staleAfter
}

// deleteDue reports whether to try (again) to delete the registration of runner
// name, noted offline before, and counts it as tried: GitHub refuses while the
// runner is busy, so attempts are staleAfter apart.
func (r *Reaper) deleteDue(name string) bool {
	p := r.presences[name]
	if r.now().Sub(p.lastDelete) < staleAfter {
		return false
	}
	p.lastDelete = r.now()
	r.presences[name] = p
	return true
}

// online reports whether GitHub last saw runner name online.
func (r *Reaper) online(name string) bool {
	p, known := r.presences[name]
	return known && p.offlineSince.IsZero()
}

// isDead reports whether runner name of repo, which does not run locally, has
// been offline for staleAfter. Only one that ran on this host can be judged from
// here: another run-zero host recovers the jobs of its own. One seen online is
// looked up again only after staleAfter.
func (r *Reaper) isDead(ctx context.Context, repo, name string, listings map[string]map[string]string) bool {
	if _, ours := r.hosted[name]; !ours {
		return false
	}
	if r.presences[name].elsewhere && r.now().Sub(r.presences[name].checked) < staleAfter {
		return false
	}
	switch r.heartbeat(ctx, repo, name, listings) {
	case "":
		return false
	case "offline":
		return r.noteOffline(name)
	}
	r.noteOnline(name, true)
	return false
}

// runnerNames returns the set of names of runners.
func runnerNames(runners []state.RunnerInfo) map[string]bool {
	names := make(map[string]bool, len(runners))
	for _, runner := range runners {
		names[runner.Name] = true
	}
	return names
}
