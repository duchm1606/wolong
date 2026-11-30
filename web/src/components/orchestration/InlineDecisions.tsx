import { useCallback } from "react";
import { dateTime, humanize, until } from "../../lib/format";
import type { InboxItem } from "../../lib/types";
import { useOperator } from "../../state/operator";
import { useDecisionResolver, type DecisionResolver, type ResolveNotice } from "../../state/useDecisionResolver";
import { ApprovalCard, type ApprovalRisk } from "../confluence/approval-card";
import { DecisionCard, type DecisionCardItem } from "../confluence/decision-card";
import { Banner, SectionTitle, Untrusted } from "../ui";

const UNTRUSTED_NOTE = "⚠ Summary, evidence and choice labels are seat-provided text — untrusted, shown as plain text.";

export function canResolve(item: InboxItem): boolean {
  return item.allowedActions.includes("resolve_decision");
}

/** Routine decisions use the multi-choice decision card; irreversible / policy-loosening ones get the risk-framed approval card. */
export function isApproval(item: InboxItem): boolean {
  return item.authorityTier !== "routine";
}

export function riskOf(item: InboxItem): ApprovalRisk {
  return item.authorityTier === "routine" ? "low" : item.authorityTier === "irreversible" || item.authorityTier === "policy_loosen" ? "high" : "medium";
}

function Problem({ resolver, item }: { resolver: DecisionResolver; item: InboxItem }) {
  const err = resolver.errors[item.decisionId];
  if (!err) return null;
  return (
    <Banner tone="warning" title={err.title} onDismiss={() => resolver.dismissError(item.decisionId)}>
      {err.text}
    </Banner>
  );
}

function Context({ item, now }: { item: InboxItem; now: number }) {
  return (
    <div className="flex flex-col gap-2">
      <div className="text-[11px] text-warning">{UNTRUSTED_NOTE}</div>
      {item.evidence.length > 0 && (
        <Untrusted label="Evidence from the seat — untrusted">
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
          <div className="mt-1 text-[11px] text-muted">{dateTime(a.at)}</div>
        </Untrusted>
      ))}
      <div className="text-[11px] text-muted">
        opened {dateTime(item.createdAt)}
        {item.expiresAt ? ` · expires ${until(item.expiresAt, now)}` : ""} · r{item.decisionRevision}
      </div>
    </div>
  );
}

/**
 * Open decisions resolved in place on the orchestration screen. Both card kinds resolve through
 * useDecisionResolver: exact {expectedDecisionRevision, choiceId}, 409s kept visible, controls only when the
 * daemon granted `resolve_decision` (a read-only principal sees the choices as inert text).
 */
export function InlineDecisions({ items }: { items: InboxItem[] }) {
  const op = useOperator();
  const notify = useCallback((n: ResolveNotice) => op.notify(n), [op]);
  const resolver = useDecisionResolver(notify);
  if (items.length === 0) return null;

  const routine = items.filter((i) => !isApproval(i));
  const approvals = items.filter(isApproval);

  const cardItems: DecisionCardItem[] = routine.map((item) => ({
    id: item.decisionId,
    task: (
      <>
        <button type="button" className="font-mono hover:underline" onClick={() => op.openTask(item.taskId)} aria-label={`Open task ${item.taskId}`}>
          {item.taskId}
        </button>
        <span> · {humanize(item.escalationKind)}</span>
      </>
    ),
    question: item.summary || "(no summary)",
    options: item.choices.map((c) => ({ id: c.choiceId, title: c.label, recommended: c.choiceId === item.defaultChoiceId })),
    readOnly: !canResolve(item),
    busyOptionId: resolver.busy[item.decisionId] ?? null,
    facts: item.costOfWaiting ? [{ label: "Cost of waiting", value: item.costOfWaiting }] : undefined,
    footer: (
      <div className="flex flex-col gap-2 px-1.5 pb-1.5">
        <Problem resolver={resolver} item={item} />
        <Context item={item} now={op.now} />
      </div>
    ),
  }));

  return (
    <section aria-labelledby="orch-decisions-title" className="flex flex-col gap-3" data-testid="inline-decisions">
      <SectionTitle id="orch-decisions-title" title="Needs your decision" count={items.length} />
      {cardItems.length > 0 && (
        <DecisionCard
          decisions={cardItems}
          onDecide={(decisionId, optionId) => {
            const item = routine.find((i) => i.decisionId === decisionId);
            const label = item?.choices.find((c) => c.choiceId === optionId)?.label ?? optionId;
            if (item && canResolve(item)) void resolver.resolve(item, optionId, label);
          }}
        />
      )}
      {approvals.map((item) => (
        <ApprovalCard
          key={item.decisionId}
          title={item.summary || "(no summary)"}
          description={
            <span>
              <button type="button" className="font-mono hover:underline" onClick={() => op.openTask(item.taskId)} aria-label={`Open task ${item.taskId}`}>
                {item.taskId}
              </button>
              {" · "}
              {humanize(item.escalationKind)} · {humanize(item.authorityTier)}
            </span>
          }
          risk={riskOf(item)}
          details={[
            { label: "Decision", value: item.decisionId },
            { label: "Authority tier", value: humanize(item.authorityTier) },
            ...(item.costOfWaiting ? [{ label: "Cost of waiting", value: item.costOfWaiting }] : []),
          ]}
          choices={item.choices.map((c) => ({ id: c.choiceId, label: c.label, primary: c.choiceId === item.defaultChoiceId }))}
          busyChoiceId={resolver.busy[item.decisionId] ?? null}
          readOnly={!canResolve(item)}
          onChoose={(choiceId) => {
            const label = item.choices.find((c) => c.choiceId === choiceId)?.label ?? choiceId;
            if (canResolve(item)) void resolver.resolve(item, choiceId, label);
          }}
          footer={
            <div className="flex flex-col gap-2 px-1 pt-2">
              <Problem resolver={resolver} item={item} />
              <Context item={item} now={op.now} />
            </div>
          }
        />
      ))}
    </section>
  );
}
