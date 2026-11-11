package leader_test

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/leader"
	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/store/storetest"
)

// Two replicas contend for the advisory lock: exactly one leads at a time,
// and when the leader shuts down the follower takes over.
func TestPGLockFailover(t *testing.T) {
	dsn := storetest.DSN(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	key := time.Now().UnixNano() // unique per run; advisory locks are database-wide

	var leaders atomic.Int32
	var maxLeaders atomic.Int32
	var who atomic.Value
	run := func(ctx context.Context, name string) chan struct{} {
		done := make(chan struct{})
		el := &leader.PGLock{DSN: dsn, Key: key, Identity: name, Retry: 50 * time.Millisecond, Log: log}
		go func() {
			defer close(done)
			el.Run(ctx, func(ctx context.Context) {
				n := leaders.Add(1)
				if n > maxLeaders.Load() {
					maxLeaders.Store(n)
				}
				who.Store(name)
				<-ctx.Done()
				leaders.Add(-1)
			})
		}()
		return done
	}

	ctxA, stopA := context.WithCancel(context.Background())
	doneA := run(ctxA, "a")
	waitFor(t, func() bool { return leaders.Load() == 1 })
	ctxB, stopB := context.WithCancel(context.Background())
	defer stopB()
	doneB := run(ctxB, "b")

	time.Sleep(300 * time.Millisecond) // b keeps retrying and must not acquire
	if who.Load() != "a" || maxLeaders.Load() != 1 {
		t.Fatalf("leader %v, max concurrent %d", who.Load(), maxLeaders.Load())
	}

	start := time.Now()
	stopA()
	<-doneA
	waitFor(t, func() bool { return who.Load() == "b" && leaders.Load() == 1 })
	t.Logf("failover took %v", time.Since(start))
	if maxLeaders.Load() != 1 {
		t.Fatalf("two leaders at once")
	}
	stopB()
	<-doneB
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met")
}
