package reaper

import (
	"context"

	"github.com/el-j/run-zero/pkg/state"
)

// observation is what GitHub reported about a local runner in the last pass
// that could read its registration.
type observation struct {
	Registration
	idleSince  float64 // unix time it was first seen online without a job
	busySince  float64 // unix time it was first seen busy
	busyPasses int     // consecutive passes it was busy
}

// observe records a runner's registration and returns how many seconds it has
// been online without a job, or busy with one (0 while that does not apply or is
// unknown). A failed listing (reg nil, not conclusive) keeps the previous
// observation.
func (r *Reaper) observe(name string, reg *Registration, conclusive bool, nowUnix float64) (idle, busy float64) {
	if reg == nil {
		if conclusive {
			delete(r.observed, name)
		}
		return 0, 0
	}
	prev, seen := r.observed[name]
	o := observation{Registration: *reg, idleSince: nowUnix, busySince: nowUnix}
	switch {
	case reg.Busy:
		o.busyPasses = prev.busyPasses + 1
		if prev.Busy {
			o.busySince = prev.busySince
		}
	case seen && !prev.Busy && prev.Status != "offline":
		o.idleSince = prev.idleSince
	}
	r.observed[name] = o
	switch {
	case reg.Busy:
		return 0, nowUnix - o.busySince
	case reg.Status == "offline":
		return 0, 0
	}
	return nowUnix - o.idleSince, 0
}

// Registration returns what GitHub last reported about a local runner.
func (r *Reaper) Registration(name string) (Registration, bool) {
	o, ok := r.observed[name]
	return o.Registration, ok
}

// SteadilyBusy reports whether GitHub called the runner busy in the last two
// passes. A single busy reading may just be newer than the job list it is
// compared with.
func (r *Reaper) SteadilyBusy(name string) bool {
	return r.observed[name].busyPasses >= 2
}

// EvictIdle stops a runner that is online without a job, and reports whether
// it did. Working, offline and not yet registered runners are left alone.
func (r *Reaper) EvictIdle(ctx context.Context, runner state.RunnerInfo) bool {
	o, ok := r.observed[runner.Name]
	if !ok || o.Busy || o.Status == "offline" {
		return false
	}
	if why := r.working(ctx, runner, 0); why != "" {
		r.vetoed("evict/"+runner.Name, "[Reaper] 🛡️ Keeping runner "+runner.Name+", which GitHub calls idle: "+why)
		return false
	}
	if !r.stopIdle(ctx, runner, o.ID) {
		return false
	}
	delete(r.observed, runner.Name)
	return true
}

// stopIdle removes an idle runner. Its registration is deleted first: GitHub
// refuses that for a runner executing a job, so one that picked up a job after
// it was last listed is kept.
func (r *Reaper) stopIdle(ctx context.Context, runner state.RunnerInfo, registrationID int64) bool {
	if r.ghClient != nil {
		if err := r.ghClient.DeleteRunner(ctx, runner.TargetRepo, "", registrationID); err != nil {
			return false
		}
	}
	r.stop(ctx, runner)
	return true
}

// deregister deletes the registration of an offline runner, at most every
// staleAfter, and reports whether it is gone. GitHub refuses that for a runner
// executing a job.
func (r *Reaper) deregister(ctx context.Context, runner state.RunnerInfo, registrationID int64) bool {
	if r.ghClient == nil {
		return true
	}
	return r.deleteDue(runner.Name) && r.ghClient.DeleteRunner(ctx, runner.TargetRepo, "", registrationID) == nil
}

// stop tears a runner down by ID, falling back to its name.
func (r *Reaper) stop(ctx context.Context, runner state.RunnerInfo) {
	if r.driver == nil {
		return
	}
	if err := r.driver.StopRunner(ctx, runner.ID); err != nil && runner.Name != "" && runner.Name != runner.ID {
		_ = r.driver.StopRunner(ctx, runner.Name)
	}
}
