import { useCallback, useEffect, useState, type ReactNode } from "react";
import { ApiError } from "../lib/api";
import { compact, costLabel, duration, humanize, reportedRunCount, type CostLabel } from "../lib/format";
import type { StatsResponse, UsageGroup, UsageTotals } from "../lib/types";
import { describeError, useOperator } from "../state/operator";
import { Badge } from "./confluence/badge";
import { Button } from "./confluence/button";
import { Card, CardContent, CardHeader } from "./confluence/card";
import { SegmentedControl } from "./confluence/segmented-control";
import { Skeleton } from "./confluence/skeleton";
import { SectionTitle } from "./ui";

const WINDOWS = [
  { value: "24h", label: "24 hours", ms: 24 * 3600_000 },
  { value: "7d", label: "7 days", ms: 7 * 24 * 3600_000 },
  { value: "30d", label: "30 days", ms: 30 * 24 * 3600_000 },
  { value: "all", label: "All time", ms: 0 },
] as const;

/** Renders cost without ever passing "unknown" off as "free". */
export function CostCell({ usage }: { usage: Pick<UsageTotals, "records" | "unavailableRecords" | "costRecords" | "costUsd"> }) {
  const c: CostLabel = costLabel(usage);
  const reported = reportedRunCount(usage);
  const tone = c.kind === "known" ? "text-ink" : c.kind === "none" ? "text-muted" : "text-warning";
  return (
    <span className="inline-flex flex-wrap items-center gap-1" data-cost-kind={c.kind}>
      <span className={tone}>{c.text}</span>
      {(c.kind === "partial" || c.kind === "unknown") && (
        <Badge tone="warning" title={c.note}>
          {c.kind === "partial" ? `partial ${usage.costRecords}/${reported}` : "not reported"}
        </Badge>
      )}
    </span>
  );
}

function Tile({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="min-w-[110px]">
      <div className="text-[18px] font-semibold leading-6 tabular-nums">{children}</div>
      <div className="text-[11px] uppercase tracking-wide text-muted">{label}</div>
    </div>
  );
}

function GroupTable({ title, groups, name }: { title: string; groups: UsageGroup[]; name: (g: UsageGroup) => string }) {
  return (
    <Card as="section" aria-label={title}>
      <CardHeader titleAs="h3" title={title} />
      <CardContent>
        {groups.length === 0 ? (
          <div className="text-muted">No usage recorded.</div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full border-collapse text-left text-[12px]">
              <thead>
                <tr className="text-muted">
                  <th className="py-1 pr-3 font-medium">Name</th>
                  <th className="py-1 pr-3 font-medium">Reported runs</th>
                  <th className="py-1 pr-3 font-medium">Tokens in / out</th>
                  <th className="py-1 pr-3 font-medium">Time</th>
                  <th className="py-1 font-medium">Cost</th>
                </tr>
              </thead>
              <tbody>
                {groups.map((g, i) => (
                  <tr key={`${name(g)}-${i}`} className="border-t border-line">
                    <td className="py-1 pr-3 font-mono">{name(g) || "—"}</td>
                    <td className="py-1 pr-3 tabular-nums">
                      {reportedRunCount(g)}
                      {g.unavailableRecords > 0 && <span className="text-muted"> ({g.unavailableRecords} unavailable)</span>}
                    </td>
                    <td className="py-1 pr-3 tabular-nums">
                      {compact(g.inputTokens)} / {compact(g.outputTokens)}
                    </td>
                    <td className="py-1 pr-3 tabular-nums">{duration(g.durationMs)}</td>
                    <td className="py-1">
                      <CostCell usage={g} />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </CardContent>
    </Card>
  );
}

export function StatsView({ stats }: { stats: StatsResponse }) {
  const u = stats.usage;
  const reported = reportedRunCount(u);
  return (
    <div className="flex flex-col gap-3" data-testid="stats-view">
      <Card as="section" aria-label="Usage">
        <CardHeader titleAs="h3" title="Usage" description={`${reported} runs reported usage${u.unavailableRecords ? `, ${u.unavailableRecords} of ${u.records} total had none` : ""}`} />
        <CardContent>
          <div className="flex flex-wrap gap-x-8 gap-y-3">
            <Tile label="Cost">
              <CostCell usage={u} />
            </Tile>
            <Tile label="Input tokens">{compact(u.inputTokens)}</Tile>
            <Tile label="Output tokens">{compact(u.outputTokens)}</Tile>
            <Tile label="Cache read">{compact(u.cacheReadTokens)}</Tile>
            <Tile label="Cache write">{compact(u.cacheWriteTokens)}</Tile>
            <Tile label="Run time">{duration(u.durationMs)}</Tile>
          </div>
          {u.records > 0 && (reported === 0 || u.costRecords < reported) && (
            <div className="rounded-md bg-warning-soft px-3 py-1.5 text-warning" role="note">
              {u.costRecords === 0
                ? "No run reported a cost, so spend is unknown — not zero."
                : `Only ${u.costRecords} of ${reported} reported runs reported a cost; the total is a lower bound.`}
            </div>
          )}
        </CardContent>
      </Card>

      <div className="grid grid-cols-1 gap-3 xl:grid-cols-3">
        <GroupTable title="By project" groups={stats.byProject} name={(g) => g.projectId ?? ""} />
        <GroupTable title="By host" groups={stats.byHost} name={(g) => g.hostId ?? ""} />
        <GroupTable title="By driver / model" groups={stats.byDriverModel} name={(g) => [g.driverId, g.model].filter(Boolean).join(" / ")} />
      </div>

      <div className="grid grid-cols-1 gap-3 lg:grid-cols-3">
        <Card as="section" aria-label="Decisions">
          <CardHeader titleAs="h3" title="Human decisions" />
          <CardContent className="gap-2">
            <div className="flex flex-wrap gap-x-6 gap-y-2">
              <Tile label="Opened">{stats.decisions.opened}</Tile>
              <Tile label="Closed">{stats.decisions.closed}</Tile>
              <Tile label="Open">{stats.decisions.open}</Tile>
            </div>
            <div className="text-muted">
              Turnaround: {stats.decisions.turnaround.count === 0 ? "no closed decisions yet" : `median ${duration(stats.decisions.turnaround.p50Ms)}, mean ${duration(stats.decisions.turnaround.meanMs)}, max ${duration(stats.decisions.turnaround.maxMs)}`}
            </div>
          </CardContent>
        </Card>
        <Card as="section" aria-label="Reviews">
          <CardHeader titleAs="h3" title="Independent review" />
          <CardContent className="gap-2">
            <div className="flex flex-wrap gap-x-6 gap-y-2">
              <Tile label="Reviewed">{stats.reviews.reviewedTasks}</Tile>
              <Tile label="First pass">{stats.reviews.reviewedTasks ? `${Math.round(stats.reviews.firstPassRate * 100)}%` : "—"}</Tile>
              <Tile label="Remediated">{stats.reviews.remediatedTasks}</Tile>
            </div>
            <div className="text-muted">
              Stuck loops: {stats.stuckLoops} · Blocked escalations: {stats.blocked}
            </div>
          </CardContent>
        </Card>
        <Card as="section" aria-label="Tasks">
          <CardHeader titleAs="h3" title="Tasks created" />
          <CardContent className="gap-2">
            <div className="flex flex-wrap gap-x-6 gap-y-2">
              <Tile label="Total">{stats.tasks.total}</Tile>
              <Tile label="Completed">{stats.tasks.completed}</Tile>
            </div>
            <div className="flex flex-wrap gap-1.5">
              {Object.entries(stats.tasks.byStatus).map(([k, v]) => (
                <Badge key={k} tone="neutral">
                  {humanize(k)} {v}
                </Badge>
              ))}
            </div>
            <div className="text-muted">
              Completion time: {stats.tasks.completionTime.count === 0 ? "none completed" : `median ${duration(stats.tasks.completionTime.p50Ms)}`}
            </div>
          </CardContent>
        </Card>
      </div>
    </div>
  );
}

export function StatsPanel({ projects }: { projects: string[] }) {
  const op = useOperator();
  const client = op.client;
  const [win, setWin] = useState<(typeof WINDOWS)[number]["value"]>("7d");
  const [project, setProject] = useState("");
  const [stats, setStats] = useState<StatsResponse | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [nonce, setNonce] = useState(0);

  const load = useCallback(
    async (signal: AbortSignal) => {
      setLoading(true);
      const w = WINDOWS.find((x) => x.value === win)!;
      try {
        const s = await client.getStats({ project: project || undefined, since: w.ms ? Date.now() - w.ms : undefined }, signal);
        if (signal.aborted) return;
        setStats(s);
        setError(null);
      } catch (e) {
        if (signal.aborted) return;
        setError(e instanceof ApiError && e.status === 403 ? `Not permitted to read stats: ${describeError(e)}` : describeError(e));
      } finally {
        if (!signal.aborted) setLoading(false);
      }
    },
    [client, win, project],
  );

  useEffect(() => {
    const life = new AbortController();
    void load(life.signal);
    return () => life.abort();
  }, [load, nonce]);

  return (
    <section aria-labelledby="stats-title" className="flex flex-col gap-3">
      <SectionTitle id="stats-title" title="Stats & telemetry">
        <label className="flex items-center gap-1.5 text-muted">
          <span>Project</span>
          <select className="rounded-md bg-surface px-2 py-1 text-ink shadow-[0_0_0_0.5px_var(--aui-border-strong)]" value={project} onChange={(e) => setProject(e.target.value)}>
            <option value="">All projects</option>
            {projects.map((p) => (
              <option key={p} value={p}>
                {p}
              </option>
            ))}
          </select>
        </label>
        <SegmentedControl aria-label="Time window" size="sm" variant="tray" value={win} onChange={setWin} options={WINDOWS.map((w) => ({ value: w.value, label: w.label }))} />
        <Button size="sm" variant="secondary" loading={loading} onClick={() => setNonce((n) => n + 1)}>
          Refresh
        </Button>
      </SectionTitle>
      {error && (
        <div role="alert" className="rounded-md bg-danger-soft px-3 py-2 text-danger">
          {error}
        </div>
      )}
      {!stats && loading && <Skeleton height={120} />}
      {stats && <StatsView stats={stats} />}
    </section>
  );
}
