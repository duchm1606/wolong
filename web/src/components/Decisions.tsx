import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { ago, dateTime, humanize, until } from "../lib/format";
import type { InboxItem, Row } from "../lib/types";
import { useOperator } from "../state/operator";
import { useDecisionResolver, type DecisionResolver, type ResolveNotice } from "../state/useDecisionResolver";
import { Button } from "./confluence/button";
import { DecisionCard, type DecisionCardItem } from "./confluence/decision-card";
import { EmptyState } from "./confluence/empty-state";
import { Kbd } from "./confluence/kbd";
import { Banner, SectionTitle, Untrusted } from "./ui";

/** Delivery states worth a word on the card; a notice that is on its way or has arrived says nothing. */
const DELIVERY_PROBLEM: Record<string, string> = {
  delivery_uncertain: "Notice delivery unconfirmed",
  failed_fallback_active: "Notice delivery failed, fallback active",
};

/** A decision this close to expiring is the one thing on the page that earns colour. */
const URGENT_MS = 6 * 3_600_000;

export function canResolve(item: InboxItem): boolean {
  return item.allowedActions.includes("resolve_decision");
}

export type Risk = "low" | "medium" | "high";

/** Every decision is drawn by the same card; what a ruling can break only changes the badge it carries. */
export function riskOf(item: InboxItem): Risk {
  return item.authorityTier === "routine" ? "low" : item.authorityTier === "irreversible" || item.authorityTier === "policy_loosen" ? "high" : "medium";
}

const RISK_BADGE: Record<Risk, string> = { low: "Needs you", medium: "Medium risk", high: "High risk" };

function Problem({ resolver, item }: { resolver: DecisionResolver; item: InboxItem }) {
  const err = resolver.errors[item.decisionId];
  if (!err) return null;
  return (
    <Banner tone="warning" title={err.title} onDismiss={() => resolver.dismissError(item.decisionId)}>
      {err.text}
    </Banner>
  );
}

/** Under the choices: what the seat pointed at, and one quiet line saying when the decision was opened and its id. */
function Context({ item }: { item: InboxItem }) {
  const { now } = useOperator();
  const problem = DELIVERY_PROBLEM[item.deliveryStatus];
  return (
    <div className="flex flex-col gap-2">
      {item.evidence.length > 0 && (
        <Untrusted label="Evidence from the seat, untrusted">
          <ul className="m-0 list-disc pl-4">
            {item.evidence.map((e, i) => (
              <li key={i}>{e}</li>
            ))}
          </ul>
        </Untrusted>
      )}
      {item.pendingAmendments.map((a) => (
        <Untrusted key={a.amendmentId} label={`Untrusted external text${a.principalId ? ` · from ${a.principalId}` : ""}`}>
          {a.untrustedText}
          <div className="mt-1 text-xs text-muted">{dateTime(a.at)}</div>
        </Untrusted>
      ))}
      <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5 text-xs text-muted">
        <span>
          <span title={dateTime(item.createdAt)}>Opened {ago(item.createdAt, now)}</span>
          {problem && <span className="text-warning"> · {problem}</span>}
        </span>
        <span className="font-mono">{item.decisionId}</span>
      </div>
    </div>
  );
}

/**
 * When the decision lapses, as a fact row ("Expires  in 3h 44m"). It sits with the facts, not in the card's header
 * line, because that line truncates on a narrow screen and the deadline is the one thing that must not be cut.
 * Plain text always; warning colour only inside the last six hours.
 */
function deadlineFact(item: InboxItem, now: number): { label: string; value: ReactNode }[] {
  if (!item.expiresAt) return [];
  const urgent = item.expiresAt - now < URGENT_MS;
  return [
    {
      label: "Expires",
      value: (
        <span className={urgent ? "font-medium text-warning" : undefined} title={dateTime(item.expiresAt)}>
          {until(item.expiresAt, now)}
        </span>
      ),
    },
  ];
}

/** The task a decision belongs to, by the name the operator knows it by; opens the task. */
function TaskName({ item, rows }: { item: InboxItem; rows: Row[] }) {
  const op = useOperator();
  const title = rows.find((r) => r.taskId === item.taskId)?.title || item.taskId;
  return (
    <button type="button" className="inline-flex min-h-6 items-center text-left font-medium text-ink hover:underline" onClick={() => op.openTask(item.taskId)} aria-label={`Open task ${item.taskId}`}>
      {title}
    </button>
  );
}

/**
 * The second step of a ruling. Choosing an option only stages it; nothing is sent until this is confirmed, because a
 * resolved decision cannot be taken back. Focus moves here so the keyboard path is choose, Enter, Enter.
 */
function ConfirmRuling({ item, choiceId, busy, onConfirm, onCancel }: { item: InboxItem; choiceId: string; busy: boolean; onConfirm: () => void; onCancel: () => void }) {
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    box.current?.querySelector<HTMLButtonElement>("[data-confirm]")?.focus();
  }, [choiceId]);
  const label = item.choices.find((c) => c.choiceId === choiceId)?.label ?? choiceId;
  return (
    <div ref={box} role="group" aria-label={`Confirm the ruling for ${item.decisionId}`} className="flex flex-wrap items-center gap-2 rounded-md bg-subtle px-3 py-2">
      <span className="min-w-0 flex-1 text-ink">
        Rule <span className="font-medium">{label}</span>? This cannot be undone.
      </span>
      <Button size="sm" variant="secondary" disabled={busy} onClick={onCancel}>
        Cancel
      </Button>
      <Button size="sm" variant="primary" loading={busy} data-confirm="" onClick={onConfirm}>
        Confirm
      </Button>
    </div>
  );
}

function toCardItem(item: InboxItem, resolver: DecisionResolver, rows: Row[], now: number, footer: DecisionCardItem["footer"]): DecisionCardItem {
  return {
    id: item.decisionId,
    task: (
      <>
        <TaskName item={item} rows={rows} />
        <span> · {humanize(item.escalationKind)}</span>
      </>
    ),
    question: item.summary || "(no summary)",
    options: item.choices.map((c) => ({ id: c.choiceId, title: c.label, recommended: c.choiceId === item.defaultChoiceId })),
    readOnly: !canResolve(item),
    busyOptionId: resolver.busy[item.decisionId] ?? null,
    facts: [
      ...deadlineFact(item, now),
      ...(item.authorityTier !== "routine" ? [{ label: "Authority tier", value: humanize(item.authorityTier) }] : []),
      ...(item.costOfWaiting ? [{ label: "Cost of waiting", value: item.costOfWaiting }] : []),
    ],
    footer,
  };
}

/**
 * The open decisions, one card each, in the daemon's order. This is the only decision UI: the landing view and
 * the Decision Inbox tab both render it. Every decision uses the same choice card; an irreversible or
 * policy-loosening one carries a risk badge. A ruling takes two steps: choosing an option stages it, Confirm sends
 * exactly {expectedDecisionRevision, choiceId}. 409s stay visible, and controls appear only when the daemon
 * granted `resolve_decision` (a read-only principal sees the choices as inert text).
 */
export function Decisions({ items, title, rows = [], showEmpty = false }: { items: InboxItem[]; title: string; rows?: Row[]; showEmpty?: boolean }) {
  const op = useOperator();
  const notify = useCallback((n: ResolveNotice) => op.notify(n), [op]);
  const resolver = useDecisionResolver(notify);
  // decisionId -> the choice staged for confirmation, with the revision it was staged against.
  const [staged, setStaged] = useState<Record<string, { choiceId: string; revision: number }>>({});
  if (items.length === 0 && !showEmpty) return null;

  const stage = (item: InboxItem, choiceId: string) => {
    if (canResolve(item)) setStaged((s) => ({ ...s, [item.decisionId]: { choiceId, revision: item.decisionRevision } }));
  };
  const unstage = (decisionId: string) => setStaged(({ [decisionId]: _, ...rest }) => rest);
  const confirm = (item: InboxItem, choiceId: string) => {
    const label = item.choices.find((c) => c.choiceId === choiceId)?.label ?? choiceId;
    void resolver.resolve(item, choiceId, label).finally(() => unstage(item.decisionId));
  };

  return (
    <section aria-labelledby="decisions-title" className="flex min-w-0 flex-col gap-3" data-testid="decisions">
      <SectionTitle id="decisions-title" title={title} count={items.length}>
        {items.length > 1 && (
          <span className="hidden items-center gap-1.5 text-xs text-muted md:flex">
            <Kbd keys="n" /> next <Kbd keys="p" /> previous
          </span>
        )}
      </SectionTitle>
      {items.length === 0 && <EmptyState title="No open decisions" text="Decisions that need a human appear here the moment a seat escalates." />}
      {items.map((item) => {
        const pick = staged[item.decisionId];
        // A staged choice does not survive the decision changing under it.
        const choiceId = pick && pick.revision === item.decisionRevision && item.choices.some((c) => c.choiceId === pick.choiceId) ? pick.choiceId : null;
        const busy = (resolver.busy[item.decisionId] ?? null) !== null;
        const footer = (
          <div className="flex flex-col gap-2 px-1.5 pb-1.5 pt-1">
            {choiceId && <ConfirmRuling item={item} choiceId={choiceId} busy={busy} onConfirm={() => confirm(item, choiceId)} onCancel={() => unstage(item.decisionId)} />}
            <Problem resolver={resolver} item={item} />
            <Context item={item} />
          </div>
        );
        return (
          <article key={item.decisionId} aria-label={item.summary || item.decisionId} data-decision-id={item.decisionId}>
            <DecisionCard
              decisions={[toCardItem(item, resolver, rows, op.now, footer)]}
              onDecide={(_, optionId) => stage(item, optionId)}
              badge={RISK_BADGE[riskOf(item)]}
              className={riskOf(item) === "low" ? undefined : "wl-decision--risk"}
            />
          </article>
        );
      })}
    </section>
  );
}
