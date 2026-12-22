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
