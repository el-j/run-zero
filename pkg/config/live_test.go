package config

import "testing"

func TestSnapshotAndUpdate(t *testing.T) {
	if (*Config)(nil).Snapshot().MaxRunners != 0 {
		t.Error("nil configuration must read as zero")
	}
	c := &Config{MaxRunners: 1}
	before := c.Snapshot()
	c.Update(func(c *Config) { c.MaxRunners = 2 })
	if before.MaxRunners != 1 || c.Snapshot().MaxRunners != 2 {
		t.Errorf("before %d, after %d", before.MaxRunners, c.Snapshot().MaxRunners)
	}
}
