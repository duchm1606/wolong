// Adapted from github.com/cavaldos/confluenceUI @ f039dd2 (components/agent-fleet; it is readable TypeScript upstream,
// unlike the bundle reconstructions). See NOTICE.md.
//
// Wolong changes: the Wolong ViewDoc has no cost, driver or model per agent, so the cost column and total only
// render when some node carries a `cost`; a node can override the status word (`label`: "Online", "Frozen") and name
// what its timer measures (`startedTitle`); the sub-agent popup with Approve/Reject/Retry (`onResolve`, `ask`,
// `error`, `steps`) is removed - resolving anything happens only through the daemon-gated decision cards - so a
// sub-agent card is a plain button that reports `onSelect`; ResizeObserver/matchMedia are guarded; a node carries the
// `taskId` it stands for. The brand logo icons that ship with the upstream demo are not included. All text is plain React text.


import { Fragment, useEffect, useId, useLayoutEffect, useRef, useState, type CSSProperties, type KeyboardEvent, type ReactNode } from "react";
import "./agent-fleet.css";

export type FleetStatus = "queued" | "running" | "waiting" | "done" | "failed" | "stopped";

export type FleetAgent = {
  id: string;
  name: string;
  /** Secondary line under the name. */
  model?: string;
  avatar?: ReactNode;
  tools?: ReactNode[];
  task: string;
  /** Drives the colour and icon. */
  status: FleetStatus;
  /** Wolong: the badge text when the wire state has a better word than the generic status label ("Online", "Frozen"). */
  label?: string;
  /** Wolong: the task a node stands for, handed back through `onSelect`. */
  taskId?: string;
  /** Hidden everywhere unless at least one node carries a cost; the Wolong ViewDoc has none, so it never invents one. */
  cost?: number;
  /** Unix ms. Together with `ended` (or a live clock while running/waiting) it renders the elapsed timer. */
  started?: number;
  /** What the timer measures, shown as its tooltip (e.g. "in this state for"). */
  startedTitle?: string;
  ended?: number;
  children?: FleetAgent[];
};

export type AgentFleetProps = {
  agents: FleetAgent[];
  open?: string | null;
  defaultOpen?: string | null;
  onOpenChange?: (id: string | null) => void;
  /** Called when a sub-agent card is activated (click, Enter or Space). */
  onSelect?: (agent: FleetAgent) => void;
  now?: number;
  formatCost?: (amount: number) => string;
  title?: string;
  highlight?: string;
  className?: string;
};

const statusLabel: Record<FleetStatus, string> = {
  queued: "Queued",
  running: "Running",
  waiting: "Needs you",
  done: "Done",
  failed: "Failed",
  stopped: "Stopped",
};

const number = new Intl.NumberFormat("en-US");

const costLabel = (amount: number): string => {
  if (amount < 0) return `-${costLabel(-amount)}`;
  if (amount > 0 && amount < 0.005) return "<$0.01";
  return `$${amount < 10 ? amount.toFixed(2) : Math.round(amount).toLocaleString("en-US")}`;
};

const duration = (ms: number) => {
  const seconds = Math.max(0, Math.round(ms / 1000));
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m ${String(seconds % 60).padStart(2, "0")}s`;
  const hours = Math.floor(minutes / 60);
  return hours < 24
    ? `${hours}h ${String(minutes % 60).padStart(2, "0")}m`
    : `${Math.floor(hours / 24)}d ${hours % 24}h`;
};

const initials = (name: string) =>
  name
    .split(/\s+/)
    .map((word) => Array.from(word.replace(/^[^\p{L}\p{N}]+/u, ""))[0])
    .filter(Boolean)
    .slice(0, 2)
    .join("")
    .toUpperCase();

const flatten = (agent: FleetAgent): FleetAgent[] => [agent, ...(agent.children ?? []).flatMap(flatten)];
const totalCost = (agent: FleetAgent): number => (agent.cost ?? 0) + (agent.children ?? []).reduce((sum, child) => sum + totalCost(child), 0);
const reducedMotion = () => typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia("(prefers-reduced-motion: reduce)").matches;
const isMuted = (status: FleetStatus) => status === "queued" || status === "stopped";

const offsets = (element: HTMLElement, stop: HTMLElement | null) => {
  let x = 0;
  let y = 0;
  let node: HTMLElement | null = element;
  for (; node && node !== stop; ) {
    x += node.offsetLeft;
    y += node.offsetTop;
    node = node.offsetParent as HTMLElement | null;
  }
  return { x, y, w: element.offsetWidth, h: element.offsetHeight };
};

const phrase = (agent: FleetAgent) => {
  const subs = flatten(agent).slice(1);
  if (!subs.length) return { text: "No sub-agents" };
  const count = (status: FleetStatus) => subs.filter((sub) => sub.status === status).length;
  if (count("waiting")) return { text: `${number.format(count("waiting"))} needs you`, kind: "waiting" };
  if (count("failed")) return { text: `${number.format(count("failed"))} failed`, kind: "failed" };
  if (count("running")) return { text: `${number.format(count("running"))}/${number.format(subs.length)} running`, kind: "running" };
  if (count("done") === subs.length) return { text: subs.length === 1 ? "Done" : `All ${number.format(subs.length)} done` };
  return { text: subs.length === 1 ? "1 sub-agent" : `${number.format(subs.length)} sub-agents` };
};

const depthOf = (agent: FleetAgent, id: string, at = 0): number => {
  if (agent.id === id) return at;
  for (const child of agent.children ?? []) {
    const found = depthOf(child, id, at + 1);
    if (found >= 0) return found;
  }
  return -1;
};

function Spark() {
  return (
    <svg width="14" height="14" viewBox="0 0 14 14" aria-hidden="true">
      <path d="M7 1.2c.4 2.9 1.9 4.4 4.8 4.8-2.9.4-4.4 1.9-4.8 4.8C6.6 7.9 5.1 6.4 2.2 6 5.1 5.6 6.6 4.1 7 1.2Z" fill="currentColor" />
      <circle cx="11.6" cy="11.4" r="1.1" fill="currentColor" opacity="0.55" />
    </svg>
  );
}

function StatusIcon({ status }: { status: FleetStatus }) {
  if (status === "running") {
    return (
      <svg className="ui-agfc__spin" width="12" height="12" viewBox="0 0 24 24" fill="none" aria-hidden="true">
        <circle cx="12" cy="12" r="8.5" stroke="currentColor" strokeOpacity="0.25" strokeWidth="2.5" />
        <path d="M12 3.5A8.5 8.5 0 0 1 20.5 12" stroke="currentColor" strokeLinecap="round" strokeWidth="2.5" />
      </svg>
    );
  }
  if (status === "done") {
    return (
      <svg width="12" height="12" viewBox="0 0 24 24" fill="none" aria-hidden="true">
        <path d="M5 14L8.5 17.5L19 6.5" stroke="currentColor" strokeLinecap="round" strokeLinejoin="round" strokeWidth="2.4" />
      </svg>
    );
  }
  if (status === "failed") {
    return (
      <svg width="12" height="12" viewBox="0 0 24 24" fill="none" aria-hidden="true">
        <path d="M13.9248 21H10.0752C5.44476 21 3.12955 21 2.27636 19.4939C1.42317 17.9879 2.60736 15.9914 4.97574 11.9985L6.90057 8.75333C9.17559 4.91778 10.3131 3 12 3C13.6869 3 14.8244 4.91777 17.0994 8.75332L19.0243 11.9985C21.3926 15.9914 22.5768 17.9879 21.7236 19.4939C20.8704 21 18.5552 21 13.9248 21Z" stroke="currentColor" strokeLinecap="round" strokeLinejoin="round" strokeWidth="2" />
        <path d="M12 9V13" stroke="currentColor" strokeLinecap="round" strokeLinejoin="round" strokeWidth="2.2" />
        <path d="M12 16.8V17" stroke="currentColor" strokeLinecap="round" strokeLinejoin="round" strokeWidth="2.6" />
      </svg>
    );
  }
  if (status === "waiting") {
    return (
      <svg width="12" height="12" viewBox="0 0 24 24" fill="none" aria-hidden="true">
        <path d="M22 12C22 17.5228 17.5228 22 12 22C6.47715 22 2 17.5228 2 12C2 6.47715 6.47715 2 12 2C17.5228 2 22 6.47715 22 12Z" stroke="currentColor" strokeWidth="2" />
        <path d="M12 7.5V12L14.5 14.5" stroke="currentColor" strokeLinecap="round" strokeLinejoin="round" strokeWidth="2" />
      </svg>
    );
  }
  if (status === "stopped") {
    return (
      <svg width="12" height="12" viewBox="0 0 24 24" fill="none" aria-hidden="true">
        <rect x="6" y="6" width="12" height="12" rx="2.5" stroke="currentColor" strokeWidth="2.2" />
      </svg>
    );
  }
  return (
    <svg width="12" height="12" viewBox="0 0 24 24" fill="none" aria-hidden="true">
      <circle cx="12" cy="12" r="3.5" fill="currentColor" />
    </svg>
  );
}

const EXIT = 220;
const SETTLE = 420;
const SEGMENT = 50;
const ease = "cubic-bezier(0.32, 0.72, 0.24, 1)";
const MAX_DELAY = 8;
const RISE_OFFSET = 90;

const clock = { subs: new Set<() => void>(), id: 0 };

function useTick(enabled: boolean) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!enabled) return;
    const tick = () => setNow(Date.now());
    tick();
    clock.subs.add(tick);
    clock.id ||= window.setInterval(() => clock.subs.forEach((sub) => sub()), 1000);
    return () => {
      clock.subs.delete(tick);
      if (!clock.subs.size) {
        window.clearInterval(clock.id);
        clock.id = 0;
      }
    };
  }, [enabled]);
  return now;
}

function Time({ since, until, now }: { since: number; until?: number; now?: number }) {
  const fallback = useTick(until === undefined && now === undefined);
  return <>{duration((until ?? now ?? fallback) - since)}</>;
}

export default function AgentFleet({
  agents,
  open,
  defaultOpen,
  onOpenChange,
  onSelect,
  now: nowProp,
  formatCost = costLabel,
  title = "Agents",
  highlight,
  className,
}: AgentFleetProps) {
  const uid = useId();
  const [localOpen, setLocalOpen] = useState<string | null>(() => (defaultOpen === undefined ? (agents[0]?.id ?? null) : defaultOpen));
  const highlighted = highlight ? agents.find((agent) => flatten(agent).some((node) => node.id === highlight)) : undefined;
  const findPath = (agent: FleetAgent): string[] | null =>
    agent.id === highlight ? [agent.id] : (agent.children ?? []).reduce<string[] | null>((path, child) => path ?? (findPath(child) ? [agent.id, ...(findPath(child) as string[])] : null), null);
  const fadedSet = new Set<string>(highlighted ? (findPath(highlighted) ?? []) : []);
  const faded = (id: string) => (highlighted && !fadedSet.has(id) ? "" : undefined);

  const activeId = highlighted ? highlighted.id : open === undefined ? localOpen : open;
  const toggle = (id: string) => {
    const next = activeId === id ? null : id;
    setLocalOpen(next);
    onOpenChange?.(next);
  };

  const [renderedId, setRenderedId] = useState(activeId);
  const [leaving, setLeaving] = useState(false);
  const rendered = agents.find((agent) => agent.id === renderedId) ?? null;
  const subs = rendered ? flatten(rendered).slice(1) : [];
  const settleTime = EXIT + Math.min(Math.max(0, subs.length - 1), MAX_DELAY) * SEGMENT;
  const timer = useRef(0);

  useEffect(() => {
    window.clearTimeout(timer.current);
    if (activeId === renderedId) {
      setLeaving(false);
      return;
    }
    if (!subs.length || reducedMotion()) {
      setRenderedId(activeId);
      setLeaving(false);
      return;
    }
    setLeaving(true);
    timer.current = window.setTimeout(() => {
      setRenderedId(activeId);
      setLeaving(false);
    }, settleTime + 40);
  }, [activeId, renderedId]);
  useEffect(() => () => window.clearTimeout(timer.current), []);

  const delays = useRef<{ key: string | null; map: Map<string, number>; settled: boolean }>({ key: null, map: new Map(), settled: false });
  if (delays.current.key !== renderedId) delays.current = { key: renderedId, map: new Map(), settled: false };
  let order = 0;
  for (const sub of subs) {
    if (!delays.current.map.has(sub.id)) delays.current.map.set(sub.id, delays.current.settled ? 0 : Math.min(order++, MAX_DELAY) * SEGMENT);
  }
  const enterDelay = (id: string) => delays.current.map.get(id) ?? 0;
  const exitDelays = new Map(subs.map((sub, index) => [sub.id, Math.min(subs.length - 1 - index, MAX_DELAY) * SEGMENT]));

  const [focused, setFocused] = useState<string | null>(null);

  const root = useRef<HTMLDivElement>(null);
  const body = useRef<HTMLDivElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const branch = useRef<HTMLDivElement>(null);
  const cards = useRef(new Map<string, HTMLElement>());
  const setCard = (id: string) => (element: HTMLElement | null) => {
    if (element) cards.current.set(id, element);
    else cards.current.delete(id);
  };

  const [wide, setWide] = useState(true);
  const depth = Math.max(1, ...agents.map((agent) => Math.max(0, ...flatten(agent).map((node) => depthOf(agent, node.id)))));

  type Link = { id: string; d: string; muted: boolean };
  type Dot = { id: string; at: [number, number]; muted: boolean };
  const [geometry, setGeometry] = useState<{ key: string | null; links: Link[]; dots: Dot[]; w: number; h: number }>({ key: null, links: [], dots: [], w: 0, h: 0 });
  const signature = useRef("");

  const measure = () => {
    const stage = body.current;
    const lane = list.current;
    if (!stage || !lane) return;
    const branchNode = branch.current;
    const openCard = renderedId ? cards.current.get(renderedId) : undefined;
    if (wide && branchNode && openCard) {
      const top = openCard.offsetTop + openCard.offsetHeight / 2 - branchNode.offsetHeight / 2;
      const margin = `${Math.round(Math.max(0, Math.min(top, lane.offsetHeight - branchNode.offsetHeight)))}px`;
      if (branchNode.style.marginTop !== margin) {
        const animate = branchNode.style.marginTop !== "" && !reducedMotion();
        branchNode.style.transition = animate ? `margin-top ${SETTLE}ms ${ease}` : "none";
        branchNode.style.marginTop = margin;
        if (animate) schedule(460);
      }
    }

    const links: Link[] = [];
    const dots: Dot[] = [];
    const walk = (agent: FleetAgent, parent: HTMLElement, connected: boolean) => {
      const children = agent.children ?? [];
      if (!children.length) return;
      const from = offsets(parent, stage);
      let active = false;
      for (const child of children) {
        const element = cards.current.get(child.id);
        if (!element) continue;
        const to = offsets(element, stage);
        if (!isMuted(child.status)) active = true;
        let d: string;
        if (connected) {
          const x1 = from.x + from.w;
          const y1 = from.y + from.h / 2;
          const x2 = to.x;
          const y2 = to.y + 21;
          const mid = Math.round(x1 + (x2 - x1) / 2);
          const delta = y2 - y1;
          const bend = Math.max(0, Math.min(8, Math.abs(delta) / 2, (x2 - x1) / 4));
          const sign = Math.sign(delta);
          d = Math.abs(delta) < 1
            ? `M${x1} ${y1}H${x2}`
            : `M${x1} ${y1}H${mid - bend}Q${mid} ${y1} ${mid} ${y1 + sign * bend}V${y2 - sign * bend}Q${mid} ${y2} ${mid + bend} ${y2}H${x2}`;
        } else {
          const x1 = from.x + 21;
          const y1 = from.y + from.h;
          const x2 = to.x;
          const y2 = to.y + 21;
          const bend = Math.max(0, Math.min(8, (x2 - x1) / 2, (y2 - y1) / 2));
          d = x2 - x1 < 2 ? `M${x1} ${y1}V${to.y}` : `M${x1} ${y1}V${y2 - bend}Q${x1} ${y2} ${x1 + bend} ${y2}H${x2}`;
        }
        links.push({ id: child.id, d, muted: isMuted(child.status) });
        walk(child, element, false);
      }
      dots.push({ id: agent.id, at: connected ? [from.x + from.w, from.y + from.h / 2] : [from.x + 21, from.y + from.h], muted: !active });
    };
    if (rendered && openCard) walk(rendered, openCard, wide);
    const next = { key: renderedId, links, dots, w: stage.offsetWidth, h: stage.offsetHeight };
    const serialized = JSON.stringify(next);
    if (serialized !== signature.current) {
      signature.current = serialized;
      setGeometry(next);
    }
  };

  const measureRef = useRef(measure);
  measureRef.current = measure;
  const until = useRef(0);
  const frame = useRef(0);
  const schedule = (ms: number) => {
    until.current = Math.max(until.current, performance.now() + ms);
    if (frame.current) return;
    const loop = () => {
      measureRef.current();
      frame.current = performance.now() < until.current ? requestAnimationFrame(loop) : 0;
    };
    frame.current = requestAnimationFrame(loop);
  };

  useEffect(() => () => {
    cancelAnimationFrame(frame.current);
    frame.current = 0;
  }, []);
  useLayoutEffect(() => {
    measure();
    delays.current.settled = true;
  });
  useLayoutEffect(() => {
    if (!wide) schedule(480);
  }, [renderedId, wide]);
  useLayoutEffect(() => {
    const stage = root.current;
    const target = body.current;
    if (!stage || !target) return;
    const check = () => {
      const styles = getComputedStyle(stage);
      const variable = (name: string, fallback: number) => parseFloat(styles.getPropertyValue(name)) || fallback;
      setWide(stage.offsetWidth >= variable("--ui-agfc-main-w", 288) + variable("--ui-agfc-gap", 56) + variable("--ui-agfc-card-w", 240) + variable("--ui-agfc-indent", 32) * (depth - 1));
      measureRef.current();
    };
    check();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(check);
    observer.observe(stage);
    observer.observe(target);
    return () => observer.disconnect();
  }, [depth]);

  const onArrows = (event: KeyboardEvent<HTMLButtonElement>, index: number) => {
    const next = event.key === "ArrowDown" ? index + 1 : event.key === "ArrowUp" ? index - 1 : event.key === "Home" ? 0 : event.key === "End" ? agents.length - 1 : -1;
    if (next < 0 || next >= agents.length || next === index) return;
    event.preventDefault();
    cards.current.get(agents[next].id)?.focus();
  };

  const Task = ({ agent }: { agent: FleetAgent }) => (
    <span className="ui-agfc__task" title={agent.task}>
      {agent.tools && agent.tools.length > 0 && (
        <span className="ui-agfc__tools" aria-hidden="true">
          {(agent.tools.length > 4 ? agent.tools.slice(0, 3) : agent.tools).map((tool, index) => (
            <span className="ui-agfc__tool" key={index}>{tool}</span>
          ))}
          {agent.tools.length > 4 && <span className="ui-agfc__tool ui-agfc__tool--more">+{agent.tools.length - 3}</span>}
        </span>
      )}
      <span className="ui-agfc__task-text" dir="auto">{agent.task}</span>
    </span>
  );

  const Top = ({ agent }: { agent: FleetAgent }) => (
    <span className="ui-agfc__top">
      <span className="ui-agfc__avatar" data-logo={agent.avatar ? "" : undefined}>{agent.avatar ?? initials(agent.name)}</span>
      <span className="ui-agfc__who">
        <span className="ui-agfc__name" dir="auto" title={agent.name}>{agent.name}</span>
        {agent.model && <span className="ui-agfc__model" title={agent.model}>{agent.model}</span>}
      </span>
      <span className="ui-agfc__status" data-status={agent.status}>
        <StatusIcon status={agent.status} />{agent.label ?? statusLabel[agent.status]}
      </span>
    </span>
  );

  const hasCost = agents.some((root) => flatten(root).some((node) => node.cost !== undefined));
  const Cost = ({ agent }: { agent: FleetAgent }) => (
    <span className="ui-agfc__cost" title={agent.children?.length && hasCost ? "With its sub-agents" : undefined}>
      {hasCost && (
        <span className="ui-agfc__amount" data-live={flatten(agent).some((node) => node.status === "running") ? "" : undefined}>{formatCost(totalCost(agent))}</span>
      )}
      {agent.started !== undefined && (
        <span className="ui-agfc__time" title={agent.startedTitle}>
          {hasCost ? " · " : ""}<Time since={agent.started} until={agent.ended} now={nowProp} />
        </span>
      )}
    </span>
  );

  const Main = ({ agent, index }: { agent: FleetAgent; index: number }) => {
    const summary = phrase(agent);
    const children = flatten(agent).slice(1);
    const tabIndex = agent.id === (agents.some((item) => item.id === focused) ? focused : activeId && agents.some((item) => item.id === activeId) ? activeId : agents[0]?.id) ? 0 : -1;
    return (
      <button
        type="button"
        className="ui-agfc__main"
        data-status={agent.status}
        data-faded={faded(agent.id)}
        data-open={agent.id === activeId ? "" : undefined}
        aria-expanded={agent.id === activeId}
        aria-controls={agent.id === renderedId ? `${uid}-tree` : undefined}
        ref={setCard(agent.id)}
        onClick={() => toggle(agent.id)}
        onKeyDown={(event) => onArrows(event, index)}
        onFocus={() => setFocused(agent.id)}
        tabIndex={tabIndex}>
        {Top({ agent })}
        {Task({ agent })}
        <span className="ui-agfc__foot">
          <span className="ui-agfc__say" data-kind={summary.kind}>
            {children.length > 0 && (
              <svg className="ui-agfc__ring" width="10" height="10" viewBox="0 0 12 12" aria-hidden="true">
                <circle cx="6" cy="6" r="5.25" className="ui-agfc__ring-edge" />
                <circle
                  cx="6" cy="6" r="1.75" pathLength={1} className="ui-agfc__ring-pie"
                  style={{ strokeDashoffset: 1 - children.filter((child) => child.status === "done" || child.status === "failed" || child.status === "stopped").length / children.length }} />
              </svg>
            )}
            <span className="ui-agfc__say-text">{summary.text}</span>
          </span>
          {Cost({ agent })}
        </span>
      </button>
    );
  };

  const Sub = ({ agent }: { agent: FleetAgent }) => {
    const clickable = !leaving && Boolean(onSelect);
    return (
      <div
        className="ui-agfc__sub"
        data-status={agent.status}
        data-faded={faded(agent.id)}
        data-leaving={leaving ? "" : undefined}
        style={{ animationDelay: `${leaving ? (exitDelays.get(agent.id) ?? 0) : enterDelay(agent.id) + RISE_OFFSET}ms` }}
        ref={setCard(agent.id)}
        role={clickable ? "button" : undefined}
        aria-label={clickable ? `Open ${agent.name}` : undefined}
        onClick={clickable ? () => onSelect?.(agent) : undefined}
        tabIndex={clickable ? 0 : undefined}
        onKeyDown={clickable ? (event) => {
          if (event.target === event.currentTarget && (event.key === "Enter" || event.key === " ")) {
            event.preventDefault();
            onSelect?.(agent);
          }
        } : undefined}
        data-clickable={clickable ? "" : undefined}>
        {Top({ agent })}
        {Task({ agent })}
        <div className="ui-agfc__meta">{Cost({ agent })}</div>
      </div>
    );
  };

  const TreeItem = ({ agent }: { agent: FleetAgent }) => (
    <div key={agent.id} className="ui-agfc__hang" role="treeitem" aria-expanded={agent.children?.length ? true : undefined} aria-label={`${agent.name}: ${agent.label ?? statusLabel[agent.status]}`}>
      {Sub({ agent })}
      {agent.children && agent.children.length > 0 && (
        <div className="ui-agfc__below" role="group">{agent.children.map((child) => TreeItem({ agent: child }))}</div>
      )}
    </div>
  );

  const Branch = ({ agent }: { agent: FleetAgent }) => (
    <div
      ref={branch}
      id={`${uid}-tree`}
      className="ui-agfc__branch"
      role="tree"
      aria-label={`Sub-agents of ${agent.name}`}
      data-leaving={leaving ? "" : undefined}
      style={{ "--ui-agfc-exit": `${settleTime}ms` } as CSSProperties}
      onAnimationEnd={(event) => {
        if (event.target === event.currentTarget && !leaving) (event.currentTarget as HTMLElement).dataset.settled = "";
      }}>
      <div className="ui-agfc__branch-in">
        {agent.children?.length ? agent.children.map((child) => TreeItem({ agent: child })) : <p className="ui-agfc__empty">No sub-agents yet</p>}
      </div>
    </div>
  );

  const all = agents.flatMap(flatten);
  const running = all.filter((agent) => agent.status === "running").length;
  const waiting = all.filter((agent) => agent.status === "waiting").length;
  const sum = agents.reduce((total, agent) => total + totalCost(agent), 0);
  const subCount = all.length - agents.length;

  return (
    <div ref={root} className={["ui-agfc", className].filter(Boolean).join(" ")} data-wide={wide ? "" : undefined} style={{ "--ui-agfc-depth": depth } as CSSProperties}>
      <header className="ui-agfc__bar">
        <span className="ui-agfc__spark"><Spark /></span>
        <span className="ui-agfc__title" dir="auto" title={title}>{title}</span>
        <span className="ui-agfc__sum" aria-live="polite">
          <span>
            {agents.length === 1 ? "1 agent" : `${number.format(agents.length)} agents`}
            {subCount > 0 && (subCount === 1 ? " / 1 sub-agent" : ` / ${number.format(subCount)} sub-agents`)}
          </span>
          {running > 0 && <span>{number.format(running)} running</span>}
          {waiting > 0 && <span>{number.format(waiting)} needs you</span>}
          {hasCost && <span className="ui-agfc__sum-cost"><span className="ui-agfc__amount" data-live={running > 0 ? "" : undefined}>{formatCost(sum)}</span></span>}
        </span>
      </header>
      <div ref={body} className="ui-agfc__body">
        <svg className="ui-agfc__links" width={geometry.w} height={geometry.h} aria-hidden="true">
          {geometry.key === renderedId && geometry.links.map((link) => (
            <path
              key={`${geometry.key}:${link.id}`}
              d={link.d}
              pathLength={1}
              className="ui-agfc__link"
              data-muted={link.muted ? "" : undefined}
              data-leaving={leaving ? "" : undefined}
              style={{ animationDelay: `${leaving ? (exitDelays.get(link.id) ?? 0) : enterDelay(link.id)}ms` }} />
          ))}
        </svg>
        <div ref={list} className="ui-agfc__list" data-picked={activeId ? "" : undefined}>
          {agents.length === 0 && <p className="ui-agfc__none">No agents at work</p>}
          {agents.map((agent, index) => (
            <Fragment key={agent.id}>
              {Main({ agent, index })}
              {!wide && agent.id === renderedId && Branch({ agent })}
            </Fragment>
          ))}
        </div>
        {wide && <div className="ui-agfc__side">{rendered && Branch({ agent: rendered })}</div>}
        <svg className="ui-agfc__links ui-agfc__dots" width={geometry.w} height={geometry.h} aria-hidden="true">
          {geometry.key === renderedId && geometry.dots.map((dot) => (
            <circle
              key={`${geometry.key}:${dot.id}`}
              cx={dot.at[0]} cy={dot.at[1]} r={3.25}
              className="ui-agfc__dot"
              data-muted={dot.muted ? "" : undefined}
              data-leaving={leaving ? "" : undefined}
              style={leaving ? { animationDelay: `${settleTime - EXIT}ms` } : undefined} />
          ))}
        </svg>
      </div>
    </div>
  );
}
