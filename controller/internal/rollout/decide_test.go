package rollout

import (
	"reflect"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

func at(d time.Duration) *time.Time { x := t0.Add(d); return &x }

// fourWaves is a 1/10/50/100 schedule plus holdout with waves[0..n) passed.
func fourWaves(passed int) []Wave {
	ws := []Wave{
		{Idx: 0, Percent: 1, Devices: 29},
		{Idx: 1, Percent: 10, Devices: 256},
		{Idx: 2, Percent: 50, Devices: 1140},
		{Idx: 3, Percent: 100, Devices: 1425},
		{Idx: 4, Percent: 100, Holdout: true, Devices: 150},
	}
	for i := range ws {
		ws[i].State = WavePending
		if i < passed {
			ws[i].State = WavePassed
		}
	}
	return ws
}

func baseRollout(state State) Rollout {
	return Rollout{ID: 1, TargetVersion: "1.1.0", State: state, Gate: DefaultGate(), Timing: DefaultTiming()}
}

var healthy = &HealthSample{
	Treatment: CohortStats{Devices: 29, Lost: 0, Errors: 60, Ops: 4350},
	Control:   control,
}

var crashLooping = &HealthSample{
	Treatment: CohortStats{Devices: 29, CrashLooping: 7, Errors: 60, Ops: 4000},
	Control:   control,
}

func withWave(ws []Wave, idx int, mut func(*Wave)) []Wave {
	mut(&ws[idx])
	return ws
}

func TestDecide(t *testing.T) {
	soaking := func(started time.Duration) func(*Wave) {
		return func(w *Wave) { w.State = WaveSoaking; w.StartedAt = at(0); w.SoakStartedAt = at(started) }
	}
	deploying := func(w *Wave) { w.State = WaveDeploying; w.StartedAt = at(0) }

	tests := []struct {
		name string
		snap Snapshot
		want Action
	}{
		{
			name: "running rollout starts the canary",
			snap: Snapshot{Now: t0, Rollout: baseRollout(StateRunning), Waves: fourWaves(0)},
			want: Action{Kind: ActStartWave, Wave: 0},
		},
		{
			name: "paused rollout does not start a wave",
			snap: Snapshot{Now: t0, Rollout: baseRollout(StatePaused), Waves: fourWaves(0)},
			want: Action{Kind: ActNone},
		},
		{
			name: "deploy waits for pending installs",
			snap: Snapshot{Now: t0, Rollout: baseRollout(StateRunning), Waves: withWave(fourWaves(0), 0, deploying),
				Deploy: DeployStats{Assigned: 29, Installed: 20, Pending: 9}},
			want: Action{Kind: ActNone},
		},
		{
			name: "quorum installed starts soak without waiting for stragglers",
			snap: Snapshot{Now: t0, Rollout: baseRollout(StateRunning), Waves: withWave(fourWaves(1), 1, deploying),
				Deploy: DeployStats{Assigned: 256, Installed: 249, Pending: 6, Unreached: 1}},
			want: Action{Kind: ActBeginSoak, Wave: 1},
		},
		{
			name: "below quorum keeps waiting",
			snap: Snapshot{Now: t0, Rollout: baseRollout(StateRunning), Waves: withWave(fourWaves(1), 1, deploying),
				Deploy: DeployStats{Assigned: 256, Installed: 240, Pending: 15, Unreached: 1}},
			want: Action{Kind: ActNone},
		},
		{
			name: "deploy done starts soak",
			snap: Snapshot{Now: t0, Rollout: baseRollout(StateRunning), Waves: withWave(fourWaves(0), 0, deploying),
				Deploy: DeployStats{Assigned: 29, Installed: 28, Failed: 1}},
			want: Action{Kind: ActBeginSoak, Wave: 0},
		},
		{
			name: "install failures halt",
			snap: Snapshot{Now: t0, Rollout: baseRollout(StateRunning), Waves: withWave(fourWaves(0), 0, deploying),
				Deploy: DeployStats{Assigned: 29, Installed: 24, Failed: 5}},
			want: Action{Kind: ActHalt, Wave: 0, Reason: "install failures 5/29 (17.2%) exceed 10%"},
		},
		{
			name: "devices that never received the update are not failures",
			snap: Snapshot{Now: t0, Rollout: baseRollout(StateRunning), Waves: withWave(fourWaves(0), 0, deploying),
				Deploy: DeployStats{Assigned: 29, Installed: 25, Failed: 1, Unreached: 3}},
			want: Action{Kind: ActBeginSoak, Wave: 0},
		},
		{
			name: "install failures halt even when paused",
			snap: Snapshot{Now: t0, Rollout: baseRollout(StatePaused), Waves: withWave(fourWaves(0), 0, deploying),
				Deploy: DeployStats{Assigned: 29, Installed: 24, Failed: 5}},
			want: Action{Kind: ActHalt, Wave: 0, Reason: "install failures 5/29 (17.2%) exceed 10%"},
		},
		{
			name: "paused rollout does not begin soak",
			snap: Snapshot{Now: t0, Rollout: baseRollout(StatePaused), Waves: withWave(fourWaves(0), 0, deploying),
				Deploy: DeployStats{Assigned: 29, Installed: 29}},
			want: Action{Kind: ActNone},
		},
		{
			name: "healthy wave keeps soaking",
			snap: Snapshot{Now: t0.Add(30 * time.Second), Rollout: baseRollout(StateRunning),
				Waves: withWave(fourWaves(0), 0, soaking(0)), Health: healthy},
			want: Action{Kind: ActNone},
		},
		{
			name: "healthy wave passes after soak",
			snap: Snapshot{Now: t0.Add(45 * time.Second), Rollout: baseRollout(StateRunning),
				Waves: withWave(fourWaves(0), 0, soaking(0)), Health: healthy},
			want: Action{Kind: ActPassWave, Wave: 0, Verdict: verdictOf(healthy)},
		},
		{
			name: "paused wave does not pass",
			snap: Snapshot{Now: t0.Add(time.Hour), Rollout: baseRollout(StatePaused),
				Waves: withWave(fourWaves(0), 0, soaking(0)), Health: healthy},
			want: Action{Kind: ActNone},
		},
		{
			name: "holdout release passes without a gate",
			snap: Snapshot{Now: t0, Rollout: baseRollout(StateRunning),
				Waves: withWave(fourWaves(4), 4, soaking(0)), Health: crashLooping},
			want: Action{Kind: ActPassWave, Wave: 4},
		},
		{
			name: "all waves passed completes",
			snap: Snapshot{Now: t0, Rollout: baseRollout(StateRunning), Waves: fourWaves(5)},
			want: Action{Kind: ActComplete},
		},
		{
			name: "rollback waits for reachable devices",
			snap: Snapshot{Now: t0.Add(10 * time.Second), Rollout: rollingBack(),
				Rollback: RollbackStats{Total: 29, Recovered: 20, Reachable: 6, Unreachable: 3}},
			want: Action{Kind: ActNone},
		},
		{
			name: "rollback finishes when only unreachable remain",
			snap: Snapshot{Now: t0.Add(10 * time.Second), Rollout: rollingBack(),
				Rollback: RollbackStats{Total: 29, Recovered: 25, Unreachable: 4}},
			want: Action{Kind: ActFinishRollback, Reason: "25/29 devices recovered, 4 unreachable"},
		},
		{
			name: "rollback gives up after timeout",
			snap: Snapshot{Now: t0.Add(3 * time.Minute), Rollout: rollingBack(),
				Rollback: RollbackStats{Total: 29, Recovered: 25, Reachable: 2, Unreachable: 2}},
			want: Action{Kind: ActFinishRollback, Reason: "rollback timeout: 25/29 devices recovered, 4 still pending"},
		},
		{
			name: "terminal rollout is inert",
			snap: Snapshot{Now: t0, Rollout: baseRollout(StateCompleted), Waves: fourWaves(5)},
			want: Action{Kind: ActNone},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Decide(tt.snap)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Decide = %+v\nwant     %+v", got, tt.want)
			}
		})
	}
}

// Bad firmware must halt at whatever point it is detected — including while
// paused, because pausing stops progress, not safety.
func TestDecideBadFirmwareHalts(t *testing.T) {
	for _, state := range []State{StateRunning, StatePaused} {
		for _, elapsed := range []time.Duration{time.Second, 44 * time.Second, time.Hour} {
			r := baseRollout(state)
			ws := fourWaves(1)
			ws[1].State, ws[1].SoakStartedAt = WaveSoaking, at(0)
			got := Decide(Snapshot{Now: t0.Add(elapsed), Rollout: r, Waves: ws, Health: crashLooping})
			if got.Kind != ActHalt || got.Wave != 1 || got.Verdict == nil || !got.Verdict.Breach {
				t.Fatalf("%s after %v: got %+v, want halt of wave 1", state, elapsed, got)
			}
		}
	}
}

// A controller that restarts reads the persisted state and continues from it:
// mid-soak it neither restarts the rollout nor re-runs earlier waves, and the
// soak clock is the persisted one, not "time since process start".
func TestDecideResumesAfterRestart(t *testing.T) {
	ws := fourWaves(2)
	ws[2].State, ws[2].StartedAt, ws[2].SoakStartedAt = WaveSoaking, at(0), at(10*time.Second)
	snap := Snapshot{Rollout: baseRollout(StateRunning), Waves: ws, Health: healthy}

	snap.Now = t0.Add(40 * time.Second) // 30s into a 45s soak
	if got := Decide(snap); got.Kind != ActNone {
		t.Fatalf("mid-soak after restart: got %+v, want none", got)
	}
	snap.Now = t0.Add(55 * time.Second)
	if got := Decide(snap); got.Kind != ActPassWave || got.Wave != 2 {
		t.Fatalf("soak elapsed after restart: got %+v, want pass wave 2", got)
	}

	// Crash between "start wave" committing and devices installing: the new
	// leader keeps waiting on the same wave rather than starting another.
	ws = fourWaves(1)
	ws[1].State, ws[1].StartedAt = WaveDeploying, at(0)
	got := Decide(Snapshot{Now: t0.Add(5 * time.Second), Rollout: baseRollout(StateRunning), Waves: ws,
		Deploy: DeployStats{Assigned: 256, Installed: 3, Pending: 253}})
	if got.Kind != ActNone {
		t.Fatalf("deploying after restart: got %+v, want none", got)
	}
}

// world is a minimal in-memory model of the reconciler + fleet: it applies
// Decide's actions to a snapshot so whole rollouts can be driven end to end.
type world struct {
	snap   Snapshot
	health *HealthSample // what the fleet reports while soaking
	log    []Action
}

func (w *world) step() Action {
	a := Decide(w.snap)
	s := &w.snap
	switch a.Kind {
	case ActStartWave:
		s.Waves[a.Wave].State = WaveDeploying
		s.Deploy = DeployStats{Assigned: s.Waves[a.Wave].Devices, Installed: s.Waves[a.Wave].Devices}
	case ActBeginSoak:
		s.Waves[a.Wave].State = WaveSoaking
		now := s.Now
		s.Waves[a.Wave].SoakStartedAt = &now
		s.Health = w.health
	case ActPassWave:
		s.Waves[a.Wave].State = WavePassed
	case ActComplete:
		s.Rollout.State = StateCompleted
	case ActHalt:
		s.Waves[a.Wave].State = WaveFailed
		now := s.Now
		s.Rollout.State, s.Rollout.HaltedAt = StateRollingBack, &now
		s.Rollback = RollbackStats{Total: 29, Recovered: 29}
	case ActFinishRollback:
		s.Rollout.State = StateRolledBack
	}
	s.Rollout.Rev++
	s.Now = s.Now.Add(5 * time.Second)
	if a.Kind != ActNone {
		w.log = append(w.log, Action{Kind: a.Kind, Wave: a.Wave})
	}
	return a
}

func (w *world) run(max int) {
	for i := 0; i < max && !w.snap.Rollout.State.Terminal(); i++ {
		w.step()
	}
}

func clone(s Snapshot) Snapshot {
	s.Waves = append([]Wave(nil), s.Waves...)
	return s
}

func TestDriveGoodFirmwareCompletes(t *testing.T) {
	w := &world{snap: Snapshot{Now: t0, Rollout: baseRollout(StateRunning), Waves: fourWaves(0)}, health: healthy}
	w.run(200)
	if w.snap.Rollout.State != StateCompleted {
		t.Fatalf("state = %s, want completed; log %v", w.snap.Rollout.State, w.log)
	}
	want := []Action{}
	for i := 0; i < 5; i++ {
		want = append(want, Action{Kind: ActStartWave, Wave: i}, Action{Kind: ActBeginSoak, Wave: i}, Action{Kind: ActPassWave, Wave: i})
	}
	want = append(want, Action{Kind: ActComplete})
	if !reflect.DeepEqual(w.log, want) {
		t.Fatalf("log = %v\nwant  %v", w.log, want)
	}
}

func TestDriveBadFirmwareHaltsAtCanary(t *testing.T) {
	w := &world{snap: Snapshot{Now: t0, Rollout: baseRollout(StateRunning), Waves: fourWaves(0)}, health: crashLooping}
	w.run(200)
	want := []Action{
		{Kind: ActStartWave, Wave: 0}, {Kind: ActBeginSoak, Wave: 0}, {Kind: ActHalt, Wave: 0}, {Kind: ActFinishRollback},
	}
	if w.snap.Rollout.State != StateRolledBack || !reflect.DeepEqual(w.log, want) {
		t.Fatalf("state %s, log %v; want rolled_back with %v", w.snap.Rollout.State, w.log, want)
	}
	for _, wv := range w.snap.Waves[1:] {
		if wv.State != WavePending {
			t.Fatalf("wave %d reached %s after the canary failed", wv.Idx, wv.State)
		}
	}
}

// Kill the "controller" at every possible step and resume from the persisted
// snapshot: the resulting action sequence must equal an uninterrupted run.
func TestDriveRestartAtEveryStepIsEquivalent(t *testing.T) {
	ref := &world{snap: Snapshot{Now: t0, Rollout: baseRollout(StateRunning), Waves: fourWaves(0)}, health: healthy}
	ref.run(200)

	for crashAt := 1; crashAt < 40; crashAt++ {
		a := &world{snap: Snapshot{Now: t0, Rollout: baseRollout(StateRunning), Waves: fourWaves(0)}, health: healthy}
		for i := 0; i < crashAt && !a.snap.Rollout.State.Terminal(); i++ {
			a.step()
		}
		// New process: only the persisted snapshot survives.
		b := &world{snap: clone(a.snap), health: healthy, log: append([]Action(nil), a.log...)}
		b.run(200)
		if !reflect.DeepEqual(b.log, ref.log) {
			t.Fatalf("crash at step %d: log %v\nwant %v", crashAt, b.log, ref.log)
		}
	}
}

func rollingBack() Rollout {
	r := baseRollout(StateRollingBack)
	r.HaltedAt = at(0)
	return r
}

func verdictOf(h *HealthSample) *Verdict {
	v := Evaluate(*h, DefaultGate())
	return &v
}
