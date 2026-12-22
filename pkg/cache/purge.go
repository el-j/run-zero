package cache

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ActionsCacheDir is the storage directory of the actions/cache server, below the
// host cache directory.
const ActionsCacheDir = "actions-cache"

// removeCategory deletes one cache category. The actions/cache server has its
// directory bind-mounted, so only the contents go; the server drops the entries
// whose files are missing.
func removeCategory(hostCacheDir, category string) error {
	target := filepath.Join(hostCacheDir, category)
	if category != ActionsCacheDir {
		return os.RemoveAll(target)
	}
	entries, _ := os.ReadDir(target) // not created yet: nothing to remove
	var errs []error
	for _, e := range entries {
		errs = append(errs, os.RemoveAll(filepath.Join(target, e.Name())))
	}
	return errors.Join(errs...)
}

// Purge removes cached files based on category, repo scope, or entire host cache directory.
// A category that cannot be deleted does not keep the others from being purged; the
// error names everything that is left.
func Purge(hostCacheDir string, category, repo string, all bool) error {
	defer InvalidateStatsCache()
	if strings.TrimSpace(hostCacheDir) == "" {
		return nil
	}

	if all {
		entries, err := os.ReadDir(hostCacheDir)
		if err != nil {
			return err
		}
		var errs []error
		for _, e := range entries {
			errs = append(errs, removeCategory(hostCacheDir, e.Name()))
		}
		return errors.Join(errs...)
	}

	if category != "" {
		return removeCategory(hostCacheDir, category)
	}

	if repo != "" {
		safeRepo := SanitizeScope(repo)
		target := filepath.Join(hostCacheDir, "build-cache", safeRepo)
		return os.RemoveAll(target)
	}

	return nil
}
