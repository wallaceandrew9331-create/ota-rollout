import { describe, expect, it } from "vitest";
import { countGrid, elapsed, fmtP, fmtZ, pct, upperTail, waveProgress } from "./format";
import type { Wave } from "./api";

describe("format", () => {
  it("formats percentages and z scores", () => {
    expect(pct(0.1234)).toBe("12.3%");
    expect(pct(0.05, 0)).toBe("5%");
    expect(fmtZ(3.04)).toBe("+3.0");
    expect(fmtZ(-1.96)).toBe("−2.0");
    expect(fmtZ(Infinity)).toBe("+∞");
    expect(fmtP(0.4567)).toBe("0.46");
    expect(fmtP(0.0013499)).toBe("1.3e-3");
    expect(fmtP(1e-9)).toBe("<1e-6");
    expect(upperTail(3)).toBeCloseTo(0.00135, 5);
    expect(upperTail(0)).toBeCloseTo(0.5, 6);
  });

  it("formats elapsed time", () => {
    expect(elapsed("2026-11-11T12:00:00Z", "2026-11-11T12:00:42Z")).toBe("42s");
    expect(elapsed("2026-11-11T12:00:00Z", "2026-11-11T12:02:05Z")).toBe("2m 5s");
    expect(elapsed(undefined, "2026-11-11T12:00:00Z")).toBe("");
  });

  it("computes wave progress", () => {
    const counts = { pending: 0, assigned: 10, installed: 90, rolling_back: 0, rolled_back: 0 };
    const w = (state: Wave["state"]): Wave => ({ idx: 0, percent: 10, holdout: false, devices: 100, state, counts });
    expect(waveProgress(w("pending"))).toBe(0);
    expect(waveProgress(w("deploying"))).toBe(0.9);
    expect(waveProgress(w("passed"))).toBe(1);
  });

  it("counts grid cells by state", () => {
    expect(countGrid("..iic hh")).toEqual({ ".": 2, i: 2, c: 1, " ": 1, h: 2 });
  });
});
