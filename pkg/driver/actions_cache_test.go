package driver

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

const testCacheURL = "http://host.orb.internal:49508"

// bashScripts returns every bash bootstrap a VM runner is started with.
func bashScripts(spec RunnerSpec) map[string]string {
	return map[string]string{
		"orbstack": runnerRegistrationScript("vm-1", spec),
		"guest":    guestScript{Name: "vm-1", Home: "/home/ubuntu", Spec: spec, Finish: "true", HostIPCmd: "true"}.script(),
		"tart":     macGuestScript{Name: "vm-1", Home: "/Users/admin", Spec: spec, Finish: "true"}.script(),
	}
}

func TestDockerRunnerGetsActionsCacheURLOnlyWhenEnabled(t *testing.T) {
	for _, env := range []map[string]string{nil, {ActionsCacheEnv: testCacheURL}} {
		m := &mockExecutor{}
		spec := RunnerSpec{ID: "1", Repo: "o/r", Arch: "arm64", Env: env}
		if _, err := NewDockerDriver(m, nil, "", "").SpawnRunner(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		var args []string
		for _, c := range m.calls {
			args = append(args, c...)
		}
		if got := slices.Contains(args, ActionsCacheEnv+"="+testCacheURL); got != (env != nil) {
			t.Errorf("env %v: cache URL passed = %v", env, got)
		}
	}
}

// The runner reads the URL when it starts, and config.sh records PATH, so the
// setup has to run before config.sh.
func TestVMRunnersSetUpActionsCacheBeforeConfig(t *testing.T) {
	on := vmSpec()
	on.Env = map[string]string{ActionsCacheEnv: testCacheURL}
	for name, script := range bashScripts(on) {
		export := strings.Index(script, "export "+ActionsCacheEnv+"='"+testCacheURL+"'")
		call := strings.Index(script, "\nrunzero_use_actions_cache . || true\n")
		config := strings.Index(script, "./config.sh --unattended")
		if export < 0 || call < export || config < call {
			t.Errorf("%s: want export < setup < config.sh, got %d, %d, %d", name, export, call, config)
		}
		if out, err := exec.Command("bash", "-n", "-c", script).CombinedOutput(); err != nil {
			t.Errorf("%s: script does not parse: %v\n%s", name, err, out)
		}
	}
	for name, script := range bashScripts(vmSpec()) {
		if strings.Contains(script, "runzero_use_actions_cache") || strings.Contains(script, ActionsCacheEnv) {
			t.Errorf("%s: cache setup present although disabled", name)
		}
	}
}

func TestActionsCacheRunnerEnv(t *testing.T) {
	if env := ActionsCacheRunnerEnv(false, testCacheURL); env != nil {
		t.Errorf("disabled: env = %v", env)
	}
	if env := ActionsCacheRunnerEnv(true, testCacheURL); len(env) != 1 || env[ActionsCacheEnv] != testCacheURL {
		t.Errorf("enabled: env = %v", env)
	}
}

func TestWindowsRunnerSetsUpActionsCacheOnlyWhenEnabled(t *testing.T) {
	spec := vmSpec()
	if s := winGuestScript(spec, "vm-1"); strings.Contains(s, "ACTIONS_RESULTS_URL") {
		t.Errorf("cache setup present although disabled:\n%s", s)
	}
	spec.Env = map[string]string{ActionsCacheEnv: testCacheURL}
	s := winGuestScript(spec, "vm-1")
	// Exactly one match, and never a half-written worker.
	count, temp, move := strings.Index(s, ".Count -ne 1"), strings.Index(s, "WriteAllBytes($rzDll + '.runzero'"), strings.Index(s, "Move-Item -Force")
	if count < 0 || temp < count || move < temp {
		t.Errorf("want count < temporary file < move, got %d, %d, %d:\n%s", count, temp, move, s)
	}
	cd, patch, config := strings.Index(s, `Set-Location C:\actions-runner`), strings.Index(s, "$env:ACTIONS_RESULTS_URL"), strings.Index(s, `.\config.cmd`)
	if cd < 0 || patch < cd || config < patch {
		t.Errorf("want cd < setup < config, got %d, %d, %d:\n%s", cd, patch, config, s)
	}
}
