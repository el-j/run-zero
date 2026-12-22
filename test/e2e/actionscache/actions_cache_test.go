// Package actionscache talks to the actions/cache server pinned in
// docker-compose.yml the way @actions/cache does, without GitHub.
//
// It needs Docker and is skipped unless RUNZERO_E2E_DOCKER is set (`make cache-e2e`).
// Job tokens are unsigned, so the throwaway server skips signature validation; that
// the compose service keeps validating is checked in docker/actions_cache_test.go.
package actionscache

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

type server struct {
	base    string // address on this host
	storage string // host directory with the cached files
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// startServer runs the image pinned in docker-compose.yml on a free loopback port.
func startServer(t *testing.T) server {
	t.Helper()
	if os.Getenv("RUNZERO_E2E_DOCKER") == "" {
		t.Skip("needs Docker: run `make cache-e2e`")
	}
	compose, err := os.ReadFile("../../../docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	image := regexp.MustCompile(`image: (\S*github-actions-cache-server\S*)`).FindSubmatch(compose)
	if image == nil {
		t.Fatal("docker-compose.yml has no actions/cache server image")
	}
	storage := t.TempDir()
	id := docker(t, "run", "-d", "--rm", "-p", "127.0.0.1::3000", "-v", storage+":/data/storage",
		"-e", "API_BASE_URL=http://cache.invalid", "-e", "SKIP_TOKEN_VALIDATION=true",
		"-e", "STORAGE_FILESYSTEM_PATH=/data/storage", string(image[1]))
	t.Cleanup(func() { _ = exec.Command("docker", "stop", "-t", "2", id).Run() })

	s := server{base: "http://" + docker(t, "port", id, "3000/tcp"), storage: storage}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if resp, err := http.Get(s.base + "/health"); err == nil {
			_ = resp.Body.Close()
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("server not healthy:\n%s", docker(t, "logs", id))
		}
	}
}

// token is an unsigned job token for a repository and one branch scope.
func token(repoID, branch string) string {
	scopes, _ := json.Marshal([]map[string]any{{"Scope": "refs/heads/" + branch, "Permission": 3}})
	claims, _ := json.Marshal(map[string]string{"repository_id": repoID, "ac": string(scopes)})
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc(claims) + ".c2ln"
}

func (s server) do(t *testing.T, method, url, tok string, body []byte) []byte {
	t.Helper()
	req, err := http.NewRequest(method, strings.Replace(url, "http://cache.invalid", s.base, 1), bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode >= 300 {
		t.Fatalf("%s %s: %d %v %s", method, url, resp.StatusCode, err, data)
	}
	return data
}

type reply struct {
	OK          bool   `json:"ok"`
	UploadURL   string `json:"signed_upload_url"`
	DownloadURL string `json:"signed_download_url"`
}

func (s server) call(t *testing.T, tok, method, key string) reply {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"key": key, "version": "v1"})
	var r reply
	data := s.do(t, http.MethodPost, s.base+"/twirp/github.actions.results.api.v1.CacheService/"+method, tok, body)
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatalf("%s: %v in %s", method, err, data)
	}
	return r
}

func (s server) save(t *testing.T, tok, key, content string) {
	t.Helper()
	created := s.call(t, tok, "CreateCacheEntry", key)
	if !created.OK {
		t.Fatalf("could not reserve %s", key)
	}
	s.do(t, http.MethodPut, created.UploadURL, "", []byte(content))
	if !s.call(t, tok, "FinalizeCacheEntryUpload", key).OK {
		t.Fatalf("could not finalize %s", key)
	}
}

// restore returns the cached content, or "" on a miss.
func (s server) restore(t *testing.T, tok, key string) string {
	t.Helper()
	found := s.call(t, tok, "GetCacheEntryDownloadURL", key)
	if !found.OK {
		return ""
	}
	return string(s.do(t, http.MethodGet, found.DownloadURL, "", nil))
}

func TestCacheKeysAreRepoScoped(t *testing.T) {
	s := startServer(t)
	repoA, repoB := token("1", "main"), token("2", "main")

	s.save(t, repoA, "deps", "from A")
	if got := s.restore(t, repoA, "deps"); got != "from A" {
		t.Fatalf("second run of repo A got %q, want a hit", got)
	}
	if got := s.restore(t, repoB, "deps"); got != "" {
		t.Errorf("repo B read %q from repo A", got)
	}
	s.save(t, repoB, "deps", "from B")
	if a, b := s.restore(t, repoA, "deps"), s.restore(t, repoB, "deps"); a != "from A" || b != "from B" {
		t.Errorf("same key in two repos: A=%q B=%q", a, b)
	}
	if got := s.restore(t, token("1", "feature"), "deps"); got != "" {
		t.Errorf("a token without the main scope read %q", got)
	}
}

// The dashboard's purge deletes the files under a running server (pkg/cache.Purge).
func TestPurgedFilesBecomeMisses(t *testing.T) {
	s := startServer(t)
	repo := token("1", "main")
	s.save(t, repo, "deps", "old")
	entries, err := os.ReadDir(s.storage)
	if err != nil || len(entries) == 0 {
		t.Fatalf("no cached files in the mounted directory: %v", err)
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(s.storage, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
	// The server looks for the files before it answers with a hit, but on macOS a
	// deletion on the host takes a moment to show up inside the container.
	start := time.Now()
	for s.call(t, repo, "GetCacheEntryDownloadURL", "deps").OK {
		if time.Since(start) > 15*time.Second {
			t.Fatal("purged entry is still a hit")
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Logf("miss %s after the purge", time.Since(start).Round(time.Millisecond))
	s.save(t, repo, "deps", "new")
	if got := s.restore(t, repo, "deps"); got != "new" {
		t.Errorf("got %q after saving again, want new", got)
	}
}
