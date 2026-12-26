package hostcli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type fakeM func() int

func (f fakeM) Run() int { return f() }

func TestRun_ShadowsEveryHostCLIAndCleansUp(t *testing.T) {
	t.Setenv("PATH", os.Getenv("PATH"))
	t.Setenv("RUNZERO_STATE_DIR", "/live/state")
	t.Setenv("RUNZERO_LOCK_DIR", "/live/locks")
	t.Setenv("HOME", "/live/home")
	t.Setenv("XDG_CACHE_HOME", "/live/cache")
	t.Setenv("XDG_CONFIG_HOME", "/live/config")
	t.Setenv("HOST_VM_BRIDGE_URL", "http://live:1")
	var dir string
	code := Run(fakeM(func() int {
		for _, name := range names {
			path, err := exec.LookPath(name)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			dir = filepath.Dir(path)
			if out, err := exec.Command(name).CombinedOutput(); err == nil || !strings.Contains(string(out), "stubbed in tests") {
				t.Errorf("%s is not a failing stub: %v %s", name, err, out)
			}
		}
		if !Stubbed() {
			t.Error("Stubbed must report the shadowing")
		}
		for _, k := range []string{"RUNZERO_STATE_DIR", "RUNZERO_LOCK_DIR", "HOME", "XDG_CACHE_HOME", "XDG_CONFIG_HOME"} {
			if !strings.HasPrefix(os.Getenv(k), dir) {
				t.Errorf("%s still points at the live one: %s", k, os.Getenv(k))
			}
		}
		if os.Getenv("HOST_VM_BRIDGE_URL") != "" {
			t.Error("tests must not reach the live bridge")
		}
		return 7
	}))
	if code != 7 {
		t.Errorf("exit code %d, want the tests' own", code)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("stubs left behind in %s", dir)
	}
}

func TestStubbed_FalseForRealOrMissingCLIs(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if Stubbed() {
		t.Error("no orbctl at all is not a stub")
	}
}

func TestMust(t *testing.T) {
	must(nil)
	defer func() {
		if recover() == nil {
			t.Error("a failed setup must not let tests reach the host")
		}
	}()
	must(errors.New("disk full"))
}
