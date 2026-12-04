import { useMemo } from "react";
import type { TaskPicture } from "../../lib/fleet";
import { eventLabel, humanize, sentence } from "../../lib/format";
import { PIPELINE_STAGES } from "../../lib/orchestration";
import type { InboxItem, TaskDetail } from "../../lib/types";
import { useOperator } from "../../state/operator";
import { AgentInbox, type AgentTask, type AgentTaskStatus } from "../confluence/agent-inbox";

/** The inbox has four statuses; the precise Wolong state goes in the description line. */
export function inboxStatus(p: TaskPicture): AgentTaskStatus {
  switch (p.row.status) {
    case "done":
      return "done";
    case "parked_needs_decision":
      return "waiting";
    case "parked_blocked":
    case "frozen_partition":
      return "failed";
    default:
      return "running";
  }
}

/** True when the newest ledger event says a human aborted the task. Event kinds are daemon-originated. */
export function wasAborted(detail: TaskDetail | undefined): boolean {
  const events = detail?.recentEvents ?? [];
  return events.length > 0 && events.reduce((a, b) => (b.seq > a.seq ? b : a)).kind === "task.aborted";
}

/** The task's status in the product's one vocabulary. "Aborted" is read off the ledger: the wire status stays blocked. */
export function statusWord(p: TaskPicture, detail?: TaskDetail): string {
  const { row, orch } = p;
  switch (row.status) {
    case "done":
      return "Done";
    case "parked_needs_decision":
      return "Needs decision";
    case "parked_blocked":
      return wasAborted(detail) ? "Aborted" : "Blocked";
    case "frozen_partition":
      return "Frozen";
    case "parked_waiting":
      return "Waiting";
    case "active":
      return orch.seats.length > 0 ? "Running" : "Queued";
    default:
      return sentence(row.status || "unknown");
  }
}

/** Where the task is and what it holds, e.g. "Build, step 3 of 6 · on host_1 · 1 seat". The status word says the rest. */
export function placeLine(p: TaskPicture, detail?: TaskDetail): string {
  const { row, orch } = p;
  const stage = PIPELINE_STAGES[orch.stageIndex]!;
  const seats = orch.seats.length;
  return [
    row.status === "done" ? "Delivered" : `${stage.short}, step ${orch.stageIndex + 1} of ${PIPELINE_STAGES.length}`,
    orch.homeHostId ? `on ${orch.homeHostId}` : "",
    seats > 0 ? `${seats} ${seats === 1 ? "seat" : "seats"}` : "",
    row.status === "parked_waiting" && row.waitingReason ? `waiting for ${humanize(row.waitingReason)}` : "",
    row.status === "parked_blocked" && wasAborted(detail) ? "ready to archive" : "",
  ]
    .filter(Boolean)
    .join(" · ");
}

export function toInboxTask(p: TaskPicture, detail: TaskDetail | undefined): AgentTask {
  const { row } = p;
  const ref = [row.externalRef.kind, row.externalRef.id].filter(Boolean).join(" ");
  return {
    id: row.taskId,
    title: row.title || row.taskId,
    description: placeLine(p, detail),
    statusWord: statusWord(p, detail),
    agent: [row.taskId, ref].filter(Boolean).join(" · "),
    status: inboxStatus(p),
    startedAt: row.updatedAt,
    steps: (detail?.recentEvents ?? []).slice(-4).map((e) => ({ label: eventLabel(e.kind), time: `#${e.seq}` })),
    // "Decide" only where the daemon lets this principal decide this task; otherwise the row just opens its detail.
    actionLabels: row.allowedActions.includes("decide") ? undefined : { approve: null, retry: null },
  };
}

/**
 * Every task as one row, grouped by who has to move next (the viewer, the agents, nobody). Rows unfold to the
 * latest ledger events. The inbox never changes a task itself: its buttons open the task's decision or its detail.
 */
export function TaskInbox({ pictures, details, decisions, lanes, testId = "task-inbox" }: { pictures: TaskPicture[]; details: Record<string, TaskDetail>; decisions: InboxItem[]; lanes: string[]; testId?: string }) {
  const op = useOperator();
  const tasks = useMemo(() => pictures.map((p) => toInboxTask(p, details[p.row.taskId])), [pictures, details]);

  // A task that needs the viewer has an open decision; without one, the detail panel is the place to act.
  const decide = (task: AgentTask) => {
    if (!task.id) return;
    if (decisions.some((d) => d.taskId === task.id)) op.goto("inbox");
    else op.openTask(task.id);
  };

  return (
    <div data-testid={testId}>
      <AgentInbox
        title="Tasks"
        tasks={tasks}
        view="list"
        lanes={lanes}
        highlight={op.selectedTaskId ?? undefined}
        actionLabels={{ approve: "Decide", reject: null, retry: "Decide", open: "Open detail" }}
        onApprove={decide}
        onRetry={decide}
        onOpen={(task) => task.id && op.openTask(task.id)}
      />
    </div>
  );
}
