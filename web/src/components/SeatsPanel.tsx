import { useMemo, useState, type ReactNode } from "react";
import { pictures } from "../lib/fleet";
import { ago } from "../lib/format";
import { buildSeatGroups, meterText, sumUsage, type TaskInfo, type TreeNode, type TreeStatus } from "../lib/seatTree";
import type { ViewDoc } from "../lib/types";
import { useOperator } from "../state/operator";
import { useSeats, type SeatFilter } from "../state/useSeats";
import { AgentTree } from "./confluence/agent-tree";
import { Badge, type BadgeTone } from "./confluence/badge";
import { Button } from "./confluence/button";
import { EmptyState } from "./confluence/empty-state";
import { SegmentedControl } from "./confluence/segmented-control";
import { Skeleton } from "./confluence/skeleton";
import { statusWord } from "./orchestration/TaskInbox";
import { providerAvatar } from "./seats/ProviderLogo";
import { SectionTitle } from "./ui";

/** How a task's status word is drawn on its card. A word this map does not know stays neutral. */
const TASK_TONE: Record<string, TreeStatus> = {
  Done: "done",
  "Needs decision": "waiting",
  Blocked: "failed",
  Frozen: "failed",
  Aborted: "stopped",
  Waiting: "queued",
  Queued: "queued",
  Running: "running",
};

const HOST_TONE: Record<TreeStatus, BadgeTone> = { running: "info", done: "success", waiting: "warning", failed: "danger", stopped: "neutral", queued: "neutral" };

const FILTERS: { value: SeatFilter; label: string }[] = [
  { value: "all", label: "All" },
  { value: "active", label: "Running" },
  { value: "released", label: "Released" },
];

/** A card as the tree draws it: the roster's node plus the provider mark in its tile. */
type Card = Omit<TreeNode, "children"> & { avatar?: ReactNode; children?: Card[] };

function withMarks(node: TreeNode): Card {
  return {
    ...node,
    avatar: node.kind === "seat" ? providerAvatar(node.provider ?? null, node.driverId ?? "") : undefined,
    children: node.children?.map(withMarks),
  };
}

const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;

/**
 * Every seat the daemon has a slot record for, past and present. Hosts are the groups; under a host each task that
 * held seats there is a small tree, the task above its seats in the order they started. Read-only: a card opens
 * the task's detail; nothing here changes the daemon.
 */
export function SeatsPanel({ doc }: { doc: ViewDoc }) {
  const op = useOperator();
  const [filter, setFilter] = useState<SeatFilter>("all");
  const roster = useSeats(op.client, filter, doc.snapshotEtag);

  const tasks = useMemo(() => {
    const map = new Map<string, TaskInfo>();
    for (const p of pictures(doc)) {
      const word = statusWord(p, doc.details[p.row.taskId]);
      map.set(p.row.taskId, { title: p.row.title, word, status: TASK_TONE[word] ?? "stopped" });
    }
    return map;
  }, [doc]);
  const groups = useMemo(() => buildSeatGroups(roster.seats, roster.hosts, tasks).map((g) => ({ ...g, cards: g.tasks.map(withMarks) })), [roster.seats, roster.hosts, tasks]);
  const running = roster.seats.filter((s) => s.state === "active").length;

  const open = (node: Card) => node.taskId && op.openTask(node.taskId);

  return (
    <section aria-labelledby="seats-title" className="flex flex-col gap-3" data-testid="seats">
      <SectionTitle id="seats-title" title="Seats" count={roster.status === "ready" ? roster.seats.length : undefined}>
        <SegmentedControl<SeatFilter> aria-label="Seat state" size="sm" value={filter} onChange={setFilter} options={FILTERS} />
        <Button size="sm" variant="secondary" loading={roster.busy} onClick={roster.reload}>
          Refresh
        </Button>
      </SectionTitle>

      {roster.error && (
        <div role="alert" className="rounded-md bg-danger-soft px-3 py-2 text-danger">
          {roster.error}
        </div>
      )}

      {roster.status === "loading" && <Skeleton height={260} />}

      {roster.status === "unsupported" && (
        <EmptyState
          title="This daemon does not serve the seat roster"
          text="The roster is read from GET /v1/seats, which this daemon answered with 404. It arrives with milestone 12; once the daemon is upgraded, every seat that ran shows here with its host, task, duration and usage."
        />
      )}

      {roster.status === "ready" && (
        <>
          <p className="m-0 text-muted" data-testid="seats-summary">
            {roster.seats.length === 0
              ? filter === "active"
                ? "No seat is running."
                : filter === "released"
                  ? "No released seat on record."
                  : "No seat has run yet."
              : [
                  roster.hasMore ? `Latest ${plural(roster.seats.length, "seat", "seats")}` : plural(roster.seats.length, "seat", "seats"),
                  filter === "all" ? `${running} running` : "",
                  meterText(sumUsage(roster.seats)),
                  roster.asOf ? `as of ${ago(roster.asOf, Date.now())}` : "",
                ]
                  .filter(Boolean)
                  .join(" · ")}
          </p>

          {groups.length === 0 ? (
            <EmptyState title="No hosts" text="A host appears here once it registers with the daemon." />
          ) : (
            <div className="flex flex-col gap-8">
              {groups.map((g) => (
                <section key={g.hostId} aria-labelledby={`seats-host-${g.hostId}`} className="flex min-w-0 flex-col gap-4" data-host={g.hostId}>
                  <div className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line pb-2">
                    <h3 id={`seats-host-${g.hostId}`} className="m-0 text-[15px] font-semibold leading-6 text-ink">
                      {g.name}
                    </h3>
                    <Badge tone={HOST_TONE[g.status]} dot>
                      {g.statusWord}
                    </Badge>
                  </div>
                  {g.cards.length === 0 ? (
                    <p className="m-0 text-muted">{filter === "active" ? "Nothing is running on this host." : "No seat on record for this host."}</p>
                  ) : (
                    <div className="wl-seat-trees">
                      {g.cards.map((t) => (
                        <AgentTree key={t.id} root={t} bar={false} title={`Seats of ${t.name}`} defaultCollapsed={g.collapsed.includes(t.id) ? [t.id] : []} onSelect={open} className={t.taskId === op.selectedTaskId ? "wl-seat-tree--open" : undefined} />
                      ))}
                    </div>
                  )}
                </section>
              ))}
            </div>
          )}

          {roster.hasMore && (
            <div>
              <Button size="sm" variant="secondary" loading={roster.busy} onClick={roster.loadMore}>
                Load older seats
              </Button>
            </div>
          )}
        </>
      )}
    </section>
  );
}
