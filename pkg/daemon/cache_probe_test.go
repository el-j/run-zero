package daemon

import (
	"context"
	"testing"
)

type fakeCacheProbe struct {
	down      []string
	noted     map[string][]string
	asked     int
	refreshed int
}

func (f *fakeCacheProbe) Refresh()                      { f.refreshed++ }
func (f *fakeCacheProbe) Down(context.Context) []string { f.asked++; return f.down }
func (f *fakeCacheProbe) NoteSpawn(runner string, down []string) {
	if f.noted == nil {
		f.noted = map[string][]string{}
	}
	f.noted[runner] = down
}

func TestSpawnRecordsProxiesThatWereDown(t *testing.T) {
	cases := []struct {
		name    string
		proxies bool
		down    []string
		want    bool
	}{
		{"proxy down", true, []string{"go", "npm"}, true},
		{"all up", true, nil, false},
		{"proxies disabled", false, []string{"go"}, false},
	}
	for _, c := range cases {
		cfg := routingCfg("zero")
		cfg.ProxiesEnabled = c.proxies
		r := newRoutingRig(t, cfg, hostedJob, 1000)
		probe := &fakeCacheProbe{down: c.down}
		r.SetCacheProbe(probe)
		r.cycle()
		if len(r.drv.spawned) != 1 {
			t.Fatalf("%s: spawned %d runners", c.name, len(r.drv.spawned))
		}
		if (len(probe.noted) == 1) != c.want {
			t.Errorf("%s: noted = %v", c.name, probe.noted)
		}
		if c.want && !hasLog(r.st, "go, npm proxy was unreachable") {
			t.Errorf("%s: no warning logged", c.name)
		}
		if probe.refreshed == 0 {
			t.Errorf("%s: the scale cycle did not refresh the proxy reading", c.name)
		}
		if !c.proxies && probe.asked != 0 {
			t.Errorf("%s: probed although proxies are disabled", c.name)
		}
	}
}
