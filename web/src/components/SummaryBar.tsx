import type { Summary } from "../lib/types";
import { Badge } from "./confluence/badge";
import { useOperator } from "../state/operator";

function Stat({ label, value, tone, onClick }: { label: string; value: string | number; tone?: "warning" | "danger" | "success" | "info"; onClick?: () => void }) {
  const color = tone === "warning" ? "text-warning" : tone === "danger" ? "text-danger" : tone === "success" ? "text-success" : tone === "info" ? "text-info" : "text-ink";
  const body = (
    <>
      <div className={`text-[20px] font-semibold leading-6 tabular-nums ${color}`}>{value}</div>
      <div className="text-[11px] uppercase tracking-wide text-muted">{label}</div>
    </>
  );
  return onClick ? (
    <button type="button" onClick={onClick} className="min-w-[88px] rounded-md px-2 py-1 text-left hover:bg-subtle" data-stat={label}>
      {body}
    </button>
  ) : (
    <div className="min-w-[88px] px-2 py-1" data-stat={label}>
      {body}
    </div>
  );
}

export function SummaryBar({ s }: { s: Summary }) {
  const op = useOperator();
  return (
    <section aria-label="Operational summary" className="flex flex-wrap items-center gap-x-2 gap-y-1 rounded-lg bg-surface px-2 py-1.5 shadow-[0_0_0_0.5px_var(--aui-border)]">
      <Stat label="Active" value={s.tasksActive} tone="info" onClick={() => op.goto("board")} />
      <Stat label="Parked" value={s.tasksParked} onClick={() => op.goto("board")} />
      <Stat label="Decisions" value={s.openDecisions} tone={s.openDecisions > 0 ? "warning" : undefined} onClick={() => op.goto("inbox")} />
      <Stat label="Blockers" value={s.openBlockers} tone={s.openBlockers > 0 ? "danger" : undefined} />
      <Stat label="Delivery uncertain" value={s.deliveryUncertainCount} tone={s.deliveryUncertainCount > 0 ? "warning" : undefined} onClick={() => op.goto("alerts")} />
      <Stat label="Hosts online" value={s.hostsOnline} tone="success" onClick={() => op.goto("hosts")} />
      <Stat label="Hosts degraded" value={s.hostsDegraded} tone={s.hostsDegraded > 0 ? "danger" : undefined} onClick={() => op.goto("hosts")} />
      <Stat label="Slots" value={`${s.slotsUsed}/${s.slotsCapacity}`} tone={s.slotsCapacity > 0 && s.slotsUsed >= s.slotsCapacity ? "warning" : undefined} />
      <div className="ml-auto pr-2">
        <Badge tone="neutral">{s.tasksArchivedRecent} archived recently</Badge>
      </div>
    </section>
  );
}
