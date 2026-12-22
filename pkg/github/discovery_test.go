package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDiscoverRepositories_ExplicitConfig(t *testing.T) {
	client := NewClient("token", "", nil)
	repos, err := client.DiscoverRepositories(context.Background(), "owner", "", 60, true, "el-j/herbful, el-j/run-zero, el-j/herbful")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(repos) != 2 {
		t.Fatalf("expected 2 repos, got %d", len(repos))
	}
	if repos[0] != "el-j/herbful" || repos[1] != "el-j/run-zero" {
		t.Errorf("expected sorted unique repos, got %v", repos)
	}
}

func TestDiscoverRepositories_AutoDiscoverOrg(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	oldTime := time.Now().UTC().AddDate(0, 0, -100).Format(time.RFC3339)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/my-org":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"type": "Organization"}`))
		case "/orgs/my-org/repos":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"full_name": "my-org/repo1", "archived": false, "pushed_at": "` + now + `"},
				{"full_name": "my-org/archived-repo", "archived": true, "pushed_at": "` + now + `"},
				{"full_name": "other/repo", "archived": false, "pushed_at": "` + now + `"},
				{"full_name": "my-org/old-repo", "archived": false, "pushed_at": "` + oldTime + `"}
			]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClient("token", server.URL, server.Client())
	repos, err := client.DiscoverRepositories(context.Background(), "my-org", "", 60, true, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(repos) != 1 || repos[0] != "my-org/repo1" {
		t.Errorf("expected ['my-org/repo1'], got %v", repos)
	}
}

func TestIsPrivate(t *testing.T) {
	hits, status, body := map[string]int{}, http.StatusOK, `{"private":true}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits[r.URL.Path]++
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/user/repos" {
			_, _ = w.Write([]byte(`[{"full_name":"Me/Secret","private":true},{"full_name":"me/open","private":false}]`))
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	c := NewClient("t", srv.URL, srv.Client())
	now := time.Unix(1_900_000_000, 0)
	c.nowFn = func() time.Time { return now }
	check := func(repo string, want bool, lookups int) {
		t.Helper()
		got, err := c.IsPrivate(context.Background(), repo)
		if err != nil || got != want || hits["/repos/"+repo] != lookups {
			t.Errorf("%s: private=%v err=%v lookups=%d; want %v after %d", repo, got, err, hits["/repos/"+repo], want, lookups)
		}
	}

	if _, err := c.DiscoverRepositories(context.Background(), "me", "", 60, true, ""); err != nil {
		t.Fatal(err)
	}
	check("me/secret", true, 0) // known from the listing, whatever the case
	check("me/open", false, 0)

	check("x/y", true, 1)
	now = now.Add(visibilityTTL - time.Nanosecond)
	check("x/y", true, 1)
	now = now.Add(time.Nanosecond)
	body = `{"private":false}`
	check("x/y", false, 2)

	status = http.StatusInternalServerError
	for range 2 { // failures are remembered briefly too
		if _, err := c.IsPrivate(context.Background(), "x/z"); err == nil {
			t.Fatal("expected an error")
		}
	}
	if hits["/repos/x/z"] != 1 {
		t.Errorf("failed lookup repeated %d times", hits["/repos/x/z"])
	}
	status = http.StatusOK
	now = now.Add(VisibilityRetry)
	check("x/z", false, 2)
}
