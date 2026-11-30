import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError, type WolongClient } from "../lib/api";
import { watchViewEvents, type StreamState } from "../lib/sse";
import { VIEW_VERSION, type ViewDoc } from "../lib/types";

export type LoadState = "loading" | "ready" | "error";

export interface ViewState {
  doc: ViewDoc | null;
  load: LoadState;
  /** Last refresh error. When a doc exists it is stale, not gone. */
  error: string | null;
  stream: StreamState;
  /** Wall-clock ms of the last successful fetch (200 or 304). */
  fetchedAt: number | null;
  refresh: () => Promise<void>;
}

export interface UseViewOptions {
  onAuthError: (err: ApiError) => void;
  /** Test seam: SSE reconnect tuning. */
  sse?: { baseBackoffMs?: number; maxBackoffMs?: number; idleTimeoutMs?: number; stableMs?: number };
}

/**
 * Owns the ViewDoc: initial GET /v1/view, conditional refreshes
 * (If-None-Match, 304 keeps the current state) and the SSE-driven refetch loop.
 */
export function useView(client: WolongClient, { onAuthError, sse }: UseViewOptions): ViewState {
  const [doc, setDoc] = useState<ViewDoc | null>(null);
  const [load, setLoad] = useState<LoadState>("loading");
  const [error, setError] = useState<string | null>(null);
  const [stream, setStream] = useState<StreamState>("connecting");
  const [fetchedAt, setFetchedAt] = useState<number | null>(null);

  const etag = useRef<string | undefined>(undefined);
  const inflight = useRef<Promise<void> | null>(null);
  const again = useRef(false);
  const alive = useRef(true);
  const lifetime = useRef<AbortController | null>(null);
  const authFailed = useRef(false);
  const authCb = useRef(onAuthError);
  authCb.current = onAuthError;

  const refresh = useCallback((): Promise<void> => {
    // Coalesce: one fetch at a time; a request arriving meanwhile triggers exactly one follow-up.
    if (inflight.current) {
      again.current = true;
      return inflight.current;
    }
    const run = async () => {
      do {
        again.current = false;
        try {
          const res = await client.getView({ etag: etag.current, signal: lifetime.current?.signal });
          if (!alive.current) return;
          setFetchedAt(Date.now());
          setError(null);
          if (res.status === "ok") {
            if (res.doc.version !== VIEW_VERSION) {
              setLoad("error");
              setError(`This daemon serves ViewDoc v${res.doc.version}; this UI understands v${VIEW_VERSION}. Upgrade the UI before trusting what it renders.`);
              return;
            }
            etag.current = res.etag;
            setDoc(res.doc);
          }
          setLoad("ready");
        } catch (e) {
          if (!alive.current || lifetime.current?.signal.aborted) return;
          if (e instanceof ApiError && e.isAuth) {
            authFailed.current = true;
            authCb.current(e);
            return;
          }
          const msg = e instanceof Error ? e.message : String(e);
          setError(e instanceof ApiError && e.status === 0 ? `Cannot reach the Wolong daemon (${msg})` : msg);
          setLoad((l) => (l === "ready" ? l : "error"));
        }
      } while (again.current && alive.current);
    };
    inflight.current = run().finally(() => {
      inflight.current = null;
    });
    return inflight.current;
  }, [client]);

  useEffect(() => {
    alive.current = true;
    authFailed.current = false;
    const life = new AbortController();
    lifetime.current = life;
    // Subscribe only after the first fetch settled, so the stream carries its ETag (If-None-Match) and a
    // change landing between the GET and the subscription is announced at once instead of being missed.
    void refresh().then(() => {
      if (life.signal.aborted || authFailed.current) return;
      return watchViewEvents({
        client,
        signal: life.signal,
        getEtag: () => etag.current,
        onRefresh: () => void refresh(),
        onState: (s) => alive.current && setStream(s),
        onAuthError: (e) => authCb.current(e),
        ...sse,
      });
    });
    return () => {
      alive.current = false;
      life.abort();
    };
    // sse tuning is a mount-time seam
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [client, refresh]);

  return { doc, load, error, stream, fetchedAt, refresh };
}
