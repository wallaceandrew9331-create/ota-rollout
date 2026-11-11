import { useCallback, useEffect, useState } from "react";
import { api, type Fleet, type RolloutDetail, type RolloutEvent, type RolloutSummary } from "./api";
import { EventLog } from "./components/EventLog";
import { FleetGrid } from "./components/FleetGrid";
import { HealthTable } from "./components/HealthTable";
import { NewRollout } from "./components/NewRollout";
import { WaveTimeline } from "./components/WaveTimeline";
import { elapsed } from "./format";

const POLL_MS = 1000;
const active = (s: string) => s === "running" || s === "paused" || s === "rolling_back";

export default function App() {
  const [fleet, setFleet] = useState<Fleet>();
  const [rollouts, setRollouts] = useState<RolloutSummary[]>([]);
  const [selected, setSelected] = useState<number>();
  const [detail, setDetail] = useState<RolloutDetail>();
  const [events, setEvents] = useState<RolloutEvent[]>([]);
  const [error, setError] = useState("");

  const refresh = useCallback(async () => {
    try {
      const [f, rs] = await Promise.all([api.fleet(), api.rollouts()]);
      setFleet(f);
      setRollouts(rs);
      const id = selected ?? rs[0]?.id;
      if (id !== undefined) {
        const [d, es] = await Promise.all([api.rollout(id), api.events(id)]);
        setDetail(d);
        setEvents(es);
      }
      setError("");
    } catch (e) {
      setError((e as Error).message);
    }
  }, [selected]);

  useEffect(() => {
    refresh();
    const t = setInterval(refresh, POLL_MS);
    return () => clearInterval(t);
  }, [refresh]);

  const anyActive = rollouts.some((r) => active(r.state));

  async function command(cmd: "pause" | "resume" | "abort") {
    if (!detail) return;
    if (cmd === "abort" && !confirm(`Abort rollout #${detail.id} and roll back every updated device?`)) return;
    try {
      setDetail(await api.command(detail.id, cmd));
    } catch (e) {
      setError((e as Error).message);
    }
  }

  return (
    <div className="app">
      <header>
        <h1>OTA Rollout</h1>
        {fleet && (
          <div className="fleet-summary">
            <span>
              <b>{fleet.online.toLocaleString()}</b> / {fleet.total.toLocaleString()} devices online
            </span>
            {fleet.versions.map((v) => (
              <span key={v.version} className="version-chip">
                {v.version} <b>{v.devices.toLocaleString()}</b>
              </span>
            ))}
            {fleet.leader && (
              <span className="leader" title={`leader since ${new Date(fleet.leader.acquired_at).toLocaleTimeString()}`}>
                leader <b>{fleet.leader.identity}</b>
              </span>
            )}
          </div>
        )}
      </header>
      {error && <div className="banner error">{error}</div>}

      <main>
        <aside>
          <NewRollout disabled={anyActive} onCreated={(id) => setSelected(id)} />
          <div className="panel-title">Rollouts</div>
          <ul className="rollout-list">
            {rollouts.map((r) => (
              <li key={r.id}>
                <button
                  className={`rollout-item${detail?.id === r.id ? " selected" : ""}`}
                  onClick={() => setSelected(r.id)}
                >
                  <span>
                    #{r.id} → <b>{r.target_version}</b>
                  </span>
                  <span className={`state state-${r.state}`}>{r.state.replace("_", " ")}</span>
                </button>
              </li>
            ))}
          </ul>
        </aside>

        {detail ? (
          <section className="detail">
            <div className="detail-head">
              <h2>
                Rollout #{detail.id} → {detail.target_version}{" "}
                <span className={`state state-${detail.state}`}>{detail.state.replace("_", " ")}</span>
              </h2>
              <div className="controls">
                {detail.state === "running" && <button onClick={() => command("pause")}>Pause</button>}
                {detail.state === "paused" && <button onClick={() => command("resume")}>Resume</button>}
                {(detail.state === "running" || detail.state === "paused") && (
                  <button className="danger" onClick={() => command("abort")}>
                    Abort &amp; roll back
                  </button>
                )}
              </div>
            </div>
            {detail.halt_reason && (
              <div className="banner halt">
                <b>Halted:</b> {detail.halt_reason}
                {detail.rollback && (
                  <span>
                    {" "}
                    — rollback {detail.rollback.recovered}/{detail.rollback.total} recovered
                    {detail.rollback.unreachable > 0 && `, ${detail.rollback.unreachable} unreachable`}
                    {detail.rollback.reachable > 0 &&
                      `, ${detail.rollback.reachable} ${detail.state === "rolling_back" ? "pending" : "still rolling back"}`}
                  </span>
                )}
              </div>
            )}
            <p className="muted">
              {detail.devices.toLocaleString()} devices · started {elapsed(detail.created_at, detail.now)} ago
              {detail.deploy &&
                ` · installing: ${detail.deploy.installed}/${detail.deploy.assigned} done, ${detail.deploy.pending} pending, ${detail.deploy.failed} failed, ${detail.deploy.unreached} unreached`}
            </p>
            <WaveTimeline rollout={detail} />
            <div className="detail-body">
              <div>
                <div className="panel-title">Fleet</div>
                <FleetGrid grid={detail.grid} />
              </div>
              <div>
                {detail.live_verdict && (
                  <HealthTable
                    title={`Live gate · wave ${detail.current_wave}`}
                    verdict={detail.live_verdict}
                    gate={detail.gate}
                    cohorts={detail.health}
                  />
                )}
                {detail.waves
                  .filter((w) => w.verdict)
                  .reverse()
                  .map((w) => (
                    <HealthTable
                      key={w.idx}
                      title={`Wave ${w.idx} (${w.percent}%) — ${w.state === "failed" ? "failed gate" : "passed gate"}`}
                      verdict={w.verdict!}
                      gate={detail.gate}
                    />
                  ))}
              </div>
            </div>
            <div className="panel-title">Event log</div>
            <EventLog events={events} />
          </section>
        ) : (
          <section className="detail empty">
            <p>No rollouts yet. Start one on the left — try 1.1.0 (good) or 2.0.0 (reboot loops on hw rev B).</p>
          </section>
        )}
      </main>
    </div>
  );
}
