import { ApiError, normalizeEtag, type WolongClient } from "./api";

/** One parsed SSE event. */
export interface SseEvent {
  id?: string;
  event: string;
  data: string;
}

/**
 * Incremental text/event-stream parser (WHATWG HTML §9.2). Feed it decoded text
 * chunks in any split; it emits an event per blank-line-terminated block and
 * ignores comment lines (": keepalive").
 */
export function createSseParser(onEvent: (e: SseEvent) => void, onActivity?: () => void) {
  let buffer = "";
  let id: string | undefined;
  let event = "";
  let data: string[] = [];
  let skipLf = false;

  const dispatch = () => {
    if (data.length > 0 || event) {
      onEvent({ id, event: event || "message", data: data.join("\n") });
    }
    event = "";
    data = [];
  };

  const line = (l: string) => {
    if (l === "") return dispatch();
    if (l.startsWith(":")) return; // comment / keepalive
    const i = l.indexOf(":");
    const field = i === -1 ? l : l.slice(0, i);
    let value = i === -1 ? "" : l.slice(i + 1);
    if (value.startsWith(" ")) value = value.slice(1);
    if (field === "event") event = value;
    else if (field === "data") data.push(value);
    else if (field === "id" && !value.includes("\0")) id = value;
  };

  return {
    push(chunk: string) {
      if (chunk) onActivity?.();
      if (skipLf && chunk.startsWith("\n")) chunk = chunk.slice(1);
      skipLf = false;
      buffer += chunk;
      let start = 0;
      for (let i = 0; i < buffer.length; i++) {
        const c = buffer[i];
        if (c === "\n" || c === "\r") {
          line(buffer.slice(start, i));
          if (c === "\r") {
            if (buffer[i + 1] === "\n") i++;
            else if (i + 1 >= buffer.length) skipLf = true;
          }
          start = i + 1;
        }
      }
      buffer = buffer.slice(start);
    },
  };
}

export interface ViewChangedPayload {
  version: number;
  snapshotEtag: string;
  seq: number;
}

export type StreamState = "connecting" | "live" | "reconnecting" | "stopped";

export interface WatchOptions {
  client: WolongClient;
  /** The etag of the view the UI currently shows; sent as If-None-Match so a missed change is announced at once. */
  getEtag: () => string | undefined;
  /** A `view_changed` event, or a (re)connect after a drop: refetch GET /v1/view. */
  onRefresh: (reason: "view_changed" | "reconnected", payload?: ViewChangedPayload) => void;
  onState?: (state: StreamState, detail?: { attempt: number; error?: ApiError | Error }) => void;
  /** 401/403: the token is not usable. The watcher stops and does not retry. */
  onAuthError?: (err: ApiError) => void;
  signal: AbortSignal;
  /** First retry delay; doubles per consecutive failure up to maxBackoffMs. Default 1000. */
  baseBackoffMs?: number;
  maxBackoffMs?: number;
  /** No bytes (not even a keepalive) for this long: drop the connection and reconnect. Server keepalive is 15s. Default 45000. */
  idleTimeoutMs?: number;
  /** A stream that stayed up this long counts as healthy and resets the backoff. Default 10000. */
  stableMs?: number;
}

function sleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    if (signal.aborted) return resolve();
    const t = setTimeout(done, ms);
    function done() {
      clearTimeout(t);
      signal.removeEventListener("abort", done);
      resolve();
    }
    signal.addEventListener("abort", done);
  });
}

/**
 * Follows GET /v1/view/events with fetch streaming (EventSource cannot send an
 * Authorization header, and `?token=` is rejected). Resolves only when `signal`
 * aborts or on an auth error; transient failures reconnect with exponential backoff.
 */
export async function watchViewEvents(opts: WatchOptions): Promise<void> {
  const { client, signal } = opts;
  const base = opts.baseBackoffMs ?? 1000;
  const max = opts.maxBackoffMs ?? 30_000;
  const idleMs = opts.idleTimeoutMs ?? 45_000;
  const stableMs = opts.stableMs ?? 10_000;
  let failures = 0;
  let everLive = false;

  while (!signal.aborted) {
    if (!everLive && failures === 0) opts.onState?.("connecting", { attempt: 0 });
    const conn = new AbortController();
    const onAbort = () => conn.abort();
    signal.addEventListener("abort", onAbort);
    let idle: ReturnType<typeof setTimeout> | undefined;
    const arm = () => {
      clearTimeout(idle);
      idle = setTimeout(() => conn.abort(), idleMs);
    };
    let openedAt = 0;
    let knownAtConnect = true;
    let failed: Error | undefined;
    try {
      const headers: Record<string, string> = { Accept: "text/event-stream" };
      const etag = opts.getEtag();
      if (etag) headers["If-None-Match"] = etag;
      knownAtConnect = Boolean(etag);
      arm();
      const res = await client.request("/v1/view/events", { headers, signal: conn.signal });
      if (!res.ok) {
        const text = await res.text().catch(() => "");
        let parsed: { error?: { kind?: string; code?: string; message?: string } } = {};
        try {
          parsed = JSON.parse(text);
        } catch {
          /* non-JSON error body */
        }
        throw new ApiError({ status: res.status, kind: parsed.error?.kind, code: parsed.error?.code, message: parsed.error?.message || `HTTP ${res.status}` });
      }
      if (!res.body) throw new ApiError({ status: 0, code: "no_stream", message: "response has no readable body" });
      openedAt = Date.now();
      opts.onState?.("live", { attempt: failures });
      // After a drop, or when the UI holds no view yet (the first GET /v1/view failed), resync now.
      if (everLive || !knownAtConnect) opts.onRefresh("reconnected");
      everLive = true;

      const parser = createSseParser((ev) => {
        if (ev.event !== "view_changed") return;
        try {
          const payload = JSON.parse(ev.data) as ViewChangedPayload;
          if (payload.snapshotEtag) payload.snapshotEtag = normalizeEtag(payload.snapshotEtag);
          opts.onRefresh("view_changed", payload);
        } catch {
          opts.onRefresh("view_changed"); // malformed payload: refetch anyway
        }
      }, arm);
      const reader = res.body.getReader();
      const decoder = new TextDecoder();
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        parser.push(decoder.decode(value, { stream: true }));
      }
      // Clean end of stream (server restart, proxy cut): fall through and reconnect.
    } catch (e) {
      if (signal.aborted) break;
      if (e instanceof ApiError && e.isAuth) {
        opts.onAuthError?.(e);
        break;
      }
      failed = e instanceof Error ? e : new Error(String(e));
    } finally {
      clearTimeout(idle);
      signal.removeEventListener("abort", onAbort);
      conn.abort();
    }
    if (signal.aborted) break;
    // A stream that stayed up resets the backoff; connect failures and flapping streams back off exponentially.
    if (openedAt > 0 && Date.now() - openedAt >= stableMs) failures = 0;
    else failures++;
    const delay = Math.min(max, base * 2 ** Math.max(0, failures - 1));
    opts.onState?.("reconnecting", { attempt: failures, error: failed });
    await sleep(delay, signal);
  }
  opts.onState?.("stopped", { attempt: 0 });
}
