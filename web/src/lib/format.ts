import type { UsageTotals } from "./types";

/** Unix ms -> "12s ago" / "3m ago" / "2h ago" / "5d ago". */
export function ago(ms: number | null | undefined, now: number): string {
  if (!ms) return "never";
  const s = Math.max(0, Math.round((now - ms) / 1000));
  if (s < 5) return "just now";
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.floor(s / 60)}m ago`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`;
  return `${Math.floor(s / 86400)}d ago`;
}

/** Unix ms deadline -> "in 3h 10m" / "overdue by 5m". */
export function until(ms: number | null | undefined, now: number): string {
  if (!ms) return "";
  const diff = ms - now;
  const abs = Math.abs(diff);
  const m = Math.floor(abs / 60_000);
  const text = m < 1 ? "<1m" : m < 60 ? `${m}m` : m < 1440 ? `${Math.floor(m / 60)}h ${m % 60}m` : `${Math.floor(m / 1440)}d ${Math.floor((m % 1440) / 60)}h`;
  return diff >= 0 ? `in ${text}` : `overdue by ${text}`;
}

export function dateTime(ms: number | null | undefined): string {
  if (!ms) return "—";
  return new Date(ms).toISOString().replace("T", " ").replace(/\.\d+Z$/, "Z");
}

export function duration(ms: number): string {
  if (!ms) return "0s";
  const s = Math.round(ms / 1000);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${s % 60}s`;
  const h = Math.floor(m / 60);
  if (h < 48) return `${h}h ${m % 60}m`;
  return `${Math.floor(h / 24)}d ${h % 24}h`;
}

export function compact(n: number): string {
  return new Intl.NumberFormat("en", { notation: "compact", maximumFractionDigits: 1 }).format(n);
}

/** A ledger event kind ("task.facts_recorded") as words ("Task facts recorded"). Kinds are daemon-originated, never free text. */
export function eventLabel(kind: string): string {
  const words = kind.replace(/[._]+/g, " ").trim();
  return words ? words[0]!.toUpperCase() + words.slice(1) : "Event";
}

export function humanize(s: string): string {
  return s.replace(/_/g, " ");
}

/**
 * A wire value or server label in sentence case: "PARKED" -> "Parked", "half_open" -> "Half open",
 * "Waiting (CI / Quota)" -> "Waiting (CI / quota)". Acronyms inside mixed-case text are left alone.
 */
export function sentence(s: string): string {
  const text = humanize(s).trim();
  if (!text) return "";
  const shouting = !/[a-z]/.test(text);
  const words = shouting ? text.toLowerCase() : text.replace(/\b[A-Z][a-z]+\b/g, (w) => w.toLowerCase());
  return words[0]!.toUpperCase() + words.slice(1);
}

export type CostKind = "none" | "unknown" | "partial" | "known";

export interface CostLabel {
  kind: CostKind;
  /** What to render in the cost cell. Never "$0.00" unless a real, fully-reported cost is zero. */
  text: string;
  /** Short explanation for partial/unknown costs. */
  note?: string;
}

export function reportedRunCount(u: Pick<UsageTotals, "records" | "unavailableRecords">): number {
  return Math.max(0, u.records - u.unavailableRecords);
}

/**
 * Wolong's usage cost is only a sum over runs that reported a cost. Every run
 * without a cost record, including a run whose usage is unavailable, leaves the
 * total unknown; a naive $costUsd would pass that "unknown" off as "free".
 */
export function costLabel(u: Pick<UsageTotals, "records" | "unavailableRecords" | "costRecords" | "costUsd">): CostLabel {
  const reported = reportedRunCount(u);
  if (u.records <= 0) return { kind: "none", text: "—", note: "no runs recorded" };
  if (reported <= 0) return { kind: "unknown", text: "unknown", note: "no run reported usage" };
  if (u.costRecords <= 0) return { kind: "unknown", text: "unknown", note: `cost not reported for any of ${u.records} runs` };
  const usd = `$${u.costUsd.toFixed(2)}`;
  if (u.costRecords < u.records) {
    return { kind: "partial", text: `≥ ${usd}`, note: `partial: cost reported for ${u.costRecords} of ${u.records} runs` };
  }
  return { kind: "known", text: usd };
}

/**
 * Plain-language stop state. Only `host_confirmed_stopped` is a statement that
 * the remote process stopped; nothing here ever says "killed".
 */
export function stopStateLabel(stopState: string | null | undefined): string | null {
  if (!stopState) return null;
  switch (stopState) {
    case "stop_requested":
      return "Stop requested";
    case "host_confirmed_stopped":
      return "Stopped (host confirmed)";
    case "lease_revoked_unconfirmed":
      return "Lease revoked — process not confirmed stopped";
    default:
      return humanize(stopState);
  }
}
