-- Applied at startup under an advisory lock; every statement is idempotent.

CREATE TABLE IF NOT EXISTS devices (
    id              text PRIMARY KEY,
    hw_rev          text        NOT NULL DEFAULT '',
    version         text        NOT NULL,
    desired_version text,                       -- NULL: no instruction, keep what you run
    boot_id         text        NOT NULL DEFAULT '',
    crashes         bigint      NOT NULL DEFAULT 0, -- cumulative unexpected reboots
    errors          bigint      NOT NULL DEFAULT 0, -- cumulative failed operations
    ops             bigint      NOT NULL DEFAULT 0, -- cumulative operations
    first_seen      timestamptz NOT NULL DEFAULT now(),
    last_seen       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS devices_last_seen ON devices (last_seen);

CREATE TABLE IF NOT EXISTS rollouts (
    id             bigserial PRIMARY KEY,
    target_version text        NOT NULL,
    state          text        NOT NULL,
    rev            bigint      NOT NULL DEFAULT 0, -- compare-and-swap token for transitions
    gate           jsonb       NOT NULL,
    timing         jsonb       NOT NULL,
    halt_reason    text        NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL DEFAULT now(),
    halted_at      timestamptz,
    finished_at    timestamptz
);
-- At most one rollout may own the fleet's desired versions at a time.
CREATE UNIQUE INDEX IF NOT EXISTS rollouts_one_active ON rollouts ((true))
    WHERE state IN ('running', 'paused', 'rolling_back');

CREATE TABLE IF NOT EXISTS waves (
    rollout_id      bigint      NOT NULL REFERENCES rollouts ON DELETE CASCADE,
    idx             int         NOT NULL,
    percent         double precision NOT NULL,
    holdout         boolean     NOT NULL DEFAULT false,
    devices         int         NOT NULL,
    from_rank       int         NOT NULL,
    to_rank         int         NOT NULL,
    state           text        NOT NULL DEFAULT 'pending',
    started_at      timestamptz,
    soak_started_at timestamptz,
    finished_at     timestamptz,
    verdict         jsonb,
    PRIMARY KEY (rollout_id, idx)
);

-- One row per device per rollout, created up front. rank is the device's
-- position in a hash order unique to the rollout; the wave owning that rank
-- range will update it. soak_* hold the device's counters at soak start so
-- health is measured over the same window for treatment and control.
CREATE TABLE IF NOT EXISTS assignments (
    rollout_id   bigint NOT NULL REFERENCES rollouts ON DELETE CASCADE,
    device_id    text   NOT NULL REFERENCES devices,
    rank         int    NOT NULL,
    wave_idx     int    NOT NULL,
    from_version text   NOT NULL,
    state        text   NOT NULL DEFAULT 'pending', -- pending|assigned|installed|rolling_back|rolled_back
    assigned_at  timestamptz,
    installed_at timestamptz,
    soak_crashes bigint,
    soak_errors  bigint,
    soak_ops     bigint,
    PRIMARY KEY (rollout_id, device_id)
);
CREATE INDEX IF NOT EXISTS assignments_wave ON assignments (rollout_id, wave_idx);
CREATE INDEX IF NOT EXISTS assignments_device ON assignments (device_id);

CREATE TABLE IF NOT EXISTS events (
    id         bigserial PRIMARY KEY,
    rollout_id bigint      NOT NULL REFERENCES rollouts ON DELETE CASCADE,
    wave_idx   int,
    at         timestamptz NOT NULL DEFAULT now(),
    kind       text        NOT NULL,
    message    text        NOT NULL,
    actor      text        NOT NULL DEFAULT '',
    details    jsonb
);
CREATE INDEX IF NOT EXISTS events_rollout ON events (rollout_id, id);

-- Informational: which replica is driving rollouts. Leadership itself is a
-- Kubernetes Lease or a Postgres advisory lock, not this row.
CREATE TABLE IF NOT EXISTS leader (
    id          int PRIMARY KEY CHECK (id = 1),
    identity    text        NOT NULL,
    acquired_at timestamptz NOT NULL,
    renewed_at  timestamptz NOT NULL
);
