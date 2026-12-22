package docker_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/el-j/run-zero/docker"
)

// utf16le encodes an ASCII string the way .NET stores string literals.
func utf16le(s string) []byte {
	var b []byte
	for i := 0; i < len(s); i++ {
		b = append(b, s[i], 0)
	}
	return b
}

// userString is s as a string literal in a .NET assembly: length, UTF-16, flag byte.
func userString(s string) []byte {
	return append(append([]byte{byte(2*len(s) + 1)}, utf16le(s)...), 0)
}

// cacheRig is a fake runner directory plus stubs for the commands the setup calls.
type cacheRig struct {
	dir, bin, worker, hosts string
}

// newCacheRig stubs curl so that the server answers directly ("direct"), only
// through an address given with --resolve ("mapped"), or not at all ("down").
func newCacheRig(t *testing.T, server, literal string) cacheRig {
	t.Helper()
	root := t.TempDir()
	r := cacheRig{dir: filepath.Join(root, "runner"), bin: filepath.Join(root, "bin"), hosts: filepath.Join(root, "hosts")}
	r.worker = filepath.Join(r.dir, "bin", "Runner.Worker.dll")
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var literals []byte
	for _, l := range strings.Fields(literal) {
		literals = append(literals, userString(l)...)
	}
	write(r.worker, "\x00MZ\xff"+string(literals)+"\xfe tail")
	write(r.hosts, "127.0.0.1 localhost\n")
	write(filepath.Join(r.bin, "sudo"), "#!/bin/bash\nexec \"$@\"\n")
	write(filepath.Join(r.bin, "docker"), "#!/bin/bash\nprintf '[%s]' \"$@\"\n")
	// Once the hosts file maps the name, a direct request works too.
	write(filepath.Join(r.bin, "curl"), `#!/bin/bash
case "`+server+`" in
  direct) echo healthy ;;
  mapped) if [[ "$*" == *"--resolve cache.lan:49508:"* ]] || grep -q 'cache.lan' "$RUNZERO_HOSTS_FILE"; then echo healthy; else exit 6; fi ;;
  *) exit 7 ;;
esac
`)
	return r
}

// run sources the script, sets up the cache and then runs more bash.
func (r cacheRig) run(t *testing.T, url, after string) string {
	t.Helper()
	cmd := exec.Command("bash", "-c", docker.ActionsCacheScript+"\nset -e\nrunzero_use_actions_cache "+r.dir+" || true\n"+after)
	cmd.Env = append(os.Environ(), "PATH="+r.bin+":"+os.Getenv("PATH"), "RUNZERO_ACTIONS_CACHE_URL="+url, "RUNZERO_HOSTS_FILE="+r.hosts, "ACTIONS_RESULTS_URL=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	return string(out)
}

func (r cacheRig) patched(t *testing.T) bool {
	t.Helper()
	data, err := os.ReadFile(r.worker)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("\x00MZ\xff")) || !bytes.HasSuffix(data, []byte("\xfe tail")) {
		t.Fatalf("bytes around the variable name changed: %q", data)
	}
	return bytes.Contains(data, userString("ACTIONS_RESULTS_ORL"))
}

const cacheURL = "http://cache.lan:49508"

func TestActionsCacheScript_PointsRunnerAtServer(t *testing.T) {
	r := newCacheRig(t, "direct", "ACTIONS_RESULTS_URL")
	out := r.run(t, cacheURL, `echo "URL=$ACTIONS_RESULTS_URL"`)
	// @actions/cache concatenates the service path, so the slash is required.
	if !strings.Contains(out, "URL="+cacheURL+"/\n") || !r.patched(t) {
		t.Errorf("runner not pointed at the cache (patched=%v):\n%s", r.patched(t), out)
	}
}

// Jobs in containers get only variables the runner names on the docker command
// line; without the wrapper ACTIONS_RESULTS_URL would be missing there and
// artifact uploads would fail.
func TestActionsCacheScript_DockerWrapper(t *testing.T) {
	call := `ACTIONS_RESULTS_ORL=https://github.example/ docker exec -e ACTIONS_RESULTS_ORL -e 'ACTIONS_RESULTS_ORL=https://github.example/' -e "A=b c" id sh -c 'echo ACTIONS_RESULTS_ORL here'`
	for server, want := range map[string]string{"direct": cacheURL + "/", "mapped": "https://github.example/"} {
		out := newCacheRig(t, server, "ACTIONS_RESULTS_URL").run(t, cacheURL, call)
		wantArgs := "[exec][-e][ACTIONS_RESULTS_URL=" + want + "][-e][ACTIONS_RESULTS_URL=" + want + "][-e][A=b c][id][sh][-c][echo ACTIONS_RESULTS_ORL here]"
		if !strings.Contains(out, wantArgs) {
			t.Errorf("%s: want %s\ngot %s", server, wantArgs, out)
		}
	}
}

func TestActionsCacheScript_MapsUnresolvableHost(t *testing.T) {
	r := newCacheRig(t, "mapped", "ACTIONS_RESULTS_URL")
	r.run(t, cacheURL, "")
	r.run(t, cacheURL, "") // a second start must not add a second line
	hosts, err := os.ReadFile(r.hosts)
	if err != nil {
		t.Fatal(err)
	}
	if want := "127.0.0.1 cache.lan # runzero-actions-cache\n127.0.0.1 localhost\n"; string(hosts) != want {
		t.Errorf("hosts = %q, want %q", hosts, want)
	}
	if !r.patched(t) {
		t.Error("runner not patched")
	}
}

// Without a usable server the runner must behave like a stock one, also when an
// earlier start of the same container patched it.
func TestActionsCacheScript_FallsBackToStockRunner(t *testing.T) {
	for name, tc := range map[string]struct{ server, url, literal string }{
		"server down":             {"down", cacheURL, "ACTIONS_RESULTS_URL"},
		"disabled":                {"direct", "", "ACTIONS_RESULTS_URL"},
		"down after patched run":  {"down", cacheURL, "ACTIONS_RESULTS_ORL"},
		"disabled after patch":    {"direct", "", "ACTIONS_RESULTS_ORL"},
		"runner without the name": {"direct", cacheURL, "SOMETHING_ELSE"},
		"only a longer name":      {"direct", cacheURL, "ACTIONS_RESULTS_URL_V2"},
		"name occurs twice":       {"direct", cacheURL, "ACTIONS_RESULTS_URL ACTIONS_RESULTS_URL"},
	} {
		r := newCacheRig(t, tc.server, tc.literal)
		out := r.run(t, tc.url, `echo "URL=$ACTIONS_RESULTS_URL"; command -v docker`)
		if r.patched(t) || !strings.Contains(out, "URL=\n") || !strings.Contains(out, r.bin+"/docker") {
			t.Errorf("%s: not a stock runner (patched=%v):\n%s", name, r.patched(t), out)
		}
		if tc.url != "" && !strings.Contains(out, "GitHub's cache") {
			t.Errorf("%s: fallback is silent:\n%s", name, out)
		}
	}
}

func TestActionsCacheScript_LeavesLongerNamesAlone(t *testing.T) {
	r := newCacheRig(t, "direct", "ACTIONS_RESULTS_URL_V2 ACTIONS_RESULTS_URL X_ACTIONS_RESULTS_URL")
	r.run(t, cacheURL, "")
	data, err := os.ReadFile(r.worker)
	if err != nil {
		t.Fatal(err)
	}
	if !r.patched(t) || !bytes.Contains(data, userString("ACTIONS_RESULTS_URL_V2")) || !bytes.Contains(data, userString("X_ACTIONS_RESULTS_URL")) {
		t.Errorf("want only the exact name replaced, got %q", data)
	}
}

// A worker that stays patched gets no address from GitHub, so the script has to say
// so and supply GitHub's address, whether or not the cache server is up.
func TestActionsCacheScript_FailedRestoreUsesGitHub(t *testing.T) {
	const github = "https://results-receiver.actions.githubusercontent.com/"
	for name, url := range map[string]string{"enabled": cacheURL, "disabled": ""} {
		r := newCacheRig(t, "direct", "ACTIONS_RESULTS_ORL")
		// The new worker cannot be written: its temporary name is taken by a directory.
		if err := os.Mkdir(r.worker+".runzero", 0o755); err != nil {
			t.Fatal(err)
		}
		out := r.run(t, url, `echo "URL=$ACTIONS_RESULTS_URL"; ACTIONS_RESULTS_ORL=https://job.example/ docker exec -e ACTIONS_RESULTS_ORL id`)
		for _, want := range []string{"could not be restored", "URL=" + github + "\n", "[-e][ACTIONS_RESULTS_URL=https://job.example/][id]"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: output lacks %q:\n%s", name, want, out)
			}
		}
	}
}

// Without the docker wrapper container jobs would lose the address, so no patch then.
func TestActionsCacheScript_NoWrapperNoPatch(t *testing.T) {
	r := newCacheRig(t, "direct", "ACTIONS_RESULTS_URL")
	if err := os.WriteFile(filepath.Join(r.dir, ".runzero-bin"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := r.run(t, cacheURL, `echo "URL=$ACTIONS_RESULTS_URL"`); r.patched(t) || !strings.Contains(out, "URL=\n") || !strings.Contains(out, "GitHub's cache") {
		t.Errorf("not a stock runner (patched=%v):\n%s", r.patched(t), out)
	}
}

// config.sh records PATH for the runner, so the setup has to come first.
func TestStartScript_SetsUpActionsCacheBeforeConfig(t *testing.T) {
	script, err := os.ReadFile("start.sh")
	if err != nil {
		t.Fatal(err)
	}
	setup, config := bytes.Index(script, []byte("runzero_use_actions_cache .")), bytes.Index(script, []byte("./config.sh \"${CONFIG_ARGS[@]}\""))
	if setup < 0 || config < setup {
		t.Errorf("setup at %d, config.sh at %d", setup, config)
	}
}

// The server must verify job tokens: they carry the repository that scopes keys.
func TestCompose_ActionsCacheIsPinnedOptionalAndVerifiesTokens(t *testing.T) {
	data, err := os.ReadFile("../docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	_, svc, found := strings.Cut(string(data), "\n  actions-cache:\n")
	if !found {
		t.Fatal("no actions-cache service")
	}
	svc, _, _ = strings.Cut(svc, "\n  # =====")
	for _, want := range []string{"github-actions-cache-server:10.1.0@sha256:", "profiles:\n      - actions-cache\n", "}/actions-cache:/data/storage", `"${ACTIONS_CACHE_PUBLISH_ADDR:-127.0.0.1}:49508:3000"`, "mem_limit: ", "CACHE_MAX_SIZE_BYTES=", "CACHE_CLEANUP_OLDER_THAN_DAYS="} {
		if !strings.Contains(svc, want) {
			t.Errorf("actions-cache service lacks %q", want)
		}
	}
	if strings.Contains(svc, "SKIP_TOKEN_VALIDATION") {
		t.Error("token validation must stay on")
	}
}

// `make start` must not start the server unless ACTIONS_CACHE_ENABLED says so.
func TestMake_ActionsCacheProfileIsOptIn(t *testing.T) {
	common, err := filepath.Abs("../mk/common.mk")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, env, dotenv string
		on                bool
	}{
		{"default", "", "", false},
		{"CACHE_ENABLED alone", "", "CACHE_ENABLED=true\n", false},
		{"commented out", "", "# ACTIONS_CACHE_ENABLED=true\n", false},
		{"off in .env", "", "ACTIONS_CACHE_ENABLED=false\n", false},
		{"not a boolean", "", "ACTIONS_CACHE_ENABLED=maybe\n", false},
		{"on in .env", "", "CACHE_ENABLED=false\nACTIONS_CACHE_ENABLED=\"True\"\n", true},
		{"environment wins", "ACTIONS_CACHE_ENABLED=off", "ACTIONS_CACHE_ENABLED=true\n", false},
		{"on with a comment", "", "ACTIONS_CACHE_ENABLED=true # try it\n", true},
		{"quoted with a comment", "", "ACTIONS_CACHE_ENABLED=\"true\"   # try it\n", true},
		{"off with a comment", "", "ACTIONS_CACHE_ENABLED=false # not true\n", false},
		{"on in the environment", "ACTIONS_CACHE_ENABLED=1", "", true},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(tc.dotenv), 0o600); err != nil {
			t.Fatal(err)
		}
		makefile := "show:\n\t@echo 'profile=[$(COMPOSE_CACHE_PROFILE)]'\ninclude " + common + "\n"
		if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(makefile), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("make", "-s", "-C", dir, "show")
		cmd.Env = append(os.Environ(), "CACHE_ENABLED=", "ACTIONS_CACHE_ENABLED=")
		if tc.env != "" {
			cmd.Env = append(cmd.Env, tc.env)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", tc.name, err, out)
		}
		want := "profile=[]"
		if tc.on {
			want = "profile=[--profile actions-cache]"
		}
		if !strings.Contains(string(out), want) {
			t.Errorf("%s: want %s, got %s", tc.name, want, out)
		}
	}
}

// Static runners self-start from compose, so nothing else would hold the URL back.
func TestCompose_StaticRunnersGetNoCacheURLByDefault(t *testing.T) {
	data, err := os.ReadFile("../docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "- RUNZERO_ACTIONS_CACHE_URL="); n != strings.Count(string(data), "- RUNZERO_ACTIONS_CACHE_URL=${RUNZERO_ACTIONS_CACHE_URL:-}\n") || n != 2 {
		t.Errorf("want 2 static runners with an empty default, got %d entries", n)
	}
}
