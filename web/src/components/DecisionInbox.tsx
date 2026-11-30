import { useState } from "react";
import { ApiError } from "../lib/api";
import { ago, dateTime, humanize, until } from "../lib/format";
import type { InboxItem, ResolveOutcome } from "../lib/types";
import { describeError, useOperator } from "../state/operator";
import { Badge } from "./confluence/badge";
import { Button } from "./confluence/button";
import { Card, CardContent, CardFooter, CardHeader } from "./confluence/card";
import { EmptyState } from "./confluence/empty-state";
import { Banner, deliveryTone, SectionTitle, StatusBadge, Untrusted } from "./ui";

interface Notice {
  key: number;
  tone: "success" | "warning" | "danger";
  title: string;
  text?: string;
}

/** Wolong's own decision card, built from Confluence primitives. It never auto-removes a row: stale/closed outcomes stay visible. */
export function DecisionCard({ item, onOutcome }: { item: InboxItem; onOutcome: (n: Omit<Notice, "key">) => void }) {
  const op = useOperator();
  const [busyChoice, setBusyChoice] = useState<string | null>(null);
  const [error, setError] = useState<{ title: string; text?: string } | null>(null);
  const canResolve = item.allowedActions.includes("resolve_decision");

  const resolve = async (choiceId: string, label: string) => {
    setBusyChoice(choiceId);
    setError(null);
    try {
      const out: ResolveOutcome = await op.client.resolveDecision(item.decisionId, item.decisionRevision, choiceId);
      onOutcome({ tone: "success", title: `Resolved ${item.decisionId}`, text: `Chose “${label}”${out.outcome ? ` (${out.outcome})` : ""}` });
    } catch (e) {
      if (e instanceof ApiError && e.status === 409 && e.code === "decision_closed") {
        const reply = e.outcome?.reply || e.message;
        const closed = { title: `${item.decisionId} was already closed`, text: reply };
        setError(closed);
        onOutcome({ tone: "warning", ...closed });
      } else if (e instanceof ApiError && e.status === 409 && e.code === "stale_revision") {
        setError({ title: "This decision changed while you were looking at it", text: "Nothing was recorded. The card has been refreshed to the latest revision — review it and choose again." });
      } else if (e instanceof ApiError && e.isAuth) {
        setError({ title: e.status === 403 ? "Not permitted to resolve this decision" : "Token rejected", text: describeError(e) });
      } else {
        setError({ title: "Could not resolve the decision", text: describeError(e) });
      }
    } finally {
      setBusyChoice(null);
      void op.refresh();
    }
  };

  return (
    <Card as="article" aria-labelledby={`dec-${item.decisionId}`} data-decision-id={item.decisionId}>
      <CardHeader
        titleAs="h3"
        title={<span id={`dec-${item.decisionId}`}>{item.summary || "(no summary)"}</span>}
        description={
          <span className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <span className="font-mono">{item.decisionId}</span>
            <span aria-hidden="true">·</span>
            <button type="button" className="font-mono text-info hover:underline" onClick={() => op.openTask(item.taskId)}>
              {item.taskId}
            </button>
            <span aria-hidden="true">·</span>
            <span>{item.projectId}</span>
          </span>
        }
        action={
          <div className="flex flex-wrap justify-end gap-1.5">
            <Badge tone="warning">{humanize(item.escalationKind)}</Badge>
            <Badge tone="neutral">{humanize(item.authorityTier)}</Badge>
            <StatusBadge value={item.deliveryStatus} tone={deliveryTone(item.deliveryStatus)} />
          </div>
        }
      />
      <CardContent className="flex flex-col gap-3">
        {item.evidence.length > 0 && (
          <div>
            <div className="mb-1 text-[11px] font-medium uppercase tracking-wide text-muted">Evidence</div>
            <Untrusted label="Evidence from the seat — untrusted">
              <ul className="m-0 list-disc pl-4">
                {item.evidence.map((e, i) => (
                  <li key={i}>{e}</li>
                ))}
              </ul>
            </Untrusted>
          </div>
        )}
        {item.costOfWaiting && (
          <div>
            <span className="text-muted">Cost of waiting: </span>
            <span>{item.costOfWaiting}</span>
          </div>
        )}
        {item.pendingAmendments.length > 0 && (
          <div className="flex flex-col gap-1.5">
            <div className="text-[11px] font-medium uppercase tracking-wide text-muted">Pending amendments ({item.pendingAmendments.length})</div>
            {item.pendingAmendments.map((a) => (
              <Untrusted key={a.amendmentId} label={`Untrusted external text${a.principalId ? ` · from ${a.principalId}` : ""}`}>
                {a.untrustedText}
                <div className="mt-1 text-[11px] text-muted">{dateTime(a.at)}</div>
              </Untrusted>
            ))}
          </div>
        )}
        {error && (
          <Banner tone="warning" title={error.title} onDismiss={() => setError(null)}>
            {error.text}
          </Banner>
        )}
      </CardContent>
      <CardFooter className="flex-wrap gap-2">
        {canResolve ? (
          <div role="group" aria-label={`Choices for ${item.decisionId}`} className="flex flex-wrap gap-2">
            {item.choices.map((c) => (
              <Button
                key={c.choiceId}
                variant={c.choiceId === item.defaultChoiceId ? "primary" : "secondary"}
                size="sm"
                loading={busyChoice === c.choiceId}
                disabled={busyChoice !== null}
                onClick={() => resolve(c.choiceId, c.label)}
              >
                {c.label}
              </Button>
            ))}
            {item.defaultChoiceId && <Badge tone="info">default: {item.choices.find((c) => c.choiceId === item.defaultChoiceId)?.label ?? item.defaultChoiceId}</Badge>}
          </div>
        ) : (
          <div className="flex flex-wrap items-center gap-2 text-muted">
            <Badge tone="neutral">read-only</Badge>
            <span>You cannot resolve this decision.</span>
            {item.choices.map((c) => (
              <span key={c.choiceId} className="rounded bg-subtle px-1.5">
                {c.label}
                {c.choiceId === item.defaultChoiceId ? " (default)" : ""}
              </span>
            ))}
          </div>
        )}
        <span className="ml-auto text-muted" title={dateTime(item.createdAt)}>
          opened {ago(item.createdAt, op.now)}
          {item.expiresAt ? ` · expires ${until(item.expiresAt, op.now)}` : ""} · r{item.decisionRevision}
        </span>
      </CardFooter>
    </Card>
  );
}

export function DecisionInbox({ items }: { items: InboxItem[] }) {
  const [notices, setNotices] = useState<Notice[]>([]);
  const push = (n: Omit<Notice, "key">) => setNotices((l) => [...l, { ...n, key: Date.now() + l.length }]);
  return (
    <section aria-labelledby="inbox-title" className="flex flex-col gap-3">
      <SectionTitle id="inbox-title" title="Decision Inbox" count={items.length} />
      {notices.map((n) => (
        <Banner key={n.key} tone={n.tone} title={n.title} onDismiss={() => setNotices((l) => l.filter((x) => x.key !== n.key))}>
          {n.text}
        </Banner>
      ))}
      {items.length === 0 ? (
        <EmptyState title="No open decisions" text="Decisions that need a human appear here the moment a seat escalates." />
      ) : (
        items.map((it) => <DecisionCard key={it.decisionId} item={it} onOutcome={push} />)
      )}
    </section>
  );
}
