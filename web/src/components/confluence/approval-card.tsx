// Adapted from github.com/cavaldos/confluenceUI @ f039dd2 (components/approval-card, a bundle reconstruction).
// See NOTICE.md.
//
// Wolong changes: strict types (no `@ts-nocheck`). Upstream is a binary Approve/Deny gate that auto-denies on
// Escape and on a countdown, with an "always allow" box. A Wolong decision has N daemon-defined choices and is
// irreversible, so: the actions are the caller's `choices` (the primary one is the daemon's default), there is no
// keyboard auto-deny, no timeout auto-resolve and no "always allow". A `readOnly` card has no controls at all.
// Every string is plain React text.

import { useId, type ReactNode } from "react";
import "./approval-card.css";

export type ApprovalRisk = "low" | "medium" | "high";

export interface ApprovalChoice {
  id: string;
  label: string;
  /** The daemon's default choice; styled as the primary action. */
  primary?: boolean;
}

export interface ApprovalDetail {
  label: string;
  value: ReactNode;
}

export interface ApprovalCardProps {
  title: string;
  description?: ReactNode;
  risk?: ApprovalRisk;
  icon?: ReactNode;
  details?: ApprovalDetail[];
  /** Free content under the details (evidence, amendments). */
  children?: ReactNode;
  choices: ApprovalChoice[];
  /** The choice being submitted: its button shows a spinner and every button is inert. */
  busyChoiceId?: string | null;
  onChoose: (choiceId: string) => void;
  /** No controls are rendered: the daemon offered this principal no `resolve_decision`. */
  readOnly?: boolean;
  /** Shown beside the actions, e.g. "expires in 14m". */
  note?: ReactNode;
  /** Rendered under the card: errors that must stay visible. */
  footer?: ReactNode;
  className?: string;
}

const RISK_LABEL: Record<ApprovalRisk, string> = { low: "Low", medium: "Medium", high: "High" };

const Shield = () => (
  <svg viewBox="0 0 24 24" aria-hidden="true">
    <path d="M12 3 5 5.8v5.4c0 4.3 2.9 8.2 7 9.8 4.1-1.6 7-5.5 7-9.8V5.8L12 3Z" />
    <path d="m9.2 12.2 2 2 3.8-4" />
  </svg>
);

export function ApprovalCard({ title, description, risk, icon, details, children, choices, busyChoiceId = null, onChoose, readOnly = false, note, footer, className }: ApprovalCardProps) {
  const uid = useId();
  const titleId = `${uid}-title`;
  const descId = `${uid}-desc`;
  const busy = busyChoiceId !== null;
  return (
    <div
      className={["ui-apc", className].filter(Boolean).join(" ")}
      role="group"
      aria-labelledby={titleId}
      aria-describedby={description ? descId : undefined}
      aria-busy={busy || undefined}
      data-status="pending"
      data-busy={busy || undefined}
      data-actions="card">
      <div className="ui-apc__pending">
        <div className="ui-apc__card">
          <div className="ui-apc__head">
            <span className="ui-apc__icon" aria-hidden="true">
              {icon ?? <Shield />}
            </span>
            <div className="ui-apc__titles">
              <h3 className="ui-apc__title" dir="auto" title={title} id={titleId}>
                {title}
              </h3>
              {description && (
                <p className="ui-apc__desc" dir="auto" id={descId}>
                  {description}
                </p>
              )}
            </div>
            {risk && (
              <span className="ui-apc__risk" data-risk={risk}>
                <span className="ui-apc__risk-dot" aria-hidden="true" />
                {RISK_LABEL[risk]}
                <span className="ui-apc__risk-word"> risk</span>
              </span>
            )}
          </div>
          {((details && details.length > 0) || children) && (
            <div className="ui-apc__preview">
              {children && <div className="ui-apc__custom">{children}</div>}
              {details && details.length > 0 && (
                <dl className="ui-apc__details">
                  {details.map((d, i) => (
                    <div className="ui-apc__detail" key={`${d.label}-${i}`}>
                      <dt dir="auto" title={d.label}>
                        {d.label}
                      </dt>
                      <dd dir="auto">{d.value}</dd>
                    </div>
                  ))}
                </dl>
              )}
            </div>
          )}
          <div className="ui-apc__foot">
            {note && <span className="ui-apc__expires">{note}</span>}
            {readOnly ? (
              <div className="ui-apc__actions" aria-label="Choices (read-only)">
                {choices.map((c) => (
                  <span key={c.id} className="ui-apc__tag" data-readonly="" style={{ opacity: 0.8 }}>
                    {c.label}
                    {c.primary ? " (default)" : ""}
                  </span>
                ))}
              </div>
            ) : (
              <div className="ui-apc__actions" role="group" aria-label="Choices">
                {choices.map((c) => (
                  <button
                    key={c.id}
                    type="button"
                    className={c.primary ? "ui-apc__btn ui-apc__btn--primary ui-apc__approve" : "ui-apc__btn ui-apc__btn--quiet"}
                    aria-busy={busyChoiceId === c.id || undefined}
                    disabled={busy}
                    onClick={() => onChoose(c.id)}>
                    {c.label}
                    {busyChoiceId === c.id && (
                      <svg className="ui-apc__spinner" viewBox="0 0 16 16" aria-hidden="true">
                        <circle cx="8" cy="8" r="6" />
                      </svg>
                    )}
                  </button>
                ))}
              </div>
            )}
          </div>
        </div>
      </div>
      {footer}
    </div>
  );
}

export default ApprovalCard;
