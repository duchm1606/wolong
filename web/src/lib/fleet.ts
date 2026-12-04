// Maps ViewDoc v1 onto the props of the adapted Confluence fleet / queue components. Pure; it only reads fields
// the contract defines (it never invents a cost, driver, model or seat object the ViewDoc does not carry).

import type { FleetAgent, FleetStatus } from "../components/confluence/agent-fleet";
import type { QueueGroup, QueueLane, QueueStat, QueueTone } from "../components/confluence/agent-queue";
import { humanize } from "./format";
import { deriveOrchestration, seatRoleLabel, type TaskOrchestration } from "./orchestration";
import type { Host, Row, ViewDoc } from "./types";

export const UNPLACED_HOST_ID = "unplaced";

export interface TaskPicture {
  row: Row;
  orch: TaskOrchestration;
}

/** Orchestration for every board row, in board order. */
export function pictures(doc: ViewDoc): TaskPicture[] {
  return doc.board.rows.map((row) => ({ row, orch: deriveOrchestration(row, doc.details[row.taskId]) }));
}

function hostStatus(h: Host): { status: FleetStatus; label: string } {
  switch (h.status) {
    case "online":
      return { status: h.quotaUsed > 0 ? "running" : "queued", label: "Online" };
    case "draining":
      return { status: "waiting", label: "Draining" };
    case "partitioned":
      return { status: "failed", label: "Partitioned" };
    case "dead":
      return { status: "stopped", label: "Dead" };
    default:
      return { status: "queued", label: humanize(h.status || "unknown") };
  }
}

function taskStatus({ row, orch }: TaskPicture): { status: FleetStatus; label: string } {
  switch (row.status) {
    case "done":
      return { status: "done", label: "Done" };
    case "parked_needs_decision":
      return { status: "waiting", label: "Needs decision" };
    case "parked_blocked":
      return { status: "failed", label: "Blocked" };
    case "parked_waiting":
      return { status: "queued", label: "Waiting" };
    case "frozen_partition":
      return { status: "failed", label: "Frozen" };
    case "active":
      return orch.seats.length > 0 ? { status: "running", label: "Running" } : { status: "queued", label: "No active seat" };
    default:
      return { status: "queued", label: humanize(row.status || "unknown") };
  }
}

function taskAgent(p: TaskPicture): FleetAgent {
  const { row, orch } = p;
  const s = taskStatus(p);
  return {
    id: `task:${row.taskId}`,
    taskId: row.taskId,
    name: row.title || row.taskId,
    model: orch.stageLabel,
    task: row.taskId,
    status: s.status,
    label: s.label,
    started: row.updatedAt,
    startedTitle: "time since this task last changed",
    children: orch.seats.map((seat) => ({
      id: `seat:${row.taskId}:${seat.id}`,
      taskId: row.taskId,
      name: seat.id,
      model: seatRoleLabel(seat.role),
      task: "active seat",
      status: "running" as const,
      label: "Active",
    })),
  };
}

/** Hosts -> the tasks homed there -> each task's active seats. Done tasks are left out unless asked for. */
export function buildFleet(doc: ViewDoc, opts: { showDone?: boolean; liveOnly?: boolean } = {}): FleetAgent[] {
  // liveOnly: just the tasks holding a seat right now, i.e. what each host is actually running.
  const all = pictures(doc).filter((p) => (opts.showDone || p.row.status !== "done") && (!opts.liveOnly || p.orch.seats.length > 0));
  const known = new Set(doc.hosts.map((h) => h.hostId));
  const hosts: FleetAgent[] = doc.hosts.map((h) => {
    const s = hostStatus(h);
    return {
      id: `host:${h.hostId}`,
      name: h.label || h.hostId,
      model: `${h.quotaUsed}/${h.quotaLimit || "∞"} seat slots`,
      task: `${h.openTasksCount}/${h.openTasksLimit || "∞"} open tasks`,
      status: s.status,
      label: s.label,
      started: h.lastHeartbeatAt,
      startedTitle: "time since this host's last heartbeat",
      children: all.filter((p) => p.row.homeHostId === h.hostId).map(taskAgent),
    };
  });
  const unplaced = all.filter((p) => !p.row.homeHostId || !known.has(p.row.homeHostId));
  if (unplaced.length > 0) {
    hosts.push({
      id: UNPLACED_HOST_ID,
      name: "No known home host",
      task: "Tasks without a registered home host",
      status: "queued",
      label: "Unplaced",
      children: unplaced.map(taskAgent),
    });
  }
  return hosts;
}

const pct = (used: number, cap: number) => (cap > 0 ? used / cap : 0);

export interface QueueModel {
  stats: QueueStat[];
  lanes: QueueLane[];
  groups: QueueGroup[];
  running: number;
}

export function buildQueue(doc: ViewDoc, pics: TaskPicture[] = pictures(doc)): QueueModel {
  const open = pics.filter((p) => p.row.status !== "done");
  const running = open.reduce((n, p) => n + p.orch.seats.length, 0);
  const parked = open.filter((p) => p.row.status !== "active").length;
  const s = doc.summary;
  const slotTone: QueueTone = s.slotsCapacity > 0 && s.slotsUsed >= s.slotsCapacity ? "error" : pct(s.slotsUsed, s.slotsCapacity) >= 0.75 ? "warn" : "ok";
  const stats: QueueStat[] = [
    { label: "Hosts online", value: s.hostsDegraded > 0 ? `${s.hostsOnline} (+${s.hostsDegraded} degraded)` : String(s.hostsOnline), tone: s.hostsDegraded > 0 ? "warn" : "ok" },
    { label: "Seat slots", value: `${s.slotsUsed}/${s.slotsCapacity || "∞"}`, tone: slotTone },
    { label: "Active seats", value: String(running) },
    { label: "Parked", value: String(parked), tone: parked > 0 ? "warn" : undefined },
  ];
  const lanes: QueueLane[] = doc.hosts.map((h) => {
    const hs = hostStatus(h);
    const tone: QueueTone = h.status === "online" ? "ok" : h.status === "draining" ? "warn" : h.status === "dead" || h.status === "partitioned" ? "error" : "muted";
    return {
      id: h.hostId,
      name: h.label || h.hostId,
      statusLabel: hs.label,
      tone,
      used: h.quotaUsed,
      capacity: h.quotaLimit,
      caption: `${h.openTasksCount}/${h.openTasksLimit || "∞"} open tasks`,
    };
  });
  const group = (id: string, label: string, tone: QueueTone, pick: (p: TaskPicture) => boolean): QueueGroup => ({
    id,
    label,
    tone,
    jobs: open
      .filter(pick)
      .map((p) => ({ id: p.row.taskId, name: p.row.title || p.row.taskId, meta: p.orch.stageLabel, since: p.row.updatedAt })),
  });
  const groups: QueueGroup[] = [
    group("needs_decision", "Needs decision", "warn", (p) => p.row.status === "parked_needs_decision"),
    group("blocked", "Blocked", "error", (p) => p.row.status === "parked_blocked"),
    group("frozen", "Frozen partition", "error", (p) => p.row.status === "frozen_partition"),
    group("waiting", "Waiting", "muted", (p) => p.row.status === "parked_waiting"),
    group("no_seat", "Active, no seat running", "muted", (p) => p.row.status === "active" && p.orch.seats.length === 0),
  ];
  return { stats, lanes, groups, running };
}
