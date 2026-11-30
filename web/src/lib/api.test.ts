import { describe, expect, it } from "vitest";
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
