import { dateTime, humanize } from "../lib/format";
import type { Alert } from "../lib/types";
import { useOperator } from "../state/operator";
import { Badge } from "./confluence/badge";
import { Card, CardContent } from "./confluence/card";
import { EmptyState } from "./confluence/empty-state";
import { SectionTitle, severityTone } from "./ui";
import { ago } from "../lib/format";

export function AlertsPanel({ alerts }: { alerts: Alert[] }) {
  const op = useOperator();
  return (
    <section aria-labelledby="alerts-title" className="flex flex-col gap-3">
      <SectionTitle id="alerts-title" title="Alerts" count={alerts.length} />
      {alerts.length === 0 ? (
        <EmptyState title="No alerts" text="Delivery uncertainty, stuck loops and degraded connections raise alerts here." />
      ) : (
        alerts.map((a) => (
          <Card as="article" key={a.alertId} data-alert-id={a.alertId}>
            <CardContent className="gap-1.5">
              <div className="flex flex-wrap items-center gap-2">
                <Badge tone={severityTone(a.severity)} dot>
                  {a.severity || "unknown"}
                </Badge>
                <Badge tone="neutral">{humanize(a.kind)}</Badge>
                <span className="font-mono text-muted">{a.subjectId}</span>
                <span className="ml-auto text-muted" title={dateTime(a.createdAt)}>
                  {ago(a.createdAt, op.now)}
                </span>
              </div>
              <div className="whitespace-pre-wrap break-words">{a.message}</div>
            </CardContent>
          </Card>
        ))
      )}
    </section>
  );
}
