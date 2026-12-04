/* Adapted from Affect UI (components/agent-inbox-clean), MIT. See /catalog/AFFECTUI-LICENSE.txt. */
/* Copied from github.com/cavaldos/confluenceUI @ f039dd2, src/catalog/code/components/agent-inbox/index.tsx.
 * Wolong patch (7 hunks, each marked "Wolong:"): the action button labels are a prop (`actionLabels`, null hides
 * a button), a task can override them (`AgentTask.actionLabels`) and its status word (`AgentTask.statusWord`),
 * and Open is offered for every status. Everything else is the upstream file. See ../NOTICE.md. */
"use client";

import {
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent,
} from "react";

/*
 * Agent Inbox (clean style) — a small board of background tasks. Waiting and failed tasks
 * sit in "Needs you", running tasks in "Running", finished ones in "Done". Cards expand in
 * place to a short history and the action that is available right now. Status moves are
 * delayed briefly so the new state is read in place first, then the card glides to its new
 * column (FLIP). The stylesheet is hoisted by React from the <style> tag in the root.
 */

export type AgentTaskStatus = "running" | "waiting" | "done" | "failed";

export type AgentStep = {
  label: string;
  time?: string;
};

export type AgentTask = {
  id?: string;
  title?: string;
  description?: string;
  agent?: string;
  status?: AgentTaskStatus;
  /** Timestamp (ms), date or date string — used for the running/waiting clock. */
  startedAt?: number | string | Date;
  /** Finished tasks: a fixed duration in ms. */
  elapsed?: number;
  tools?: number;
  sources?: number;
  /** Oldest first; the card shows the last four. */
  steps?: AgentStep[];
  /** Wolong: the status in the product's own words, in place of Running / Waiting for you / Done / Failed. */
  statusWord?: string;
  /** Wolong: per-task button wording over the board's `actionLabels`; null hides that button for this task. */
  actionLabels?: { approve?: string | null; reject?: string | null; retry?: string | null; open?: string | null };
};

export type AgentInboxView = "board" | "list";

export type AgentInboxProps = {
  tasks?: AgentTask[];
  onApprove?: (task: AgentTask) => void;
  onReject?: (task: AgentTask) => void;
  onRetry?: (task: AgentTask) => void;
  onOpen?: (task: AgentTask) => void;
  /** Wolong: button wording; null hides that button. Defaults to the upstream labels. */
  actionLabels?: { approve?: string | null; reject?: string | null; retry?: string | null; open?: string | null };
  title?: string;
  /** Controlled layout. */
  view?: AgentInboxView;
  /** Starting layout when uncontrolled. */
  defaultView?: AgentInboxView;
  onViewChange?: (view: AgentInboxView) => void;
  /** Lane ids to show; by default all three. */
  lanes?: string[];
  /** Task id to emphasize — every other card fades. */
  highlight?: string;
  className?: string;
};

type LaneId = "needs" | "running" | "done";

const LANES: { id: LaneId; label: string }[] = [
  { id: "needs", label: "Needs you" },
  { id: "running", label: "Running" },
  { id: "done", label: "Done" },
];

const laneOf = (status: AgentTaskStatus): LaneId =>
  status === "waiting" || status === "failed"
    ? "needs"
    : status === "running"
      ? "running"
      : "done";

const STATUS_WORD: Record<AgentTaskStatus, string> = {
  waiting: "Waiting for you",
  running: "Running",
  done: "Done",
  failed: "Failed",
};

const isLive = (status: AgentTaskStatus) => status === "running" || status === "waiting";

const normalizeStatus = (value: unknown): AgentTaskStatus =>
  value === "waiting" || value === "done" || value === "failed" ? value : "running";

const toTime = (value: unknown): number =>
  value instanceof Date
    ? value.getTime()
    : typeof value === "number"
      ? value
      : typeof value === "string"
        ? Date.parse(value)
        : NaN;

const nonNegative = (value: unknown): number | undefined =>
  typeof value === "number" && Number.isFinite(value) && value >= 0 ? value : undefined;

const pad = (value: number) => String(value).padStart(2, "0");

function formatDuration(value: number) {
  if (!Number.isFinite(value)) return "—";
  const seconds = Math.max(0, Math.floor(value / 1000));
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m ${pad(seconds % 60)}s`;
  const hours = Math.floor(minutes / 60);
  return hours < 24 ? `${hours}h ${pad(minutes % 60)}m` : `${Math.floor(hours / 24)}d ${hours % 24}h`;
}

const compact = new Intl.NumberFormat("en", { notation: "compact", maximumFractionDigits: 1 });
const plain = new Intl.NumberFormat("en");
const countText = (value: number) => (value > 999 ? "999+" : String(value));

/* One shared one-second ticker for every live card clock in every board. */
const sharedClock = { subs: new Set<() => void>(), id: 0 };

function useClock(active: boolean) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return;
    const tick = () => setNow(Date.now());
    tick();
    sharedClock.subs.add(tick);
    sharedClock.id ||= window.setInterval(() => sharedClock.subs.forEach((notify) => notify()), 1000);
    return () => {
      sharedClock.subs.delete(tick);
      if (sharedClock.subs.size === 0) {
        window.clearInterval(sharedClock.id);
        sharedClock.id = 0;
      }
    };
  }, [active]);
  return now;
}

function Elapsed({ since, fixed }: { since?: number; fixed: number }) {
  const now = useClock(since !== undefined);
  return <>{formatDuration(since === undefined ? fixed : now - since)}</>;
}

const reducedMotion = () =>
  typeof window !== "undefined" && window.matchMedia("(prefers-reduced-motion: reduce)").matches;

const EASE = "cubic-bezier(0.32, 0.72, 0.24, 1)";

const ICON = {
  fill: "none",
  stroke: "currentColor",
  strokeWidth: 1.4,
  strokeLinecap: "round",
  strokeLinejoin: "round",
} as const;

function Spark() {
  return (
    <svg width="14" height="14" viewBox="0 0 14 14" aria-hidden="true">
      <path d="M7 1.2c.4 2.9 1.9 4.4 4.8 4.8-2.9.4-4.4 1.9-4.8 4.8C6.6 7.9 5.1 6.4 2.2 6 5.1 5.6 6.6 4.1 7 1.2Z" fill="currentColor" />
      <circle cx="11.6" cy="11.4" r="1.1" fill="currentColor" opacity="0.55" />
    </svg>
  );
}

function StateIcon({ status }: { status: AgentTaskStatus }) {
  return (
    <span className="ui-aic__state-icon" data-status={status} aria-hidden="true">
      {status === "running" && (
        <svg width="12" height="12" viewBox="0 0 12 12">
          <circle cx="6" cy="6" r="4.6" fill="none" stroke="currentColor" strokeOpacity="0.25" strokeWidth="1.6" />
          <path d="M6 1.4a4.6 4.6 0 0 1 4.6 4.6" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
        </svg>
      )}
      {status === "waiting" && (
        <svg width="12" height="12" viewBox="0 0 12 12">
          <path d="M6 1.6 11 10.2H1L6 1.6Z" fill="currentColor" />
        </svg>
      )}
      {status === "done" && (
        <svg width="12" height="12" viewBox="0 0 12 12">
          <circle cx="6" cy="6" r="3.4" fill="currentColor" />
        </svg>
      )}
      {status === "failed" && (
        <svg width="12" height="12" viewBox="0 0 12 12">
          <circle cx="6" cy="6" r="4.8" fill="currentColor" />
          <path d="M6 3.6v2.8M6 8.3v.1" stroke="#fff" strokeWidth="1.5" strokeLinecap="round" />
        </svg>
      )}
    </span>
  );
}

function ToolIcon() {
  return (
    <svg width="12" height="12" viewBox="0 0 12 12" aria-hidden="true">
      <path d="M7.6 1.6a2.6 2.6 0 0 0-2.4 3.5L1.7 8.6a1.1 1.1 0 0 0 1.6 1.6l3.5-3.5a2.6 2.6 0 0 0 3.5-2.4l-1.5 1.1-1.5-.4-.4-1.5 1.1-1.5c-.1 0-.3-.4-.4-.4Z" {...ICON} strokeWidth={1.2} />
    </svg>
  );
}

function SourcesIcon() {
  return (
    <svg width="12" height="12" viewBox="0 0 12 12" aria-hidden="true">
      <circle cx="5.2" cy="5.2" r="3.3" {...ICON} strokeWidth={1.2} />
      <path d="m7.7 7.7 2.6 2.6" {...ICON} strokeWidth={1.2} />
    </svg>
  );
}

function BoardIcon() {
  return (
    <svg width="13" height="13" viewBox="0 0 14 14" aria-hidden="true">
      <rect x="1.8" y="2.2" width="3.2" height="9.6" rx="1" {...ICON} strokeWidth={1.2} />
      <rect x="8.9" y="2.2" width="3.2" height="6.4" rx="1" {...ICON} strokeWidth={1.2} />
    </svg>
  );
}

function ListIcon() {
  return (
    <svg width="13" height="13" viewBox="0 0 14 14" aria-hidden="true">
      <path d="M2.2 3.6h9.6M2.2 7h9.6M2.2 10.4h9.6" {...ICON} strokeWidth={1.2} />
    </svg>
  );
}

export function AgentInbox({
  tasks,
  onApprove,
  onReject,
  onRetry,
  onOpen,
  actionLabels,
  title = "Agent inbox",
  view,
  defaultView = "board",
  onViewChange,
  lanes: shownLanes,
  highlight,
  className,
}: AgentInboxProps) {
  const uid = useId();
  // Wolong: caller-supplied button wording over the upstream defaults.
  const boardLabels = { approve: "Approve", reject: "Reject", retry: "Retry", open: "Open", ...actionLabels };
  const root = useRef<HTMLDivElement>(null);
  const [ownView, setOwnView] = useState<AgentInboxView>(defaultView);
  const activeView = view ?? ownView;
  const [open, setOpen] = useState<string | null>(null);
  const [overrides, setOverrides] = useState<Record<string, Partial<AgentTask>>>({});

  // Duplicate ids get distinct keys; local updates are layered over the incoming task.
  const seen = new Map<string, number>();
  const normalized = (Array.isArray(tasks) ? tasks : [])
    .filter((task): task is AgentTask => Boolean(task) && typeof task === "object")
    .map((task) => {
      const id = String(task.id ?? "");
      const index = seen.get(id) ?? 0;
      seen.set(id, index + 1);
      const key = index ? `${id}#${index}` : id;
      const merged = overrides[key] ? { ...task, ...overrides[key] } : task;
      const steps = (Array.isArray(merged.steps) ? merged.steps : [])
        .filter((step): step is AgentStep => Boolean(step) && typeof step === "object" && String(step.label ?? "").trim() !== "")
        .map((step) => ({ label: String(step.label), time: step.time ? String(step.time) : undefined }));
      return {
        ...merged,
        key,
        src: task,
        status: normalizeStatus(merged.status),
        title: String(merged.title ?? "").trim() || "Untitled task",
        steps,
      };
    });
  type Task = (typeof normalized)[number];

  const fallbackStart = useRef<Record<string, number>>({});
  for (const task of normalized) fallbackStart.current[task.key] ??= Date.now();

  const startedAt = (task: Task): number | undefined => {
    if (!isLive(task.status)) return;
    const time = toTime(task.startedAt);
    return Number.isFinite(time) ? time : fallbackStart.current[task.key] - (nonNegative(task.elapsed) ?? 0);
  };

  // Show the new status in place before the card travels to its new column.
  const [placed, setPlaced] = useState<Record<string, LaneId>>(() =>
    Object.fromEntries(normalized.map((task) => [task.key, laneOf(task.status)])),
  );
  const signature = normalized.map((task) => `${task.key}:${laneOf(task.status)}`).join("|");

  useEffect(() => {
    if (!normalized.some((task) => placed[task.key] !== laneOf(task.status))) return;
    const id = window.setTimeout(
      () => setPlaced(Object.fromEntries(normalized.map((task) => [task.key, laneOf(task.status)]))),
      reducedMotion() ? 0 : 900,
    );
    return () => window.clearTimeout(id);
  }, [signature]); // eslint-disable-line react-hooks/exhaustive-deps

  const laneFor = (task: Task) => placed[task.key] ?? laneOf(task.status);

  const cards = useRef(new Map<string, HTMLLIElement>());
  const before = useRef(new Map<string, DOMRect>());
  const flipSignature = JSON.stringify(placed) + activeView;
  const lastSignature = useRef(flipSignature);

  /* eslint-disable react-hooks/refs -- FLIP reads the previous layout during render, before React mutates the DOM */
  if (root.current && lastSignature.current !== flipSignature) {
    before.current = new Map([...cards.current].map(([key, el]) => [key, el.getBoundingClientRect()]));
  }
  /* eslint-enable react-hooks/refs */
  useLayoutEffect(() => {
    if (lastSignature.current === flipSignature) return;
    lastSignature.current = flipSignature;
    if (reducedMotion()) return;
    for (const [key, el] of cards.current) {
      const previous = before.current.get(key);
      if (!previous) {
        el.animate(
          [{ opacity: 0, transform: "translateY(6px)" }, { opacity: 1, transform: "none" }],
          { duration: 380, easing: EASE },
        );
        continue;
      }
      const next = el.getBoundingClientRect();
      const dx = previous.left - next.left;
      const dy = previous.top - next.top;
      if (Math.abs(dx) < 1 && Math.abs(dy) < 1) continue;
      el.animate(
        [
          { transform: `translate(${dx}px, ${dy}px)`, zIndex: 2 },
          { transform: "none", zIndex: 2 },
        ],
        { duration: 560, easing: EASE },
      );
    }
  }, [flipSignature]);

  const apply = (task: Task, status: AgentTaskStatus, step: string, callback?: (task: AgentTask) => void) => {
    if (callback) return callback(task.src);
    setOverrides((current) => ({
      ...current,
      [task.key]: {
        status,
        startedAt: Date.now(),
        steps: [...(task.steps ?? []), { label: step, time: "now" }],
      },
    }));
  };

  const toggle = (key: string) => setOpen((current) => (current === key ? null : key));

  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key === "Escape" && open) {
      event.stopPropagation();
      cards.current.get(open)?.querySelector<HTMLElement>(".ui-aic__card-main")?.focus({ preventScroll: true });
      setOpen(null);
    }
  };

  const pickView = (next: AgentInboxView) => {
    setOwnView(next);
    onViewChange?.(next);
  };

  const renderCard = (task: Task) => {
    const expanded = open === task.key;
    const steps = (task.steps ?? []).slice(-4);
    const elapsed = nonNegative(task.elapsed);
    const showTime = task.status !== "failed" && (task.status !== "done" || elapsed !== undefined);
    const sources = nonNegative(task.sources);
    const tools = nonNegative(task.tools);
    const description = typeof task.description === "string" ? task.description.trim() : "";
    const agent = String(task.agent ?? "").trim();
    const foldId = `${uid}-${encodeURIComponent(task.key)}`;
    // Wolong: a task may narrow the board's button wording.
    const labels = { ...boardLabels, ...task.actionLabels };
    const upstreamWord =
      task.status === "done"
        ? showTime
          ? "Done in"
          : STATUS_WORD.done
        : task.status === "failed"
          ? STATUS_WORD.failed
          : `${STATUS_WORD[task.status]} ·`;
    // Wolong: a task may name its own status; the clock, when shown, still follows it.
    const stateWord = task.statusWord ? (showTime ? `${task.statusWord} ·` : task.statusWord) : upstreamWord;

    return (
      <li
        key={task.key}
        data-id={task.id}
        className="ui-aic__card"
        data-faded={highlight && task.id !== highlight ? "" : undefined}
        data-status={task.status}
        data-open={expanded ? "" : undefined}
        ref={(node) => {
          if (node) cards.current.set(task.key, node);
          else cards.current.delete(task.key);
        }}
      >
        <button
          type="button"
          className="ui-aic__card-main"
          aria-expanded={expanded}
          aria-controls={foldId}
          onClick={() => toggle(task.key)}
        >
          <span className="ui-aic__title-row">
            <span className="ui-aic__spark"><Spark /></span>
            <span className="ui-aic__title" dir="auto" title={task.title}>{task.title}</span>
          </span>
          {description && <span className="ui-aic__desc" dir="auto">{description}</span>}
          <span className="ui-aic__foot">
            <span className="ui-aic__state" data-status={task.status} data-bare={showTime ? undefined : ""}>
              <StateIcon status={task.status} />
              <span className="ui-aic__state-word">{stateWord}</span>
              {showTime && (
                <span className="ui-aic__time">
                  <Elapsed since={startedAt(task)} fixed={elapsed ?? 0} />
                </span>
              )}
            </span>
            <span className="ui-aic__meta">
              {sources !== undefined && (
                <span title={`Sources read: ${plain.format(sources)}`}>
                  <SourcesIcon />{compact.format(sources)}
                </span>
              )}
              {tools !== undefined && (
                <span title={`Tool calls: ${plain.format(tools)}`}>
                  <ToolIcon />{compact.format(tools)}
                </span>
              )}
            </span>
          </span>
        </button>
        <div id={foldId} className="ui-aic__fold" data-open={expanded ? "" : undefined} inert={!expanded}>
          <div className="ui-aic__clip">
            <div className="ui-aic__more">
              {agent && <div className="ui-aic__agent" dir="auto">{agent}</div>}
              {steps.length > 0 && (
                <ol className="ui-aic__steps">
                  {steps.map((step, index) => (
                    <li key={index} data-last={index === steps.length - 1 ? "" : undefined}>
                      <span dir="auto">{step.label}</span>
                      {step.time && <time dir="auto">{step.time}</time>}
                    </li>
                  ))}
                </ol>
              )}
              <div className="ui-aic__actions">
                {/* Wolong: labels come from `actionLabels`; Open is offered for every status. */}
                {task.status === "waiting" && labels.reject && (
                  <button type="button" className="ui-aic__btn" onClick={() => apply(task, "failed", "You rejected the request", onReject)}>{labels.reject}</button>
                )}
                {task.status === "waiting" && labels.approve && (
                  <button type="button" className="ui-aic__btn ui-aic__btn--primary" onClick={() => apply(task, "running", "You approved – continuing", onApprove)}>{labels.approve}</button>
                )}
                {task.status === "failed" && labels.retry && (
                  <button type="button" className="ui-aic__btn ui-aic__btn--primary" onClick={() => apply(task, "running", "Retrying", onRetry)}>{labels.retry}</button>
                )}
                {onOpen && labels.open && (
                  <button type="button" className="ui-aic__btn" onClick={() => onOpen(task)}>{labels.open}</button>
                )}
              </div>
            </div>
          </div>
        </div>
      </li>
    );
  };

  const counts = Object.fromEntries(
    LANES.map((lane) => [lane.id, normalized.filter((task) => laneFor(task) === lane.id).length]),
  ) as Record<LaneId, number>;
  const needsCount = normalized.filter((task) => task.status === "waiting" || task.status === "failed").length;
  const runningCount = normalized.filter((task) => task.status === "running").length;
  const announcement = `${needsCount} ${needsCount === 1 ? "needs" : "need"} you, ${runningCount} running`;
  const visibleLanes = LANES.filter((lane) => !shownLanes || shownLanes.includes(lane.id));

  return (
    <div
      ref={root}
      className={["ui-aic", className].filter(Boolean).join(" ")}
      data-view={activeView}
      onKeyDown={onKeyDown}
    >
      <style href="ui-agent-inbox-clean" precedence="default">{css}</style>

      <div className="ui-aic__bar">
        <span className="ui-aic__heading">
          <span className="ui-aic__crumb">Agents</span>
          <span className="ui-aic__slash" aria-hidden="true">/</span>
          <span className="ui-aic__heading-title" title={title}>{title}</span>
        </span>
        {(view === undefined || onViewChange) && (
          <div className="ui-aic__views" role="radiogroup" aria-label="Layout">
            {(["board", "list"] as const).map((mode) => (
              <button
                key={mode}
                type="button"
                role="radio"
                aria-checked={activeView === mode}
                className="ui-aic__view"
                onClick={() => pickView(mode)}
              >
                {mode === "board" ? <BoardIcon /> : <ListIcon />}
                {mode === "board" ? "Board" : "List"}
              </button>
            ))}
          </div>
        )}
      </div>

      <div className="ui-aic__lanes">
        {/* eslint-disable-next-line react-hooks/refs -- card refs are registered from ref callbacks for the FLIP animation */}
        {visibleLanes.map((lane) => (
          <section key={lane.id} className="ui-aic__lane" aria-label={lane.label}>
            <header className="ui-aic__lane-head">
              <span className="ui-aic__lane-spark" aria-hidden="true"><Spark /></span>
              <span className="ui-aic__lane-name">{lane.label}</span>
              <span className="ui-aic__count" title={counts[lane.id] > 999 ? plain.format(counts[lane.id]) : undefined}>
                {countText(counts[lane.id])}
              </span>
            </header>
            <ul className="ui-aic__cards">
              {normalized.filter((task) => laneFor(task) === lane.id).map(renderCard)}
              {counts[lane.id] === 0 && <li className="ui-aic__empty">Nothing here</li>}
            </ul>
          </section>
        ))}
      </div>

      <span className="ui-aic__sr" aria-live="polite">{announcement}</span>
    </div>
  );
}

export default AgentInbox;

/* The original stylesheet, inlined so the component stays a single file. */
const css = `.ui-aic{--ui-aic-lane: var(--aui-subtle, #f4f4f5);--ui-aic-card: var(--aui-surface, #ffffff);--ui-aic-line: var(--aui-border, #e9e9ec);--ui-aic-ink: var(--aui-ink, #1c1c1f);--ui-aic-text: var(--aui-muted, #55555c);--ui-aic-muted: var(--aui-muted, #8e8e96);--ui-aic-faint: #b4b4bb;--ui-aic-blue: var(--aui-blue, #4fb0fe);--ui-aic-amber: var(--aui-amber, #e8b000);--ui-aic-green: var(--aui-success, #1e8a4f);--ui-aic-red: var(--aui-red, #f04438);--ui-aic-focus: var(--aui-focus, rgba(0, 96, 226, 0.7));--ui-aic-ease: cubic-bezier(0.32, 0.72, 0.24, 1);box-sizing: border-box;width: 100%;min-width: 0;container-type: inline-size;font-family: var(--aui-font, "Inter", ui-sans-serif, system-ui, -apple-system, "Segoe UI", Roboto, sans-serif);font-size: 13px;line-height: 20px;color: var(--ui-aic-text);text-align: left;-webkit-font-smoothing: antialiased}.ui-aic *, .ui-aic *::before, .ui-aic *::after{box-sizing: border-box}:where(.ui-aic) button{margin: 0;padding: 0;border: 0;background: none;font: inherit;color: inherit;text-align: inherit;cursor: pointer;-webkit-tap-highlight-color: transparent}.ui-aic button:focus-visible{outline: 2px solid var(--ui-aic-focus);outline-offset: 2px}.ui-aic ul, .ui-aic ol{margin: 0;padding: 0;list-style: none}.ui-aic svg{display: block;flex: none}.ui-aic__sr{position: absolute;width: 1px;height: 1px;overflow: hidden;clip-path: inset(50%);white-space: nowrap}.ui-aic__bar{display: flex;align-items: center;justify-content: space-between;gap: 12px;margin-bottom: 12px;padding: 0 2px}.ui-aic__heading{display: flex;align-items: center;gap: 10px;min-width: 0;font-size: 14px;font-weight: 500;color: var(--ui-aic-ink);white-space: nowrap}.ui-aic__crumb{flex: none;color: var(--ui-aic-muted);font-weight: 400}.ui-aic__slash{flex: none;color: var(--aui-placeholder, var(--ui-aic-faint))}.ui-aic__heading-title{min-width: 0;overflow: hidden;text-overflow: ellipsis}.ui-aic__views{display: flex;flex: none;gap: 2px;padding: 3px;border-radius: calc(var(--aui-radius, 7px) + 3px);background: var(--ui-aic-lane)}.ui-aic__view{display: inline-flex;align-items: center;gap: 6px;height: 26px;padding: 0 10px;border-radius: var(--aui-radius, 7px);font-size: 12.5px;font-weight: 500;color: var(--ui-aic-muted);transition: background-color 180ms ease, color 180ms ease, box-shadow 180ms ease}.ui-aic__view:hover{color: var(--ui-aic-ink)}.ui-aic__view[aria-checked="true"]{background: var(--ui-aic-card);color: var(--ui-aic-ink);box-shadow: 0 1px 2px color-mix(in srgb, var(--aui-purple, #a651f0) 8%, transparent), 0 0 0 1px color-mix(in srgb, var(--aui-purple, #a651f0) 4%, transparent)}.ui-aic__lanes{display: grid;grid-template-columns: repeat(3, minmax(0, 1fr));gap: 8px;align-items: start}.ui-aic__lane{min-width: 0;padding: 4px 4px 4px;border-radius: calc(var(--aui-radius-lg, 10px) + 4px);background: var(--ui-aic-lane)}.ui-aic__lane-head{display: grid;grid-template-columns: 20px 1fr minmax(20px, auto);align-items: center;height: 34px;padding: 0 8px 0 10px}.ui-aic__lane-spark{color: var(--ui-aic-blue);opacity: 0.7}.ui-aic__lane-name{overflow: hidden;font-size: 11px;font-weight: 500;letter-spacing: 0.08em;text-align: center;text-transform: uppercase;color: var(--ui-aic-muted);white-space: nowrap;text-overflow: ellipsis}.ui-aic__count{display: grid;place-items: center;min-width: 20px;height: 18px;padding: 0 5px;border-radius: calc(var(--aui-radius-sm, 5px) + 1px);background: color-mix(in srgb, var(--aui-purple, #a651f0) 6%, transparent);font-size: 11px;font-weight: 500;color: var(--ui-aic-text);font-variant-numeric: tabular-nums}.ui-aic__cards{display: grid;gap: 6px}.ui-aic__empty{padding: 18px 0 20px;font-size: 12.5px;text-align: center;color: var(--aui-placeholder, var(--ui-aic-faint))}.ui-aic__card[data-faded]{opacity: 0.4}.ui-aic__card{position: relative;border-radius: var(--aui-radius-lg, 10px);background: var(--ui-aic-card);box-shadow: var(--aui-shadow-card, 0 0 0 1px var(--ui-aic-line), 0 1px 2px color-mix(in srgb, var(--aui-purple, #a651f0) 4%, transparent));transition: box-shadow 200ms ease, opacity 240ms ease}.ui-aic__card:hover, .ui-aic__card[data-open]{box-shadow: 0 0 0 1px #dcdce1, 0 4px 14px -6px color-mix(in srgb, var(--aui-purple, #a651f0) 12%, transparent)}.ui-aic__card-main{display: grid;gap: 6px;width: 100%;padding: 12px 14px 12px 12px;border-radius: var(--aui-radius-lg, 10px);container: aic-card / inline-size}.ui-aic__title-row{display: flex;align-items: flex-start;gap: 10px;min-width: 0}.ui-aic__spark{display: grid;flex: none;place-items: center;width: 16px;height: 20px;color: var(--ui-aic-blue);transition: color 300ms ease}.ui-aic__card[data-status="waiting"] .ui-aic__spark{color: var(--ui-aic-amber)}.ui-aic__card[data-status="failed"] .ui-aic__spark{color: var(--ui-aic-red)}.ui-aic__card[data-status="done"] .ui-aic__spark{color: var(--ui-aic-green)}.ui-aic__title{min-width: 0;overflow: hidden;font-size: 14px;font-weight: 500;line-height: 20px;color: var(--ui-aic-ink);text-align: start;white-space: nowrap;text-overflow: ellipsis;overflow-wrap: anywhere}.ui-aic__desc{display: -webkit-box;padding-left: 26px;overflow: hidden;font-size: 13px;line-height: 19px;color: var(--ui-aic-text);text-align: start;overflow-wrap: anywhere;-webkit-line-clamp: 2;-webkit-box-orient: vertical}.ui-aic__card[data-open] .ui-aic__title{white-space: normal}.ui-aic__card[data-open] .ui-aic__desc{-webkit-line-clamp: unset}.ui-aic__foot{display: flex;align-items: center;justify-content: space-between;gap: 10px;min-width: 0;margin-top: 4px;padding-left: 26px}.ui-aic__state{display: inline-flex;align-items: center;gap: 8px;min-width: 0;font-size: 12.5px;color: var(--ui-aic-text);white-space: nowrap;font-variant-numeric: tabular-nums}.ui-aic__state-word{min-width: 2.6em;overflow: hidden;text-overflow: ellipsis;white-space: pre;margin-right: calc(0.28em - 8px)}.ui-aic__time{flex: none}.ui-aic__state-icon{display: grid;flex: none;place-items: center;width: 12px;height: 12px;color: var(--ui-aic-blue);animation: ui-aic-pop 360ms var(--ui-aic-ease) both}.ui-aic__state-icon[data-status="running"] svg{animation: ui-aic-spin 900ms linear infinite}.ui-aic__state-icon[data-status="waiting"]{color: var(--ui-aic-amber)}.ui-aic__state-icon[data-status="done"]{color: var(--ui-aic-green)}.ui-aic__state-icon[data-status="failed"]{color: var(--ui-aic-red)}.ui-aic__meta{display: inline-flex;flex: none;align-items: center;font-size: 12px;color: var(--ui-aic-muted);font-variant-numeric: tabular-nums}.ui-aic__meta > span{display: inline-flex;align-items: center;gap: 5px;padding: 0 9px}.ui-aic__meta > span + span{border-left: 1px solid var(--ui-aic-line)}.ui-aic__meta > span:last-child{padding-right: 0}.ui-aic__fold{display: grid;grid-template-rows: 0fr;opacity: 0;transition: grid-template-rows 460ms var(--ui-aic-ease), opacity 240ms ease}.ui-aic__fold[data-open]{grid-template-rows: 1fr;opacity: 1;transition: grid-template-rows 460ms var(--ui-aic-ease), opacity 320ms ease 100ms}.ui-aic__clip{min-height: 0;overflow: hidden}.ui-aic__more{margin: 0 14px 0 12px;padding: 10px 0 12px;border-top: 1px solid var(--ui-aic-line)}.ui-aic__agent{font-size: 12px;color: var(--ui-aic-muted)}.ui-aic__steps{position: relative;display: grid;gap: 5px;margin-top: 6px !important;padding-left: 12px !important}.ui-aic__steps li{position: relative;display: flex;justify-content: space-between;gap: 10px;font-size: 12.5px;line-height: 18px;color: var(--ui-aic-text)}.ui-aic__steps li::before{content: "";position: absolute;top: 7px;left: -12px;width: 4px;height: 4px;border-radius: 50%;background: var(--ui-aic-faint)}.ui-aic__steps li:not(:last-child)::after{content: "";position: absolute;top: 15px;bottom: -8px;left: -10.5px;width: 1px;background: var(--ui-aic-line)}.ui-aic__steps li[data-last]::before{background: var(--ui-aic-ink)}.ui-aic__steps li > span{min-width: 0;text-align: start;overflow-wrap: anywhere;white-space: pre-line}.ui-aic__steps time{flex: none;max-width: 45%;color: var(--ui-aic-muted);text-align: end}.ui-aic__actions{display: flex;justify-content: flex-end;gap: 6px;margin-top: 10px}.ui-aic__actions:empty{display: none}.ui-aic__btn{display: inline-flex;align-items: center;height: 28px;padding: 0 12px;border-radius: calc(var(--aui-radius, 7px) + 1px);box-shadow: inset 0 0 0 1px var(--ui-aic-line);background: var(--ui-aic-card);font-size: 12.5px;font-weight: 500;color: var(--ui-aic-ink);transition: background-color 160ms ease}.ui-aic__btn:hover{background: var(--ui-aic-lane)}.ui-aic__btn--primary{background: var(--aui-primary, var(--ui-aic-ink));box-shadow: none;color: var(--aui-on-primary, var(--ui-aic-card))}.ui-aic__btn--primary:hover{background: #33333a}.ui-aic[data-view="list"] .ui-aic__lanes{grid-template-columns: minmax(0, 1fr)}.ui-aic[data-view="list"] .ui-aic__lane-head{grid-template-columns: 20px auto 1fr;gap: 4px}.ui-aic[data-view="list"] .ui-aic__lane-name{text-align: left}.ui-aic[data-view="list"] .ui-aic__count{justify-self: start}.ui-aic__lanes{animation: ui-aic-in 320ms ease both}@keyframes ui-aic-spin{to{transform: rotate(360deg)}}@keyframes ui-aic-pop{from{opacity: 0;transform: scale(0.6)}}@keyframes ui-aic-in{from{opacity: 0.4}}@container (max-width: 620px){.ui-aic__views{display: none}.ui-aic .ui-aic__lanes{grid-template-columns: minmax(0, 1fr)}.ui-aic .ui-aic__lane-head{grid-template-columns: 20px auto 1fr;gap: 4px}.ui-aic .ui-aic__lane-name{text-align: left}.ui-aic .ui-aic__count{justify-self: start}}@container aic-card (max-width: 300px){.ui-aic__desc, .ui-aic__foot{padding-left: 0}.ui-aic__state:is([data-status="running"], [data-status="done"]):not([data-bare]) .ui-aic__state-word{display: none}.ui-aic__foot{flex-wrap: wrap;row-gap: 2px}.ui-aic__state[data-status="waiting"]{flex: 1 1 110px}}@container (max-width: 360px){.ui-aic__desc, .ui-aic__foot{padding-left: 0}.ui-aic__title{white-space: normal}.ui-aic__card:not([data-open]) .ui-aic__title{display: -webkit-box;-webkit-line-clamp: 3;-webkit-box-orient: vertical}}@media (pointer: coarse){.ui-aic__view{height: 32px}.ui-aic__btn{height: 36px;padding: 0 16px}}@media (prefers-reduced-motion: reduce){.ui-aic *, .ui-aic *::before, .ui-aic *::after{animation: none !important;transition: none !important}}:where(.dark, [data-theme="dark"]) .ui-aic{--ui-aic-lane: var(--aui-subtle, #161618);--ui-aic-card: var(--aui-surface, #1e1e21);--ui-aic-line: var(--aui-border, #2c2c31);--ui-aic-ink: var(--aui-ink, #ededed);--ui-aic-text: var(--aui-muted, #b6b6bd);--ui-aic-muted: var(--aui-muted, #85858d);--ui-aic-faint: #5c5c63;--ui-aic-blue: var(--aui-blue, #4fb0fe);--ui-aic-amber: var(--aui-amber, #e6c24d);--ui-aic-green: var(--aui-green, #5fc88a);--ui-aic-red: var(--aui-red, #ff6b5f);--ui-aic-focus: var(--aui-focus, rgba(77, 141, 255, 0.8))}:where(.dark, [data-theme="dark"]) .ui-aic__card:hover, :where(.dark, [data-theme="dark"]) .ui-aic__card[data-open]{box-shadow: 0 0 0 1px #3a3a40, 0 6px 18px -8px rgba(0, 0, 0, 0.6)}:where(.dark, [data-theme="dark"]) .ui-aic__count{background: rgba(255, 255, 255, 0.07)}:where(.dark, [data-theme="dark"]) .ui-aic__btn--primary:hover{background: #d6d6da}:where(.dark, [data-theme="dark"]) .ui-aic__state-icon[data-status="failed"] path{stroke: #1e1e21}`;
