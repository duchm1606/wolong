/**
 * Access key persistence. The key is never hardcoded or bundled: whoever opens the page types it in.
 *   session - sessionStorage; survives a reload, gone when the tab closes (the default)
 *   local   - localStorage; "Remember this key": survives restarts (any script on this origin can read it)
 */
export type StorageMode = "session" | "local";

/** Sent as the bearer token when the web server signs in for us: the proxy replaces it with the real one. */
export const SERVER_SESSION = "server-session";

export type AuthMode = "token" | "proxy";

/**
 * Asks the web server whether it signs in on the browser's behalf (it was started with an operator token).
 * Anything but a clear "proxy" answer means the operator pastes a token, which is the default and safest reading.
 */
export async function fetchAuthMode(signal?: AbortSignal): Promise<AuthMode> {
  try {
    const res = await fetch("/auth-mode.json", { signal, headers: { Accept: "application/json" }, cache: "no-store" });
    if (!res.ok) return "token";
    const body = (await res.json()) as { mode?: unknown };
    return body.mode === "proxy" ? "proxy" : "token";
  } catch {
    return "token";
  }
}

const KEY = "wolong.operatorToken";

function store(mode: "session" | "local"): Storage | null {
  try {
    return mode === "session" ? window.sessionStorage : window.localStorage;
  } catch {
    return null;
  }
}

export function loadStoredToken(): { token: string; mode: StorageMode } | null {
  for (const mode of ["session", "local"] as const) {
    const t = store(mode)?.getItem(KEY);
    if (t) return { token: t, mode };
  }
  return null;
}

export function persistToken(token: string, mode: StorageMode): void {
  clearStoredToken();
  store(mode)?.setItem(KEY, token);
}

export function clearStoredToken(): void {
  store("session")?.removeItem(KEY);
  store("local")?.removeItem(KEY);
}
