import type { Summary } from "../lib/types";
import { useOperator } from "../state/operator";
import { Kpi } from "./stats/kit";

/** A status dot for a card's label. Color marks state only; the number and the footer carry the meaning. */
function Dot({ tone }: { tone: "warning" | "danger" | "success" | "idle" }) {
  const fill = tone === "warning" ? "var(--wl-viz-needs)" : tone === "danger" ? "var(--wl-viz-blocked)" : tone === "success" ? "var(--wl-viz-done)" : "var(--wl-viz-neutral)";
  return (
    <svg width="16" height="16" viewBox="0 0 16 16" aria-hidden="true">
      <circle cx="8" cy="8" r="4" fill={fill} />
    </svg>
  );
}

const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;

/**
 * The four things an operator checks first, each a card that opens the section behind it: what waits on a
 * human, how much work is in flight, how much seat capacity is in use, and whether outbound delivery is trusted.
 */
export function SummaryBar({ s }: { s: Summary }) {
  const op = useOperator();
  const full = s.slotsCapacity > 0 && s.slotsUsed >= s.slotsCapacity;
  return (
    <section aria-label="Operational summary" className="grid grid-cols-2 gap-3 @2xl:grid-cols-4">
      <div data-stat="decisions" className="grid">
        <Kpi
          label="Open decisions"
          value={s.openDecisions}
          icon={<Dot tone={s.openDecisions > 0 ? "warning" : "idle"} />}
          footer={s.openBlockers > 0 ? `${plural(s.openBlockers, "blocker")} open` : "No blockers"}
          onClick={() => op.goto("inbox")}
        />
      </div>
      <div data-stat="tasks" className="grid">
        <Kpi label="Active tasks" value={s.tasksActive} icon={<Dot tone={s.tasksActive > 0 ? "success" : "idle"} />} footer={`${s.tasksParked} parked · ${s.tasksArchivedRecent} archived recently`} onClick={() => op.goto("board")} />
      </div>
      <div data-stat="capacity" className="grid">
        <Kpi
          label="Seat slots in use"
          value={`${s.slotsUsed}/${s.slotsCapacity || "∞"}`}
          icon={<Dot tone={s.hostsDegraded > 0 ? "danger" : full ? "warning" : s.hostsOnline > 0 ? "success" : "idle"} />}
          footer={`${plural(s.hostsOnline, "host")} online${s.hostsDegraded > 0 ? ` · ${s.hostsDegraded} degraded` : ""}`}
          onClick={() => op.goto("hosts")}
        />
      </div>
      <div data-stat="delivery" className="grid">
        <Kpi
          label="Unconfirmed deliveries"
          value={s.deliveryUncertainCount}
          icon={<Dot tone={s.deliveryUncertainCount > 0 ? "warning" : "idle"} />}
          footer={s.deliveryUncertainCount > 0 ? "Outbound messages without a receipt" : "Every outbound message confirmed"}
          onClick={() => op.goto("alerts")}
        />
      </div>
    </section>
  );
}
