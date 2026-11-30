import { useState, type FormEvent } from "react";
import type { StorageMode } from "../state/session";
import { Button } from "./confluence/button";
import { Card, CardContent, CardHeader } from "./confluence/card";
import { TextField } from "./confluence/text-field";

const MODES: { value: StorageMode; label: string; hint: string }[] = [
  { value: "memory", label: "This tab only (memory)", hint: "Forgotten on reload. Safest." },
  { value: "session", label: "Until the tab closes (sessionStorage)", hint: "Survives reload." },
  { value: "local", label: "Remember on this device (localStorage)", hint: "Readable by any script on this origin." },
];

export function TokenGate({ onSubmit, message, checking }: { onSubmit: (token: string, mode: StorageMode) => void; message?: string | null; checking?: boolean }) {
  const [token, setToken] = useState("");
  const [mode, setMode] = useState<StorageMode>("memory");

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (token.trim()) onSubmit(token.trim(), mode);
  };

  return (
    <main className="mx-auto flex min-h-screen max-w-md items-center px-4">
      <Card as="section" className="w-full" aria-label="Connect to Wolong">
        <CardHeader titleAs="h2" title="Wolong Operator" description="Paste an Operator API token for the daemon behind this page's /v1 proxy." />
        <CardContent>
          <form onSubmit={submit} className="flex flex-col gap-4">
            {message && (
              <div role="alert" className="rounded-md bg-danger-soft px-3 py-2 text-danger">
                {message}
              </div>
            )}
            <TextField
              label="Operator token"
              type="password"
              autoComplete="off"
              spellCheck={false}
              value={token}
              onChange={(e) => setToken(e.target.value)}
              hint="Sent only as an Authorization: Bearer header. Never put in a URL."
            />
            <fieldset className="m-0 flex flex-col gap-1.5 border-0 p-0">
              <legend className="mb-1 font-medium">Keep the token</legend>
              {MODES.map((m) => (
                <label key={m.value} className="flex cursor-pointer items-start gap-2">
                  <input type="radio" name="storage" className="mt-1" checked={mode === m.value} onChange={() => setMode(m.value)} />
                  <span>
                    {m.label}
                    <span className="block text-[12px] text-muted">{m.hint}</span>
                  </span>
                </label>
              ))}
            </fieldset>
            <Button type="submit" loading={checking} disabled={!token.trim()}>
              Connect
            </Button>
          </form>
        </CardContent>
      </Card>
    </main>
  );
}
