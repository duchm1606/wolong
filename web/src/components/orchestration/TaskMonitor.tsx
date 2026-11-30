import { useMemo } from "react";
import { humanize } from "../../lib/format";
import { seatRoleLabel, type TaskOrchestration } from "../../lib/orchestration";
import type { Row, TaskDetail } from "../../lib/types";
import { useOperator } from "../../state/operator";
import { useTailFeed } from "../../state/useTailFeed";
import { AgentMonitor, type MonitorState, type MonitorStep } from "../confluence/agent-monitor";
import { Button } from "../confluence/button";
import { ThinkingState, type ThinkingStep } from "../confluence/thinking-state";
import { TaskActions } from "../TaskBoard";
import { Untrusted } from "../ui";

/** How often a monitor re-polls its task's tail. Slower than the detail panel: this is a glance, not a log view. */
export const PREVIEW_POLL_MS = 4000;
/** Curated lines kept per preview. */
const PREVIEW_LINES = 40;
/** Lines shown in the thinking preview. */
const SHOWN_LINES = 6;

export function monitorState(row: Row): MonitorState {
  switch (row.status) {
    case "active":
      return "running";
    case "parked_needs_decision":
      return "waiting";
    case "parked_waiting":
      return "paused";
    case "parked_blocked":
    case "frozen_partition":
      return "failed";
    case "done":
      return "finished";
    default:
      return "idle";
  }
}

/**
 * A live card for one task that holds an active seat: state and elapsed timer from the ViewDoc, ledger events as
 * steps, and a bounded, self-aborting poll of the curated TailView as a thinking preview. Mounted only for the
 * few tasks liveTailTargets selects, so unmounting (tab switch, task finishing, sign-out) is what stops the polling.
 */
export function TaskMonitor({ row, orch, detail }: { row: Row; orch: TaskOrchestration; detail: TaskDetail | undefined }) {
  const op = useOperator();
  const feed = useTailFeed(op.client, row.taskId, { pollMs: PREVIEW_POLL_MS, cap: PREVIEW_LINES });
  const state = monitorState(row);

  const steps: MonitorStep[] = useMemo(
    () =>
      (detail?.recentEvents ?? []).slice(-5).map((e, i, all) => ({
        id: `ev-${e.seq}`,
        label: e.kind,
        state: i === all.length - 1 && state === "running" ? "running" : "done",
        time: `#${e.seq}`,
        title: e.summary,
      })),
    [detail, state],
  );

  const thinking: ThinkingStep[] = useMemo(() => {
    const out: ThinkingStep[] = [];
    const label = [row.externalRef.kind, row.externalRef.id].filter(Boolean).join(" ");
    if (label || row.externalRef.url) out.push({ kind: "search", label: "Linked work item", sources: [{ label: label || "link", href: row.externalRef.url }] });
    for (const l of feed.lines.slice(-SHOWN_LINES)) out.push({ kind: "step", label: l.text });
    return out;
  }, [feed.lines, row.externalRef]);

  const roles = orch.seats.map((s) => `${s.id} (${seatRoleLabel(s.role)})`).join(", ");
  const current = `${orch.stageLabel} · ${roles || "no active seat"}`;

  return (
    <div data-testid={`monitor-${row.taskId}`} data-task-id={row.taskId} className="min-w-0">
      <AgentMonitor
        name={row.title || row.taskId}
        role={<span className="font-mono">{row.taskId}</span>}
        state={state}
        stateLabel={orch.overlays[0]?.label ?? (state === "running" ? "Running" : undefined)}
        steps={steps}
        current={current}
        since={row.updatedAt}
        sinceTitle="time since this task last changed"
        actions={
          <>
            <Button size="sm" variant="secondary" onClick={() => op.openTask(row.taskId)}>
              Open tail & detail
            </Button>
            <TaskActions row={row} />
          </>
        }>
        <Untrusted label="Curated seat activity — untrusted external text" className="mt-1">
          {feed.error && <div role="alert" className="mb-1 text-danger">Tail unavailable: {feed.error}</div>}
          {feed.meta && feed.meta.availability !== "available" && <div className="mb-1 text-warning">Availability: {humanize(feed.meta.availability)}</div>}
          {thinking.length === 0 && !feed.error ? (
            <div className="text-muted">{feed.loading ? "Loading activity…" : "No activity recorded yet."}</div>
          ) : (
            <ThinkingState steps={thinking} status="thinking" busyLabel="Working" since={feed.lines[0]?.at ?? row.updatedAt} />
          )}
        </Untrusted>
      </AgentMonitor>
    </div>
  );
}
