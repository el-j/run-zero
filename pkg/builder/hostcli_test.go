package builder

import (
	"os"
	"testing"

	"github.com/el-j/run-zero/test/hostcli"
)

func TestMain(m *testing.M) { os.Exit(hostcli.Run(m)) }

func TestHostCLIsAreStubbed(t *testing.T) {
	if !hostcli.Stubbed() {
		t.Fatal("tests of this package would run the real orbctl and docker")
	}
}
