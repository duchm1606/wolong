import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { ApiError, type WolongClient } from "../lib/api";
import type { HostCommand, Principal, TaskCommand } from "../lib/types";

export type NoticeTone = "success" | "info" | "warning" | "danger";
export interface Notice {
  id: number;
  tone: NoticeTone;
  title: string;
  text?: string;
}

export type SectionId = "orchestration" | "inbox" | "board" | "seats" | "hosts" | "alerts" | "stats";

export interface Operator {
  client: WolongClient;
  principal: Principal;
  refresh: () => Promise<void>;
  /** Wall clock, re-rendered every 15s for relative times. */
  now: number;
  notices: Notice[];
  notify: (n: Omit<Notice, "id">) => void;
  dismissNotice: (id: number) => void;
  section: SectionId;
  goto: (s: SectionId) => void;
  selectedTaskId: string | null;
  openTask: (taskId: string | null) => void;
  /** The task filter text, shared by the task list and the Task Board so it survives a tab switch. */
  taskQuery: string;
  setTaskQuery: (q: string) => void;
  /** Sends a task command; notifies on success, refreshes always, rethrows ApiError so the caller can surface it. */
  runTaskCommand: (taskId: string, command: TaskCommand) => Promise<void>;
  /** Sends a host command; same contract as runTaskCommand. */
  runHostCommand: (hostId: string, command: HostCommand, reason: string) => Promise<void>;
}

const Ctx = createContext<Operator | null>(null);

export function useOperator(): Operator {
  const v = useContext(Ctx);
  if (!v) throw new Error("useOperator outside <OperatorProvider>");
  return v;
}

export function describeError(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 0) return `Cannot reach the Wolong daemon: ${err.message}`;
    return err.code ? `${err.message} (${err.code})` : err.message;
  }
  return err instanceof Error ? err.message : String(err);
}

let seq = 0;

export function OperatorProvider(props: { client: WolongClient; principal: Principal; refresh: () => Promise<void>; initialSection?: SectionId; children: ReactNode }) {
  const { client, principal, refresh, children } = props;
  const [now, setNow] = useState(() => Date.now());
  const [notices, setNotices] = useState<Notice[]>([]);
  const [section, setSection] = useState<SectionId>(props.initialSection ?? "orchestration");
  const [selectedTaskId, setSelected] = useState<string | null>(null);
  const [taskQuery, setTaskQuery] = useState("");
  const refreshRef = useRef(refresh);
  refreshRef.current = refresh;

  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 15_000);
    return () => clearInterval(t);
  }, []);

  const notify = useCallback((n: Omit<Notice, "id">) => setNotices((l) => [...l.slice(-4), { ...n, id: ++seq }]), []);
  const dismissNotice = useCallback((id: number) => setNotices((l) => l.filter((n) => n.id !== id)), []);

  const runTaskCommand = useCallback(
    async (taskId: string, command: TaskCommand) => {
      try {
        const r = await client.taskCommand(taskId, command);
        notify({ tone: "success", title: `${command} accepted`, text: `${r.taskId}: status ${r.status}${r.stopState ? `, stop state ${r.stopState}` : ""}` });
      } finally {
        void refreshRef.current();
      }
    },
    [client, notify],
  );

  const runHostCommand = useCallback(
    async (hostId: string, command: HostCommand, reason: string) => {
      try {
        await client.hostCommand(hostId, command, reason);
        notify({ tone: "success", title: `${command} applied`, text: hostId });
      } finally {
        void refreshRef.current();
      }
    },
    [client, notify],
  );

  const value = useMemo<Operator>(
    () => ({
      client,
      principal,
      refresh: () => refreshRef.current(),
      now,
      notices,
      notify,
      dismissNotice,
      section,
      goto: setSection,
      selectedTaskId,
      openTask: setSelected,
      taskQuery,
      setTaskQuery,
      runTaskCommand,
      runHostCommand,
    }),
    [client, principal, now, notices, notify, dismissNotice, section, selectedTaskId, taskQuery, runTaskCommand, runHostCommand],
  );
  return <Ctx.Provider value={value}>{children}</Ctx.Provider>;
}
