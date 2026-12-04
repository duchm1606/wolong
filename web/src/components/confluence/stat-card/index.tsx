/* Adapted from Affect UI (components/stat-card-clean.tsx), MIT. See /catalog/AFFECTUI-LICENSE.txt. */
"use client";

import "./index.css";

import { useEffect, useRef, useState, type AnchorHTMLAttributes, type ButtonHTMLAttributes, type CSSProperties, type ReactNode } from "react";
import { TrendChart } from "../trend-chart";

/*
 * Stat Card – one number, its change and a small chart. The number rolls up on first view and on
 * every change, while screen readers always hear the final value and the change in words.
 */

export type StatCardProps = {
  /** What the number is */
  label?: string;
  /** A number rolls when it changes and is shown through format; a string is shown as it is */
  value?: number | string;
  /** Formats a number value */
  format?: (n: number) => string;
  /** Change in percent against the period before – colored text with an arrow */
  change?: number;
  /** Formats the change; gets the absolute value */
  changeFormat?: (n: number) => string;
  /** Quiet text after the change, e.g. "vs last week" */
  changeLabel?: string;
  /** A rise is bad news – red – and a fall good news – green */
  lowerIsBetter?: boolean;
  /** A 16px icon before the label */
  icon?: ReactNode;
  /** Any chart – a Trend Chart sparkline fits exactly */
  chart?: ReactNode;
  /** The chart below the number or to its right */
  layout?: "stacked" | "inline";
  /** The card's last row */
  footer?: ReactNode;
  /** Placeholders instead of number, change and chart – the card keeps its size */
  loading?: boolean;
  /** Makes the whole card a link */
  href?: string;
  /** Makes the whole card a button */
  onClick?: () => void;
  /** Extra attributes for the link or button */
  hitProps?: AnchorHTMLAttributes<HTMLAnchorElement> & ButtonHTMLAttributes<HTMLButtonElement>;
  /** A small control in the top right corner; stays clickable on a link card */
  action?: ReactNode;
  /** One card of a set is picked: false fades the card's content */
  selected?: boolean;
  className?: string;
  style?: CSSProperties;
};

const defaultFormat = (n: number) => {
  const abs = Math.abs(n);
  if (abs >= 1e9) return `${(n / 1e9).toFixed(2)}B`;
  if (abs >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
  if (abs >= 1e4) return `${Math.round(n / 1e3)}k`;
  return Math.round(n).toLocaleString("en-US");
};
const defaultChangeFormat = (n: number) => `${n.toFixed(1)}%`;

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

/** A number that eases to its new value, unless the person asked for reduced motion. */
function RollingNumber({ value, format }: { value: number; format: (n: number) => string }) {
  const reduced = useReducedMotion();
  const [animated, setAnimated] = useState(0);
  const last = useRef(0);
  useEffect(() => {
    if (!Number.isFinite(value) || reduced) {
      if (reduced) last.current = value;
      return;
    }
    const from = last.current;
    const start = performance.now();
    let frame = 0;
    const tick = (now: number) => {
      const t = Math.min(1, (now - start) / 720);
      setAnimated(from + (value - from) * (1 - Math.pow(1 - t, 3)));
      if (t < 1) frame = requestAnimationFrame(tick);
      else last.current = value;
    };
    frame = requestAnimationFrame(tick);
    return () => cancelAnimationFrame(frame);
  }, [value, reduced]);
  const text = format(reduced ? value : animated);
  return (
    <>
      <span aria-hidden="true">{text}</span>
      <span className="ui-statc__sr">{format(value)}</span>
    </>
  );
}

export function StatCard({
  label = "Spend",
  value = 2741,
  format = (n) => (n >= 1000 && n < 1e6 ? `$${(n / 1000).toFixed(1)}k` : defaultFormat(n)),
  change = 16.5,
  changeFormat = defaultChangeFormat,
  changeLabel = "vs last week",
  lowerIsBetter = false,
  icon,
  chart,
  layout = "stacked",
  footer,
  loading = false,
  href,
  onClick,
  hitProps,
  action,
  selected,
  className,
  style,
}: StatCardProps) {
  const numeric = typeof value === "number" && Number.isFinite(value);
  const up = typeof change === "number" && change >= 0;
  const good = lowerIsBetter ? !up : up;
  const hasChange = typeof change === "number" && Number.isFinite(change);
  const shownValue = numeric ? format(value as number) : typeof value === "string" ? value : "";
  const accessible = `${label}: ${shownValue}${hasChange ? `, ${up ? "up" : "down"} ${changeFormat(Math.abs(change as number))}${changeLabel ? ` ${changeLabel}` : ""}` : ""}`;

  const visual = (
    <>
      <div className="ui-statc__body">
        <div className="ui-statc__text">
          {action && <span className="ui-statc__action">{action}</span>}
          <p className="ui-statc__label" title={label}>
            <span>
              {icon && <span className="ui-statc__icon" aria-hidden="true">{icon}</span>}
              <span>{label}</span>
            </span>
          </p>
          <p className="ui-statc__value">
            {loading ? (
              <span className="ui-statc__skel ui-statc__skel--value" aria-hidden="true" />
            ) : numeric ? (
              <RollingNumber value={value as number} format={format} />
            ) : (
              <>
                <span aria-hidden="true">{shownValue}</span>
                <span className="ui-statc__sr">{shownValue}</span>
              </>
            )}
          </p>
          {(hasChange || loading) && (
            <p className="ui-statc__meta">
              {loading ? (
                <span className="ui-statc__skel ui-statc__skel--change" aria-hidden="true" />
              ) : (
                <span className="ui-statc__change" data-good={good ? "" : "no"}>
                  <svg width="8" height="8" viewBox="0 0 8 8" aria-hidden="true">
                    <path d={up ? "M4 1.2 7.2 6.4H.8L4 1.2Z" : "M4 6.8 .8 1.6h6.4L4 6.8Z"} fill="currentColor" />
                  </svg>
                  <span aria-hidden="true">{changeFormat(Math.abs(change as number))}</span>
                  <span className="ui-statc__sr">{`${up ? "up" : "down"} ${changeFormat(Math.abs(change as number))}${changeLabel ? ` ${changeLabel}` : ""}`}</span>
                </span>
              )}
              {changeLabel && <span className="ui-statc__vs" title={changeLabel} aria-hidden="true">{changeLabel}</span>}
            </p>
          )}
        </div>
        <div className="ui-statc__chart">
          {loading ? (
            <span className="ui-statc__skel ui-statc__skel--chart" aria-hidden="true" />
          ) : (
            (chart ?? (
              <TrendChart
                variant="sparkline"
                label={`${label} per day`}
                labels={["Mar 3", "Mar 4", "Mar 5", "Mar 6", "Mar 7", "Mar 8", "Mar 9"]}
                series={[{ label, values: [435, 412, 470, 398, 510, 487, 560] }]}
                format={(n) => `$${Math.round(n)}`}
              />
            ))
          )}
        </div>
      </div>
      {footer && <div className="ui-statc__footer">{footer}</div>}
    </>
  );

  return (
    <div
      className={["ui-statc", className].filter(Boolean).join(" ")}
      data-layout={layout}
      data-link={href || onClick ? "" : undefined}
      data-dim={selected === false || undefined}
      aria-busy={loading || undefined}
      style={style}
    >
      {href ? (
        <a className="ui-statc__hit" href={href} aria-label={accessible} {...hitProps} />
      ) : onClick ? (
        <button type="button" className="ui-statc__hit" aria-label={accessible} onClick={onClick} {...hitProps} />
      ) : null}
      {visual}
    </div>
  );
}
