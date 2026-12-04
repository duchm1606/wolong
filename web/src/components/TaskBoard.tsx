import { useMemo, useState } from "react";
import { ago, dateTime, humanize, sentence, stopStateLabel, until } from "../lib/format";
import { matchesTask } from "../lib/taskFilter";
import { TASK_COMMANDS, type Row, type TaskCommand, type ViewDoc } from "../lib/types";
import { describeError, useOperator } from "../state/operator";
import { Badge } from "./confluence/badge";
import { Button } from "./confluence/button";
import { Card, CardContent, CardFooter, CardHeader } from "./confluence/card";
import { EmptyState } from "./confluence/empty-state";
import { SegmentedControl } from "./confluence/segmented-control";
import { ConfirmDialog } from "./ConfirmDialog";
import { NoMatch, TaskFilter } from "./TaskFilter";
import { ExternalRefLink, Meta, SectionTitle, StatusBadge, taskStatusLabel, taskStatusTone } from "./ui";

const LABEL: Record<TaskCommand, string> = { pause: "Pause", resume: "Resume", stop: "Stop", archive: "Archive", unarchive: "Unarchive", reopen: "Reopen" };

/** Task commands the server offered this principal for this row, in the server's order. Unknown actions are ignored. */
export function taskCommandsOf(row: Pick<Row, "allowedActions">): TaskCommand[] {
  return row.allowedActions.filter((a): a is TaskCommand => (TASK_COMMANDS as readonly string[]).includes(a));
}

export function TaskActions({ row, size = "sm" }: { row: Row; size?: "sm" | "md" }) {
  const op = useOperator();
  const [busy, setBusy] = useState<TaskCommand | null>(null);
  const [confirmStop, setConfirmStop] = useState(false);
  const commands = taskCommandsOf(row);
  const canDecide = row.allowedActions.includes("decide");

  const run = async (c: TaskCommand) => {
    setBusy(c);
    try {
      await op.runTaskCommand(row.taskId, c);
    } catch (e) {
      op.notify({ tone: "danger", title: `${LABEL[c]} failed for ${row.taskId}`, text: describeError(e) });
    } finally {
      setBusy(null);
    }
  };

  if (commands.length === 0 && !canDecide) return null;
  return (
    <div className="flex flex-wrap gap-1.5" role="group" aria-label={`Actions for ${row.taskId}`}>
      {canDecide && (
        <Button size={size} variant="secondary" onClick={() => op.goto("inbox")}>
          Decide
        </Button>
      )}
      {commands.map((c) => (
        <Button
          key={c}
          size={size}
          variant={c === "stop" ? "destructive" : "secondary"}
          loading={busy === c}
          disabled={busy !== null}
          onClick={() => (c === "stop" ? setConfirmStop(true) : run(c))}
        >
          {LABEL[c]}
        </Button>
      ))}
      <ConfirmDialog
        open={confirmStop}
        title={`Stop ${row.taskId}?`}
        description="Asks the home host to stop this task's seat. Wolong shows “stopped” only once the host confirms it."
        confirmLabel="Stop task"
        danger
        onConfirm={() => op.runTaskCommand(row.taskId, "stop")}
        onClose={() => setConfirmStop(false)}
      />
    </div>
  );
}

export function TaskCard({ row }: { row: Row }) {
  const op = useOperator();
  const stop = stopStateLabel(row.stopState);
  return (
    <Card as="article" data-task-id={row.taskId}>
      <CardHeader
        titleAs="h4"
        title={
          <button type="button" className="min-h-6 text-left font-medium hover:underline" onClick={() => op.openTask(row.taskId)}>
            {row.title || row.taskId}
          </button>
        }
        description={
          <span className="flex flex-wrap items-center gap-x-2">
            <span className="font-mono">{row.taskId}</span>
            <ExternalRefLink ref_={row.externalRef} />
          </span>
        }
      />
      <CardContent className="gap-2">
        <div className="flex flex-wrap gap-1.5">
          <StatusBadge value={row.status} tone={taskStatusTone(row.status)} label={taskStatusLabel(row.status)} />
          <Badge tone="neutral">{sentence(row.lifecycleTier)}</Badge>
          {stop && <Badge tone={row.stopState === "host_confirmed_stopped" ? "success" : "warning"}>{stop}</Badge>}
          <Badge tone="neutral">{row.writeAuthority ? "Write authority" : "No write authority"}</Badge>
        </div>
        <dl className="m-0 grid grid-cols-1 gap-x-4 gap-y-0.5 text-xs sm:grid-cols-2">
          <Meta k="project">{row.projectId}</Meta>
          {row.homeHostId && <Meta k="home host">{row.homeHostId}</Meta>}
          <Meta k="lease epoch">{row.leaseEpoch}</Meta>
          {row.topologyShape && <Meta k="topology">{humanize(row.topologyShape)}</Meta>}
          {row.evidenceFloor && (
            <Meta k="evidence floor">
              {humanize(row.evidenceFloor)}
              {row.evidenceFloorStatus && (
                <span className={row.evidenceFloorStatus === "satisfied" ? "text-success" : "text-warning"}> · {humanize(row.evidenceFloorStatus)}</span>
              )}
            </Meta>
          )}
          {row.waitingReason && <Meta k="reason">{humanize(row.waitingReason)}</Meta>}
          {row.waitDeadlineAt != null && (
            <Meta k={row.status === "frozen_partition" ? "partition TTL" : "deadline"}>
              <span title={dateTime(row.waitDeadlineAt)}>{until(row.waitDeadlineAt, op.now)}</span>
            </Meta>
          )}
          <Meta k="updated">
            <span title={dateTime(row.updatedAt)}>{ago(row.updatedAt, op.now)}</span>
          </Meta>
        </dl>
      </CardContent>
      <CardFooter>
        <TaskActions row={row} />
      </CardFooter>
    </Card>
  );
}

export function TaskBoard({ doc }: { doc: ViewDoc }) {
  const op = useOperator();
  const [tab, setTab] = useState("all");
  const [showDone, setShowDone] = useState(false);
  const { columns, rows } = doc.board;
  const tabs = doc.tabs.length > 0 ? doc.tabs : [{ id: "all", label: "All", count: rows.filter((r) => r.status !== "done").length }];

  const scoped = useMemo(() => (tab === "all" ? rows : tab === "archived" ? [] : rows.filter((r) => r.projectId === tab)), [rows, tab]);
  const doneCount = scoped.filter((r) => r.status === "done").length;
  const unfiltered = useMemo(() => (showDone ? scoped : scoped.filter((r) => r.status !== "done")), [scoped, showDone]);
  const visible = useMemo(() => unfiltered.filter((r) => matchesTask(r, op.taskQuery)), [unfiltered, op.taskQuery]);

  // Columns come from the server; a status it did not list still gets a column (never drop tasks).
  const known = new Set(columns.map((c) => c.status));
  const extra = [...new Set(visible.map((r) => r.status).filter((s) => !known.has(s)))].map((s) => ({ status: s, label: humanize(s) }));
  const cols = [...columns, ...extra].map((c) => ({ ...c, rows: visible.filter((r) => r.status === c.status) }));
  // A column with tasks is drawn; the empty ones are named in one line instead of each taking a box.
  const filled = cols.filter((c) => c.rows.length > 0);
  const empty = cols.filter((c) => c.rows.length === 0);

  return (
    <section aria-labelledby="board-title" className="flex flex-col gap-3">
      <SectionTitle id="board-title" title="Task Board" count={visible.length}>
        {tab !== "archived" && <TaskFilter shown={visible.length} total={unfiltered.length} />}
        {doneCount > 0 && (
          <Button size="sm" variant="secondary" aria-pressed={showDone} onClick={() => setShowDone((v) => !v)}>
            {showDone ? "Hide done" : "Show done"} ({doneCount})
          </Button>
        )}
      </SectionTitle>
      <SegmentedControl
        aria-label="Project filter"
        variant="underline"
        size="sm"
        value={tab}
        onChange={setTab}
        options={tabs.map((t) => ({ value: t.id, label: t.label, count: t.count }))}
      />
      {tab === "archived" ? (
        <EmptyState title="Archived tasks are not listed" text={`${doc.summary.tasksArchivedRecent} tasks were archived recently. Unarchive and reopen apply to tasks the server offers them for.`} />
      ) : unfiltered.length > 0 && visible.length === 0 ? (
        <NoMatch />
      ) : visible.length === 0 ? (
        <EmptyState title="No tasks" text="Tasks appear here once a connector ingests work for a project you can see." />
      ) : (
        <>
          <div className={`grid grid-cols-1 items-start gap-4 ${filled.length >= 3 ? "@3xl:grid-cols-2 @6xl:grid-cols-3" : filled.length === 2 ? "@3xl:grid-cols-2" : ""}`}>
            {filled.map((col) => (
              <div key={col.status} role="region" aria-label={`${col.label} column`} data-column={col.status} className="flex min-w-0 flex-col gap-2">
                <div className="flex items-center gap-2">
                  <h3 className="m-0 text-[13px] font-semibold text-ink">{sentence(col.label)}</h3>
                  <Badge count={col.rows.length} tone={taskStatusTone(col.status)} />
                </div>
                {col.rows.map((r) => (
                  <TaskCard key={r.taskId} row={r} />
                ))}
              </div>
            ))}
          </div>
          {empty.length > 0 && (
            <p className="m-0 text-xs text-muted" data-testid="empty-columns">
              Nothing in {empty.map((c) => sentence(c.label)).join(", ")}.
            </p>
          )}
        </>
      )}
    </section>
  );
}
