import { useCallback, useState } from "react";
import { ApiError } from "../lib/api";
import type { InboxItem, ResolveOutcome } from "../lib/types";
import { describeError, useOperator } from "./operator";

export interface ResolveProblem {
  title: string;
  text?: string;
}

export interface ResolveNotice {
  tone: "success" | "warning" | "danger";
  title: string;
  text?: string;
}

export interface DecisionResolver {
  /** decisionId -> the choice being submitted right now. */
  busy: Readonly<Record<string, string>>;
  /** decisionId -> the last failure. It stays until dismissed or the next attempt: a card is never silently removed. */
  errors: Readonly<Record<string, ResolveProblem>>;
  resolve: (item: InboxItem, choiceId: string, label: string) => Promise<void>;
  dismissError: (decisionId: string) => void;
}

/**
 * The one place a decision is resolved from the UI. It sends exactly
 * {expectedDecisionRevision, choiceId} (via WolongClient.resolveDecision), surfaces 409 `decision_closed`
 * (with the server's `outcome.reply`) and 409 `stale_revision` visibly, and always refetches the view so the
 * card re-renders at the daemon's latest revision. The caller must only offer it when the daemon granted
 * `resolve_decision`.
 */
export function useDecisionResolver(onOutcome?: (n: ResolveNotice) => void): DecisionResolver {
  const op = useOperator();
  const [busy, setBusy] = useState<Record<string, string>>({});
  const [errors, setErrors] = useState<Record<string, ResolveProblem>>({});

  const setError = (id: string, problem: ResolveProblem | null) =>
    setErrors((cur) => {
      if (!problem) {
        const { [id]: _drop, ...rest } = cur;
        return rest;
      }
      return { ...cur, [id]: problem };
    });

  const resolve = useCallback(
    async (item: InboxItem, choiceId: string, label: string) => {
      const id = item.decisionId;
      setBusy((b) => ({ ...b, [id]: choiceId }));
      setError(id, null);
      try {
        const out: ResolveOutcome = await op.client.resolveDecision(id, item.decisionRevision, choiceId);
        onOutcome?.({ tone: "success", title: `Resolved ${id}`, text: `Chose “${label}”${out.outcome ? ` (${out.outcome})` : ""}` });
      } catch (e) {
        if (e instanceof ApiError && e.status === 409 && e.code === "decision_closed") {
          const closed = { title: `${id} was already closed`, text: e.outcome?.reply || e.message };
          setError(id, closed);
          onOutcome?.({ tone: "warning", ...closed });
        } else if (e instanceof ApiError && e.status === 409 && e.code === "stale_revision") {
          setError(id, { title: "This decision changed while you were looking at it", text: "Nothing was recorded. The card has been refreshed to the latest revision — review it and choose again." });
        } else if (e instanceof ApiError && e.isAuth) {
          setError(id, { title: e.status === 403 ? "Not permitted to resolve this decision" : "Token rejected", text: describeError(e) });
        } else {
          setError(id, { title: "Could not resolve the decision", text: describeError(e) });
        }
      } finally {
        setBusy((b) => {
          const { [id]: _drop, ...rest } = b;
          return rest;
        });
        void op.refresh();
      }
    },
    [op, onOutcome],
  );

  const dismissError = useCallback((id: string) => setError(id, null), []);
  return { busy, errors, resolve, dismissError };
}
