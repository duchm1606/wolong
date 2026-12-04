import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError, type WolongClient } from "../lib/api";
import { mergeSeats } from "../lib/seatTree";
import type { SeatHost, SeatRecord } from "../lib/types";
import { describeError } from "./operator";

export type SeatFilter = "all" | "active" | "released";

/** Seats per request, and the most one refresh re-reads (the server's own ceiling). */
export const SEATS_PAGE = 100;
export const SEATS_MAX = 500;
/** A burst of ledger events refreshes the roster once, after it settles. */
const SETTLE_MS = 1500;

export interface SeatRoster {
  /** "unsupported": the daemon answered 404, i.e. it predates the seat roster. That is not an empty roster. */
  status: "loading" | "ready" | "unsupported" | "error";
  seats: SeatRecord[];
  hosts: SeatHost[];
  asOf: number | null;
  error: string | null;
  hasMore: boolean;
  busy: boolean;
  loadMore: () => void;
  reload: () => void;
}

interface Loaded {
  filter: SeatFilter;
  seats: SeatRecord[];
  hosts: SeatHost[];
  asOf: number;
  cursor: string | null;
}

/**
 * The seat roster, newest first. It re-reads when `changeKey` moves (the view's ETag: any ledger change), covering
 * as many seats as are already on screen so "load older" is not undone by a refresh. With `task`, only that task's
 * seats (the caller remounts per task, so one hook never mixes two tasks).
 */
export function useSeats(client: WolongClient, filter: SeatFilter, changeKey: string, task?: string): SeatRoster {
  const [loaded, setLoaded] = useState<Loaded | null>(null);
  const [failure, setFailure] = useState<{ filter: SeatFilter; unsupported: boolean; message: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const [nonce, setNonce] = useState(0);
  const shown = useRef(0);
  const firstKey = useRef(changeKey);
  shown.current = loaded?.filter === filter ? loaded.seats.length : 0;

  useEffect(() => {
    const ctl = new AbortController();
    // The first read of a filter is immediate; a read caused by a ledger change waits for the burst to end.
    const wait = changeKey === firstKey.current ? 0 : SETTLE_MS;
    firstKey.current = changeKey;
    const timer = setTimeout(async () => {
      setBusy(true);
      try {
        const limit = Math.min(SEATS_MAX, Math.max(SEATS_PAGE, shown.current));
        const res = await client.getSeats({ state: filter, limit, task }, ctl.signal);
        if (ctl.signal.aborted) return;
        setLoaded({ filter, seats: res.seats, hosts: res.hosts, asOf: res.asOf, cursor: res.nextCursor ?? null });
        setFailure(null);
      } catch (e) {
        if (ctl.signal.aborted) return;
        setFailure({ filter, unsupported: e instanceof ApiError && e.status === 404, message: describeError(e) });
      } finally {
        if (!ctl.signal.aborted) setBusy(false);
      }
    }, wait);
    return () => {
      clearTimeout(timer);
      ctl.abort();
    };
  }, [client, filter, changeKey, nonce, task]);

  const current = loaded?.filter === filter ? loaded : null;
  const cursor = current?.cursor ?? null;

  const loadMore = useCallback(() => {
    if (!cursor) return;
    setBusy(true);
    client
      .getSeats({ state: filter, limit: SEATS_PAGE, cursor, task })
      .then((res) => {
        setLoaded((prev) => (prev && prev.filter === filter && prev.cursor === cursor ? { ...prev, seats: mergeSeats(prev.seats, res.seats), cursor: res.nextCursor ?? null } : prev));
        setFailure(null);
      })
      .catch((e: unknown) => setFailure({ filter, unsupported: false, message: describeError(e) }))
      .finally(() => setBusy(false));
  }, [client, filter, cursor, task]);

  const reload = useCallback(() => setNonce((n) => n + 1), []);
  const failed = failure?.filter === filter ? failure : null;

  return {
    status: failed?.unsupported ? "unsupported" : current ? "ready" : failed ? "error" : "loading",
    seats: current?.seats ?? [],
    hosts: current?.hosts ?? [],
    asOf: current?.asOf ?? null,
    error: failed && !failed.unsupported ? failed.message : null,
    hasMore: cursor !== null,
    busy,
    loadMore,
    reload,
  };
}
