import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { WolongClient } from "../lib/api";
import type { TailLine } from "../lib/types";
import { apiError } from "../test/daemon";
import { tailView } from "../test/fixtures";
import { mergeLines, useTailFeed } from "./useTailFeed";

interface Req {
  url: string;
  signal?: AbortSignal | null;
}

function setup(respond: (req: Req, n: number) => Response | Promise<Response>) {
  const reqs: Req[] = [];
  const fetchImpl = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const req = { url: String(input), signal: init?.signal };
    reqs.push(req);
    return respond(req, reqs.length);
  }) as unknown as typeof fetch;
  const onAuthError = vi.fn();
  const client = new WolongClient({ token: "tok", fetchImpl, onAuthError });
  return { client, reqs, onAuthError };
}
const ok = (lines: TailLine[]) => new Response(JSON.stringify(tailView({ lines })), { status: 200, headers: { "Content-Type": "application/json" } });
const settle = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  vi.useRealTimers();
});

describe("useTailFeed", () => {
  it("polls with afterSeq, merges lines without repeats and keeps only the newest `cap`", async () => {
    const { client, reqs } = setup((_r, n) => ok(n === 1 ? [{ at: 1, kind: "output", text: "a", seq: 1 }, { at: 2, kind: "output", text: "b", seq: 2 }] : [{ at: 2, kind: "output", text: "b", seq: 2 }, { at: 3, kind: "output", text: "c", seq: 3 }]));
    const { result } = renderHook(() => useTailFeed(client, "task_1", { pollMs: 1000, cap: 2 }));
    await settle(0);
    expect(result.current.lines.map((l) => l.text)).toEqual(["a", "b"]);
    expect(result.current.loading).toBe(false);
    expect(reqs[0]!.url).toBe("/v1/tasks/task_1/tail");
    await settle(1000);
    expect(reqs[1]!.url).toBe("/v1/tasks/task_1/tail?afterSeq=2");
    expect(result.current.lines.map((l) => l.text)).toEqual(["b", "c"]);
  });

  it("unmounting aborts the request and clears the timer: nothing runs afterwards", async () => {
    const { client, reqs } = setup(() => ok([{ at: 1, kind: "output", text: "a", seq: 1 }]));
    const { unmount } = renderHook(() => useTailFeed(client, "task_1", { pollMs: 1000 }));
    await settle(0);
    expect(reqs).toHaveLength(1);
    expect(vi.getTimerCount()).toBe(1); // the next poll
    unmount();
    expect(reqs[0]!.signal?.aborted).toBe(true);
    expect(vi.getTimerCount()).toBe(0);
    await settle(60_000);
    expect(reqs).toHaveLength(1);
  });

  it("unmounting while a request is in flight aborts it and schedules nothing", async () => {
    const { client, reqs } = setup((r) => new Promise<Response>((_res, rej) => r.signal?.addEventListener("abort", () => rej(new DOMException("Aborted", "AbortError")))));
    const { unmount } = renderHook(() => useTailFeed(client, "task_1", { pollMs: 1000 }));
    await settle(0);
    expect(reqs[0]!.signal?.aborted).toBe(false);
    unmount();
    await settle(0);
    expect(reqs[0]!.signal?.aborted).toBe(true);
    expect(vi.getTimerCount()).toBe(0);
    await settle(30_000);
    expect(reqs).toHaveLength(1);
  });

  it("switching task aborts the old feed and starts a clean one", async () => {
    const { client, reqs } = setup(() => ok([{ at: 1, kind: "output", text: "x", seq: 5 }]));
    const { result, rerender } = renderHook(({ id }) => useTailFeed(client, id, { pollMs: 1000 }), { initialProps: { id: "task_1" } });
    await settle(0);
    expect(result.current.lines).toHaveLength(1);
    rerender({ id: "task_2" });
    expect(reqs[0]!.signal?.aborted).toBe(true);
    expect(result.current.lines).toHaveLength(0);
    await settle(0);
    expect(reqs[1]!.url).toBe("/v1/tasks/task_2/tail"); // afterSeq starts over
  });

  it("a refused endpoint (403 no_authority) is reported once and not polled again; the session is not signed out", async () => {
    const { client, reqs, onAuthError } = setup(() => apiError(403, "no_authority", "no authority over this task"));
    const { result } = renderHook(() => useTailFeed(client, "task_1", { pollMs: 1000 }));
    await settle(0);
    expect(result.current.error).toMatch(/no_authority/);
    expect(vi.getTimerCount()).toBe(0);
    await settle(30_000);
    expect(reqs).toHaveLength(1);
    expect(onAuthError).not.toHaveBeenCalled();
  });

  it("a credential-level 403 reaches the client's sign-out hook", async () => {
    const { client, onAuthError } = setup(() => apiError(403, "unknown_principal", "not known"));
    renderHook(() => useTailFeed(client, "task_1", { pollMs: 1000 }));
    await settle(0);
    expect(onAuthError).toHaveBeenCalledTimes(1);
  });

  it("a transient network failure keeps polling and recovers", async () => {
    const { client, reqs } = setup((_r, n) => {
      if (n === 1) throw new TypeError("offline");
      return ok([{ at: 1, kind: "output", text: "back", seq: 1 }]);
    });
    const { result } = renderHook(() => useTailFeed(client, "task_1", { pollMs: 1000 }));
    await settle(0);
    expect(result.current.error).toMatch(/Cannot reach/);
    await settle(1000);
    expect(reqs).toHaveLength(2);
    expect(result.current.error).toBeNull();
    expect(result.current.lines.map((l) => l.text)).toEqual(["back"]);
  });
});

describe("mergeLines", () => {
  it("dedupes by seq, or by content when a line has no seq", () => {
    const a: TailLine = { at: 1, kind: "fact", text: "t" };
    expect(mergeLines([a], [{ ...a }, { at: 2, kind: "fact", text: "u" }]).map((l) => l.text)).toEqual(["t", "u"]);
    expect(mergeLines([{ at: 1, kind: "x", text: "a", seq: 3 }], [{ at: 9, kind: "y", text: "b", seq: 3 }])).toHaveLength(1);
  });
});
