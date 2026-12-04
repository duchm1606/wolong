import { useState } from "react";
import { ago, dateTime, eventLabel, humanize, sentence, stopStateLabel, until } from "../lib/format";
import type { Row, ViewDoc } from "../lib/types";
import { useOperator } from "../state/operator";
import { Badge } from "./confluence/badge";
import { Button } from "./confluence/button";
import { Card, CardContent, CardHeader } from "./confluence/card";
import { EmptyState } from "./confluence/empty-state";
import { Separator } from "./confluence/separator";
import { TailPanel } from "./TailPanel";
import { TaskActions } from "./TaskBoard";
import { TaskSeats } from "./TaskSeats";
import { ExternalRefLink, Meta, StatusBadge, taskStatusLabel, taskStatusTone, Untrusted } from "./ui";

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
              <StatusBadge value={row.status} tone={taskStatusTone(row.status)} label={taskStatusLabel(row.status)} />
              <Badge tone="neutral">{sentence(row.lifecycleTier)}</Badge>
              {stop && <Badge tone={row.stopState === "host_confirmed_stopped" ? "success" : "warning"}>{stop}</Badge>}
            </div>
            <dl className="m-0 grid grid-cols-1 gap-x-6 gap-y-0.5 @sm:grid-cols-2">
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
          <div className="text-xs">
            <span className="text-muted">Open decisions: </span>
            {decisions.map((d) => (
              <button key={d.decisionId} type="button" className="mr-2 font-mono text-info hover:underline" onClick={() => op.goto("inbox")}>
                {d.decisionId}
              </button>
            ))}
          </div>
        )}
        <Separator />
        <TaskSeats taskId={taskId} changeKey={doc.snapshotEtag} />
        {detail && detail.activeSeats.length > 0 && (
          <div className="flex flex-wrap items-center gap-2 text-xs">
            <span className="text-muted">Seat:</span>
            <Button size="sm" variant={seat === undefined ? "primary" : "secondary"} aria-pressed={seat === undefined} onClick={() => setSeat(undefined)}>
              Lead
            </Button>
            {detail.activeSeats.map((s) => (
              <Button key={s} size="sm" variant={seat === s ? "primary" : "secondary"} aria-pressed={seat === s} onClick={() => setSeat(s)}>
                {s}
              </Button>
            ))}
          </div>
        )}
        <TailPanel taskId={taskId} seat={seat} />
        <Separator />
        <div className="flex flex-col gap-1.5">
          <h3 className="m-0 text-[13px] font-semibold text-ink">Recorded assumptions</h3>
          {!detail || detail.recordedAssumptions.length === 0 ? (
            <div className="text-muted">None recorded.</div>
          ) : (
            detail.recordedAssumptions.map((a) => (
              <Untrusted key={a.id} label={`Seat-recorded assumption, ${humanize(a.status)}, untrusted`}>
                {a.text}
              </Untrusted>
            ))
          )}
        </div>
        <div className="flex flex-col gap-1">
          <h3 className="m-0 text-[13px] font-semibold text-ink">Recent events</h3>
          {!detail || detail.recentEvents.length === 0 ? (
            <div className="text-muted">No events.</div>
          ) : (
            <ol className="m-0 flex list-none flex-col p-0" aria-label="Recent events, newest first">
              {[...detail.recentEvents].reverse().map((e, i, all) => (
                <li key={e.seq} className="grid grid-cols-[12px_minmax(0,1fr)] gap-x-2.5">
                  <span aria-hidden="true" className="flex flex-col items-center">
                    <span className={`mt-[7px] h-1.5 w-1.5 shrink-0 rounded-full ${i === 0 ? "bg-ink" : "bg-line-strong"}`} />
                    {i < all.length - 1 && <span className="mt-1 w-px grow bg-line" />}
                  </span>
                  <div className={`min-w-0 ${i < all.length - 1 ? "pb-3" : ""}`}>
                    <div className="flex items-baseline gap-2">
                      <span className="min-w-0 font-medium text-ink" title={e.kind}>
                        {eventLabel(e.kind)}
                      </span>
                      <span className="ml-auto shrink-0 text-xs text-muted" title={dateTime(e.at)}>
                        {ago(e.at, op.now)} · <span className="font-mono">#{e.seq}</span>
                      </span>
                    </div>
                    {e.summary && <div className="text-muted [overflow-wrap:anywhere]">{e.summary}</div>}
                  </div>
                </li>
              ))}
            </ol>
          )}
        </div>
      </CardContent>
    </Card>
  );
}
