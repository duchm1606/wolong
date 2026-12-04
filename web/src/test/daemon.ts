import { vi } from "vitest";
import { normalizeEtag } from "../lib/api";
import type { SeatsResponse, StatsResponse, TailView, ViewDoc } from "../lib/types";

export interface Call {
  method: string;
  path: string;
  search: string;
  headers: Headers;
  body: unknown;
  signal?: AbortSignal | null;
  at: number;
}

export const TOKEN = "tok-test-123";

function json(status: number, body: unknown, headers: Record<string, string> = {}): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json", ...headers } });
}

export function apiError(status: number, code: string, message: string, outcome?: unknown): Response {
  return json(status, { error: { kind: status === 409 ? "conflict" : "denied", code, message }, outcome });
}

/**
 * An in-memory stand-in for `wolong serve`, speaking the real wire contract at the
 * fetch boundary: bearer auth, unquoted ETag + If-None-Match/304, a controllable
 * text/event-stream, JSON error envelopes.
 */
export function createMockDaemon(initial: ViewDoc) {
  let doc = initial;
  const calls: Call[] = [];
  const state = {
    token: TOKEN,
    stats: undefined as StatsResponse | undefined,
    tail: undefined as TailView | ((c: Call) => TailView | Response) | undefined,
    /** GET /v1/seats; undefined answers 404, as a daemon older than the roster does. */
    seats: undefined as SeatsResponse | ((c: Call) => SeatsResponse | Response) | undefined,
    /** Responds to POSTs; default 200 {}. */
    post: ((_c: Call) => undefined) as (c: Call) => Response | undefined,
    sseStatus: 200,
  };
  const streams: { controller: ReadableStreamDefaultController<Uint8Array>; signal?: AbortSignal | null; closed: boolean }[] = [];
  const enc = new TextEncoder();

  const handler = async (input: RequestInfo | URL, init: RequestInit = {}): Promise<Response> => {
    const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.href : input.url, "http://wolong.test");
    const headers = new Headers(init.headers);
    let body: unknown;
    if (typeof init.body === "string") body = JSON.parse(init.body);
    const call: Call = { method: init.method ?? "GET", path: url.pathname, search: url.search, headers, body, signal: init.signal, at: performance.now() };
    calls.push(call);

    if (call.path === "/v1/health") return json(200, { status: "ok", version: 1, uptimeMs: 1, schemaVersion: 9, harnesses: ["claude-code"] });
    if (url.searchParams.has("token")) return apiError(401, "missing_token", "missing or malformed bearer token");
    if (headers.get("Authorization") !== `Bearer ${state.token}`) return apiError(401, "invalid_token", "bearer token is not valid for this daemon");

    if (call.method === "GET" && call.path === "/v1/view") {
      const etag = doc.snapshotEtag;
      if (normalizeEtag(headers.get("If-None-Match")) === etag) return new Response(null, { status: 304, headers: { ETag: etag } });
      return json(200, doc, { ETag: etag });
    }
    if (call.method === "GET" && call.path === "/v1/view/events") {
      if (state.sseStatus !== 200) return apiError(state.sseStatus, "x", "stream refused");
      let rec!: (typeof streams)[number];
      const stream = new ReadableStream<Uint8Array>({
        start(controller) {
          rec = { controller, signal: init.signal, closed: false };
          streams.push(rec);
          controller.enqueue(enc.encode(": hello\n\n"));
          init.signal?.addEventListener("abort", () => {
            if (!rec.closed) {
              rec.closed = true;
              try {
                controller.error(new DOMException("Aborted", "AbortError"));
              } catch {
                /* already closed */
              }
            }
          });
        },
      });
      return new Response(stream, { status: 200, headers: { "Content-Type": "text/event-stream" } });
    }
    if (call.method === "GET" && call.path === "/v1/stats") return state.stats ? json(200, state.stats) : apiError(404, "none", "no stats");
    if (call.method === "GET" && /^\/v1\/tasks\/[^/]+\/tail$/.test(call.path)) {
      const t = typeof state.tail === "function" ? state.tail(call) : state.tail;
      if (t instanceof Response) return t;
      return t ? json(200, t, { "Cache-Control": "no-store" }) : apiError(404, "unknown_task", "task does not exist");
    }
    if (call.method === "GET" && call.path === "/v1/seats") {
      const r = typeof state.seats === "function" ? state.seats(call) : state.seats;
      if (r instanceof Response) return r;
      return r ? json(200, r) : apiError(404, "not_found", "no route");
    }
    if (call.method === "POST") return state.post(call) ?? json(200, {});
    return apiError(404, "not_found", "no route");
  };

  const fetchMock = vi.fn(handler as typeof fetch);

  return {
    fetch: fetchMock,
    calls,
    state,
    setDoc(next: ViewDoc) {
      doc = next;
    },
    callsTo: (method: string, pathPrefix: string) => calls.filter((c) => c.method === method && c.path.startsWith(pathPrefix)),
    /** Sends raw SSE text on the newest open stream. */
    sse(text: string) {
      const s = [...streams].reverse().find((x) => !x.closed);
      if (!s) throw new Error("no open event stream");
      s.controller.enqueue(enc.encode(text));
    },
    viewChanged(etag: string, seq = 1) {
      this.sse(`id: ${seq}\nevent: view_changed\ndata: ${JSON.stringify({ version: 1, snapshotEtag: etag, seq })}\n\n`);
    },
    /** Ends the newest open stream cleanly (server restart / proxy cut). */
    dropStream() {
      const s = [...streams].reverse().find((x) => !x.closed);
      if (!s) throw new Error("no open event stream");
      s.closed = true;
      s.controller.close();
    },
    get openStreams() {
      return streams.filter((s) => !s.closed).length;
    },
    get streamCount() {
      return streams.length;
    },
  };
}

export type MockDaemon = ReturnType<typeof createMockDaemon>;
