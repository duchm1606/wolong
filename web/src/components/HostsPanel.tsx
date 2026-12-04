import { useState } from "react";
import { ApiError } from "../lib/api";
import { ago, dateTime, sentence } from "../lib/format";
import { HOST_COMMANDS, type Connection, type Host, type HostCommand } from "../lib/types";
import { describeError, useOperator } from "../state/operator";
import { Badge } from "./confluence/badge";
import { Button } from "./confluence/button";
import { Card, CardContent, CardFooter, CardHeader } from "./confluence/card";
import { EmptyState } from "./confluence/empty-state";
import { ConfirmDialog } from "./ConfirmDialog";
import { circuitTone, connectionTone, hostTone, Meta, SectionTitle, StatusBadge } from "./ui";

const LABEL: Record<HostCommand, string> = { drain: "Drain", undrain: "Undrain", declare_dead: "Declare dead" };

/**
 * Host commands the server offered this principal. `update_quota` is emitted by
 * the Go view but has no HTTP route yet, so it (and any other unknown action)
 * is deliberately not turned into a control.
 */
export function hostCommandsOf(host: Pick<Host, "allowedActions">): HostCommand[] {
  return host.allowedActions.filter((a): a is HostCommand => (HOST_COMMANDS as readonly string[]).includes(a));
}

export function explainHostError(err: unknown): string | undefined {
  if (err instanceof ApiError) {
    if (err.code === "host_reachable") return `This host is still heartbeating, so it is not unreachable and cannot be declared dead. ${err.message}`;
    if (err.code === "host_dead") return `This host was already declared dead. ${err.message}`;
    if (err.code === "missing_reason") return "declare_dead requires a non-empty reason.";
    if (err.status === 403) return `Not permitted: ${describeError(err)}`;
  }
  return undefined;
}

function Meter({ label, used, limit }: { label: string; used: number; limit: number }) {
  const pct = limit > 0 ? Math.min(100, Math.round((used / limit) * 100)) : 0;
  const tone = limit > 0 && used >= limit ? "bg-danger" : pct >= 75 ? "bg-warning" : "bg-info";
  return (
    <div className="min-w-0">
      <div className="mb-0.5 flex justify-between text-xs">
        <span className="text-muted">{label}</span>
        <span>
          {used} / {limit || "∞"}
        </span>
      </div>
      <div className="h-1.5 overflow-hidden rounded-full bg-subtle" role="progressbar" aria-label={label} aria-valuemin={0} aria-valuemax={limit > 0 ? limit : undefined} aria-valuenow={used} aria-valuetext={`${used} of ${limit || "no limit"}`}>
        <div className={`h-full ${tone}`} style={{ width: `${pct}%` }} />
      </div>
    </div>
  );
}

export function HostCard({ host }: { host: Host }) {
  const op = useOperator();
  const [busy, setBusy] = useState<HostCommand | null>(null);
  const [confirmDead, setConfirmDead] = useState(false);
  const commands = hostCommandsOf(host);

  const run = async (c: HostCommand) => {
    setBusy(c);
    try {
      await op.runHostCommand(host.hostId, c, "");
    } catch (e) {
      op.notify({ tone: "danger", title: `${LABEL[c]} failed for ${host.hostId}`, text: explainHostError(e) ?? describeError(e) });
    } finally {
      setBusy(null);
    }
  };

  return (
    <Card as="article" aria-label={`Host ${host.label || host.hostId}`} data-host-id={host.hostId}>
      <CardHeader
        titleAs="h3"
        title={host.label || host.hostId}
        description={<span className="font-mono">{host.hostId}</span>}
        action={<StatusBadge value={host.status} tone={hostTone(host.status)} live={host.status === "online"} />}
      />
      <CardContent className="gap-3">
        <div className="grid grid-cols-2 gap-3">
          <Meter label="Seat quota" used={host.quotaUsed} limit={host.quotaLimit} />
          <Meter label="Open tasks" used={host.openTasksCount} limit={host.openTasksLimit} />
        </div>
        <dl className="m-0 grid grid-cols-1 gap-y-0.5 text-xs">
          <Meta k="heartbeat">
            <span title={dateTime(host.lastHeartbeatAt)}>{ago(host.lastHeartbeatAt, op.now)}</span>
          </Meta>
          <Meta k="harnesses">
            <span className="inline-flex flex-wrap gap-1">
              {host.harnesses.length === 0 ? "none" : host.harnesses.map((h) => <Badge key={h}>{h}</Badge>)}
            </span>
          </Meta>
        </dl>
      </CardContent>
      {commands.length > 0 && (
        <CardFooter className="gap-1.5">
          {commands.map((c) => (
            <Button
              key={c}
              size="sm"
              variant={c === "declare_dead" ? "destructive" : "secondary"}
              loading={busy === c}
              disabled={busy !== null}
              onClick={() => (c === "declare_dead" ? setConfirmDead(true) : run(c))}
            >
              {LABEL[c]}
            </Button>
          ))}
        </CardFooter>
      )}
      <ConfirmDialog
        open={confirmDead}
        title={`Declare ${host.label || host.hostId} dead?`}
        description="Revokes write authority for tasks homed on this host without confirming that its remote processes have exited. Only valid for a host that has stopped heartbeating. A reason is recorded in the audit trail."
        confirmLabel="Declare dead"
        danger
        reasonLabel="Reason (required)"
        explain={explainHostError}
        onConfirm={(reason) => op.runHostCommand(host.hostId, "declare_dead", reason)}
        onClose={() => setConfirmDead(false)}
      />
    </Card>
  );
}

export function ConnectionCard({ c }: { c: Connection }) {
  return (
    <Card as="article" data-connection-id={c.connectionId}>
      <CardHeader
        titleAs="h3"
        title={c.connectionId}
        description={`${c.connectorType} · ${c.projectId}`}
        action={<StatusBadge value={c.status} tone={connectionTone(c.status)} />}
      />
      <CardContent className="gap-2">
        <div className="flex flex-wrap gap-1.5">
          <Badge tone={circuitTone(c.circuitState)}>Circuit {sentence(c.circuitState || "unknown").toLowerCase()}</Badge>
          <Badge tone="neutral">Queue {c.queueDepth}</Badge>
          {c.deliveryUncertainCount > 0 && <Badge tone="warning">{c.deliveryUncertainCount} delivery uncertain</Badge>}
        </div>
        {c.lastError && (
          <div className="whitespace-pre-wrap break-words rounded-md bg-danger-soft px-2.5 py-1.5 text-danger">
            <span className="font-medium">Last error: </span>
            {c.lastError}
          </div>
        )}
      </CardContent>
    </Card>
  );
}

export function HostsPanel({ hosts, connections }: { hosts: Host[]; connections: Connection[] }) {
  return (
    <div className="grid grid-cols-1 items-start gap-6 @4xl:grid-cols-2">
      <section aria-labelledby="hosts-title">
        <SectionTitle id="hosts-title" title="Hosts" count={hosts.length} />
        {hosts.length === 0 ? (
          <EmptyState title="No hosts registered" text="Hosts appear after they register and send a heartbeat." />
        ) : (
          <div className="grid grid-cols-1 gap-3">
            {hosts.map((h) => (
              <HostCard key={h.hostId} host={h} />
            ))}
          </div>
        )}
      </section>
      <section aria-labelledby="conns-title">
        <SectionTitle id="conns-title" title="Connections" count={connections.length} />
        {connections.length === 0 ? (
          <EmptyState title="No connections" text="Connector bindings and their circuit-breaker health show up here." />
        ) : (
          <div className="grid grid-cols-1 gap-3">
            {connections.map((c) => (
              <ConnectionCard key={c.connectionId} c={c} />
            ))}
          </div>
        )}
      </section>
    </div>
  );
}
