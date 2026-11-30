import { useMemo, useState } from "react";
import { buildFleet, buildQueue, pictures } from "../../lib/fleet";
import { liveTailTargets, PIPELINE_STAGES } from "../../lib/orchestration";
import type { ViewDoc } from "../../lib/types";
import { useOperator } from "../../state/operator";
import AgentFleet from "../confluence/agent-fleet";
import AgentQueue from "../confluence/agent-queue";
import { Button } from "../confluence/button";
import { EmptyState } from "../confluence/empty-state";
import { SectionTitle } from "../ui";
import { InlineDecisions } from "./InlineDecisions";
import { TaskPipelineCard } from "./Pipeline";
import { TaskMonitor } from "./TaskMonitor";

/**
 * Live Orchestration & Agent Fleet: where every task sits in the pipeline (and why it is not moving), who runs
 * what on which host, and the decisions waiting for a human. Everything is derived from the ViewDoc the app already
 * keeps current over SSE; the only extra traffic is the bounded TailView polling inside <TaskMonitor>.
 */
export function Orchestration({ doc }: { doc: ViewDoc }) {
  const op = useOperator();
  const [showDone, setShowDone] = useState(false);

  const pics = useMemo(() => pictures(doc), [doc]);
  const visible = useMemo(() => pics.filter((p) => showDone || p.row.status !== "done").sort((a, b) => b.row.updatedAt - a.row.updatedAt || a.row.taskId.localeCompare(b.row.taskId)), [pics, showDone]);
  const doneCount = pics.filter((p) => p.row.status === "done").length;
  const fleet = useMemo(() => buildFleet(doc, { showDone }), [doc, showDone]);
  const queue = useMemo(() => buildQueue(doc, pics), [doc, pics]);
  const targets = useMemo(() => liveTailTargets(doc.board.rows, doc.details), [doc.board.rows, doc.details]);
  const [initialOpen] = useState(() => fleet.find((a) => (a.children?.length ?? 0) > 0)?.id ?? fleet[0]?.id ?? null);

  const perStage = PIPELINE_STAGES.map((st) => ({ ...st, count: visible.filter((p) => p.orch.stage === st.id).length }));

  return (
    <div className="flex flex-col gap-6" data-testid="orchestration">
      <InlineDecisions items={doc.decisionInbox} />

      <section aria-labelledby="orch-pipeline-title" className="flex flex-col gap-3">
        <SectionTitle id="orch-pipeline-title" title="Live Orchestration" count={visible.length}>
          {doneCount > 0 && (
            <Button size="sm" variant="secondary" aria-pressed={showDone} onClick={() => setShowDone((v) => !v)}>
              {showDone ? "Hide done" : "Show done"} ({doneCount})
            </Button>
          )}
        </SectionTitle>
        <ul className="m-0 flex list-none flex-wrap gap-2 p-0" aria-label="Tasks per pipeline stage">
          {perStage.map((st) => (
            <li key={st.id} className="flex items-center gap-1.5 rounded-md bg-subtle px-2 py-1 text-[12px]" data-stage-count={st.id}>
              <span>{st.label}</span>
              <span className="font-semibold" aria-label={`${st.count} tasks`}>
                {st.count}
              </span>
            </li>
          ))}
        </ul>
        {visible.length === 0 ? (
          <EmptyState title="Nothing in flight" text="Tasks show up here the moment a connector ingests work for a project you can see." />
        ) : (
          <div className={`grid grid-cols-1 gap-3 ${op.selectedTaskId ? "" : "xl:grid-cols-2"}`}>
            {visible.map((p) => (
              <TaskPipelineCard key={p.row.taskId} row={p.row} orch={p.orch} />
            ))}
          </div>
        )}
      </section>

      <section aria-labelledby="orch-fleet-title" className="flex flex-col gap-3">
        <SectionTitle id="orch-fleet-title" title="Agent Fleet" count={doc.hosts.length} />
        <div className={`grid grid-cols-1 gap-4 ${op.selectedTaskId ? "" : "xl:grid-cols-2"}`}>
          <div className="min-w-0">
            <AgentFleet
              agents={fleet}
              title="Hosts → tasks → seats"
              defaultOpen={initialOpen}
              onSelect={(agent) => agent.taskId && op.openTask(agent.taskId)}
            />
          </div>
          <div className="min-w-0">
            <AgentQueue
              title="Capacity & queue"
              name={`${doc.summary.slotsUsed}/${doc.summary.slotsCapacity || "∞"} slots`}
              state={queue.running > 0 ? "live" : "idle"}
              stats={queue.stats}
              lanes={queue.lanes}
              groups={queue.groups}
              onOpenJob={(taskId) => op.openTask(taskId)}
            />
          </div>
        </div>
        <p className="m-0 text-[11px] text-muted">Task titles, seat ids and activity come from external trackers and seats: they are untrusted and shown as plain text.</p>
      </section>

      <section aria-labelledby="orch-monitor-title" className="flex flex-col gap-3">
        <SectionTitle id="orch-monitor-title" title="Live Agent Monitor" count={targets.length} />
        {targets.length === 0 ? (
          <EmptyState title="No seat is running" text="Tasks with an active seat get a live monitor with a curated activity preview here." />
        ) : (
          <div className={`grid grid-cols-1 gap-3 ${op.selectedTaskId ? "" : "xl:grid-cols-2"}`}>
            {targets.map((row) => {
              const p = pics.find((x) => x.row.taskId === row.taskId);
              return p ? <TaskMonitor key={row.taskId} row={row} orch={p.orch} detail={doc.details[row.taskId]} /> : null;
            })}
          </div>
        )}
      </section>
    </div>
  );
}
