package reaper

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"

	"github.com/el-j/run-zero/pkg/state"
)

// LoadHosted restores which runners ran on this host, saved in path by an earlier
// process, and keeps them there from now on.
func (r *Reaper) LoadHosted(path string) error {
	r.hostedFile = path
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var saved map[string]hostedRunner
	if err := json.Unmarshal(data, &saved); err != nil {
		return err
	}
	for name, h := range saved {
		r.hosted[name] = hostedRunner{Backend: h.Backend, seen: r.now()}
	}
	return nil
}

// NoteHosted records that runner runs on this host.
func (r *Reaper) NoteHosted(runner state.RunnerInfo) {
	old, known := r.hosted[runner.Name]
	r.hosted[runner.Name] = hostedRunner{Backend: runner.Backend, seen: r.now()}
	if !known || old.Backend != runner.Backend {
		r.saveHosted()
	}
}

// forgetHosted drops the runners that have been gone for hostedFor.
func (r *Reaper) forgetHosted() {
	n := len(r.hosted)
	for name, h := range r.hosted {
		if r.now().Sub(h.seen) > hostedFor {
			delete(r.hosted, name)
		}
	}
	if len(r.hosted) != n {
		r.saveHosted()
	}
}

// saveHosted writes the hosted runners to the state file, if one is set.
func (r *Reaper) saveHosted() {
	if r.hostedFile == "" {
		return
	}
	data, _ := json.Marshal(r.hosted) // plain strings: cannot fail
	if err := replaceFile(r.hostedFile, data); err != nil {
		r.vetoed("hosted", "[Reaper] ⚠️ Could not save which runners ran here; after a restart the runs of dead ones are not recovered: "+err.Error())
	}
}
