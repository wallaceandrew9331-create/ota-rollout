// Package rollout holds the rollout state machine and health-gate logic.
//
// Everything here is pure: Decide takes a snapshot of persisted state plus
// the current time and returns the single next action. The reconciler loads
// the snapshot from Postgres, calls Decide, and applies the action in one
// transaction guarded by a compare-and-swap on the rollout's revision. Because
// the decision depends only on what is in the database, a controller that
// restarts (or a new leader) resumes exactly where the old one stopped.
package rollout

import "time"

// State is the lifecycle state of a rollout.
type State string

const (
	StateRunning     State = "running"
	StatePaused      State = "paused"
	StateRollingBack State = "rolling_back"
	StateCompleted   State = "completed"
	StateRolledBack  State = "rolled_back"
)

// Terminal reports whether no further transitions are possible.
func (s State) Terminal() bool { return s == StateCompleted || s == StateRolledBack }

// Active reports whether the rollout still owns its devices' desired version.
func (s State) Active() bool { return !s.Terminal() }

// WaveState is the lifecycle state of one wave.
type WaveState string

const (
	WavePending   WaveState = "pending"
	WaveDeploying WaveState = "deploying"
	WaveSoaking   WaveState = "soaking"
	WavePassed    WaveState = "passed"
	WaveFailed    WaveState = "failed"
)

// Rollout is the persisted rollout row.
type Rollout struct {
	ID            int64
	TargetVersion string
	State         State
	Rev           int64 // bumped on every transition; used for compare-and-swap
	Gate          GateConfig
	Timing        Timing
	HaltReason    string
	CreatedAt     time.Time
	HaltedAt      *time.Time
	FinishedAt    *time.Time
}

// Timing controls how long each phase may take.
type Timing struct {
	Soak            time.Duration // health observation window per gated wave
	InstallTimeout  time.Duration // assigned device that hasn't installed by then counts as failed
	LostAfter       time.Duration // no check-in for this long = lost contact
	RollbackTimeout time.Duration // give up waiting for unreachable devices to roll back
	// DeployQuorum is the installed share of reached devices at which soak
	// starts without waiting for stragglers (devices that dropped off mid-
	// download and came back). Stragglers keep installing during the soak and
	// are part of the treatment cohort either way.
	DeployQuorum float64
}

// DefaultTiming suits the simulated fleet (2 s check-ins).
func DefaultTiming() Timing {
	return Timing{
		Soak:            45 * time.Second,
		InstallTimeout:  45 * time.Second,
		LostAfter:       15 * time.Second,
		RollbackTimeout: 2 * time.Minute,
		DeployQuorum:    0.97,
	}
}

// Wave is one stage of a rollout. Device membership is fixed when the rollout
// is created: devices are ranked by a hash of (rollout, device) and each wave
// owns a contiguous rank range, so re-running a wave start is idempotent.
type Wave struct {
	Idx           int
	Percent       float64 // cumulative share of the non-holdout fleet
	Holdout       bool    // final wave that releases the control cohort; not gated
	Devices       int
	State         WaveState
	StartedAt     *time.Time
	SoakStartedAt *time.Time
	FinishedAt    *time.Time
}

// Gated reports whether the wave must pass a health gate.
func (w Wave) Gated() bool { return !w.Holdout }

// DeployStats summarises install progress of the current wave.
type DeployStats struct {
	Assigned  int `json:"assigned"`  // devices in the wave
	Installed int `json:"installed"` // reported the target version
	Pending   int `json:"pending"`   // not installed, still in contact and within the install timeout
	// Failed: not installed and either past the install timeout or out of
	// contact. Offline devices must not stall a wave for the full timeout,
	// and a device that rebooted into the new build and never came back is
	// exactly what this should count.
	Failed int `json:"failed"`
	// Unreached: never checked in after being assigned, so never received
	// the instruction. Neither a failure of the build nor worth waiting for.
	Unreached int `json:"unreached"`
}

// RollbackStats summarises rollback progress.
type RollbackStats struct {
	Total       int `json:"total"`       // devices that were told to roll back
	Recovered   int `json:"recovered"`   // reported their previous version again
	Reachable   int `json:"reachable"`   // still pending but checking in, so worth waiting for
	Unreachable int `json:"unreachable"` // pending and not checking in
}

// Snapshot is everything Decide needs.
type Snapshot struct {
	Now      time.Time
	Rollout  Rollout
	Waves    []Wave
	Deploy   DeployStats   // current wave, valid when it is deploying
	Health   *HealthSample // treatment vs control, valid when soaking
	Rollback RollbackStats // valid when rolling back
}

// Current returns the first wave that has not passed, or nil when all have.
func (s Snapshot) Current() *Wave {
	for i := range s.Waves {
		if s.Waves[i].State != WavePassed {
			return &s.Waves[i]
		}
	}
	return nil
}

// ActionKind enumerates reconciler actions.
type ActionKind string

const (
	ActNone           ActionKind = "none"
	ActStartWave      ActionKind = "start_wave"
	ActBeginSoak      ActionKind = "begin_soak"
	ActPassWave       ActionKind = "pass_wave"
	ActComplete       ActionKind = "complete"
	ActHalt           ActionKind = "halt"
	ActFinishRollback ActionKind = "finish_rollback"
)

// Action is the next step for a rollout.
type Action struct {
	Kind    ActionKind
	Wave    int
	Reason  string
	Verdict *Verdict // gate result that justified a pass or halt
}
