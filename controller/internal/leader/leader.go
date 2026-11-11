// Package leader makes sure only one controller replica drives rollouts.
//
// Two implementations: a Kubernetes Lease (client-go leaderelection) for
// in-cluster runs, and a Postgres session advisory lock for Docker Compose and
// local runs. Neither is a perfect mutex — a paused or partitioned leader can
// keep acting for a moment after losing leadership — so the store fences every
// transition with a compare-and-swap on the rollout revision. Leader election
// keeps the duplicate work rare; the CAS makes it harmless.
package leader

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// Elector runs lead while this process holds leadership. lead's context is
// cancelled when leadership is lost; Run then tries to reacquire until ctx ends.
type Elector interface {
	Run(ctx context.Context, lead func(ctx context.Context))
}

// Always is an elector for single-replica runs and tests.
type Always struct{}

// Run calls lead immediately.
func (Always) Run(ctx context.Context, lead func(context.Context)) { lead(ctx) }

// PGLock elects a leader with pg_try_advisory_lock on a dedicated session.
// The lock lives exactly as long as the session, so a crashed leader releases
// it as soon as Postgres notices the connection is gone.
type PGLock struct {
	DSN      string
	Key      int64
	Identity string
	Retry    time.Duration // how often followers retry, and the leader's health-check period
	Log      *slog.Logger
}

// Run implements Elector.
func (p *PGLock) Run(ctx context.Context, lead func(context.Context)) {
	if p.Retry == 0 {
		p.Retry = 2 * time.Second
	}
	for ctx.Err() == nil {
		if held := p.tryOnce(ctx, lead); !held {
			select {
			case <-ctx.Done():
			case <-time.After(p.Retry):
			}
		}
	}
}

func (p *PGLock) tryOnce(ctx context.Context, lead func(context.Context)) bool {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	conn, err := pgx.Connect(cctx, p.DSN)
	cancel()
	if err != nil {
		p.Log.Warn("leader: connect failed", "err", err)
		return false
	}
	defer func() { _ = conn.Close(context.Background()) }()

	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, p.Key).Scan(&got); err != nil || !got {
		return false
	}
	p.Log.Info("leader: acquired advisory lock", "identity", p.Identity)
	leadCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); lead(leadCtx) }()

	// Keep checking the session. If it dies, Postgres has (or soon will have)
	// released the lock to someone else, so stop leading immediately.
	t := time.NewTicker(p.Retry)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
		case <-done:
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, p.Retry)
			err := conn.Ping(pctx)
			cancel()
			if err == nil {
				continue
			}
			p.Log.Warn("leader: lost session, stepping down", "err", err)
		}
		stop()
		<-done
		return true
	}
}
