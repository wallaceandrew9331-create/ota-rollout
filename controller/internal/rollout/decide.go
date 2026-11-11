package rollout

import "fmt"

// Decide returns the next action for a rollout. It is a pure function of the
// snapshot, which is what makes controller restarts and leader failover safe:
// whoever runs it next, against the same database state, makes the same call.
//
// Rules, in priority order:
//   - safety beats progress: a gate breach halts even a paused rollout;
//   - pausing stops forward progress only (no new waves, no soak→pass);
//   - each call returns at most one transition; the reconciler loops.
func Decide(s Snapshot) Action {
	r := s.Rollout
	switch r.State {
	case StateCompleted, StateRolledBack:
		return Action{Kind: ActNone}

	case StateRollingBack:
		rb := s.Rollback
		if rb.Reachable == 0 {
			return Action{Kind: ActFinishRollback, Reason: fmt.Sprintf(
				"%d/%d devices recovered, %d unreachable", rb.Recovered, rb.Total, rb.Unreachable)}
		}
		if r.HaltedAt != nil && s.Now.Sub(*r.HaltedAt) >= r.Timing.RollbackTimeout {
			return Action{Kind: ActFinishRollback, Reason: fmt.Sprintf(
				"rollback timeout: %d/%d devices recovered, %d still pending",
				rb.Recovered, rb.Total, rb.Reachable+rb.Unreachable)}
		}
		return Action{Kind: ActNone}
	}

	running := r.State == StateRunning
	w := s.Current()
	if w == nil {
		if running {
			return Action{Kind: ActComplete}
		}
		return Action{Kind: ActNone}
	}

	switch w.State {
	case WavePending:
		if running {
			return Action{Kind: ActStartWave, Wave: w.Idx}
		}

	case WaveDeploying:
		d := s.Deploy
		reached := d.Assigned - d.Unreached
		quorum := r.Timing.DeployQuorum
		if quorum <= 0 || quorum > 1 {
			quorum = 1
		}
		if d.Pending > 0 && float64(d.Installed) < quorum*float64(reached) {
			return Action{Kind: ActNone}
		}
		// Enough have installed; the rest failed, were never reached, or are
		// stragglers still installing.
		if w.Gated() && reached > 0 {
			failed := float64(d.Failed) / float64(reached)
			if failed > r.Gate.WithDefaults().InstallFailMax {
				return Action{Kind: ActHalt, Wave: w.Idx, Reason: fmt.Sprintf(
					"install failures %d/%d (%.1f%%) exceed %.0f%%",
					d.Failed, reached, 100*failed, 100*r.Gate.WithDefaults().InstallFailMax)}
			}
		}
		if running {
			return Action{Kind: ActBeginSoak, Wave: w.Idx}
		}

	case WaveSoaking:
		var verdict *Verdict
		if w.Gated() && s.Health != nil {
			v := Evaluate(*s.Health, r.Gate)
			verdict = &v
			if v.Breach {
				return Action{Kind: ActHalt, Wave: w.Idx, Reason: v.Reason, Verdict: verdict}
			}
		}
		soak := r.Timing.Soak
		if !w.Gated() {
			soak = 0 // the holdout release has nothing to compare against
		}
		if running && w.SoakStartedAt != nil && s.Now.Sub(*w.SoakStartedAt) >= soak {
			return Action{Kind: ActPassWave, Wave: w.Idx, Verdict: verdict}
		}

	case WaveFailed:
		// A failed wave means a halt is in flight; nothing to do until the
		// rollout state catches up (it is written in the same transaction).
	}
	return Action{Kind: ActNone}
}
