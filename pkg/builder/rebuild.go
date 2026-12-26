package builder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

var (
	// orbctlCreateTimeout bounds `orbctl create` for a staging VM, which can stall
	// forever while OrbStack fetches the distro image. Override with
	// RUNZERO_ORBCTL_CREATE_TIMEOUT (Go duration).
	orbctlCreateTimeout = 10 * time.Minute
	// provisionTimeout bounds installing the toolchain in the staging VM, which is
	// slow for an emulated architecture. Override with RUNZERO_PROVISION_TIMEOUT.
	provisionTimeout = 90 * time.Minute
	// cleanupTimeout bounds reading the log of a failed build and deleting its VM.
	cleanupTimeout = 2 * time.Minute
	// stopGrace is how long a cancelled build may go on to finish a promotion and
	// to delete its staging VM.
	stopGrace = 50 * time.Second
)

// StopTimeout is how long to wait for a cancelled build to end. launchd kills the
// bridge a little later (ExitTimeOut in scripts/bridge_supervisor.sh).
const StopTimeout = 55 * time.Second

const (
	// defaultBuildCPUs and defaultBuildMemory limit a staging VM, so that a build
	// does not starve running jobs. Override with RUNZERO_BUILD_CPUS and
	// RUNZERO_BUILD_MEMORY.
	defaultBuildCPUs   = "2"
	defaultBuildMemory = "4G"

	provisionLogPath  = "/home/runner/provision.log"
	provisionLogLines = 200
	// maxErrorDetail is how much command output an error carries to the dashboard.
	maxErrorDetail = 2000
)

// durationFromEnv sets *d from the environment variable name if it is valid.
func durationFromEnv(name string, d *time.Duration) {
	if v, err := time.ParseDuration(os.Getenv(name)); err == nil && v > 0 {
		*d = v
	}
}

// ProvisionError is a failed provisioning with the tail of its log.
type ProvisionError struct {
	Err error
	Log []string
}

func (e *ProvisionError) Error() string { return e.Err.Error() }

// Unwrap returns the underlying error.
func (e *ProvisionError) Unwrap() error { return e.Err }

// BuildBaseImage provisions a new golden base VM with zero downtime for existing
// jobs. It waits for any other image build of this host; if that one built the
// same image, there is nothing left to do. A failed build deletes its staging VM
// and leaves the old base untouched.
func (b *GoldenBuilder) BuildBaseImage(ctx context.Context, arch string) (built bool, err error) {
	unlock, err := b.lockBuilds(ctx, func() {
		b.EmitEvent(StatusBuilding, arch, "Waiting for another image build to finish...")
	})
	if err != nil {
		return false, fmt.Errorf("could not get the build lock: %w", err)
	}
	defer unlock()

	b.restorePrevious(ctx, arch)
	baseName := b.BaseImageName(arch)
	if b.BaseImageExists(ctx, arch) {
		if !b.IsStale(arch) {
			b.EmitEvent(StatusReady, arch, "Already built -- skipping.")
			return false, nil
		}
		b.EmitEvent(StatusStale, arch, fmt.Sprintf("Stale runner version, updating to %s", b.cfg.RunnerVersion))
	}
	b.EmitEvent(StatusBuilding, arch, fmt.Sprintf("Building %s (%s)...", baseName, b.cfg.Distro))
	if err := b.buildStaging(ctx, arch); err != nil {
		b.EmitEvent(StatusFailed, arch, err.Error())
		return false, err
	}

	_, _ = b.EnsureBaseImagesStopped(ctx)
	_ = b.WriteStamp(arch)
	b.EmitEvent(StatusReady, arch, "Build succeeded.")
	return true, nil
}

// buildStaging creates, provisions and promotes the staging VM. However it ends,
// no staging VM is left.
func (b *GoldenBuilder) buildStaging(ctx context.Context, arch string) (err error) {
	stagingName := b.StagingImageName(arch)
	graceCtx, cancelGrace := outliving(ctx, stopGrace)
	defer cancelGrace()
	if _, err := b.deleteVMs(ctx, stagingName); err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(graceCtx, cleanupTimeout)
		defer cancel()
		if _, cleanErr := b.deleteVMs(ctx, stagingName); cleanErr != nil && err != nil {
			err = fmt.Errorf("%w; %w", err, cleanErr)
		}
	}()

	createCtx, cancelCreate := context.WithTimeout(ctx, orbctlCreateTimeout)
	defer cancelCreate()
	out, err := b.exec.Run(createCtx, "orbctl", "create", "-a", arch, "-u", "runner",
		"--cpus", b.cfg.CPUs, "--memory", b.cfg.Memory, b.cfg.Distro, stagingName)
	if expired(createCtx, ctx) {
		return fmt.Errorf("orbctl create timed out after %s (OrbStack image fetch stalled?)", orbctlCreateTimeout)
	}
	if err != nil {
		return fmt.Errorf("failed creating staging VM %s: %w%s", stagingName, err, execOutputSuffix(out))
	}
	if err := b.provision(ctx, arch, stagingName); err != nil {
		return err
	}
	// The limits are for the build only; clones would inherit them.
	for _, limit := range []string{"cpu", "memory_mib"} {
		if out, err := b.exec.Run(graceCtx, "orbctl", "config", "set", "machine."+stagingName+"."+limit, "0"); err != nil {
			msg := fmt.Sprintf("Could not remove the build's %s limit; VMs cloned from %s may inherit it: %v%s", limit, b.BaseImageName(arch), err, execOutputSuffix(out))
			b.EmitEvent(StatusBuilding, arch, msg)
			if b.warn != nil {
				b.warn(msg)
			}
		}
	}
	// Interrupted between its two renames, it would leave no base image.
	return b.PromoteStaging(graceCtx, stagingName, b.BaseImageName(arch))
}

// outliving returns a context that ends grace after ctx.
func outliving(ctx context.Context, grace time.Duration) (context.Context, context.CancelFunc) {
	longer, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(grace, cancel) })
	return longer, func() { stop(); cancel() }
}

// expired reports whether the deadline of inner passed, and not one of outer.
func expired(inner, outer context.Context) bool {
	return errors.Is(inner.Err(), context.DeadlineExceeded) && outer.Err() == nil
}

// provision installs the toolchain in the staging VM. The script writes to a log
// inside the VM, which is deleted after a failure, so its tail goes in the error.
func (b *GoldenBuilder) provision(ctx context.Context, arch, stagingName string) error {
	provCtx, cancel := context.WithTimeout(ctx, provisionTimeout)
	defer cancel()
	out, err := b.exec.Run(provCtx, "orb", "-m", stagingName, "-u", "runner", "bash", "-c",
		FullProvisionScript(arch, b.cfg.RunnerVersion, b.provisionScript()))
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("provisioning of %s was interrupted: %w", stagingName, ctx.Err())
	}
	if expired(provCtx, ctx) {
		err = fmt.Errorf("timed out after %s: %w", provisionTimeout, err)
	}
	logCtx, cancelLog := context.WithTimeout(ctx, cleanupTimeout)
	defer cancelLog()
	logTail, logErr := b.exec.Run(logCtx, "orb", "-m", stagingName, "-u", "runner", "tail", "-n", fmt.Sprint(provisionLogLines), provisionLogPath)
	if logErr != nil {
		logTail = fmt.Appendf(nil, "(%s could not be read: %v)", provisionLogPath, logErr)
	}
	output := strings.TrimSpace(string(out) + "\n" + string(logTail))
	return &ProvisionError{
		Err: fmt.Errorf("provisioning failed on %s: %w%s", stagingName, err, execOutputSuffix([]byte(output))),
		Log: strings.Split(output, "\n"),
	}
}

// execOutputSuffix formats the end of a command's output for an error message.
func execOutputSuffix(out []byte) string {
	s := strings.TrimSpace(string(out))
	if s == "" {
		return ""
	}
	if len(s) > maxErrorDetail {
		s = s[len(s)-maxErrorDetail:]
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			s = s[i+1:] // whole lines
		}
		s = "[...] " + strings.ToValidUTF8(s, "")
	}
	return ": " + s
}
