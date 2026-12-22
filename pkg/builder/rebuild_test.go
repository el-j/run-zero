package builder

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildBaseImage_AlreadyBuiltNotStale(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	mock := &mockExecutor{
		runFunc: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return []byte(`[{"name":"runzero-vm-base-arm64","state":"stopped"}]`), nil
		},
	}
	b := NewGoldenBuilder(Config{
		StateDir:      tmp,
		RunnerVersion: "2.337.0",
	}, mock)

	_ = b.WriteStamp("arm64")

	rebuilt, err := b.BuildBaseImage(ctx, "arm64")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rebuilt {
		t.Fatalf("expected rebuilt=false when already built and not stale")
	}
}

func TestBuildBaseImage_Success(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	provScript := filepath.Join(tmp, "provision.sh")
	_ = os.WriteFile(provScript, []byte("echo install custom deps"), 0644)

	mock := &mockExecutor{
		runFunc: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "orbctl" && args[0] == "list" {
				return []byte(`[]`), nil
			}
			return []byte("ok"), nil
		},
	}
	b := NewGoldenBuilder(Config{
		StateDir:            tmp,
		RunnerVersion:       "2.337.0",
		CPUs:                "4",
		Memory:              "8G",
		ProvisionScriptPath: provScript,
	}, mock)

	rebuilt, err := b.BuildBaseImage(ctx, "arm64")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !rebuilt {
		t.Fatalf("expected rebuilt=true")
	}
	if b.IsStale("arm64") {
		t.Fatalf("expected fresh stamp written")
	}
}

func TestBuildBaseImage_CreateFail(t *testing.T) {
	ctx := context.Background()
	sentinel := errors.New("cannot create VM")
	mock := &mockExecutor{
		runFunc: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "orbctl" && args[0] == "list" {
				return []byte(`[]`), nil
			}
			if name == "orbctl" && args[0] == "create" {
				return nil, sentinel
			}
			return []byte("ok"), nil
		},
	}
	b := NewGoldenBuilder(Config{StateDir: t.TempDir()}, mock)
	rebuilt, err := b.BuildBaseImage(ctx, "arm64")
	if !errors.Is(err, sentinel) || rebuilt {
		t.Fatalf("expected wrapped sentinel error on create failure, got %v (rebuilt=%v)", err, rebuilt)
	}

	mockWithOut := &mockExecutor{
		runFunc: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "orbctl" && args[0] == "list" {
				return []byte(`[]`), nil
			}
			if name == "orbctl" && args[0] == "create" {
				return []byte("  [-32098] machine didn't start in 30s (missing IP address)\n"), sentinel
			}
			return []byte("ok"), nil
		},
	}
	bOut := NewGoldenBuilder(Config{StateDir: t.TempDir()}, mockWithOut)
	rebuilt, err = bOut.BuildBaseImage(ctx, "amd64")
	if !errors.Is(err, sentinel) || rebuilt || !strings.Contains(err.Error(), "missing IP address") {
		t.Fatalf("expected orbctl output in error, got %v (rebuilt=%v)", err, rebuilt)
	}
	if ev := <-bOut.Events(); ev.Status != StatusBuilding {
		t.Fatalf("expected building event first, got %+v", ev)
	}
	if ev := <-bOut.Events(); ev.Status != StatusFailed || !strings.Contains(ev.Detail, "missing IP address") {
		t.Fatalf("expected failed event with orbctl output, got %+v", ev)
	}
}

func TestBuildBaseImage_ProvisionFail(t *testing.T) {
	ctx := context.Background()
	sentinel := errors.New("script failed with exit 1")
	mock := &mockExecutor{
		runFunc: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "orbctl" && args[0] == "list" {
				return []byte(`[]`), nil
			}
			if name == "orb" {
				return nil, sentinel
			}
			return []byte("ok"), nil
		},
	}
	b := NewGoldenBuilder(Config{StateDir: t.TempDir()}, mock)
	rebuilt, err := b.BuildBaseImage(ctx, "arm64")
	if !errors.Is(err, sentinel) || rebuilt {
		t.Fatalf("expected wrapped sentinel error on provision failure, got %v (rebuilt=%v)", err, rebuilt)
	}

	mockWithOut := &mockExecutor{
		runFunc: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "orbctl" && args[0] == "list" {
				return []byte(`[]`), nil
			}
			if name == "orb" {
				return []byte("apt-get: failed to fetch package\n"), sentinel
			}
			return []byte("ok"), nil
		},
	}
	bOut := NewGoldenBuilder(Config{StateDir: t.TempDir()}, mockWithOut)
	rebuilt, err = bOut.BuildBaseImage(ctx, "arm64")
	if !errors.Is(err, sentinel) || rebuilt || !strings.Contains(err.Error(), "failed to fetch package") {
		t.Fatalf("expected orb output in error, got %v (rebuilt=%v)", err, rebuilt)
	}
	if ev := <-bOut.Events(); ev.Status != StatusBuilding {
		t.Fatalf("expected building event first, got %+v", ev)
	}
	if ev := <-bOut.Events(); ev.Status != StatusFailed || !strings.Contains(ev.Detail, "failed to fetch package") {
		t.Fatalf("expected failed event with orb output, got %+v", ev)
	}
}
