import type { StreamState } from "../lib/sse";
import type { Principal } from "../lib/types";
import { ago } from "../lib/format";
import type { ThemePref } from "../state/theme";
import { Badge } from "./confluence/badge";
import { Button } from "./confluence/button";

const STREAM: Record<StreamState, { tone: "success" | "warning" | "danger" | "neutral"; label: string }> = {
  live: { tone: "success", label: "Live" },
  connecting: { tone: "warning", label: "Connecting…" },
  reconnecting: { tone: "warning", label: "Reconnecting…" },
  stopped: { tone: "neutral", label: "Stopped" },
};

export function Header(props: {
  principal: Principal;
  stream: StreamState;
  fetchedAt: number | null;
  now: number;
  error: string | null;
  theme: ThemePref;
  onTheme: (t: ThemePref) => void;
  onRefresh: () => void;
  onSignOut: () => void;
  readOnly: boolean;
}) {
  const { principal: p, stream, theme } = props;
  const s = STREAM[stream];
  const next: ThemePref = theme === "system" ? "light" : theme === "light" ? "dark" : "system";
  return (
    <header className="flex flex-wrap items-center gap-x-3 gap-y-2 pb-3">
      <h1 className="m-0 text-[17px] font-semibold">Wolong Operator</h1>
      <Badge tone={s.tone} dot live={stream === "live"} aria-label={`Event stream ${s.label}`}>
        {s.label}
      </Badge>
      {props.error && (
        <Badge tone="danger" title={props.error}>
          stale: {props.error.length > 60 ? `${props.error.slice(0, 60)}…` : props.error}
        </Badge>
      )}
      <div className="ml-auto flex flex-wrap items-center gap-2">
        <span className="flex items-center gap-1.5" aria-label="Signed in principal">
          <span className="font-mono">{p.principalId}</span>
          <Badge tone={p.principalKind === "human" ? "info" : "purple"}>{p.principalKind}</Badge>
          {props.readOnly && <Badge tone="neutral">read-only</Badge>}
        </span>
        {props.fetchedAt && <span className="text-muted">updated {ago(props.fetchedAt, props.now)}</span>}
        <Button size="sm" variant="ghost" onClick={() => props.onTheme(next)} aria-label={`Theme: ${theme}. Switch to ${next}`}>
          Theme: {theme}
        </Button>
        <Button size="sm" variant="secondary" onClick={props.onRefresh}>
          Refresh
        </Button>
        <Button size="sm" variant="secondary" onClick={props.onSignOut}>
          Sign out
        </Button>
      </div>
    </header>
  );
}
