import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, vi } from "vitest";
import { App } from "../App";
import { createMockDaemon, TOKEN, type MockDaemon } from "./daemon";
import type { ViewDoc } from "../lib/types";
import { viewDoc } from "./fixtures";

/** Mounts the real App against the mock daemon, already holding a token (as after a reload with sessionStorage). */
export async function mountApp(doc: ViewDoc = viewDoc(), configure?: (d: MockDaemon) => void) {
  const daemon = createMockDaemon(doc);
  configure?.(daemon);
  vi.stubGlobal("fetch", daemon.fetch);
  window.sessionStorage.setItem("wolong.operatorToken", TOKEN);
  const user = userEvent.setup();
  const utils = render(<App viewOptions={{ sse: { baseBackoffMs: 10, maxBackoffMs: 80, idleTimeoutMs: 5000, stableMs: 50 } }} />);
  await screen.findByRole("heading", { name: "Wolong Operator" });
  await waitFor(() => expect(daemon.openStreams).toBe(1));
  return { daemon, user, ...utils };
}

export async function gotoSection(user: ReturnType<typeof userEvent.setup>, name: RegExp) {
  await user.click(screen.getByRole("tab", { name }));
}
