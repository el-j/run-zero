package cache

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ActionsCacheDir is the storage directory of the actions/cache server, below the
// host cache directory.
const ActionsCacheDir = "actions-cache"

// ErrInvalidScope is returned for a category or repo that names no cache.
var ErrInvalidScope = errors.New("unknown cache")

// purgeable are the categories Purge accepts: the directories created by
// InitCacheDirs, by the actions/cache server and by `make init-cache`.
var purgeable = []string{
	"npm", "pnpm", "yarn", "pip", "uv", "go-pkg", "dotnet", "rust", "hostedtoolcache",
	"ms-playwright", "build-cache", "go-build", ActionsCacheDir,
	"toolcache", "go-mod", "cargo-registry",
}

// remove deletes rel below hostCacheDir, unless a symlink leads out of it. The
// actions/cache server has its directory bind-mounted, so only the contents go;
// the server drops the entries whose files are missing.
func remove(hostCacheDir, rel string) error {
	root, err := filepath.EvalSymlinks(hostCacheDir)
	if err != nil {
		return err
	}
	target := filepath.Join(root, rel)
	resolved, err := filepath.EvalSymlinks(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil // never created
	}
	if err != nil {
		return err
	}
	if inside, err := filepath.Rel(root, resolved); err != nil || !filepath.IsLocal(inside) {
		return fmt.Errorf("%s leads to %s, outside the cache directory: not deleted", target, resolved)
	}
	if rel != ActionsCacheDir {
		return os.RemoveAll(target)
	}
	entries, err := os.ReadDir(target)
	errs := []error{err}
	for _, e := range entries {
		errs = append(errs, os.RemoveAll(filepath.Join(target, e.Name())))
	}
	return errors.Join(errs...)
}

// Purge removes one cache category, the build cache of one repo, or everything in
// the host cache directory. A category that cannot be deleted does not keep the
// others from being purged; the error names everything that is left.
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
			errs = append(errs, remove(hostCacheDir, e.Name()))
		}
		return errors.Join(errs...)
	}

	if category != "" {
		if !slices.Contains(purgeable, category) {
			return fmt.Errorf("%w category %q", ErrInvalidScope, category)
		}
		return remove(hostCacheDir, category)
	}

	if repo != "" {
		scope := SanitizeScope(repo)
		if scope == "" {
			return fmt.Errorf("%w repo %q", ErrInvalidScope, repo)
		}
		return remove(hostCacheDir, filepath.Join("build-cache", scope))
	}

	return nil
}
