import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render, screen, within } from "@testing-library/react";
import type { GateConfig, RolloutDetail, RolloutEvent, Verdict, Wave } from "./api";
import { EventLog } from "./components/EventLog";
import { HealthTable } from "./components/HealthTable";
import { WaveTimeline } from "./components/WaveTimeline";

afterEach(cleanup);

const gate: GateConfig = {
  z_crit: 3,
  min_devices: 10,
  crash_loop_reboots: 2,
  install_fail_max: 0.1,
  crash_loop: { min_delta: 0.05, ceiling: 0.25 },
  lost_contact: { min_delta: 0.03, ceiling: 0.2 },
  error_rate: { min_delta: 0.02, ceiling: 0.2 },
};

const counts = { pending: 0, assigned: 0, installed: 0, rolling_back: 0, rolled_back: 0 };
const wave = (idx: number, percent: number, devices: number, state: Wave["state"], extra: Partial<Wave> = {}): Wave => ({
  idx, percent, devices, state, holdout: false, counts: { ...counts }, ...extra,
});

function rollout(waves: Wave[], current?: number): RolloutDetail {
  return {
    id: 7, target_version: "2.0.0", state: "running", created_at: "2026-11-11T12:00:00Z",
    now: "2026-11-11T12:01:00Z", devices: 3000, rev: 3, gate,
    timing: { soak_s: 45, install_timeout_s: 45, lost_after_s: 15, rollback_timeout_s: 120, deploy_quorum: 0.97 },
    waves, current_wave: current, next_action: "none", grid: "",
  };
}

describe("WaveTimeline", () => {
  it("shows progress and phase for each wave", () => {
    const r = rollout(
      [
        wave(0, 1, 29, "passed"),
        wave(1, 10, 256, "soaking", { soak_started_at: "2026-11-11T12:00:40Z", counts: { ...counts, installed: 250, assigned: 6 } }),
        wave(2, 50, 1140, "pending"),
        wave(3, 100, 150, "pending", { holdout: true }),
      ],
      1,
    );
    render(<WaveTimeline rollout={r} />);
    expect(within(screen.getByTestId("wave-0")).getByRole("progressbar").getAttribute("aria-valuenow")).toBe("100");
    const soaking = screen.getByTestId("wave-1");
    expect(soaking.className).toContain("current");
    expect(within(soaking).getByRole("progressbar").getAttribute("aria-valuenow")).toBe("98");
    expect(within(soaking).getByText("soak 20s / 45s")).toBeTruthy();
    expect(within(screen.getByTestId("wave-3")).getByText("Holdout")).toBeTruthy();
  });

  it("marks a failed wave as halted", () => {
    render(<WaveTimeline rollout={rollout([wave(0, 1, 29, "failed", { counts: { ...counts, rolling_back: 29 } })])} />);
    const w = screen.getByTestId("wave-0");
    expect(w.className).toContain("wave-failed");
    expect(within(w).getByText("halted")).toBeTruthy();
  });
});

describe("HealthTable", () => {
  const verdict: Verdict = {
    breach: true,
    reason: "crash_loop 31.0% reached ceiling",
    metrics: [
      { name: "crash_loop", treatment: 0.31, control: 0.007, delta: 0.303, z: 7.9, p: 2e-7, breached: true, rule: "ceiling" },
      { name: "lost_contact", treatment: 0.035, control: 0.013, delta: 0.022, z: 0.9, p: 0.18, breached: false },
      { name: "error_rate", treatment: 0.011, control: 0.01, delta: 0.001, z: 0.4, p: 0.34, breached: false },
    ],
  };

  it("flags the breached metric and the one to watch", () => {
    render(<HealthTable title="Live gate" verdict={verdict} gate={gate} />);
    const crash = screen.getByTestId("metric-crash_loop");
    expect(crash.className).toContain("status-breach");
    expect(within(crash).getByText("ceiling")).toBeTruthy();
    expect(within(crash).getByText("31.0%")).toBeTruthy();
    expect(within(crash).getByText("<1e-6")).toBeTruthy();
    expect(within(crash).getByText(/p≤1\.3e-3/)).toBeTruthy();
    expect(within(crash).getByTitle("ceiling 25%")).toBeTruthy();
    // 2.2pp worse than control is more than half the 3pp minimum effect.
    expect(screen.getByTestId("metric-lost_contact").className).toContain("status-watch");
    expect(screen.getByTestId("metric-error_rate").className).toContain("status-ok");
  });
});

describe("EventLog", () => {
  it("lists newest first and highlights halts", () => {
    const events: RolloutEvent[] = [
      { id: 1, at: "2026-11-11T12:00:00Z", kind: "created", actor: "dashboard", message: "rollout to 2.0.0" },
      { id: 2, wave: 0, at: "2026-11-11T12:00:01Z", kind: "wave_started", actor: "controller-0", message: "wave 0: 29 devices" },
      { id: 3, wave: 0, at: "2026-11-11T12:00:30Z", kind: "halted", actor: "controller-0", message: "halted: crash_loop" },
    ];
    render(<EventLog events={events} />);
    const items = screen.getAllByRole("listitem");
    expect(items).toHaveLength(3);
    expect(items[0].textContent).toContain("halted: crash_loop");
    expect(items[0].className).toContain("important");
    expect(items[2].textContent).toContain("rollout to 2.0.0");
  });

  it("handles an empty log", () => {
    render(<EventLog events={[]} />);
    expect(screen.getByText("No events yet.")).toBeTruthy();
  });
});
