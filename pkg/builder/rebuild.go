package builder

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// orbctlCreateTimeout bounds `orbctl create` for a staging VM, which can stall
// forever while OrbStack fetches the distro image. Override with
// RUNZERO_ORBCTL_CREATE_TIMEOUT (Go duration).
var orbctlCreateTimeout = 10 * time.Minute

// BuildBaseImage provisions a new golden base VM with zero downtime for existing jobs.
func (b *GoldenBuilder) BuildBaseImage(ctx context.Context, arch string) (bool, error) {
	fullScript := FullProvisionScript(arch, b.cfg.RunnerVersion, b.provisionScript())

	baseName := b.BaseImageName(arch)
	if b.BaseImageExists(ctx, arch) {
		if !b.IsStale(arch) {
			b.EmitEvent(StatusReady, arch, "Already built -- skipping.")
			return false, nil
		}
		b.EmitEvent(StatusStale, arch, fmt.Sprintf("Stale runner version, updating to %s", b.cfg.RunnerVersion))
	}

	stagingName := b.StagingImageName(arch)
	b.EmitEvent(StatusBuilding, arch, fmt.Sprintf("Building %s (%s)...", baseName, b.cfg.Distro))

	_, _ = b.exec.Run(ctx, "orbctl", "delete", "-f", stagingName)

	createArgs := []string{"create", "-a", arch, "-u", "runner"}
	if b.cfg.CPUs != "" {
		createArgs = append(createArgs, "--cpus", b.cfg.CPUs)
	}
	if b.cfg.Memory != "" {
		createArgs = append(createArgs, "--memory", b.cfg.Memory)
	}
	createArgs = append(createArgs, b.cfg.Distro, stagingName)

	createCtx, cancelCreate := context.WithTimeout(ctx, orbctlCreateTimeout)
	out, err := b.exec.Run(createCtx, "orbctl", createArgs...)
	timedOut := errors.Is(createCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	cancelCreate()
	if timedOut {
		_, _ = b.exec.Run(ctx, "orbctl", "delete", "-f", stagingName)
		msg := fmt.Sprintf("orbctl create timed out after %s (OrbStack image fetch stalled?)", orbctlCreateTimeout)
		b.EmitEvent(StatusFailed, arch, msg)
		return false, errors.New(msg)
	}
	if err != nil {
		detail := execOutputSuffix(out)
		b.EmitEvent(StatusFailed, arch, fmt.Sprintf("Failed creating VM %s: %v%s", stagingName, err, detail))
		return false, fmt.Errorf("failed creating staging VM %s: %w%s", stagingName, err, detail)
	}

	if out, err := b.exec.Run(ctx, "orb", "-m", stagingName, "-u", "runner", "bash", "-c", fullScript); err != nil {
		detail := execOutputSuffix(out)
		b.EmitEvent(StatusFailed, arch, fmt.Sprintf("Provisioning failed on %s: %v%s", stagingName, err, detail))
		return false, fmt.Errorf("provisioning failed on %s: %w%s", stagingName, err, detail)
	}

	if err := b.PromoteStaging(ctx, stagingName, baseName); err != nil {
		b.EmitEvent(StatusFailed, arch, fmt.Sprintf("Promotion failed for %s: %v", baseName, err))
		return false, err
	}

	_ = b.StopVM(ctx, baseName)
	_, _ = b.EnsureBaseImagesStopped(ctx)

	_ = b.WriteStamp(arch)
	b.EmitEvent(StatusReady, arch, "Build succeeded.")
	return true, nil
}

func execOutputSuffix(out []byte) string {
	s := strings.TrimSpace(string(out))
	if s == "" {
		return ""
	}
	return ": " + s
}
