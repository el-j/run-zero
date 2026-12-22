package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/el-j/run-zero/pkg/config"
)

func TestApplyRunnerModeAndMinutes(t *testing.T) {
	envPath := filepath.Join(t.TempDir(), ".env")
	cfg := &config.Config{MaxRunners: 4, RunnerMode: "auto", MinutesThreshold: 50, MinutesOnUnknown: "take"}
	mgr := NewManager(cfg, envPath)
	var got *config.Config
	mgr.Subscribe(func(c *config.Config) { got = c })

	mode, thr, unk, inc := "github", 120, "leave", 3000
	if _, err := mgr.Apply(SettingsUpdate{RunnerMode: &mode, MinutesThreshold: &thr, MinutesOnUnknown: &unk, ActionsIncludedMinutes: &inc}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got == nil || got.RunnerMode != "github" || got.MinutesThreshold != 120 || got.MinutesOnUnknown != "leave" || got.ActionsIncludedMinutes != 3000 {
		t.Fatalf("subscriber not notified with new values: %+v", got)
	}
	data, _ := os.ReadFile(envPath)
	for _, want := range []string{"RUNNER_MODE=github", "MINUTES_THRESHOLD=120", "MINUTES_ON_UNKNOWN=leave", "ACTIONS_INCLUDED_MINUTES=3000"} {
		if !strings.Contains(string(data), want) {
			t.Errorf(".env missing %q:\n%s", want, data)
		}
	}
	// reload round-trip
	reloaded, err := config.LoadConfig(config.MapEnv{
		"RUNNER_MODE": "github", "MINUTES_THRESHOLD": "120", "MINUTES_ON_UNKNOWN": "leave", "ACTIONS_INCLUDED_MINUTES": "3000",
	})
	if err != nil || reloaded.RunnerMode != "github" || reloaded.MinutesThreshold != 120 {
		t.Fatalf("reload failed: %v %+v", err, reloaded)
	}
}

func TestApplyRunnerModeInvalidPersistsNothing(t *testing.T) {
	envPath := filepath.Join(t.TempDir(), ".env")
	cfg := &config.Config{MaxRunners: 4, RunnerMode: "auto", MinutesThreshold: 50}
	mgr := NewManager(cfg, envPath)
	bad, neg, unk := "bogus", -1, "maybe"
	ok := 7
	for _, u := range []SettingsUpdate{
		{RunnerMode: &bad}, {MinutesThreshold: &neg}, {MinutesOnUnknown: &unk}, {ActionsIncludedMinutes: &neg},
		{MinutesThreshold: &ok, RunnerMode: &bad},
	} {
		if _, err := mgr.Apply(u); err == nil {
			t.Errorf("expected error for %+v", u)
		}
	}
	if cfg.RunnerMode != "auto" || cfg.MinutesThreshold != 50 {
		t.Errorf("config mutated on invalid input: %+v", cfg)
	}
	if _, err := os.Stat(envPath); err == nil {
		t.Error(".env written despite invalid input")
	}
}

func TestApplyRoutingNotAppliedWhenOtherFieldInvalid(t *testing.T) {
	envPath := filepath.Join(t.TempDir(), ".env")
	cfg := &config.Config{MaxRunners: 4, RunnerMode: "auto", MinutesThreshold: 50}
	mgr := NewManager(cfg, envPath)
	bad, mode, thr := -1, "zero", 7
	if _, err := mgr.Apply(SettingsUpdate{MaxRunners: &bad, RunnerMode: &mode, MinutesThreshold: &thr}); err == nil {
		t.Fatal("expected error")
	}
	if cfg.RunnerMode != "auto" || cfg.MinutesThreshold != 50 {
		t.Errorf("routing mutated despite later validation failure: %+v", cfg)
	}
	if _, err := os.Stat(envPath); err == nil {
		t.Error(".env written despite invalid input")
	}
}

func TestApplyIsAtomicAcrossAllFields(t *testing.T) {
	newMgr := func() (*Manager, *config.Config, string) {
		envPath := filepath.Join(t.TempDir(), ".env")
		cfg := &config.Config{MaxRunners: 2, PollInterval: 30, RunnerMode: "auto", MinutesThreshold: 50, MinutesOnUnknown: "take"}
		return NewManager(cfg, envPath), cfg, envPath
	}

	t.Run("max runners then invalid macos", func(t *testing.T) {
		mgr, cfg, envPath := newMgr()
		mr, mac := 4, 5
		if _, err := mgr.Apply(SettingsUpdate{MaxRunners: &mr, MaxRunnersMacOS: &mac}); err == nil {
			t.Fatal("expected error")
		}
		if cfg.MaxRunners != 2 {
			t.Errorf("MaxRunners mutated to %d on failed apply", cfg.MaxRunners)
		}
		if _, err := os.Stat(envPath); err == nil {
			t.Error(".env written on failed apply")
		}
	})

	t.Run("valid poll interval and invalid runner mode", func(t *testing.T) {
		mgr, cfg, envPath := newMgr()
		poll, mode := 10, "bogus"
		if _, err := mgr.Apply(SettingsUpdate{PollInterval: &poll, RunnerMode: &mode}); err == nil {
			t.Fatal("expected error")
		}
		if cfg.PollInterval != 30 || cfg.RunnerMode != "auto" {
			t.Errorf("config mutated on failed apply: %+v", cfg)
		}
		if _, err := os.Stat(envPath); err == nil {
			t.Error(".env written on failed apply")
		}
	})
}

func TestApplyPersistFailureLeavesConfigUnchanged(t *testing.T) {
	// A path below a regular file cannot be written.
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{MaxRunners: 4, RunnerMode: "auto", MinutesThreshold: 50}
	mgr := NewManager(cfg, filepath.Join(blocker, "sub", ".env"))
	notified := false
	mgr.Subscribe(func(*config.Config) { notified = true })
	mode, thr, mr := "zero", 7, 2
	got, err := mgr.Apply(SettingsUpdate{RunnerMode: &mode, MinutesThreshold: &thr, MaxRunners: &mr})
	if err == nil || got != nil {
		t.Fatalf("expected a persistence error, got %v %v", got, err)
	}
	if !strings.Contains(err.Error(), "could not be saved") {
		t.Errorf("unclear error: %v", err)
	}
	if cfg.RunnerMode != "auto" || cfg.MinutesThreshold != 50 || cfg.MaxRunners != 4 {
		t.Errorf("live config mutated despite failed save: %+v", cfg)
	}
	if notified {
		t.Error("subscribers notified despite failed save")
	}
}
