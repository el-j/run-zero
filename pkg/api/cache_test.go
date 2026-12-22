package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestServer_CacheHandlers(t *testing.T) {
	srv, _, _, _, _ := setupTestServer(t)
	defer func() { _ = srv.Shutdown(context.Background()) }()

	addr := srv.Addr()

	resp, err := http.Get("http://" + addr + "/api/cache")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/cache failed: %v", err)
	}

	respCacheBad, _ := http.Post("http://"+addr+"/api/cache", "application/json", nil)
	if respCacheBad.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("expected 405 on POST /api/cache, got %d", respCacheBad.StatusCode)
	}

	purgeBody, _ := json.Marshal(CachePurgePayload{Category: "npm"})
	respPurge, err := http.Post("http://"+addr+"/api/cache/purge", "application/json", bytes.NewReader(purgeBody))
	if err != nil || respPurge.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/cache/purge failed: %v", err)
	}

	purgeAll, _ := json.Marshal(CachePurgePayload{All: true})
	respPurgeAll, _ := http.Post("http://"+addr+"/api/cache/purge", "application/json", bytes.NewReader(purgeAll))
	if respPurgeAll.StatusCode != http.StatusOK {
		t.Errorf("expected 200 on purge all, got %d", respPurgeAll.StatusCode)
	}

	respPurgeBad, _ := http.Get("http://" + addr + "/api/cache/purge")
	if respPurgeBad.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("expected 405 on GET /api/cache/purge, got %d", respPurgeBad.StatusCode)
	}

	// The legacy action never deleted anything; it now says where to go instead.
	for _, body := range []string{`{"category":"npm"}`, "", "bad{{{"} {
		resp, err := http.Post("http://"+addr+"/api/actions/clean-cache", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		var answer map[string]string
		_ = json.NewDecoder(resp.Body).Decode(&answer)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusGone || !strings.Contains(answer["error"], "/api/cache/purge") {
			t.Errorf("clean-cache %q: got %d %v", body, resp.StatusCode, answer)
		}
	}

	respCleanBadMethod, _ := http.Get("http://" + addr + "/api/actions/clean-cache")
	if respCleanBadMethod.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("expected 405 on GET clean-cache, got %d", respCleanBadMethod.StatusCode)
	}
}
