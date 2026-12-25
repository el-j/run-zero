package config

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/el-j/run-zero/pkg/driver"
)

var backendOption = regexp.MustCompile(`<option value="([^"]*)"(?: data-aliases="([^"]*)")?`)

// backendOptions returns the options of a backend select of the dashboard: the
// value offered for each backend kind, and the aliases listed with it.
func backendOptions(t *testing.T, id string) (offered map[string]string, aliases map[string][]string) {
	t.Helper()
	page, err := os.ReadFile("../../web/src/layout/fragments/dialogs-and-toast.html")
	if err != nil {
		t.Fatal(err)
	}
	_, sel, found := strings.Cut(string(page), `<select id="`+id+`"`)
	sel, _, closed := strings.Cut(sel, "</select>")
	if !found || !closed {
		t.Fatalf("no select %s", id)
	}
	offered, aliases = map[string]string{}, map[string][]string{}
	for _, m := range backendOption.FindAllStringSubmatch(sel, -1) {
		kind := driver.BackendKind(m[1])
		if other, dup := offered[kind]; dup {
			t.Errorf("%s: %q and %q are the same backend", id, other, m[1])
		}
		offered[kind], aliases[kind] = m[1], strings.Fields(m[2])
	}
	return offered, aliases
}

// TestDialogsOfferTheAcceptedBackends fails when a dialog of the dashboard offers
// a backend the config rejects, or lacks one it accepts. validBackends is the
// source of truth; the router runs the Linux runners of both dialogs on the same
// backends.
func TestDialogsOfferTheAcceptedBackends(t *testing.T) {
	for _, id := range []string{"select-runner-backend", "manual-backend-select"} {
		offered, _ := backendOptions(t, id)
		for _, value := range offered {
			if !validBackends[value] {
				t.Errorf("%s offers %q, which RUNNER_BACKEND does not accept", id, value)
			}
		}
		for name := range validBackends {
			if _, ok := offered[driver.BackendKind(name)]; !ok {
				t.Errorf("RUNNER_BACKEND accepts %q, but %s offers no such backend", name, id)
			}
		}
	}
}

// TestSettingsDialogKnowsEveryBackendAlias fails when a RUNNER_BACKEND from .env
// would show as an empty selection, or as another backend.
func TestSettingsDialogKnowsEveryBackendAlias(t *testing.T) {
	offered, aliases := backendOptions(t, "select-runner-backend")
	listed := map[string]bool{}
	for kind, names := range aliases {
		for _, name := range names {
			listed[name] = true
			if !validBackends[name] || driver.BackendKind(name) != kind {
				t.Errorf("%q is not an alias of %q", name, offered[kind])
			}
		}
	}
	for name := range validBackends {
		if !listed[name] && offered[driver.BackendKind(name)] != name {
			t.Errorf("the settings dialog would show RUNNER_BACKEND=%s as empty", name)
		}
	}
}
