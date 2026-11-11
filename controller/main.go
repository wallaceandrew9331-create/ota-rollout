// Command controller rolls firmware out to the fleet in gated waves.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/api"
	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/leader"
	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/reconciler"
	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/rollout"
	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/store"
)

func main() {
	// The runtime image is distroless (no curl), so the binary doubles as its
	// own Docker healthcheck probe.
	if len(os.Args) > 1 && os.Args[1] == "-healthcheck" {
		resp, err := http.Get("http://localhost" + env("HTTP_ADDR", ":8080") + "/readyz")
		if err != nil || resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		os.Exit(0)
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("controller exiting", "err", err)
		os.Exit(1)
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envDuration(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dsn := env("DATABASE_URL", "postgres://ota:ota@localhost:5436/ota")
	// Unique per process, not per pod: a container restarted in place must not
	// inherit the dead process's lease as if it were still the same holder.
	suffix := make([]byte, 3)
	_, _ = rand.Read(suffix)
	identity := env("POD_NAME", env("HOSTNAME", "controller-local")) + "_" + hex.EncodeToString(suffix)
	log = log.With("identity", identity)

	st, err := connect(ctx, dsn, log)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}

	timing := rollout.DefaultTiming()
	timing.Soak = envDuration("DEFAULT_SOAK", timing.Soak)
	timing.InstallTimeout = envDuration("DEFAULT_INSTALL_TIMEOUT", timing.InstallTimeout)
	timing.LostAfter = envDuration("LOST_AFTER", timing.LostAfter)
	if v, err := strconv.ParseFloat(os.Getenv("HOLDOUT_FRACTION"), 64); err == nil {
		st.Holdout.Fraction = v
	}
	if v, err := strconv.Atoi(os.Getenv("HOLDOUT_MIN")); err == nil {
		st.Holdout.Min = v
	}

	var leading atomic.Bool
	rec := &reconciler.Reconciler{Store: st, Identity: identity, Tick: envDuration("TICK", time.Second), Log: log}
	lead := func(ctx context.Context) {
		leading.Store(true)
		defer leading.Store(false)
		rec.Run(ctx)
	}

	var elector leader.Elector
	switch mode := env("LEADER_ELECTION", "pglock"); mode {
	case "lease":
		elector = &leader.Lease{
			Name: env("LEASE_NAME", "ota-controller"), Namespace: env("POD_NAMESPACE", "default"),
			Identity:      identity,
			LeaseDuration: envDuration("LEASE_DURATION", 15*time.Second),
			RenewDeadline: envDuration("LEASE_RENEW_DEADLINE", 10*time.Second),
			RetryPeriod:   envDuration("LEASE_RETRY_PERIOD", 2*time.Second),
			Log:           log,
		}
	case "pglock":
		elector = &leader.PGLock{DSN: dsn, Key: 7461002, Identity: identity, Log: log}
	case "none":
		elector = leader.Always{}
	default:
		return errors.New("LEADER_ELECTION must be lease, pglock or none")
	}
	log.Info("starting", "leader_election", env("LEADER_ELECTION", "pglock"))

	srv := &http.Server{
		Addr: env("HTTP_ADDR", ":8080"),
		Handler: (&api.Server{Store: st, Identity: identity, IsLeader: leading.Load,
			Defaults: timing, Log: log}).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server", "err", err)
			stop()
		}
	}()

	elected := make(chan struct{})
	go func() { defer close(elected); elector.Run(ctx, lead) }()

	<-ctx.Done()
	log.Info("shutting down")
	<-elected // releases the lease / advisory lock so a follower takes over fast
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// connect retries until Postgres is reachable, so the controller can start
// before the database in Compose and Kubernetes.
func connect(ctx context.Context, dsn string, log *slog.Logger) (*store.Store, error) {
	for {
		st, err := store.New(ctx, dsn)
		if err == nil {
			if err = st.Ping(ctx); err == nil {
				return st, nil
			}
			st.Close()
		}
		log.Warn("waiting for database", "err", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
