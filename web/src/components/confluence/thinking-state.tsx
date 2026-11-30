// Adapted from github.com/cavaldos/confluenceUI @ f039dd2 (components/thinking-state, a bundle reconstruction
// with an auto-advancing demo timeline). See NOTICE.md.
//
// Wolong changes: the steps are DATA (a curated TailView), not a timed script, so the demo timeline is gone and
// the caller says whether the work is still `thinking` or `done`; every source `href` is validated with
// `safeHttpUrl` (http/https only - the upstream rendered `<a href={...}>` unvalidated, so `javascript:` / `data:`
// became clickable); strict types, no `@ts-nocheck`, no innerHTML-style sinks. Labels are rendered as plain React text.

import { useEffect, useState, type ReactNode } from "react";
import { safeHttpUrl } from "../../lib/safe-url";
import "./thinking-state.css";

export interface ThinkingSource {
  label: string;
  /** Linked only when it is a valid http(s) URL; anything else renders as inert text. */
  href?: string;
  tooltip?: string;
  icon?: ReactNode;
}

export type ThinkingStep =
  | { kind: "step"; label: string }
  | { kind: "search"; label: string; activeLabel?: string; sources: ThinkingSource[]; moreSources?: ThinkingSource[] };

export interface ThinkingStateProps {
  steps: ThinkingStep[];
  /** `thinking`: the shimmering live header with an elapsed timer. `done`: the settled "Worked for" header. */
  status?: "thinking" | "done";
  /** Unix ms when the work began (drives the live timer and the settled duration). */
  since?: number;
  /** Unix ms when it ended (settled duration = until - since). */
  until?: number;
  busyLabel?: string;
  doneLabel?: string;
  defaultOpen?: boolean;
  className?: string;
}

const MARK_DELAYS = [0, 120, 240, 120, 240, 360, 240, 360, 480];
const SOURCE_STAGGER = 160;
const MAX_STAGGER = 12;

export function formatDuration(ms: number): string {
  const total = Number.isFinite(ms) ? Math.max(0, Math.floor(ms / 1000)) : 0;
  if (total < 60) return `${total}s`;
  const minutes = Math.floor(total / 60);
  if (minutes < 60) return `${minutes}m ${String(total % 60).padStart(2, "0")}s`;
  const hours = Math.floor(minutes / 60);
  return hours < 24 ? `${hours}h ${String(minutes % 60).padStart(2, "0")}m` : `${Math.floor(hours / 24)}d ${hours % 24}h`;
}

function Elapsed({ since }: { since: number }) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, []);
  return <>{formatDuration(now - since)}</>;
}

function Source({ source, delay }: { source: ThinkingSource; delay: number }) {
  const href = safeHttpUrl(source.href);
  const tip = source.tooltip ?? href?.replace(/^https?:\/\//, "");
  const body = (
    <>
      {source.icon && <span className="ui-thinkc__favicon">{source.icon}</span>}
      <span className="ui-thinkc__source-label" dir="auto" title={tip ? undefined : source.label}>
        {source.label}
      </span>
      {tip && (
        <span className="ui-thinkc__tip" aria-hidden="true">
          {tip}
        </span>
      )}
    </>
  );
  const common = { className: "ui-thinkc__source", "data-count": source.icon ? undefined : true, style: { animationDelay: `${delay}ms` } };
  return href ? (
    <a {...common} href={href} target="_blank" rel="noopener noreferrer nofollow">
      {body}
    </a>
  ) : (
    <span {...common}>{body}</span>
  );
}

const Globe = () => (
  <svg viewBox="0 0 24 24" className="ui-thinkc__globe">
    <path d="M22 12A10 10 0 1 0 12 22" />
    <path d="M20 5.7c-.93.07-2.13.43-2.96 1.5-1.5 1.94-3 2.1-4 1.46-1.5-.97-.24-2.54-2-3.4-1.15-.56-1.31-2.07-.67-3.26" />
    <path d="M2 11c.76.66 1.83 1.27 3.09 1.27 2.6 0 3.12.5 3.12 2.48s0 1.99.52 3.48c.34.97.46 1.94-.22 2.77" />
    <path d="m19.9 19.93 2.1 2.07m-.89-4.95a4.05 4.05 0 1 1-8.11 0 4.05 4.05 0 0 1 8.11 0Z" />
  </svg>
);

export function ThinkingState({ steps, status = "thinking", since, until, busyLabel = "Thinking", doneLabel, defaultOpen = true, className }: ThinkingStateProps) {
  const [open, setOpen] = useState(defaultOpen);
  const [expanded, setExpanded] = useState<ReadonlySet<number>>(() => new Set());
  const done = status === "done";
  const activeIndex = done ? -1 : steps.length - 1;
  const settled = doneLabel ?? (since !== undefined && until !== undefined ? `Worked for ${formatDuration(until - since)}` : "Finished");

  const toggleMore = (index: number) =>
    setExpanded((cur) => {
      const next = new Set(cur);
      if (next.has(index)) next.delete(index);
      else next.add(index);
      return next;
    });

  return (
    <div className={["ui-thinkc", className].filter(Boolean).join(" ")} data-done={done || undefined}>
      <button type="button" className="ui-thinkc__head" aria-expanded={open} onClick={() => setOpen((v) => !v)}>
        <span className="ui-thinkc__mark" aria-hidden="true">
          {MARK_DELAYS.map((d, i) => (
            <i key={i} style={{ animationDelay: `${d}ms` }} />
          ))}
        </span>
        <span className="ui-thinkc__title" key={done ? "done" : "busy"}>
          {done ? (
            settled
          ) : (
            <>
              <span className="ui-thinkc__shimmer" data-text={busyLabel}>
                {busyLabel}
              </span>
              {since !== undefined && (
                <span className="ui-thinkc__time">
                  <Elapsed since={since} />
                </span>
              )}
            </>
          )}
        </span>
        <span className="ui-thinkc__chevron" aria-hidden="true">
          <svg viewBox="0 0 16 16">
            <path d="M4.5 6.25 8 9.75l3.5-3.5" />
          </svg>
        </span>
      </button>
      <div className="ui-thinkc__body" data-open={open}>
        <div className="ui-thinkc__clip">
          <ol className="ui-thinkc__list" aria-live="polite">
            {steps.map((step, index) => {
              const active = index === activeIndex;
              const label = step.kind === "search" && active ? (step.activeLabel ?? step.label) : step.label;
              return (
                <li key={index} className="ui-thinkc__item" data-kind={step.kind} data-active={active || undefined}>
                  <span className="ui-thinkc__node" aria-hidden="true">
                    {step.kind === "search" ? <Globe /> : <span className="ui-thinkc__dot" />}
                  </span>
                  <div className="ui-thinkc__content">
                    <span className={active ? "ui-thinkc__label ui-thinkc__shimmer" : "ui-thinkc__label"} data-text={label} dir="auto">
                      {label}
                    </span>
                    {step.kind === "search" && (
                      <div className="ui-thinkc__sources">
                        {[...step.sources, ...(expanded.has(index) ? (step.moreSources ?? []) : [])].map((source, n) => (
                          <Source key={`${source.label}-${n}`} source={source} delay={120 + Math.min(n, MAX_STAGGER) * SOURCE_STAGGER} />
                        ))}
                        {step.moreSources && step.moreSources.length > 0 && (
                          <button type="button" className="ui-thinkc__source ui-thinkc__more" aria-expanded={expanded.has(index)} onClick={() => toggleMore(index)}>
                            {expanded.has(index) ? "Show less" : `+${step.moreSources.length.toLocaleString("en-US")} more`}
                          </button>
                        )}
                      </div>
                    )}
                  </div>
                </li>
              );
            })}
            {done && (
              <li className="ui-thinkc__item" data-kind="done">
                <span className="ui-thinkc__node" aria-hidden="true">
                  <svg viewBox="0 0 16 16" className="ui-thinkc__check">
                    <circle cx="8" cy="8" r="6.5" />
                    <path d="M5.4 8.3l1.75 1.75L10.7 6.4" />
                  </svg>
                </span>
                <div className="ui-thinkc__content">
                  <span className="ui-thinkc__label" dir="auto">
                    {settled}
                  </span>
                </div>
              </li>
            )}
          </ol>
        </div>
      </div>
    </div>
  );
}

export default ThinkingState;
