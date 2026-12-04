import { describe, expect, it } from "vitest";
import { buildSeatGroups, mergeSeats, meterText, providerOf, sumUsage, type TaskInfo } from "./seatTree";
import type { SeatHost, SeatRecord } from "./types";

const T = 1_795_000_000_000;

function seat(over: Partial<SeatRecord> = {}): SeatRecord {
  return { slotId: "s1", taskId: "t1", projectId: "p", hostId: "h1", seatId: "lead", role: "lead", driverId: "codex", readOnly: false, state: "released", startedAt: T, releasedAt: T + 60_000, durationMs: 60_000, ...over };
}
function host(over: Partial<SeatHost> = {}): SeatHost {
  return { hostId: "h1", label: "box-one", status: "online", draining: false, quotaUsed: 0, quotaLimit: 4, quotaIdle: 4, ...over };
}
const reported = (totalTokens: number, costUsd?: number) => ({ source: "reported", inputTokens: totalTokens, outputTokens: 0, cacheReadTokens: 0, cacheWriteTokens: 0, totalTokens, ...(costUsd === undefined ? {} : { costUsd }) });
const noTasks = new Map<string, TaskInfo>();

describe("usage is never rounded to zero when it is unknown", () => {
  it("prints tokens, and dollars only when every reporting seat carried a price", () => {
    expect(meterText(sumUsage([seat({ usage: reported(1_200_000, 0.4) }), seat({ slotId: "s2", usage: reported(300_000, 0.1) })]))).toBe("$0.50 · 1.5M tokens");
    expect(meterText(sumUsage([seat({ usage: reported(1_200_000, 0.4) }), seat({ slotId: "s2", usage: reported(300_000) })]))).toBe("1.5M tokens");
  });

  it("keeps a reported zero as a zero", () => {
    expect(meterText(sumUsage([seat({ usage: reported(0, 0) })]))).toBe("$0.00 · 0 tokens");
  });

  it("marks a sum as a floor when some seats did not report", () => {
    expect(meterText(sumUsage([seat({ usage: reported(900) }), seat({ slotId: "s2" })]))).toBe("900+ tokens");
    expect(meterText(sumUsage([seat({ usage: reported(900) }), seat({ slotId: "s2", usage: { source: "unavailable" } })]))).toBe("900+ tokens");
    expect(meterText(sumUsage([seat({ usage: reported(900, 0.2) }), seat({ slotId: "s2" })]))).toBe("$0.20+ · 900+ tokens");
    // A seat still running has simply not reported yet: the sum so far is not marked as short.
    expect(meterText(sumUsage([seat({ usage: reported(900) }), seat({ slotId: "s2", state: "active", releasedAt: undefined })]))).toBe("900 tokens");
  });

  it("names the reason when there is no figure at all", () => {
    expect(meterText(sumUsage([seat({ state: "active", releasedAt: undefined })]))).toBe("No usage yet");
    expect(meterText(sumUsage([seat({ usage: { source: "unavailable" } })]))).toBe("Usage unavailable");
    expect(meterText(sumUsage([seat()]))).toBe("No usage reported");
    expect(meterText(sumUsage([]))).toBe("No seats");
  });
});

describe("hosts are the groups; each task is a tree of its seats", () => {
  const seats = [
    seat({ slotId: "a1", taskId: "t_old", seatId: "lead", role: "lead", startedAt: T, usage: reported(1000) }),
    seat({ slotId: "a2", taskId: "t_old", seatId: "verifier-1", role: "verifier", model: "gpt-x", readOnly: true, startedAt: T + 5_000 }),
    seat({ slotId: "b1", taskId: "t_live", seatId: "scout", role: "", state: "active", releasedAt: undefined, startedAt: T - 50_000, durationMs: 120_000 }),
    seat({ slotId: "c1", taskId: "t_new", hostId: "h2", startedAt: T + 90_000 }),
  ];
  const hosts = [host({ quotaUsed: 1, quotaIdle: 3 }), host({ hostId: "h2", label: "", status: "partitioned", quotaIdle: 0 }), host({ hostId: "h3", label: "spare", quotaLimit: 0, quotaIdle: 0 })];
  const tasks = new Map<string, TaskInfo>([["t_old", { title: "Ship the parser", word: "Done", status: "done" }]]);
  const groups = buildSeatGroups(seats, hosts, tasks);

  it("lists every host, including one that never ran a seat", () => {
    expect(groups.map((g) => [g.hostId, g.seats, g.running])).toEqual([
      ["h1", 3, 1],
      ["h2", 1, 0],
      ["h3", 0, 0],
    ]);
    const [h1, h2, h3] = groups;
    expect([h1!.name, h1!.statusWord, h1!.status]).toEqual(["box-one", "1 running", "running"]);
    expect([h2!.name, h2!.statusWord, h2!.status]).toEqual(["h2", "Partitioned", "failed"]);
    expect([h3!.statusWord, h3!.status, h3!.tasks]).toEqual(["Online", "done", []]);
  });

  it("puts the task with a live seat first, then the most recent, and names tasks from the board", () => {
    const [live, old] = groups[0]!.tasks;
    expect([live!.name, live!.statusWord, live!.status, live!.taskId]).toEqual(["t_live", "Running", "running", "t_live"]);
    expect([old!.name, old!.statusWord, old!.status, old!.task]).toEqual(["Ship the parser", "Done", "done", "t_old · 2 seats · 2m 0s seat time"]);
    expect(old!.meter).toBe("1K+ tokens");
  });

  it("lists a task's seats in the order they started, each in the ledger's own words", () => {
    const [lead, verifier] = groups[0]!.tasks[1]!.children!;
    expect([lead!.name, lead!.model, lead!.task, lead!.statusWord, lead!.status, lead!.started, lead!.ended]).toEqual(["Lead", "codex", undefined, "Released", "stopped", T, T + 60_000]);
    expect([verifier!.name, verifier!.model, verifier!.task]).toEqual(["Verifier", "gpt-x", "verifier-1 · codex · read-only"]);
    // A seat whose role the ledger does not know goes by its seat id, and a live seat has no end.
    const scout = groups[0]!.tasks[0]!.children![0]!;
    expect([scout.name, scout.statusWord, scout.ended, scout.meter]).toEqual(["scout", "Running", undefined, "No usage yet"]);
  });

  it("keeps a seat whose host the roster does not list", () => {
    const orphan = buildSeatGroups([seat({ hostId: "ghost" })], [], noTasks);
    expect(orphan.map((g) => [g.hostId, g.statusWord, g.tasks.length])).toEqual([["ghost", "Not listed", 1]]);
    expect(orphan[0]!.tasks[0]!.statusWord).toBe("Off the board");
  });

  it("gives every card an id that is unique across hosts", () => {
    const sameTask = buildSeatGroups([seat({ slotId: "x1" }), seat({ slotId: "x2", hostId: "h2" })], [host(), host({ hostId: "h2" })], noTasks);
    const ids = sameTask.flatMap((g) => g.tasks.flatMap((t) => [t.id, ...(t.children ?? []).map((c) => c.id)]));
    expect(ids).toEqual(["task:h1:t1", "seat:x1", "task:h2:t1", "seat:x2"]);
  });

  it("starts with every finished squad folded and the running one open", () => {
    expect(groups[0]!.collapsed).toEqual(["task:h1:t_old"]);
    expect(groups[1]!.collapsed).toEqual(["task:h2:t_new"]);
    expect(groups[2]!.collapsed).toEqual([]);
  });
});

describe("whose mark a seat carries", () => {
  it("goes by the driver when the driver belongs to one provider", () => {
    expect(providerOf("codex")).toBe("openai");
    expect(providerOf("claude-code", "some-future-model")).toBe("anthropic");
    expect(providerOf("Claude")).toBe("anthropic");
    // A single-provider driver wins over whatever the model string looks like.
    expect(providerOf("codex", "claude-sonnet-5-5")).toBe("openai");
  });

  it("goes by the model for a driver that can run anyone's", () => {
    expect(providerOf("devin", "gemini-4-neon-high")).toBe("google");
    expect(providerOf("devin", "claude-sonnet-5-5")).toBe("anthropic");
    expect(providerOf("cursor", "GPT-6.2-codex")).toBe("openai");
  });

  it("claims no provider it cannot tell", () => {
    expect(providerOf("devin")).toBeNull();
    expect(providerOf("devin", "swe-2-1-medium")).toBeNull();
    expect(providerOf("", "")).toBeNull();
    // A name that merely contains a provider's word is not a match.
    expect(providerOf("my-codex-fork", "not-claude")).toBeNull();
  });

  it("is carried on every seat card, never on a task card", () => {
    const [g] = buildSeatGroups([seat({ driverId: "devin", model: "gemini-4" })], [host()], noTasks);
    expect([g!.tasks[0]!.provider, g!.tasks[0]!.children![0]!.provider, g!.tasks[0]!.children![0]!.driverId]).toEqual([undefined, "google", "devin"]);
  });
});

describe("mergeSeats", () => {
  it("lets the fresh record win and keeps newest first", () => {
    const merged = mergeSeats([seat({ slotId: "a", startedAt: 1, state: "active" }), seat({ slotId: "b", startedAt: 3 })], [seat({ slotId: "a", startedAt: 1, state: "released" }), seat({ slotId: "c", startedAt: 2 })]);
    expect(merged.map((s) => [s.slotId, s.state])).toEqual([
      ["b", "released"],
      ["c", "released"],
      ["a", "released"],
    ]);
  });
});
