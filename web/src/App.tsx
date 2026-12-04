import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ApiError, WolongClient } from "./lib/api";
import { loadStoredToken, persistToken, clearStoredToken, fetchAuthMode, SERVER_SESSION, type AuthMode, type StorageMode } from "./state/session";
import { useTheme } from "./state/theme";
import { useHotkeys } from "./state/useHotkeys";
import { useMediaQuery } from "./state/useMediaQuery";
import { useView, type UseViewOptions } from "./state/useView";
import { OperatorProvider, useOperator, type SectionId } from "./state/operator";
import type { ViewDoc } from "./lib/types";
import { AlertsPanel } from "./components/AlertsPanel";
import { Banner } from "./components/ui";
import { Badge } from "./components/confluence/badge";
import { ResizableHandle, ResizablePanel, ResizablePanelGroup } from "./components/confluence/resizable";
import { DecisionInbox } from "./components/DecisionInbox";
import { Brand, ChromeActions, Header, type ChromeProps } from "./components/Header";
import { HostsPanel } from "./components/HostsPanel";
import { Orchestration } from "./components/orchestration/Orchestration";
import { SeatsPanel } from "./components/SeatsPanel";
import { SideNav, type NavItem } from "./components/shell/SideNav";
import { SegmentedControl } from "./components/confluence/segmented-control";
import { Skeleton } from "./components/confluence/skeleton";
import { StatsPanel } from "./components/StatsPanel";
import { SummaryBar } from "./components/SummaryBar";
import { TaskBoard } from "./components/TaskBoard";
import { TaskDetail } from "./components/TaskDetail";
import { TokenGate } from "./components/TokenGate";

const SECTION_LABEL: Record<SectionId, string> = { orchestration: "Orchestration", inbox: "Decision Inbox", board: "Task Board", seats: "Seats", hosts: "Hosts & Connections", alerts: "Alerts", stats: "Stats" };

/** True when the daemon offered this principal no interactive action anywhere in the view. */
export function isReadOnly(doc: ViewDoc): boolean {
  return (
    doc.board.rows.every((r) => r.allowedActions.length === 0) &&
    doc.decisionInbox.every((d) => d.allowedActions.length === 0) &&
    doc.hosts.every((h) => h.allowedActions.length === 0)
  );
}

/** Three columns need this much window: below it the sections are a strip on top and the detail slides over. */
const WIDE = "(min-width: 1280px)";
const LAYOUT_KEY = "wolong.layout.detail";
const DETAIL_DEFAULT = 32;

function storedDetailSize(): number {
  try {
    const n = Number(window.localStorage.getItem(LAYOUT_KEY));
    return n >= 22 && n <= 50 ? n : DETAIL_DEFAULT;
  } catch {
    return DETAIL_DEFAULT;
  }
}

function useSections(doc: ViewDoc): NavItem<SectionId>[] {
  // The Task Board hides done rows by default and the server's "All Active" tab counts only non-done rows; the section badge agrees.
  const boardActive = doc.board.rows.filter((r) => r.status !== "done").length;
  return [
    { value: "orchestration", label: SECTION_LABEL.orchestration },
    { value: "inbox", label: SECTION_LABEL.inbox, count: doc.decisionInbox.length },
    { value: "board", label: SECTION_LABEL.board, count: boardActive },
    { value: "seats", label: SECTION_LABEL.seats, count: doc.summary.slotsUsed },
    { value: "hosts", label: SECTION_LABEL.hosts, count: doc.hosts.length + doc.connections.length },
    { value: "alerts", label: SECTION_LABEL.alerts, count: doc.alerts.length },
    { value: "stats", label: SECTION_LABEL.stats },
  ];
}

function Notices() {
  const op = useOperator();
  if (op.notices.length === 0) return null;
  return (
    <div className="flex flex-col gap-2" aria-live="polite">
      {op.notices.map((n) => (
        <Banner key={n.id} tone={n.tone} title={n.title} onDismiss={() => op.dismissNotice(n.id)}>
          {n.text}
        </Banner>
      ))}
    </div>
  );
}

/** The selected section. Its layouts follow the width of the column it sits in (a container), never the window. */
function SectionPanel({ doc }: { doc: ViewDoc }) {
  const op = useOperator();
  return (
    <div className="min-w-0" id="panel-main" role="tabpanel" aria-label={SECTION_LABEL[op.section]}>
      {op.section === "orchestration" && <Orchestration doc={doc} />}
      {op.section === "inbox" && <DecisionInbox items={doc.decisionInbox} rows={doc.board.rows} />}
      {op.section === "board" && <TaskBoard doc={doc} />}
      {op.section === "seats" && <SeatsPanel doc={doc} />}
      {op.section === "hosts" && <HostsPanel hosts={doc.hosts} connections={doc.connections} />}
      {op.section === "alerts" && <AlertsPanel alerts={doc.alerts} />}
      {op.section === "stats" && <StatsPanel projects={doc.principal.projectScopes} />}
    </div>
  );
}

function StatusBanners({ doc, stream }: { doc: ViewDoc; stream: ChromeProps["stream"] }) {
  return (
    <>
      {stream === "reconnecting" && (
        <Banner tone="warning" title="Live updates paused, reconnecting">
          The data below may be stale until the event stream is back. Actions still go to the daemon directly.
        </Banner>
      )}
      {isReadOnly(doc) && (
        <div>
          <Badge tone="neutral">This principal has no actions: the daemon offers {doc.principal.principalKind} principals read-only access here.</Badge>
        </div>
      )}
    </>
  );
}

/** Escape closes the open task detail, unless a dialog on top (a confirmation) owns the key. */
function useEscapeClosesDetail(): void {
  const { selectedTaskId, openTask } = useOperator();
  useEffect(() => {
    if (!selectedTaskId) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !e.defaultPrevented && !document.querySelector("dialog[open]")) openTask(null);
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [selectedTaskId, openTask]);
}

/**
 * The wide layout, a double sidebar: sections down the left, the selected section, and the task detail down the
 * right. The detail column is folded away until a task is opened and folds again when it is closed. The section's
 * layouts follow the width of their own column (container queries), so they re-flow to the room they have instead
 * of breaking; the section itself is never remounted, so its scroll position and state survive. The detail's edge
 * can be dragged, and the split is remembered.
 */
function WideShell({ doc, chrome }: { doc: ViewDoc; chrome: ChromeProps }) {
  const op = useOperator();
  const sections = useSections(doc);
  const [detailSize, setDetailSize] = useState(storedDetailSize);
  useEscapeClosesDetail();
  const remember = (sizes: number[]) => {
    if (sizes.length !== 2) return; // the detail is folded: nothing to remember
    const size = Math.round(sizes[1]! * 10) / 10;
    setDetailSize(size);
    try {
      window.localStorage.setItem(LAYOUT_KEY, String(size));
    } catch {
      /* storage unavailable */
    }
  };
  return (
    <div className="wl-shell" data-layout="wide">
      <div className="wl-side">
        <header className="flex flex-wrap items-center gap-x-2 gap-y-1.5 px-2 pb-4">
          <Brand stream={chrome.stream} error={chrome.error} />
        </header>
        <SideNav<SectionId> label="Sections" controls="panel-main" items={sections} value={op.section} onChange={op.goto} />
        <div className="mt-auto flex flex-wrap items-center gap-2 px-2 pt-4">
          <ChromeActions {...chrome} />
        </div>
      </div>
      <ResizablePanelGroup className="min-w-0" onLayout={remember}>
        {/* The section starts with the whole width. A pane that joins is sized against what is already there, so the
            detail asks for the share that leaves it `detailSize` percent of the whole once the two are evened out. */}
        <ResizablePanel id="wl-main-pane" defaultSize={100} minSize={45}>
          <div className="@container flex flex-col gap-4 px-6 py-5">
            <StatusBanners doc={doc} stream={chrome.stream} />
            <main id="main" tabIndex={-1} className="flex flex-col gap-4">
              <SummaryBar s={doc.summary} />
              <Notices />
              <SectionPanel doc={doc} />
            </main>
          </div>
        </ResizablePanel>
        {op.selectedTaskId && <ResizableHandle aria-label="Resize the task detail" />}
        {op.selectedTaskId && (
          <ResizablePanel id="wl-detail-pane" defaultSize={(100 * detailSize) / (100 - detailSize)} minSize={22} maxSize={50}>
            <aside aria-label="Task detail" className="@container min-h-full p-4">
              <TaskDetail key={op.selectedTaskId} doc={doc} taskId={op.selectedTaskId} />
            </aside>
          </ResizablePanel>
        )}
      </ResizablePanelGroup>
    </div>
  );
}

/**
 * The narrow layout: one column, the sections as a strip that scrolls sideways, and the task detail as a sheet over
 * the right edge (the whole screen on a phone), so it never pushes the page around either. Escape closes the sheet.
 */
function NarrowShell({ doc, chrome }: { doc: ViewDoc; chrome: ChromeProps }) {
  const op = useOperator();
  const sections = useSections(doc);
  // The strip scrolls sideways: keep the selected tab in view.
  const tabsRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    tabsRef.current?.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]')?.scrollIntoView?.({ block: "nearest", inline: "nearest" });
  }, [op.section]);
  const sheetRef = useRef<HTMLElement>(null);
  const { selectedTaskId } = op;
  useEscapeClosesDetail();
  useEffect(() => {
    if (selectedTaskId) sheetRef.current?.focus({ preventScroll: true });
  }, [selectedTaskId]);
  return (
    <div className="mx-auto max-w-[1400px] px-4 py-3" data-layout="narrow">
      <Header {...chrome} />
      <div className="mb-3 flex flex-col gap-3 empty:hidden">
        <StatusBanners doc={doc} stream={chrome.stream} />
      </div>
      <main id="main" tabIndex={-1} className="@container flex flex-col gap-4">
        <SummaryBar s={doc.summary} />
        <Notices />
        <div className="wl-sections flex flex-col" ref={tabsRef}>
          <SegmentedControl<SectionId> aria-label="Sections" kind="tabs" variant="underline" value={op.section} onChange={op.goto} options={sections.map((s) => ({ ...s, controls: "panel-main" }))} />
        </div>
        <SectionPanel doc={doc} />
      </main>
      {selectedTaskId && (
        <aside aria-label="Task detail" className="wl-sheet @container" tabIndex={-1} ref={sheetRef}>
          <TaskDetail key={selectedTaskId} doc={doc} taskId={selectedTaskId} />
        </aside>
      )}
    </div>
  );
}

function Dashboard({ doc, chrome }: { doc: ViewDoc; chrome: ChromeProps }) {
  const op = useOperator();
  useHotkeys({ section: op.section, goto: op.goto, hasDecisions: doc.decisionInbox.length > 0 });
  const wide = useMediaQuery(WIDE);
  return wide ? <WideShell doc={doc} chrome={chrome} /> : <NarrowShell doc={doc} chrome={chrome} />;
}

function Session({ client, onSignOut, viewOptions }: { client: WolongClient; onSignOut?: () => void; viewOptions?: Partial<UseViewOptions> }) {
  const view = useView(client, { ...viewOptions });
  const [theme, setTheme] = useTheme();
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 15_000);
    return () => clearInterval(t);
  }, []);

  if (view.load === "loading" || (!view.doc && view.load !== "error")) {
    return (
      <div className="mx-auto max-w-6xl p-4" aria-busy="true" aria-label="Loading view">
        <Skeleton height={48} />
        <div className="mt-4">
          <Skeleton height={240} />
        </div>
      </div>
    );
  }
  if (!view.doc) {
    return (
      <div className="mx-auto max-w-xl p-6">
        <Banner tone="danger" title="Cannot load the view">
          {view.error}
        </Banner>
        <div className="mt-3 flex gap-2">
          <button className="underline" onClick={() => void view.refresh()}>
            Retry
          </button>
          {onSignOut && (
            <button className="underline" onClick={onSignOut}>
              Change token
            </button>
          )}
        </div>
      </div>
    );
  }

  const doc = view.doc;
  return (
    <OperatorProvider client={client} principal={doc.principal} refresh={view.refresh}>
      <button type="button" className="wl-skip" onClick={() => document.getElementById("main")?.focus()}>
        Skip to content
      </button>
      <Dashboard
        doc={doc}
        chrome={{ stream: view.stream, fetchedAt: view.fetchedAt, now, error: view.error, theme, onTheme: setTheme, onRefresh: () => void view.refresh(), onSignOut }}
      />
    </OperatorProvider>
  );
}

export function App({ viewOptions }: { viewOptions?: Partial<UseViewOptions> }) {
  const [token, setToken] = useState<string | null>(() => loadStoredToken()?.token ?? null);
  const [authMessage, setAuthMessage] = useState<string | null>(null);

  const signOut = useCallback((message: string | null = null) => {
    clearStoredToken();
    setToken(null);
    setAuthMessage(message);
  }, []);

  const onAuthError = useCallback(
    (e: ApiError) => signOut(e.status === 401 ? "The daemon rejected this token (401). Check it and try again." : `The daemon refused this token (403): ${e.message}`),
    [signOut],
  );

  // No stored token: ask the web server whether it signs in for us before showing the token form.
  const [mode, setMode] = useState<AuthMode | "checking">(() => (loadStoredToken() ? "token" : "checking"));
  const [serverRejected, setServerRejected] = useState<string | null>(null);
  useEffect(() => {
    if (mode !== "checking") return;
    const life = new AbortController();
    void fetchAuthMode(life.signal).then((m) => !life.signal.aborted && setMode(m));
    return () => life.abort();
  }, [mode]);

  const serverSession = token === null && mode === "proxy";
  const onServerAuthError = useCallback((e: ApiError) => setServerRejected(`The daemon refused the token this web server is configured with (${e.status} ${e.code}). Restart the server with a valid WOLONG_TOKEN or WOLONG_TOKEN_FILE.`), []);
  const client = useMemo(
    () => (token ? new WolongClient({ token, onAuthError }) : serverSession && !serverRejected ? new WolongClient({ token: SERVER_SESSION, onAuthError: onServerAuthError }) : null),
    [token, onAuthError, serverSession, serverRejected, onServerAuthError],
  );

  const connect = useCallback((t: string, mode: StorageMode) => {
    persistToken(t, mode);
    setAuthMessage(null);
    setToken(t);
  }, []);

  if (token === null && mode === "checking") return <div className="mx-auto max-w-6xl p-4" aria-busy="true" aria-label="Connecting" />;
  if (serverSession && serverRejected) {
    return (
      <main className="mx-auto max-w-xl p-6">
        <Banner tone="danger" title="Cannot sign in">
          {serverRejected}
        </Banner>
        <div className="mt-3">
          <button className="underline" onClick={() => setServerRejected(null)}>
            Retry
          </button>
        </div>
      </main>
    );
  }
  if (!client) return <TokenGate onSubmit={connect} message={authMessage} />;
  // Remount per token so no state or in-flight request outlives a sign-out.
  return <Session key={token ?? SERVER_SESSION} client={client} onSignOut={serverSession ? undefined : () => signOut()} viewOptions={viewOptions} />;
}
