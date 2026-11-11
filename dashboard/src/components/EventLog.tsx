import type { RolloutEvent } from "../api";

const important = new Set(["halted", "rolled_back", "completed", "paused", "resumed"]);

export function EventLog({ events }: { events: RolloutEvent[] }) {
  if (events.length === 0) return <p className="muted">No events yet.</p>;
  return (
    <ul className="events" aria-label="event log">
      {[...events].reverse().map((e) => (
        <li key={e.id} className={`event event-${e.kind}${important.has(e.kind) ? " important" : ""}`}>
          <time dateTime={e.at}>{new Date(e.at).toLocaleTimeString()}</time>
          <span className="event-kind">{e.kind.replace("_", " ")}</span>
          <span className="event-msg">{e.message}</span>
          <span className="event-actor">{e.actor}</span>
        </li>
      ))}
    </ul>
  );
}
