import { duration } from "../lib/format";
import { meterText, seatCards, sumUsage } from "../lib/seatTree";
import { useOperator } from "../state/operator";
import { useSeats } from "../state/useSeats";
import { Badge } from "./confluence/badge";
import { Skeleton } from "./confluence/skeleton";
import { providerAvatar } from "./seats/ProviderLogo";

const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;

/**
 * The squad of one task, in the order its seats started: who ran, on what, whether it is still running, and what it
 * used. Reading down the list is the task's progress so far. Shown in the task detail; a daemon that predates the
 * seat roster (404) simply has no such section.
 */
export function TaskSeats({ taskId, changeKey }: { taskId: string; changeKey: string }) {
  const op = useOperator();
  const roster = useSeats(op.client, "all", changeKey, taskId);
  if (roster.status === "unsupported") return null;

  const cards = seatCards(roster.seats);
  const running = roster.seats.filter((s) => s.state === "active").length;

  return (
    <div className="flex flex-col gap-2" data-testid="task-seats">
      <div className="flex flex-wrap items-baseline gap-x-2">
        <h3 className="m-0 text-[13px] font-semibold text-ink">Seats</h3>
        {roster.status === "ready" && cards.length > 0 && (
          <span className="text-xs text-muted">{[plural(cards.length, "seat", "seats"), running > 0 ? `${running} running` : "", meterText(sumUsage(roster.seats))].filter(Boolean).join(" · ")}</span>
        )}
      </div>
      {roster.status === "loading" && <Skeleton height={56} />}
      {roster.status === "error" && <div className="text-muted">Seats could not be loaded: {roster.error}</div>}
      {roster.status === "ready" && cards.length === 0 && <div className="text-muted">No seat has run for this task.</div>}
      {roster.status === "ready" && cards.length > 0 && (
        <ol className="m-0 flex list-none flex-col p-0" aria-label="Seats, in the order they started">
          {cards.map((c) => {
            const live = c.status === "running";
            const ran = c.started === undefined ? "" : duration((c.ended ?? Math.max(op.now, c.started)) - c.started);
            return (
              <li key={c.id} className="flex items-start gap-2.5 border-t border-line py-2 first:border-t-0 first:pt-0" aria-label={`${c.name}: ${c.statusWord}`}>
                <span className="wl-seat-tile" aria-hidden="true">
                  {providerAvatar(c.provider ?? null, c.driverId ?? "") ?? Array.from(c.name)[0]?.toUpperCase()}
                </span>
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-2">
                    <span className="min-w-0 truncate font-medium text-ink">{c.name}</span>
                    {c.model && <span className="min-w-0 truncate text-xs text-muted">{c.model}</span>}
                    <span className="ml-auto shrink-0">
                      <Badge tone={live ? "info" : "neutral"} dot={live} live={live}>
                        {c.statusWord}
                      </Badge>
                    </span>
                  </div>
                  <div className="text-xs text-muted [overflow-wrap:anywhere]">{[c.task ?? "", c.meter, ran].filter(Boolean).join(" · ")}</div>
                </div>
              </li>
            );
          })}
        </ol>
      )}
      {roster.hasMore && (
        <button type="button" className="self-start text-xs text-info hover:underline" onClick={roster.loadMore}>
          Load older seats
        </button>
      )}
    </div>
  );
}
