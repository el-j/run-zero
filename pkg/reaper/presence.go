package reaper

import (
	"context"
	"time"

	"github.com/el-j/run-zero/pkg/state"
)

// presence is whether GitHub last saw a runner online or offline.
type presence struct {
	offlineSince time.Time // zero while online
	onlineSince  time.Time // zero while offline
	checked      time.Time
	elsewhere    bool      // seen online without running locally: another host serves it
	foreign      bool      // elsewhere for so long that it cannot be a dead one of ours
	lastDelete   time.Time // last attempt to delete its registration while offline
}

// noteOnline records that GitHub sees runner name online.
func (r *Reaper) noteOnline(name string, elsewhere bool) {
	p := r.presences[name]
	since := p.onlineSince
	if since.IsZero() {
		since = r.now()
	}
	_, ours := r.hosted[name]
	foreign := elsewhere && !ours && (p.foreign || r.now().Sub(since) >= foreignAfter)
	r.presences[name] = presence{checked: r.now(), elsewhere: elsewhere, onlineSince: since, foreign: foreign}
}

// noteOffline records that GitHub sees runner name offline, or not at all, and
// reports whether it has for staleAfter: a shorter blip proves nothing.
func (r *Reaper) noteOffline(name string) bool {
	p := r.presences[name]
	if p.offlineSince.IsZero() {
		p.offlineSince = r.now()
	}
	p.checked, p.elsewhere, p.onlineSince = r.now(), false, time.Time{}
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
// been offline for staleAfter. Another host's runner cannot be judged from here:
// that host recovers its jobs. One seen online, served by another run-zero
// host, is looked up again only after staleAfter.
func (r *Reaper) isDead(ctx context.Context, repo, name string, listings map[string]map[string]string) bool {
	if r.presences[name].elsewhere && r.now().Sub(r.presences[name].checked) < staleAfter {
		return false
	}
	switch r.heartbeat(ctx, repo, name, listings) {
	case "":
		return false
	case "offline":
		return r.noteOffline(name) && !r.presences[name].foreign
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
