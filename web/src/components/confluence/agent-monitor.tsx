// Adapted from github.com/cavaldos/confluenceUI @ f039dd2 (components/agent-monitor, a bundle reconstruction
// ported from the public affectUI preview). See NOTICE.md.
//
// Wolong changes: rewritten as a readable, strictly typed, presentational card over the same stylesheet and class
// names. The morphing/rolling transitions, the per-step info popover and the built-in Pause/Allow/Decline buttons are
// not carried over: a Wolong monitor shows what the daemon reports (state, live elapsed timer, curated step list)
// and hosts the caller's own controls through `actions`, so only commands the daemon offered (`allowedActions`) can
// ever appear. Every string is plain React text.

import { useEffect, useState, type CSSProperties, type ReactNode } from "react";
import "./agent-monitor.css";

export type MonitorState = "idle" | "running" | "waiting" | "paused" | "finished" | "failed" | "cancelled";
export type MonitorStepState = "running" | "done" | "failed" | "waiting";

export interface MonitorStep {
  id: string;
  label: string;
  state: MonitorStepState;
  /** Right-aligned note, e.g. a clock time. */
  time?: string;
  /** Hover text for the row. */
  title?: string;
}

export interface AgentMonitorProps {
  name: string;
  /** Second line under the name. */
  role?: ReactNode;
  avatar?: ReactNode;
  state: MonitorState;
  /** Overrides the state pill text when the wire has a better word. */
  stateLabel?: string;
  steps: MonitorStep[];
  /** The line in the well: what the agent is doing / waiting for. */
  current?: ReactNode;
  /** Unix ms. With a live state and no `until` the clock keeps ticking. */
  since?: number;
  until?: number;
  /** What the clock measures, shown as its tooltip. */
  sinceTitle?: string;
  /** Rows shown before the list scrolls. */
  maxVisibleSteps?: number;
  /** Extra content between the list and the footer (e.g. a ThinkingState preview). */
  children?: ReactNode;
  /** Footer controls supplied by the caller. */
  actions?: ReactNode;
  className?: string;
}

const STATE_LABEL: Record<MonitorState, string> = {
  idle: "Idle",
  running: "Running",
  waiting: "Needs you",
  paused: "Paused",
  finished: "Finished",
  failed: "Failed",
  cancelled: "Cancelled",
};

export function formatClock(ms: number): string {
  const total = Math.max(0, Math.floor((Number.isFinite(ms) ? ms : 0) / 1000));
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const two = (n: number) => String(n).padStart(2, "0");
  return h ? `${h}:${two(m)}:${two(total % 60)}` : `${m}:${two(total % 60)}`;
}

function Clock({ since, until, title }: { since: number; until?: number; title?: string }) {
  const live = until === undefined;
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!live) return;
    setNow(Date.now());
    const t = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, [live]);
  return (
    <span className="ui-agm__clock" title={title} data-testid="monitor-clock">
      {formatClock((until ?? now) - since)}
    </span>
  );
}

const icon = (path: ReactNode) => (
  <svg width="12" height="12" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    {path}
  </svg>
);
const STEP_ICON: Record<MonitorStepState, ReactNode> = {
  running: icon(<path d="M8 1.75c.4 3.1 1.6 4.4 4.75 4.75-3.15.35-4.35 1.65-4.75 4.75-.4-3.1-1.6-4.4-4.75-4.75C6.4 6.15 7.6 4.85 8 1.75z" />),
  done: icon(<path d="m3.75 8.25 2.75 2.75 5.75-6" />),
  failed: icon(<path d="m5 5 6 6M11 5l-6 6" />),
  waiting: icon(<path d="M7.13 2.5a1 1 0 0 1 1.74 0l5.5 9.75a1 1 0 0 1-.87 1.5H2.5a1 1 0 0 1-.87-1.5zM8 6.25v3M8 11.5v.25" />),
};

const initialsOf = (name: string) =>
  name
    .split(/\s+/)
    .map((w) => Array.from(w.replace(/^[^\p{L}\p{N}]+/u, ""))[0])
    .filter(Boolean)
    .slice(0, 2)
    .join("")
    .toUpperCase();

export function AgentMonitor({ name, role, avatar, state, stateLabel, steps, current, since, until, sinceTitle, maxVisibleSteps = 5, children, actions, className }: AgentMonitorProps) {
  const live = state === "running" || state === "waiting" || state === "paused";
  return (
    <div className={["ui-agm", className].filter(Boolean).join(" ")} data-status={state} data-wolong="">
      <div className="ui-agm__panel">
        <div className="ui-agm__card">
          <div className="ui-agm__top">
            <span className="ui-agm__face" aria-hidden="true">
              {avatar ?? initialsOf(name)}
            </span>
            <span className="ui-agm__who">
              <span className="ui-agm__name" dir="auto" title={name}>
                {name}
              </span>
              {role && <span className="ui-agm__role">{role}</span>}
            </span>
            <span className="ui-agm__state" data-status={state}>
              {stateLabel ?? STATE_LABEL[state]}
            </span>
            {since !== undefined && (live || until !== undefined) && <Clock since={since} until={until} title={sinceTitle} />}
          </div>
          {steps.length > 0 && (
            <div className="ui-agm__strip-wrap" aria-hidden="true">
              <div className="ui-agm__strip">
                {steps.map((s) => (
                  <span key={s.id} className="ui-agm__seg" data-state={s.state} />
                ))}
              </div>
            </div>
          )}
          {current && (
            <div className="ui-agm__well" data-status={state}>
              {state === "waiting" && <span className="ui-agm__flag" aria-hidden="true" />}
              <span className="ui-agm__task" dir="auto">
                {current}
              </span>
            </div>
          )}
          {steps.length > 0 && (
            <ol className="ui-agm__steps" style={{ "--ui-agm-shown": Math.min(steps.length, maxVisibleSteps), listStyle: "none", paddingInlineStart: 0 } as CSSProperties} aria-label={`${name} recent activity`}>
              {steps.map((s) => (
                <li key={s.id} className="ui-agm__step" data-state={s.state} title={s.title}>
                  <span className="ui-agm__step-icon">{STEP_ICON[s.state]}</span>
                  <span className="ui-agm__step-label" dir="auto">
                    {s.label}
                  </span>
                  {s.time && <span className="ui-agm__step-time">{s.time}</span>}
                </li>
              ))}
            </ol>
          )}
          {children}
          {actions && <div className="ui-agm__foot">{actions}</div>}
        </div>
      </div>
    </div>
  );
}

export default AgentMonitor;
