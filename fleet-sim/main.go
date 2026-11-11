// Command fleet-sim simulates a fleet of always-on devices that check in with
// the rollout controller, install whatever firmware it assigns, reboot, and
// report health counters.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/wallaceandrew9331-create/ota-rollout/fleet-sim/internal/sim"
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(key)); err == nil {
		return v
	}
	return def
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	var cfg sim.Config
	flag.StringVar(&cfg.ControllerURL, "controller", envOr("CONTROLLER_URL", "http://localhost:8084"), "controller base URL")
	flag.IntVar(&cfg.Devices, "devices", envInt("DEVICES", 3000), "number of devices")
	flag.StringVar(&cfg.InitialVersion, "version", envOr("INITIAL_VERSION", "1.0.0"), "firmware every device boots with")
	flag.Float64Var(&cfg.HWBFraction, "hw-b", 0.3, "fraction of devices on hardware revision B")
	flag.IntVar(&cfg.ShardSize, "shard", envInt("SHARD_SIZE", 250), "devices per check-in batch")
	flag.DurationVar(&cfg.Tick, "tick", 500*time.Millisecond, "simulation step")
	flag.DurationVar(&cfg.ReportEvery, "report", 2*time.Second, "check-in interval")
	seed := flag.Uint64("seed", 1, "random seed")
	profiles := flag.String("profiles", envOr("PROFILES", sim.DefaultProfiles), "bad firmware profiles")
	addr := flag.String("metrics", envOr("METRICS_ADDR", ":9100"), "metrics/health listen address")
	flag.Parse()
	cfg.Seed = *seed

	prof, err := sim.ParseProfiles(*profiles)
	if err != nil {
		log.Error("bad profiles", "err", err)
		os.Exit(2)
	}
	fleet := sim.NewFleet(cfg, sim.DefaultEnv(prof), log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	phase := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "sim_devices", Help: "Devices by phase."}, []string{"phase"})
	version := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "sim_devices_by_version", Help: "Devices by running version."}, []string{"version"})
	checkins := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "sim_checkin_batches", Help: "Check-in batches by result."}, []string{"result"})
	prometheus.MustRegister(phase, version, checkins)

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	go func() {
		srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		if err := srv.ListenAndServe(); err != nil {
			log.Error("metrics server", "err", err)
		}
	}()

	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			s := fleet.Snapshot()
			phase.Reset()
			version.Reset()
			for k, v := range s.ByPhase {
				phase.WithLabelValues(k).Set(float64(v))
			}
			for k, v := range s.ByVersion {
				version.WithLabelValues(k).Set(float64(v))
			}
			checkins.WithLabelValues("ok").Set(float64(s.CheckinOK))
			checkins.WithLabelValues("failed").Set(float64(s.CheckinFailed))
			log.Info("fleet", "phases", s.ByPhase, "versions", s.ByVersion,
				"checkins_ok", s.CheckinOK, "checkins_failed", s.CheckinFailed, "last_latency_ms", s.LastLatency.Milliseconds())
		}
	}()

	log.Info("starting fleet", "devices", cfg.Devices, "controller", cfg.ControllerURL, "profiles", *profiles)
	fleet.Run(ctx)
}
