package driver

import (
	"context"
	"strings"
	"testing"
)

func TestStopRunner_RefusesGoldenBase(t *testing.T) {
	ex := &recordingExec{}
	err := NewOrbStackDriver(ex, nil, "").StopRunner(context.Background(), goldenVMBasePrefix+"arm64")
	if err == nil || !strings.Contains(err.Error(), "golden base") {
		t.Fatalf("want refusal, got %v", err)
	}
	if len(ex.calls) != 0 {
		t.Errorf("orbctl must not run, got %v", ex.calls)
	}
}

func TestTartStopRunner_RefusesBaseImage(t *testing.T) {
	ex := &recordingExec{}
	err := NewTartDriver(ex, nil, "").StopRunner(context.Background(), "runzero-macos-base")
	if err == nil || !strings.Contains(err.Error(), "base image") {
		t.Fatalf("want refusal, got %v", err)
	}
	if ex.called("tart stop") || ex.called("tart delete") {
		t.Errorf("tart must not stop/delete, got %v", ex.calls)
	}
}
