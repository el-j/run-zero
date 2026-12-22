package cache

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCoverageGaps(t *testing.T) {
	dir := t.TempDir()
	m := InitCacheDirs(dir, "arm64", true, "")
	if _, ok := m[filepath.Join(dir, "go-build")]; !ok {
		t.Errorf("expected unscoped go-build mount: %v", m)
	}

	if got := FormatBytes(5 * 1024 * 1024); got != "5.0 MB" {
		t.Errorf("got %s", got)
	}

	if s := CalculateStats(""); s.TotalHuman != "0 B" {
		t.Errorf("empty dir stats %v", s)
	}
	InvalidateStatsCache()
	if s := CalculateStats(filepath.Join(dir, "missing")); s.TotalBytes != 0 {
		t.Errorf("missing dir stats %v", s)
	}

	stats := t.TempDir()
	_ = os.WriteFile(filepath.Join(stats, "file.txt"), []byte("x"), 0o644)
	_ = os.MkdirAll(filepath.Join(stats, "cat"), 0o755)
	_ = os.WriteFile(filepath.Join(stats, "cat", "a"), []byte("hello"), 0o644)
	InvalidateStatsCache()
	first := CalculateStats(stats)
	second := CalculateStats(stats)
	if first.TotalBytes != 5 || second.TotalBytes != 5 || len(second.Categories) != 1 {
		t.Errorf("stats %v %v", first, second)
	}
	InvalidateStatsCache()
}

func TestPurgeGaps(t *testing.T) {
	if err := Purge(filepath.Join(t.TempDir(), "missing"), "", "", true); err == nil {
		t.Error("expected ReadDir error")
	}
	dir := t.TempDir()
	if err := Purge(dir, "", "", false); err != nil {
		t.Error(err)
	}
}

// lockedDir makes dir's entries undeletable for the rest of the test.
func lockedDir(t *testing.T, dir string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
}

func TestPurgeAllReportsWhatItCouldNotDelete(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []string{"aaa", "npm", "zzz"} {
		if err := os.Mkdir(filepath.Join(dir, c), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	lockedDir(t, filepath.Join(dir, "npm"))

	err := Purge(dir, "", "", true)
	if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "npm") {
		t.Errorf("got %v, want a permission error naming npm", err)
	}
	for _, c := range []string{"aaa", "zzz"} {
		if _, err := os.Stat(filepath.Join(dir, c)); !os.IsNotExist(err) {
			t.Errorf("%s must be deleted although npm could not be", c)
		}
	}
}

func TestPurgeRejectsWhatIsNotACacheCategory(t *testing.T) {
	outside := t.TempDir()
	dir := filepath.Join(outside, "cache")
	keep := filepath.Join(outside, "x", "keep")
	for _, d := range []string{keep, filepath.Join(dir, "npm"), filepath.Join(dir, "other"), filepath.Join(dir, "build-cache", "o_r")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, category := range []string{"../x", "..", ".", "/", keep, "npm/../../x", "npm/", "NPM", "other", "a\x00b", " "} {
		if err := Purge(dir, category, "", false); !errors.Is(err, ErrInvalidScope) {
			t.Errorf("category %q: got %v, want ErrInvalidScope", category, err)
		}
	}
	// These would name build-cache itself, the caches of every repo.
	for _, repo := range []string{"..", "/", "___"} {
		if err := Purge(dir, "", repo, false); !errors.Is(err, ErrInvalidScope) {
			t.Errorf("repo %q: got %v, want ErrInvalidScope", repo, err)
		}
	}
	for _, d := range []string{keep, filepath.Join(dir, "npm"), filepath.Join(dir, "other"), filepath.Join(dir, "build-cache", "o_r")} {
		if _, err := os.Stat(d); err != nil {
			t.Errorf("%s must survive: %v", d, err)
		}
	}
}

func TestPurgeDoesNotFollowSymlinksOutOfTheCache(t *testing.T) {
	outside, dir := t.TempDir(), t.TempDir()
	file := filepath.Join(outside, "o_r", "keep")
	if err := os.MkdirAll(file, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"npm", ActionsCacheDir, "build-cache"} {
		if err := os.Symlink(outside, filepath.Join(dir, c)); err != nil {
			t.Fatal(err)
		}
	}
	for name, purge := range map[string]func() error{
		"category":      func() error { return Purge(dir, "npm", "", false) },
		"actions cache": func() error { return Purge(dir, ActionsCacheDir, "", false) },
		"repo":          func() error { return Purge(dir, "", "o/r", false) },
		"all":           func() error { return Purge(dir, "", "", true) },
	} {
		if err := purge(); err == nil || !strings.Contains(err.Error(), "outside the cache directory") {
			t.Errorf("%s: got %v", name, err)
		}
		if _, err := os.Stat(file); err != nil {
			t.Fatalf("%s deleted files outside the cache directory: %v", name, err)
		}
	}
}

func TestPurgeReportsAnUnresolvableLink(t *testing.T) {
	dir := t.TempDir()
	loop := filepath.Join(dir, "npm")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	if err := Purge(dir, "npm", "", false); err == nil {
		t.Error("a link that cannot be resolved must be reported")
	}
}

func TestPurgeWorksWhenTheCacheDirItselfIsALink(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "cache")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(real, "npm", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Purge(link, "npm", "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(real, "npm")); !os.IsNotExist(err) {
		t.Error("npm must be purged")
	}
	if err := Purge(filepath.Join(real, "gone"), "npm", "", false); err == nil {
		t.Error("a missing cache directory must be reported")
	}
}

// Every directory runners and `make init-cache` create can be purged by name.
func TestCategoriesCoverEveryCacheDirectory(t *testing.T) {
	dir := t.TempDir()
	InitCacheDirs(dir, "arm64", true, "")
	InitCacheDirs(dir, "arm64", true, "o/r")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"toolcache", "go-mod", "cargo-registry", ActionsCacheDir}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	for _, name := range names {
		if err := Purge(dir, name, "", false); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
