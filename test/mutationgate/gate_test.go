// Package mutationgate checks that scripts/mutate.sh fails when it should:
// gremlins itself ignores its --threshold-efficacy flag and always succeeds.
package mutationgate

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMutationGate(t *testing.T) {
	script, err := filepath.Abs("../../scripts/mutate.sh")
	if err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(t.TempDir(), "gremlins")
	// Prints $OUT_<last argument> and exits like gremlins, successfully.
	if err := os.WriteFile(fake, []byte("#!/bin/bash\nfor p; do :; done\nv=OUT_$p\nprintf '%b\\n' \"${!v}\"\n[ -n \"${!v}\" ]\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		pkgs       string
		reportOnly string
		fails      bool
		says       string
	}{
		"all good":          {"good exact", "", false, ""},
		"below":             {"below good", "", true, "below: 96.9"},
		"continues":         {"below good", "", true, "good: 100.0"},
		"below, reported":   {"good below", "below", false, "below: 96.9"},
		"nothing to mutate": {"none uncovered", "", false, ""},
		"unreadable":        {"odd", "", true, "odd"},
		"gremlins fails":    {"broken", "", true, "broken"},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command("bash", append([]string{script}, strings.Fields(c.pkgs)...)...)
			cmd.Env = append(os.Environ(), "GREMLINS="+fake, "MUTATION_EFFICACY=97", "MUTATION_REPORT_ONLY="+c.reportOnly,
				"OUT_good=Killed: 5, Lived: 0, Not covered: 1",
				"OUT_exact=Killed: 97, Lived: 3, Not covered: 0",
				"OUT_below=       LIVED X at a.go:1:2\\nKilled: 969, Lived: 31, Not covered: 0\\nTest efficacy: 96.90%",
				"OUT_none=No results to report.",
				"OUT_uncovered=Killed: 0, Lived: 0, Not covered: 3",
				"OUT_odd=something else")
			out, err := cmd.CombinedOutput()
			if (err != nil) != c.fails || !strings.Contains(string(out), c.says) {
				t.Errorf("failed = %v, want %v; output:\n%s", err != nil, c.fails, out)
			}
		})
	}
}
