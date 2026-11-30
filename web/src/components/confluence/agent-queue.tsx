// Adapted from github.com/cavaldos/confluenceUI @ f039dd2 (components/agent-queue, a bundle reconstruction with an
// absolutely-positioned simulated worker pool, throughput chart and drag/promote controls). See NOTICE.md.
//
// Wolong changes: rewritten as a readable, strictly typed, flow-layout card over the same stylesheet (header, pill,
// stat tiles) plus a small `[data-wolong]` block at the end of agent-queue.css. It shows what the daemon reports and
// nothing is simulated: capacity lanes (a host's seat-slot utilisation) and queued / parked work grouped by why it
// waits. There are no promote / cancel / concurrency controls: Wolong only offers the commands in `allowedActions`,
// and those live on the task cards. Every string is plain React text.

import { useEffect, useState, type ReactNode } from "react";
import "./agent-queue.css";

export type QueueTone = "ok" | "warn" | "error" | "muted";

export interface QueueStat {
  label: string;
  value: ReactNode;
  tone?: QueueTone;
}

/** One capacity lane: a host and how many of its seat slots are in use. */
export interface QueueLane {
  id: string;
  name: string;
  /** The wire status, e.g. "online" / "partitioned". */
  statusLabel: string;
  tone: QueueTone;
  used: number;
  /** 0 means "no limit reported". */
  capacity: number;
  caption?: ReactNode;
}

export interface QueueJob {
  id: string;
  name: string;
  meta?: ReactNode;
  /** Unix ms; renders a live "waiting for" timer. */
  since?: number;
}

export interface QueueGroup {
  id: string;
  label: string;
  tone: QueueTone;
  jobs: QueueJob[];
}

export interface AgentQueueProps {
  title?: string;
  name?: string;
  /** "live" while anything runs, else "idle". */
  state?: "live" | "idle";
  stats: QueueStat[];
  lanes: QueueLane[];
  groups: QueueGroup[];
  onOpenJob?: (jobId: string) => void;
  /** Shown when there is no work in any group. */
  emptyText?: string;
  className?: string;
}

const MAX_PIPS = 16;

function formatSpan(ms: number): string {
  const s = Math.max(0, Math.floor((Number.isFinite(ms) ? ms : 0) / 1000));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${String(s % 60).padStart(2, "0")}s`;
  const h = Math.floor(m / 60);
  return h < 24 ? `${h}h ${String(m % 60).padStart(2, "0")}m` : `${Math.floor(h / 24)}d ${h % 24}h`;
}

function Waiting({ since }: { since: number }) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, []);
  return <span className="ui-agq__num">{formatSpan(now - since)}</span>;
}

function Pips({ used, capacity }: { used: number; capacity: number }) {
  const total = capacity > 0 ? Math.min(capacity, MAX_PIPS) : Math.min(Math.max(used, 1), MAX_PIPS);
  const full = capacity > 0 && used >= capacity;
  return (
    <span className="ui-agq__pips" aria-hidden="true" data-full={full ? "" : undefined}>
      {Array.from({ length: total }, (_, i) => (
        <i key={i} data-busy={i < used ? "" : undefined} />
      ))}
      {capacity > MAX_PIPS && <span className="ui-agq__pips-more">+{capacity - MAX_PIPS}</span>}
    </span>
  );
}

const Mark = () => (
  <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M2.5 4h11M2.5 8h11M2.5 12h6" />
  </svg>
);

export function AgentQueue({ title = "Queue", name, state = "idle", stats, lanes, groups, onOpenJob, emptyText = "Nothing queued or parked", className }: AgentQueueProps) {
  const total = groups.reduce((n, g) => n + g.jobs.length, 0);
  return (
    <div className={["ui-agq", className].filter(Boolean).join(" ")} data-state={state} data-wolong="">
      <header className="ui-agq__head">
        <span className="ui-agq__mark">
          <Mark />
        </span>
        <span className="ui-agq__title" title={title}>
          {title}
        </span>
        {name && <span className="ui-agq__name">{name}</span>}
        <span className="ui-agq__pill" data-status={state}>
          {state === "live" && <span className="ui-agq__pulse" aria-hidden="true" />}
          {state === "live" ? "Live" : "Idle"}
        </span>
      </header>
      <div className="ui-agq__card">
        <dl className="ui-agq__stats">
          {stats.map((s) => (
            <div key={s.label} className="ui-agq__stat" data-kind={s.tone}>
              <dt>{s.label}</dt>
              <dd>{s.value}</dd>
            </div>
          ))}
        </dl>
        <div className="ui-agq__lanes" role="list" aria-label="Capacity by host">
          {lanes.length === 0 && <div className="ui-agq__empty-row">No hosts registered</div>}
          {lanes.map((l) => (
            <div key={l.id} className="ui-agq__lane" role="listitem" data-tone={l.tone}>
              <span className="ui-agq__lane-name" dir="auto" title={l.name}>
                {l.name}
              </span>
              <span className="ui-agq__lane-status">{l.statusLabel}</span>
              <Pips used={l.used} capacity={l.capacity} />
              <span className="ui-agq__lane-use ui-agq__num">
                {l.used}/{l.capacity > 0 ? l.capacity : "∞"} slots
              </span>
              {l.caption && <span className="ui-agq__lane-caption">{l.caption}</span>}
            </div>
          ))}
        </div>
        <div className="ui-agq__queue">
          {total === 0 && <div className="ui-agq__empty-row">{emptyText}</div>}
          {groups
            .filter((g) => g.jobs.length > 0)
            .map((g) => (
              <section key={g.id} className="ui-agq__group" data-tone={g.tone} aria-label={`${g.label}: ${g.jobs.length}`}>
                <h4 className="ui-agq__col-head">
                  <span>{g.label}</span>
                  <b>{g.jobs.length}</b>
                </h4>
                <ul className="ui-agq__chips">
                  {g.jobs.map((j) => (
                    <li key={j.id}>
                      <button type="button" className="ui-agq__chip" onClick={() => onOpenJob?.(j.id)} disabled={!onOpenJob} aria-label={`Open ${j.name}`}>
                        <span className="ui-agq__chip-dot" aria-hidden="true" />
                        <span className="ui-agq__chip-name" dir="auto">
                          {j.name}
                        </span>
                        {j.meta && <span className="ui-agq__chip-meta">{j.meta}</span>}
                        {j.since !== undefined && <Waiting since={j.since} />}
                      </button>
                    </li>
                  ))}
                </ul>
              </section>
            ))}
        </div>
      </div>
    </div>
  );
}

export default AgentQueue;
