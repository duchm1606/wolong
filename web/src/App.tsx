import { useCallback, useEffect, useMemo, useState } from "react";
import { ApiError, WolongClient } from "./lib/api";
import { loadStoredToken, persistToken, clearStoredToken, type StorageMode } from "./state/session";
import { useTheme } from "./state/theme";
import { useView, type UseViewOptions } from "./state/useView";
import { OperatorProvider, useOperator, type SectionId } from "./state/operator";
import type { ViewDoc } from "./lib/types";
import { AlertsPanel } from "./components/AlertsPanel";
import { Banner } from "./components/ui";
import { Badge } from "./components/confluence/badge";
import { DecisionInbox } from "./components/DecisionInbox";
import { Header } from "./components/Header";
import { HostsPanel } from "./components/HostsPanel";
import { Orchestration } from "./components/orchestration/Orchestration";
import { SegmentedControl } from "./components/confluence/segmented-control";
import { Skeleton } from "./components/confluence/skeleton";
import { StatsPanel } from "./components/StatsPanel";
import { SummaryBar } from "./components/SummaryBar";
import { TaskBoard } from "./components/TaskBoard";
import { TaskDetail } from "./components/TaskDetail";
import { TokenGate } from "./components/TokenGate";

/** True when the daemon offered this principal no interactive action anywhere in the view. */
export function isReadOnly(doc: ViewDoc): boolean {
  return (
    doc.board.rows.every((r) => r.allowedActions.length === 0) &&
    doc.decisionInbox.every((d) => d.allowedActions.length === 0) &&
    doc.hosts.every((h) => h.allowedActions.length === 0)
  );
}

function Dashboard({ doc }: { doc: ViewDoc }) {
  const op = useOperator();
  const alertCount = doc.alerts.length;
  // The Task Board hides done rows by default and the server's "All Active" tab counts only non-done rows; the section badge agrees.
  const boardActive = doc.board.rows.filter((r) => r.status !== "done").length;
  return (
    <div className="flex flex-col gap-4">
      <SummaryBar s={doc.summary} />
      {op.notices.length > 0 && (
        <div className="flex flex-col gap-2" aria-live="polite">
          {op.notices.map((n) => (
            <Banner key={n.id} tone={n.tone} title={n.title} onDismiss={() => op.dismissNotice(n.id)}>
              {n.text}
            </Banner>
          ))}
        </div>
      )}
      <SegmentedControl<SectionId>
        aria-label="Sections"
        kind="tabs"
        variant="underline"
        value={op.section}
        onChange={op.goto}
        options={[
          { value: "orchestration", controls: "panel-main", label: "Orchestration" },
          { value: "inbox", controls: "panel-main", label: "Decision Inbox", count: doc.decisionInbox.length },
          { value: "board", controls: "panel-main", label: "Task Board", count: boardActive },
          { value: "hosts", controls: "panel-main", label: "Hosts & Connections", count: doc.hosts.length + doc.connections.length },
          { value: "alerts", controls: "panel-main", label: "Alerts", count: alertCount },
          { value: "stats", controls: "panel-main", label: "Stats" },
        ]}
      />
      <div className={op.selectedTaskId ? "grid grid-cols-1 gap-4 xl:grid-cols-[minmax(0,1fr)_minmax(0,520px)]" : ""}>
        <div className="min-w-0" id="panel-main" role="tabpanel">
          {op.section === "orchestration" && <Orchestration doc={doc} />}
          {op.section === "inbox" && <DecisionInbox items={doc.decisionInbox} />}
          {op.section === "board" && <TaskBoard doc={doc} />}
          {op.section === "hosts" && <HostsPanel hosts={doc.hosts} connections={doc.connections} />}
          {op.section === "alerts" && <AlertsPanel alerts={doc.alerts} />}
          {op.section === "stats" && <StatsPanel projects={doc.principal.projectScopes} />}
        </div>
        {op.selectedTaskId && (
          <aside aria-label="Task detail" className="min-w-0">
            <TaskDetail key={op.selectedTaskId} doc={doc} taskId={op.selectedTaskId} />
          </aside>
        )}
      </div>
    </div>
  );
}

function Session({ client, onSignOut, viewOptions }: { client: WolongClient; onSignOut: () => void; viewOptions?: Partial<UseViewOptions> }) {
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
          <button className="underline" onClick={onSignOut}>
            Change token
          </button>
        </div>
      </div>
    );
  }

  const doc = view.doc;
  return (
    <OperatorProvider client={client} principal={doc.principal} refresh={view.refresh}>
      <div className="mx-auto max-w-[1400px] px-4 py-3">
        <Header
          principal={doc.principal}
          stream={view.stream}
          fetchedAt={view.fetchedAt}
          now={now}
          error={view.error}
          theme={theme}
          onTheme={setTheme}
          onRefresh={() => void view.refresh()}
          onSignOut={onSignOut}
          readOnly={isReadOnly(doc)}
        />
        {view.stream === "reconnecting" && (
          <div className="mb-3">
            <Banner tone="warning" title="Live updates paused — reconnecting">
              The data below may be stale until the event stream is back. Actions still go to the daemon directly.
            </Banner>
          </div>
        )}
        {isReadOnly(doc) && (
          <div className="mb-3">
            <Badge tone="neutral">This principal has no actions: the daemon offers {doc.principal.principalKind} principals read-only access here.</Badge>
          </div>
        )}
        <Dashboard doc={doc} />
      </div>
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

  const client = useMemo(() => (token ? new WolongClient({ token, onAuthError }) : null), [token, onAuthError]);

  const connect = useCallback((t: string, mode: StorageMode) => {
    persistToken(t, mode);
    setAuthMessage(null);
    setToken(t);
  }, []);

  if (!client) return <TokenGate onSubmit={connect} message={authMessage} />;
  // Remount per token so no state or in-flight request outlives a sign-out.
  return <Session key={token} client={client} onSignOut={() => signOut()} viewOptions={viewOptions} />;
}
