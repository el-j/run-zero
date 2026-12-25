package builder

import (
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

// ReconcileOnStartup inspects all runner images and starts one build (trigger
// "startup") for those missing or stale. It returns (nil, nil) when nothing
// needs building or a build is already running. What a build that was killed left
// behind is removed first, and running jobs are waited for.
func (m *BuildManager) ReconcileOnStartup(ctx context.Context, ins *ImageInspector, runnerArch string) (*ImageBuildProgress, error) {
	if cleaned := m.gb.CleanInterrupted(ctx); len(cleaned) > 0 {
		m.appendLog(fmt.Sprintf("[BUILD] Deleted VMs left behind by interrupted builds: %s", strings.Join(cleaned, ", ")))
	}
	for {
		// A build may already be running (the scaler rebuilding a missing image,
		// or the operator). Wait for it instead of dropping the rest of the plan;
		// if the operator cancelled it, leave the remaining builds to them.
		if active := m.GetActiveBuild(); active != nil && active.Status == string(StatusBuilding) {
			finished, err := m.waitForBuild(ctx, active.BuildID)
			if err != nil {
				return nil, err
			}
			if finished != nil && finished.Error == errCancelledByOperator {
				return nil, nil
			}
		}

		items, err := m.planStartup(ctx, ins, runnerArch)
		if err != nil || len(items) == 0 {
			return nil, err
		}
		if m.waitUntilIdle(ctx); ctx.Err() != nil {
			return nil, ctx.Err()
		}

		p, err := m.TriggerBuild(ctx, ImageBuildRequest{Items: items, Trigger: "startup"})
		if errors.Is(err, ErrBuildInProgress) {
			continue // another build started meanwhile: wait for it, then re-plan
		}
		return p, err
	}
}

// planStartup inspects the images (re-trying VM status while a configured
// bridge may still be starting) and returns what needs building.
func (m *BuildManager) planStartup(ctx context.Context, ins *ImageInspector, runnerArch string) ([]ImageBuildItem, error) {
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

	planned := PlanStartupBuilds(st, runnerArch, runtime.GOARCH)
	items := m.dueItems(planned)
	if len(items) == 0 && len(planned) > 0 {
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
	m.appendLog(fmt.Sprintf("[BUILD] Startup check: %d image(s) to build: %s", len(items), strings.Join(names, ", ")))
	return items, nil
}

// dueItems drops the images whose last build failed and is not to be repeated yet.
func (m *BuildManager) dueItems(items []ImageBuildItem) []ImageBuildItem {
	return slices.DeleteFunc(slices.Clone(items), func(it ImageBuildItem) bool {
		f, failed := m.gb.failureOf(it.Kind, it.Arch, m.gb.contentOf(it.Kind, m.dockerDir))
		if !failed || !time.Now().Before(f.RetryAt) {
			return false
		}
		m.appendLog(fmt.Sprintf("[BUILD] Startup check: not rebuilding %s/%s before %s, it failed %d time(s): %s",
			it.Kind, it.Arch, f.RetryAt.Format(time.RFC3339), f.Count, f.Error))
		return true
	})
}

// waitUntilIdle waits until no runner is busy, at most idleWaitMax: an image
// build competes with running jobs for the host's CPU and memory.
func (m *BuildManager) waitUntilIdle(ctx context.Context) {
	m.mu.RLock()
	busy := m.busy
	m.mu.RUnlock()
	if busy == nil || !busy() {
		return
	}
	m.appendLog(fmt.Sprintf("[BUILD] Waiting for the running jobs before building images (at most %s)", idleWaitMax))
	deadline := time.Now().Add(idleWaitMax)
	for busy() {
		if !time.Now().Before(deadline) {
			m.appendLog("[BUILD] Runners are still busy; building images anyway")
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(idlePollInterval):
		}
	}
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
