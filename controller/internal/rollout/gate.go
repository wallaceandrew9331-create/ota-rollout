package rollout

import (
	"fmt"
	"math"
	"strings"
)

// CohortStats are health counters for one cohort over the soak window. Both
// cohorts are measured from the same instant (soak start), so background
// noise — flaky links, the odd random crash — affects them equally.
type CohortStats struct {
	Devices      int   `json:"devices"`
	CrashLooping int   `json:"crash_looping"` // >= CrashLoopReboots unexpected reboots in window
	Lost         int   `json:"lost"`          // no check-in within LostAfter
	Errors       int64 `json:"errors"`
	Ops          int64 `json:"ops"`
}

// HealthSample compares the wave being soaked (treatment) with the holdout
// cohort that is still on the old firmware (control).
type HealthSample struct {
	Treatment CohortStats `json:"treatment"`
	Control   CohortStats `json:"control"`
}

// MetricConfig is the rule for one health metric.
type MetricConfig struct {
	// MinDelta is the smallest treatment-minus-control difference worth
	// halting for. With thousands of devices a trivial difference becomes
	// statistically significant; this keeps the gate about practical harm.
	MinDelta float64 `json:"min_delta"`
	// Ceiling halts unconditionally when the treatment rate reaches it, even
	// with too few devices for a significance test.
	Ceiling float64 `json:"ceiling"`
}

// GateConfig configures the health gate. Zero values are filled from DefaultGate.
type GateConfig struct {
	ZCrit            float64      `json:"z_crit"`             // one-sided z threshold
	MinDevices       int          `json:"min_devices"`        // below this, only ceilings apply
	CrashLoopReboots int          `json:"crash_loop_reboots"` // reboots in window that count as a loop
	InstallFailMax   float64      `json:"install_fail_max"`   // max fraction of a wave that may fail to install
	CrashLoop        MetricConfig `json:"crash_loop"`
	Lost             MetricConfig `json:"lost_contact"`
	ErrorRate        MetricConfig `json:"error_rate"`
}

// DefaultGate returns conservative defaults: halting a good rollout costs a
// delay; passing a bad one costs devices.
func DefaultGate() GateConfig {
	return GateConfig{
		ZCrit:            3.0, // ~0.13% one-sided false-positive rate per test
		MinDevices:       10,
		CrashLoopReboots: 2,
		InstallFailMax:   0.10,
		CrashLoop:        MetricConfig{MinDelta: 0.05, Ceiling: 0.25},
		Lost:             MetricConfig{MinDelta: 0.03, Ceiling: 0.20},
		ErrorRate:        MetricConfig{MinDelta: 0.02, Ceiling: 0.20},
	}
}

// WithDefaults fills unset fields from DefaultGate.
func (g GateConfig) WithDefaults() GateConfig {
	d := DefaultGate()
	if g.ZCrit <= 0 {
		g.ZCrit = d.ZCrit
	}
	if g.MinDevices <= 0 {
		g.MinDevices = d.MinDevices
	}
	if g.CrashLoopReboots <= 0 {
		g.CrashLoopReboots = d.CrashLoopReboots
	}
	if g.InstallFailMax <= 0 {
		g.InstallFailMax = d.InstallFailMax
	}
	fill := func(m *MetricConfig, def MetricConfig) {
		if m.MinDelta <= 0 {
			m.MinDelta = def.MinDelta
		}
		if m.Ceiling <= 0 {
			m.Ceiling = def.Ceiling
		}
	}
	fill(&g.CrashLoop, d.CrashLoop)
	fill(&g.Lost, d.Lost)
	fill(&g.ErrorRate, d.ErrorRate)
	return g
}

// MetricResult is the gate's assessment of one metric.
type MetricResult struct {
	Name      string  `json:"name"`
	Treatment float64 `json:"treatment"`
	Control   float64 `json:"control"`
	Delta     float64 `json:"delta"`
	Z         float64 `json:"z"`
	Breached  bool    `json:"breached"`
	Rule      string  `json:"rule,omitempty"` // "ceiling" or "regression" when breached
}

// Verdict is the gate outcome.
type Verdict struct {
	Breach  bool           `json:"breach"`
	Reason  string         `json:"reason,omitempty"`
	Metrics []MetricResult `json:"metrics"`
}

// Evaluate applies the gate to a health sample. A metric breaches when the
// treatment rate reaches its absolute ceiling, or when it is worse than
// control by at least MinDelta AND the two-proportion z-test says the
// difference is unlikely to be noise (z >= ZCrit).
func Evaluate(h HealthSample, g GateConfig) Verdict {
	g = g.WithDefaults()
	t, c := h.Treatment, h.Control
	results := []MetricResult{
		assess("crash_loop", int64(t.CrashLooping), int64(t.Devices), int64(c.CrashLooping), int64(c.Devices), g.CrashLoop, g),
		assess("lost_contact", int64(t.Lost), int64(t.Devices), int64(c.Lost), int64(c.Devices), g.Lost, g),
		assess("error_rate", t.Errors, t.Ops, c.Errors, c.Ops, g.ErrorRate, g),
	}
	// The error-rate test runs over operations, but the sample-size floor is
	// about devices: one device's ops are not independent evidence.
	if t.Devices < g.MinDevices && results[2].Rule == "regression" {
		results[2].Breached, results[2].Rule = false, ""
	}
	v := Verdict{Metrics: results}
	var reasons []string
	for _, r := range results {
		if r.Breached {
			v.Breach = true
			reasons = append(reasons, describe(r))
		}
	}
	v.Reason = strings.Join(reasons, "; ")
	return v
}

func assess(name string, x1, n1, x2, n2 int64, m MetricConfig, g GateConfig) MetricResult {
	r := MetricResult{Name: name}
	if n1 == 0 {
		return r
	}
	r.Treatment = float64(x1) / float64(n1)
	if n2 > 0 {
		r.Control = float64(x2) / float64(n2)
	}
	r.Delta = r.Treatment - r.Control
	r.Z = TwoProportionZ(x1, n1, x2, n2)
	switch {
	case r.Treatment >= m.Ceiling:
		r.Breached, r.Rule = true, "ceiling"
	case n2 > 0 && n1 >= int64(g.MinDevices) && r.Delta >= m.MinDelta && r.Z >= g.ZCrit:
		r.Breached, r.Rule = true, "regression"
	}
	return r
}

func describe(r MetricResult) string {
	if r.Rule == "ceiling" {
		return fmt.Sprintf("%s %.1f%% reached ceiling", r.Name, 100*r.Treatment)
	}
	return fmt.Sprintf("%s %.1f%% vs control %.1f%% (z=%.1f)", r.Name, 100*r.Treatment, 100*r.Control, r.Z)
}

// TwoProportionZ returns the pooled two-proportion z statistic for
// x1/n1 vs x2/n2 (positive when the first proportion is larger). It returns 0
// when either sample is empty or the pooled proportion is 0 or 1, since then
// both samples are identical.
func TwoProportionZ(x1, n1, x2, n2 int64) float64 {
	if n1 <= 0 || n2 <= 0 {
		return 0
	}
	p1 := float64(x1) / float64(n1)
	p2 := float64(x2) / float64(n2)
	p := float64(x1+x2) / float64(n1+n2)
	se := math.Sqrt(p * (1 - p) * (1/float64(n1) + 1/float64(n2)))
	if se == 0 {
		return 0
	}
	return (p1 - p2) / se
}
