// Pure derivation of a task's live orchestration picture from ViewDoc v1 (+ optionally a TailView).
//
// Two orthogonal things are derived and never merged:
//   * the pipeline STAGE  - how far the task has progressed:
//       Intake/Gate -> Scout -> Builder [Worktree] -> Verify -> Independent Review [Evidence Floor] -> Delivery/Done
//   * the operational OVERLAYS - why it is not simply moving: Parked / Needs Decision, Blocked, Waiting,
//     Frozen Partition.
// A task can be `parked_needs_decision` while a read-only `scout` seat is still running; both are reported.
//
// Only trusted, daemon-originated signals feed the derivation: row fields, `activeSeats[]` ids,
// `recentEvents[].kind` and `tail.seatId` / `tail.lines[].kind`. Free text (title, summaries, tail text,
// externalRef) is attacker-influenced and is never read here.

import type { Row, TailLine, TaskDetail } from "./types";

export type StageId = "intake" | "scout" | "builder" | "verify" | "review" | "delivery";

export interface StageDef {
  id: StageId;
  label: string;
  /** One word, for dense rows. */
  short: string;
}

export const PIPELINE_STAGES: readonly StageDef[] = [
  { id: "intake", label: "Intake/Gate", short: "Intake" },
  { id: "scout", label: "Scout", short: "Scout" },
  { id: "builder", label: "Builder [Worktree]", short: "Build" },
  { id: "verify", label: "Verify", short: "Verify" },
  { id: "review", label: "Independent Review [Evidence Floor]", short: "Review" },
  { id: "delivery", label: "Delivery/Done", short: "Deliver" },
];

export type OverlayKind = "needs_decision" | "blocked" | "waiting" | "frozen_partition";

export interface Overlay {
  kind: OverlayKind;
  label: string;
  /** Daemon-supplied `waitingReason`, shown as text. */
  detail?: string;
  /** Unix ms; only on a frozen partition (its TTL). */
  deadlineAt?: number;
}

export type SeatRole = "lead" | "scout" | "reviewer" | "other";

export interface SeatInfo {
  /** The seat id exactly as the daemon sent it. */
  id: string;
  role: SeatRole;
}

/** What the stage is doing right now. */
export type StageActivity = "done" | "running" | "queued" | "idle";

export interface TaskOrchestration {
  taskId: string;
  stage: StageId;
  stageIndex: number;
  stageLabel: string;
  /** The signal that decided the stage, e.g. `evidenceFloorStatus=pending_before_acceptance`. Machine-readable, never free text. */
  stageSignal: string;
  activity: StageActivity;
  overlays: Overlay[];
  seats: SeatInfo[];
  /** The seat role that matches the stage, else the first active seat's role; null when no seat is active. */
  activeSeatRole: SeatRole | null;
  homeHostId: string;
  leaseEpoch: number;
  topologyShape: string;
  evidenceFloor: string;
  evidenceFloorStatus: string;
}

/** Optional live evidence from a TailView for the same task. */
export interface TailSignal {
  seatId: string;
  lines: Pick<TailLine, "kind">[];
}

const LEAD = "lead";
const SCOUT = "scout";

export function seatRole(seatId: string): SeatRole {
  if (seatId === LEAD) return "lead";
  if (seatId === SCOUT) return "scout";
  if (/^(verifier|reviewer)([-_:.].*)?$/i.test(seatId)) return "reviewer";
  return "other";
}

export function seatRoleLabel(role: SeatRole): string {
  return role === "lead" ? "builder" : role === "scout" ? "read-only" : role === "reviewer" ? "independent reviewer" : "seat";
}

function stageIndexOf(id: StageId): number {
  return PIPELINE_STAGES.findIndex((s) => s.id === id);
}

function deriveOverlays(row: Row): Overlay[] {
  const out: Overlay[] = [];
  switch (row.status) {
    case "parked_needs_decision":
      out.push({ kind: "needs_decision", label: "Parked / Needs Decision", detail: row.waitingReason || undefined });
      break;
    case "parked_blocked":
      out.push({ kind: "blocked", label: "Blocked", detail: row.waitingReason || undefined });
      break;
    case "parked_waiting":
      out.push({ kind: "waiting", label: "Waiting", detail: row.waitingReason || undefined });
      break;
    case "frozen_partition":
      out.push({ kind: "frozen_partition", label: "Frozen Partition", detail: row.waitingReason || undefined, deadlineAt: row.waitDeadlineAt ?? undefined });
      break;
    default:
      break;
  }
  return out;
}

export function deriveOrchestration(row: Row, detail: TaskDetail | undefined, tail?: TailSignal): TaskOrchestration {
  const seats: SeatInfo[] = (detail?.activeSeats ?? []).map((id) => ({ id, role: seatRole(id) }));
  const has = (r: SeatRole) => seats.some((s) => s.role === r);
  const detailEvents = detail?.recentEvents ?? [];
  let reopenedSeq: number | null = null;
  for (const e of detailEvents) {
    if (e.kind === "task.reopened" && (reopenedSeq === null || e.seq > reopenedSeq)) reopenedSeq = e.seq;
  }
  const epochEvents = reopenedSeq === null ? detailEvents : detailEvents.filter((e) => e.seq > reopenedSeq);
  const eventKinds = new Set<string>([...epochEvents.map((e) => e.kind), ...(tail?.lines ?? []).map((l) => l.kind)]);
  const floorStatus = row.evidenceFloorStatus ?? "";
  const floorSatisfied = floorStatus === "satisfied" && (reopenedSeq === null || eventKinds.has("task.facts_recorded"));
  const resumedLead = reopenedSeq !== null && row.status === "active" && has("lead") && !has("reviewer") && floorStatus !== "pending_before_acceptance";

  let stage: StageId;
  let signal: string;
  if (row.status === "done") {
    stage = "delivery";
    signal = "status=done";
  } else if (floorStatus === "pending_before_acceptance" || has("reviewer") || eventKinds.has("seat.review_recorded")) {
    stage = "review";
    signal = floorStatus === "pending_before_acceptance" ? "evidenceFloorStatus=pending_before_acceptance" : has("reviewer") ? "activeSeats=reviewer" : "event=seat.review_recorded";
  } else if (floorSatisfied || eventKinds.has("task.facts_recorded")) {
    stage = "verify";
    signal = floorSatisfied ? "evidenceFloorStatus=satisfied" : "event=task.facts_recorded";
  } else if (row.writeAuthority || resumedLead) {
    stage = "builder";
    signal = row.writeAuthority ? "writeAuthority=true" : "event=task.reopened activeSeats=lead";
  } else if (has("scout") || tail?.seatId === SCOUT) {
    stage = "scout";
    signal = has("scout") ? "activeSeats=scout" : "tail.seatId=scout";
  } else {
    stage = "intake";
    signal = "writeAuthority=false";
  }

  let activity: StageActivity;
  switch (stage) {
    case "delivery":
      activity = "done";
      break;
    case "builder":
      activity = has("lead") ? "running" : "queued";
      break;
    case "scout":
      activity = has("scout") ? "running" : "idle";
      break;
    case "review":
      activity = has("reviewer") ? "running" : "queued";
      break;
    case "verify":
      activity = seats.length > 0 ? "running" : "idle";
      break;
    default:
      activity = "queued";
  }

  const preferred: Partial<Record<StageId, SeatRole>> = { scout: "scout", builder: "lead", review: "reviewer" };
  const want = preferred[stage];
  const active = (want && seats.find((s) => s.role === want)) || seats[0];

  return {
    taskId: row.taskId,
    stage,
    stageIndex: stageIndexOf(stage),
    stageLabel: PIPELINE_STAGES[stageIndexOf(stage)].label,
    stageSignal: signal,
    activity,
    overlays: deriveOverlays(row),
    seats,
    activeSeatRole: active ? active.role : null,
    homeHostId: row.homeHostId ?? "",
    leaseEpoch: row.leaseEpoch,
    topologyShape: row.topologyShape ?? "",
    evidenceFloor: row.evidenceFloor ?? "",
    evidenceFloorStatus: floorStatus,
  };
}

/** Most tasks whose tail is polled live at once. Bounds the request rate regardless of board size. */
export const MAX_LIVE_TAILS = 6;

/**
 * Tasks worth a live TailView preview: not done and holding at least one active seat, most recently
 * updated first, capped at `limit`. Everything else is shown without polling.
 */
export function liveTailTargets(rows: Row[], details: Record<string, TaskDetail>, limit = MAX_LIVE_TAILS): Row[] {
  return rows
    .filter((r) => r.status !== "done" && (details[r.taskId]?.activeSeats.length ?? 0) > 0)
    .sort((a, b) => b.updatedAt - a.updatedAt || a.taskId.localeCompare(b.taskId))
    .slice(0, limit);
}
