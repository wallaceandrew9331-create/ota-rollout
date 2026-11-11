import { useEffect, useRef } from "react";
import { countGrid, gridColors, gridLegend } from "../format";

const CELL = 5;
const GAP = 1;

/** One cell per device in rollout rank order: the canary is top-left, the
 * holdout bottom-right. Drawn on a canvas so thousands of cells stay cheap. */
export function FleetGrid({ grid }: { grid: string }) {
  const ref = useRef<HTMLCanvasElement>(null);
  const cols = 100;
  const rows = Math.max(1, Math.ceil(grid.length / cols));

  useEffect(() => {
    const ctx = ref.current?.getContext("2d");
    if (!ctx) return;
    ctx.clearRect(0, 0, ctx.canvas.width, ctx.canvas.height);
    for (let i = 0; i < grid.length; i++) {
      ctx.fillStyle = gridColors[grid[i]] ?? "#000";
      ctx.fillRect((i % cols) * (CELL + GAP), Math.floor(i / cols) * (CELL + GAP), CELL, CELL);
    }
  }, [grid]);

  const counts = countGrid(grid);
  return (
    <div className="grid-wrap">
      <canvas
        ref={ref}
        width={cols * (CELL + GAP)}
        height={rows * (CELL + GAP)}
        className="fleet-grid"
        aria-label={`fleet grid of ${grid.length} devices`}
      />
      <ul className="legend">
        {gridLegend.map(([ch, label]) => (
          <li key={ch}>
            <span className="swatch" style={{ background: gridColors[ch] }} />
            {label} <b>{(counts[ch] ?? 0).toLocaleString()}</b>
          </li>
        ))}
      </ul>
    </div>
  );
}
