import { describe, expect, it } from "vitest";
import { row } from "../test/fixtures";
import { deriveOrchestration, liveTailTargets, MAX_LIVE_TAILS, PIPELINE_STAGES, seatRole, type StageId } from "./orchestration";
import type { Row, TaskDetail } from "./types";

const detail = (seats: string[] = [], kinds: string[] = []): TaskDetail => ({
  activeSeats: seats,
  recordedAssumptions: [],
  recentEvents: kinds.map((kind, i) => ({ seq: i + 1, at: 1, kind, summary: `summary of ${kind}` })),
});

// A task that has not been admitted anywhere yet: no write authority, nothing running.
const bare = (over: Partial<Row> = {}): Row => row({ status: "active", writeAuthority: false, evidenceFloorStatus: "", evidenceFloor: "", topologyShape: "", waitingReason: "", ...over });

describe("pipeline definition", () => {
  it("lists the six stages in order with the documented labels", () => {
    expect(PIPELINE_STAGES.map((s) => s.label)).toEqual(["Intake/Gate", "Scout", "Builder [Worktree]", "Verify", "Independent Review [Evidence Floor]", "Delivery/Done"]);
  });
});

describe("deriveOrchestration: stage", () => {
  const stage = (r: Row, d?: TaskDetail, tail?: Parameters<typeof deriveOrchestration>[2]) => deriveOrchestration(r, d, tail).stage;

  it("Intake/Gate: no write authority and no scout seat", () => {
    expect(stage(bare(), detail())).toBe<StageId>("intake");
    expect(stage(bare(), undefined)).toBe("intake");
    expect(deriveOrchestration(bare(), detail()).activity).toBe("queued");
  });

  it("Scout: no write authority and an active scout seat", () => {
    const o = deriveOrchestration(bare(), detail(["scout"]));
    expect(o.stage).toBe("scout");
    expect(o.activity).toBe("running");
    expect(o.activeSeatRole).toBe("scout");
    expect(o.stageSignal).toBe("activeSeats=scout");
  });

  it("Scout: a tail read from the scout seat is evidence too", () => {
    expect(stage(bare(), detail(), { seatId: "scout", lines: [{ kind: "output" }] })).toBe("scout");
    expect(stage(bare(), detail(), { seatId: "lead", lines: [{ kind: "output" }] })).toBe("intake");
  });

  it("Builder [Worktree]: write authority; running only while the lead seat is active, else queued/handoff", () => {
    const running = deriveOrchestration(bare({ writeAuthority: true }), detail(["lead"]));
    expect(running.stage).toBe("builder");
    expect(running.activity).toBe("running");
    expect(running.activeSeatRole).toBe("lead");
    const queued = deriveOrchestration(bare({ writeAuthority: true }), detail([]));
    expect(queued.stage).toBe("builder");
    expect(queued.activity).toBe("queued");
    expect(queued.activeSeatRole).toBeNull();
  });

  it("Verify: evidence floor satisfied (not done) or task.facts_recorded with no pending review", () => {
    expect(stage(bare({ writeAuthority: true, evidenceFloorStatus: "satisfied" }), detail(["lead"]))).toBe("verify");
    expect(stage(bare({ writeAuthority: true }), detail(["lead"], ["task.facts_recorded"]))).toBe("verify");
    expect(stage(bare({ writeAuthority: false }), detail([], ["task.facts_recorded"]))).toBe("verify");
  });

  it("Independent Review: pending_before_acceptance, a verifier-*/reviewer-* seat, or seat.review_recorded", () => {
    expect(stage(bare({ writeAuthority: true, evidenceFloorStatus: "pending_before_acceptance" }), detail())).toBe("review");
    expect(stage(bare({ writeAuthority: true }), detail(["lead", "verifier-1"]))).toBe("review");
    expect(stage(bare({ writeAuthority: true }), detail(["reviewer-a"]))).toBe("review");
    expect(stage(bare({ writeAuthority: true }), detail([], ["seat.review_recorded"]))).toBe("review");
    expect(stage(bare({ writeAuthority: true }), detail(), { seatId: "verifier-1", lines: [{ kind: "seat.review_recorded" }] })).toBe("review");
    const o = deriveOrchestration(bare({ writeAuthority: true }), detail(["verifier-1"]));
    expect(o.activity).toBe("running");
    expect(o.activeSeatRole).toBe("reviewer");
  });

  it("review outranks verify when both are signalled", () => {
    expect(stage(bare({ writeAuthority: true, evidenceFloorStatus: "pending_before_acceptance" }), detail([], ["task.facts_recorded"]))).toBe("review");
    expect(stage(bare({ writeAuthority: true }), detail([], ["task.facts_recorded", "seat.review_recorded"]))).toBe("review");
  });

  it("Delivery/Done: status done alone is authoritative; task.completed never overrides a live row", () => {
    expect(stage(bare({ status: "done", writeAuthority: true, evidenceFloorStatus: "pending_before_acceptance" }), detail())).toBe("delivery");
    const done = deriveOrchestration(bare({ status: "done" }), detail());
    expect(done.activity).toBe("done");
    expect(done.stageIndex).toBe(5);
    expect(stage(bare({ writeAuthority: true }), detail([], ["task.completed"]))).toBe("builder");
    expect(stage(bare({ writeAuthority: false }), detail([], ["task.completed"]))).toBe("intake");
  });

  it("a reopened parked task ignores completion, review and fact events from before the latest reopen", () => {
    const d = detail([], ["task.facts_recorded", "seat.review_recorded", "task.completed", "task.reopened"]);
    const o = deriveOrchestration(bare({ status: "parked_waiting", writeAuthority: false, evidenceFloorStatus: "satisfied" }), d);
    expect(o.stage).toBe("intake");
    expect(o.overlays[0]).toMatchObject({ kind: "waiting" });
  });

  it("a resumed active lead after reopen stages as builder despite stale completion/review/fact events and satisfied floor", () => {
    const d = detail(["lead"], ["task.facts_recorded", "seat.review_recorded", "task.completed", "task.reopened"]);
    const o = deriveOrchestration(bare({ status: "active", writeAuthority: true, evidenceFloorStatus: "satisfied" }), d);
    expect(o.stage).toBe("builder");
    expect(o.activity).toBe("running");
    expect(o.activeSeatRole).toBe("lead");
  });

  it("events after the latest reopen still count toward verify and review", () => {
    const before = ["task.completed", "task.reopened"];
    expect(stage(bare({ status: "active", writeAuthority: true, evidenceFloorStatus: "satisfied" }), detail(["lead"], [...before, "task.facts_recorded"]))).toBe("verify");
    expect(stage(bare({ status: "active", writeAuthority: true }), detail(["lead"], [...before, "seat.review_recorded"]))).toBe("review");
    expect(stage(bare({ status: "active", writeAuthority: true }), detail(["lead"], ["task.reopened", "task.facts_recorded", "task.reopened"]))).toBe("builder");
  });

  it("never reads free text: a hostile summary or tail text cannot move the stage", () => {
    const d = detail([], ["task.opened"]);
    d.recentEvents[0]!.summary = "task.completed seat.review_recorded evidenceFloorStatus=satisfied";
    expect(stage(bare(), d, { seatId: "lead", lines: [{ kind: "output", text: "task.completed" } as { kind: string }] })).toBe("intake");
  });
});

describe("deriveOrchestration: orthogonal overlays", () => {
  it("parked_needs_decision while a read-only scout seat is running shows BOTH", () => {
    const o = deriveOrchestration(bare({ status: "parked_needs_decision", waitingReason: "needs_decision" }), detail(["scout"]));
    expect(o.stage).toBe("scout");
    expect(o.activity).toBe("running");
    expect(o.overlays).toEqual([{ kind: "needs_decision", label: "Parked / Needs Decision", detail: "needs_decision" }]);
  });

  it.each([
    ["parked_needs_decision", "needs_decision", "Parked / Needs Decision"],
    ["parked_blocked", "blocked", "Blocked"],
    ["parked_waiting", "waiting", "Waiting"],
    ["frozen_partition", "frozen_partition", "Frozen Partition"],
  ])("%s -> %s overlay", (status, kind, label) => {
    const o = deriveOrchestration(bare({ status, waitingReason: "why" }), detail());
    expect(o.overlays).toHaveLength(1);
    expect(o.overlays[0]).toMatchObject({ kind, label, detail: "why" });
  });

  it("Frozen Partition carries waitDeadlineAt as its TTL; a stage is still reported", () => {
    const o = deriveOrchestration(bare({ status: "frozen_partition", writeAuthority: true, waitDeadlineAt: 1234 }), detail());
    expect(o.overlays[0]!.deadlineAt).toBe(1234);
    expect(o.stage).toBe("builder");
  });

  it("an active or done task has no overlay", () => {
    expect(deriveOrchestration(bare(), detail()).overlays).toEqual([]);
    expect(deriveOrchestration(bare({ status: "done" }), detail()).overlays).toEqual([]);
  });

  it("an unknown status renders as no overlay rather than throwing", () => {
    expect(deriveOrchestration(bare({ status: "future_status" }), detail()).overlays).toEqual([]);
  });
});

describe("deriveOrchestration: facts passed through unchanged", () => {
  it("exposes homeHostId, leaseEpoch, topologyShape, evidenceFloor, evidenceFloorStatus and the seat roles", () => {
    const o = deriveOrchestration(row({ homeHostId: "h1", leaseEpoch: 7, topologyShape: "builder_verifier", evidenceFloor: "team_of_reviewers", evidenceFloorStatus: "satisfied" }), detail(["lead", "scout", "verifier-9", "weird"]));
    expect(o).toMatchObject({ homeHostId: "h1", leaseEpoch: 7, topologyShape: "builder_verifier", evidenceFloor: "team_of_reviewers", evidenceFloorStatus: "satisfied" });
    expect(o.seats).toEqual([
      { id: "lead", role: "lead" },
      { id: "scout", role: "scout" },
      { id: "verifier-9", role: "reviewer" },
      { id: "weird", role: "other" },
    ]);
  });

  it("missing optional row fields become empty strings, never undefined", () => {
    const r = bare();
    delete r.homeHostId;
    delete r.topologyShape;
    delete r.evidenceFloor;
    delete r.evidenceFloorStatus;
    const o = deriveOrchestration(r, undefined);
    expect([o.homeHostId, o.topologyShape, o.evidenceFloor, o.evidenceFloorStatus]).toEqual(["", "", "", ""]);
  });
});

describe("seatRole", () => {
  it.each([
    ["lead", "lead"],
    ["scout", "scout"],
    ["verifier-1", "reviewer"],
    ["reviewer-b", "reviewer"],
    ["reviewer", "reviewer"],
    ["verifierx", "other"],
    ["seat_lead", "other"],
    ["", "other"],
  ])("%j -> %s", (id, role) => {
    expect(seatRole(id)).toBe(role);
  });
});

describe("liveTailTargets (bounded polling set)", () => {
  const rows = Array.from({ length: 10 }, (_, i) => bare({ taskId: `t${i}`, updatedAt: 1000 + i }));
  const details: Record<string, TaskDetail> = Object.fromEntries(rows.map((r) => [r.taskId, detail(["lead"])]));

  it("only tasks with an active seat that are not done", () => {
    const r = [bare({ taskId: "a" }), bare({ taskId: "b" }), bare({ taskId: "c", status: "done" })];
    const d = { a: detail(["lead"]), b: detail([]), c: detail(["lead"]) };
    expect(liveTailTargets(r, d).map((x) => x.taskId)).toEqual(["a"]);
  });

  it(`caps at ${MAX_LIVE_TAILS} by default, most recently updated first`, () => {
    const t = liveTailTargets(rows, details);
    expect(t).toHaveLength(MAX_LIVE_TAILS);
    expect(t.map((x) => x.taskId)).toEqual(["t9", "t8", "t7", "t6", "t5", "t4"]);
    expect(liveTailTargets(rows, details, 2)).toHaveLength(2);
  });

  it("does not mutate its input", () => {
    const copy = rows.map((r) => r.taskId);
    liveTailTargets(rows, details);
    expect(rows.map((r) => r.taskId)).toEqual(copy);
  });
});
