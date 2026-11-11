import type { RolloutDetail } from "../api";
import { elapsed, waveProgress } from "../format";

export function WaveTimeline({ rollout }: { rollout: RolloutDetail }) {
  return (
    <ol className="waves" aria-label="waves">
      {rollout.waves.map((w) => {
        const progress = waveProgress(w);
        const isCurrent = rollout.current_wave === w.idx;
        let detail = "";
        if (w.state === "deploying") detail = `installing · ${elapsed(w.started_at, rollout.now)}`;
        if (w.state === "soaking")
          detail = w.holdout
            ? "releasing"
            : `soak ${elapsed(w.soak_started_at, rollout.now)} / ${rollout.timing.soak_s}s`;
        if (w.state === "failed") detail = "halted";
        if (w.state === "passed") detail = w.holdout ? "deployed" : "gate passed";
        return (
          <li key={w.idx} className={`wave wave-${w.state}${isCurrent ? " current" : ""}`} data-testid={`wave-${w.idx}`}>
            <div className="wave-head">
              <span className="wave-name">{w.holdout ? "Holdout" : `${w.percent}%`}</span>
              <span className="wave-state">{w.state}</span>
            </div>
            <div className="bar" role="progressbar" aria-valuenow={Math.round(progress * 100)} aria-valuemin={0} aria-valuemax={100}>
              <div className="bar-fill" style={{ width: `${progress * 100}%` }} />
            </div>
            <div className="wave-foot">
              <span>{w.devices.toLocaleString()} devices</span>
              <span>{detail}</span>
            </div>
          </li>
        );
      })}
    </ol>
  );
}
