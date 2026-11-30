import { describe, expect, it, vi } from "vitest";
import { ApiError, WolongClient } from "./api";
import { apiError, createMockDaemon, TOKEN } from "../test/daemon";
import { statsResponse, tailView, viewDoc } from "../test/fixtures";

function setup() {
  const d = createMockDaemon(viewDoc());
  d.state.stats = statsResponse();
  d.state.tail = tailView();
  return { d, c: new WolongClient({ token: TOKEN, fetchImpl: d.fetch }) };
}

describe("WolongClient", () => {
  it("health is unauthenticated", async () => {
    const { d, c } = setup();
    expect((await c.health()).status).toBe("ok");
    expect(d.calls[0]!.headers.get("Authorization")).toBeNull();
  });

  it("getView sends If-None-Match and maps 304 to not_modified", async () => {
    const { d, c } = setup();
    const first = await c.getView();
    expect(first.status).toBe("ok");
    const again = await c.getView({ etag: "etag_1" });
    expect(again).toEqual({ status: "not_modified", etag: "etag_1" });
    expect(d.calls[1]!.headers.get("If-None-Match")).toBe("etag_1");
  });

  it("getStats only sends the filters that are set", async () => {
    const { d, c } = setup();
    await c.getStats();
    await c.getStats({ project: "p 1", since: 5, until: 9 });
    expect(d.calls[0]!.search).toBe("");
    expect(new URLSearchParams(d.calls[1]!.search).toString()).toBe("project=p+1&since=5&until=9");
  });

  it("getTail encodes the task id and sends seat/afterSeq only when meaningful", async () => {
    const { d, c } = setup();
    d.state.tail = tailView();
    await c.getTail("task/with space", {});
    await c.getTail("task_x", { seat: "seat_b", afterSeq: 42 });
    await c.getTail("task_x", { afterSeq: 0 });
    expect(d.calls[0]!.path).toBe("/v1/tasks/task%2Fwith%20space/tail");
    expect(d.calls[1]!.search).toBe("?seat=seat_b&afterSeq=42");
    expect(d.calls[2]!.search).toBe("");
  });

  it("turns the server's error envelope into ApiError, keeping outcome", async () => {
    const { d, c } = setup();
    d.state.post = () => apiError(409, "decision_closed", "closed", { reply: "bob did it" });
    const err = await c.resolveDecision("dec_1", 1, "x").catch((e) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 409, code: "decision_closed", outcome: { reply: "bob did it" } });
  });

  it("reports a 401 exactly once for every Operator API endpoint", async () => {
    const endpoints: Array<[string, (c: WolongClient) => Promise<unknown>]> = [
      ["view", (c) => c.getView()],
      ["stats", (c) => c.getStats()],
      ["tail", (c) => c.getTail("task_x")],
      ["resolve", (c) => c.resolveDecision("dec_x", 1, "choice_x")],
      ["task command", (c) => c.taskCommand("task_x", "pause")],
      ["host command", (c) => c.hostCommand("host_x", "drain", "")],
    ];
    for (const [name, invoke] of endpoints) {
      const d = createMockDaemon(viewDoc());
      const onAuthError = vi.fn();
      const c = new WolongClient({ token: "rotated", fetchImpl: d.fetch, onAuthError });
      await expect(invoke(c), name).rejects.toMatchObject({ status: 401 });
      expect(onAuthError, name).toHaveBeenCalledTimes(1);
      expect(onAuthError.mock.calls[0]![0]).toMatchObject({ status: 401, code: "invalid_token" });
    }
  });

  it("reports credential-level 403s but leaves project/task 403s local", async () => {
    for (const code of ["unknown_principal", "wrong_credential_type"] as const) {
      const onAuthError = vi.fn();
      const c = new WolongClient({ token: TOKEN, fetchImpl: (async () => apiError(403, code, "credential cannot use this API")) as typeof fetch, onAuthError });
      await expect(c.getStats()).rejects.toMatchObject({ status: 403, code });
      expect(onAuthError).toHaveBeenCalledTimes(1);
    }

    for (const code of ["no_authority", "human_principal_required"] as const) {
      const onAuthError = vi.fn();
      const c = new WolongClient({ token: TOKEN, fetchImpl: (async () => apiError(403, code, "not allowed here")) as typeof fetch, onAuthError });
      await expect(c.getStats()).rejects.toMatchObject({ status: 403, code });
      expect(onAuthError).not.toHaveBeenCalled();
    }
  });

  it("maps a transport failure to ApiError status 0", async () => {
    const c = new WolongClient({ token: "t", fetchImpl: (async () => Promise.reject(new TypeError("offline"))) as typeof fetch });
    await expect(c.getView()).rejects.toMatchObject({ status: 0, code: "network" });
  });

  it("request bodies carry no keys the server would reject (DisallowUnknownFields)", async () => {
    const { d, c } = setup();
    await c.resolveDecision("d", 7, "c");
    await c.taskCommand("t", "pause");
    await c.hostCommand("h", "drain", "r");
    expect(d.calls.map((x) => Object.keys(x.body as object).sort())).toEqual([["choiceId", "expectedDecisionRevision"], ["command"], ["command", "reason"]]);
  });
});
