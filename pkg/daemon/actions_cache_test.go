package daemon

import (
	"testing"

	"github.com/el-j/run-zero/pkg/driver"
)

func TestSpawnedRunnerGetsActionsCacheURLOnlyWhenEnabled(t *testing.T) {
	const url = "http://cache.lan:49508"
	for _, enabled := range []bool{true, false} {
		cfg := routingCfg("zero")
		cfg.ActionsCacheEnabled, cfg.ActionsCacheServerURL = enabled, url
		r := newRoutingRig(t, cfg, hostedJob, 1000)
		r.cycle()
		if len(r.drv.spawned) != 1 {
			t.Fatalf("spawned %d runners, want 1", len(r.drv.spawned))
		}
		got, present := r.drv.spawned[0].Env[driver.ActionsCacheEnv]
		if present != enabled || (enabled && got != url) {
			t.Errorf("enabled=%v: env = %q (present %v)", enabled, got, present)
		}
	}
}
