// Thin wrappers over the Confluence chart components. Upstream ships every prop with demo defaults (a "$2.7k
// Spend" card, September API calls). On an operations page a default is a fabricated
// number, so nothing here ever relies on one: each wrapper passes every data prop explicitly.

import type { ReactNode } from "react";
import { MeteringChart, type MeteringDay, type MeteringTotal } from "../confluence/metering-chart";
import { StatCard } from "../confluence/stat-card";
import { TrendChart } from "../confluence/trend-chart";

export interface Spark {
  labels: string[];
  long: string[];
  values: number[];
  format: (n: number) => string;
}

export interface KpiProps {
  label: string;
  /** A number is formatted and rolls to its value; a string is shown as is (e.g. "Unknown"). */
  value: number | string;
  format?: (n: number) => string;
  /** Percent change against the previous window; omit when there is nothing to compare with. */
  change?: number;
  changeLabel?: string;
  lowerIsBetter?: boolean;
  spark?: Spark;
  footer?: ReactNode;
  /** A 16px mark before the label, e.g. a status dot. */
  icon?: ReactNode;
  /** Makes the whole card one button. */
  onClick?: () => void;
}

const plain = (n: number) => String(Math.round(n));

export function Kpi({ label, value, format = plain, change, changeLabel = "", lowerIsBetter = false, spark, footer, icon, onClick }: KpiProps) {
  const known = change !== undefined && Number.isFinite(change);
  return (
    <StatCard
      label={label}
      value={value}
      format={format}
      change={known ? change : Number.NaN}
      changeFormat={(n) => `${n >= 10 ? Math.round(n) : n.toFixed(1)}%`}
      changeLabel={known ? changeLabel : ""}
      lowerIsBetter={lowerIsBetter}
      footer={footer}
      icon={icon}
      onClick={onClick}
      chart={
        spark && spark.values.some((v) => v > 0) ? (
          <TrendChart variant="sparkline" label={`${label} over the window`} labels={spark.labels} tooltipLabels={spark.long} series={[{ label, values: spark.values, color: "var(--wl-viz-bar)" }]} format={spark.format} />
        ) : (
          <></>
        )
      }
    />
  );
}

export function UsageBars({ title, period, data, totals, format, emptyText }: { title: string; period: string; data: MeteringDay[]; totals: MeteringTotal[]; format: (n: number) => string; emptyText: string }) {
  return (
    <MeteringChart
      title={title}
      period={period}
      data={data}
      totals={totals}
      live={false}
      badge=""
      format={format}
      axisFormat={format}
      colors={["var(--wl-viz-bar)"]}
      accent="var(--wl-viz-bar)"
      emptyText={emptyText}
      breakdownLimit={4}
      otherLabel="Other"
    />
  );
}
