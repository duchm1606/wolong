import type { StreamState } from "../lib/sse";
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

export interface ChromeProps {
  stream: StreamState;
  fetchedAt: number | null;
  now: number;
  error: string | null;
  theme: ThemePref;
  onTheme: (t: ThemePref) => void;
  onRefresh: () => void;
  /** Absent when the web server signs in for the browser: there is no token here to drop. */
  onSignOut?: () => void;
}

/** The product name and whether the page is live. */
export function Brand({ stream, error }: Pick<ChromeProps, "stream" | "error">) {
  const s = STREAM[stream];
  return (
    <>
      <h1 className="m-0 text-[20px] font-semibold leading-7">Wolong Operator</h1>
      <Badge tone={s.tone} dot live={stream === "live"} aria-label={`Event stream ${s.label}`}>
        {s.label}
      </Badge>
      {error && (
        <Badge tone="danger" title={error}>
          stale: {error.length > 60 ? `${error.slice(0, 60)}…` : error}
        </Badge>
      )}
    </>
  );
}

/**
 * The few controls that belong to the page rather than to a section. While the event stream is live the view keeps
 * itself current, so there is nothing to refresh by hand; "updated … ago" and Refresh appear only when the stream
 * is down or the last read failed, which is when they mean something.
 */
export function ChromeActions(props: ChromeProps) {
  const behind = props.stream !== "live" || props.error !== null;
  return (
    <>
      {behind && props.fetchedAt && <span className="text-muted">updated {ago(props.fetchedAt, props.now)}</span>}
      {behind && (
        <Button size="sm" variant="secondary" onClick={props.onRefresh}>
          Refresh
        </Button>
      )}
      {/* One toggle: flips whatever is showing now. Until it is pressed, the page follows the system setting. */}
      <Button size="sm" variant="secondary" aria-label="Toggle light or dark theme" title="Toggle theme" onClick={() => props.onTheme(document.documentElement.getAttribute("data-theme") === "dark" ? "light" : "dark")}>
        <svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true">
          <circle cx="8" cy="8" r="6.25" fill="none" stroke="currentColor" strokeWidth="1.5" />
          <path d="M8 1.75a6.25 6.25 0 0 1 0 12.5Z" fill="currentColor" />
        </svg>
      </Button>
      {props.onSignOut && (
        <Button size="sm" variant="secondary" onClick={props.onSignOut}>
          Sign out
        </Button>
      )}
    </>
  );
}

/** The one-line header of the narrow layout: name and state on the left, the page controls on the right. */
export function Header(props: ChromeProps) {
  return (
    <header className="flex flex-wrap items-center gap-x-3 gap-y-2 pb-3">
      <Brand stream={props.stream} error={props.error} />
      <div className="ml-auto flex flex-wrap items-center gap-3">
        <ChromeActions {...props} />
      </div>
    </header>
  );
}
