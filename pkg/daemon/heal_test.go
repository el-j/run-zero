package daemon

import (
	"context"
	"github.com/el-j/run-zero/pkg/config"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/el-j/run-zero/pkg/builder"
)

func stubHeal(t *testing.T, interval time.Duration, fn func(context.Context) error) {
	t.Helper()
	oi, oh := healInterval, healMissing
	healInterval = interval
	healMissing = func(ctx context.Context, _ *builder.BuildManager, _ *builder.ImageInspector, _ string) error {
		return fn(ctx)
	}
	t.Cleanup(func() { healInterval, healMissing = oi, oh })
}

func TestHealLoop_ChecksPeriodicallyUntilCancelled(t *testing.T) {
	var n atomic.Int32
	stubHeal(t, time.Millisecond, func(context.Context) error { n.Add(1); return nil })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { healLoop(ctx, nil, nil, "both"); close(done) }()
	for deadline := time.Now().Add(2 * time.Second); n.Load() < 3 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	if n.Load() < 3 {
		t.Fatalf("only %d checks", n.Load())
	}
}

func TestHealLoop_EndsWhenTheBuildManagerShutsDown(t *testing.T) {
	stubHeal(t, time.Millisecond, func(context.Context) error { return builder.ErrShuttingDown })
	done := make(chan struct{})
	go func() { healLoop(context.Background(), nil, nil, "both"); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("loop kept running after shutdown")
	}
}

// The default check runs the build manager's missing-only pass (nothing is
// missing without OrbStack or Docker, so it ends quietly).
func TestHealMissing_UsesTheBuildManager(t *testing.T) {
	m := builder.NewBuildManager(nil, nil, nil, nil)
	if err := healMissing(context.Background(), m, builder.NewImageInspector(nil, nil), "both"); err != nil {
		t.Fatal(err)
	}
}

// IMAGE_AUTO_HEAL=false keeps the periodic check off; the startup check still runs.
func TestDaemonRun_AutoHealSwitch(t *testing.T) {
	for _, on := range []bool{true, false} {
		cfg, _ := config.LoadConfig(config.MapEnv{"DASHBOARD_PORT": "0", "DASHBOARD_HOST": "127.0.0.1", "IMAGE_AUTO_HEAL": strconv.FormatBool(on)})
		d := NewDaemon(cfg, "v1", "", "")
		d.driver = &mockDriver{}
		var heals, startups atomic.Int32
		stubHeal(t, time.Millisecond, func(context.Context) error { heals.Add(1); return nil })
		old := startupReconcile
		startupReconcile = func(context.Context, *builder.BuildManager, *builder.ImageInspector, string) { startups.Add(1) }
		t.Cleanup(func() { startupReconcile = old })
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- d.Run(ctx) }()
		for deadline := time.Now().Add(2 * time.Second); startups.Load() == 0 && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if (heals.Load() > 0) != on || startups.Load() != 1 {
			t.Errorf("auto heal %v: %d heals, %d startups", on, heals.Load(), startups.Load())
		}
	}
}
