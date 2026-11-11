// Package api serves the device check-in endpoint, the operator REST API,
// health probes and Prometheus metrics. Every replica serves all of it; only
// the leader runs the reconciler.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/metrics"
	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/rollout"
	"github.com/wallaceandrew9331-create/ota-rollout/controller/internal/store"
)

// Server holds handler dependencies.
type Server struct {
	Store    *store.Store
	Identity string
	IsLeader func() bool
	Defaults rollout.Timing
	Log      *slog.Logger
}

// Handler returns the HTTP mux.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/checkins", s.checkins)
	mux.HandleFunc("GET /api/rollouts", s.listRollouts)
	mux.HandleFunc("POST /api/rollouts", s.createRollout)
	mux.HandleFunc("GET /api/rollouts/{id}", s.getRollout)
	mux.HandleFunc("GET /api/rollouts/{id}/events", s.events)
	mux.HandleFunc("POST /api/rollouts/{id}/{cmd}", s.command)
	mux.HandleFunc("GET /api/fleet", s.fleet)
	mux.HandleFunc("GET /api/whoami", s.whoami)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", s.ready)
	mux.Handle("GET /metrics", promhttp.Handler())
	return mux
}

type checkinRequest struct {
	Devices []store.DeviceReport `json:"devices"`
}

type checkinResponse struct {
	Desired map[string]string `json:"desired"`
}

func (s *Server) checkins(w http.ResponseWriter, r *http.Request) {
	var req checkinRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, err)
		return
	}
	start := time.Now()
	desired, err := s.Store.Checkin(r.Context(), req.Devices)
	metrics.CheckinDuration.Observe(time.Since(start).Seconds())
	if err != nil {
		metrics.CheckinErrors.Inc()
		s.Log.Warn("checkin failed", "devices", len(req.Devices), "err", err)
		// Devices retry on their next interval; nothing is lost but freshness.
		httpError(w, http.StatusServiceUnavailable, err)
		return
	}
	metrics.CheckinDevices.Add(float64(len(req.Devices)))
	writeJSON(w, http.StatusOK, checkinResponse{Desired: desired})
}

func (s *Server) listRollouts(w http.ResponseWriter, r *http.Request) {
	rs, err := s.Store.ListRollouts(r.Context(), 50)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, rs)
}

// CreateRequest is the body of POST /api/rollouts. Only target_version is required.
type CreateRequest struct {
	TargetVersion          string              `json:"target_version"`
	Waves                  []float64           `json:"waves,omitempty"`
	SoakSeconds            float64             `json:"soak_seconds,omitempty"`
	InstallTimeoutSeconds  float64             `json:"install_timeout_seconds,omitempty"`
	LostAfterSeconds       float64             `json:"lost_after_seconds,omitempty"`
	RollbackTimeoutSeconds float64             `json:"rollback_timeout_seconds,omitempty"`
	DeployQuorum           float64             `json:"deploy_quorum,omitempty"`
	Gate                   *rollout.GateConfig `json:"gate,omitempty"`
}

func (s *Server) createRollout(w http.ResponseWriter, r *http.Request) {
	var req CreateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, err)
		return
	}
	p := store.CreateParams{TargetVersion: req.TargetVersion, Waves: req.Waves, Timing: s.Defaults, Actor: actor(r)}
	if len(p.Waves) == 0 {
		p.Waves = rollout.DefaultWaves
	}
	sec := func(f float64, def time.Duration) time.Duration {
		if f > 0 {
			return time.Duration(f * float64(time.Second))
		}
		return def
	}
	p.Timing.Soak = sec(req.SoakSeconds, p.Timing.Soak)
	p.Timing.InstallTimeout = sec(req.InstallTimeoutSeconds, p.Timing.InstallTimeout)
	p.Timing.LostAfter = sec(req.LostAfterSeconds, p.Timing.LostAfter)
	p.Timing.RollbackTimeout = sec(req.RollbackTimeoutSeconds, p.Timing.RollbackTimeout)
	if req.DeployQuorum > 0 && req.DeployQuorum <= 1 {
		p.Timing.DeployQuorum = req.DeployQuorum
	}
	if req.Gate != nil {
		p.Gate = *req.Gate
	}
	id, err := s.Store.CreateRollout(r.Context(), p)
	switch {
	case errors.Is(err, store.ErrActiveRollout):
		httpError(w, http.StatusConflict, err)
		return
	case errors.Is(err, store.ErrNoDevices):
		httpError(w, http.StatusUnprocessableEntity, err)
		return
	case err != nil:
		httpError(w, http.StatusBadRequest, err)
		return
	}
	d, err := s.Store.Detail(r.Context(), id)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

func (s *Server) getRollout(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	d, err := s.Store.Detail(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		httpError(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	es, err := s.Store.Events(r.Context(), id)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, es)
}

func (s *Server) command(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var fn func(context.Context, int64, string) error
	switch r.PathValue("cmd") {
	case "pause":
		fn = s.Store.Pause
	case "resume":
		fn = s.Store.Resume
	case "abort":
		fn = s.Store.Abort
	default:
		httpError(w, http.StatusNotFound, errors.New("unknown command"))
		return
	}
	err := fn(r.Context(), id, actor(r))
	switch {
	case errors.Is(err, store.ErrNotFound):
		httpError(w, http.StatusNotFound, err)
	case errors.Is(err, store.ErrInvalidState):
		httpError(w, http.StatusConflict, err)
	case err != nil:
		httpError(w, http.StatusInternalServerError, err)
	default:
		s.getRollout(w, r)
	}
}

func (s *Server) fleet(w http.ResponseWriter, r *http.Request) {
	f, err := s.Store.FleetSummary(r.Context(), s.Defaults.LostAfter)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, f)
}

func (s *Server) whoami(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"identity": s.Identity, "leader": s.IsLeader()})
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.Store.Ping(ctx); err != nil {
		httpError(w, http.StatusServiceUnavailable, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func actor(r *http.Request) string {
	if a := r.Header.Get("X-Actor"); a != "" {
		return a
	}
	return "operator"
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		httpError(w, http.StatusBadRequest, errors.New("bad rollout id"))
		return 0, false
	}
	return id, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
