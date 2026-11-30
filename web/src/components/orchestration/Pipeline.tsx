import { useEffect, useState } from "react";
import { dateTime, duration, humanize, until } from "../../lib/format";
import { PIPELINE_STAGES, seatRoleLabel, type Overlay, type OverlayKind, type StageActivity, type TaskOrchestration } from "../../lib/orchestration";
import type { Row } from "../../lib/types";
import { useOperator } from "../../state/operator";
import { Badge, type BadgeTone } from "../confluence/badge";
import { Button } from "../confluence/button";
import { Card, CardContent, CardFooter, CardHeader } from "../confluence/card";
import { TaskActions } from "../TaskBoard";
import { ExternalRefLink, Meta, StatusBadge } from "../ui";

/** A wall-clock timer that ticks every second while mounted; the interval is cleared on unmount. */
export function LiveElapsed({ since }: { since: number }) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    setNow(Date.now());
    const t = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, []);
  return <span data-testid="live-elapsed">{duration(Math.max(0, now - since))}</span>;
}

const OVERLAY_TONE: Record<OverlayKind, BadgeTone> = { needs_decision: "warning", blocked: "danger", waiting: "neutral", frozen_partition: "danger" };

const ACTIVITY_LABEL: Record<StageActivity, string> = { done: "done", running: "running", queued: "queued", idle: "idle" };
const ACTIVITY_CLASS: Record<StageActivity, string> = {
  done: "border-success bg-success-soft text-success",
  running: "border-info bg-info-soft text-info",
  queued: "border-warning bg-warning-soft text-warning",
  idle: "border-line-strong bg-subtle text-ink",
};

/** The six pipeline stages as a stepper. The current one carries aria-current="step" and its activity. */
export function PipelineStepper({ orch }: { orch: TaskOrchestration }) {
  return (
    <ol className="m-0 flex list-none flex-wrap gap-1.5 p-0" aria-label={`Pipeline stages for ${orch.taskId}`} data-stage={orch.stage}>
      {PIPELINE_STAGES.map((st, i) => {
        const current = i === orch.stageIndex;
        const passed = i < orch.stageIndex;
        return (
          <li
            key={st.id}
            data-stage-id={st.id}
            data-state={current ? "current" : passed ? "passed" : "upcoming"}
            aria-current={current ? "step" : undefined}
            className={`flex items-center gap-1.5 rounded-md border px-2 py-1 text-[12px] ${
              current ? ACTIVITY_CLASS[orch.activity] : passed ? "border-line bg-subtle text-muted" : "border-dashed border-line text-muted"
            }`}>
            <span aria-hidden="true" className={`inline-block h-1.5 w-1.5 rounded-full ${current ? "bg-current" : passed ? "bg-muted" : "bg-line-strong"}`} />
            <span>{st.label}</span>
            {current && <span className="text-[11px] font-medium uppercase tracking-wide">· {ACTIVITY_LABEL[orch.activity]}</span>}
          </li>
        );
      })}
    </ol>
  );
}

/** The operational overlays, kept apart from the stage: they say why the task is not simply moving. */
export function OverlayBadges({ overlays, now }: { overlays: Overlay[]; now: number }) {
  if (overlays.length === 0) return null;
  return (
    <div className="flex flex-wrap items-center gap-1.5" role="group" aria-label="Operational state">
      {overlays.map((o) => (
        <Badge key={o.kind} tone={OVERLAY_TONE[o.kind]} dot data-overlay={o.kind}>
          {o.label}
          {o.detail ? ` · ${humanize(o.detail)}` : ""}
          {o.deadlineAt != null ? ` · TTL ${until(o.deadlineAt, now)}` : ""}
        </Badge>
      ))}
    </div>
  );
}

export function SeatChips({ orch }: { orch: TaskOrchestration }) {
  if (orch.seats.length === 0) return <span className="text-muted">none</span>;
  return (
    <span className="inline-flex flex-wrap gap-1">
      {orch.seats.map((s) => (
        <Badge key={s.id} tone={s.role === orch.activeSeatRole ? "info" : "neutral"} title={seatRoleLabel(s.role)}>
          {s.id}
        </Badge>
      ))}
    </span>
  );
}

/** One task's live pipeline: stage + overlays + the placement/evidence facts the daemon reports. */
export function TaskPipelineCard({ row, orch }: { row: Row; orch: TaskOrchestration }) {
  const op = useOperator();
  return (
    <Card as="article" aria-label={`Pipeline ${row.taskId}`} data-task-id={row.taskId} data-stage={orch.stage}>
      <CardHeader
        titleAs="h3"
        title={
          <button type="button" className="text-left font-medium hover:underline" onClick={() => op.openTask(row.taskId)} aria-label={`Open ${row.title || row.taskId}`}>
            {row.title || row.taskId}
          </button>
        }
        description={
          <span className="flex flex-wrap items-center gap-x-2">
            <span className="font-mono">{row.taskId}</span>
            <ExternalRefLink ref_={row.externalRef} />
          </span>
        }
        action={<StatusBadge value={row.status} tone={row.status === "active" ? "info" : row.status === "done" ? "success" : row.status === "parked_needs_decision" ? "warning" : row.status === "parked_waiting" ? "neutral" : "danger"} />}
      />
      <CardContent className="gap-3">
        <PipelineStepper orch={orch} />
        <OverlayBadges overlays={orch.overlays} now={op.now} />
        <dl className="m-0 grid grid-cols-1 gap-x-4 gap-y-0.5 text-[12px] sm:grid-cols-2 xl:grid-cols-3">
          <Meta k="home host">{orch.homeHostId || "—"}</Meta>
          <Meta k="lease epoch">{orch.leaseEpoch}</Meta>
          <Meta k="topology">{orch.topologyShape ? humanize(orch.topologyShape) : "—"}</Meta>
          <Meta k="evidence floor">{orch.evidenceFloor ? humanize(orch.evidenceFloor) : "—"}</Meta>
          <Meta k="floor status">
            {orch.evidenceFloorStatus ? (
              <span className={orch.evidenceFloorStatus === "satisfied" ? "text-success" : "text-warning"}>{humanize(orch.evidenceFloorStatus)}</span>
            ) : (
              "—"
            )}
          </Meta>
          <Meta k="active seat">
            <SeatChips orch={orch} />
            {orch.activeSeatRole && <span className="ml-1.5 text-muted">({seatRoleLabel(orch.activeSeatRole)})</span>}
          </Meta>
          <Meta k="in this state">
            <span title={dateTime(row.updatedAt)}>
              <LiveElapsed since={row.updatedAt} />
            </span>
          </Meta>
        </dl>
        <div className="text-[11px] text-muted">
          Stage derived from <span className="font-mono">{orch.stageSignal}</span>
        </div>
      </CardContent>
      <CardFooter className="flex-wrap gap-2">
        <Button size="sm" variant="secondary" onClick={() => op.openTask(row.taskId)}>
          Open tail & detail
        </Button>
        <TaskActions row={row} />
      </CardFooter>
    </Card>
  );
}
