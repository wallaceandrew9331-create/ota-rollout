import { useState } from "react";
import { api } from "../api";

const presets: Record<string, number[]> = {
  "1 → 10 → 50 → 100%": [1, 10, 50, 100],
  "5 → 25 → 100%": [5, 25, 100],
  "10 → 100%": [10, 100],
};

/** Versions the simulator knows about. 2.x builds are deliberately bad. */
const suggestions = ["1.1.0", "1.2.0", "2.0.0", "2.1.0", "2.2.0"];

export function NewRollout({ disabled, onCreated }: { disabled: boolean; onCreated: (id: number) => void }) {
  const [version, setVersion] = useState("1.1.0");
  const [preset, setPreset] = useState(Object.keys(presets)[0]);
  const [soak, setSoak] = useState(45);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError("");
    try {
      const r = await api.create({ target_version: version, waves: presets[preset], soak_seconds: soak });
      onCreated(r.id);
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="new-rollout" onSubmit={submit}>
      <div className="panel-title">New rollout</div>
      <label>
        Target firmware
        <input list="versions" value={version} onChange={(e) => setVersion(e.target.value)} required />
        <datalist id="versions">
          {suggestions.map((v) => (
            <option key={v} value={v} />
          ))}
        </datalist>
      </label>
      <label>
        Waves
        <select value={preset} onChange={(e) => setPreset(e.target.value)}>
          {Object.keys(presets).map((p) => (
            <option key={p}>{p}</option>
          ))}
        </select>
      </label>
      <label>
        Soak per wave (s)
        <input type="number" min={5} max={3600} value={soak} onChange={(e) => setSoak(Number(e.target.value))} />
      </label>
      <button type="submit" disabled={disabled || busy}>
        {disabled ? "A rollout is active" : busy ? "Creating…" : "Start rollout"}
      </button>
      {error && <p className="error">{error}</p>}
      <p className="hint">Bad builds in the simulator: 2.0.0 reboot-loops on hw rev B, 2.1.0 bricks 15%, 2.2.0 errors 12%.</p>
    </form>
  );
}
