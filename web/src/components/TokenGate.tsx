import { useState, type FormEvent } from "react";
import type { StorageMode } from "../state/session";
import { Button } from "./confluence/button";
import { Checkbox } from "./confluence/checkbox";
import { TextField } from "./confluence/text-field";

/**
 * The sign-in screen: one access key, and whether to remember it. Wolong has no roles to pick between here; the key
 * is the daemon's operator token, sent only as an Authorization header and never put in a URL.
 */
export function TokenGate({ onSubmit, message, checking }: { onSubmit: (token: string, mode: StorageMode) => void; message?: string | null; checking?: boolean }) {
  const [token, setToken] = useState("");
  const [remember, setRemember] = useState(false);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (token.trim()) onSubmit(token.trim(), remember ? "local" : "session");
  };

  return (
    <main className="mx-auto flex min-h-screen w-full max-w-sm flex-col justify-center px-5 py-10">
      <h1 className="m-0 mb-8 text-[28px] font-semibold leading-9 text-ink">Wolong Operator</h1>
      <form onSubmit={submit} className="wl-signin flex flex-col gap-5" aria-label="Sign in">
        {message && (
          <div role="alert" className="rounded-md bg-danger-soft px-3 py-2 text-danger">
            {message}
          </div>
        )}
        <TextField label="Access key" type="password" size="lg" placeholder="Enter the access key" autoComplete="current-password" autoFocus spellCheck={false} value={token} onChange={(e) => setToken(e.target.value)} />
        <Checkbox label="Remember this key" description="Kept in this browser until you sign out." checked={remember} onChange={(e) => setRemember(e.target.checked)} />
        <Button type="submit" size="lg" loading={checking} disabled={!token.trim()}>
          Sign in
        </Button>
      </form>
    </main>
  );
}
