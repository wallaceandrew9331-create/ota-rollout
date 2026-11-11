import type { GateConfig, Verdict, CohortStats } from "../api";
import { fmtP, metricLabel, metricStatus, pct, upperTail } from "../format";

interface Props {
  title: string;
  verdict: Verdict;
  gate: GateConfig;
  cohorts?: { treatment: CohortStats; control: CohortStats };
}

/** Treatment (the wave) vs control (the holdout) for each gated metric. */
export function HealthTable({ title, verdict, gate, cohorts }: Props) {
  return (
    <div className="health">
      <div className="panel-title">
        {title}
        {cohorts && (
          <span className="muted">
            {" "}
            · wave n={cohorts.treatment.devices} vs holdout n={cohorts.control.devices}
          </span>
        )}
      </div>
      <table>
        <thead>
          <tr>
            <th>Metric</th>
            <th>Wave</th>
            <th>Holdout</th>
            <th>Δ</th>
            <th title="one-sided; Fisher exact for small counts">p</th>
            <th title="halts when Δ ≥ min effect and p ≤ α, or the wave reaches the ceiling">Halts at</th>
            <th />
          </tr>
        </thead>
        <tbody>
          {verdict.metrics.map((m) => {
            const status = metricStatus(m, gate);
            const cfg = gate[m.name];
            return (
              <tr key={m.name} className={`status-${status}`} data-testid={`metric-${m.name}`}>
                <td>{metricLabel[m.name]}</td>
                <td>{pct(m.treatment)}</td>
                <td>{pct(m.control)}</td>
                <td>{(m.delta >= 0 ? "+" : "") + pct(m.delta)}</td>
                <td>{fmtP(m.p)}</td>
                <td className="muted rule" title={`ceiling ${pct(cfg.ceiling, 0)}`}>
                  Δ≥{pct(cfg.min_delta, 0)}, p≤{fmtP(upperTail(gate.z_crit))}
                </td>
                <td>
                  <span className={`pill pill-${status}`}>
                    {status === "breach" ? (m.rule === "ceiling" ? "ceiling" : "regression") : status}
                  </span>
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
