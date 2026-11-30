// Adapted from github.com/cavaldos/confluenceUI @ f039dd2 (components/decision-card, a bundle reconstruction).
// See NOTICE.md.
//
// Wolong changes: strict types (no `@ts-nocheck`); the free-text "your own answer" box is removed because the
// Operator API accepts exactly {expectedDecisionRevision, choiceId}; the digit shortcuts only move the selection
// (they never submit - resolving a decision is irreversible); a `readOnly` mode renders the options as inert text
// with no controls, for principals the daemon offers no `resolve_decision` action. Every string is plain React text.

import { useEffect, useId, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import "./decision-card.css";

export interface DecisionOption {
  id: string;
  title: string;
  recommended?: boolean;
}

export interface DecisionFact {
  label: string;
  value: ReactNode;
}

export interface DecisionCardItem {
  id: string;
  /** Short context line in the card header (e.g. the task id). */
  task: ReactNode;
  question: string;
  facts?: DecisionFact[];
  options: DecisionOption[];
  /** True when the viewer may not resolve it: options render as inert text. */
  readOnly?: boolean;
  /** Option currently being submitted (disables the rest). */
  busyOptionId?: string | null;
  /** Rendered under the options: errors, evidence, amendments. */
  footer?: ReactNode;
}

export interface DecisionCardProps {
  decisions: DecisionCardItem[];
  onDecide: (decisionId: string, optionId: string) => void;
  /** Header badge text. */
  badge?: string;
  className?: string;
}

const ChevronLeft = () => (
  <svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="m9.75 4-4 4 4 4" />
  </svg>
);
const ChevronRight = () => (
  <svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="m6.25 4 4 4-4 4" />
  </svg>
);

export function DecisionCard({ decisions, onDecide, badge = "Needs you", className }: DecisionCardProps) {
  const [index, setIndex] = useState(0);
  const current = decisions[Math.min(index, Math.max(0, decisions.length - 1))];
  const labelId = `ui-dcc-q-${useId().replace(/[^a-zA-Z0-9_-]/g, "")}`;
  const rows = useRef<HTMLDivElement>(null);
  const [selected, setSelected] = useState(0);
  const optionsKey = current?.options.map((o) => o.id).join("\0") ?? "";

  useEffect(() => {
    if (index > decisions.length - 1) setIndex(Math.max(0, decisions.length - 1));
  }, [decisions.length, index]);
  useEffect(() => {
    const rec = current?.options.findIndex((o) => o.recommended) ?? -1;
    setSelected(Math.max(0, rec));
  }, [current?.id, optionsKey]);

  if (!current) return null;
  const options = current.options;
  const busy = current.busyOptionId != null;

  const focusRow = (i: number) => {
    setSelected(i);
    rows.current?.querySelector<HTMLElement>(`[data-row="${i}"]`)?.focus();
  };
  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (current.readOnly || event.metaKey || event.ctrlKey || event.altKey || event.nativeEvent.isComposing) return;
    if ((event.target as HTMLElement).getAttribute("role") !== "option") return;
    const digit = Number(event.key);
    if (Number.isInteger(digit) && digit >= 1 && digit <= options.length) {
      event.preventDefault();
      focusRow(digit - 1);
    } else if (event.key === "ArrowDown" || event.key === "ArrowRight") {
      event.preventDefault();
      focusRow(Math.min(options.length - 1, selected + 1));
    } else if (event.key === "ArrowUp" || event.key === "ArrowLeft") {
      event.preventDefault();
      focusRow(Math.max(0, selected - 1));
    } else if (event.key === "Home") {
      event.preventDefault();
      focusRow(0);
    } else if (event.key === "End") {
      event.preventDefault();
      focusRow(options.length - 1);
    }
  };

  return (
    <div className={["ui-dcc", className].filter(Boolean).join(" ")} data-mode="full">
      <div className="ui-dcc__wrap">
        <div className="ui-dcc__inner">
          <div className="ui-dcc__box" role="group" aria-labelledby={labelId} onKeyDown={onKeyDown} key={current.id}>
            <div className="ui-dcc__head">
              <span className="ui-dcc__badge">{badge}</span>
              <span className="ui-dcc__task" dir="auto">
                {current.task}
              </span>
              {decisions.length > 1 && (
                <span className="ui-dcc__tools">
                  <span className="ui-dcc__pager">
                    <button type="button" className="ui-dcc__page" data-step="prev" aria-label="Previous decision" onClick={() => setIndex((i) => (i - 1 + decisions.length) % decisions.length)}>
                      <ChevronLeft />
                    </button>
                    <span className="ui-dcc__num ui-dcc__count" style={{ minWidth: `${`${decisions.length} of ${decisions.length}`.length}ch` }}>
                      {index + 1} of {decisions.length}
                    </span>
                    <button type="button" className="ui-dcc__page" data-step="next" aria-label="Next decision" onClick={() => setIndex((i) => (i + 1) % decisions.length)}>
                      <ChevronRight />
                    </button>
                  </span>
                </span>
              )}
            </div>
            <div className="ui-dcc__body">
              <p id={labelId} className="ui-dcc__q" dir="auto">
                {current.question}
              </p>
              {current.facts && current.facts.length > 0 && (
                <dl className="ui-dcc__facts">
                  {current.facts.slice(0, 3).map((f, i) => (
                    <div key={i}>
                      <dt title={f.label}>{f.label}</dt>
                      <dd dir="auto">{f.value}</dd>
                    </div>
                  ))}
                </dl>
              )}
              {current.readOnly ? (
                <ul className="ui-dcc__rows" aria-label="Choices (read-only)" style={{ listStyle: "none", margin: 0, padding: 0 }}>
                  {options.map((o, n) => (
                    <li key={o.id} className="ui-dcc__opt" data-readonly="">
                      <span className="ui-dcc__row">
                        <span className="ui-dcc__key ui-dcc__num" aria-hidden="true">
                          {n + 1}
                        </span>
                        <span className="ui-dcc__text">
                          <span className="ui-dcc__title" dir="auto">
                            {o.title}
                          </span>
                        </span>
                        {o.recommended && <span className="ui-dcc__tag ui-dcc__tag--row">Default</span>}
                      </span>
                    </li>
                  ))}
                </ul>
              ) : (
                <div ref={rows} className="ui-dcc__rows" role="listbox" aria-labelledby={labelId} aria-orientation="vertical">
                  {options.map((o, n) => (
                    <button
                      key={o.id}
                      type="button"
                      role="option"
                      className="ui-dcc__opt"
                      data-row={n}
                      aria-selected={n === selected}
                      aria-busy={current.busyOptionId === o.id || undefined}
                      aria-keyshortcuts={String(n + 1)}
                      tabIndex={n === selected ? 0 : -1}
                      disabled={busy}
                      onFocus={() => setSelected(n)}
                      onClick={() => onDecide(current.id, o.id)}>
                      <span className="ui-dcc__row">
                        <span className="ui-dcc__key ui-dcc__num" aria-hidden="true">
                          {n + 1}
                        </span>
                        <span className="ui-dcc__text">
                          <span className="ui-dcc__title" dir="auto">
                            {o.title}
                          </span>
                        </span>
                        {current.busyOptionId === o.id && <span className="ui-dcc__tag ui-dcc__tag--row">Sending…</span>}
                        {o.recommended && current.busyOptionId !== o.id && <span className="ui-dcc__tag ui-dcc__tag--row">Default</span>}
                      </span>
                    </button>
                  ))}
                </div>
              )}
              {current.footer}
            </div>
          </div>
        </div>
      </div>
    </div>
  );
}

export default DecisionCard;
