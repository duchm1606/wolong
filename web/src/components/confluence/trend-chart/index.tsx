/* Adapted from Affect UI (components/trend-chart-clean.tsx), MIT. See /catalog/AFFECTUI-LICENSE.txt. */
"use client";

import "./index.css";

import { useId, useRef, useState, type CSSProperties, type KeyboardEvent, type PointerEvent } from "react";

/*
 * Trend Chart – line, area, bars or sparkline from the same values. The chart brings no card of its
 * own, is one focusable stop and can share its highlighted point with other charts through `index`.
 */

export type TrendSeries = {
  /** Name of the series */
  label: string;
  /** One value per label; null leaves a gap */
  values: (number | null)[];
  /** Line or bar color */
  color?: string;
  /** Drawn dashed (line) or faint (bar) – the previous period */
  previous?: boolean;
};

export type TrendChartProps = {
  /** One label per point; first, middle and last are shown on the axis */
  labels?: string[];
  /** Longer labels for the tooltip header */
  tooltipLabels?: string[];
  /** Series to draw */
  series?: TrendSeries[];
  /** How the same data is drawn */
  variant?: "line" | "area" | "bar" | "sparkline";
  /** Formats tooltip values */
  format?: (n: number) => string;
  /** Shorter numbers for the axis */
  axisFormat?: (n: number) => string;
  /** Height of the plot in px */
  height?: number;
  /** Value labels and dates, only dates, or none */
  axis?: boolean | "x";
  /** Show the popover or tag */
  tooltip?: boolean;
  /** Start the value axis at zero; false zooms in around the values */
  zero?: boolean;
  /** Controlled highlighted point */
  index?: number | null;
  /** Called when the pointer or keys move to another point, or leave */
  onIndexChange?: (index: number | null) => void;
  /** Point that stays highlighted while nobody hovers */
  defaultIndex?: number;
  /** Name for screen readers */
  label?: string;
  /** Quiet text in the plot when there are no values, or only zeros */
  emptyText?: string;
  /** Area only: strength of the fill and how far down it fades */
  fill?: { opacity?: number; fade?: number };
  className?: string;
};

const DEFAULT_LABELS = ["Mar 3", "Mar 4", "Mar 5", "Mar 6", "Mar 7", "Mar 8", "Mar 9"];
const DEFAULT_LONG = ["Tue, Mar 3", "Wed, Mar 4", "Thu, Mar 5", "Fri, Mar 6", "Sat, Mar 7", "Sun, Mar 8", "Mon, Mar 9"];
const DEFAULT_SERIES: TrendSeries[] = [
  { label: "This period", values: [435, 412, 365, 403, 334, 317, 420], color: "var(--aui-blue, #0190fe)" },
  { label: "Last period", values: [378, 343, 270, 284, 343, 321, 370], color: "var(--ui-trc-soft)", previous: true },
];
const money = (n: number) => `$${Math.round(n)}`;

const clamp = (n: number, lo: number, hi: number) => Math.min(Math.max(n, lo), hi);
const niceMax = (n: number) => {
  if (n <= 0) return 1;
  const power = Math.pow(10, Math.floor(Math.log10(n)));
  const step = n / power;
  return (step <= 1 ? 1 : step <= 2 ? 2 : step <= 2.5 ? 2.5 : step <= 5 ? 5 : 10) * power;
};

export function TrendChart({
  labels = DEFAULT_LABELS,
  tooltipLabels = DEFAULT_LONG,
  series = DEFAULT_SERIES,
  variant = "line",
  format = money,
  axisFormat,
  height,
  axis = true,
  tooltip = true,
  zero = true,
  index,
  onIndexChange,
  defaultIndex,
  label = "Chart",
  emptyText = "No data yet",
  fill,
  className,
}: TrendChartProps) {
  const uid = useId().replace(/:/g, "");
  const spark = variant === "sparkline";
  const plotH = height ?? (spark ? 40 : 152);
  const showY = !spark && axis === true;
  const showX = !spark && axis !== false;
  const [own, setOwn] = useState<number | null>(typeof defaultIndex === "number" ? defaultIndex : null);
  const [hover, setHover] = useState<number | null>(null);
  const plot = useRef<HTMLDivElement>(null);
  const active = index !== undefined ? index : hover ?? own;

  const lines = Array.isArray(series) ? series.filter((s) => s && Array.isArray(s.values)) : [];
  const count = Math.max(0, ...lines.map((s) => s.values.length));
  const values = lines.flatMap((s) => s.values.filter((v): v is number => typeof v === "number" && Number.isFinite(v)));
  const hasData = count > 1 && values.some((v) => v !== 0);
  const positive = values.filter((v) => v > 0);
  const minValue = positive.length ? Math.min(...positive) : 0;
  const maxValue = Math.max(...values, 1);
  const low = zero || variant === "bar" ? Math.min(0, minValue) : minValue - (maxValue - minValue) * 0.18;
  const high = zero || variant === "bar" ? niceMax(maxValue) : maxValue + (maxValue - minValue) * 0.18;
  const span = high - low || 1;
  const axisFmt = axisFormat ?? format;
  const heads = Array.isArray(tooltipLabels) && tooltipLabels.length === count ? tooltipLabels : labels;

  const x = (i: number) => (count <= 1 ? 50 : (i / (count - 1)) * 100);
  const y = (v: number) => clamp(100 - ((v - low) / span) * 100, 0, 100);

  const choose = (next: number | null) => {
    if (index === undefined) setOwn(next);
    onIndexChange?.(next);
  };
  const move = (event: PointerEvent<HTMLDivElement>) => {
    if (!hasData || !plot.current) return;
    const rect = plot.current.getBoundingClientRect();
    const ratio = clamp((event.clientX - rect.left) / rect.width, 0, 1);
    setHover(Math.round(ratio * (count - 1)));
    if (index !== undefined) onIndexChange?.(Math.round(ratio * (count - 1)));
  };
  const onKey = (event: KeyboardEvent<HTMLDivElement>) => {
    if (!hasData) return;
    const current = active ?? -1;
    let next: number | null = null;
    if (event.key === "ArrowRight") next = clamp(current + 1, 0, count - 1);
    else if (event.key === "ArrowLeft") next = clamp(current - 1, 0, count - 1);
    else if (event.key === "Home") next = 0;
    else if (event.key === "End") next = count - 1;
    else if (event.key === "Escape") next = null;
    else return;
    event.preventDefault();
    setHover(null);
    choose(next);
  };

  const pathFor = (valuesIn: (number | null)[]) => {
    let path = "";
    let pen = false;
    valuesIn.forEach((v, i) => {
      if (typeof v !== "number" || !Number.isFinite(v)) {
        pen = false;
        return;
      }
      path += `${pen ? "L" : "M"}${x(i).toFixed(2)},${y(v).toFixed(2)}`;
      pen = true;
    });
    return path;
  };
  const fillOpacity = fill?.opacity ?? 0.2;
  const fade = clamp(fill?.fade ?? 1, 0, 1) * 100;
  const colorOf = (line: TrendSeries, i: number) => line.color ?? (line.previous ? "var(--ui-trc-soft)" : `var(--ui-trc-c${i % 4})`);

  const ticks = Array.from({ length: count }, (_, i) => i).filter(
    (i) => i === 0 || i === count - 1 || i === Math.floor((count - 1) / 2),
  );
  const side = active !== null && x(active) > 55 ? "left" : "right";
  const nudge = 0;

  return (
    <div
      className={["ui-trc", `ui-trc--${variant}`, className].filter(Boolean).join(" ")}
      style={{ "--ui-trc-h": `${plotH}px` } as CSSProperties}
      data-variant={variant}
      data-axis={showY ? "both" : showX ? "x" : undefined}
    >
      {showY && (
        <div className="ui-trc__yaxis" aria-hidden="true">
          {[1, 0.5, 0].map((share) => <span key={share}>{axisFmt(low + (high - low) * share)}</span>)}
        </div>
      )}
      <div
        className="ui-trc__plot"
        ref={plot}
        role="group"
        tabIndex={hasData ? 0 : undefined}
        aria-label={`${label} – use the arrow keys to read the values`}
        data-empty={!hasData || undefined}
        onPointerMove={move}
        onPointerLeave={() => { setHover(null); if (index !== undefined) onIndexChange?.(null); }}
        onKeyDown={onKey}
        onBlur={() => choose(null)}
      >
        {showY && [1, 0.5, 0].map((share) => (
          <span key={share} className="ui-trc__grid" style={{ top: `${(1 - share) * 100}%` }} data-zero={share === 0 || undefined} />
        ))}
        {!hasData && <p className="ui-trc__empty">{emptyText}</p>}
        {hasData && (variant === "bar" ? (
          <div className="ui-trc__bars" aria-hidden="true">
            {lines.map((line, li) => line.values.map((v, i) => {
              if (typeof v !== "number" || !Number.isFinite(v)) return null;
              const value = Math.max(v, 0);
              const top = y(value);
              const bottom = y(0);
              return (
                <span
                  key={`${li}-${i}`}
                  className="ui-trc__bar"
                  data-previous={line.previous || undefined}
                  data-neg={v < 0 || undefined}
                  style={{
                    left: `${x(i)}%`,
                    top: `${Math.min(top, bottom)}%`,
                    height: `${Math.max(Math.abs(bottom - top), 1)}%`,
                    width: `${clamp(90 / count / Math.max(lines.length, 1), 3, 14)}px`,
                    background: colorOf(line, li),
                    animationDelay: `${i * 30}ms`,
                  } as CSSProperties}
                />
              );
            }))}
          </div>
        ) : (
          <svg className="ui-trc__lines" viewBox="0 0 100 100" preserveAspectRatio="none" aria-hidden="true">
            <defs>
              {lines.map((line, i) => (
                <linearGradient key={i} id={`${uid}-f${i}`} x1="0" y1="0" x2="0" y2="1">
                  <stop offset="0" stopColor={colorOf(line, i)} stopOpacity={fillOpacity} />
                  <stop offset="1" stopColor={colorOf(line, i)} stopOpacity="0" />
                </linearGradient>
              ))}
            </defs>
            {(variant === "area" ? lines : []).map((line, i) => {
              const path = pathFor(line.values);
              if (!path || line.previous) return null;
              return <path key={`f${i}`} className="ui-trc__fill" d={`${path}L100,${fade}L0,${fade}Z`} fill={`url(#${uid}-f${i})`} />;
            })}
            {lines.map((line, i) => {
              const path = pathFor(line.values);
              return path ? (
                <path
                  key={`l${i}`}
                  className="ui-trc__line"
                  d={path}
                  stroke={colorOf(line, i)}
                  data-previous={line.previous || undefined}
                  vectorEffect="non-scaling-stroke"
                  style={{ animationDelay: `${i * 70}ms` } as CSSProperties}
                />
              ) : null;
            })}
          </svg>
        ))}
        {hasData && active !== null && (
          <div className="ui-trc__marker" aria-hidden="true" data-open={active !== null ? "" : undefined}>
            {!spark && <span className="ui-trc__guide" style={{ left: `${x(active)}%` }} />}
            {lines.map((line, i) => {
              const v = line.values[active];
              if (typeof v !== "number" || !Number.isFinite(v)) return null;
              return (
                <span
                  key={i}
                  className="ui-trc__dot"
                  data-previous={line.previous || undefined}
                  style={{ left: `${x(active)}%`, top: `${y(v)}%`, background: colorOf(line, i) }}
                />
              );
            })}
          </div>
        )}
        {hasData && tooltip && active !== null && (spark ? (
          <span
            className="ui-trc__tag"
            data-side={side}
            role="status"
            aria-live="polite"
            style={{ left: `${x(active)}%`, top: `${y(lines[0]?.values[active] ?? 0)}%`, "--ui-trc-nudge": `${nudge}px` } as CSSProperties}
          >
            <b>{format(lines[0]?.values[active] ?? 0)}</b>
            <span>{heads[active] ?? labels[active] ?? ""}</span>
          </span>
        ) : (
          <div
            className="ui-trc__tooltip"
            data-side={side}
            data-open={active !== null ? "" : undefined}
            role="status"
            aria-live="polite"
            style={{ left: `${x(active)}%`, "--ui-trc-nudge": `${nudge}px` } as CSSProperties}
          >
            <p className="ui-trc__date">{heads[active] ?? labels[active] ?? ""}</p>
            <ul>
              {lines.map((line, i) => (
                <li key={i}>
                  <span className="ui-trc__swatch" data-previous={line.previous || undefined} style={{ "--ui-trc-c": colorOf(line, i) } as CSSProperties} />
                  <span className="ui-trc__label">{line.label}</span>
                  <span className="ui-trc__num">{format(line.values[active] ?? 0)}</span>
                </li>
              ))}
            </ul>
          </div>
        ))}
        {hasData && !tooltip && active !== null && (
          <span
            className="ui-trc__point"
            style={{ left: `${x(active)}%`, top: `${y(lines[0]?.values[active] ?? 0)}%`, background: colorOf(lines[0], 0) }}
            aria-hidden="true"
          />
        )}
      </div>
      {showX && (
        <div className="ui-trc__xaxis" aria-hidden="true">
          {ticks.map((i) => (
            <span
              key={i}
              data-edge={i === 0 ? "start" : i === count - 1 ? "end" : undefined}
              data-mid={i === Math.floor((count - 1) / 2) ? "" : undefined}
              style={{ left: `${x(i)}%` }}
            >{heads[i] ?? labels[i] ?? ""}</span>
          ))}
        </div>
      )}
    </div>
  );
}
