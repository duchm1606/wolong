import { useEffect, useState } from "react";
import { ApiError, type WolongClient } from "../lib/api";
import type { TailLine, TailView } from "../lib/types";
import { describeError } from "./operator";

const LINE_CAP = 500;

export function lineKey(l: TailLine): string {
  return l.seq ? `s${l.seq}` : `${l.at}|${l.kind}|${l.text}`;
}

/** Merge new lines after the existing ones, dropping repeats, keeping the newest `cap`. */
export function mergeLines(current: TailLine[], incoming: TailLine[], cap = LINE_CAP): TailLine[] {
  const seen = new Set(current.map(lineKey));
  const next = [...current];
  for (const l of incoming) {
    const k = lineKey(l);
    if (!seen.has(k)) {
      seen.add(k);
      next.push(l);
    }
  }
  return next.length > cap ? next.slice(next.length - cap) : next;
}

export type TailMeta = Pick<TailView, "seatId" | "hostId" | "availability" | "lifecycleTier">;

export interface TailFeed {
  lines: TailLine[];
  meta: TailMeta | null;
  error: string | null;
  loading: boolean;
}

/**
 * Polls GET /v1/tasks/{id}/tail with `afterSeq` and accumulates the curated lines. Every request goes through
 * the WolongClient (so a credential-level 401/403 signs the session out) and carries one AbortSignal that the
 * effect cleanup fires: unmounting, switching task/seat or signing out leaves no timer and no request behind.
 * A refused endpoint (401/403) is not polled again.
 */
export function useTailFeed(client: WolongClient, taskId: string, opts: { seat?: string; pollMs?: number; cap?: number } = {}): TailFeed {
  const { seat, pollMs = 2000, cap = LINE_CAP } = opts;
  const [lines, setLines] = useState<TailLine[]>([]);
  const [meta, setMeta] = useState<TailMeta | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);

  useEffect(() => {
    setLines([]);
    setMeta(null);
    setError(null);
    setLoading(true);
    const life = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    let after = 0;

    const tick = async () => {
      let refused = false;
      try {
        const tv = await client.getTail(taskId, { seat, afterSeq: after }, life.signal);
        if (life.signal.aborted) return;
        setMeta({ seatId: tv.seatId, hostId: tv.hostId, availability: tv.availability, lifecycleTier: tv.lifecycleTier });
        setError(null);
        for (const l of tv.lines) if (l.seq && l.seq > after) after = l.seq;
        if (tv.lines.length > 0) setLines((cur) => mergeLines(cur, tv.lines, cap));
      } catch (e) {
        if (life.signal.aborted) return;
        refused = e instanceof ApiError && e.isAuth;
        setError(describeError(e));
      } finally {
        if (!life.signal.aborted) {
          setLoading(false);
          if (!refused) timer = setTimeout(tick, pollMs);
        }
      }
    };
    void tick();
    return () => {
      life.abort();
      clearTimeout(timer);
    };
  }, [client, taskId, seat, pollMs, cap]);

  return { lines, meta, error, loading };
}
