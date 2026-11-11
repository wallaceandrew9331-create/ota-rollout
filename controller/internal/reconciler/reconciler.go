// Package reconciler drives active rollouts forward while this replica leads.
package reconciler

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/metrics"
	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/rollout"
	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/store"
)

// Store is the subset of *store.Store the reconciler uses.
type Store interface {
	ActiveRollouts(ctx context.Context) ([]int64, error)
	Snapshot(ctx context.Context, id int64) (rollout.Snapshot, error)
	Apply(ctx context.Context, snap rollout.Snapshot, a rollout.Action, actor string) error
	RecordLeader(ctx context.Context, identity string) error
}

// Reconciler applies Decide in a loop.
type Reconciler struct {
	Store    Store
	Identity string
	Tick     time.Duration
	Log      *slog.Logger
	// MaxSteps bounds transitions per rollout per tick so one rollout can't
	// starve the loop; normally a tick applies one or two.
	MaxSteps int
}

// Run reconciles every Tick until ctx is cancelled (leadership lost).
func (r *Reconciler) Run(ctx context.Context) {
	metrics.IsLeader.Set(1)
	metrics.LeaderTransitions.Inc()
	defer metrics.IsLeader.Set(0)
	r.Log.Info("reconciler: leading", "identity", r.Identity)
	t := time.NewTicker(r.Tick)
	defer t.Stop()
	for {
		r.Once(ctx)
		select {
		case <-ctx.Done():
			r.Log.Info("reconciler: stopped", "identity", r.Identity)
			return
		case <-t.C:
		}
	}
}

// Once runs a single reconcile pass over all active rollouts.
func (r *Reconciler) Once(ctx context.Context) {
	start := time.Now()
	defer func() { metrics.ReconcileDuration.Observe(time.Since(start).Seconds()) }()
	if err := r.Store.RecordLeader(ctx, r.Identity); err != nil && ctx.Err() == nil {
		r.Log.Warn("reconciler: record leader", "err", err)
	}
	ids, err := r.Store.ActiveRollouts(ctx)
	if err != nil {
		if ctx.Err() == nil {
			r.Log.Warn("reconciler: list rollouts", "err", err)
		}
		return
	}
	for _, id := range ids {
		r.step(ctx, id)
	}
}

func (r *Reconciler) step(ctx context.Context, id int64) {
	max := r.MaxSteps
	if max == 0 {
		max = 4
	}
	for i := 0; i < max && ctx.Err() == nil; i++ {
		snap, err := r.Store.Snapshot(ctx, id)
		if err != nil {
			r.Log.Warn("reconciler: snapshot", "rollout", id, "err", err)
			return
		}
		if snap.Health != nil {
			v := rollout.Evaluate(*snap.Health, snap.Rollout.Gate)
			for _, m := range v.Metrics {
				metrics.GateZ.WithLabelValues(m.Name).Set(m.Z)
				metrics.GateDelta.WithLabelValues(m.Name).Set(m.Delta)
			}
		}
		a := rollout.Decide(snap)
		if a.Kind == rollout.ActNone {
			return
		}
		err = r.Store.Apply(ctx, snap, a, r.Identity)
		switch {
		case errors.Is(err, store.ErrConflict):
			metrics.Conflicts.Inc()
			r.Log.Info("reconciler: concurrent change, re-reading", "rollout", id, "action", a.Kind)
			continue
		case err != nil:
			if ctx.Err() == nil {
				r.Log.Warn("reconciler: apply", "rollout", id, "action", a.Kind, "err", err)
			}
			return
		}
		metrics.Transitions.WithLabelValues(string(a.Kind)).Inc()
		r.Log.Info("reconciler: transition", "rollout", id, "action", a.Kind, "wave", a.Wave, "reason", a.Reason)
	}
}
