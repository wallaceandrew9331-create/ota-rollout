// Package metrics defines the controller's Prometheus metrics.
package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	CheckinDevices = promauto.NewCounter(prometheus.CounterOpts{
		Name: "ota_checkin_devices_total", Help: "Device reports received.",
	})
	CheckinErrors = promauto.NewCounter(prometheus.CounterOpts{
		Name: "ota_checkin_errors_total", Help: "Check-in batches that failed to persist.",
	})
	CheckinDuration = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "ota_checkin_batch_seconds", Help: "Time to persist one check-in batch.",
		Buckets: prometheus.ExponentialBuckets(0.001, 2, 12),
	})
	ReconcileDuration = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "ota_reconcile_seconds", Help: "Time for one reconcile pass over active rollouts.",
		Buckets: prometheus.ExponentialBuckets(0.001, 2, 12),
	})
	Transitions = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "ota_transitions_total", Help: "Rollout state transitions applied, by action.",
	}, []string{"action"})
	Conflicts = promauto.NewCounter(prometheus.CounterOpts{
		Name: "ota_cas_conflicts_total", Help: "Transitions rejected because the rollout changed concurrently.",
	})
	IsLeader = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "ota_leader", Help: "1 if this replica currently drives rollouts.",
	})
	LeaderTransitions = promauto.NewCounter(prometheus.CounterOpts{
		Name: "ota_leader_acquisitions_total", Help: "Times this replica became leader.",
	})
	GateZ = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ota_gate_z", Help: "Latest gate z statistic for the soaking wave, by metric.",
	}, []string{"metric"})
	GateDelta = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ota_gate_delta", Help: "Latest treatment-minus-control rate for the soaking wave, by metric.",
	}, []string{"metric"})
)
