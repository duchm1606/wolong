/* Adapted from Affect UI (components/metering-chart-clean.tsx), MIT. See /catalog/AFFECTUI-LICENSE.txt. */
"use client";

import "./index.css";

import { useEffect, useRef, useState, type CSSProperties, type KeyboardEvent, type PointerEvent, type ReactNode } from "react";

/*
 * Metering Chart – daily bars drifting from blue to lilac, a live bar for today and totals that
 * roll to their new values. The tag opens beside a bar and lists what the day was made of.
 */

export type MeteringPart = { label: string; value: number; logo?: ReactNode };
export type MeteringDay = {
  /** Short date label */
  label: string;
  /** Usage for the day; missing or broken leaves an empty slot */
  value?: number;
  /** What the day was made of, largest first */
  breakdown?: MeteringPart[];
};
export type MeteringTotal = { label: string; value: number; format?: (n: number) => string };

export type MeteringChartProps = {
  /** Heading of the card */
  title?: string;
  /** One entry per day, oldest first */
  data?: MeteringDay[];
  /** Figures under the title that roll to their new values */
  totals?: MeteringTotal[];
  /** The span on the right, e.g. "Sep 1 – Sep 21" */
  period?: string;
  /** The last bar is today and still counting */
  live?: boolean;
  /** Text next to the title; empty for none */
  badge?: string;
  /** Formats the tag and the totals */
  format?: (n: number) => string;
  /** Shorter numbers for the value axis */
  axisFormat?: (n: number) => string;
  /** Colors the bars drift through, left to right */
  colors?: string[];
  /** Color of the live bar */
  accent?: string;
  /** Height of the plot in px */
  height?: number;
  /** Quiet text when there is nothing to draw */
  emptyText?: string;
  /** How many parts the tag lists */
  breakdownLimit?: number;
  /** Label of the folded row */
  otherLabel?: string;
  className?: string;
};

const DEFAULT_COLORS = ["#b9dafa", "#c6d2f5", "#d4cbf3", "#dccff1", "#e8dfec", "#dcdcef", "#d2d7f3"];
const nf = new Intl.NumberFormat("en-US");
const short = (n: number) => (Number.isInteger(n) ? String(n) : n.toFixed(1).replace(/\.0$/, ""));
const compact = (n: number) => {
  const abs = Math.abs(n);
  if (abs >= 1e6) return `${short(n / 1e6)}M`;
  if (abs >= 1000) return `${short(n / 1000)}k`;
  return String(n);
};
const money = (n: number) => `$${nf.format(Math.round(n))}`;

const DEFAULT_DATA: MeteringDay[] = [
  1870, 2290, 2860, 2860, 3230, 2290, 2550, 2700, 2700, 1880, 1080, 3230, 2990, 1730, 2550, 2550, 1880, 2200, 2640, 3110, 726,
].map((value, i) => ({
  label: `Sep ${i + 1}`,
  value,
  breakdown: i === 0
    ? [
        { label: "GitHub", value: 40 },
        { label: "Slack", value: 31.52941 },
        { label: "Notion", value: 15.76476 },
        { label: "Figma", value: 8.29412 },
        { label: "Other", value: 14.41176 },
      ]
    : undefined,
}));
const DEFAULT_TOTALS: MeteringTotal[] = [
  { label: "Total volume", value: 51640, format: money },
  { label: "Total events", value: 37000, format: compact },
];

function useReducedMotion() {
  const [reduced, setReduced] = useState(false);
  useEffect(() => {
    const query = window.matchMedia("(prefers-reduced-motion: reduce)");
    const update = () => setReduced(query.matches);
    update();
    query.addEventListener("change", update);
    return () => query.removeEventListener("change", update);
  }, []);
  return reduced;
}

/** One rAF loop for every rolling figure; skipped entirely under reduced motion. */
function useRoll(target: number, duration = 820) {
  const reduced = useReducedMotion();
  const [animated, setAnimated] = useState(0);
  const from = useRef(0);
  useEffect(() => {
    if (reduced) {
      from.current = target;
      return;
    }
    const start = performance.now();
    const initial = from.current;
    let frame = 0;
    const tick = (now: number) => {
      const t = Math.min(1, (now - start) / duration);
      setAnimated(initial + (target - initial) * (1 - Math.pow(1 - t, 3)));
      if (t < 1) frame = requestAnimationFrame(tick);
      else from.current = target;
    };
    frame = requestAnimationFrame(tick);
    return () => cancelAnimationFrame(frame);
  }, [target, duration, reduced]);
  return reduced ? target : animated;
}

/** Colors drift from one palette stop to the next, left to right. */
function shade(colors: string[], ratio: number) {
  const list = colors.length ? colors : DEFAULT_COLORS;
  if (list.length === 1) return list[0];
  const at = Math.min(Math.max(ratio, 0), 0.9999) * (list.length - 1);
  const i = Math.floor(at);
  const share = Math.round((at - i) * 100);
  return `color-mix(in srgb, ${list[i + 1] ?? list[i]} ${share}%, ${list[i]})`;
}

function niceMax(n: number) {
  if (n <= 0) return 1;
  const power = Math.pow(10, Math.floor(Math.log10(n)));
  const step = n / power;
  const nice = step <= 1 ? 1 : step <= 1.5 ? 1.5 : step <= 2 ? 2 : step <= 2.5 ? 2.5 : step <= 3 ? 3 : step <= 4 ? 4 : step <= 4.5 ? 4.5 : step <= 5 ? 5 : step <= 7.5 ? 7.5 : 10;
  return nice * power;
}

export function MeteringChart({
  title = "API calls",
  data = DEFAULT_DATA,
  totals = DEFAULT_TOTALS,
  period = "Sep 1 – Sep 21",
  live = true,
  badge,
  format = nf.format,
  axisFormat = compact,
  colors = DEFAULT_COLORS,
  accent = "#5e5cff",
  height = 168,
  emptyText = "No usage yet",
  breakdownLimit = 4,
  otherLabel = "Other",
  className,
}: MeteringChartProps) {
  const [active, setActive] = useState<number | null>(null);
  const plot = useRef<HTMLDivElement>(null);
  const days = Array.isArray(data) ? data : [];
  const clean = days.map((d) => (d && Number.isFinite(d.value) ? (d.value as number) : 0));
  const hasData = clean.some((v) => v > 0);
  const top = niceMax(Math.max(...clean, 1) * 1.35);
  const liveIndex = live ? days.length - 1 : -1;
  const badgeText = badge === undefined ? (live ? "Real-time" : "") : badge;

  // At rest the tag exists but is closed; hover, focus or the arrow keys open it.
  const shownIndex = active ?? 0;
  const current = days[shownIndex] ?? null;
  const hasLogos = (current?.breakdown ?? []).some((p) => p.logo);
  const parts = current?.breakdown ?? [];
  const shownParts = parts.slice(0, breakdownLimit);
  const folded = parts.slice(breakdownLimit).reduce((n, p) => n + p.value, 0);
  const partSum = parts.reduce((n, p) => n + p.value, 0) || 1;
  const share = (value: number) => `${(value / partSum * 100).toFixed(4)}%`;

  const move = (event: PointerEvent<HTMLDivElement>) => {
    if (!hasData || !plot.current) return;
    const rect = plot.current.getBoundingClientRect();
    const i = Math.floor(((event.clientX - rect.left) / rect.width) * days.length);
    setActive(Math.min(Math.max(i, 0), days.length - 1));
  };
  const onKey = (event: KeyboardEvent<HTMLDivElement>) => {
    if (!days.length) return;
    let next: number | null = null;
    if (event.key === "ArrowRight") next = Math.min((active ?? -1) + 1, days.length - 1);
    else if (event.key === "ArrowLeft") next = Math.max((active ?? 0) - 1, 0);
    else if (event.key === "Home") next = 0;
    else if (event.key === "End") next = days.length - 1;
    else if (event.key === "Escape") next = null;
    else return;
    event.preventDefault();
    setActive(next);
  };

  const barHeight = (i: number) => Math.min((clean[i] / top) * 100, 100);
  const tagLeft = ((shownIndex + 0.5) / days.length) * 100;
  const ticks = [1, 2 / 3, 1 / 3, 0];

  return (
    <section
      className={["ui-mtrc", className].filter(Boolean).join(" ")}
      style={{ "--ui-mtrc-h": `${height}px`, "--ui-mtrc-accent": accent } as CSSProperties}
      aria-label={title}
    >
      <header className="ui-mtrc__head">
        <div className="ui-mtrc__heading">
          <h3 className="ui-mtrc__title" title={title}>{title}</h3>
          {badgeText && (
            <span className="ui-mtrc__badge" data-live={live || undefined}>
              {live && (
                <svg className="ui-mtrc__spin" width="12" height="12" viewBox="0 0 16 16" aria-hidden="true">
                  <circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" strokeOpacity="0.22" strokeWidth="2" />
                  <path d="M8 2a6 6 0 0 1 6 6" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" />
                </svg>
              )}
              {badgeText}
            </span>
          )}
        </div>
        <span className="ui-mtrc__period">{period}</span>
      </header>

      {totals.length > 0 && (
        <p className="ui-mtrc__totals">
          {totals.map((total, i) => (
            <span key={i} className="ui-mtrc__total">
              <span className="ui-mtrc__total-label">{total.label}</span>
              <TotalRoll value={total.value} format={total.format ?? format} />
            </span>
          ))}
        </p>
      )}

      <div className="ui-mtrc__chart">
        <div className="ui-mtrc__yaxis" aria-hidden="true">
          <b className="ui-mtrc__ysize">{axisFormat(top)}</b>
          {ticks.map((share) => (
            <span key={share} style={{ top: `${(1 - share) * 100}%` }}>{axisFormat(top * share)}</span>
          ))}
        </div>
        <div
          className="ui-mtrc__plot"
          ref={plot}
          role="group"
          tabIndex={hasData ? 0 : undefined}
          aria-label={`${title} per day – use the arrow keys to read the values`}
          data-empty={!hasData || undefined}
          onPointerMove={move}
          onPointerLeave={() => setActive(null)}
          onKeyDown={onKey}
          onBlur={() => setActive(null)}
        >
          {!hasData && <p className="ui-mtrc__empty">{emptyText}</p>}
          {ticks.map((share) => <span key={share} className="ui-mtrc__grid" style={{ top: `${(1 - share) * 100}%` }} />)}
          {days.map((day, i) => {
            const h = barHeight(i);
            const isLive = i === liveIndex;
            const color = isLive ? accent : shade(colors, i / Math.max(1, days.length - 1));
            const showDate = i === 4 || (i > 4 && (i - 4) % 6 === 0);
            return (
              <span key={`${day.label}-${i}`} className="ui-mtrc__slot" aria-hidden="true">
                <span
                  className="ui-mtrc__bar"
                  data-live={isLive || undefined}
                  data-dim={active !== null && active !== i || undefined}
                  style={{
                    height: `${h}%`,
                    "--ui-mtrc-c": color,
                    animationDelay: `${i * 28}ms`,
                  } as CSSProperties}
                />
                {showDate && <span className="ui-mtrc__date" data-odd={(i - 4) % 12 === 6 || undefined}>{day.label}</span>}
              </span>
            );
          })}
          {hasData && current && (
            <div
              className="ui-mtrc__tag"
              data-wide={parts.length > 0 || undefined}
              data-open={active !== null ? "" : undefined}
              role="status"
              aria-live="polite"
              style={{
                left: active !== null ? `calc(${tagLeft}% + 14px)` : "25px",
                top: "16px",
                "--ui-mtrc-c": shownIndex === liveIndex ? accent : shade(colors, shownIndex / Math.max(1, days.length - 1)),
              } as CSSProperties}
            >
              <span className="ui-mtrc__tag-head">
                <b>{format(clean[shownIndex])}</b>
                <span className="ui-mtrc__tag-date">{current.label}</span>
              </span>
              {parts.length > 0 && (
                <span className="ui-mtrc__parts" data-logos={hasLogos || undefined}>
                  {shownParts.map((part, i) => (
                    <span key={i} className="ui-mtrc__part">
                      {part.logo && <span className="ui-mtrc__part-logo" aria-hidden="true">{part.logo}</span>}
                      <span className="ui-mtrc__part-label" title={part.label}>{part.label}</span>
                      <span className="ui-mtrc__part-track" aria-hidden="true">
                        <span style={{ width: share(part.value) }} />
                      </span>
                      <span className="ui-mtrc__part-pct">{Math.round(part.value / partSum * 100)}%</span>
                    </span>
                  ))}
                  {folded > 0 && (
                    <span className="ui-mtrc__part">
                      <span className="ui-mtrc__part-logo" aria-hidden="true"><i /></span>
                      <span className="ui-mtrc__part-label">{otherLabel}</span>
                      <span className="ui-mtrc__part-track" aria-hidden="true"><span style={{ width: share(folded) }} /></span>
                      <span className="ui-mtrc__part-pct">{Math.round(folded / partSum * 100)}%</span>
                    </span>
                  )}
                </span>
              )}
            </div>
          )}
        </div>
      </div>
    </section>
  );
}

function TotalRoll({ value, format }: { value: number; format: (n: number) => string }) {
  const shown = useRoll(value);
  return (
    <>
      <b aria-hidden="true">{format(shown)}</b>
      <span className="ui-mtrc__sr">{format(value)}</span>
    </>
  );
}
