package builder

import (
	"context"
	"testing"
)

func TestStopVM(t *testing.T) {
	ctx := context.Background()
	called := false
	mock := &mockExecutor{
		runFunc: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "orbctl" && args[0] == "stop" {
				called = true
				return nil, nil
			}
			return nil, nil
		},
	}
	b := NewGoldenBuilder(Config{}, mock)
	_ = b.StopVM(ctx, "my-vm")
	if !called {
		t.Fatalf("expected orbctl stop called")
	}
}

func TestEnsureBaseImagesStopped(t *testing.T) {
	ctx := context.Background()
	var stopped []string
	mock := &mockExecutor{
		runFunc: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "orbctl" && args[0] == "list" {
				jsonStr := `[
					{"name":"runzero-vm-base-arm64","state":"running"},
					{"name":"runzero-vm-base-amd64","state":"stopped"},
					{"name":"other-job-vm","state":"running"}
				]`
				return []byte(jsonStr), nil
			}
			if name == "orbctl" && args[0] == "stop" {
				stopped = append(stopped, args[1])
				return []byte("ok"), nil
			}
			return nil, nil
		},
	}
	b := NewGoldenBuilder(Config{}, mock)
	halted, err := b.EnsureBaseImagesStopped(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(halted) != 1 || halted[0] != "runzero-vm-base-arm64" {
		t.Fatalf("expected only running base VM stopped, got: %v", halted)
	}
}
