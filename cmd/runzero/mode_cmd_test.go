package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type modeServer struct {
	*httptest.Server
	mu    sync.Mutex
	posts []map[string]any
}

func newModeServer(t *testing.T, routing string, postStatus int, postBody string) *modeServer {
	t.Helper()
	ms := &modeServer{}
	ms.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/status" && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"routing":`+routing+`}`)
		case r.URL.Path == "/api/settings" && r.Method == http.MethodPost:
			var m map[string]any
			_ = json.NewDecoder(r.Body).Decode(&m)
			ms.mu.Lock()
			ms.posts = append(ms.posts, m)
			ms.mu.Unlock()
			w.WriteHeader(postStatus)
			_, _ = io.WriteString(w, postBody)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ms.Close)
	return ms
}

const knownRouting = `{"mode":"auto","threshold":100,"on_unknown":"take","minutes_remaining":250,"minutes_known":true,"billing_ok":true,"effective":"github"}`
const unknownRouting = `{"mode":"auto","threshold":100,"on_unknown":"leave","minutes_remaining":0,"minutes_known":false,"billing_ok":false,"effective":"run-zero"}`

func runModeArgs(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := runMode(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestModeStatusKnown(t *testing.T) {
	ms := newModeServer(t, knownRouting, 200, `{}`)
	for _, args := range [][]string{{"--api", ms.URL}, {"status", "--api", ms.URL}} {
		code, out, _ := runModeArgs(args...)
		if code != 0 {
			t.Fatalf("code %d", code)
		}
		for _, want := range []string{"auto", "100", "take", "250", "not enforced yet"} {
			if !strings.Contains(out, want) {
				t.Errorf("output missing %q: %s", want, out)
			}
		}
	}
}

func TestModeStatusUnknownMinutes(t *testing.T) {
	ms := newModeServer(t, unknownRouting, 200, `{}`)
	code, out, _ := runModeArgs("--api", ms.URL)
	if code != 0 {
		t.Fatalf("code %d out %s", code, out)
	}
	if !strings.Contains(out, "Minutes remaining:  unknown\n") {
		t.Errorf("missing unknown minutes line: %s", out)
	}
	if strings.Contains(out, "Minutes remaining:  0") {
		t.Errorf("fabricated number: %s", out)
	}
	if !strings.Contains(out, "Effective runner:   not enforced yet (scaler integration pending)\n") {
		t.Errorf("missing not-enforced line: %s", out)
	}
	if strings.Contains(out, "Effective runner:   run-zero") {
		t.Errorf("claims routing that is not happening: %s", out)
	}
}

func TestModeStatusActiveShowsEffective(t *testing.T) {
	body := strings.Replace(unknownRouting, `"effective"`, `"active":true,"effective"`, 1)
	ms := newModeServer(t, body, 200, `{}`)
	code, out, _ := runModeArgs("--api", ms.URL)
	if code != 0 || !strings.Contains(out, "Effective runner:   run-zero\n") {
		t.Errorf("code %d out %s", code, out)
	}
}

func TestModeStatusMissingActiveIsNotEnforced(t *testing.T) {
	// knownRouting has no "active" key (older or newer daemon).
	ms := newModeServer(t, knownRouting, 200, `{}`)
	code, out, _ := runModeArgs("--api", ms.URL)
	if code != 0 || !strings.Contains(out, "Effective runner:   not enforced yet (scaler integration pending)\n") {
		t.Errorf("code %d out %s", code, out)
	}
}

func TestModeStatusOldDaemonNoRoutingBlock(t *testing.T) {
	for name, body := range map[string]string{
		"absent":          `{"other":1}`,
		"null":            `{"routing":null}`,
		"empty effective": `{"routing":{"mode":"auto","threshold":100}}`,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, body) }))
		code, out, errb := runModeArgs("--api", srv.URL)
		srv.Close()
		if code != 1 || out != "" || !strings.Contains(errb, "no routing info") {
			t.Errorf("%s: code %d out %q err %q", name, code, out, errb)
		}
	}
}

func TestModeSetThenOldDaemonNoRouting(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	code, out, errb := runModeArgs("zero", "--api", srv.URL)
	if code != 1 || out != "" || !strings.Contains(errb, "upgrade the run-zero stack") {
		t.Errorf("code %d out %q err %q", code, out, errb)
	}
}

func TestModeStatusWithSettingFlagRejected(t *testing.T) {
	ms := newModeServer(t, knownRouting, 200, `{}`)
	if code, _, _ := runModeArgs("status", "--threshold", "5", "--api", ms.URL); code != 2 {
		t.Errorf("code %d want 2", code)
	}
	if len(ms.posts) != 0 {
		t.Errorf("posted %v", ms.posts)
	}
}

func TestModeTwoModesRejected(t *testing.T) {
	ms := newModeServer(t, knownRouting, 200, `{}`)
	if code, _, _ := runModeArgs("zero", "auto", "--api", ms.URL); code != 2 {
		t.Errorf("code %d want 2", code)
	}
	if len(ms.posts) != 0 {
		t.Errorf("posted %v", ms.posts)
	}
}

func TestModeStatusBodyIsSizeLimited(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"routing":{"mode":"auto","effective":"github","pad":"`)
		_, _ = w.Write(bytes.Repeat([]byte("a"), 2<<20))
		_, _ = io.WriteString(w, `"}}`)
	}))
	defer srv.Close()
	code, out, errb := runModeArgs("--api", srv.URL)
	if code != 1 || out != "" || !strings.Contains(errb, "unexpected /api/status response") {
		t.Errorf("code %d out %q err %q", code, out, errb)
	}
}

func TestModeSetOnlyMode(t *testing.T) {
	ms := newModeServer(t, knownRouting, 200, `{}`)
	code, _, _ := runModeArgs("zero", "--api", ms.URL)
	if code != 0 || len(ms.posts) != 1 {
		t.Fatalf("code %d posts %v", code, ms.posts)
	}
	if len(ms.posts[0]) != 1 || ms.posts[0]["runner_mode"] != "zero" {
		t.Errorf("body %v", ms.posts[0])
	}
}

func TestModeFlagsCombine(t *testing.T) {
	ms := newModeServer(t, knownRouting, 200, `{}`)
	code, _, _ := runModeArgs("auto", "--threshold", "50", "--on-unknown", "leave", "--included-minutes", "3000", "--api", ms.URL)
	if code != 0 || len(ms.posts) != 1 {
		t.Fatalf("code %d posts %v", code, ms.posts)
	}
	p := ms.posts[0]
	if len(p) != 4 || p["runner_mode"] != "auto" || p["minutes_threshold"] != float64(50) ||
		p["minutes_on_unknown"] != "leave" || p["actions_included_minutes"] != float64(3000) {
		t.Errorf("body %v", p)
	}
	ms.posts = nil
	code, _, _ = runModeArgs("--threshold", "100", "--api", ms.URL)
	if code != 0 || len(ms.posts) != 1 || len(ms.posts[0]) != 1 || ms.posts[0]["minutes_threshold"] != float64(100) {
		t.Errorf("flag-only: code %d posts %v", code, ms.posts)
	}
}

func TestModeBadValuesPostNothing(t *testing.T) {
	ms := newModeServer(t, knownRouting, 200, `{}`)
	cases := [][]string{
		{"bogus"},
		{"--threshold", "-1"},
		{"--on-unknown", "maybe"},
		{"--included-minutes", "-5"},
		{"auto", "extra"},
		{"--nope"},
	}
	for _, c := range cases {
		code, _, _ := runModeArgs(append(c, "--api", ms.URL)...)
		if code != 2 {
			t.Errorf("%v: code %d want 2", c, code)
		}
	}
	if len(ms.posts) != 0 {
		t.Errorf("posted %v", ms.posts)
	}
}

func TestModeServer400(t *testing.T) {
	ms := newModeServer(t, knownRouting, 400, `{"error":"threshold too large"}`)
	code, _, errb := runModeArgs("auto", "--api", ms.URL)
	if code != 2 || !strings.Contains(errb, "threshold too large") {
		t.Fatalf("code %d err %s", code, errb)
	}
}

func TestModeServer500(t *testing.T) {
	ms := newModeServer(t, knownRouting, 500, `{"error":"boom"}`)
	if code, _, _ := runModeArgs("auto", "--api", ms.URL); code != 1 {
		t.Fatalf("code %d", code)
	}
}

func TestModeUnreachable(t *testing.T) {
	s := httptest.NewServer(http.NotFoundHandler())
	url := s.URL
	s.Close()
	code, _, errb := runModeArgs("--api", url)
	if code != 1 || !strings.Contains(errb, "does not appear to be running at "+url) || !strings.Contains(errb, "make start") {
		t.Fatalf("code %d err %s", code, errb)
	}
}

func TestModeSetUnreachable(t *testing.T) {
	s := httptest.NewServer(http.NotFoundHandler())
	url := s.URL
	s.Close()
	code, _, errb := runModeArgs("auto", "--api", url)
	if code != 1 || !strings.Contains(errb, "does not appear to be running at "+url) {
		t.Fatalf("code %d err %s", code, errb)
	}
}

func TestModeStatusBadJSONAndHTTPError(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "nope") }))
	defer bad.Close()
	if code, _, _ := runModeArgs("--api", bad.URL); code != 1 {
		t.Errorf("bad json code %d", code)
	}
	nf := httptest.NewServer(http.NotFoundHandler())
	defer nf.Close()
	if code, _, _ := runModeArgs("--api", nf.URL); code != 1 {
		t.Errorf("404 code %d", code)
	}
}

func TestModeDefaultURLFromConfig(t *testing.T) {
	dir := t.TempDir()
	envf := filepath.Join(dir, ".env")
	_ = os.WriteFile(envf, []byte("DASHBOARD_PORT=51234\n"), 0o600)
	if got := modeBaseURL("", envf); got != "http://127.0.0.1:51234" {
		t.Errorf("got %s", got)
	}
	if got := modeBaseURL("", filepath.Join(dir, "missing")); got != "http://127.0.0.1:49505" {
		t.Errorf("got %s", got)
	}
	if got := modeBaseURL("http://x:1/", envf); got != "http://x:1" {
		t.Errorf("got %s", got)
	}
}

func TestRunDispatchesMode(t *testing.T) {
	ms := newModeServer(t, knownRouting, 200, `{}`)
	var out, errb bytes.Buffer
	if code := run([]string{"mode", "--api", ms.URL}, &out, &errb); code != 0 {
		t.Fatalf("code %d", code)
	}
}
