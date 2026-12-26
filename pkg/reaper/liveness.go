package reaper

import (
	"context"
	"fmt"
	"time"

	"github.com/el-j/run-zero/pkg/driver"
	"github.com/el-j/run-zero/pkg/state"
)

const (
	// probeTimeout bounds one look into the suspected runners, which are all
	// asked at once: a slow host must not hold up the scale cycle.
	probeTimeout = 10 * time.Second
	// probeTTL is how long a look into a runner is reused, i.e. for one cycle.
	probeTTL = 5 * time.Second
	// hostedFor is how long a runner that ran here is remembered after it is gone
	// and GitHub no longer lists a job on it.
	hostedFor = 24 * time.Hour
	// noEvidenceAfter is how long GitHub must call a runner offline or missing
	// before it is stopped although nothing could look for its worker.
	noEvidenceAfter = 2 * time.Hour
)

// heldJob is the job GitHub says a runner executes.
type heldJob struct {
	id    int64
	steps int
	step  string
	moved time.Time // when it was first seen at this step
	seen  time.Time // when it was last listed as in progress
}

// workerReading is what a look into a runner showed.
type workerReading struct {
	active, known bool
	at            time.Time
	absentSince   time.Time // since when every look found no worker; zero if the last did not
}

// hostedRunner is a runner that ran on this host.
type hostedRunner struct {
	Backend string    `json:"backend"`
	seen    time.Time // when it was last listed here, or GitHub listed a job on it
}

type veto struct {
	reason string
	at     time.Time
}

// finding is everything known about a local runner in one pass, apart from what
// a look into it shows.
type finding struct {
	runner          state.RunnerInfo
	reg             *Registration
	conclusive      bool
	age, idle, busy float64
}

func (f finding) classify(working bool, timeouts Timeouts) Action {
	return Classify(f.age, f.idle, f.busy, working, f.reg, f.conclusive, timeouts)
}

// ObserveJobs tells the reaper which jobs are active, by repo. A repo whose jobs
// could not be listed must be absent, and one of which only some could be listed
// incomplete. It is called at the start of every cycle.
func (r *Reaper) ObserveJobs(jobsByRepo map[string][]state.QueuedJob, incomplete map[string]bool) {
	r.jobsAt = r.now()
	r.jobRepos = make(map[string]bool, len(jobsByRepo))
	for repo, jobs := range jobsByRepo {
		r.jobRepos[repo] = !incomplete[repo]
		for _, j := range jobs {
			if name := runzeroRunner(j); name != "" {
				r.hold(name, j)
			}
		}
	}
	old := func(t time.Time) bool { return r.jobsAt.Sub(t) > recoveryWindow }
	for name, h := range r.held {
		if old(h.seen) {
			delete(r.held, name)
		}
	}
	r.forgetHosted()
	for key, v := range r.vetoes {
		if old(v.at) {
			delete(r.vetoes, key)
		}
	}
}

// hold records that GitHub says runner name is executing j.
func (r *Reaper) hold(name string, j state.QueuedJob) {
	h := heldJob{id: j.ID, moved: r.jobsAt, seen: r.jobsAt}
	if j.StepsCompleted != nil {
		h.steps = *j.StepsCompleted
	}
	if j.CurrentStep != nil {
		h.step = *j.CurrentStep
	}
	if prev, ok := r.held[name]; ok && prev.id == h.id && prev.steps == h.steps && prev.step == h.step {
		h.moved = prev.moved
	}
	r.held[name] = h
}

// holdsJob reports whether GitHub listed a job of runner name as in progress at
// most slack before the last ObserveJobs.
func (r *Reaper) holdsJob(name string, slack time.Duration) bool {
	h, ok := r.held[name]
	return ok && r.jobsAt.Sub(h.seen) <= slack
}

// moving reports whether the job of runner name reached a new step within the
// last staleAfter, which a dead runner cannot do.
func (r *Reaper) moving(name string) bool {
	return r.now().Sub(r.held[name].moved) < staleAfter
}

// examine updates what is remembered about a local runner and sums it up.
func (r *Reaper) examine(runner state.RunnerInfo, reg *Registration, conclusive bool, nowUnix float64) finding {
	r.NoteHosted(runner)
	f := finding{runner: runner, reg: reg, conclusive: conclusive, age: r.runnerAge(runner, nowUnix)}
	f.idle, f.busy = r.observe(runner.Name, reg, conclusive, nowUnix)
	switch {
	case reg != nil && reg.Status != "offline":
		if _, back := r.goneSince[runner.Name]; back {
			delete(r.goneSince, runner.Name)
			delete(r.workers, runner.Name) // what was seen in it before is no longer proof
		}
	case reg != nil || conclusive:
		since, ok := r.goneSince[runner.Name]
		if !ok {
			since = nowUnix
			r.goneSince[runner.Name] = since
		}
		f.age = min(f.age, nowUnix-since) // a blip is not a death
	}
	return f
}

// probe looks into runners for a job being executed, unless it did less than
// maxAge ago. What takes too long is left unknown.
func (r *Reaper) probe(ctx context.Context, runners []state.RunnerInfo, maxAge time.Duration) {
	prober, ok := r.driver.(driver.WorkerProber)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, r.probeTimeout)
	defer cancel()
	type answer struct {
		name          string
		active, known bool
		absentSince   time.Time
	}
	answers := make(chan answer, len(runners)) // late ones are dropped
	pending := 0
	for _, runner := range runners {
		last := r.workers[runner.Name]
		if r.now().Sub(last.at) < maxAge {
			continue
		}
		r.workers[runner.Name] = workerReading{at: r.now()}
		pending++
		go func() {
			active, known := prober.WorkerActive(ctx, runner)
			answers <- answer{runner.Name, active, known, last.absentSince}
		}()
	}
	for ; pending > 0; pending-- {
		select {
		case a := <-answers:
			w := r.workers[a.name]
			w.active, w.known = a.active, a.known
			if a.known && !a.active {
				w.absentSince = a.absentSince
				if w.absentSince.IsZero() {
					w.absentSince = r.now()
				}
			}
			r.workers[a.name] = w
		case <-ctx.Done():
			return
		}
	}
}

// MayBeWorking says why a runner may be executing a job right now, or "" when it
// verifiably does not.
func (r *Reaper) MayBeWorking(ctx context.Context, runner state.RunnerInfo) string {
	if why := r.working(ctx, runner, probeTTL); why != "" || r.workers[runner.Name].known {
		return why
	}
	return "its worker process could not be looked for"
}

// working says what shows that a runner is executing a job right now, or "", as
// of a look into it at most maxAge ago.
func (r *Reaper) working(ctx context.Context, runner state.RunnerInfo, maxAge time.Duration) string {
	if r.holdsJob(runner.Name, 0) {
		return fmt.Sprintf("GitHub says it is executing job #%d", r.held[runner.Name].id)
	}
	r.probe(ctx, []state.RunnerInfo{runner}, maxAge)
	if r.workers[runner.Name].active {
		return "its worker process is running"
	}
	return ""
}

// verdict decides what happens to a local runner. It is working if GitHub calls
// it busy, if a job is in progress on it, or if its worker process runs. GitHub's
// silence proves nothing, and neither does a look that failed.
func (r *Reaper) verdict(f finding) Action {
	name := f.runner.Name
	suspected := f.classify(false, r.timeouts)
	if suspected == ActionKeep {
		return ActionKeep
	}
	w := r.workers[name]
	claimed := (f.reg != nil && f.reg.Busy) || r.holdsJob(name, staleAfter)
	// GitHub keeps calling a runner busy after its death. That it is neither
	// online nor has had a worker for a while proves the claim wrong.
	disproved := suspected == ActionReapUnregistered && r.workerless(name)

	action := f.classify(w.active || (claimed && !disproved), r.timeouts)
	switch action {
	case ActionCheckStaleBusy:
		// GitHub ends a job that takes too long itself.
		if !r.workerless(name) || r.now().Sub(r.held[name].moved) <= time.Duration(r.timeouts.BusySeconds)*time.Second {
			action = ActionKeep
		}
	case ActionReapUnregistered:
		if (!w.known && f.age <= noEvidenceAfter.Seconds()) || (w.known && r.unlisted(f.runner) && !r.workerless(name)) {
			action = ActionKeep
		}
	}
	if action == ActionKeep {
		r.vetoed("reap/"+name, "[Reaper] 🛡️ Keeping runner "+name+", which may be working: "+r.evidence(f))
	}
	return action
}

// workerless reports whether every look into runner name for the last staleAfter
// or longer succeeded and found no worker process.
func (r *Reaper) workerless(name string) bool {
	w := r.workers[name]
	return w.known && !w.active && r.now().Sub(w.absentSince) >= staleAfter
}

// unlisted reports whether the active jobs of a runner's repo are not all known.
func (r *Reaper) unlisted(runner state.RunnerInfo) bool {
	return r.jobRepos != nil && !r.jobRepos[runner.TargetRepo]
}

// evidence describes what a verdict about a runner rests on.
func (r *Reaper) evidence(f finding) string {
	reg := "not registered on GitHub"
	switch {
	case f.reg != nil && f.reg.Busy:
		reg = f.reg.Status + " and busy on GitHub"
	case f.reg != nil:
		reg = f.reg.Status + " on GitHub"
	}
	job := "no job in progress on it"
	switch {
	case r.holdsJob(f.runner.Name, staleAfter):
		job = fmt.Sprintf("job #%d in progress on it", r.held[f.runner.Name].id)
	case r.unlisted(f.runner):
		job = "its repo's jobs could not all be listed"
	}
	worker := "worker process unknown"
	switch w := r.workers[f.runner.Name]; {
	case w.active:
		worker = "worker process running"
	case w.known:
		worker = "no worker process"
	}
	return reg + ", " + job + ", " + worker
}

// gone reports whether runner name no longer exists on this host, asking the
// host again: this cycle's list may have been incomplete.
func (r *Reaper) gone(ctx context.Context, name string) bool {
	if r.driver == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, r.probeTimeout)
	defer cancel()
	present, known := driver.Locate(ctx, r.driver, state.RunnerInfo{Name: name, Backend: r.hosted[name].Backend})
	if known && !present {
		return true
	}
	why := "it still exists on this host"
	if !known {
		why = "this host could not be asked whether it still exists"
	}
	r.vetoed("cancel/"+name, "[Reaper] 🛡️ Not cancelling anything on runner "+name+", which GitHub calls dead: "+why)
	return false
}

// vetoed logs why something was not done, once until the reason changes.
func (r *Reaper) vetoed(key, reason string) {
	if r.vetoes[key].reason != reason {
		r.vetoes[key] = veto{reason: reason, at: r.now()}
		r.logf("%s", reason)
	}
}
