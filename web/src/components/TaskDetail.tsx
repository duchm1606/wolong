import { useState } from "react";
import { ago, dateTime, humanize, stopStateLabel, until } from "../lib/format";
import type { Row, ViewDoc } from "../lib/types";
import { useOperator } from "../state/operator";
import { Badge } from "./confluence/badge";
import { Button } from "./confluence/button";
import { Card, CardContent, CardHeader } from "./confluence/card";
import { EmptyState } from "./confluence/empty-state";
import { Separator } from "./confluence/separator";
import { TailPanel } from "./TailPanel";
import { TaskActions } from "./TaskBoard";
import { ExternalRefLink, Meta, StatusBadge, taskStatusTone, Untrusted } from "./ui";

export function TaskDetail({ doc, taskId }: { doc: ViewDoc; taskId: string }) {
  const op = useOperator();
  const row: Row | undefined = doc.board.rows.find((r) => r.taskId === taskId);
  const detail = doc.details[taskId];
  const [seat, setSeat] = useState<string | undefined>(undefined);
  const decisions = doc.decisionInbox.filter((d) => d.taskId === taskId);
  const stop = stopStateLabel(row?.stopState);

  return (
    <Card as="section" aria-label={`Task ${taskId}`} data-testid="task-detail">
      <CardHeader
        titleAs="h2"
        title={row?.title || taskId}
        description={
          <span className="flex flex-wrap items-center gap-x-2">
            <span className="font-mono">{taskId}</span>
            {row && <ExternalRefLink ref_={row.externalRef} />}
          </span>
        }
        action={
          <Button variant="ghost" size="sm" onClick={() => op.openTask(null)}>
            Close
          </Button>
        }
      />
      <CardContent className="gap-4">
        {!row && <EmptyState title="Task not on the board" text="It may be archived, purged, or outside your project scopes. The tail below may still be available." bare />}
        {row && (
          <>
            <div className="flex flex-wrap gap-1.5">
              <StatusBadge value={row.status} tone={taskStatusTone(row.status)} />
              <Badge tone="neutral">{humanize(row.lifecycleTier)}</Badge>
              {stop && <Badge tone={row.stopState === "host_confirmed_stopped" ? "success" : "warning"}>{stop}</Badge>}
            </div>
            <dl className="m-0 grid grid-cols-1 gap-x-6 gap-y-0.5 sm:grid-cols-2">
              <Meta k="project">{row.projectId}</Meta>
              <Meta k="home host">{row.homeHostId || "—"}</Meta>
              <Meta k="lease epoch">{row.leaseEpoch}</Meta>
              <Meta k="write authority">{row.writeAuthority ? "yes" : "no"}</Meta>
              <Meta k="topology">{row.topologyShape ? humanize(row.topologyShape) : "—"}</Meta>
              <Meta k="evidence floor">{row.evidenceFloor ? `${humanize(row.evidenceFloor)}${row.evidenceFloorStatus ? ` (${humanize(row.evidenceFloorStatus)})` : ""}` : "—"}</Meta>
              {row.waitingReason && <Meta k="waiting">{humanize(row.waitingReason)}</Meta>}
              {row.waitDeadlineAt != null && <Meta k="deadline">{`${dateTime(row.waitDeadlineAt)} (${until(row.waitDeadlineAt, op.now)})`}</Meta>}
              <Meta k="updated">{ago(row.updatedAt, op.now)}</Meta>
            </dl>
            <TaskActions row={row} size="md" />
          </>
        )}
        {decisions.length > 0 && (
          <div className="text-[12px]">
            <span className="text-muted">Open decisions: </span>
            {decisions.map((d) => (
              <button key={d.decisionId} type="button" className="mr-2 font-mono text-info hover:underline" onClick={() => op.goto("inbox")}>
                {d.decisionId}
              </button>
            ))}
          </div>
        )}
        <Separator />
        {detail && detail.activeSeats.length > 0 && (
          <div className="flex flex-wrap items-center gap-2 text-[12px]">
            <span className="text-muted">Seat:</span>
            <Button size="sm" variant={seat === undefined ? "primary" : "secondary"} onClick={() => setSeat(undefined)}>
              Lead
            </Button>
            {detail.activeSeats.map((s) => (
              <Button key={s} size="sm" variant={seat === s ? "primary" : "secondary"} onClick={() => setSeat(s)}>
                {s}
              </Button>
            ))}
          </div>
        )}
        <TailPanel taskId={taskId} seat={seat} />
        <Separator />
        <div className="flex flex-col gap-1.5">
          <h3 className="m-0 text-[12px] font-semibold uppercase tracking-wide text-muted">Recorded assumptions</h3>
          {!detail || detail.recordedAssumptions.length === 0 ? (
            <div className="text-muted">None recorded.</div>
          ) : (
            detail.recordedAssumptions.map((a) => (
              <Untrusted key={a.id} label={`Seat-recorded assumption · ${humanize(a.status)} — untrusted`}>
                {a.text}
              </Untrusted>
            ))
          )}
        </div>
        <div className="flex flex-col gap-1">
          <h3 className="m-0 text-[12px] font-semibold uppercase tracking-wide text-muted">Recent events</h3>
          {!detail || detail.recentEvents.length === 0 ? (
            <div className="text-muted">No events.</div>
          ) : (
            <ul className="m-0 flex list-none flex-col gap-0.5 p-0">
              {detail.recentEvents.map((e) => (
                <li key={e.seq} className="flex gap-2">
                  <span className="shrink-0 font-mono text-muted">#{e.seq}</span>
                  <Badge tone="neutral">{e.kind}</Badge>
                  <span className="min-w-0 break-words" title={dateTime(e.at)}>
                    {e.summary}
                  </span>
                </li>
              ))}
            </ul>
          )}
        </div>
      </CardContent>
    </Card>
  );
}
