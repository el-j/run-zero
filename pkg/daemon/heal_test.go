package daemon

import (
	"context"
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
