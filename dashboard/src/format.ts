import type { GateConfig, MetricResult, Wave } from "./api";

export const pct = (x: number, digits = 1) => `${(100 * x).toFixed(digits)}%`;

export function fmtZ(z: number): string {
  if (!Number.isFinite(z)) return z > 0 ? "+∞" : "−∞";
  return (z >= 0 ? "+" : "−") + Math.abs(z).toFixed(1);
}

export function elapsed(fromIso: string | undefined, nowIso: string): string {
  if (!fromIso) return "";
  const s = Math.max(0, (Date.parse(nowIso) - Date.parse(fromIso)) / 1000);
  if (s < 60) return `${s.toFixed(0)}s`;
  return `${Math.floor(s / 60)}m ${Math.round(s % 60)}s`;
}

/** One-sided p-value, compact. */
export function fmtP(p: number): string {
  if (p >= 0.01) return p.toFixed(2);
  if (p < 1e-6) return "<1e-6";
  return p.toExponential(1);
}

/** Normal upper tail, to show the gate's z threshold as a p-value. */
export function upperTail(z: number): number {
  // Abramowitz-Stegun 7.1.26 erfc approximation; plenty for display.
  const x = z / Math.SQRT2;
  const t = 1 / (1 + 0.3275911 * Math.abs(x));
  const y = t * (0.254829592 + t * (-0.284496736 + t * (1.421413741 + t * (-1.453152027 + t * 1.061405429))));
  const erfc = y * Math.exp(-x * x);
  return 0.5 * (x >= 0 ? erfc : 2 - erfc);
}

export const metricLabel: Record<MetricResult["name"], string> = {
  crash_loop: "Reboot loops",
  lost_contact: "Lost contact",
  error_rate: "Error rate",
};

export type MetricStatus = "ok" | "watch" | "breach";

/** How close a metric is to tripping the gate. "watch" = worse than control
 * by at least half the minimum effect, or within 80% of the ceiling. */
export function metricStatus(m: MetricResult, gate: GateConfig): MetricStatus {
  if (m.breached) return "breach";
  const cfg = gate[m.name];
  if (m.treatment >= 0.8 * cfg.ceiling || m.delta >= cfg.min_delta / 2) return "watch";
  return "ok";
}

/** Progress of a wave in [0,1] for the timeline bar. */
export function waveProgress(w: Wave): number {
  if (w.state === "passed") return 1;
  if (w.devices === 0 || w.state === "pending") return 0;
  const c = w.counts;
  if (w.state === "failed") return (c.installed + c.rolling_back + c.rolled_back) / w.devices;
  return c.installed / w.devices;
}

export const gridColors: Record<string, string> = {
  ".": "#2a3342", // pending, old firmware
  h: "#4b5d7a", // holdout / control
  a: "#d9a441", // assigned, installing
  i: "#3fb27f", // installed
  c: "#e5534b", // crash-looping
  x: "#8b2f2b", // lost contact
  r: "#b07cf0", // rolling back
  b: "#5f8de0", // rolled back
};

export const gridLegend: [string, string][] = [
  [".", "pending"],
  ["h", "holdout (control)"],
  ["a", "installing"],
  ["i", "updated"],
  ["c", "reboot loop"],
  ["x", "lost contact"],
  ["r", "rolling back"],
  ["b", "rolled back"],
];

export function countGrid(grid: string): Record<string, number> {
  const out: Record<string, number> = {};
  for (const ch of grid) out[ch] = (out[ch] ?? 0) + 1;
  return out;
}
