import type { ReactNode } from "react";
import { Badge, type BadgeTone } from "./confluence/badge";
import { sentence } from "../lib/format";
import { safeHttpUrl } from "../lib/safe-url";
import type { ExternalRef } from "../lib/types";

export function taskStatusTone(status: string): BadgeTone {
  switch (status) {
    case "active":
      return "info";
    case "parked_needs_decision":
      return "warning";
    case "parked_blocked":
    case "frozen_partition":
      return "danger";
    case "done":
      return "success";
    default:
      return "neutral";
  }
}

/** A task status in an operator's words. Unknown wire values still render, humanized. */
export function taskStatusLabel(status: string): string {
  switch (status) {
    case "active":
      return "Active";
    case "parked_needs_decision":
      return "Needs decision";
    case "parked_blocked":
      return "Blocked";
    case "parked_waiting":
      return "Waiting";
    case "frozen_partition":
      return "Frozen partition";
    case "done":
      return "Done";
    default:
      return sentence(status || "unknown");
  }
}

export function hostTone(status: string): BadgeTone {
  switch (status) {
    case "online":
      return "success";
    case "draining":
      return "warning";
    case "partitioned":
    case "dead":
      return "danger";
    default:
      return "neutral";
  }
}

export function circuitTone(state: string): BadgeTone {
  return state === "closed" ? "success" : state === "half_open" ? "warning" : state === "open" ? "danger" : "neutral";
}

export function connectionTone(status: string): BadgeTone {
  return status === "healthy" || status === "ok" || status === "connected" ? "success" : status === "degraded" ? "warning" : status === "down" || status === "failed" ? "danger" : "neutral";
}

export function deliveryTone(status: string): BadgeTone {
  switch (status) {
    case "delivered":
      return "success";
    case "pending":
      return "info";
    case "delivery_uncertain":
      return "warning";
    case "failed_fallback_active":
      return "danger";
    default:
      return "neutral";
  }
}

export function severityTone(sev: string): BadgeTone {
  const s = sev.toLowerCase();
  if (s === "critical" || s === "error" || s === "danger") return "danger";
  if (s === "warn" || s === "warning") return "warning";
  if (s === "info") return "info";
  return "neutral";
}

/** An enum-like wire value as a badge: unknown values still render (humanized). */
export function StatusBadge({ value, tone, dot = true, live, label }: { value: string; tone: BadgeTone; dot?: boolean; live?: boolean; label?: string }) {
  return (
    <Badge tone={tone} dot={dot} live={live}>
      {label ?? sentence(value || "unknown")}
    </Badge>
  );
}

/**
 * Frames text that originates outside Wolong (external systems, seat output).
 * It is rendered as inert React text and visibly labelled so an operator never
 * mistakes it for a Wolong statement or an instruction.
 */
export function Untrusted({ label, children, className = "" }: { label: string; children: ReactNode; className?: string }) {
  return (
    <div data-untrusted="" className={`rounded-md border border-dashed border-line-strong bg-subtle px-2.5 py-1.5 ${className}`}>
      <div className="mb-0.5 flex items-center gap-1.5 text-xs text-muted">
        <svg width="12" height="12" viewBox="0 0 12 12" fill="none" stroke="currentColor" strokeWidth="1.2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <path d="M2 2.75h8v5.5H6.4L4 10.25v-2H2z" />
        </svg>
        <span>{label}</span>
      </div>
      <div className="whitespace-pre-wrap break-words text-ink">{children}</div>
    </div>
  );
}

/** externalRef: a link only for http(s); anything else (javascript:, data:, ...) is inert text. */
export function ExternalRefLink({ ref_ }: { ref_: ExternalRef }) {
  const label = [ref_.kind, ref_.id].filter(Boolean).join(" ");
  const href = safeHttpUrl(ref_.url);
  if (!label && !href) return null;
  if (href) {
    return (
      <a className="font-mono text-info underline-offset-2 hover:underline" href={href} target="_blank" rel="noopener noreferrer nofollow">
        {label || href}
      </a>
    );
  }
  return (
    <span className="font-mono text-muted" title={ref_.url ? "link withheld: only http(s) URLs are linked" : undefined}>
      {label}
    </span>
  );
}

export function Meta({ k, children }: { k: string; children: ReactNode }) {
  return (
    <div className="flex min-w-0 items-baseline gap-1.5">
      <dt className="shrink-0 text-muted first-letter:uppercase">{k}</dt>
      <dd className="m-0 min-w-0 break-words text-ink">{children}</dd>
    </div>
  );
}

export function SectionTitle({ id, title, count, children }: { id?: string; title: string; count?: number; children?: ReactNode }) {
  return (
    <div className="mb-3 flex items-center gap-2">
      <h2 id={id} className="m-0 text-[17px] font-semibold leading-6 text-ink">
        {title}
      </h2>
      {count !== undefined && <Badge count={count} tone="neutral" aria-label={`${count} items`} />}
      <div className="ml-auto flex items-center gap-2">{children}</div>
    </div>
  );
}

export function Banner({ tone, title, children, onDismiss }: { tone: "info" | "success" | "warning" | "danger"; title: ReactNode; children?: ReactNode; onDismiss?: () => void }) {
  const color = { info: "text-info bg-info-soft", success: "text-success bg-success-soft", warning: "text-warning bg-warning-soft", danger: "text-danger bg-danger-soft" }[tone];
  return (
    <div role={tone === "danger" || tone === "warning" ? "alert" : "status"} className={`flex items-start gap-2 rounded-md px-3 py-2 ${color}`}>
      <div className="min-w-0 flex-1">
        <div className="font-medium">{title}</div>
        {children && <div className="mt-0.5 whitespace-pre-wrap break-words text-ink/80 opacity-90">{children}</div>}
      </div>
      {onDismiss && (
        <button type="button" className="shrink-0 rounded px-1.5 text-ink/70 hover:bg-subtle" aria-label="Dismiss" onClick={onDismiss}>
          ×
        </button>
      )}
    </div>
  );
}
