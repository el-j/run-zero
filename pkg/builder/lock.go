package builder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// lockPollInterval is how often a build waiting for another one looks again.
var lockPollInterval = time.Second

// flock is syscall.Flock, replaced in tests.
var flock = syscall.Flock

// lockDir is the directory of the host-wide build lock. The bridge, the daemon
// and `runzero build-vm-base` have different state directories but build the same
// VMs, so it is a per-user one, if there is a writable one.
func lockDir(stateDir string) string {
	if dir := os.Getenv("RUNZERO_LOCK_DIR"); dir != "" {
		return dir
	}
	if cache, err := os.UserCacheDir(); err == nil {
		if dir := filepath.Join(cache, "runzero"); os.MkdirAll(dir, 0o755) == nil {
			return dir
		}
	}
	return stateDir
}

// tryLockBuilds takes the build lock if no build of this host holds it. The
// kernel releases it when its holder dies.
func (b *GoldenBuilder) tryLockBuilds() (unlock func(), ok bool, err error) {
	dir := lockDir(b.cfg.StateDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "image-build.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("cannot lock %s (set RUNZERO_LOCK_DIR to a directory on a local disk): %w", f.Name(), err)
	}
	return func() { _ = f.Close() }, true, nil
}

// lockBuilds waits until no other image build runs on this host: two at once
// starve each other and the running jobs, and two of the same VM destroy each
// other's staging VM. waiting is called once if it has to wait.
func (b *GoldenBuilder) lockBuilds(ctx context.Context, waiting func()) (unlock func(), err error) {
	for {
		unlock, ok, err := b.tryLockBuilds()
		if ok || err != nil {
			return unlock, err
		}
		if waiting != nil {
			waiting()
			waiting = nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockPollInterval):
		}
	}
}
