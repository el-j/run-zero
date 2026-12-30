// Package hostcli keeps tests away from the machine they run on.
//
// Tests run on the same host as a live fleet (the pre-commit hook runs them),
// and several start a real daemon or bridge. Those once deleted running runner
// VMs, and kept creating and leaking golden VM builds (#154).
package hostcli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// names are the host commands run-zero drives.
var names = []string{"docker", "orbctl", "orb", "multipass", "tart", "wsl.exe", "prlctl", "utmctl", "osascript", "pkill"}

const dirPrefix = "runzero-hostcli-"

// Run runs m with every host command shadowed by a stub that fails, and with
// state, locks, the home directory and the bridge pointing away from the live ones. It returns the
// exit code of m. Call it from TestMain.
func Run(m interface{ Run() int }) int {
	dir, err := os.MkdirTemp("", dirPrefix)
	must(err)
	defer func() { _ = os.RemoveAll(dir) }()
	stub := []byte("#!/bin/sh\necho \"$0 is stubbed in tests\" >&2\nexit 1\n")
	for _, name := range names {
		must(os.WriteFile(filepath.Join(dir, name), stub, 0o755))
	}
	must(os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH")))
	for env, sub := range map[string]string{
		"RUNZERO_STATE_DIR": "state", "RUNZERO_LOCK_DIR": "locks",
		"HOME": "home", "XDG_CACHE_HOME": "cache", "XDG_CONFIG_HOME": "config",
	} {
		must(os.MkdirAll(filepath.Join(dir, sub), 0o755))
		must(os.Setenv(env, filepath.Join(dir, sub)))
	}
	must(os.Unsetenv("HOST_VM_BRIDGE_URL"))
	return m.Run()
}

// Stubbed reports whether the host commands are shadowed.
func Stubbed() bool {
	path, err := exec.LookPath("orbctl")
	return err == nil && strings.HasPrefix(filepath.Base(filepath.Dir(path)), dirPrefix)
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
