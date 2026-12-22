package api

import (
	"testing"

	"github.com/el-j/run-zero/pkg/config"
	"github.com/el-j/run-zero/pkg/driver"
)

func TestManualRunnerGetsActionsCacheURLOnlyWhenEnabled(t *testing.T) {
	const url = "http://cache.lan:49508"
	for _, enabled := range []bool{true, false} {
		cfg := &config.Config{ActionsCacheEnabled: enabled, ActionsCacheServerURL: url}
		got, present := buildManualSpec(cfg, RunnerActionPayload{}, "o/r", "amd64", "t").Env[driver.ActionsCacheEnv]
		if present != enabled || (enabled && got != url) {
			t.Errorf("enabled=%v: env = %q (present %v)", enabled, got, present)
		}
	}
}
