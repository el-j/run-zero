package daemon

import (
	"os"
	"testing"

	"github.com/el-j/run-zero/test/hostcli"
)

// NewDaemon wires the real Docker/OrbStack drivers, and tests run on the same
// host as the live fleet: a test reaching CleanupAll through them once deleted
// every running runner VM and container mid-job.
func TestMain(m *testing.M) {
	hostExec = noExec{} // the real one would kill emulators running on this machine
	os.Exit(hostcli.Run(m))
}

func TestHostCLIsAreStubbed(t *testing.T) {
	if !hostcli.Stubbed() {
		t.Fatal("tests of this package would run the real orbctl and docker")
	}
}
