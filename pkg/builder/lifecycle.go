package builder

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const (
	stagingSuffix = "-building"
	// previousSuffix marks the old base while the new one takes its name.
	previousSuffix = "-previous"
	// maxDeleteRounds bounds deleting VMs of one name; each round lists again.
	maxDeleteRounds = 20
)

// vmInfo is one OrbStack machine. Names are not unique: a create that races a
// delete can leave two machines of one name, so they are deleted by ID.
type vmInfo struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
}

func (v vmInfo) ref() string {
	if v.ID != "" {
		return v.ID
	}
	return v.Name
}

func (b *GoldenBuilder) listVMs(ctx context.Context) ([]vmInfo, error) {
	out, err := b.exec.Run(ctx, "orbctl", "list", "--format", "json")
	if err != nil {
		return nil, err
	}
	var vms []vmInfo
	if err := json.Unmarshal(out, &vms); err != nil {
		return nil, err
	}
	return vms, nil
}

// deleteVMs deletes every VM called name until none is left, and returns how
// many it deleted.
func (b *GoldenBuilder) deleteVMs(ctx context.Context, name string) (deleted int, err error) {
	var lastErr error
	for range maxDeleteRounds {
		vms, err := b.listVMs(ctx)
		if err != nil {
			return deleted, fmt.Errorf("could not list VMs to delete %s: %w", name, err)
		}
		vms = slices.DeleteFunc(vms, func(v vmInfo) bool { return v.Name != name })
		if len(vms) == 0 {
			return deleted, nil
		}
		for _, v := range vms {
			out, err := b.exec.Run(ctx, "orbctl", "delete", "-f", v.ref())
			if err != nil {
				lastErr = fmt.Errorf("%w%s", err, execOutputSuffix(out))
				continue
			}
			deleted++
		}
	}
	return deleted, fmt.Errorf("could not delete every VM named %s: %w", name, lastErr)
}

// StopVM shuts down a running VM.
func (b *GoldenBuilder) StopVM(ctx context.Context, vmName string) error {
	_, err := b.exec.Run(ctx, "orbctl", "stop", vmName)
	return err
}

// rename gives a VM a new name.
func (b *GoldenBuilder) rename(ctx context.Context, from, to string) error {
	if out, err := b.exec.Run(ctx, "orbctl", "rename", from, to); err != nil {
		return fmt.Errorf("failed renaming %s to %s: %w%s", from, to, err, execOutputSuffix(out))
	}
	return nil
}

// PromoteStaging makes a completed staging VM the base image. The old base is
// deleted only once the new one has its name, so a failure leaves it usable.
func (b *GoldenBuilder) PromoteStaging(ctx context.Context, stagingName, baseName string) error {
	_ = b.StopVM(ctx, stagingName)
	vms, err := b.listVMs(ctx)
	if err != nil {
		return fmt.Errorf("could not list VMs to promote %s: %w", stagingName, err)
	}
	previous := baseName + previousSuffix
	replaces := slices.ContainsFunc(vms, func(v vmInfo) bool { return v.Name == baseName })
	if replaces {
		if _, err := b.deleteVMs(ctx, previous); err != nil {
			return err
		}
		if err := b.rename(ctx, baseName, previous); err != nil {
			return err
		}
	}
	if err := b.rename(ctx, stagingName, baseName); err != nil {
		if replaces {
			_ = b.rename(ctx, previous, baseName)
		}
		return err
	}
	if replaces {
		_, _ = b.deleteVMs(ctx, previous) // else the next build does
	}
	_ = b.StopVM(ctx, baseName)
	return nil
}

// restorePrevious puts the old base back if a promotion was interrupted between
// its two renames.
func (b *GoldenBuilder) restorePrevious(ctx context.Context, arch string) {
	base := b.BaseImageName(arch)
	names, err := b.ListVMs(ctx)
	if err == nil && !slices.Contains(names, base) && slices.Contains(names, base+previousSuffix) {
		_ = b.rename(ctx, base+previousSuffix, base)
	}
}

// CleanInterrupted removes what builds that were killed left behind and returns
// the names of the deleted VMs. It does nothing while a build runs.
func (b *GoldenBuilder) CleanInterrupted(ctx context.Context) []string {
	unlock, ok, _ := b.tryLockBuilds()
	if !ok {
		return nil
	}
	defer unlock()
	if _, err := b.listVMs(ctx); err != nil {
		return nil // no OrbStack here
	}
	var cleaned []string
	for _, arch := range []string{"arm64", "amd64"} {
		b.restorePrevious(ctx, arch)
		staging := b.StagingImageName(arch)
		n, _ := b.deleteVMs(ctx, staging)
		cleaned = append(cleaned, slices.Repeat([]string{staging}, n)...)
	}
	return cleaned
}

// EnsureBaseImagesStopped halts any golden base images currently running. The
// staging VM of a running build is not one: stopping it fails the build.
func (b *GoldenBuilder) EnsureBaseImagesStopped(ctx context.Context) ([]string, error) {
	vms, err := b.listVMs(ctx)
	if err != nil {
		return nil, err
	}
	var stopped []string
	for _, vm := range vms {
		if strings.HasPrefix(vm.Name, BaseImagePrefix) && !strings.HasSuffix(vm.Name, stagingSuffix) && vm.State != "stopped" {
			if err := b.StopVM(ctx, vm.Name); err == nil {
				stopped = append(stopped, vm.Name)
			}
		}
	}
	return stopped, nil
}
