package builder

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
)

// The bridge may still be starting when the autoscaler boots; VM status is
// re-inspected this many times before golden VMs are treated as unavailable.
var (
	reconcileVMRetries    = 3
	reconcileVMRetryDelay = 5 * time.Second
	// reconcilePollInterval is how often the startup check looks whether a build
	// that was already running (e.g. the scaler's own rebuild) has finished.
	reconcilePollInterval = 2 * time.Second
	// Builds of the startup check wait for the runners to be idle: looked at every
	// idlePollInterval, but no longer than idleWaitMax.
	idlePollInterval = 15 * time.Second
	idleWaitMax      = 30 * time.Minute
)

// PlanStartupBuilds returns the images that need building, in order: missing
// before stale, containers before VMs (minutes vs. tens of minutes), host arch
// before the other. Unavailable images (golden VMs without OrbStack) and arches
// excluded by runnerArch ("both", "arm64", "amd64") are skipped.
func PlanStartupBuilds(st ImagesStatusResponse, runnerArch, hostArch string) []ImageBuildItem {
	var items []ImageBuildItem
	add := func(imgs []InfrastructureImageStatus, kind string) {
		for _, im := range imgs {
			if runnerArch != "" && runnerArch != "both" && runnerArch != "all" && im.Arch != runnerArch {
				continue
			}
			switch im.Status {
			case "missing", string(StatusStale):
				items = append(items, ImageBuildItem{Kind: kind, Arch: im.Arch, Reason: im.Status})
			}
		}
	}
	add(st.ContainerImages, "container")
	add(st.VMImages, "vm")

	rank := func(it ImageBuildItem) int {
		r := 0
		if it.Reason != "missing" {
			r += 4
		}
		if it.Kind != "container" {
			r += 2
		}
		if it.Arch != hostArch {
			r++
		}
		return r
	}
	sort.SliceStable(items, func(i, j int) bool { return rank(items[i]) < rank(items[j]) })
	return items
}

// reconcileMode says what a pass of the image check builds, and under which trigger.
type reconcileMode struct {
	missingOnly bool // stale images are left to the startup check
	trigger     string
}

var (
	startupMode = reconcileMode{trigger: "startup"}
	healMode    = reconcileMode{missingOnly: true, trigger: "self-heal"}
)

// waitsForIdle reports whether builds of trigger leave the rest of a plan to
// the reconcile loop while runners are busy.
func waitsForIdle(trigger string) bool { return trigger == "startup" || trigger == "self-heal" }

// ReconcileOnStartup inspects all runner images and builds (trigger "startup")
// those missing or stale. It returns the last build it finished, or (nil, nil)
// when nothing needs building. What a build that was killed left behind is
// removed first. While runners are busy it waits without a build in progress,
// so that others can build meanwhile.
func (m *BuildManager) ReconcileOnStartup(ctx context.Context, ins *ImageInspector, runnerArch string) (*ImageBuildProgress, error) {
	if cleaned := m.gb.CleanInterrupted(ctx); len(cleaned) > 0 {
		m.appendLog(fmt.Sprintf("[BUILD] Deleted VMs left behind by interrupted builds: %s", strings.Join(cleaned, ", ")))
	}
	return m.reconcile(ctx, ins, runnerArch, startupMode)
}

// ReconcileMissing builds (trigger "self-heal") the images that are missing, for
// instance because their VM was deleted outside RunZero. Unlike the startup
// check it leaves stale images alone, never cleans up (a build may be running)
// and stays quiet when there is nothing to do.
func (m *BuildManager) ReconcileMissing(ctx context.Context, ins *ImageInspector, runnerArch string) (*ImageBuildProgress, error) {
	return m.reconcile(ctx, ins, runnerArch, healMode)
}

// reconcile builds what the plan of mode calls for, planning again after each
// build (the images may have changed meanwhile) until nothing is left. A failed
// build ends it, and every image is tried once.
func (m *BuildManager) reconcile(ctx context.Context, ins *ImageInspector, runnerArch string, mode reconcileMode) (*ImageBuildProgress, error) {
	var last *ImageBuildProgress
	var tried []ImageBuildItem // not again, even if they still look stale
	for {
		items, err := m.nextStartupItems(ctx, ins, runnerArch, tried, mode)
		if err != nil || len(items) == 0 {
			return last, err
		}
		p, err := m.TriggerBuild(ctx, ImageBuildRequest{Items: items, Trigger: mode.trigger})
		if errors.Is(err, ErrBuildInProgress) {
			continue // another build started meanwhile: wait for it, then re-plan
		}
		if err != nil {
			return cmp.Or(p, last), err
		}
		last = p
		finished, err := m.waitForBuild(ctx, p.BuildID)
		if err != nil {
			return last, err
		}
		if last = finished; finished.Status == string(StatusFailed) {
			return last, nil
		}
		tried = append(tried, finished.Items...)
	}
}

// nextStartupItems waits for a build in progress and for idle runners, then
// returns what still needs building, except tried.
func (m *BuildManager) nextStartupItems(ctx context.Context, ins *ImageInspector, runnerArch string, tried []ImageBuildItem, mode reconcileMode) ([]ImageBuildItem, error) {
	// A build may already be running (the scaler rebuilding a missing image, or
	// the operator). Wait for it instead of dropping the rest of the plan; if the
	// operator cancelled it, leave the remaining builds to them.
	if active := m.GetActiveBuild(); active != nil && active.Status == string(StatusBuilding) {
		finished, err := m.waitForBuild(ctx, active.BuildID)
		if err != nil || (finished != nil && finished.Error == errCancelledByOperator) {
			return nil, err
		}
	}
	items, err := m.planStartup(ctx, ins, runnerArch, tried, mode)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	waited := m.waitUntilIdle(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if waited { // for long, maybe: others may have built something
		return m.planStartup(ctx, ins, runnerArch, tried, mode)
	}
	return items, nil
}

// planStartup inspects the images (re-trying VM status while a configured
// bridge may still be starting) and returns what needs building, except tried.
func (m *BuildManager) planStartup(ctx context.Context, ins *ImageInspector, runnerArch string, tried []ImageBuildItem, mode reconcileMode) ([]ImageBuildItem, error) {
	st, known := ins.InspectWithVMKnown(ctx)
	retries := reconcileVMRetries
	if bridge := os.Getenv("HOST_VM_BRIDGE_URL"); bridge == "" || bridge == "none" {
		retries = 0 // no bridge that could still be starting
	}
	for i := 0; !known && i < retries; i++ {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(reconcileVMRetryDelay):
		}
		st, known = ins.InspectWithVMKnown(ctx)
	}

	all := PlanStartupBuilds(st, runnerArch, runtime.GOARCH)
	wasTried := func(it ImageBuildItem) bool {
		return slices.ContainsFunc(tried, func(t ImageBuildItem) bool { return imageKey(t) == imageKey(it) })
	}
	for _, it := range all {
		if wasTried(it) && it.Reason == "missing" {
			m.noteStillMissing(it) // built, yet not there: do not build it again and again
		}
	}
	planned := slices.DeleteFunc(slices.Clone(all), wasTried)
	if mode.missingOnly {
		m.mu.RLock()
		planned = slices.DeleteFunc(planned, func(it ImageBuildItem) bool { return it.Reason != "missing" || m.cancelled[imageKey(it)] })
		m.mu.RUnlock()
	}
	items := m.dueItems(planned, mode)
	if len(items) == 0 && len(all) > 0 {
		return nil, nil
	}
	if len(items) == 0 {
		m.appendLog("[BUILD] Startup check: all runner images up to date")
		return nil, nil
	}
	names := make([]string, len(items))
	for i, it := range items {
		names[i] = fmt.Sprintf("%s/%s (%s)", it.Kind, it.Arch, it.Reason)
	}
	check := "Startup check"
	if mode.missingOnly {
		check = "Self-heal check"
	}
	m.appendLog(fmt.Sprintf("[BUILD] %s: %d image(s) to build: %s", check, len(items), strings.Join(names, ", ")))
	return items, nil
}

// noteStillMissing backs off an image that is still missing after a build that
// succeeded: in the failure file (30 min up to 24 h) and in memory, should the
// file be unwritable.
func (m *BuildManager) noteStillMissing(it ImageBuildItem) {
	content := m.gb.contentOf(it.Kind, m.dockerDir)
	err := m.gb.noteOutcome(it, content, errors.New("the image is still missing after a successful build"))
	hold := time.Now().Add(minFailureBackoff)
	if f, ok := m.gb.failureOf(it.Kind, it.Arch, content); err == nil && ok {
		hold = f.RetryAt
	}
	m.mu.Lock()
	m.held[imageKey(it)] = hold
	m.mu.Unlock()
}

// dueItems drops the images whose last build failed and is not to be repeated yet.
func (m *BuildManager) dueItems(items []ImageBuildItem, mode reconcileMode) []ImageBuildItem {
	return slices.DeleteFunc(slices.Clone(items), func(it ImageBuildItem) bool {
		f, failed := m.gb.failureOf(it.Kind, it.Arch, m.gb.contentOf(it.Kind, m.dockerDir))
		m.mu.RLock()
		until := m.held[imageKey(it)]
		m.mu.RUnlock()
		if time.Now().Before(until) && (!failed || until.After(f.RetryAt)) {
			f.RetryAt, failed = until, true
		}
		if !failed || !time.Now().Before(f.RetryAt) {
			return false
		}
		if !mode.missingOnly { // the periodic check would repeat this every pass
			m.appendLog(fmt.Sprintf("[BUILD] Startup check: not rebuilding %s/%s before %s, it failed %d time(s): %s",
				it.Kind, it.Arch, f.RetryAt.Format(time.RFC3339), f.Count, f.Error))
		}
		return true
	})
}

// isBusy reports whether a runner is, or may be, executing a job.
func (m *BuildManager) isBusy() bool {
	m.mu.RLock()
	busy := m.busy
	m.mu.RUnlock()
	return busy != nil && busy()
}

// waitUntilIdle waits until no runner is busy, at most idleWaitMax: an image
// build competes with running jobs for the host's CPU and memory. It reports
// whether it had to wait.
func (m *BuildManager) waitUntilIdle(ctx context.Context) (waited bool) {
	if !m.isBusy() {
		return false
	}
	m.appendLog(fmt.Sprintf("[BUILD] Waiting for the running jobs before building images (at most %s)", idleWaitMax))
	deadline := time.Now().Add(idleWaitMax)
	for m.isBusy() {
		if !time.Now().Before(deadline) {
			m.appendLog("[BUILD] Runners are still busy; building images anyway")
			return true
		}
		select {
		case <-ctx.Done():
			return true
		case <-time.After(idlePollInterval):
		}
	}
	return true
}

// waitForBuild blocks until build id is no longer building and returns its
// final progress.
func (m *BuildManager) waitForBuild(ctx context.Context, id string) (*ImageBuildProgress, error) {
	for {
		p, ok := m.GetBuildByID(id)
		if !ok || p.Status != string(StatusBuilding) {
			return p, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(reconcilePollInterval):
		}
	}
}
