package rollout

import (
	"errors"
	"fmt"
	"math"
)

// DefaultWaves is the canary → full schedule, as cumulative percentages of the
// non-holdout fleet.
var DefaultWaves = []float64{1, 10, 50, 100}

// PlannedWave is a wave plus the device rank range it owns: ranks in
// (FromRank, ToRank]. Ranks are 1-based positions in the rollout's
// pseudo-random device order.
type PlannedWave struct {
	Wave
	FromRank int
	ToRank   int
}

// HoldoutPolicy sizes the control cohort.
type HoldoutPolicy struct {
	Fraction float64 // share of the fleet held back as control
	Min      int     // floor so canary comparisons have power
}

// DefaultHoldout holds back 5% of the fleet, at least 100 devices.
var DefaultHoldout = HoldoutPolicy{Fraction: 0.05, Min: 100}

// HoldoutSize returns how many devices to hold back from a fleet of n. The
// holdout never exceeds half the fleet, so tiny fleets still roll out.
func (p HoldoutPolicy) HoldoutSize(n int) int {
	h := int(math.Ceil(float64(n) * p.Fraction))
	if h < p.Min {
		h = p.Min
	}
	if h > n/2 {
		h = n / 2
	}
	return h
}

// ValidateWaves checks a schedule: strictly increasing, within (0,100], ending at 100.
func ValidateWaves(percents []float64) error {
	if len(percents) == 0 {
		return errors.New("at least one wave is required")
	}
	prev := 0.0
	for i, p := range percents {
		if p <= prev || p > 100 {
			return fmt.Errorf("wave %d: %.4g%% must be greater than %.4g%% and at most 100%%", i, p, prev)
		}
		prev = p
	}
	if prev != 100 {
		return errors.New("the last wave must be 100%")
	}
	return nil
}

// Plan splits a fleet of n devices into waves plus a final holdout release.
// Every wave gets at least one device; waves that would be empty on a small
// fleet are merged into the next one.
func Plan(n int, percents []float64, hp HoldoutPolicy) ([]PlannedWave, error) {
	if err := ValidateWaves(percents); err != nil {
		return nil, err
	}
	if n < 2 {
		return nil, fmt.Errorf("fleet of %d devices is too small to roll out with a control cohort", n)
	}
	h := hp.HoldoutSize(n)
	m := n - h
	var out []PlannedWave
	from := 0
	for _, p := range percents {
		to := int(math.Ceil(p * float64(m) / 100))
		if to > m {
			to = m
		}
		if to <= from {
			continue
		}
		out = append(out, PlannedWave{
			Wave:     Wave{Idx: len(out), Percent: p, Devices: to - from, State: WavePending},
			FromRank: from, ToRank: to,
		})
		from = to
	}
	if h > 0 {
		out = append(out, PlannedWave{
			Wave:     Wave{Idx: len(out), Percent: 100, Holdout: true, Devices: h, State: WavePending},
			FromRank: m, ToRank: n,
		})
	}
	return out, nil
}
