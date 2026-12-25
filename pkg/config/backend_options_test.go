package config

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/el-j/run-zero/pkg/driver"
)

// TestSettingsDialogOffersTheAcceptedBackends fails when the dashboard offers a
// RUNNER_BACKEND value the config rejects, or lacks one of the backends it accepts.
// validBackends is the source of truth; several of its names mean the same backend.
func TestSettingsDialogOffersTheAcceptedBackends(t *testing.T) {
	page, err := os.ReadFile("../../web/src/layout/fragments/dialogs-and-toast.html")
	if err != nil {
		t.Fatal(err)
	}
	_, sel, found := strings.Cut(string(page), `<select id="select-runner-backend"`)
	sel, _, closed := strings.Cut(sel, "</select>")
	if !found || !closed {
		t.Fatal("the settings dialog has no backend select")
	}
	offered := map[string]string{} // backend kind -> option
	for _, m := range regexp.MustCompile(`<option value="([^"]*)"`).FindAllStringSubmatch(sel, -1) {
		if _, err := LoadConfig(MapEnv{"RUNNER_BACKEND": m[1]}); err != nil {
			t.Errorf("the settings dialog offers %q: %v", m[1], err)
			continue
		}
		kind := driver.BackendKind(m[1])
		if other, dup := offered[kind]; dup {
			t.Errorf("%q and %q are the same backend", other, m[1])
		}
		offered[kind] = m[1]
	}
	for name := range validBackends {
		if _, ok := offered[driver.BackendKind(name)]; !ok {
			t.Errorf("RUNNER_BACKEND accepts %q, but the settings dialog offers no such backend", name)
		}
	}
}
