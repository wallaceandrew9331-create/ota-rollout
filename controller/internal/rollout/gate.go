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
	// ZCrit is the significance threshold, expressed as a one-sided z score
	// (3.0 ≈ p 0.00135). Small samples are tested exactly; see PValue.
	ZCrit            float64      `json:"z_crit"`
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
	P         float64 `json:"p"` // one-sided p-value that treatment is worse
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
// difference is unlikely to be noise (p at most the normal tail beyond ZCrit).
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
	r.P = PValue(x1, n1, x2, n2)
	switch {
	case r.Treatment >= m.Ceiling:
		r.Breached, r.Rule = true, "ceiling"
	case n2 > 0 && n1 >= int64(g.MinDevices) && r.Delta >= m.MinDelta && r.P <= UpperTail(g.ZCrit):
		r.Breached, r.Rule = true, "regression"
	}
	return r
}

func describe(r MetricResult) string {
	if r.Rule == "ceiling" {
		return fmt.Sprintf("%s %.1f%% reached ceiling", r.Name, 100*r.Treatment)
	}
	return fmt.Sprintf("%s %.1f%% vs control %.1f%% (p=%.2g)", r.Name, 100*r.Treatment, 100*r.Control, r.P)
}

// UpperTail is P(Z >= z) for a standard normal.
func UpperTail(z float64) float64 { return 0.5 * math.Erfc(z/math.Sqrt2) }

// PValue is the one-sided p-value for "proportion 1 is larger than
// proportion 2". When every expected cell count is at least 5 it uses the
// normal approximation; otherwise Fisher's exact test. A 29-device canary
// against a quiet control is exactly where the approximation breaks: 2/29 vs
// 0/149 gives z = 3.2 (p ≈ 0.0006) but an exact p of 0.026.
func PValue(x1, n1, x2, n2 int64) float64 {
	if n1 <= 0 || n2 <= 0 {
		return 1
	}
	n, k := n1+n2, x1+x2
	minExpected := math.Min(
		math.Min(float64(k)*float64(n1), float64(k)*float64(n2)),
		math.Min(float64(n-k)*float64(n1), float64(n-k)*float64(n2)),
	) / float64(n)
	if minExpected >= 5 {
		return UpperTail(TwoProportionZ(x1, n1, x2, n2))
	}
	return FisherUpper(x1, n1, x2, n2)
}

// FisherUpper is the one-sided Fisher exact p-value P(X >= x1), where X is
// hypergeometric: n1 draws from n1+n2 items of which x1+x2 are "successes".
func FisherUpper(x1, n1, x2, n2 int64) float64 {
	n, k := n1+n2, x1+x2
	logDenom := logChoose(n, n1)
	p := 0.0
	for i := x1; i <= min(k, n1); i++ {
		p += math.Exp(logChoose(k, i) + logChoose(n-k, n1-i) - logDenom)
	}
	return math.Min(1, p)
}

func logChoose(n, k int64) float64 {
	if k < 0 || k > n {
		return math.Inf(-1)
	}
	a, _ := math.Lgamma(float64(n + 1))
	b, _ := math.Lgamma(float64(k + 1))
	c, _ := math.Lgamma(float64(n - k + 1))
	return a - b - c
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
