package builder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var errOrb = errors.New("exit status 1")

// fakeOrb is an OrbStack host in memory. fail makes commands with a prefix fail.
type fakeOrb struct {
	mu    sync.Mutex
	vms   []vmInfo
	calls []string
	fail  map[string]string
	hook  func(ctx context.Context, line string) error // runs unlocked before each command
	next  int
}

func (o *fakeOrb) LookPath(file string) (string, error) { return file, nil }

func (o *fakeOrb) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	if o.hook != nil {
		if err := o.hook(ctx, line); err != nil {
			return nil, err
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls = append(o.calls, line)
	for prefix, out := range o.fail {
		if strings.HasPrefix(line, prefix) {
			return []byte(out), errOrb
		}
	}
	if name != "orbctl" {
		return nil, nil
	}
	last := args[len(args)-1]
	find := func(ref string) int {
		return slices.IndexFunc(o.vms, func(v vmInfo) bool { return v.ID == ref || v.Name == ref })
	}
	switch args[0] {
	case "list":
		return json.Marshal(o.vms)
	case "create":
		o.add(last, "running")
	case "delete":
		if i := find(last); i >= 0 {
			o.vms = slices.Delete(o.vms, i, i+1)
			return nil, nil
		}
		return []byte("no such machine"), errOrb
	case "stop":
		if i := find(last); i >= 0 {
			o.vms[i].State = "stopped"
		}
	case "rename":
		if find(last) >= 0 {
			return []byte("name taken"), errOrb
		}
		o.vms[find(args[1])].Name = last
	}
	return nil, nil
}

func (o *fakeOrb) add(name, state string) {
	o.next++
	o.vms = append(o.vms, vmInfo{ID: fmt.Sprintf("id%d", o.next), Name: name, State: state})
}

func (o *fakeOrb) names() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var names []string
	for _, v := range o.vms {
		names = append(names, v.Name)
	}
	return strings.Join(names, ",")
}

func (o *fakeOrb) called(prefix string) (n int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, c := range o.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func setVar[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

const (
	armBase    = "runzero-vm-base-arm64"
	armStaging = armBase + "-building"
)

func orbRig(t *testing.T, vms ...string) (*GoldenBuilder, *fakeOrb) {
	t.Helper()
	t.Setenv("RUNZERO_LOCK_DIR", t.TempDir())
	o := &fakeOrb{fail: map[string]string{}}
	for _, name := range vms {
		o.add(name, "stopped")
	}
	return NewGoldenBuilder(Config{StateDir: t.TempDir()}, o), o
}

func (o *fakeOrb) id(name string) string {
	return o.vms[slices.IndexFunc(o.vms, func(v vmInfo) bool { return v.Name == name })].ID
}

var bg = context.Background()

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}
