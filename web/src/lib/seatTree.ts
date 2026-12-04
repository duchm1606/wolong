import { compact, duration, sentence } from "./format";
import type { SeatHost, SeatRecord } from "./types";

/** The six states the tree component can draw. */
export type TreeStatus = "queued" | "running" | "waiting" | "done" | "failed" | "stopped";

/** One card of a tree: a task, or a seat that worked on it. */
export interface TreeNode {
  id: string;
  kind: "task" | "seat";
  name: string;
  status: TreeStatus;
  statusWord: string;
  model?: string;
  task?: string;
  /** Usage in words. Always set, so the component never falls back to a summed dollar figure. */
  meter: string;
  started?: number;
  ended?: number;
  /** Set on task and seat cards: what a click opens. */
  taskId?: string;
  /** Seat cards: the driver that ran the seat, and the provider it stands for when Wolong can tell. */
  driverId?: string;
  provider?: Provider | null;
  children?: TreeNode[];
}

/** The model providers a seat card can show a mark for. */
export type Provider = "anthropic" | "openai" | "google";

const BY_DRIVER: [RegExp, Provider][] = [
  [/^claude(-|$)/, "anthropic"],
  [/^codex(-|$)/, "openai"],
  [/^gemini(-|$)/, "google"],
];
const BY_MODEL: [RegExp, Provider][] = [
  [/^claude|^(opus|sonnet|haiku)\b/, "anthropic"],
  [/^(gpt|chatgpt|codex|o\d)/, "openai"],
  [/^gemini/, "google"],
];

/**
 * Whose mark a seat carries. The driver decides when it belongs to one provider (codex, claude-code); a driver that
 * can run anyone's model (devin, cursor) goes by the model it reported; anything else has no mark.
 */
export function providerOf(driverId: string, model?: string): Provider | null {
  const driver = driverId.trim().toLowerCase();
  const byDriver = BY_DRIVER.find(([re]) => re.test(driver));
  if (byDriver) return byDriver[1];
  const name = (model ?? "").trim().toLowerCase();
  return BY_MODEL.find(([re]) => re.test(name))?.[1] ?? null;
}

/** What the board knows about a task; the roster itself only carries ids. */
export interface TaskInfo {
  title: string;
  word: string;
  status: TreeStatus;
}

export interface UsageSum {
  /** Tokens across the seats that reported. */
  tokens: number;
  /** Dollars, only when every reporting seat carried a price; null otherwise (unknown, not free). */
  cost: number | null;
  reported: number;
  unavailable: number;
  /** Released without any report. */
  silent: number;
  /** Still running, nothing reported yet. */
  pending: number;
}

export function sumUsage(seats: SeatRecord[]): UsageSum {
  const u: UsageSum = { tokens: 0, cost: 0, reported: 0, unavailable: 0, silent: 0, pending: 0 };
  for (const s of seats) {
    if (!s.usage) {
      if (s.state === "active") u.pending++;
      else u.silent++;
    } else if (s.usage.source !== "reported") {
      u.unavailable++;
    } else {
      u.reported++;
      u.tokens += s.usage.totalTokens ?? 0;
      if (s.usage.costUsd === undefined) u.cost = null;
      else if (u.cost !== null) u.cost += s.usage.costUsd;
    }
  }
  if (u.reported === 0) u.cost = null;
  return u;
}

function usd(n: number): string {
  if (n > 0 && n < 0.005) return "<$0.01";
  return `$${n < 10 ? n.toFixed(2) : Math.round(n).toLocaleString("en-US")}`;
}

/** Usage as one short phrase. A sum that leaves seats out is marked as a floor ("+"), and no report is never printed as zero. */
export function meterText(u: UsageSum): string {
  if (u.reported === 0) {
    if (u.unavailable === 0 && u.silent === 0) return u.pending > 0 ? "No usage yet" : "No seats";
    return u.silent === 0 && u.pending === 0 ? "Usage unavailable" : "No usage reported";
  }
  const tokens = `${compact(u.tokens)} tokens`;
  const figure = u.cost === null ? tokens : `${usd(u.cost)} · ${tokens}`;
  // A sum that leaves seats out is a floor: "3M+ tokens".
  if (u.unavailable + u.silent === 0) return figure;
  return u.cost === null ? `${compact(u.tokens)}+ tokens` : `${usd(u.cost)}+ · ${compact(u.tokens)}+ tokens`;
}

const byStart = (a: SeatRecord, b: SeatRecord) => a.startedAt - b.startedAt || a.slotId.localeCompare(b.slotId);

/** One task's seats as cards, in the order they started: the squad's progress read top to bottom. */
export function seatCards(seats: SeatRecord[]): TreeNode[] {
  return [...seats].sort(byStart).map(seatNode);
}

function seatNode(s: SeatRecord): TreeNode {
  const active = s.state === "active";
  const role = s.role.trim();
  const name = role ? sentence(role) : s.seatId;
  const facts = [role && s.seatId.toLowerCase() !== role.toLowerCase() ? s.seatId : "", s.model ? s.driverId : "", s.readOnly ? "read-only" : ""].filter(Boolean);
  return {
    id: `seat:${s.slotId}`,
    kind: "seat",
    name,
    status: active ? "running" : "stopped",
    statusWord: active ? "Running" : "Released",
    model: s.model || s.driverId || undefined,
    task: facts.length > 0 ? facts.join(" · ") : undefined,
    meter: meterText(sumUsage([s])),
    started: s.startedAt,
    ended: active ? undefined : (s.releasedAt ?? s.startedAt + s.durationMs),
    taskId: s.taskId,
    driverId: s.driverId,
    provider: providerOf(s.driverId, s.model),
  };
}

function taskNode(hostId: string, taskId: string, seats: SeatRecord[], info: TaskInfo | undefined): TreeNode {
  const ordered = [...seats].sort(byStart);
  const running = ordered.filter((s) => s.state === "active").length;
  const seatTime = ordered.reduce((sum, s) => sum + s.durationMs, 0);
  return {
    id: `task:${hostId}:${taskId}`,
    kind: "task",
    name: info?.title || taskId,
    status: running > 0 ? "running" : (info?.status ?? "stopped"),
    statusWord: running > 0 ? "Running" : (info?.word ?? "Off the board"),
    task: [info?.title ? taskId : "", `${ordered.length} ${ordered.length === 1 ? "seat" : "seats"}`, `${duration(seatTime)} seat time`].filter(Boolean).join(" · "),
    meter: meterText(sumUsage(ordered)),
    taskId,
    children: ordered.map(seatNode),
  };
}

function hostState(host: SeatHost | undefined, running: number): { status: TreeStatus; word: string } {
  if (!host) return { status: "stopped", word: "Not listed" };
  if (host.status === "dead") return { status: "failed", word: "Dead" };
  if (host.status === "partitioned") return { status: "failed", word: "Partitioned" };
  if (host.draining || host.status === "draining") return { status: "waiting", word: "Draining" };
  if (running > 0) return { status: "running", word: `${running} running` };
  return { status: "done", word: "Online" };
}

/** One host and the tasks that held seats on it. Each task is the root of its own small tree of seats. */
export interface HostGroup {
  hostId: string;
  name: string;
  status: TreeStatus;
  statusWord: string;
  seats: number;
  running: number;
  tasks: TreeNode[];
  /**
   * Task cards folded at first sight: every task with nothing running. The page then opens on the squads at work,
   * which a host's seat slots keep few, and a finished squad is one card until someone asks for its seats.
   */
  collapsed: string[];
}

/**
 * The roster grouped by host: under each host, the tasks that held seats on it (live first, then most recent), each
 * with its seats in the order they started. A host with no seat is still listed; a seat
 * on a host the roster does not list keeps its host rather than being dropped.
 */
export function buildSeatGroups(seats: SeatRecord[], hosts: SeatHost[], tasks: ReadonlyMap<string, TaskInfo>): HostGroup[] {
  const hostIds = [...hosts.map((h) => h.hostId)];
  for (const s of seats) if (!hostIds.includes(s.hostId)) hostIds.push(s.hostId);

  return hostIds.map((hostId) => {
    const host = hosts.find((h) => h.hostId === hostId);
    const mine = seats.filter((s) => s.hostId === hostId);
    const byTask = new Map<string, SeatRecord[]>();
    for (const s of mine) byTask.set(s.taskId, [...(byTask.get(s.taskId) ?? []), s]);
    const groups = [...byTask.entries()].map(([taskId, list]) => ({
      taskId,
      list,
      live: list.some((s) => s.state === "active"),
      latest: Math.max(...list.map((s) => s.startedAt)),
    }));
    groups.sort((a, b) => Number(b.live) - Number(a.live) || b.latest - a.latest || a.taskId.localeCompare(b.taskId));

    const running = mine.filter((s) => s.state === "active").length;
    const state = hostState(host, running);
    return {
      hostId,
      name: host?.label || hostId,
      status: state.status,
      statusWord: state.word,
      seats: mine.length,
      running,
      tasks: groups.map((g) => taskNode(hostId, g.taskId, g.list, tasks.get(g.taskId))),
      collapsed: groups.filter((g) => !g.live).map((g) => `task:${hostId}:${g.taskId}`),
    };
  });
}

/** Merges a fresh first page into what is already loaded: fresh records win, order stays newest first. */
export function mergeSeats(loaded: SeatRecord[], fresh: SeatRecord[]): SeatRecord[] {
  const bySlot = new Map(loaded.map((s) => [s.slotId, s]));
  for (const s of fresh) bySlot.set(s.slotId, s);
  return [...bySlot.values()].sort((a, b) => b.startedAt - a.startedAt || b.slotId.localeCompare(a.slotId));
}
