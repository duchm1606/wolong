import { describe, expect, it, vi } from "vitest";
import { WolongClient } from "./api";
import { createSseParser, watchViewEvents, type SseEvent, type StreamState } from "./sse";
import { createMockDaemon, TOKEN } from "../test/daemon";
import { viewDoc } from "../test/fixtures";

function parse(chunks: string[]): SseEvent[] {
  const out: SseEvent[] = [];
  const p = createSseParser((e) => out.push(e));
  chunks.forEach((c) => p.push(c));
  return out;
}

describe("createSseParser", () => {
  const frame = 'id: 7\nevent: view_changed\ndata: {"version":1,"snapshotEtag":"e7","seq":7}\n\n';

  it("parses the exact frames wolong serve emits and ignores keepalive comments", () => {
    const evs = parse([": keepalive\n\n", frame, ": keepalive\n\n"]);
    expect(evs).toEqual([{ id: "7", event: "view_changed", data: '{"version":1,"snapshotEtag":"e7","seq":7}' }]);
  });

  it("is split-proof: the same events come out for every chunk boundary", () => {
    const whole = parse([frame + frame.replace("7", "8")]);
    expect(whole).toHaveLength(2);
    const text = frame + frame.replace(/7/g, "8");
    for (let cut = 1; cut < text.length; cut++) {
      expect(parse([text.slice(0, cut), text.slice(cut)])).toEqual(parse([text]));
    }
  });

  it("handles CRLF (including a CR/LF pair split across chunks) and multi-line data", () => {
    const evs = parse(["event: x\r\ndata: a\r", "\ndata: b\r\n\r\n"]);
    expect(evs).toEqual([{ id: undefined, event: "x", data: "a\nb" }]);
  });

  it("defaults the event name to 'message' and drops events with no data and no name", () => {
    expect(parse(["data: hi\n\n"])[0]?.event).toBe("message");
    expect(parse(["id: 3\n\n"])).toEqual([]);
  });
});

function watch(daemon: ReturnType<typeof createMockDaemon>, extra: Partial<Parameters<typeof watchViewEvents>[0]> = {}) {
  const ctrl = new AbortController();
  const refreshes: string[] = [];
  const states: StreamState[] = [];
  let etag: string | undefined = "etag_known";
  const done = watchViewEvents({
    client: new WolongClient({ token: TOKEN, fetchImpl: daemon.fetch }),
    signal: ctrl.signal,
    getEtag: () => etag,
    onRefresh: (r) => refreshes.push(r),
    onState: (s) => states.push(s),
    baseBackoffMs: 5,
    maxBackoffMs: 40,
    stableMs: 30,
    ...extra,
  });
  return { ctrl, refreshes, states, done, setEtag: (e: string | undefined) => (etag = e) };
}

const until = (cond: () => boolean) => vi.waitFor(() => expect(cond()).toBe(true), { timeout: 2000 });

describe("watchViewEvents (fetch-based SSE)", () => {
  it("authenticates with the Authorization header only and sends If-None-Match", async () => {
    const d = createMockDaemon(viewDoc());
    const w = watch(d);
    await until(() => d.openStreams === 1);
    const call = d.callsTo("GET", "/v1/view/events")[0]!;
    expect(call.headers.get("Authorization")).toBe(`Bearer ${TOKEN}`);
    expect(call.headers.get("If-None-Match")).toBe("etag_known");
    expect(call.headers.get("Accept")).toBe("text/event-stream");
    expect(call.search).toBe(""); // never ?token=
    w.ctrl.abort();
    await w.done;
  });

  it("asks for a refresh on every view_changed event, and not on keepalives", async () => {
    const d = createMockDaemon(viewDoc());
    const w = watch(d);
    await until(() => d.openStreams === 1);
    d.sse(": keepalive\n\n");
    d.viewChanged("etag_2", 2);
    d.viewChanged("etag_3", 3);
    await until(() => w.refreshes.length === 2);
    expect(w.refreshes).toEqual(["view_changed", "view_changed"]);
    w.ctrl.abort();
    await w.done;
  });

  it("reconnects after a clean stream end, resyncs, and sends the latest etag again", async () => {
    const d = createMockDaemon(viewDoc());
    const w = watch(d);
    await until(() => d.openStreams === 1);
    w.setEtag("etag_after");
    d.dropStream();
    await until(() => d.streamCount === 2 && d.openStreams === 1);
    await until(() => w.refreshes.includes("reconnected"));
    const second = d.callsTo("GET", "/v1/view/events")[1]!;
    expect(second.headers.get("If-None-Match")).toBe("etag_after");
    expect(w.states).toContain("reconnecting");
    expect(w.states.at(-1)).toBe("live");
    w.ctrl.abort();
    await w.done;
  });

  it("resyncs on the first connect when the UI holds no view yet (the initial GET failed)", async () => {
    const d = createMockDaemon(viewDoc());
    const w = watch(d);
    w.setEtag(undefined);
    const w2 = watch(d, { getEtag: () => undefined });
    await until(() => w2.refreshes.includes("reconnected"));
    expect(d.callsTo("GET", "/v1/view/events").at(-1)!.headers.get("If-None-Match")).toBeNull();
    w.ctrl.abort();
    w2.ctrl.abort();
    await Promise.all([w.done, w2.done]);
  });

  it("backs off exponentially (5, 10, 20, then capped at 40ms) while the stream keeps failing", async () => {
    const d = createMockDaemon(viewDoc());
    d.state.sseStatus = 503;
    const attempts: number[] = [];
    const w = watch(d, { onState: (s, detail) => s === "reconnecting" && attempts.push(detail?.attempt ?? -1) });
    await until(() => d.callsTo("GET", "/v1/view/events").length >= 6);
    w.ctrl.abort();
    await w.done;
    expect(attempts.slice(0, 5)).toEqual([1, 2, 3, 4, 5]);
    const at = d.callsTo("GET", "/v1/view/events").map((c) => c.at);
    const gaps = at.slice(1, 6).map((t, i) => t - at[i]!);
    [5, 10, 20, 40, 40].forEach((min, i) => expect(gaps[i]).toBeGreaterThanOrEqual(min - 2));
  });

  it("stops on 401 without retrying and reports the auth error", async () => {
    const d = createMockDaemon(viewDoc());
    d.state.token = "different";
    const onAuthError = vi.fn();
    const w = watch(d, { onAuthError });
    await w.done;
    expect(onAuthError).toHaveBeenCalledTimes(1);
    expect(onAuthError.mock.calls[0]![0].status).toBe(401);
    expect(d.callsTo("GET", "/v1/view/events")).toHaveLength(1);
  });

  it("aborts the in-flight request and never reconnects after the signal aborts (unmount/logout)", async () => {
    const d = createMockDaemon(viewDoc());
    const w = watch(d);
    await until(() => d.openStreams === 1);
    const signal = d.callsTo("GET", "/v1/view/events")[0]!.signal!;
    w.ctrl.abort();
    await w.done;
    expect(signal.aborted).toBe(true);
    await new Promise((r) => setTimeout(r, 50));
    expect(d.callsTo("GET", "/v1/view/events")).toHaveLength(1);
    expect(w.states.at(-1)).toBe("stopped");
  });

  it("drops and reconnects a stream that goes silent past the idle timeout", async () => {
    const d = createMockDaemon(viewDoc());
    const w = watch(d, { idleTimeoutMs: 40 });
    await until(() => d.streamCount >= 2);
    w.ctrl.abort();
    await w.done;
  });
});
