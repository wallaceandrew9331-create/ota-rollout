package reconciler_test

// End-to-end tests against real Postgres (set TEST_DATABASE_URL). A fake fleet
// checks in between reconcile passes, so these exercise the SQL, the
// compare-and-swap fencing and the state machine together.

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/reconciler"
	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/rollout"
	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/store"
	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/store/storetest"
)

const fleetSize = 200

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func fastTiming() rollout.Timing {
	return rollout.Timing{
		Soak:            1200 * time.Millisecond,
		InstallTimeout:  1500 * time.Millisecond,
		LostAfter:       time.Second,
		RollbackTimeout: 10 * time.Second,
	}
}

type env struct {
	dsn   string
	st    *store.Store
	fleet *storetest.Fleet
}

func setup(t *testing.T) *env {
	dsn := storetest.DSN(t)
	st := storetest.New(t, dsn)
	// 10% holdout (20 devices) → waves of 2, 16, 72, 90, then the holdout.
	st.Holdout = rollout.HoldoutPolicy{Fraction: 0.10, Min: 20}
	f := storetest.NewFleet(st, fleetSize, "1.0.0")
	f.Behavior["2.0.0"] = storetest.CrashLoop
	f.Behavior["3.0.0"] = storetest.Brick
	f.Checkin(t)
	return &env{dsn: dsn, st: st, fleet: f}
}

func (e *env) create(t *testing.T, target string) int64 {
	t.Helper()
	id, err := e.st.CreateRollout(context.Background(), store.CreateParams{
		TargetVersion: target, Waves: rollout.DefaultWaves, Timing: fastTiming(), Actor: "test"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return id
}

func newReconciler(st *store.Store, name string) *reconciler.Reconciler {
	return &reconciler.Reconciler{Store: st, Identity: name, Tick: 20 * time.Millisecond, Log: quiet}
}

// drive alternates reconcile passes and fleet check-ins until stop says so.
func (e *env) drive(t *testing.T, recs []*reconciler.Reconciler, id int64, stop func(rollout.Snapshot) bool) rollout.Snapshot {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		var wg sync.WaitGroup
		for _, r := range recs { // concurrently, to provoke races
			wg.Add(1)
			go func(r *reconciler.Reconciler) { defer wg.Done(); r.Once(ctx) }(r)
		}
		wg.Wait()
		e.fleet.Checkin(t)
		snap, err := e.st.Snapshot(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if stop(snap) {
			return snap
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("timed out driving rollout")
	return rollout.Snapshot{}
}

func terminal(s rollout.Snapshot) bool { return s.Rollout.State.Terminal() }

func eventCounts(t *testing.T, st *store.Store, id int64) map[string]int {
	t.Helper()
	es, err := st.Events(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, e := range es {
		out[e.Kind]++
	}
	return out
}

func TestGoodFirmwareCompletes(t *testing.T) {
	e := setup(t)
	id := e.create(t, "1.1.0")
	snap := e.drive(t, []*reconciler.Reconciler{newReconciler(e.st, "a")}, id, terminal)

	if snap.Rollout.State != rollout.StateCompleted {
		t.Fatalf("state %s (%s), want completed", snap.Rollout.State, snap.Rollout.HaltReason)
	}
	if v := e.fleet.Versions(); v["1.1.0"] != fleetSize {
		t.Fatalf("versions %v, want all %d on 1.1.0", v, fleetSize)
	}
	ev := eventCounts(t, e.st, id)
	if ev["wave_started"] != 5 || ev["wave_passed"] != 5 || ev["completed"] != 1 || ev["halted"] != 0 {
		t.Fatalf("events %v", ev)
	}
}

func TestCrashLoopFirmwareHaltsAndRollsBack(t *testing.T) {
	e := setup(t)
	id := e.create(t, "2.0.0")
	snap := e.drive(t, []*reconciler.Reconciler{newReconciler(e.st, "a")}, id, terminal)

	if snap.Rollout.State != rollout.StateRolledBack {
		t.Fatalf("state %s, want rolled_back", snap.Rollout.State)
	}
	if snap.Waves[0].State != rollout.WaveFailed {
		t.Fatalf("canary state %s, want failed", snap.Waves[0].State)
	}
	for _, w := range snap.Waves[1:] {
		if w.State != rollout.WavePending {
			t.Fatalf("wave %d reached %s after a failed canary", w.Idx, w.State)
		}
	}
	if v := e.fleet.Versions(); v["1.0.0"] != fleetSize {
		t.Fatalf("versions %v, want all back on 1.0.0", v)
	}
	if snap.Rollback.Total != 2 || snap.Rollback.Recovered != 2 {
		t.Fatalf("rollback %+v, want 2/2 recovered", snap.Rollback)
	}
}

func TestBrickingFirmwareHaltsOnInstallFailures(t *testing.T) {
	e := setup(t)
	id := e.create(t, "3.0.0")
	snap := e.drive(t, []*reconciler.Reconciler{newReconciler(e.st, "a")}, id, terminal)

	if snap.Rollout.State != rollout.StateRolledBack {
		t.Fatalf("state %s, want rolled_back", snap.Rollout.State)
	}
	if v := e.fleet.Versions(); v["dead"] != 2 || v["1.0.0"] != fleetSize-2 {
		t.Fatalf("versions %v: only the 2 canary devices should be lost", v)
	}
	if snap.Rollback.Unreachable != 2 {
		t.Fatalf("rollback %+v, want 2 unreachable", snap.Rollback)
	}

	// The rollback finished without them, but if they come back (say, the
	// bootloader fell back to the old slot) the recovery is still recorded.
	for _, d := range e.fleet.Devices {
		d.Dead = false
	}
	e.fleet.Checkin(t)
	snap, err := e.st.Snapshot(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Rollout.State != rollout.StateRolledBack || snap.Rollback.Recovered != 2 {
		t.Fatalf("late recovery not recorded: %s %+v", snap.Rollout.State, snap.Rollback)
	}
}

// Kill the controller mid-rollout (drop its reconciler and connection pool)
// and start a fresh one: it must pick up where the first left off without
// repeating any wave.
func TestRestartResumesMidRollout(t *testing.T) {
	e := setup(t)
	id := e.create(t, "1.1.0")
	first := newReconciler(e.st, "first")
	e.drive(t, []*reconciler.Reconciler{first}, id, func(s rollout.Snapshot) bool {
		return s.Waves[2].State == rollout.WaveDeploying || s.Waves[2].State == rollout.WaveSoaking
	})

	// New process: new pool, new reconciler, same database.
	st2 := storetest.New(t, e.dsn)
	st2.Holdout = e.st.Holdout
	snap := e.drive(t, []*reconciler.Reconciler{newReconciler(st2, "second")}, id, terminal)

	if snap.Rollout.State != rollout.StateCompleted {
		t.Fatalf("state %s, want completed", snap.Rollout.State)
	}
	if ev := eventCounts(t, e.st, id); ev["wave_started"] != 5 || ev["wave_passed"] != 5 {
		t.Fatalf("events %v: each wave must start and pass exactly once", ev)
	}
}

// Two controllers that both believe they are leader (the window a paused or
// partitioned leader can create) reconcile the same rollout concurrently. The
// revision compare-and-swap must let exactly one of them apply each transition.
func TestSplitBrainAppliesEachTransitionOnce(t *testing.T) {
	e := setup(t)
	id := e.create(t, "1.1.0")
	st2 := storetest.New(t, e.dsn)
	st2.Holdout = e.st.Holdout
	recs := []*reconciler.Reconciler{newReconciler(e.st, "a"), newReconciler(st2, "b")}
	snap := e.drive(t, recs, id, terminal)

	if snap.Rollout.State != rollout.StateCompleted {
		t.Fatalf("state %s, want completed", snap.Rollout.State)
	}
	ev := eventCounts(t, e.st, id)
	if ev["wave_started"] != 5 || ev["soak_started"] != 5 || ev["wave_passed"] != 5 || ev["completed"] != 1 {
		t.Fatalf("events %v: duplicate or missing transitions", ev)
	}
}

func TestPauseBlocksProgressButNotSafety(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id := e.create(t, "2.0.0")
	if err := e.st.Pause(ctx, id, "test"); err != nil {
		t.Fatal(err)
	}
	rec := newReconciler(e.st, "a")
	// Paused before the canary started: nothing happens.
	for i := 0; i < 10; i++ {
		rec.Once(ctx)
		e.fleet.Checkin(t)
	}
	snap, _ := e.st.Snapshot(ctx, id)
	if snap.Waves[0].State != rollout.WavePending {
		t.Fatalf("paused rollout started wave 0 (%s)", snap.Waves[0].State)
	}
	// Resume until the canary is soaking, then pause again.
	if err := e.st.Resume(ctx, id, "test"); err != nil {
		t.Fatal(err)
	}
	e.drive(t, []*reconciler.Reconciler{rec}, id, func(s rollout.Snapshot) bool {
		return s.Waves[0].State == rollout.WaveSoaking || s.Rollout.State != rollout.StateRunning
	})
	if err := e.st.Pause(ctx, id, "test"); err != nil && snapState(t, e.st, id) == rollout.StateRunning {
		t.Fatal(err)
	}
	// The crash-looping canary must still be halted while paused.
	snap = e.drive(t, []*reconciler.Reconciler{rec}, id, terminal)
	if snap.Rollout.State != rollout.StateRolledBack {
		t.Fatalf("state %s, want rolled_back", snap.Rollout.State)
	}
}

func TestAbortRollsBack(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id := e.create(t, "1.1.0")
	rec := newReconciler(e.st, "a")
	e.drive(t, []*reconciler.Reconciler{rec}, id, func(s rollout.Snapshot) bool {
		return s.Waves[1].State == rollout.WaveSoaking
	})
	if err := e.st.Abort(ctx, id, "test"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.Abort(ctx, id, "test"); err == nil {
		t.Fatal("second abort should be rejected")
	}
	snap := e.drive(t, []*reconciler.Reconciler{rec}, id, terminal)
	if snap.Rollout.State != rollout.StateRolledBack || snap.Rollout.HaltReason != "aborted by operator" {
		t.Fatalf("state %s reason %q", snap.Rollout.State, snap.Rollout.HaltReason)
	}
	if v := e.fleet.Versions(); v["1.0.0"] != fleetSize {
		t.Fatalf("versions %v, want all back on 1.0.0", v)
	}
}

func TestOnlyOneActiveRollout(t *testing.T) {
	e := setup(t)
	e.create(t, "1.1.0")
	_, err := e.st.CreateRollout(context.Background(), store.CreateParams{
		TargetVersion: "1.2.0", Waves: rollout.DefaultWaves, Timing: fastTiming()})
	if err != store.ErrActiveRollout {
		t.Fatalf("err = %v, want ErrActiveRollout", err)
	}
}

func TestSoakShorterThanLostWindowRejected(t *testing.T) {
	e := setup(t)
	tm := fastTiming()
	tm.Soak = tm.LostAfter / 2
	_, err := e.st.CreateRollout(context.Background(), store.CreateParams{
		TargetVersion: "1.1.0", Waves: rollout.DefaultWaves, Timing: tm})
	if err == nil {
		t.Fatal("want error for soak shorter than lost-contact window")
	}
}

func snapState(t *testing.T, st *store.Store, id int64) rollout.State {
	s, err := st.Snapshot(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return s.Rollout.State
}
