import { useMemo, useState } from "react";
import { buildFleet, pictures } from "../../lib/fleet";
import { liveTailTargets } from "../../lib/orchestration";
import { matchesTask } from "../../lib/taskFilter";
import type { ViewDoc } from "../../lib/types";
import { useOperator } from "../../state/operator";
import AgentFleet from "../confluence/agent-fleet";
import { Decisions } from "../Decisions";
import { NoMatch, TaskFilter } from "../TaskFilter";
import { SectionTitle } from "../ui";
import { TaskInbox } from "./TaskInbox";
import { TaskMonitor } from "./TaskMonitor";

/**
 * The landing view: the decisions waiting for a human, then every task as one row grouped by who moves next, then
 * what the hosts are running right now. Everything is derived from the ViewDoc the app keeps current over SSE; the
 * only extra traffic is the bounded TailView polling inside <TaskMonitor>.
 */
export function Orchestration({ doc }: { doc: ViewDoc }) {
  const op = useOperator();
  const [showDone, setShowDone] = useState(false);

  const pics = useMemo(() => pictures(doc), [doc]);
  // A task waiting on a ruling is shown once, as its decision card; the list holds every other task.
  const awaitingRuling = useMemo(() => new Set(doc.decisionInbox.map((d) => d.taskId)), [doc.decisionInbox]);
  // Done tasks are their own group, folded by default; the filter reaches into it either way.
  const listed = useMemo(
    () => pics.filter((p) => !awaitingRuling.has(p.row.taskId)).sort((a, b) => b.row.updatedAt - a.row.updatedAt || a.row.taskId.localeCompare(b.row.taskId)),
    [pics, awaitingRuling],
  );
  const active = useMemo(() => listed.filter((p) => p.row.status !== "done"), [listed]);
  const done = useMemo(() => listed.filter((p) => p.row.status === "done"), [listed]);
  const activeMatch = useMemo(() => active.filter((p) => matchesTask(p.row, op.taskQuery)), [active, op.taskQuery]);
  const doneMatch = useMemo(() => done.filter((p) => matchesTask(p.row, op.taskQuery)), [done, op.taskQuery]);
  const shown = activeMatch.length + (showDone ? doneMatch.length : 0);
  const total = active.length + (showDone ? done.length : 0);
  const fleet = useMemo(() => buildFleet(doc, { liveOnly: true }), [doc]);
  const targets = useMemo(() => liveTailTargets(doc.board.rows, doc.details), [doc.board.rows, doc.details]);
  const [initialOpen] = useState(() => fleet.find((a) => (a.children?.length ?? 0) > 0)?.id ?? fleet[0]?.id ?? null);
  // Side by side when the column is wide enough, so the decisions and the task list are both in the first view.
  // The width that counts is this column's, not the window's: the detail panel beside it does not change it.
  const wide = "@5xl:grid-cols-2";
  const split = doc.decisionInbox.length > 0 ? "@5xl:grid-cols-[minmax(0,11fr)_minmax(0,9fr)]" : "";

  return (
    <div className="flex flex-col gap-8" data-testid="orchestration">
      <div className={`grid grid-cols-1 items-start gap-x-6 gap-y-8 ${split}`}>
        <Decisions items={doc.decisionInbox} rows={doc.board.rows} title="Needs your decision" />

        <section aria-labelledby="orch-tasks-title" className="flex min-w-0 flex-col gap-3">
          <SectionTitle id="orch-tasks-title" title={doc.decisionInbox.length > 0 ? "Other tasks" : "Tasks"} count={shown}>
            <TaskFilter shown={shown} total={total} />
          </SectionTitle>
          {active.length > 0 && activeMatch.length === 0 ? <NoMatch /> : <TaskInbox pictures={activeMatch} details={doc.details} decisions={doc.decisionInbox} lanes={["needs", "running"]} />}
          {done.length > 0 && (
            <div className="flex flex-col gap-2">
              {/* The toggle heads the group it folds, and stays in reach while a long group scrolls under it. */}
              <div className={showDone ? "sticky top-0 z-10 -mx-1 bg-page px-1 py-1" : ""}>
                <button
                  type="button"
                  className="wl-fold"
                  aria-expanded={showDone}
                  aria-controls="orch-done"
                  onClick={() => setShowDone((v) => !v)}
                >
                  <svg className="wl-fold__chevron" width="12" height="12" viewBox="0 0 12 12" fill="none" aria-hidden="true">
                    <path d="M4.5 2.5 8 6l-3.5 3.5" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
                  </svg>
                  <span>Done</span>
                  <span className="wl-fold__count" aria-label={`${doneMatch.length} tasks`}>
                    {doneMatch.length}
                  </span>
                </button>
              </div>
              {showDone && (
                <div id="orch-done" className="wl-done">
                  {doneMatch.length === 0 ? (
                    <p className="m-0 px-2 text-muted">No done task matches the filter.</p>
                  ) : (
                    <TaskInbox pictures={doneMatch} details={doc.details} decisions={doc.decisionInbox} lanes={["done"]} testId="done-tasks" />
                  )}
                </div>
              )}
            </div>
          )}
        </section>
      </div>

      <section aria-labelledby="orch-fleet-title" className="flex flex-col gap-3">
        <SectionTitle id="orch-fleet-title" title="Running now" count={targets.length} />
        {targets.length === 0 ? (
          <p className="m-0 text-muted" data-testid="nothing-running">
            No seat is running. {doc.summary.hostsOnline} {doc.summary.hostsOnline === 1 ? "host" : "hosts"} online, {doc.summary.slotsUsed} of {doc.summary.slotsCapacity || "unlimited"} seat slots in use.
          </p>
        ) : (
          <>
            <div className={`grid grid-cols-1 gap-4 ${wide}`}>
              <div className="min-w-0">
                <AgentFleet agents={fleet} title="Hosts and their seats" defaultOpen={initialOpen} onSelect={(agent) => agent.taskId && op.openTask(agent.taskId)} />
              </div>
              <div className="flex min-w-0 flex-col gap-3" aria-label="Live seat activity">
                {targets.map((row) => {
                  const p = pics.find((x) => x.row.taskId === row.taskId);
                  return p ? <TaskMonitor key={row.taskId} row={row} orch={p.orch} detail={doc.details[row.taskId]} /> : null;
                })}
              </div>
            </div>
            <p className="m-0 text-xs text-muted">Task titles, seat ids and seat activity come from external trackers and seats. They are untrusted and shown as plain text.</p>
          </>
        )}
      </section>
    </div>
  );
}
