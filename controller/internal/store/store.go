// Package store persists rollouts in Postgres.
//
// Every state transition runs in one transaction that begins with a
// compare-and-swap on the rollout's revision. If anything else changed the
// rollout since the snapshot was read — an operator paused it, or a second
// controller that briefly believed it was leader got there first — the CAS
// matches zero rows and the whole transition is discarded. Transitions are
// also written to be idempotent (state predicates on every UPDATE), so
// replaying one after an ambiguous commit is harmless.
package store

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/rollout"
)

//go:embed schema.sql
var schema string

var (
	// ErrConflict means the rollout changed since the snapshot was taken.
	ErrConflict = errors.New("rollout changed concurrently")
	// ErrNotFound means no such rollout.
	ErrNotFound = errors.New("rollout not found")
	// ErrActiveRollout means another rollout already owns the fleet.
	ErrActiveRollout = errors.New("another rollout is active")
	// ErrNoDevices means no eligible devices are checking in.
	ErrNoDevices = errors.New("no eligible devices")
	// ErrInvalidState means the operation does not apply to the rollout's state.
	ErrInvalidState = errors.New("operation not valid in current state")
)

// Store wraps a pgx pool.
type Store struct {
	pool    *pgxpool.Pool
	Holdout rollout.HoldoutPolicy
}

// New connects and returns a Store.
func New(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	if cfg.MaxConns < 16 {
		cfg.MaxConns = 16
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &Store{pool: pool, Holdout: rollout.DefaultHoldout}, nil
}

// Close releases the pool.
func (s *Store) Close() { s.pool.Close() }

// Ping checks connectivity (readiness).
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Migrate applies the schema. Replicas starting together serialise on an
// advisory transaction lock.
func (s *Store) Migrate(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(7461001)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, schema)
		return err
	})
}

// --- devices ---------------------------------------------------------------

// DeviceReport is one device's check-in.
type DeviceReport struct {
	ID      string `json:"id"`
	HWRev   string `json:"hw_rev"`
	Version string `json:"version"`
	BootID  string `json:"boot_id"`
	Crashes int64  `json:"crashes"`
	Errors  int64  `json:"errors"`
	Ops     int64  `json:"ops"`
}

// Checkin records a batch of device reports and returns each device's desired
// version (omitted when the device has no instruction). It also advances the
// active rollout's assignments: a device reporting the target version has
// installed; one reporting its previous version during rollback has recovered.
func (s *Store) Checkin(ctx context.Context, reports []DeviceReport) (map[string]string, error) {
	if len(reports) == 0 {
		return map[string]string{}, nil
	}
	// Lock rows in id order everywhere to avoid deadlocks with the reconciler.
	sort.Slice(reports, func(i, j int) bool { return reports[i].ID < reports[j].ID })
	n := len(reports)
	ids, hw, ver, boot := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	crashes, errs, ops := make([]int64, n), make([]int64, n), make([]int64, n)
	for i, r := range reports {
		ids[i], hw[i], ver[i], boot[i] = r.ID, r.HWRev, r.Version, r.BootID
		crashes[i], errs[i], ops[i] = r.Crashes, r.Errors, r.Ops
	}

	rows, err := s.pool.Query(ctx, `
		INSERT INTO devices AS d (id, hw_rev, version, boot_id, crashes, errors, ops, first_seen, last_seen)
		SELECT id, hw, ver, boot, cr, er, op, now(), now()
		FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::bigint[], $6::bigint[], $7::bigint[])
		     AS t(id, hw, ver, boot, cr, er, op)
		ON CONFLICT (id) DO UPDATE SET
		    hw_rev = EXCLUDED.hw_rev, version = EXCLUDED.version, boot_id = EXCLUDED.boot_id,
		    crashes = EXCLUDED.crashes, errors = EXCLUDED.errors, ops = EXCLUDED.ops,
		    last_seen = EXCLUDED.last_seen
		RETURNING id, desired_version`,
		ids, hw, ver, boot, crashes, errs, ops)
	if err != nil {
		return nil, err
	}
	desired := make(map[string]string, n)
	for rows.Next() {
		var id string
		var want *string
		if err := rows.Scan(&id, &want); err != nil {
			return nil, err
		}
		if want != nil {
			desired[id] = *want
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	_, err = s.pool.Exec(ctx, `
		UPDATE assignments a SET
		    state = CASE WHEN a.state = 'assigned' THEN 'installed' ELSE 'rolled_back' END,
		    installed_at = CASE WHEN a.state = 'assigned' THEN now() ELSE a.installed_at END
		FROM rollouts r, unnest($1::text[], $2::text[]) AS i(id, ver)
		WHERE r.id = a.rollout_id
		  AND a.device_id = i.id
		  AND ((a.state = 'assigned' AND i.ver = r.target_version AND r.state IN ('running', 'paused', 'rolling_back'))
		    -- Devices that were unreachable when the rollback finished still
		    -- carry the old desired version; record them when they recover.
		    OR (a.state = 'rolling_back' AND i.ver = a.from_version))`,
		ids, ver)
	return desired, err
}

// --- rollouts ----------------------------------------------------------------

// CreateParams describes a new rollout.
type CreateParams struct {
	TargetVersion string
	Waves         []float64
	Gate          rollout.GateConfig
	Timing        rollout.Timing
	Actor         string
}

// timingJSON stores durations as seconds so the JSON is readable.
type timingJSON struct {
	SoakS            float64 `json:"soak_s"`
	InstallTimeoutS  float64 `json:"install_timeout_s"`
	LostAfterS       float64 `json:"lost_after_s"`
	RollbackTimeoutS float64 `json:"rollback_timeout_s"`
	DeployQuorum     float64 `json:"deploy_quorum"`
}

func encodeTiming(t rollout.Timing) timingJSON {
	return timingJSON{t.Soak.Seconds(), t.InstallTimeout.Seconds(), t.LostAfter.Seconds(), t.RollbackTimeout.Seconds(), t.DeployQuorum}
}

func decodeTiming(j timingJSON) rollout.Timing {
	sec := func(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }
	return rollout.Timing{Soak: sec(j.SoakS), InstallTimeout: sec(j.InstallTimeoutS),
		LostAfter: sec(j.LostAfterS), RollbackTimeout: sec(j.RollbackTimeoutS), DeployQuorum: j.DeployQuorum}
}

// CreateRollout plans and persists a rollout. Eligible devices are those that
// checked in recently and are not already on the target version.
func (s *Store) CreateRollout(ctx context.Context, p CreateParams) (int64, error) {
	if p.TargetVersion == "" {
		return 0, errors.New("target_version is required")
	}
	if err := rollout.ValidateWaves(p.Waves); err != nil {
		return 0, err
	}
	if p.Timing.Soak < p.Timing.LostAfter {
		// A shorter soak could pass a wave before a bricked device is late enough to count as lost.
		return 0, fmt.Errorf("soak (%s) must be at least the lost-contact window (%s)", p.Timing.Soak, p.Timing.LostAfter)
	}
	p.Gate = p.Gate.WithDefaults()
	var id int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		lost := p.Timing.LostAfter.Seconds()
		var n int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FROM devices
			WHERE last_seen >= now() - make_interval(secs => $1) AND version <> $2`,
			lost, p.TargetVersion).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ErrNoDevices
		}
		plan, err := rollout.Plan(n, p.Waves, s.Holdout)
		if err != nil {
			return err
		}
		gate, _ := json.Marshal(p.Gate)
		timing, _ := json.Marshal(encodeTiming(p.Timing))
		err = tx.QueryRow(ctx, `
			INSERT INTO rollouts (target_version, state, gate, timing)
			VALUES ($1, 'running', $2, $3) RETURNING id`,
			p.TargetVersion, gate, timing).Scan(&id)
		if isUniqueViolation(err) {
			return ErrActiveRollout
		}
		if err != nil {
			return err
		}
		// Rank devices by a hash salted with the rollout id: stable for this
		// rollout (so re-running a wave start picks the same devices), but a
		// different canary set every rollout. The snapshot of eligible devices
		// must match the count used for planning, hence the same predicate.
		if _, err := tx.Exec(ctx, `
			INSERT INTO assignments (rollout_id, device_id, rank, wave_idx, from_version)
			SELECT $1::bigint, id, row_number() OVER (ORDER BY md5($1::bigint::text || ':' || id)), -1, version
			FROM devices
			WHERE last_seen >= now() - make_interval(secs => $2) AND version <> $3`,
			id, lost, p.TargetVersion); err != nil {
			return err
		}
		for _, w := range plan {
			if _, err := tx.Exec(ctx, `
				INSERT INTO waves (rollout_id, idx, percent, holdout, devices, from_rank, to_rank)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				id, w.Idx, w.Percent, w.Holdout, w.Devices, w.FromRank, w.ToRank); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				UPDATE assignments SET wave_idx = $2
				WHERE rollout_id = $1 AND rank > $3 AND rank <= $4`,
				id, w.Idx, w.FromRank, w.ToRank); err != nil {
				return err
			}
		}
		return event(ctx, tx, id, nil, "created", p.Actor,
			fmt.Sprintf("rollout to %s across %d devices in %d waves (holdout %d)",
				p.TargetVersion, n, len(plan), s.Holdout.HoldoutSize(n)),
			map[string]any{"waves": p.Waves, "gate": p.Gate, "timing": encodeTiming(p.Timing)})
	})
	return id, err
}

func isUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

func event(ctx context.Context, tx pgx.Tx, rolloutID int64, wave *int, kind, actor, msg string, details any) error {
	var d []byte
	if details != nil {
		d, _ = json.Marshal(details)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO events (rollout_id, wave_idx, kind, actor, message, details)
		VALUES ($1, $2, $3, $4, $5, $6)`, rolloutID, wave, kind, actor, msg, d)
	return err
}

// ActiveRollouts returns ids of rollouts that still need reconciling.
func (s *Store) ActiveRollouts(ctx context.Context) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id FROM rollouts WHERE state IN ('running', 'paused', 'rolling_back') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func (s *Store) loadRollout(ctx context.Context, q pgx.Tx, id int64) (rollout.Rollout, error) {
	var r rollout.Rollout
	var gate []byte
	var timing timingJSON
	var state string
	err := q.QueryRow(ctx, `
		SELECT id, target_version, state, rev, gate, timing, halt_reason, created_at, halted_at, finished_at
		FROM rollouts WHERE id = $1`, id).Scan(
		&r.ID, &r.TargetVersion, &state, &r.Rev, &gate, &timing, &r.HaltReason,
		&r.CreatedAt, &r.HaltedAt, &r.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	r.State = rollout.State(state)
	r.Timing = decodeTiming(timing)
	if err := json.Unmarshal(gate, &r.Gate); err != nil {
		return r, err
	}
	return r, nil
}

func (s *Store) loadWaves(ctx context.Context, q pgx.Tx, id int64) ([]rollout.PlannedWave, error) {
	rows, err := q.Query(ctx, `
		SELECT idx, percent, holdout, devices, from_rank, to_rank, state, started_at, soak_started_at, finished_at
		FROM waves WHERE rollout_id = $1 ORDER BY idx`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (rollout.PlannedWave, error) {
		var w rollout.PlannedWave
		var state string
		err := row.Scan(&w.Idx, &w.Percent, &w.Holdout, &w.Devices, &w.FromRank, &w.ToRank, &state,
			&w.StartedAt, &w.SoakStartedAt, &w.FinishedAt)
		w.State = rollout.WaveState(state)
		return w, err
	})
}

// Snapshot reads everything Decide needs, consistently (REPEATABLE READ), with
// the database clock as "now" so replicas never disagree about elapsed time.
func (s *Store) Snapshot(ctx context.Context, id int64) (rollout.Snapshot, error) {
	var snap rollout.Snapshot
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		if snap.Rollout, err = s.loadRollout(ctx, tx, id); err != nil {
			return err
		}
		pws, err := s.loadWaves(ctx, tx, id)
		if err != nil {
			return err
		}
		snap.Waves = make([]rollout.Wave, len(pws))
		holdout := -1
		for i, w := range pws {
			snap.Waves[i] = w.Wave
			if w.Holdout {
				holdout = w.Idx
			}
		}
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&snap.Now); err != nil {
			return err
		}
		r := snap.Rollout
		if r.State == rollout.StateRollingBack || r.State == rollout.StateRolledBack {
			snap.Rollback, err = rollbackStats(ctx, tx, r)
			return err
		}
		cur := snap.Current()
		if cur == nil {
			return nil
		}
		switch cur.State {
		case rollout.WaveDeploying:
			snap.Deploy, err = deployStats(ctx, tx, r, cur.Idx)
		case rollout.WaveSoaking:
			if cur.Gated() && holdout >= 0 {
				var h rollout.HealthSample
				h, err = healthSample(ctx, tx, r, cur.Idx, holdout)
				snap.Health = &h
			}
		}
		return err
	})
	return snap, err
}

func deployStats(ctx context.Context, tx pgx.Tx, r rollout.Rollout, wave int) (rollout.DeployStats, error) {
	var d rollout.DeployStats
	err := tx.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE a.state = 'installed'),
		       count(*) FILTER (WHERE a.state = 'assigned' AND NOT stalled),
		       count(*) FILTER (WHERE a.state = 'assigned' AND reached AND stalled),
		       count(*) FILTER (WHERE a.state = 'assigned' AND NOT reached AND stalled)
		FROM assignments a JOIN devices d ON d.id = a.device_id,
		     -- reached: checked in at least once since being assigned, so it
		     -- received the instruction. stalled: no point waiting any longer
		     -- (past the install timeout, or silent for a lost-contact window;
		     -- a device not yet reached gets one window to check in).
		     LATERAL (SELECT d.last_seen >= a.assigned_at AS reached,
		                     a.assigned_at <= clock_timestamp() - make_interval(secs => $3)
		                  OR greatest(d.last_seen, a.assigned_at) < clock_timestamp() - make_interval(secs => $4) AS stalled) s
		WHERE a.rollout_id = $1 AND a.wave_idx = $2`,
		r.ID, wave, r.Timing.InstallTimeout.Seconds(), r.Timing.LostAfter.Seconds()).
		Scan(&d.Assigned, &d.Installed, &d.Pending, &d.Failed, &d.Unreached)
	return d, err
}

// healthSample compares every device assigned to the wave — whether or not it
// reported a successful install — against the holdout. Counting only devices
// that installed would hide exactly the ones the update bricked.
func healthSample(ctx context.Context, tx pgx.Tx, r rollout.Rollout, wave, holdout int) (rollout.HealthSample, error) {
	var h rollout.HealthSample
	rows, err := tx.Query(ctx, `
		SELECT a.wave_idx = $3 AS control,
		       count(*),
		       count(*) FILTER (WHERE d.crashes - coalesce(a.soak_crashes, d.crashes) >= $4),
		       count(*) FILTER (WHERE d.last_seen < clock_timestamp() - make_interval(secs => $5)),
		       coalesce(sum(greatest(d.errors - coalesce(a.soak_errors, d.errors), 0)), 0)::bigint,
		       coalesce(sum(greatest(d.ops - coalesce(a.soak_ops, d.ops), 0)), 0)::bigint
		FROM assignments a JOIN devices d ON d.id = a.device_id
		WHERE a.rollout_id = $1 AND a.wave_idx IN ($2, $3)
		GROUP BY 1`,
		r.ID, wave, holdout, r.Gate.WithDefaults().CrashLoopReboots, r.Timing.LostAfter.Seconds())
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		var control bool
		var c rollout.CohortStats
		if err := rows.Scan(&control, &c.Devices, &c.CrashLooping, &c.Lost, &c.Errors, &c.Ops); err != nil {
			return h, err
		}
		if control {
			h.Control = c
		} else {
			h.Treatment = c
		}
	}
	return h, rows.Err()
}

func rollbackStats(ctx context.Context, tx pgx.Tx, r rollout.Rollout) (rollout.RollbackStats, error) {
	var rb rollout.RollbackStats
	err := tx.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE a.state = 'rolled_back'),
		       count(*) FILTER (WHERE a.state = 'rolling_back' AND d.last_seen >= clock_timestamp() - make_interval(secs => $2)),
		       count(*) FILTER (WHERE a.state = 'rolling_back' AND d.last_seen <  clock_timestamp() - make_interval(secs => $2))
		FROM assignments a JOIN devices d ON d.id = a.device_id
		WHERE a.rollout_id = $1 AND a.state IN ('rolling_back', 'rolled_back')`,
		r.ID, r.Timing.LostAfter.Seconds()).Scan(&rb.Total, &rb.Recovered, &rb.Reachable, &rb.Unreachable)
	return rb, err
}

// --- transitions -------------------------------------------------------------

// Apply performs one action decided from snap. It returns ErrConflict if the
// rollout changed since snap was read; the caller just re-snapshots.
func (s *Store) Apply(ctx context.Context, snap rollout.Snapshot, a rollout.Action, actor string) error {
	if a.Kind == rollout.ActNone {
		return nil
	}
	r := snap.Rollout
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE rollouts SET rev = rev + 1 WHERE id = $1 AND rev = $2 AND state = $3`,
			r.ID, r.Rev, string(r.State))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrConflict
		}
		wave := a.Wave
		switch a.Kind {
		case rollout.ActStartWave:
			return startWave(ctx, tx, r, wave, actor)
		case rollout.ActBeginSoak:
			return beginSoak(ctx, tx, r, snap, wave, actor)
		case rollout.ActPassWave:
			return passWave(ctx, tx, r, wave, a.Verdict, actor)
		case rollout.ActComplete:
			if _, err := tx.Exec(ctx, `
				UPDATE rollouts SET state = 'completed', finished_at = now() WHERE id = $1`, r.ID); err != nil {
				return err
			}
			return event(ctx, tx, r.ID, nil, "completed", actor,
				fmt.Sprintf("rollout to %s completed", r.TargetVersion), nil)
		case rollout.ActHalt:
			return halt(ctx, tx, r.ID, &wave, a.Reason, a.Verdict, actor)
		case rollout.ActFinishRollback:
			if _, err := tx.Exec(ctx, `
				UPDATE rollouts SET state = 'rolled_back', finished_at = now() WHERE id = $1`, r.ID); err != nil {
				return err
			}
			return event(ctx, tx, r.ID, nil, "rolled_back", actor, a.Reason, snap.Rollback)
		}
		return fmt.Errorf("unknown action %q", a.Kind)
	})
}

// lockDevicesOfWave takes row locks on a wave's assignments and devices in id
// order, the same order Checkin uses, so the two never deadlock.
func lockDevices(ctx context.Context, tx pgx.Tx, rolloutID int64, where string, args ...any) error {
	q := `SELECT d.id FROM devices d JOIN assignments a ON a.device_id = d.id
	      WHERE a.rollout_id = $1 AND ` + where + ` ORDER BY d.id FOR UPDATE OF d, a`
	rows, err := tx.Query(ctx, q, append([]any{rolloutID}, args...)...)
	if err != nil {
		return err
	}
	rows.Close()
	return rows.Err()
}

func startWave(ctx context.Context, tx pgx.Tx, r rollout.Rollout, wave int, actor string) error {
	tag, err := tx.Exec(ctx, `
		UPDATE waves SET state = 'deploying', started_at = now()
		WHERE rollout_id = $1 AND idx = $2 AND state = 'pending'`, r.ID, wave)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	if err := lockDevices(ctx, tx, r.ID, `a.wave_idx = $2 AND a.state = 'pending'`, wave); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE assignments SET state = 'assigned', assigned_at = now()
		WHERE rollout_id = $1 AND wave_idx = $2 AND state = 'pending'`, r.ID, wave); err != nil {
		return err
	}
	tag, err = tx.Exec(ctx, `
		UPDATE devices d SET desired_version = $3
		FROM assignments a
		WHERE a.rollout_id = $1 AND a.wave_idx = $2 AND a.device_id = d.id AND a.state = 'assigned'`,
		r.ID, wave, r.TargetVersion)
	if err != nil {
		return err
	}
	return event(ctx, tx, r.ID, &wave, "wave_started", actor,
		fmt.Sprintf("wave %d: %d devices told to install %s", wave, tag.RowsAffected(), r.TargetVersion), nil)
}

func beginSoak(ctx context.Context, tx pgx.Tx, r rollout.Rollout, snap rollout.Snapshot, wave int, actor string) error {
	tag, err := tx.Exec(ctx, `
		UPDATE waves SET state = 'soaking', soak_started_at = now()
		WHERE rollout_id = $1 AND idx = $2 AND state = 'deploying'`, r.ID, wave)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	// Baseline counters for the wave and the holdout at the same instant.
	if _, err := tx.Exec(ctx, `
		UPDATE assignments a SET soak_crashes = d.crashes, soak_errors = d.errors, soak_ops = d.ops
		FROM devices d, waves w
		WHERE a.rollout_id = $1 AND d.id = a.device_id AND w.rollout_id = a.rollout_id
		  AND w.idx = a.wave_idx AND (a.wave_idx = $2 OR w.holdout)`, r.ID, wave); err != nil {
		return err
	}
	d := snap.Deploy
	return event(ctx, tx, r.ID, &wave, "soak_started", actor,
		fmt.Sprintf("wave %d: %d/%d installed, %d failed, %d never reached; soaking %s",
			wave, d.Installed, d.Assigned, d.Failed, d.Unreached, r.Timing.Soak), d)
}

func passWave(ctx context.Context, tx pgx.Tx, r rollout.Rollout, wave int, v *rollout.Verdict, actor string) error {
	var vj []byte
	if v != nil {
		vj, _ = json.Marshal(v)
	}
	tag, err := tx.Exec(ctx, `
		UPDATE waves SET state = 'passed', finished_at = now(), verdict = $3
		WHERE rollout_id = $1 AND idx = $2 AND state = 'soaking'`, r.ID, wave, vj)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	msg := fmt.Sprintf("wave %d passed", wave)
	if v == nil {
		msg = fmt.Sprintf("wave %d (holdout release) deployed", wave)
	}
	return event(ctx, tx, r.ID, &wave, "wave_passed", actor, msg, v)
}

// halt fails the wave, flips the rollout to rolling_back and points every
// device the rollout touched back at its previous version.
func halt(ctx context.Context, tx pgx.Tx, id int64, wave *int, reason string, v *rollout.Verdict, actor string) error {
	if wave != nil {
		var vj []byte
		if v != nil {
			vj, _ = json.Marshal(v)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE waves SET state = 'failed', finished_at = now(), verdict = coalesce($3, verdict)
			WHERE rollout_id = $1 AND idx = $2 AND state IN ('deploying', 'soaking')`, id, *wave, vj); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE rollouts SET state = 'rolling_back', halted_at = now(), halt_reason = $2 WHERE id = $1`,
		id, reason); err != nil {
		return err
	}
	if err := lockDevices(ctx, tx, id, `a.state IN ('assigned', 'installed')`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE devices d SET desired_version = a.from_version
		FROM assignments a
		WHERE a.rollout_id = $1 AND a.device_id = d.id AND a.state IN ('assigned', 'installed')`, id); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE assignments SET state = 'rolling_back'
		WHERE rollout_id = $1 AND state IN ('assigned', 'installed')`, id)
	if err != nil {
		return err
	}
	var details any = v
	if v == nil {
		details = nil
	}
	return event(ctx, tx, id, wave, "halted", actor,
		fmt.Sprintf("halted: %s — rolling back %d devices", reason, tag.RowsAffected()), details)
}

// --- operator commands ---------------------------------------------------------

// Pause stops forward progress. Health gates keep running.
func (s *Store) Pause(ctx context.Context, id int64, actor string) error {
	return s.command(ctx, id, actor, rollout.StateRunning, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE rollouts SET state = 'paused', rev = rev + 1 WHERE id = $1`, id); err != nil {
			return err
		}
		return event(ctx, tx, id, nil, "paused", actor, "paused by operator", nil)
	})
}

// Resume restarts forward progress.
func (s *Store) Resume(ctx context.Context, id int64, actor string) error {
	return s.command(ctx, id, actor, rollout.StatePaused, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE rollouts SET state = 'running', rev = rev + 1 WHERE id = $1`, id); err != nil {
			return err
		}
		return event(ctx, tx, id, nil, "resumed", actor, "resumed by operator", nil)
	})
}

// Abort halts the rollout and rolls back every device it touched.
func (s *Store) Abort(ctx context.Context, id int64, actor string) error {
	return s.command(ctx, id, actor, "", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE rollouts SET rev = rev + 1 WHERE id = $1`, id); err != nil {
			return err
		}
		var wave *int
		var w int
		err := tx.QueryRow(ctx, `
			SELECT idx FROM waves WHERE rollout_id = $1 AND state IN ('deploying', 'soaking')`, id).Scan(&w)
		if err == nil {
			wave = &w
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return halt(ctx, tx, id, wave, "aborted by operator", nil, actor)
	})
}

// command locks the rollout row and runs fn if the rollout is in state from
// (any active state when from is empty).
func (s *Store) command(ctx context.Context, id int64, actor string, from rollout.State, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var state string
		err := tx.QueryRow(ctx, `SELECT state FROM rollouts WHERE id = $1 FOR UPDATE`, id).Scan(&state)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		st := rollout.State(state)
		if (from != "" && st != from) || (from == "" && st != rollout.StateRunning && st != rollout.StatePaused) {
			return fmt.Errorf("%w: rollout is %s", ErrInvalidState, st)
		}
		return fn(tx)
	})
}

// --- leader ---------------------------------------------------------------------

// RecordLeader upserts the informational leader row.
func (s *Store) RecordLeader(ctx context.Context, identity string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO leader (id, identity, acquired_at, renewed_at) VALUES (1, $1, now(), now())
		ON CONFLICT (id) DO UPDATE SET
		    acquired_at = CASE WHEN leader.identity = EXCLUDED.identity THEN leader.acquired_at ELSE now() END,
		    identity = EXCLUDED.identity, renewed_at = now()`, identity)
	return err
}
