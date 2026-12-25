// Package traceability checks that TRACEABILITY.md and the README's
// configuration table stay in step with the code they describe.
package traceability

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/el-j/run-zero/pkg/config"
)

const repoRoot = "../.."

var (
	// A cited repo path: a backticked path under one of the source roots, or a
	// top-level file such as `docker-compose.yml`.
	citedPath = regexp.MustCompile("`((?:pkg|cmd|web|website|spec|docker|test|scripts)/[^`*\\s]+|[A-Za-z0-9_.-]+\\.(?:yml|yaml|md))`")
	// An environment variable name passed as a string literal in pkg/config.
	envLiteral = regexp.MustCompile(`"([A-Z][A-Z0-9_]{2,})"`)
	// A row of the README's configuration table.
	readmeRow = regexp.MustCompile("(?m)^\\| `([A-Z][A-Z0-9_]+)` \\|")
)

func read(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(data)
}

// TestMatrixPathsExist fails when TRACEABILITY.md cites code, tests or docs
// that were moved or deleted.
func TestMatrixPathsExist(t *testing.T) {
	matrix := read(t, "TRACEABILITY.md")
	cited := citedPath.FindAllStringSubmatch(matrix, -1)
	if len(cited) < 50 {
		t.Fatalf("found only %d cited paths in TRACEABILITY.md; did the format change?", len(cited))
	}
	for _, m := range cited {
		if _, err := os.Stat(filepath.Join(repoRoot, m[1])); err != nil {
			t.Errorf("TRACEABILITY.md cites %s, which does not exist", m[1])
		}
	}
}

// configVars returns the environment variables the daemon reads in pkg/config.
func configVars(t *testing.T) []string {
	t.Helper()
	seen := map[string]bool{}
	for _, f := range []string{"pkg/config/config.go", "pkg/config/loader.go"} {
		for _, m := range envLiteral.FindAllStringSubmatch(read(t, f), -1) {
			seen[m[1]] = true
		}
	}
	vars := make([]string, 0, len(seen))
	for v := range seen {
		vars = append(vars, v)
	}
	sort.Strings(vars)
	return vars
}

// TestConfigVarsDocumented fails when the daemon reads a setting the README's
// configuration table does not list, or the table lists one nothing reads.
func TestConfigVarsDocumented(t *testing.T) {
	vars := configVars(t)
	if len(vars) < 30 {
		t.Fatalf("found only %d settings in pkg/config; did the loader change?", len(vars))
	}

	documented := map[string]bool{}
	for _, m := range readmeRow.FindAllStringSubmatch(read(t, "README.md"), -1) {
		documented[m[1]] = true
	}
	inConfig := map[string]bool{}
	for _, v := range vars {
		inConfig[v] = true
		if !documented[v] {
			t.Errorf("pkg/config reads %s, but README.md's configuration table does not list it", v)
		}
	}
	for v := range documented {
		if !inConfig[v] {
			t.Errorf("README.md's configuration table lists %s, but pkg/config never reads it", v)
		}
	}
}

// TestConfigVarsOnWebsite fails when the daemon reads a setting the website's
// environment reference does not mention.
func TestConfigVarsOnWebsite(t *testing.T) {
	page := read(t, "website/src/components/docs/DocsEnvReference.astro")
	for _, v := range configVars(t) {
		if !regexp.MustCompile(`\b` + v + `\b`).MatchString(page) {
			t.Errorf("pkg/config reads %s, but the website's environment reference does not mention it", v)
		}
	}
}

// notInCompose are the settings the containerised autoscaler does not take
// from the host's environment, and why.
var notInCompose = map[string]string{
	"GITHUB_TOKEN": "alias of ACCESS_TOKEN",
	"REPO":         "alias of REPOS, whose default it is",

	"DASHBOARD_HOST":   "fixed to all interfaces of the container",
	"PROVIDERS_CONFIG": "a file on the host the container cannot see",
	"MULTIPASS_IMAGE":  "read by the Host VM Bridge",
	"WSL_BASE_TARBALL": "read by the Host VM Bridge",
	"WSL_DISTRO_BASE":  "read by the Host VM Bridge",
	"WSL_RUNNER_DIR":   "read by the Host VM Bridge",
}

// TestComposePassesSettingsToAutoscaler fails when a setting of pkg/config, or
// of the routing section of .env.example, set in .env never reaches the
// containerised autoscaler, or when its default there is not .env.example's.
func TestComposePassesSettingsToAutoscaler(t *testing.T) {
	_, svc, found := strings.Cut(read(t, "docker-compose.yml"), "\n  autoscaler:\n")
	if !found {
		t.Fatal("docker-compose.yml has no autoscaler service")
	}
	svc, _, _ = strings.Cut(svc, "\n    volumes:\n")
	passed := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^      - ([A-Z0-9_]+)=(.*)$`).FindAllStringSubmatch(svc, -1) {
		passed[m[1]] = m[2]
	}
	for _, v := range configVars(t) {
		if _, ok := passed[v]; !ok && notInCompose[v] == "" {
			t.Errorf("pkg/config reads %s, but docker-compose.yml does not pass it to the autoscaler", v)
		}
	}

	_, routing, found := strings.Cut(read(t, ".env.example"), "\n# Minutes-aware routing")
	if !found {
		t.Fatal(".env.example has no routing section")
	}
	routing, _, _ = strings.Cut(routing, "\n# Proxy Registries")
	keys := regexp.MustCompile(`(?m)^(?:# )?([A-Z][A-Z0-9_]+)=(\S*)$`).FindAllStringSubmatch(routing, -1)
	if len(keys) < 7 {
		t.Fatalf("found only %d routing settings in .env.example", len(keys))
	}
	for _, m := range keys {
		if want := "${" + m[1] + ":-" + m[2] + "}"; passed[m[1]] != want {
			t.Errorf("docker-compose.yml passes %s=%q to the autoscaler, want %q", m[1], passed[m[1]], want)
		}
	}
}

// userDocs are the hand-written pages that tell users what to type.
func userDocs(t *testing.T) map[string]string {
	t.Helper()
	files := []string{"README.md", "CONTRIBUTING.md", "E2E_TESTING.md", "MUTATION_TESTING.md", "SECURITY.md", "ACTIONS_BILLING_HOWTO.md", ".env.example"}
	err := filepath.WalkDir(filepath.Join(repoRoot, "website/src"), func(path string, _ os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, ".astro") {
			rel, _ := filepath.Rel(repoRoot, path)
			files = append(files, rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	docs := map[string]string{}
	for _, f := range files {
		docs[f] = read(t, f)
	}
	return docs
}

// TestDocsNameRealMakeTargets fails when the docs tell users to run a make
// target that does not exist.
func TestDocsNameRealMakeTargets(t *testing.T) {
	mks, err := filepath.Glob(filepath.Join(repoRoot, "mk/*.mk"))
	if err != nil || len(mks) == 0 {
		t.Fatalf("no mk/*.mk: %v", err)
	}
	rules := read(t, "Makefile")
	for _, f := range mks {
		rules += read(t, "mk/"+filepath.Base(f))
	}
	targets := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^([a-z][a-z0-9-]*):`).FindAllStringSubmatch(rules, -1) {
		targets[m[1]] = true
	}
	// At the start of a line, or of a piece of code.
	named := regexp.MustCompile("(?m)(?:^|`|>)make ([a-z][a-z0-9-]*)")
	for f, text := range userDocs(t) {
		for _, m := range named.FindAllStringSubmatch(text, -1) {
			if !targets[m[1]] {
				t.Errorf("%s: there is no `make %s`", f, m[1])
			}
		}
	}
}

// TestDocsNameAcceptedBackends fails when the docs show a RUNNER_BACKEND the
// daemon refuses to start with.
func TestDocsNameAcceptedBackends(t *testing.T) {
	setting := regexp.MustCompile(`RUNNER_BACKEND=([a-z0-9-]+)`)
	for f, text := range userDocs(t) {
		for _, m := range setting.FindAllStringSubmatch(text, -1) {
			if _, err := config.LoadConfig(config.MapEnv{"RUNNER_BACKEND": m[1]}); err != nil {
				t.Errorf("%s: %v", f, err)
			}
		}
	}
}
