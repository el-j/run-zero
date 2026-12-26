package builder

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	minFailureBackoff = 30 * time.Minute
	maxFailureBackoff = 24 * time.Hour
)

// buildFailure is the last failure of one image, kept across restarts so that
// the startup check does not repeat a build that fails every time.
type buildFailure struct {
	Content string    `json:"content"` // what was being built; a change makes a new try worthwhile
	Count   int       `json:"count"`
	Error   string    `json:"error"`
	RetryAt time.Time `json:"retry_at"`
}

// failuresMu guards the failure files: several builders share one.
var failuresMu sync.Mutex

func (b *GoldenBuilder) failuresPath() string {
	return filepath.Join(b.cfg.StateDir, "build-failures.json")
}

// contentOf identifies what an image of kind is built from right now.
func (b *GoldenBuilder) contentOf(kind, dockerDir string) string {
	if kind == "vm" {
		return b.stampValue()
	}
	hash, _ := ContextHash(dockerDir)
	return hash
}

// failures returns the recorded failures by "kind/arch".
func (b *GoldenBuilder) failures() map[string]buildFailure {
	all := make(map[string]buildFailure)
	if data, err := os.ReadFile(b.failuresPath()); err == nil {
		_ = json.Unmarshal(data, &all) // an unreadable file only costs the back-off
	}
	if all == nil { // the file says null
		all = make(map[string]buildFailure)
	}
	return all
}

// failureOf returns the recorded failure of an image built from content.
func (b *GoldenBuilder) failureOf(kind, arch, content string) (buildFailure, bool) {
	failuresMu.Lock()
	defer failuresMu.Unlock()
	f, ok := b.failures()[kind+"/"+arch]
	return f, ok && f.Content == content
}

// noteOutcome records how the build of an image ended.
func (b *GoldenBuilder) noteOutcome(it ImageBuildItem, content string, buildErr error) error {
	failuresMu.Lock()
	defer failuresMu.Unlock()
	all, key := b.failures(), it.Kind+"/"+it.Arch
	f, failedBefore := all[key]
	switch {
	case buildErr != nil:
		if f.Content != content {
			f = buildFailure{Content: content}
		}
		delay := min(minFailureBackoff<<min(f.Count, 10), maxFailureBackoff) // 10: no overflow
		f.Count++
		f.Error, f.RetryAt = buildErr.Error(), time.Now().Add(delay).UTC()
		all[key] = f
	case failedBefore:
		delete(all, key)
	default:
		return nil
	}
	data, _ := json.MarshalIndent(all, "", "  ") // JSON-safe fields only
	if err := os.MkdirAll(b.cfg.StateDir, 0o755); err != nil {
		return err
	}
	tmp := b.failuresPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, b.failuresPath())
}

// annotateFailures adds the last build failure to the images that are not ready.
func (b *GoldenBuilder) annotateFailures(kind, dockerDir string, images []InfrastructureImageStatus) {
	content := b.contentOf(kind, dockerDir)
	for i := range images {
		if images[i].Status == string(StatusReady) {
			continue
		}
		if f, ok := b.failureOf(kind, images[i].Arch, content); ok {
			images[i].LastError, images[i].RetryAt = f.Error, f.RetryAt.Format(time.RFC3339)
		}
	}
}
