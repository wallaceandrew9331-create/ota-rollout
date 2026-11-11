// Types mirror the controller's JSON (controller/internal/store/read.go).

export type RolloutState = "running" | "paused" | "rolling_back" | "completed" | "rolled_back";
export type WaveState = "pending" | "deploying" | "soaking" | "passed" | "failed";

export interface MetricResult {
  name: "crash_loop" | "lost_contact" | "error_rate";
  treatment: number;
  control: number;
  delta: number;
  z: number;
  p: number;
  breached: boolean;
  rule?: "ceiling" | "regression";
}

export interface Verdict {
  breach: boolean;
  reason?: string;
  metrics: MetricResult[];
}

export interface CohortStats {
  devices: number;
  crash_looping: number;
  lost: number;
  errors: number;
  ops: number;
}

export interface MetricConfig {
  min_delta: number;
  ceiling: number;
}

export interface GateConfig {
  z_crit: number;
  min_devices: number;
  crash_loop_reboots: number;
  install_fail_max: number;
  crash_loop: MetricConfig;
  lost_contact: MetricConfig;
  error_rate: MetricConfig;
}

export interface WaveCounts {
  pending: number;
  assigned: number;
  installed: number;
  rolling_back: number;
  rolled_back: number;
}

export interface Wave {
  idx: number;
  percent: number;
  holdout: boolean;
  devices: number;
  state: WaveState;
  started_at?: string;
  soak_started_at?: string;
  finished_at?: string;
  verdict?: Verdict;
  counts: WaveCounts;
}

export interface RolloutSummary {
  id: number;
  target_version: string;
  state: RolloutState;
  halt_reason?: string;
  created_at: string;
  finished_at?: string;
  devices: number;
}

export interface RolloutDetail extends RolloutSummary {
  rev: number;
  halted_at?: string;
  gate: GateConfig;
  timing: { soak_s: number; install_timeout_s: number; lost_after_s: number; rollback_timeout_s: number; deploy_quorum: number };
  now: string;
  waves: Wave[];
  current_wave?: number;
  deploy?: { assigned: number; installed: number; pending: number; failed: number; unreached: number };
  health?: { treatment: CohortStats; control: CohortStats };
  live_verdict?: Verdict;
  rollback?: { total: number; recovered: number; reachable: number; unreachable: number };
  next_action: string;
  grid: string;
}

export interface RolloutEvent {
  id: number;
  wave?: number;
  at: string;
  kind: string;
  actor: string;
  message: string;
  details?: unknown;
}

export interface Fleet {
  total: number;
  online: number;
  versions: { version: string; devices: number; online: number }[];
  leader?: { identity: string; acquired_at: string; renewed_at: string };
}

export interface CreateRollout {
  target_version: string;
  waves?: number[];
  soak_seconds?: number;
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    ...init,
    headers: { "Content-Type": "application/json", "X-Actor": "dashboard", ...init?.headers },
  });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error((body as { error?: string }).error ?? res.statusText);
  return body as T;
}

export const api = {
  fleet: () => request<Fleet>("/api/fleet"),
  rollouts: () => request<RolloutSummary[]>("/api/rollouts"),
  rollout: (id: number) => request<RolloutDetail>(`/api/rollouts/${id}`),
  events: (id: number) => request<RolloutEvent[]>(`/api/rollouts/${id}/events`),
  create: (body: CreateRollout) =>
    request<RolloutDetail>("/api/rollouts", { method: "POST", body: JSON.stringify(body) }),
  command: (id: number, cmd: "pause" | "resume" | "abort") =>
    request<RolloutDetail>(`/api/rollouts/${id}/${cmd}`, { method: "POST" }),
};
