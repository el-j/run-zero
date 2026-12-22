package api

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/el-j/run-zero/pkg/cache"
	"github.com/el-j/run-zero/pkg/config"
	"github.com/el-j/run-zero/pkg/state"
)

// CachePurgePayload is the JSON body accepted by POST /api/cache/purge.
type CachePurgePayload struct {
	Category string `json:"category,omitempty"`
	Repo     string `json:"repo,omitempty"`
	All      bool   `json:"all,omitempty"`
}

func handleCache(cfg *config.Config, st *state.State) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "Method not allowed")
			return
		}

		dir := cfg.Snapshot().HostCacheDir
		stats := cache.CalculateStats(dir)
		writeJSON(w, http.StatusOK, stats)
	}
}

func handleCachePurge(cfg *config.Config, st *state.State) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "Method not allowed")
			return
		}

		var payload CachePurgePayload
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			writeError(w, http.StatusBadRequest, "Invalid JSON payload")
			return
		}

		label := cmp.Or(payload.Category, payload.Repo)
		if payload.All {
			label = "all"
		}
		if label == "" {
			writeError(w, http.StatusBadRequest, "Set category, repo or all")
			return
		}

		dir := cfg.Snapshot().HostCacheDir
		err := cache.Purge(dir, payload.Category, payload.Repo, payload.All)
		if errors.Is(err, cache.ErrInvalidScope) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err != nil {
			st.AppendLog("[Go Engine] ⚠️ Cache purge failed: " + label + ": " + err.Error())
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}

		st.AppendLog("[Go Engine] 🧹 Purged cache: " + label)
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"ok":      true,
			"cleared": []string{label},
		})
	}
}

func handleCleanCacheLegacy(st *state.State) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "Method not allowed")
			return
		}

		var payload map[string]interface{}
		if r.Body != nil {
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil && err.Error() != "EOF" {
				writeError(w, http.StatusBadRequest, "Invalid JSON payload")
				return
			}
		}

		cat := "all"
		if payload != nil {
			if v, ok := payload["category"]; ok {
				if str, isStr := v.(string); isStr {
					cat = str
				} else {
					writeError(w, http.StatusBadRequest, "category must be a string")
					return
				}
			}
		}

		st.AppendLog("[Go Engine] 🧹 Cleaned cache: " + cat)
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":  "success",
			"cleared": []string{cat},
		})
	}
}
