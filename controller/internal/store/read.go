package store

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/rollout"
)

// Read-side queries for the API and dashboard. These never take locks.

// RolloutSummary is a row in the rollout list.
type RolloutSummary struct {
	ID            int64      `json:"id"`
	TargetVersion string     `json:"target_version"`
	State         string     `json:"state"`
	HaltReason    string     `json:"halt_reason,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
	Devices       int        `json:"devices"`
}

// ListRollouts returns the newest rollouts first.
func (s *Store) ListRollouts(ctx context.Context, limit int) ([]RolloutSummary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, r.target_version, r.state, r.halt_reason, r.created_at, r.finished_at,
		       coalesce((SELECT sum(devices) FROM waves w WHERE w.rollout_id = r.id), 0)::int
		FROM rollouts r ORDER BY r.id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (RolloutSummary, error) {
		var r RolloutSummary
		err := row.Scan(&r.ID, &r.TargetVersion, &r.State, &r.HaltReason, &r.CreatedAt, &r.FinishedAt, &r.Devices)
		return r, err
	})
}

// WaveCounts is how many of a wave's devices are in each assignment state.
type WaveCounts struct {
	Pending     int `json:"pending"`
	Assigned    int `json:"assigned"`
	Installed   int `json:"installed"`
	RollingBack int `json:"rolling_back"`
	RolledBack  int `json:"rolled_back"`
}

// WaveView is a wave as the dashboard sees it.
type WaveView struct {
	Idx           int              `json:"idx"`
	Percent       float64          `json:"percent"`
	Holdout       bool             `json:"holdout"`
	Devices       int              `json:"devices"`
	State         string           `json:"state"`
	StartedAt     *time.Time       `json:"started_at,omitempty"`
	SoakStartedAt *time.Time       `json:"soak_started_at,omitempty"`
	FinishedAt    *time.Time       `json:"finished_at,omitempty"`
	Verdict       *rollout.Verdict `json:"verdict,omitempty"`
	Counts        WaveCounts       `json:"counts"`
}

// RolloutDetail is the full live view of one rollout.
type RolloutDetail struct {
	RolloutSummary
	Rev         int64                  `json:"rev"`
	HaltedAt    *time.Time             `json:"halted_at,omitempty"`
	Gate        rollout.GateConfig     `json:"gate"`
	Timing      timingJSON             `json:"timing"`
	Now         time.Time              `json:"now"`
	Waves       []WaveView             `json:"waves"`
	CurrentWave *int                   `json:"current_wave,omitempty"`
	Deploy      *rollout.DeployStats   `json:"deploy,omitempty"`
	Health      *rollout.HealthSample  `json:"health,omitempty"`
	LiveVerdict *rollout.Verdict       `json:"live_verdict,omitempty"`
	Rollback    *rollout.RollbackStats `json:"rollback,omitempty"`
	NextAction  rollout.ActionKind     `json:"next_action"`
	// Grid has one character per device in rank order: '.' pending, 'h'
	// holdout, 'a' assigned, 'i' installed, 'c' crash-looping, 'x' lost
	// contact, 'r' rolling back, 'b' rolled back.
	Grid string `json:"grid"`
}

// Detail assembles the live view of a rollout.
func (s *Store) Detail(ctx context.Context, id int64) (*RolloutDetail, error) {
	snap, err := s.Snapshot(ctx, id)
	if err != nil {
		return nil, err
	}
	r := snap.Rollout
	d := &RolloutDetail{
		RolloutSummary: RolloutSummary{ID: r.ID, TargetVersion: r.TargetVersion, State: string(r.State),
			HaltReason: r.HaltReason, CreatedAt: r.CreatedAt, FinishedAt: r.FinishedAt},
		Rev: r.Rev, HaltedAt: r.HaltedAt, Gate: r.Gate, Timing: encodeTiming(r.Timing), Now: snap.Now,
		NextAction: rollout.Decide(snap).Kind,
	}
	if cur := snap.Current(); cur != nil && r.State.Active() {
		idx := cur.Idx
		d.CurrentWave = &idx
		switch cur.State {
		case rollout.WaveDeploying:
			d.Deploy = &snap.Deploy
		case rollout.WaveSoaking:
			if snap.Health != nil {
				d.Health = snap.Health
				v := rollout.Evaluate(*snap.Health, r.Gate)
				d.LiveVerdict = &v
			}
		}
	}
	if r.State == rollout.StateRollingBack || r.State == rollout.StateRolledBack {
		rb := snap.Rollback
		d.Rollback = &rb
	}

	rows, err := s.pool.Query(ctx, `
		SELECT w.idx, w.percent, w.holdout, w.devices, w.state, w.started_at, w.soak_started_at, w.finished_at, w.verdict,
		       count(*) FILTER (WHERE a.state = 'pending'),
		       count(*) FILTER (WHERE a.state = 'assigned'),
		       count(*) FILTER (WHERE a.state = 'installed'),
		       count(*) FILTER (WHERE a.state = 'rolling_back'),
		       count(*) FILTER (WHERE a.state = 'rolled_back')
		FROM waves w LEFT JOIN assignments a ON a.rollout_id = w.rollout_id AND a.wave_idx = w.idx
		WHERE w.rollout_id = $1
		GROUP BY w.idx, w.percent, w.holdout, w.devices, w.state, w.started_at, w.soak_started_at, w.finished_at, w.verdict
		ORDER BY w.idx`, id)
	if err != nil {
		return nil, err
	}
	d.Waves, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (WaveView, error) {
		var w WaveView
		var verdict []byte
		c := &w.Counts
		if err := row.Scan(&w.Idx, &w.Percent, &w.Holdout, &w.Devices, &w.State, &w.StartedAt, &w.SoakStartedAt,
			&w.FinishedAt, &verdict, &c.Pending, &c.Assigned, &c.Installed, &c.RollingBack, &c.RolledBack); err != nil {
			return w, err
		}
		if len(verdict) > 0 && string(verdict) != "null" {
			w.Verdict = &rollout.Verdict{}
			if err := json.Unmarshal(verdict, w.Verdict); err != nil {
				return w, err
			}
		}
		return w, nil
	})
	if err != nil {
		return nil, err
	}
	for _, w := range d.Waves {
		d.Devices += w.Devices
	}

	d.Grid, err = s.grid(ctx, r)
	return d, err
}

func (s *Store) grid(ctx context.Context, r rollout.Rollout) (string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT CASE
		         WHEN a.state = 'rolled_back' THEN 'b'
		         WHEN d.last_seen < clock_timestamp() - make_interval(secs => $2) THEN 'x'
		         WHEN a.state = 'rolling_back' THEN 'r'
		         WHEN a.soak_crashes IS NOT NULL AND d.crashes - a.soak_crashes >= $3 THEN 'c'
		         WHEN a.state = 'installed' THEN 'i'
		         WHEN a.state = 'assigned' THEN 'a'
		         WHEN w.holdout THEN 'h'
		         ELSE '.'
		       END
		FROM assignments a
		JOIN devices d ON d.id = a.device_id
		JOIN waves w ON w.rollout_id = a.rollout_id AND w.idx = a.wave_idx
		WHERE a.rollout_id = $1 ORDER BY a.rank`,
		r.ID, r.Timing.LostAfter.Seconds(), r.Gate.WithDefaults().CrashLoopReboots)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return "", err
		}
		b.WriteString(c)
	}
	return b.String(), rows.Err()
}

// Event is an entry in a rollout's log.
type Event struct {
	ID      int64           `json:"id"`
	Wave    *int            `json:"wave,omitempty"`
	At      time.Time       `json:"at"`
	Kind    string          `json:"kind"`
	Actor   string          `json:"actor"`
	Message string          `json:"message"`
	Details json.RawMessage `json:"details,omitempty"`
}

// Events returns a rollout's log, oldest first.
func (s *Store) Events(ctx context.Context, id int64) ([]Event, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, wave_idx, at, kind, actor, message, details
		FROM events WHERE rollout_id = $1 ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Event, error) {
		var e Event
		var details []byte
		err := row.Scan(&e.ID, &e.Wave, &e.At, &e.Kind, &e.Actor, &e.Message, &details)
		if len(details) > 0 {
			e.Details = details
		}
		return e, err
	})
}

// VersionCount is how many devices run a firmware version.
type VersionCount struct {
	Version string `json:"version"`
	Devices int    `json:"devices"`
	Online  int    `json:"online"`
}

// Fleet summarises the fleet.
type Fleet struct {
	Total    int            `json:"total"`
	Online   int            `json:"online"`
	Versions []VersionCount `json:"versions"`
	Leader   *LeaderInfo    `json:"leader,omitempty"`
}

// LeaderInfo is the informational leader row.
type LeaderInfo struct {
	Identity   string    `json:"identity"`
	AcquiredAt time.Time `json:"acquired_at"`
	RenewedAt  time.Time `json:"renewed_at"`
}

// FleetSummary returns version distribution and the current leader.
func (s *Store) FleetSummary(ctx context.Context, lostAfter time.Duration) (*Fleet, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT version, count(*), count(*) FILTER (WHERE last_seen >= now() - make_interval(secs => $1))
		FROM devices GROUP BY version ORDER BY version`, lostAfter.Seconds())
	if err != nil {
		return nil, err
	}
	f := &Fleet{}
	f.Versions, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (VersionCount, error) {
		var v VersionCount
		err := row.Scan(&v.Version, &v.Devices, &v.Online)
		return v, err
	})
	if err != nil {
		return nil, err
	}
	for _, v := range f.Versions {
		f.Total += v.Devices
		f.Online += v.Online
	}
	var l LeaderInfo
	err = s.pool.QueryRow(ctx, `SELECT identity, acquired_at, renewed_at FROM leader WHERE id = 1`).
		Scan(&l.Identity, &l.AcquiredAt, &l.RenewedAt)
	if err == nil {
		f.Leader = &l
	} else if err != pgx.ErrNoRows {
		return nil, err
	}
	return f, nil
}
