import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { App } from "./App";
import { apiError, createMockDaemon, TOKEN } from "./test/daemon";
import { gotoSection, mountApp } from "./test/render";
import { inboxItem, viewDoc } from "./test/fixtures";

describe("live view over fetch-based SSE", () => {
  it("loads /v1/view with the bearer token, then follows the stream with the known ETag", async () => {
    const { daemon } = await mountApp();
    const view = daemon.callsTo("GET", "/v1/view").filter((c) => c.path === "/v1/view");
    expect(view[0]!.headers.get("Authorization")).toBe(`Bearer ${TOKEN}`);
    expect(view[0]!.headers.get("If-None-Match")).toBeNull();
    const events = daemon.callsTo("GET", "/v1/view/events")[0]!;
    expect(events.headers.get("Authorization")).toBe(`Bearer ${TOKEN}`);
    expect(events.headers.get("If-None-Match")).toBe("etag_1");
    expect(daemon.calls.every((c) => !c.search.includes("token"))).toBe(true);
  });

  it("view_changed triggers a conditional refetch and the new view replaces the old", async () => {
    const { daemon } = await mountApp();
    expect(screen.getByText("Keep legacy v1 webhook payload compatibility?")).toBeInTheDocument();
    const next = viewDoc();
    next.snapshotEtag = "etag_2";
    next.decisionInbox = [inboxItem({ decisionId: "dec_NEW", summary: "A brand new decision", decisionRevision: 1 })];
    daemon.setDoc(next);
    daemon.viewChanged("etag_2");
    expect(await screen.findByText("A brand new decision")).toBeInTheDocument();
    expect(screen.queryByText("Keep legacy v1 webhook payload compatibility?")).toBeNull();
    const refetch = daemon.callsTo("GET", "/v1/view").filter((c) => c.path === "/v1/view").at(-1)!;
    expect(refetch.headers.get("If-None-Match")).toBe("etag_1");
  });

  it("a 304 keeps the current state instead of wiping it", async () => {
    const { daemon } = await mountApp();
    const before = daemon.callsTo("GET", "/v1/view").length;
    daemon.viewChanged("etag_1"); // same etag -> mock answers 304
    await waitFor(() => expect(daemon.callsTo("GET", "/v1/view").length).toBe(before + 1));
    await new Promise((r) => setTimeout(r, 20));
    expect(screen.getByText("Keep legacy v1 webhook payload compatibility?")).toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Operational summary" })).toBeInTheDocument();
  });

  it("coalesces a burst of events into at most one in-flight fetch plus one follow-up", async () => {
    const { daemon } = await mountApp();
    const before = daemon.callsTo("GET", "/v1/view").length;
    const burst = Array.from({ length: 10 }, (_, i) => {
      const seq = i + 2;
      return `id: ${seq}\nevent: view_changed\ndata: ${JSON.stringify({ version: 1, snapshotEtag: `etag_${seq}`, seq })}\n\n`;
    }).join("");
    daemon.sse(burst); // one chunk: every event arrives while the first refetch is in flight
    await new Promise((r) => setTimeout(r, 120));
    const made = daemon.callsTo("GET", "/v1/view").length - before;
    expect(made).toBe(2);
  });

  it("reconnects after the stream drops, shows the pause, and refetches on reconnect", async () => {
    const { daemon } = await mountApp();
    const views = () => daemon.callsTo("GET", "/v1/view").filter((c) => c.path === "/v1/view").length;
    const before = views();
    daemon.dropStream();
    await waitFor(() => expect(daemon.streamCount).toBe(2));
    await waitFor(() => expect(daemon.openStreams).toBe(1));
    await waitFor(() => expect(views()).toBeGreaterThan(before));
    await waitFor(() => expect(screen.getByLabelText("Event stream Live")).toBeInTheDocument());
  });

  it("tells the operator when live updates are paused", async () => {
    const { daemon } = await mountApp(viewDoc(), (d) => {
      d.state.sseStatus = 200;
    });
    daemon.state.sseStatus = 503;
    daemon.dropStream();
    expect(await screen.findByText("Live updates paused — reconnecting")).toBeInTheDocument();
    daemon.state.sseStatus = 200;
    await waitFor(() => expect(screen.queryByText("Live updates paused — reconnecting")).toBeNull(), { timeout: 3000 });
  });

  it("aborts the stream and stops fetching when the app unmounts", async () => {
    const { daemon, unmount } = await mountApp();
    const signal = daemon.callsTo("GET", "/v1/view/events")[0]!.signal!;
    expect(signal.aborted).toBe(false);
    unmount();
    expect(signal.aborted).toBe(true);
    const n = daemon.calls.length;
    await new Promise((r) => setTimeout(r, 100));
    expect(daemon.calls.length).toBe(n);
  });

  it("refuses an unknown ViewDoc version instead of misrendering it", async () => {
    const bad = viewDoc();
    bad.version = 2;
    const daemon = createMockDaemon(bad);
    vi.stubGlobal("fetch", daemon.fetch);
    window.sessionStorage.setItem("wolong.operatorToken", TOKEN);
    render(<App />);
    expect(await screen.findByText(/serves ViewDoc v2; this UI understands v1/)).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Operational summary" })).toBeNull();
  });

  it("keeps showing the last good view when a refresh fails, and says it is stale", async () => {
    const { daemon, user } = await mountApp();
    const orig = daemon.fetch.getMockImplementation()!;
    daemon.fetch.mockImplementation(async (i, init) => {
      if (String(i).endsWith("/v1/view")) throw new TypeError("Failed to fetch");
      return orig(i, init);
    });
    await user.click(screen.getByRole("button", { name: "Refresh" }));
    expect(await screen.findByText(/stale: Cannot reach the Wolong daemon/)).toBeInTheDocument();
    expect(screen.getByText("Keep legacy v1 webhook payload compatibility?")).toBeInTheDocument();
  });
});

describe("authentication", () => {
  it("shows the token gate when there is no token, and never preloads one", () => {
    render(<App />);
    expect(screen.getByLabelText("Operator token")).toHaveValue("");
    expect(screen.getByRole("button", { name: "Connect" })).toBeDisabled();
  });

  it.each([
    ["memory", null, null],
    ["session", TOKEN, null],
    ["local", null, TOKEN],
  ] as const)("storage choice %s persists the token only where chosen", async (mode, session, local) => {
    const daemon = createMockDaemon(viewDoc());
    vi.stubGlobal("fetch", daemon.fetch);
    const user = userEvent.setup();
    render(<App />);
    await user.type(screen.getByLabelText("Operator token"), TOKEN);
    await user.click(screen.getByRole("radio", { name: new RegExp({ memory: "This tab only", session: "Until the tab closes", local: "Remember on this device" }[mode]) }));
    await user.click(screen.getByRole("button", { name: "Connect" }));
    expect(await screen.findByLabelText("Signed in principal")).toHaveTextContent("usr_alice");
    expect(window.sessionStorage.getItem("wolong.operatorToken")).toBe(session);
    expect(window.localStorage.getItem("wolong.operatorToken")).toBe(local);
    expect(daemon.calls.every((c) => !c.search.includes(TOKEN) && !c.path.includes(TOKEN))).toBe(true);
    expect(document.body.innerHTML).not.toContain(TOKEN);
  });

  it("a 401 clears the stored token, returns to the gate and says why", async () => {
    const daemon = createMockDaemon(viewDoc());
    daemon.state.token = "rotated-on-server";
    vi.stubGlobal("fetch", daemon.fetch);
    window.localStorage.setItem("wolong.operatorToken", TOKEN);
    render(<App />);
    expect(await screen.findByRole("alert")).toHaveTextContent(/rejected this token \(401\)/);
    expect(screen.getByLabelText("Operator token")).toHaveValue("");
    expect(window.localStorage.getItem("wolong.operatorToken")).toBeNull();
    await new Promise((r) => setTimeout(r, 50));
    expect(daemon.callsTo("GET", "/v1/view/events").length).toBeLessThanOrEqual(1); // no retry storm
  });

  it("a 401 from /v1/stats signs out and clears the stored token", async () => {
    const { user, daemon } = await mountApp();
    const orig = daemon.fetch.getMockImplementation()!;
    daemon.fetch.mockImplementation(async (i, init) => {
      if (String(i).includes("/v1/stats")) return apiError(401, "invalid_token", "bearer token is not valid for this daemon");
      return orig(i, init);
    });
    await gotoSection(user, /Stats/);
    expect(await screen.findByLabelText("Operator token")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent(/rejected this token \(401\)/);
    expect(window.sessionStorage.getItem("wolong.operatorToken")).toBeNull();
  });

  it("a 403 (e.g. unknown principal) is reported distinctly", async () => {
    const daemon = createMockDaemon(viewDoc());
    const orig = daemon.fetch.getMockImplementation()!;
    daemon.fetch.mockImplementation(async (i, init) => {
      if (String(i).endsWith("/v1/view")) return new Response(JSON.stringify({ error: { kind: "denied", code: "unknown_principal", message: "authenticated principal is not known to the ledger" } }), { status: 403, headers: { "Content-Type": "application/json" } });
      return orig(i, init);
    });
    vi.stubGlobal("fetch", daemon.fetch);
    window.sessionStorage.setItem("wolong.operatorToken", TOKEN);
    render(<App />);
    expect(await screen.findByRole("alert")).toHaveTextContent(/refused this token \(403\): authenticated principal is not known/);
  });

  it("sign out aborts the stream, clears storage and returns to the gate", async () => {
    const { daemon, user } = await mountApp();
    const signal = daemon.callsTo("GET", "/v1/view/events")[0]!.signal!;
    await user.click(screen.getByRole("button", { name: "Sign out" }));
    expect(await screen.findByLabelText("Operator token")).toBeInTheDocument();
    expect(signal.aborted).toBe(true);
    expect(window.sessionStorage.getItem("wolong.operatorToken")).toBeNull();
    expect(within(document.body).queryByText("usr_alice")).toBeNull();
  });
});
