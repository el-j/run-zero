package reaper

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// recovery tracks one run that lost a runner: cancel it, then re-run its failed
// jobs. The exported fields survive a restart.
type recovery struct {
	Repo      string          `json:"repo"`
	Attempt   int             `json:"attempt"`   // run attempt that lost its runner
	Cancelled bool            `json:"cancelled"` // run-zero cancelled the run, or was about to
	Runners   map[string]bool `json:"runners"`   // dead runners

	since      time.Time
	lastCancel time.Time
	lastRerun  time.Time // last failed attempt to re-run it
	// unconfirmed: loaded from disk, so the cancel may never have been sent.
	unconfirmed bool
}

// cancelling reports whether the run was cancelled for losing runner name.
func (rec *recovery) cancelling(name string) bool {
	return rec != nil && rec.Cancelled && !rec.unconfirmed && rec.Runners[name]
}

// LoadRecoveries restores the pending recoveries saved in path by an earlier
// process and keeps them there from now on.
func (r *Reaper) LoadRecoveries(path string) error {
	r.recoveryFile = path
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var saved map[int64]*recovery
	if err := json.Unmarshal(data, &saved); err != nil {
		return err
	}
	for id, rec := range saved {
		if rec == nil {
			continue
		}
		if rec.Runners == nil {
			rec.Runners = make(map[string]bool)
		}
		rec.since, rec.unconfirmed = r.now(), rec.Cancelled
		r.recoveries[id] = rec
	}
	return nil
}

// saveRecoveries writes the pending recoveries to the state file, if one is set.
func (r *Reaper) saveRecoveries() {
	if r.recoveryFile == "" {
		return
	}
	// recovery contains only JSON-safe fields, so marshaling cannot fail.
	data, _ := json.MarshalIndent(r.recoveries, "", "  ")
	if err := replaceFile(r.recoveryFile, data); err != nil {
		r.logf("[Reaper] ⚠️ Could not save the pending re-runs; a restart would forget them: %v", err)
	}
}

// replaceFile writes data to path in one step, creating its directory.
func replaceFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// dropRecovery forgets a recovery that is done.
func (r *Reaper) dropRecovery(id int64) {
	delete(r.recoveries, id)
	r.saveRecoveries()
}

// runnerIsBack forgets that a run lost runner name, which is alive after all.
// Once the run was cancelled it has to be re-run regardless.
func (r *Reaper) runnerIsBack(runID int64, name string) {
	rec := r.recoveries[runID]
	if rec == nil || rec.Cancelled || !rec.Runners[name] {
		return
	}
	delete(rec.Runners, name)
	if len(rec.Runners) == 0 {
		delete(r.recoveries, runID)
	}
	r.saveRecoveries()
}
