// Wire types for Wolong's public contracts: ViewDoc v1, TailView v1, stats and
// Operator API responses. Mirrors internal/view/doc.go, internal/view/tailview.go
// and internal/contract/execution.go. Enumerations are open strings on purpose:
// an unknown value must still render rather than crash or vanish.

export const VIEW_VERSION = 1;
export const TAIL_VERSION = 1;

export interface Principal {
  principalId: string;
  principalKind: string; // "human" | "service"
  roles: string[];
  projectScopes: string[];
}

export interface Summary {
  tasksActive: number;
  tasksParked: number;
  tasksArchivedRecent: number;
  openDecisions: number;
  openBlockers: number;
  deliveryUncertainCount: number;
  hostsOnline: number;
  hostsDegraded: number;
  slotsUsed: number;
  slotsCapacity: number;
}

export interface Tab {
  id: string;
  label: string;
  count: number;
}

export interface Column {
  status: string;
  label: string;
}

export interface ExternalRef {
  kind: string;
  id: string;
  url?: string;
}

export interface Row {
  taskId: string;
  projectId: string;
  externalRef: ExternalRef;
  title: string;
  status: string;
  lifecycleTier: string;
  topologyShape?: string;
  evidenceFloor?: string;
  evidenceFloorStatus?: string; // "satisfied" | "pending_before_acceptance"
  homeHostId?: string;
  writeAuthority: boolean;
  leaseEpoch: number;
  /** null | "stop_requested" | "host_confirmed_stopped" | "lease_revoked_unconfirmed" */
  stopState: string | null;
  waitingReason?: string;
  waitDeadlineAt: number | null;
  updatedAt: number;
  allowedActions: string[];
}

export interface Board {
  columns: Column[];
  rows: Row[];
}

export interface Choice {
  choiceId: string;
  label: string;
}

export interface PendingAmendment {
  amendmentId: string;
  principalId?: string;
  untrustedText: string;
  at: number;
}

export interface InboxItem {
  decisionId: string;
  decisionRevision: number;
  taskId: string;
  projectId: string;
  escalationKind: string;
  authorityTier: string;
  status: string;
  primaryChannel: string;
  deliveryStatus: string; // pending | delivered | delivery_uncertain | failed_fallback_active
  summary: string;
  evidence: string[];
  choices: Choice[];
  defaultChoiceId?: string;
  costOfWaiting?: string;
  pendingAmendments: PendingAmendment[];
  createdAt: number;
  expiresAt: number | null;
  allowedActions: string[];
}

export interface Host {
  hostId: string;
  label: string;
  status: string; // online | draining | partitioned | dead
  lastHeartbeatAt: number;
  harnesses: string[];
  quotaUsed: number;
  quotaLimit: number;
  openTasksCount: number;
  openTasksLimit: number;
  allowedActions: string[];
}

export interface Connection {
  connectionId: string;
  connectorType: string;
  projectId: string;
  status: string;
  circuitState: string; // closed | open | half_open
  queueDepth: number;
  deliveryUncertainCount: number;
  lastError?: string;
  allowedActions: string[];
}

export interface Alert {
  alertId: string;
  severity: string;
  kind: string;
  subjectId: string;
  message: string;
  createdAt: number;
}

export interface LedgerEvent {
  seq: number;
  at: number;
  kind: string;
  summary: string;
}

export interface Assumption {
  id: string;
  text: string;
  status: string;
}

export interface TaskDetail {
  activeSeats: string[];
  recordedAssumptions: Assumption[];
  recentEvents: LedgerEvent[];
}

export interface ViewDoc {
  version: number;
  generatedAt: number;
  snapshotEtag: string;
  principal: Principal;
  summary: Summary;
  tabs: Tab[];
  board: Board;
  decisionInbox: InboxItem[];
  hosts: Host[];
  connections: Connection[];
  alerts: Alert[];
  details: Record<string, TaskDetail>;
}

export interface TailLine {
  at: number;
  kind: string; // open string: fact | decision_opened | lifecycle | output | ...
  text: string;
  seq?: number;
}

export interface TailView {
  version: number;
  taskId: string;
  seatId: string;
  hostId: string;
  lifecycleTier: string;
  availability: string; // available | host_offline | archived_summary_only | purged
  lines: TailLine[];
}

export interface HealthResponse {
  status: string;
  version: number;
  uptimeMs: number;
  schemaVersion: number;
  harnesses: string[];
}

export interface UsageTotals {
  records: number;
  unavailableRecords: number;
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens: number;
  cacheWriteTokens: number;
  costRecords: number;
  costUsd: number;
  durationMs: number;
}

export interface UsageGroup extends UsageTotals {
  projectId?: string;
  hostId?: string;
  driverId?: string;
  model?: string;
}

export interface DurationStats {
  count: number;
  meanMs: number;
  p50Ms: number;
  maxMs: number;
}

export interface StatsResponse {
  generatedAt: number;
  query: { projectId?: string; since?: number; until?: number };
  usage: UsageTotals;
  byProject: UsageGroup[];
  byHost: UsageGroup[];
  byDriverModel: UsageGroup[];
  decisions: { opened: number; closed: number; open: number; turnaround: DurationStats };
  reviews: { reviewedTasks: number; firstPassTasks: number; remediatedTasks: number; firstPassRate: number };
  stuckLoops: number;
  blocked: number;
  tasks: { total: number; byStatus: Record<string, number>; completed: number; completionTime: DurationStats };
}

export type TaskCommand = "pause" | "resume" | "stop" | "archive" | "unarchive" | "reopen";
export const TASK_COMMANDS: readonly TaskCommand[] = ["pause", "resume", "stop", "archive", "unarchive", "reopen"];

export type HostCommand = "drain" | "undrain" | "declare_dead";
export const HOST_COMMANDS: readonly HostCommand[] = ["drain", "undrain", "declare_dead"];

export interface ResolveOutcome {
  outcome: string;
  decisionId: string;
  revision?: number;
  choiceId?: string;
  closedBy?: string;
  channel?: string;
  reply?: string;
  eventSeq?: number;
}

export interface TaskCommandResult {
  taskId: string;
  command: string;
  status: string;
  lifecycleTier: string;
  stopState: string | null;
  leaseEpoch: number;
  homeHostId?: string;
}

export interface HostCommandResult {
  hostId: string;
  command: string;
  applied: boolean;
}

/** GET /v1/seats (M12): one record per seat slot, newest first, plus each host's live capacity. */
export interface SeatUsage {
  source: string; // reported | unavailable
  inputTokens?: number;
  outputTokens?: number;
  cacheReadTokens?: number;
  cacheWriteTokens?: number;
  totalTokens?: number;
  /** Absent when any report behind the seat has no price: unknown, never free. */
  costUsd?: number;
}

export interface SeatRecord {
  slotId: string;
  taskId: string;
  projectId: string;
  hostId: string;
  seatId: string;
  role: string; // lead | scout | verifier | reviewer | ... ; "" when the ledger does not know
  driverId: string;
  model?: string;
  readOnly: boolean;
  state: string; // active | released
  startedAt: number;
  releasedAt?: number;
  durationMs: number;
  /** Absent when no host reported on the seat. */
  usage?: SeatUsage;
}

export interface SeatHost {
  hostId: string;
  label: string;
  status: string; // online | draining | partitioned | dead
  draining: boolean;
  quotaUsed: number;
  quotaLimit: number;
  quotaIdle: number;
}

export interface SeatsResponse {
  asOf: number;
  seats: SeatRecord[];
  hosts: SeatHost[];
  nextCursor?: string;
}

export interface SeatsParams {
  project?: string;
  host?: string;
  task?: string;
  state?: "active" | "released" | "all";
  since?: number;
  limit?: number;
  cursor?: string;
}
