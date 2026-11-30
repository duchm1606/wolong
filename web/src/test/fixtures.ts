import type { Alert, Connection, Host, InboxItem, Row, StatsResponse, TailView, ViewDoc } from "../lib/types";

export const NOW = 1_795_434_482_000;

export function row(over: Partial<Row> = {}): Row {
  return {
    taskId: "task_CORE-184",
    projectId: "proj_core_app",
    externalRef: { kind: "issue", id: "CORE-184", url: "https://tracker.example/CORE-184" },
    title: "Migrate webhook payload to v2",
    status: "parked_needs_decision",
    lifecycleTier: "PARKED",
    topologyShape: "builder_verifier",
    evidenceFloor: "team_of_reviewers",
    evidenceFloorStatus: "pending_before_acceptance",
    homeHostId: "host_mac_mini_01",
    writeAuthority: true,
    leaseEpoch: 2,
    stopState: null,
    waitingReason: "needs_decision",
    waitDeadlineAt: null,
    updatedAt: NOW - 400_000,
    allowedActions: ["decide", "stop"],
    ...over,
  };
}

export function inboxItem(over: Partial<InboxItem> = {}): InboxItem {
  return {
    decisionId: "dec_01J9X",
    decisionRevision: 3,
    taskId: "task_CORE-184",
    projectId: "proj_core_app",
    escalationKind: "needs_decision",
    authorityTier: "routine",
    status: "open",
    primaryChannel: "conn_slack_eng",
    deliveryStatus: "delivered",
    summary: "Keep legacy v1 webhook payload compatibility?",
    evidence: ["tests/webhook.spec.ts:84 asserts legacy v1 fields"],
    choices: [
      { choiceId: "opt_keep_compat", label: "1. Keep v1 compat (recommended)" },
      { choiceId: "opt_drop_v1", label: "2. Drop v1, update failing tests" },
    ],
    defaultChoiceId: "opt_keep_compat",
    costOfWaiting: "Blocks PR merge; independent cleanup continues.",
    pendingAmendments: [],
    createdAt: NOW - 480_000,
    expiresAt: NOW + 3_600_000,
    allowedActions: ["resolve_decision"],
    ...over,
  };
}

export function host(over: Partial<Host> = {}): Host {
  return {
    hostId: "host_mac_mini_01",
    label: "mac-mini-01",
    status: "online",
    lastHeartbeatAt: NOW - 12_000,
    harnesses: ["claude-code", "codex"],
    quotaUsed: 2,
    quotaLimit: 4,
    openTasksCount: 4,
    openTasksLimit: 8,
    allowedActions: ["drain", "update_quota"],
    ...over,
  };
}

export function connection(over: Partial<Connection> = {}): Connection {
  return {
    connectionId: "conn_slack_eng",
    connectorType: "slack",
    projectId: "proj_core_app",
    status: "degraded",
    circuitState: "half_open",
    queueDepth: 3,
    deliveryUncertainCount: 1,
    lastError: "HTTP 504 timeout on delivery del_01J",
    allowedActions: [],
    ...over,
  };
}

export function alert(over: Partial<Alert> = {}): Alert {
  return { alertId: "alrt_1", severity: "warn", kind: "delivery_uncertain", subjectId: "del_01J", message: "Outbound comment timed out; reconciliation pending.", createdAt: NOW - 100_000, ...over };
}

export function viewDoc(over: Partial<ViewDoc> = {}): ViewDoc {
  return {
    version: 1,
    generatedAt: NOW,
    snapshotEtag: "etag_1",
    principal: { principalId: "usr_alice", principalKind: "human", roles: ["operator"], projectScopes: ["proj_core_app"] },
    summary: {
      tasksActive: 3,
      tasksParked: 4,
      tasksArchivedRecent: 12,
      openDecisions: 1,
      openBlockers: 1,
      deliveryUncertainCount: 1,
      hostsOnline: 2,
      hostsDegraded: 1,
      slotsUsed: 3,
      slotsCapacity: 6,
    },
    tabs: [
      { id: "all", label: "All Active", count: 2 },
      { id: "proj_core_app", label: "core-app", count: 2 },
      { id: "archived", label: "Archived", count: 12 },
    ],
    board: {
      columns: [
        { status: "active", label: "Active" },
        { status: "parked_needs_decision", label: "Needs Decision" },
        { status: "parked_blocked", label: "Blocked" },
        { status: "parked_waiting", label: "Waiting" },
        { status: "frozen_partition", label: "Partition Frozen" },
        { status: "done", label: "Done" },
      ],
      rows: [
        row(),
        row({
          taskId: "task_CORE-190",
          title: "Rotate signing keys",
          externalRef: { kind: "issue", id: "CORE-190" },
          status: "frozen_partition",
          lifecycleTier: "ACTIVE",
          topologyShape: "",
          evidenceFloor: "",
          evidenceFloorStatus: "",
          waitingReason: "host_partitioned",
          waitDeadlineAt: NOW + 2 * 3_600_000,
          leaseEpoch: 5,
          homeHostId: "host_mac_mini_01",
          allowedActions: ["stop"],
        }),
      ],
    },
    decisionInbox: [inboxItem()],
    hosts: [host()],
    connections: [connection()],
    alerts: [alert()],
    details: {
      "task_CORE-184": {
        activeSeats: ["seat_lead", "seat_builder"],
        recordedAssumptions: [{ id: "asm_1", text: "Use snake_case for internal DTO", status: "open" }],
        recentEvents: [{ seq: 48289, at: NOW - 480_000, kind: "decision.opened", summary: "Opened dec_01J9X" }],
      },
    },
    ...over,
  };
}

/** The same document as a service principal gets it: nothing is actionable. */
export function readOnlyDoc(): ViewDoc {
  const d = viewDoc();
  d.principal = { principalId: "svc_dash", principalKind: "service", roles: [], projectScopes: ["proj_core_app"] };
  d.board.rows = d.board.rows.map((r) => ({ ...r, allowedActions: [] }));
  d.decisionInbox = d.decisionInbox.map((i) => ({ ...i, allowedActions: [] }));
  d.hosts = d.hosts.map((h) => ({ ...h, allowedActions: [] }));
  return d;
}

export function statsResponse(over: Partial<StatsResponse> = {}): StatsResponse {
  const dur = { count: 0, meanMs: 0, p50Ms: 0, maxMs: 0 };
  const usage = { records: 10, unavailableRecords: 2, inputTokens: 120_000, outputTokens: 30_000, cacheReadTokens: 5000, cacheWriteTokens: 1000, costRecords: 4, costUsd: 1.25, durationMs: 600_000 };
  return {
    generatedAt: NOW,
    query: {},
    usage,
    byProject: [{ projectId: "proj_core_app", ...usage }],
    byHost: [{ hostId: "host_mac_mini_01", ...usage, records: 3, unavailableRecords: 1, costRecords: 0, costUsd: 0 }],
    byDriverModel: [{ driverId: "claude-code", model: "opus", ...usage, records: 2, unavailableRecords: 0, costRecords: 2, costUsd: 0.5 }],
    decisions: { opened: 5, closed: 4, open: 1, turnaround: { count: 4, meanMs: 120_000, p50Ms: 90_000, maxMs: 400_000 } },
    reviews: { reviewedTasks: 4, firstPassTasks: 3, remediatedTasks: 1, firstPassRate: 0.75 },
    stuckLoops: 1,
    blocked: 2,
    tasks: { total: 9, byStatus: { done: 5, active: 2 }, completed: 5, completionTime: dur },
    ...over,
  };
}

export function tailView(over: Partial<TailView> = {}): TailView {
  return {
    version: 1,
    taskId: "task_CORE-184",
    seatId: "seat_lead",
    hostId: "host_mac_mini_01",
    lifecycleTier: "PARKED",
    availability: "available",
    lines: [
      { at: NOW - 60_000, kind: "lifecycle", text: "Parked: needs decision", seq: 48290 },
      { at: NOW - 30_000, kind: "output", text: "ran tests: 12 passed", seq: 48291 },
    ],
    ...over,
  };
}
