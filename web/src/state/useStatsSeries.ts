import { useEffect, useState } from "react";
import type { WolongClient } from "../lib/api";
import type { StatsResponse } from "../lib/types";
import { describeError } from "./operator";

export type StatsWindow = "24h" | "7d" | "30d" | "all";

const HOUR = 3_600_000;
const DAY = 24 * HOUR;

/** How each window is cut into equal buckets for the trend. "all" has no fixed span, so no trend. */
const PLAN: Record<StatsWindow, { span: number; step: number } | null> = {
  "24h": { span: DAY, step: 2 * HOUR },
  "7d": { span: 7 * DAY, step: DAY },
  "30d": { span: 30 * DAY, step: 3 * DAY },
  all: null,
};

export interface BucketRange {
  since: number;
  until: number;
  /** Axis label, e.g. "14:00" or "Nov 24". */
  label: string;
  /** Tooltip label, e.g. "Nov 24, 14:00 – 16:00". */
  long: string;
}

const dayFmt = new Intl.DateTimeFormat("en", { month: "short", day: "numeric" });
const timeFmt = new Intl.DateTimeFormat("en", { hour: "2-digit", minute: "2-digit", hour12: false });

/** The window's buckets, oldest first; the last one ends at `now`. */
export function bucketRanges(win: StatsWindow, now: number): BucketRange[] {
  const plan = PLAN[win];
  if (!plan) return [];
  const count = Math.round(plan.span / plan.step);
  return Array.from({ length: count }, (_, i) => {
    const since = now - plan.span + i * plan.step;
    const until = since + plan.step;
    const hourly = plan.step < DAY;
    const lastDay = new Date(until - 1);
    return {
      since,
      until,
      label: hourly ? timeFmt.format(since) : dayFmt.format(since),
      long: hourly ? `${dayFmt.format(since)}, ${timeFmt.format(since)} – ${timeFmt.format(until)}` : plan.step === DAY ? dayFmt.format(since) : `${dayFmt.format(since)} – ${dayFmt.format(lastDay)}`,
    };
  });
}

export function windowSpan(win: StatsWindow): number {
  return PLAN[win]?.span ?? 0;
}

export interface StatsBucket extends BucketRange {
  stats: StatsResponse;
}

export interface StatsSeries {
  buckets: StatsBucket[];
  /** The same-length window immediately before this one, for "vs previous" changes. */
  previous: StatsResponse | null;
  loading: boolean;
  error: string | null;
}

const EMPTY: StatsSeries = { buckets: [], previous: null, loading: false, error: null };

/**
 * The trend behind the totals: one GET /v1/stats per bucket (the daemon filters [since, until)), plus one for the
 * previous window. Bounded (at most 12 buckets), read-only, and aborted as a group when the filters change or the
 * panel unmounts. It is optional: if it fails the totals still stand and the trend is reported as unavailable.
 */
export function useStatsSeries(client: WolongClient, win: StatsWindow, project: string, now: number | null): StatsSeries {
  const [state, setState] = useState<StatsSeries>(EMPTY);
  useEffect(() => {
    if (now === null) return;
    const ranges = bucketRanges(win, now);
    if (ranges.length === 0) {
      setState(EMPTY);
      return;
    }
    const life = new AbortController();
    const span = windowSpan(win);
    const p = project || undefined;
    setState((s) => ({ ...s, loading: true, error: null }));
    Promise.all([client.getStats({ project: p, since: now - 2 * span, until: now - span }, life.signal), ...ranges.map((r) => client.getStats({ project: p, since: r.since, until: r.until }, life.signal))])
      .then(([previous, ...rest]) => {
        if (life.signal.aborted) return;
        setState({ previous: previous ?? null, buckets: ranges.map((r, i) => ({ ...r, stats: rest[i]! })), loading: false, error: null });
      })
      .catch((e: unknown) => {
        if (life.signal.aborted) return;
        setState({ buckets: [], previous: null, loading: false, error: describeError(e) });
      });
    return () => life.abort();
  }, [client, win, project, now]);
  return state;
}
