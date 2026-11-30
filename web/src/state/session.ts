/**
 * Operator token persistence. The token is never hardcoded or bundled: the
 * operator pastes it at runtime and chooses where it lives.
 *   memory  - this tab's JS heap only; gone on reload (default, safest)
 *   session - sessionStorage; survives reload, gone when the tab closes
 *   local   - localStorage; survives restarts (any script on this origin can read it)
 */
export type StorageMode = "memory" | "session" | "local";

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
  if (mode === "memory") return;
  store(mode)?.setItem(KEY, token);
}

export function clearStoredToken(): void {
  store("session")?.removeItem(KEY);
  store("local")?.removeItem(KEY);
}
