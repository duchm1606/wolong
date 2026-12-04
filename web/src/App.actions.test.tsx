import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { apiError } from "./test/daemon";
import { gotoSection, mountApp } from "./test/render";
import { host, row, viewDoc } from "./test/fixtures";

const posts = (d: Awaited<ReturnType<typeof mountApp>>["daemon"]) => d.calls.filter((c) => c.method === "POST");

describe("decision resolution", () => {
  it("one click POSTs exactly {expectedDecisionRevision, choiceId} with the bearer token", async () => {
    const { user, daemon } = await mountApp(viewDoc(), (d) => {
      d.state.post = () => new Response(JSON.stringify({ outcome: "resolved", decisionId: "dec_01J9X", revision: 4, choiceId: "opt_drop_v1" }), { status: 200, headers: { "Content-Type": "application/json" } });
    });
    await gotoSection(user, /Decision Inbox/);
    await user.click(screen.getByRole("option", { name: /2\. Drop v1/ }));
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(posts(daemon)).toHaveLength(1));
    const call = posts(daemon)[0]!;
    expect(call.path).toBe("/v1/decisions/dec_01J9X/resolve");
    expect(call.body).toStrictEqual({ expectedDecisionRevision: 3, choiceId: "opt_drop_v1" });
    expect(call.headers.get("Authorization")).toBe("Bearer tok-test-123");
    expect(call.headers.get("Content-Type")).toBe("application/json");
    expect(await screen.findByText("Resolved dec_01J9X")).toBeInTheDocument();
    // and it refreshes the view afterwards
    await waitFor(() => expect(daemon.callsTo("GET", "/v1/view").length).toBeGreaterThanOrEqual(2));
  });

  it("409 stale_revision keeps the card, explains what happened and refreshes the view", async () => {
    const { user, daemon } = await mountApp(viewDoc(), (d) => {
      d.state.post = () => apiError(409, "stale_revision", "decision is at revision 4, expected 3");
    });
    await gotoSection(user, /Decision Inbox/);
    const before = daemon.callsTo("GET", "/v1/view").length;
    await user.click(screen.getByRole("option", { name: /1\. Keep v1 compat/ }));
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    const card = screen.getByRole("article", { name: /Keep legacy v1/ });
    expect(await within(card).findByText("This decision changed while you were looking at it")).toBeInTheDocument();
    expect(within(card).getByText(/Nothing was recorded/)).toBeInTheDocument();
    expect(card).toBeInTheDocument();
    expect(within(card).getByRole("option", { name: /1\. Keep v1 compat/ })).toBeEnabled(); // can choose again
    await waitFor(() => expect(daemon.callsTo("GET", "/v1/view").length).toBeGreaterThan(before));
  });

  it("409 decision_closed shows who closed it (outcome.reply) even after the card leaves the inbox", async () => {
    const { user, daemon } = await mountApp(viewDoc(), (d) => {
      d.state.post = () => apiError(409, "decision_closed", "decision already closed", { outcome: "closed", decisionId: "dec_01J9X", reply: "Closed by usr_bob via Slack: chose opt_drop_v1" });
      // by the time of the refresh, the daemon no longer lists it
    });
    await gotoSection(user, /Decision Inbox/);
    const gone = viewDoc();
    gone.snapshotEtag = "etag_2";
    gone.decisionInbox = [];
    daemon.setDoc(gone);
    await user.click(screen.getByRole("option", { name: /1\. Keep v1 compat/ }));
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    expect(await screen.findByText("dec_01J9X was already closed")).toBeInTheDocument();
    expect(screen.getByText("Closed by usr_bob via Slack: chose opt_drop_v1")).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("article", { name: /Keep legacy v1/ })).toBeNull()); // card gone, notice remains
    expect(screen.getByText("dec_01J9X was already closed")).toBeInTheDocument();
  });

  it("disables the other choices while a request is in flight (no double submit)", async () => {
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    const { user, daemon } = await mountApp(viewDoc());
    await gotoSection(user, /Decision Inbox/);
    // hold the POST open
    const orig = daemon.fetch.getMockImplementation()!;
    daemon.fetch.mockImplementation(async (i, init) => {
      if (init?.method === "POST") await gate;
      return orig(i, init);
    });
    await user.click(screen.getByRole("option", { name: /1\. Keep v1 compat/ }));
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    expect(screen.getByRole("option", { name: /2\. Drop v1/ })).toBeDisabled();
    release();
    await waitFor(() => expect(screen.getByRole("option", { name: /2\. Drop v1/ })).toBeEnabled());
    expect(posts(daemon)).toHaveLength(1);
  });

  it("a 401 while resolving a decision signs out and clears the stored token", async () => {
    const { user } = await mountApp(viewDoc(), (d) => {
      d.state.post = () => apiError(401, "invalid_token", "bearer token is not valid for this daemon");
    });
    await gotoSection(user, /Decision Inbox/);
    await user.click(screen.getByRole("option", { name: /1\. Keep v1 compat/ }));
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    expect(await screen.findByLabelText("Access key")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent(/rejected this token \(401\)/);
    expect(window.sessionStorage.getItem("wolong.operatorToken")).toBeNull();
  });

  it("a decision-level 403 no_authority stays signed in and renders the refusal on the card", async () => {
    const { user } = await mountApp(viewDoc(), (d) => {
      d.state.post = () => apiError(403, "no_authority", "principal has no authority over this decision");
    });
    await gotoSection(user, /Decision Inbox/);
    await user.click(screen.getByRole("option", { name: /1\. Keep v1 compat/ }));
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    const card = screen.getByRole("article", { name: /Keep legacy v1/ });
    expect(await within(card).findByText("Not permitted to resolve this decision")).toBeInTheDocument();
    expect(within(card).getByText(/no_authority/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Sign out" })).toBeInTheDocument(); // still signed in
    expect(window.sessionStorage.getItem("wolong.operatorToken")).toBe("tok-test-123");
  });
});

describe("task commands", () => {
  it.each(["pause", "resume", "archive", "unarchive", "reopen"] as const)("%s POSTs exactly {command}", async (cmd) => {
    const doc = viewDoc();
    doc.board.rows = [row({ allowedActions: [cmd] })];
    const { user, daemon } = await mountApp(doc, (d) => {
      d.state.post = () => new Response(JSON.stringify({ taskId: "task_CORE-184", command: cmd, status: "parked_waiting", lifecycleTier: "PARKED", stopState: null, leaseEpoch: 2 }), { status: 200, headers: { "Content-Type": "application/json" } });
    });
    await gotoSection(user, /Task Board/);
    await user.click(within(screen.getByRole("group", { name: "Actions for task_CORE-184" })).getByRole("button", { name: new RegExp(`^${cmd}$`, "i") }));
    await waitFor(() => expect(posts(daemon)).toHaveLength(1));
    expect(posts(daemon)[0]!.path).toBe("/v1/tasks/task_CORE-184/commands");
    expect(posts(daemon)[0]!.body).toStrictEqual({ command: cmd });
    expect(await screen.findByText(`${cmd} accepted`)).toBeInTheDocument();
  });

  it("stop asks for confirmation first, then POSTs {command:'stop'} and reports the stop state truthfully", async () => {
    const doc = viewDoc();
    doc.board.rows = [row({ allowedActions: ["stop"] })];
    const { user, daemon } = await mountApp(doc, (d) => {
      d.state.post = () => new Response(JSON.stringify({ taskId: "task_CORE-184", command: "stop", status: "active", lifecycleTier: "ACTIVE", stopState: "stop_requested", leaseEpoch: 2 }), { status: 200, headers: { "Content-Type": "application/json" } });
    });
    await gotoSection(user, /Task Board/);
    await user.click(screen.getByRole("button", { name: "Stop" }));
    expect(posts(daemon)).toHaveLength(0);
    const dlg = await screen.findByRole("dialog", { name: "Stop task_CORE-184?" });
    await user.click(within(dlg).getByRole("button", { name: "Stop task" }));
    await waitFor(() => expect(posts(daemon)).toHaveLength(1));
    expect(posts(daemon)[0]!.body).toStrictEqual({ command: "stop" });
    expect(await screen.findByText(/stop state stop_requested/)).toBeInTheDocument();
    expect(document.body.textContent).not.toMatch(/killed/i);
  });

  it("surfaces a rejected command (409) instead of swallowing it", async () => {
    const doc = viewDoc();
    doc.board.rows = [row({ allowedActions: ["pause"] })];
    const { user } = await mountApp(doc, (d) => {
      d.state.post = () => apiError(409, "invalid_transition", "task is not active");
    });
    await gotoSection(user, /Task Board/);
    await user.click(screen.getByRole("button", { name: "Pause" }));
    expect(await screen.findByText("Pause failed for task_CORE-184")).toBeInTheDocument();
    expect(screen.getByText(/task is not active \(invalid_transition\)/)).toBeInTheDocument();
  });
});

describe("host commands", () => {
  it("drain POSTs {command, reason} with a string reason", async () => {
    const { user, daemon } = await mountApp(viewDoc(), (d) => {
      d.state.post = () => new Response(JSON.stringify({ hostId: "host_mac_mini_01", command: "drain", applied: true }), { status: 200, headers: { "Content-Type": "application/json" } });
    });
    await gotoSection(user, /Hosts & Connections/);
    await user.click(screen.getByRole("button", { name: "Drain" }));
    await waitFor(() => expect(posts(daemon)).toHaveLength(1));
    expect(posts(daemon)[0]!.path).toBe("/v1/hosts/host_mac_mini_01/commands");
    expect(posts(daemon)[0]!.body).toStrictEqual({ command: "drain", reason: "" });
  });

  function partitioned() {
    const doc = viewDoc();
    doc.hosts = [host({ status: "partitioned", allowedActions: ["declare_dead", "update_quota"] })];
    return doc;
  }

  it("declare_dead needs an explicit confirmation dialog and a non-empty reason before anything is sent", async () => {
    const { user, daemon } = await mountApp(partitioned(), (d) => {
      d.state.post = () => new Response(JSON.stringify({ hostId: "host_mac_mini_01", command: "declare_dead", applied: true }), { status: 200, headers: { "Content-Type": "application/json" } });
    });
    await gotoSection(user, /Hosts & Connections/);
    await user.click(screen.getByRole("button", { name: "Declare dead" }));
    expect(posts(daemon)).toHaveLength(0); // opening the dialog sends nothing
    const dlg = await screen.findByRole("dialog", { name: /Declare mac-mini-01 dead\?/ });
    const confirm = within(dlg).getByRole("button", { name: "Declare dead" });
    expect(confirm).toBeDisabled();
    await user.type(within(dlg).getByRole("textbox", { name: /Reason/ }), "   ");
    expect(confirm).toBeDisabled(); // whitespace is not a reason
    await user.type(within(dlg).getByRole("textbox", { name: /Reason/ }), "power supply failed");
    expect(confirm).toBeEnabled();
    await user.click(confirm);
    await waitFor(() => expect(posts(daemon)).toHaveLength(1));
    expect(posts(daemon)[0]!.body).toStrictEqual({ command: "declare_dead", reason: "power supply failed" });
    expect(await screen.findByText("declare_dead applied")).toBeInTheDocument();
  });

  it("cancelling the declare_dead dialog sends nothing", async () => {
    const { user, daemon } = await mountApp(partitioned());
    await gotoSection(user, /Hosts & Connections/);
    await user.click(screen.getByRole("button", { name: "Declare dead" }));
    const dlg = await screen.findByRole("dialog");
    await user.type(within(dlg).getByRole("textbox"), "because");
    await user.click(within(dlg).getByRole("button", { name: "Cancel" }));
    expect(posts(daemon)).toHaveLength(0);
  });

  it("409 host_reachable is shown inside the dialog, which stays open for another attempt", async () => {
    const { user, daemon } = await mountApp(partitioned(), (d) => {
      d.state.post = () => apiError(409, "host_reachable", "host host_mac_mini_01 sent a heartbeat 3000ms ago (timeout 60s); it is not unreachable");
    });
    await gotoSection(user, /Hosts & Connections/);
    await user.click(screen.getByRole("button", { name: "Declare dead" }));
    const dlg = await screen.findByRole("dialog");
    await user.type(within(dlg).getByRole("textbox"), "looks down");
    await user.click(within(dlg).getByRole("button", { name: "Declare dead" }));
    expect(await within(dlg).findByRole("alert")).toHaveTextContent(/still heartbeating, so it is not unreachable and cannot be declared dead/);
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(within(dlg).getByRole("button", { name: "Declare dead" })).toBeEnabled();
    await waitFor(() => expect(daemon.callsTo("GET", "/v1/view").length).toBeGreaterThanOrEqual(2)); // view refreshed
  });

  it("409 host_dead is explained cleanly", async () => {
    const { user } = await mountApp(partitioned(), (d) => {
      d.state.post = () => apiError(409, "host_dead", "host host_mac_mini_01 was declared dead");
    });
    await gotoSection(user, /Hosts & Connections/);
    await user.click(screen.getByRole("button", { name: "Declare dead" }));
    const dlg = await screen.findByRole("dialog");
    await user.type(within(dlg).getByRole("textbox"), "x");
    await user.click(within(dlg).getByRole("button", { name: "Declare dead" }));
    expect(await within(dlg).findByRole("alert")).toHaveTextContent(/already declared dead/);
  });
});
