package hostcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/el-j/run-zero/"

type goPackage struct {
	ImportPath, Dir           string
	Imports, Deps             []string
	TestGoFiles, XTestGoFiles []string
	TestImports, XTestImports []string
}

// unstubbed returns the packages whose tests can run commands on the host, i.e.
// that contain or depend on code of ours importing os/exec, but do not go through
// Run in their TestMain.
func unstubbed(packages []goPackage, readFile func(string) ([]byte, error)) []string {
	byPath := make(map[string]goPackage)
	runsCommands := make(map[string]bool)
	for _, p := range packages {
		byPath[p.ImportPath] = p
		runsCommands[p.ImportPath] = strings.HasPrefix(p.ImportPath, module) && p.ImportPath != module+"test/hostcli" && slices.Contains(p.Imports, "os/exec")
	}
	var missing []string
	for _, p := range packages {
		files := slices.Concat(p.TestGoFiles, p.XTestGoFiles)
		if len(files) == 0 {
			continue
		}
		reachable := append([]string{p.ImportPath}, p.Deps...)
		for _, imp := range slices.Concat(p.TestImports, p.XTestImports) {
			reachable = append(append(reachable, imp), byPath[imp].Deps...)
		}
		if !slices.ContainsFunc(reachable, func(dep string) bool { return runsCommands[dep] }) {
			continue
		}
		if !slices.ContainsFunc(files, func(file string) bool {
			src, err := readFile(filepath.Join(p.Dir, file))
			return err == nil && bytes.Contains(src, []byte("func TestMain(")) && bytes.Contains(src, []byte("hostcli.Run(m)"))
		}) {
			missing = append(missing, p.ImportPath)
		}
	}
	return missing
}

// Without the stubs a test may delete the VMs of the live fleet (#154).
func TestEveryPackageThatCanReachTheHostIsStubbed(t *testing.T) {
	cmd := exec.Command("go", "list", "-json=ImportPath,Dir,Imports,Deps,TestGoFiles,XTestGoFiles,TestImports,XTestImports", "./...")
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var packages []goPackage
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var p goPackage
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		packages = append(packages, p)
	}
	if missing := unstubbed(packages, os.ReadFile); len(missing) != 0 {
		t.Errorf("tests of these packages can run commands on this host; give them a TestMain like pkg/bridge/hostcli_test.go: %v", missing)
	}
}

func TestUnstubbed(t *testing.T) {
	sources := map[string]string{
		"good/a_test.go": "func TestMain(m *testing.M) { os.Exit(hostcli.Run(m)) }",
		"bad/a_test.go":  "func TestMain(m *testing.M) { m.Run() }",
	}
	read := func(path string) ([]byte, error) {
		if src, ok := sources[path]; ok {
			return []byte(src), nil
		}
		return nil, os.ErrNotExist
	}
	test := []string{"a_test.go"}
	packages := []goPackage{
		{ImportPath: module + "exec", Imports: []string{"os/exec"}},
		{ImportPath: module + "uses", Dir: "bad", Deps: []string{module + "exec"}, TestGoFiles: test},
		{ImportPath: module + "good", Dir: "good", Deps: []string{module + "exec"}, TestGoFiles: test},
		{ImportPath: module + "itself", Dir: "bad", Imports: []string{"os/exec"}, XTestGoFiles: test},
		{ImportPath: module + "testonly", Dir: "none", TestImports: []string{module + "uses"}, TestGoFiles: test},
		{ImportPath: module + "pure", Dir: "none", Deps: []string{"other/exec"}, TestGoFiles: test},
		{ImportPath: "other/exec", Imports: []string{"os/exec"}},
	}
	got := strings.ReplaceAll(strings.Join(unstubbed(packages, read), " "), module, "")
	if got != "uses itself testonly" {
		t.Errorf("got %q", got)
	}
}
