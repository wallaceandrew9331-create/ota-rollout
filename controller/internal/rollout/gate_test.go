package rollout

import (
	"math"
	"strings"
	"testing"
)

func TestTwoProportionZ(t *testing.T) {
	tests := []struct {
		name           string
		x1, n1, x2, n2 int64
		want           float64
	}{
		{"textbook", 20, 100, 10, 100, 1.980},
		{"symmetric", 10, 100, 20, 100, -1.980},
		{"equal", 5, 50, 10, 100, 0},
		{"all zero", 0, 30, 0, 150, 0},
		{"all one", 30, 30, 150, 150, 0},
		{"empty treatment", 0, 0, 3, 100, 0},
		{"empty control", 3, 30, 0, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := TwoProportionZ(tt.x1, tt.n1, tt.x2, tt.n2)
			if math.Abs(got-tt.want) > 0.001 {
				t.Fatalf("z = %.4f, want %.4f", got, tt.want)
			}
		})
	}
}

// control is a typical healthy holdout: 150 devices on the old firmware with
// a little background noise.
var control = CohortStats{Devices: 150, CrashLooping: 1, Lost: 2, Errors: 300, Ops: 22500}

func TestEvaluate(t *testing.T) {
	tests := []struct {
		name       string
		treatment  CohortStats
		control    CohortStats
		wantBreach bool
		wantMetric string // metric that must breach
		wantRule   string
	}{
		{
			name:      "healthy canary within noise",
			treatment: CohortStats{Devices: 29, CrashLooping: 0, Lost: 1, Errors: 60, Ops: 4350},
			control:   control,
		},
		{
			name:       "crash loop on a hardware revision",
			treatment:  CohortStats{Devices: 29, CrashLooping: 6, Lost: 0, Errors: 60, Ops: 4000},
			control:    control,
			wantBreach: true, wantMetric: "crash_loop", wantRule: "regression",
		},
		{
			name:       "crash loop past ceiling",
			treatment:  CohortStats{Devices: 29, CrashLooping: 9, Lost: 0, Errors: 60, Ops: 4000},
			control:    control,
			wantBreach: true, wantMetric: "crash_loop", wantRule: "ceiling",
		},
		{
			name:       "bricked devices go silent",
			treatment:  CohortStats{Devices: 29, CrashLooping: 0, Lost: 5, Errors: 50, Ops: 3800},
			control:    control,
			wantBreach: true, wantMetric: "lost_contact", wantRule: "regression",
		},
		{
			name:       "error rate regression",
			treatment:  CohortStats{Devices: 285, CrashLooping: 2, Lost: 4, Errors: 2565, Ops: 42750},
			control:    control,
			wantBreach: true, wantMetric: "error_rate", wantRule: "regression",
		},
		{
			name:       "error rate past ceiling",
			treatment:  CohortStats{Devices: 29, Errors: 1100, Ops: 4350},
			control:    control,
			wantBreach: true, wantMetric: "error_rate", wantRule: "ceiling",
		},
		{
			// 1.9% vs 1.3% is highly significant over 400k ops, but too small
			// to matter: MinDelta keeps the gate from halting on it.
			name:      "significant but below min delta",
			treatment: CohortStats{Devices: 2850, CrashLooping: 10, Lost: 40, Errors: 7600, Ops: 400000},
			control:   control,
		},
		{
			// 2 of 5 devices crash-looping is 40% — above the ceiling, so it
			// halts even though 5 devices is too few for the z-test.
			name:       "tiny cohort still honours ceilings",
			treatment:  CohortStats{Devices: 5, CrashLooping: 2},
			control:    control,
			wantBreach: true, wantMetric: "crash_loop", wantRule: "ceiling",
		},
		{
			name:      "tiny cohort skips the z-test",
			treatment: CohortStats{Devices: 5, Lost: 0, Errors: 70, Ops: 750},
			control:   control,
		},
		{
			name:      "no control means ceilings only",
			treatment: CohortStats{Devices: 100, CrashLooping: 10, Lost: 5, Errors: 500, Ops: 15000},
			control:   CohortStats{},
		},
		{
			name:      "empty treatment",
			treatment: CohortStats{},
			control:   control,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := Evaluate(HealthSample{Treatment: tt.treatment, Control: tt.control}, DefaultGate())
			if v.Breach != tt.wantBreach {
				t.Fatalf("breach = %v, want %v (reason %q, metrics %+v)", v.Breach, tt.wantBreach, v.Reason, v.Metrics)
			}
			if !tt.wantBreach {
				return
			}
			for _, m := range v.Metrics {
				if m.Name == tt.wantMetric {
					if !m.Breached || m.Rule != tt.wantRule {
						t.Fatalf("%s: breached=%v rule=%q, want rule %q", m.Name, m.Breached, m.Rule, tt.wantRule)
					}
					if !strings.Contains(v.Reason, tt.wantMetric) {
						t.Fatalf("reason %q does not name %s", v.Reason, tt.wantMetric)
					}
					return
				}
			}
			t.Fatalf("metric %s missing", tt.wantMetric)
		})
	}
}

func TestGateDefaults(t *testing.T) {
	g := GateConfig{ZCrit: 2.5, CrashLoop: MetricConfig{Ceiling: 0.5}}.WithDefaults()
	d := DefaultGate()
	if g.ZCrit != 2.5 || g.CrashLoop.Ceiling != 0.5 {
		t.Fatalf("explicit values overwritten: %+v", g)
	}
	if g.CrashLoop.MinDelta != d.CrashLoop.MinDelta || g.Lost != d.Lost || g.MinDevices != d.MinDevices {
		t.Fatalf("defaults not filled: %+v", g)
	}
}

func TestPValue(t *testing.T) {
	tests := []struct {
		name           string
		x1, n1, x2, n2 int64
		want           float64
		tol            float64
	}{
		// Hand-computed hypergeometric tails.
		{"2/29 vs 0/149 exact", 2, 29, 0, 149, 406.0 / 15753.0, 1e-9},
		{"4/29 vs 0/149 exact", 4, 29, 0, 149, 23751.0 / 40432700.0, 1e-9},
		{"no events", 0, 29, 0, 150, 1, 1e-12},
		{"treatment better", 0, 29, 10, 150, 1, 1e-12},
		// Large counts fall back to the normal tail of z = 1.980.
		{"normal approximation", 20, 100, 10, 100, 0.02385, 1e-4},
		{"empty", 1, 0, 1, 10, 1, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := PValue(tt.x1, tt.n1, tt.x2, tt.n2); math.Abs(got-tt.want) > tt.tol {
				t.Fatalf("p = %.6g, want %.6g", got, tt.want)
			}
		})
	}
	if p := UpperTail(3); math.Abs(p-0.0013499) > 1e-6 {
		t.Fatalf("UpperTail(3) = %v", p)
	}
}

// The exact test needs more evidence than the z-test from a small canary
// against a quiet control, and halts once that evidence exists.
func TestEvaluateSmallCanaryUsesExactTest(t *testing.T) {
	quietControl := CohortStats{Devices: 149, Errors: 300, Ops: 22000}
	two := Evaluate(HealthSample{Treatment: CohortStats{Devices: 29, CrashLooping: 2, Errors: 60, Ops: 4000}, Control: quietControl}, DefaultGate())
	if two.Breach {
		t.Fatalf("2/29 vs 0/149 should not halt (exact p=0.026): %+v", two.Metrics[0])
	}
	if two.Metrics[0].Z < 3 {
		t.Fatalf("expected the z-test alone to have halted here; z=%.2f", two.Metrics[0].Z)
	}
	four := Evaluate(HealthSample{Treatment: CohortStats{Devices: 29, CrashLooping: 4, Errors: 60, Ops: 4000}, Control: quietControl}, DefaultGate())
	if !four.Breach || four.Metrics[0].Rule != "regression" {
		t.Fatalf("4/29 vs 0/149 should halt as a regression: %+v", four.Metrics[0])
	}
}
