import { useCallback, useEffect, useState, type ReactNode } from "react";
import { ApiError } from "../lib/api";
import { compact, costLabel, duration, reportedRunCount, type CostLabel } from "../lib/format";
import type { StatsResponse, UsageGroup, UsageTotals } from "../lib/types";
import { describeError, useOperator } from "../state/operator";
import { useStatsSeries, windowSpan, type StatsSeries, type StatsWindow } from "../state/useStatsSeries";
import { Badge } from "./confluence/badge";
import { Button } from "./confluence/button";
import { Card, CardContent, CardHeader } from "./confluence/card";
import { SegmentedControl } from "./confluence/segmented-control";
import { Select } from "./confluence/select";
import { Skeleton } from "./confluence/skeleton";
import { Kpi, UsageBars, type Spark } from "./stats/kit";
import { SectionTitle, taskStatusLabel } from "./ui";

/** The Select needs a non-empty value for "no filter". */
const ALL_PROJECTS = "\u0000all";

const WINDOWS: { value: StatsWindow; label: string; previous: string }[] = [
  { value: "24h", label: "24 hours", previous: "vs previous 24 hours" },
  { value: "7d", label: "7 days", previous: "vs previous 7 days" },
  { value: "30d", label: "30 days", previous: "vs previous 30 days" },
  { value: "all", label: "All time", previous: "" },
];

const tokensOf = (u: Pick<UsageTotals, "inputTokens" | "outputTokens">) => u.inputTokens + u.outputTokens;

/** Percent change, or undefined when the previous window had nothing to compare with. */
export function pctChange(current: number, previous: number | undefined): number | undefined {
  if (previous === undefined || previous <= 0) return undefined;
  return ((current - previous) / previous) * 100;
}

/** Renders cost without ever passing "unknown" off as "free". */
export function CostCell({ usage }: { usage: Pick<UsageTotals, "records" | "unavailableRecords" | "costRecords" | "costUsd"> }) {
  const c: CostLabel = costLabel(usage);
  const tone = c.kind === "known" ? "text-ink" : c.kind === "none" ? "text-muted" : "text-warning";
  return (
    <span className="inline-flex flex-wrap items-center gap-1" data-cost-kind={c.kind}>
      <span className={tone}>{c.text}</span>
      {(c.kind === "partial" || c.kind === "unknown") && (
        <Badge tone="warning" title={c.note}>
          {c.kind === "partial" ? `partial ${usage.costRecords}/${usage.records}` : "not reported"}
        </Badge>
      )}
    </span>
  );
}

/** A thin bar for one row's share of the column total. The figure beside it carries the value. */
function ShareBar({ value, total }: { value: number; total: number }) {
  const pct = total > 0 ? Math.max(0, Math.min(100, (value / total) * 100)) : 0;
  return (
    <span className="block h-1.5 w-full min-w-16 overflow-hidden rounded-full bg-subtle" aria-hidden="true">
      <span className="block h-full rounded-full bg-[var(--wl-viz-bar)]" style={{ width: `${pct}%` }} />
    </span>
  );
}

function GroupTable({ title, groups, name }: { title: string; groups: UsageGroup[]; name: (g: UsageGroup) => string }) {
  const total = groups.reduce((n, g) => n + tokensOf(g), 0);
  return (
    <Card as="section" aria-label={title}>
      <CardHeader titleAs="h3" title={title} />
      <CardContent>
        {groups.length === 0 ? (
          <div className="text-muted">No usage recorded.</div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full border-collapse whitespace-nowrap text-left text-xs">
              <thead>
                <tr className="text-muted">
                  <th className="py-1 pr-3 font-medium">Name</th>
                  <th className="w-1/4 py-1 pr-3 font-medium">Token share</th>
                  <th className="py-1 pr-3 text-right font-medium">Tokens in / out</th>
                  <th className="py-1 pr-3 text-right font-medium">Reported runs</th>
                  <th className="py-1 pr-3 text-right font-medium">Time</th>
                  <th className="py-1 font-medium">Cost</th>
                </tr>
              </thead>
              <tbody>
                {groups.map((g, i) => (
                  <tr key={`${name(g)}-${i}`} className="border-t border-line">
                    <td className="py-1.5 pr-3 font-mono">{name(g) || "—"}</td>
                    <td className="py-1.5 pr-3" title={total > 0 ? `${Math.round((tokensOf(g) / total) * 100)}% of tokens` : undefined}>
                      <ShareBar value={tokensOf(g)} total={total} />
                    </td>
                    <td className="py-1.5 pr-3 text-right">
                      {compact(g.inputTokens)} / {compact(g.outputTokens)}
                    </td>
                    <td className="py-1.5 pr-3 text-right">
                      {reportedRunCount(g)}
                      {g.unavailableRecords > 0 && <span className="text-muted"> ({g.unavailableRecords} unavailable)</span>}
                    </td>
                    <td className="py-1.5 pr-3 text-right">{duration(g.durationMs)}</td>
                    <td className="py-1.5">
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

function Tile({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="min-w-[88px]">
      <div className="text-[18px] font-semibold leading-6 tabular-nums">{children}</div>
      <div className="text-xs text-muted">{label}</div>
    </div>
  );
}

/** Where a status sits in the bar and which validated chart hue it wears. Unknown statuses fall to neutral. */
const STATUS_ORDER = ["done", "active", "parked_needs_decision", "parked_waiting", "parked_blocked", "frozen_partition"];
const STATUS_FILL: Record<string, string> = {
  done: "var(--wl-viz-done)",
  active: "var(--wl-viz-active)",
  parked_needs_decision: "var(--wl-viz-needs)",
  parked_blocked: "var(--wl-viz-blocked)",
  frozen_partition: "var(--wl-viz-blocked)",
};

const rank = (status: string) => (STATUS_ORDER.indexOf(status) === -1 ? STATUS_ORDER.length : STATUS_ORDER.indexOf(status));

/** Tasks by status: one thin segmented bar; the legend beside it names every part and gives its count. */
function StatusSplit({ byStatus }: { byStatus: Record<string, number> }) {
  const parts = Object.entries(byStatus)
    .filter(([, v]) => v > 0)
    .sort(([a], [b]) => rank(a) - rank(b) || a.localeCompare(b));
  const total = parts.reduce((n, [, v]) => n + v, 0);
  if (total === 0) return <div className="text-muted">No tasks in this window.</div>;
  return (
    <div className="flex flex-col gap-2">
      <div className="flex h-2 gap-0.5" role="img" aria-label={parts.map(([k, v]) => `${taskStatusLabel(k)} ${v}`).join(", ")}>
        {parts.map(([k, v]) => (
          <span key={k} className="h-full min-w-1 rounded-full" title={`${taskStatusLabel(k)}: ${v} of ${total}`} style={{ flexGrow: v, flexBasis: 0, background: STATUS_FILL[k] ?? "var(--wl-viz-neutral)" }} />
        ))}
      </div>
      <ul className="m-0 flex list-none flex-wrap gap-x-4 gap-y-1 p-0 text-xs">
        {parts.map(([k, v]) => (
          <li key={k} className="flex items-center gap-1.5">
            <span aria-hidden="true" className="inline-block h-2 w-2 rounded-sm" style={{ background: STATUS_FILL[k] ?? "var(--wl-viz-neutral)" }} />
            <span>{`${taskStatusLabel(k)} ${v}`}</span>
          </li>
        ))}
      </ul>
    </div>
  );
}

/** One ratio against its whole. */
function RateMeter({ label, rate }: { label: string; rate: number }) {
  const pct = Math.max(0, Math.min(100, Math.round(rate * 100)));
  return (
    <div className="h-2 overflow-hidden rounded-full bg-subtle" role="progressbar" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={pct}>
      <div className="h-full rounded-full bg-[var(--wl-viz-done)]" style={{ width: `${pct}%` }} />
    </div>
  );
}

export function StatsView({ stats, series, win = "7d" }: { stats: StatsResponse; series?: StatsSeries; win?: StatsWindow }) {
  const u = stats.usage;
  const reported = reportedRunCount(u);
  const buckets = series?.buckets ?? [];
  const prev = series?.previous?.usage;
  const versus = WINDOWS.find((w) => w.value === win)?.previous ?? "";
  const spark = (pick: (s: StatsResponse) => number, format: (n: number) => string): Spark | undefined =>
    buckets.length > 0 ? { labels: buckets.map((b) => b.label), long: buckets.map((b) => b.long), values: buckets.map((b) => pick(b.stats)), format } : undefined;
  const cost = costLabel(u);
  const period = buckets.length > 0 ? `${buckets[0]!.long.split(" – ")[0]} – now` : "";
  const step = win === "24h" ? "2 hours" : win === "7d" ? "day" : "3 days";

  return (
    <div className="flex flex-col gap-4" data-testid="stats-view">
      <section aria-label="Usage" className="flex flex-col gap-3">
        <p className="m-0 text-muted">{`${reported} runs reported usage${u.unavailableRecords ? `, ${u.unavailableRecords} of ${u.records} total had none` : ""}`}</p>
        <div className="grid grid-cols-1 gap-3 @xl:grid-cols-2 @5xl:grid-cols-4">
          <Kpi label="Tokens in + out" value={tokensOf(u)} format={compact} change={pctChange(tokensOf(u), prev && tokensOf(prev))} changeLabel={versus} spark={spark((s) => tokensOf(s.usage), compact)} footer={`${compact(u.cacheReadTokens)} read from cache`} />
          <Kpi label="Seat runs" value={u.records} change={pctChange(u.records, prev?.records)} changeLabel={versus} spark={spark((s) => s.usage.records, (n) => `${Math.round(n)} runs`)} footer={u.unavailableRecords ? `${u.unavailableRecords} reported no usage` : "all reported usage"} />
          <Kpi label="Seat time" value={u.durationMs} format={(n) => duration(Math.round(n))} change={pctChange(u.durationMs, prev?.durationMs)} changeLabel={versus} spark={spark((s) => s.usage.durationMs, (n) => duration(Math.round(n)))} footer={u.records > 0 ? `${duration(Math.round(u.durationMs / u.records))} per run` : undefined} />
          <div data-cost-kind={cost.kind} className="grid">
            <Kpi
              label="Cost"
              value={cost.text}
              footer={cost.kind === "partial" ? `partial ${u.costRecords}/${u.records} runs priced` : cost.kind === "unknown" ? "not reported by the driver" : cost.kind === "none" ? "no runs" : `${u.costRecords} runs priced`}
            />
          </div>
        </div>
      </section>

      {win !== "all" && (
        <section aria-label="Token trend" data-testid="stats-trend">
          {series?.error ? (
            <div className="rounded-md bg-subtle px-3 py-2 text-muted">The trend could not be loaded ({series.error}). The totals above are unaffected.</div>
          ) : buckets.length === 0 ? (
            <Skeleton height={260} />
          ) : (
            <UsageBars
              title={`Tokens per ${step}`}
              period={period}
              format={compact}
              emptyText="No tokens were used in this window"
              data={buckets.map((b) => ({
                label: b.label,
                value: tokensOf(b.stats.usage),
                breakdown: tokensOf(b.stats.usage) > 0 ? [{ label: "Input", value: b.stats.usage.inputTokens }, { label: "Output", value: b.stats.usage.outputTokens }] : undefined,
              }))}
              totals={[
                { label: "Input", value: u.inputTokens, format: compact },
                { label: "Output", value: u.outputTokens, format: compact },
                { label: "Cache read", value: u.cacheReadTokens, format: compact },
              ]}
            />
          )}
        </section>
      )}

      <div className="grid grid-cols-1 gap-3 @4xl:grid-cols-2">
        <GroupTable title="By project" groups={stats.byProject} name={(g) => g.projectId ?? ""} />
        <GroupTable title="By host" groups={stats.byHost} name={(g) => g.hostId ?? ""} />
        <div className="@4xl:col-span-2">
          <GroupTable title="By driver / model" groups={stats.byDriverModel} name={(g) => [g.driverId, g.model].filter(Boolean).join(" / ")} />
        </div>
      </div>

      <div className="grid grid-cols-1 gap-3 @4xl:grid-cols-3">
        <Card as="section" aria-label="Tasks">
          <CardHeader titleAs="h3" title="Tasks created" description={`${stats.tasks.completed} of ${stats.tasks.total} completed`} />
          <CardContent className="gap-3">
            <StatusSplit byStatus={stats.tasks.byStatus} />
            <div className="text-muted">Completion time: {stats.tasks.completionTime.count === 0 ? "none completed" : `median ${duration(stats.tasks.completionTime.p50Ms)}, longest ${duration(stats.tasks.completionTime.maxMs)}`}</div>
          </CardContent>
        </Card>
        <Card as="section" aria-label="Reviews">
          <CardHeader titleAs="h3" title="Independent review" description={`${stats.reviews.reviewedTasks} reviewed, ${stats.reviews.remediatedTasks} needed rework`} />
          <CardContent className="gap-3">
            <div className="flex items-baseline gap-2">
              <span className="text-[18px] font-semibold leading-6 tabular-nums">{stats.reviews.reviewedTasks ? `${Math.round(stats.reviews.firstPassRate * 100)}%` : "—"}</span>
              <span className="text-xs text-muted">passed on the first review</span>
            </div>
            {stats.reviews.reviewedTasks > 0 && <RateMeter label="First-pass review rate" rate={stats.reviews.firstPassRate} />}
            <div className="text-muted">
              Stuck loops: {stats.stuckLoops} · Blocked escalations: {stats.blocked}
            </div>
          </CardContent>
        </Card>
        <Card as="section" aria-label="Decisions">
          <CardHeader titleAs="h3" title="Human decisions" description="How much of your attention the agents asked for" />
          <CardContent className="gap-3">
            <div className="flex flex-wrap gap-x-6 gap-y-2">
              <Tile label="Opened">{stats.decisions.opened}</Tile>
              <Tile label="Closed">{stats.decisions.closed}</Tile>
              <Tile label="Still open">{stats.decisions.open}</Tile>
            </div>
            <div className="text-muted">
              Turnaround: {stats.decisions.turnaround.count === 0 ? "no closed decisions yet" : `median ${duration(stats.decisions.turnaround.p50Ms)}, mean ${duration(stats.decisions.turnaround.meanMs)}, max ${duration(stats.decisions.turnaround.maxMs)}`}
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
  const [win, setWin] = useState<StatsWindow>("7d");
  const [project, setProject] = useState("");
  const [stats, setStats] = useState<StatsResponse | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [nonce, setNonce] = useState(0);
  // What the totals on screen were loaded for. The trend is cut back from the same instant and for the same
  // filters, so it is fetched once per completed load, never against a half-changed filter.
  const [loaded, setLoaded] = useState<{ asOf: number; win: StatsWindow; project: string } | null>(null);

  const load = useCallback(
    async (signal: AbortSignal) => {
      setLoading(true);
      const now = Date.now();
      const span = windowSpan(win);
      try {
        const s = await client.getStats({ project: project || undefined, since: span ? now - span : undefined }, signal);
        if (signal.aborted) return;
        setStats(s);
        setLoaded({ asOf: now, win, project });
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

  const series = useStatsSeries(client, loaded?.win ?? win, loaded?.project ?? project, loaded?.asOf ?? null);

  return (
    <section aria-labelledby="stats-title" className="flex flex-col gap-3">
      <SectionTitle id="stats-title" title="Stats & telemetry">
        <Select
          aria-label="Project"
          size="sm"
          className="min-w-40"
          value={project || ALL_PROJECTS}
          onChange={(v) => setProject(v === ALL_PROJECTS ? "" : v)}
          options={[{ value: ALL_PROJECTS, label: "All projects" }, ...projects.map((p) => ({ value: p, label: p }))]}
        />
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
      {stats && <StatsView stats={stats} series={series} win={loaded?.win ?? win} />}
    </section>
  );
}
