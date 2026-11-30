import { useEffect, useRef, useState } from "react";
import { ApiError } from "../lib/api";
import { dateTime, humanize } from "../lib/format";
import type { TailLine, TailView } from "../lib/types";
import { describeError, useOperator } from "../state/operator";
import { Badge } from "./confluence/badge";
import { Spinner } from "./confluence/spinner";
import { StatusBadge } from "./ui";

const KNOWN_KIND_TONE: Record<string, "neutral" | "info" | "warning" | "success"> = { fact: "info", decision_opened: "warning", lifecycle: "neutral", output: "success" };
const LINE_CAP = 500;

export function lineKey(l: TailLine): string {
  return l.seq ? `s${l.seq}` : `${l.at}|${l.kind}|${l.text}`;
}

/** Merge new lines after the existing ones, dropping repeats, keeping the newest LINE_CAP. */
export function mergeLines(current: TailLine[], incoming: TailLine[]): TailLine[] {
  const seen = new Set(current.map(lineKey));
  const next = [...current];
  for (const l of incoming) {
    const k = lineKey(l);
    if (!seen.has(k)) {
      seen.add(k);
      next.push(l);
    }
  }
  return next.length > LINE_CAP ? next.slice(next.length - LINE_CAP) : next;
}

/**
 * Curated, read-only seat activity for one task (GET /v1/tasks/{id}/tail),
 * followed by polling with afterSeq. Line text is untrusted seat output and is
 * rendered as plain text; a `kind` this UI does not know is shown, not dropped.
 */
export function TailPanel({ taskId, seat, pollMs = 2000 }: { taskId: string; seat?: string; pollMs?: number }) {
  const op = useOperator();
  const client = op.client;
  const [lines, setLines] = useState<TailLine[]>([]);
  const [meta, setMeta] = useState<Pick<TailView, "seatId" | "hostId" | "availability" | "lifecycleTier"> | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const endRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    setLines([]);
    setMeta(null);
    setError(null);
    setLoading(true);
    const life = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    let after = 0;

    const tick = async () => {
      try {
        const tv = await client.getTail(taskId, { seat, afterSeq: after }, life.signal);
        if (life.signal.aborted) return;
        setMeta({ seatId: tv.seatId, hostId: tv.hostId, availability: tv.availability, lifecycleTier: tv.lifecycleTier });
        setError(null);
        for (const l of tv.lines) if (l.seq && l.seq > after) after = l.seq;
        if (tv.lines.length > 0) setLines((cur) => mergeLines(cur, tv.lines));
      } catch (e) {
        if (life.signal.aborted) return;
        if (e instanceof ApiError && e.isAuth) {
          setError(describeError(e));
          return; // do not hammer a refused endpoint
        }
        setError(describeError(e));
      } finally {
        if (!life.signal.aborted) {
          setLoading(false);
          timer = setTimeout(tick, pollMs);
        }
      }
    };
    void tick();
    return () => {
      life.abort();
      clearTimeout(timer);
    };
  }, [client, taskId, seat, pollMs]);

  useEffect(() => {
    endRef.current?.scrollIntoView?.({ block: "nearest" });
  }, [lines.length]);

  return (
    <div className="flex flex-col gap-2" aria-label="Tail" role="region">
      <div className="flex flex-wrap items-center gap-2 text-[12px] text-muted">
        <span className="font-semibold text-ink">Tail</span>
        {meta && (
          <>
            <span>seat <span className="font-mono">{meta.seatId}</span></span>
            {meta.hostId && <span>on <span className="font-mono">{meta.hostId}</span></span>}
            <StatusBadge value={meta.availability} tone={meta.availability === "available" ? "success" : meta.availability === "host_offline" ? "warning" : "neutral"} />
          </>
        )}
        {loading && <Spinner size={12} label="Loading tail" />}
      </div>
      {error && (
        <div role="alert" className="rounded-md bg-danger-soft px-3 py-1.5 text-danger">
          Tail unavailable: {error}
        </div>
      )}
      {meta && meta.availability !== "available" && (
        <div className="rounded-md bg-warning-soft px-3 py-1.5 text-warning">
          {meta.availability === "host_offline" && "The seat's host is offline; showing what the ledger recorded."}
          {meta.availability === "archived_summary_only" && "Archived: only the summary is kept."}
          {meta.availability === "purged" && "Purged: activity is no longer available."}
          {!["host_offline", "archived_summary_only", "purged"].includes(meta.availability) && `Availability: ${humanize(meta.availability)}`}
        </div>
      )}
      <div className="max-h-72 overflow-auto rounded-md border border-line bg-subtle p-2 font-mono text-[12px] leading-5" data-testid="tail-lines" tabIndex={0}>
        {lines.length === 0 && !loading && !error && <div className="text-muted">No activity recorded yet.</div>}
        {lines.map((l) => (
          <div key={lineKey(l)} className="flex gap-2" data-kind={l.kind}>
            <span className="shrink-0 text-muted" title={dateTime(l.at)}>
              {new Date(l.at).toISOString().slice(11, 19)}
            </span>
            <Badge tone={KNOWN_KIND_TONE[l.kind] ?? "purple"}>{l.kind || "unknown"}</Badge>
            <span className="min-w-0 whitespace-pre-wrap break-words text-ink">{l.text}</span>
          </div>
        ))}
        <div ref={endRef} />
      </div>
      <div className="text-[11px] text-muted">Seat output is untrusted external text, shown as plain text.</div>
    </div>
  );
}
