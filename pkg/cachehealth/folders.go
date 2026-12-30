package cachehealth

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/el-j/run-zero/pkg/cache"
)

const folderTTL = 5 * time.Minute

// Budget bounds the work of sizing the cache folders so a huge tree cannot
// stall the API.
type Budget struct {
	MaxEntries int
	MaxTime    time.Duration
}

// DefaultBudget allows 200k directory entries and 3 seconds in total.
func DefaultBudget() Budget { return Budget{MaxEntries: 200_000, MaxTime: 3 * time.Second} }

// Folder is the size of one top-level folder under HOST_CACHE_DIR.
type Folder struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	Human string `json:"human"`
	// Partial is true when the budget ran out: Bytes is a lower bound.
	Partial bool `json:"partial,omitempty"`
}

// FolderSizes is the result of one sizing pass.
type FolderSizes struct {
	// Available is false when the folder is not visible to the daemon.
	Available bool     `json:"available"`
	Folders   []Folder `json:"folders"`
	Partial   bool     `json:"partial,omitempty"`
}

// sizeFolders sizes the top-level folders of fsys within the budget.
func sizeFolders(fsys fs.FS, b Budget, now func() time.Time) FolderSizes {
	tops, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return FolderSizes{Folders: []Folder{}}
	}
	deadline := now().Add(b.MaxTime)
	entries := 0
	res := FolderSizes{Available: true, Folders: []Folder{}}
	for _, top := range tops {
		if !top.IsDir() {
			continue
		}
		f := Folder{Name: top.Name()}
		_ = fs.WalkDir(fsys, top.Name(), func(_ string, d fs.DirEntry, err error) error {
			entries++
			if entries > b.MaxEntries || now().After(deadline) {
				f.Partial = true
				return fs.SkipAll
			}
			if err != nil || d.IsDir() {
				return nil
			}
			if info, ierr := d.Info(); ierr == nil {
				f.Bytes += info.Size()
			}
			return nil
		})
		f.Human = cache.FormatBytes(f.Bytes)
		res.Partial = res.Partial || f.Partial
		res.Folders = append(res.Folders, f)
		if f.Partial {
			break
		}
	}
	slices.SortFunc(res.Folders, func(a, b Folder) int { return strings.Compare(a.Name, b.Name) })
	return res
}

// Folders returns the folder sizes under dir, recomputed at most every five
// minutes. An empty dir means the cache folder is not configured.
func (m *Monitor) Folders(dir string) FolderSizes {
	if dir == "" {
		return FolderSizes{Folders: []Folder{}}
	}
	m.fmu.Lock()
	defer m.fmu.Unlock()
	if dir == m.sizedDir && !m.sizedAt.IsZero() && m.Now().Sub(m.sizedAt) < folderTTL {
		return m.sized
	}
	m.sized = sizeFolders(os.DirFS(dir), m.FolderBudget, m.Now)
	m.sizedDir, m.sizedAt = dir, m.Now()
	return m.sized
}
