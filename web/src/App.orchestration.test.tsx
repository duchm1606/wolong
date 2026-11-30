import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { TailView, ViewDoc } from "./lib/types";
import { apiError, type Call, type MockDaemon } from "./test/daemon";
import { host, inboxItem, NOW, readOnlyDoc, row, tailView, viewDoc } from "./test/fixtures";
import { gotoSection, mountApp } from "./test/render";

const seats = (...s: string[]) => ({ activeSeats: s, recordedAssumptions: [], recentEvents: [] });

/** Five tasks, one per interesting stage/overlay, on two hosts. Timestamps are relative to the suite's fixed clock (NOW). */
function fleetDoc(): ViewDoc {
  const doc = viewDoc();
  const t = NOW;
  doc.board.rows = [
    row({ taskId: "task_A", title: "Scout me", status: "parked_needs_decision", writeAuthority: false, evidenceFloorStatus: "", evidenceFloor: "", topologyShape: "", waitingReason: "needs_decision", homeHostId: "host_1", leaseEpoch: 4, updatedAt: t - 65_000, allowedActions: ["decide", "stop"] }),
    row({ taskId: "task_B", title: "Build me", status: "active", writeAuthority: true, evidenceFloorStatus: "", evidenceFloor: "", topologyShape: "single_builder", waitingReason: "", homeHostId: "host_1", leaseEpoch: 1, updatedAt: t - 30_000, allowedActions: ["pause", "stop"] }),
    row({ taskId: "task_C", title: "Review me", status: "active", writeAuthority: true, evidenceFloorStatus: "pending_before_acceptance", evidenceFloor: "team_of_reviewers", topologyShape: "builder_verifier", waitingReason: "", homeHostId: "host_2", leaseEpoch: 3, updatedAt: t - 20_000, allowedActions: [] }),
    row({ taskId: "task_D", title: "Frozen one", status: "frozen_partition", writeAuthority: true, evidenceFloorStatus: "", evidenceFloor: "", topologyShape: "", waitingReason: "host_partitioned", waitDeadlineAt: t + 2 * 3_600_000, homeHostId: "host_2", leaseEpoch: 9, updatedAt: t - 10_000, allowedActions: ["stop"] }),
    row({ taskId: "task_E", title: "Shipped one", status: "done", writeAuthority: false, evidenceFloorStatus: "satisfied", waitingReason: "", homeHostId: "host_1", updatedAt: t - 5_000, allowedActions: ["archive"] }),
  ];
  doc.hosts = [host({ hostId: "host_1", label: "box-one", quotaUsed: 2, quotaLimit: 4, allowedActions: ["drain", "update_quota"] }), host({ hostId: "host_2", label: "box-two", status: "partitioned", quotaUsed: 1, quotaLimit: 2, allowedActions: [] })];
  doc.decisionInbox = [inboxItem({ taskId: "task_A" })];
  doc.details = {
    task_A: seats("scout"),
    task_B: seats("lead"),
    task_C: seats("verifier-1"),
    task_D: seats(),
    task_E: seats(),
  };
  doc.tabs = [{ id: "all", label: "All Active", count: 4 }];
  return doc;
}

const tailFor = (n: number, taskId: string): TailView => tailView({ taskId, seatId: "lead", lines: [{ at: NOW - 1000, kind: "output", text: `${taskId} line ${n}`, seq: n * 10 }] });
const tailCalls = (d: MockDaemon) => d.calls.filter((c) => /^\/v1\/tasks\/[^/]+\/tail$/.test(c.path));
const tailTask = (c: Call) => c.path.split("/")[3]!;
const card = (taskId: string) => screen.getByRole("article", { name: `Pipeline ${taskId}` });
const currentStage = (taskId: string) => within(card(taskId)).getByRole("listitem", { current: "step" });

describe("Orchestration is the landing section", () => {
  it("opens on Orchestration, with the other sections still reachable", async () => {
    const { user } = await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    expect(screen.getByRole("tab", { name: /Orchestration/ })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByTestId("orchestration")).toBeInTheDocument();
    for (const [name, probe] of [
      [/Task Board/, () => screen.getByRole("heading", { name: "Task Board" })],
      [/Decision Inbox/, () => screen.getByRole("heading", { name: "Decision Inbox" })],
      [/Hosts & Connections/, () => screen.getByRole("heading", { name: "Hosts" })],
    ] as const) {
      await gotoSection(user, name);
      expect(probe()).toBeInTheDocument();
      expect(screen.queryByTestId("orchestration")).toBeNull();
    }
    await gotoSection(user, /Stats/);
    expect(screen.getByRole("tab", { name: /Stats/ })).toHaveAttribute("aria-selected", "true");
    expect(screen.queryByTestId("orchestration")).toBeNull();
  });
});

describe("pipeline stage and overlays", () => {
  it("shows each task's stage next to its overlay, with placement and evidence facts", async () => {
    await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));

    // parked_needs_decision while a read-only scout seat runs: both are reported
    expect(currentStage("task_A")).toHaveTextContent("Scout");
    expect(currentStage("task_A")).toHaveTextContent("running");
    const a = card("task_A");
    expect(within(a).getByText(/Parked \/ Needs Decision/)).toBeInTheDocument();
    expect(within(a).getByText("home host").nextElementSibling).toHaveTextContent("host_1");
    expect(within(a).getByText("lease epoch").nextElementSibling).toHaveTextContent("4");
    expect(within(a).getByText("active seat").nextElementSibling).toHaveTextContent("scout");
    expect(within(a).getByText("active seat").nextElementSibling).toHaveTextContent("read-only");

    expect(currentStage("task_B")).toHaveTextContent("Builder [Worktree]");
    expect(currentStage("task_B")).toHaveTextContent("running");
    expect(within(card("task_B")).getByText("topology").nextElementSibling).toHaveTextContent("single builder");
    expect(within(card("task_B")).queryByText(/Parked|Blocked|Frozen|Waiting/)).toBeNull(); // no overlay on a plain active task

    expect(currentStage("task_C")).toHaveTextContent("Independent Review [Evidence Floor]");
    const c = card("task_C");
    expect(within(c).getByText("evidence floor").nextElementSibling).toHaveTextContent("team of reviewers");
    expect(within(c).getByText("floor status").nextElementSibling).toHaveTextContent("pending before acceptance");
    expect(within(c).getByText("active seat").nextElementSibling).toHaveTextContent("verifier-1");

    expect(currentStage("task_D")).toHaveTextContent("Builder [Worktree]");
    expect(currentStage("task_D")).toHaveTextContent("queued"); // write authority but no lead seat running
    const d = card("task_D");
    expect(within(d).getByText(/Frozen Partition/)).toHaveTextContent(/host partitioned/);
    expect(within(d).getByText(/Frozen Partition/)).toHaveTextContent(/TTL in 2h/);
  });

  it("lists all six stages on every card and counts tasks per stage", async () => {
    await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    const stages = within(card("task_A")).getByRole("list", { name: /Pipeline stages for task_A/ });
    expect(within(stages).getAllByRole("listitem").map((li) => li.getAttribute("data-stage-id"))).toEqual(["intake", "scout", "builder", "verify", "review", "delivery"]);
    const counts = screen.getByRole("list", { name: "Tasks per pipeline stage" });
    const n = (id: string) => counts.querySelector(`[data-stage-count="${id}"]`)!.textContent;
    expect(n("scout")).toContain("1");
    expect(n("builder")).toContain("2"); // B and D
    expect(n("review")).toContain("1");
    expect(n("delivery")).toContain("0"); // done tasks hidden by default
  });

  it("hides done tasks until asked, then puts them at Delivery/Done", async () => {
    const { user } = await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    expect(screen.queryByRole("article", { name: "Pipeline task_E" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Show done (1)" }));
    expect(currentStage("task_E")).toHaveTextContent("Delivery/Done");
  });

  it("renders blocked and waiting overlays", async () => {
    const doc = fleetDoc();
    doc.board.rows = [row({ taskId: "task_X", title: "Stuck", status: "parked_blocked", waitingReason: "ci_red", allowedActions: [] }), row({ taskId: "task_Y", title: "Idle", status: "parked_waiting", waitingReason: "quota", allowedActions: [] })];
    doc.decisionInbox = [];
    doc.details = { task_X: seats(), task_Y: seats() };
    await mountApp(doc);
    expect(within(card("task_X")).getByText(/^Blocked/)).toHaveTextContent("ci red");
    expect(within(card("task_Y")).getByText(/^Waiting/)).toHaveTextContent("quota");
  });
});

describe("agent fleet and queue", () => {
  it("renders hosts with slot utilisation and the parked / queued work", async () => {
    await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    const fleet = screen.getByText("Hosts → tasks → seats").closest(".ui-agfc") as HTMLElement;
    expect(within(fleet).getByText("box-one")).toBeInTheDocument();
    expect(within(fleet).getByText("box-two")).toBeInTheDocument();
    expect(within(fleet).getByText("2/4 seat slots")).toBeInTheDocument();
    expect(within(fleet).getByText("Online")).toBeInTheDocument();
    expect(within(fleet).getByText("Partitioned")).toBeInTheDocument();
    // the first host with work is open: its tasks and their running seats are visible
    expect(within(fleet).getByRole("button", { name: "Open Scout me" })).toBeInTheDocument();
    expect(within(fleet).getByRole("button", { name: "Open scout" })).toBeInTheDocument();
    expect(within(fleet).queryByText(/\$\d/)).toBeNull(); // the ViewDoc has no cost: none is invented

    const queue = screen.getByText("Capacity & queue").closest(".ui-agq") as HTMLElement;
    expect(within(queue).getByText("Seat slots").nextElementSibling).toHaveTextContent("3/6");
    expect(within(queue).getByText("2/4 slots")).toBeInTheDocument();
    const needs = within(queue).getByRole("region", { name: /Needs decision: 1/ });
    expect(within(needs).getByRole("button", { name: "Open Scout me" })).toBeInTheDocument();
    expect(within(queue).getByRole("region", { name: /Frozen partition: 1/ })).toBeInTheDocument();
  });

  it("shows live elapsed timers that keep counting", async () => {
    await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    const timer = within(card("task_A")).getByTestId("live-elapsed");
    expect(timer).toHaveTextContent("1m 5s");
    const clock = within(screen.getByTestId("monitor-task_A")).getByTestId("monitor-clock");
    expect(clock).toHaveTextContent("1:05");
    vi.setSystemTime(NOW + 10_000); // only Date is faked: the components' own 1s intervals pick the new time up
    await waitFor(() => expect(timer).toHaveTextContent("1m 15s"), { timeout: 3000 });
    await waitFor(() => expect(clock).toHaveTextContent("1:15"), { timeout: 3000 });
    expect(within(screen.getByTestId("monitor-task_A")).getByText("Working").parentElement).toHaveTextContent(/Working\s*\d+[ms]/);
  });

  it("drills down from a pipeline title, a fleet task, a fleet seat and a queue chip into the full TaskDetail / tail", async () => {
    const { user } = await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    expect(screen.queryByTestId("task-detail")).toBeNull();

    await user.click(within(card("task_B")).getByRole("button", { name: "Open Build me" }));
    expect(await screen.findByRole("region", { name: "Task task_B" })).toBeInTheDocument();
    expect(await within(screen.getByTestId("task-detail")).findByTestId("tail-lines")).toBeInTheDocument();

    const fleet = screen.getByText("Hosts → tasks → seats").closest(".ui-agfc") as HTMLElement;
    await user.click(within(fleet).getByRole("button", { name: "Open Scout me" }));
    expect(await screen.findByRole("region", { name: "Task task_A" })).toBeInTheDocument();
    await user.click(within(fleet).getByRole("button", { name: "Open scout" }));
    expect(screen.getByRole("region", { name: "Task task_A" })).toBeInTheDocument();

    const queue = screen.getByText("Capacity & queue").closest(".ui-agq") as HTMLElement;
    await user.click(within(queue).getByRole("button", { name: "Open Frozen one" }));
    expect(await screen.findByRole("region", { name: "Task task_D" })).toBeInTheDocument();
    expect(await within(screen.getByTestId("task-detail")).findByText("task_D line 1")).toBeInTheDocument();
  });

  it("task controls follow allowedActions on the pipeline cards and monitors", async () => {
    await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    const buttons = (g: HTMLElement) => within(g).getAllByRole("button").map((b) => b.textContent);
    expect(buttons(within(card("task_B")).getByRole("group", { name: "Actions for task_B" }))).toEqual(["Pause", "Stop"]);
    expect(buttons(within(card("task_A")).getByRole("group", { name: "Actions for task_A" }))).toEqual(["Decide", "Stop"]);
    expect(within(card("task_C")).queryByRole("group", { name: /Actions for/ })).toBeNull(); // nothing offered
    expect(document.body.textContent).not.toMatch(/update_quota|update quota/i);
    expect(screen.queryByRole("button", { name: /quota|drain|declare/i })).toBeNull(); // host commands live on the Hosts tab only
  });

  it("a read-only service principal sees the picture with no command controls at all", async () => {
    const doc = fleetDoc();
    doc.principal = { principalId: "svc_dash", principalKind: "service", roles: [], projectScopes: ["proj_core_app"] };
    doc.board.rows = doc.board.rows.map((r) => ({ ...r, allowedActions: [] }));
    doc.decisionInbox = doc.decisionInbox.map((i) => ({ ...i, allowedActions: [] }));
    doc.hosts = doc.hosts.map((h) => ({ ...h, allowedActions: [] }));
    await mountApp(doc, (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    expect(screen.queryAllByRole("group", { name: /Actions for/ })).toHaveLength(0);
    for (const name of ["Pause", "Resume", "Stop", "Decide", "Archive", "Reopen", "Drain"]) expect(screen.queryByRole("button", { name })).toBeNull();
    expect(screen.getByText("Scout me", { selector: "button" })).toBeInTheDocument(); // still readable and drillable
  });
});

describe("live TailView previews are bounded", () => {
  it("polls only tasks with an active seat, once each, with the bearer token through the client", async () => {
    const { daemon } = await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    await waitFor(() => expect(new Set(tailCalls(daemon).map(tailTask))).toEqual(new Set(["task_A", "task_B", "task_C"])));
    // task_D (no seat) and task_E (done) are shown but never polled
    expect(tailCalls(daemon).map(tailTask)).not.toContain("task_D");
    expect(tailCalls(daemon).map(tailTask)).not.toContain("task_E");
    expect(tailCalls(daemon).every((c) => c.headers.get("Authorization") === "Bearer tok-test-123")).toBe(true);
    const mon = screen.getByTestId("monitor-task_B");
    expect(await within(mon).findByText("task_B line 1")).toBeInTheDocument();
    expect(within(mon).getByText(/Curated seat activity — untrusted external text/)).toBeInTheDocument();
  });

  it("never previews more than 6 tasks however many hold a seat", async () => {
    const doc = fleetDoc();
    doc.board.rows = Array.from({ length: 10 }, (_, i) => row({ taskId: `t${i}`, title: `Task ${i}`, status: "active", updatedAt: NOW - (10 - i) * 1000, allowedActions: [], writeAuthority: true }));
    doc.decisionInbox = [];
    doc.details = Object.fromEntries(doc.board.rows.map((r) => [r.taskId, seats("lead")]));
    const { daemon } = await mountApp(doc, (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    await waitFor(() => expect(new Set(tailCalls(daemon).map(tailTask)).size).toBe(6));
    expect(new Set(tailCalls(daemon).map(tailTask))).toEqual(new Set(["t9", "t8", "t7", "t6", "t5", "t4"])); // most recently updated
    expect(document.querySelectorAll('[data-testid^="monitor-t"]')).toHaveLength(6);
  });

  it("follows with afterSeq on the next poll", async () => {
    const doc = fleetDoc();
    doc.board.rows = [doc.board.rows[1]!];
    doc.decisionInbox = [];
    const { daemon } = await mountApp(doc, (d) => {
      d.state.tail = (c) => {
        const after = new URL(c.path + c.search, "http://x").searchParams.get("afterSeq");
        return after === null ? tailView({ taskId: "task_B", lines: [{ at: 1, kind: "output", text: "first", seq: 7 }] }) : tailView({ taskId: "task_B", lines: [{ at: 2, kind: "output", text: `second after=${after}`, seq: 8 }] });
      };
    });
    const mon = screen.getByTestId("monitor-task_B");
    expect(await within(mon).findByText("first")).toBeInTheDocument();
    expect(await within(mon).findByText("second after=7", {}, { timeout: 6000 })).toBeInTheDocument();
    expect(within(mon).getByText("first")).toBeInTheDocument(); // merged, not replaced
    expect(tailCalls(daemon).map((c) => c.search)).toEqual(["", "?afterSeq=7"]);
  }, 10_000);

  it("switching tab aborts every preview request; signing out does too", async () => {
    const { daemon, user } = await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    await waitFor(() => expect(tailCalls(daemon)).toHaveLength(3));
    expect(tailCalls(daemon).every((c) => c.signal?.aborted === false)).toBe(true);
    await gotoSection(user, /Task Board/);
    expect(tailCalls(daemon).every((c) => c.signal?.aborted === true)).toBe(true);
    expect(screen.queryByTestId("monitor-task_B")).toBeNull();

    await gotoSection(user, /Orchestration/);
    await waitFor(() => expect(tailCalls(daemon)).toHaveLength(6));
    const fresh = tailCalls(daemon).slice(3);
    expect(fresh.every((c) => c.signal?.aborted === false)).toBe(true);
    await user.click(screen.getByRole("button", { name: "Sign out" }));
    expect(await screen.findByLabelText("Operator token")).toBeInTheDocument();
    expect(fresh.every((c) => c.signal?.aborted === true)).toBe(true);
  });
});

describe("auth errors from preview polls go through the client", () => {
  it("a 401 on a preview poll signs out and clears the stored token", async () => {
    await mountApp(fleetDoc(), (d) => (d.state.tail = () => apiError(401, "invalid_token", "bearer token is not valid for this daemon")));
    expect(await screen.findByLabelText("Operator token")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent(/rejected this token \(401\)/);
    expect(window.sessionStorage.getItem("wolong.operatorToken")).toBeNull();
  });

  it("a credential-level 403 (unknown_principal) signs out everywhere", async () => {
    await mountApp(fleetDoc(), (d) => (d.state.tail = () => apiError(403, "unknown_principal", "authenticated principal is not known to the ledger")));
    expect(await screen.findByLabelText("Operator token")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent(/refused this token \(403\)/);
    expect(window.sessionStorage.getItem("wolong.operatorToken")).toBeNull();
  });

  it("a resource-level 403 (no_authority) stays local: signed in, the monitor says so, the rest renders", async () => {
    await mountApp(fleetDoc(), (d) => (d.state.tail = () => apiError(403, "no_authority", "principal has no authority over this task")));
    const mon = await screen.findByTestId("monitor-task_B");
    expect(await within(mon).findByText(/Tail unavailable/)).toHaveTextContent(/no_authority/);
    expect(screen.getByLabelText("Signed in principal")).toHaveTextContent("usr_alice");
    expect(window.sessionStorage.getItem("wolong.operatorToken")).toBe("tok-test-123");
    expect(card("task_A")).toBeInTheDocument();
  });
});

describe("inline decisions", () => {
  const resolved = () => new Response(JSON.stringify({ outcome: "resolved", decisionId: "dec_01J9X", revision: 4, choiceId: "opt_drop_v1" }), { status: 200, headers: { "Content-Type": "application/json" } });
  const posts = (d: MockDaemon) => d.calls.filter((c) => c.method === "POST");
  const decisions = () => screen.getByTestId("inline-decisions");

  it("resolves in place with exactly {expectedDecisionRevision, choiceId}", async () => {
    const { user, daemon } = await mountApp(fleetDoc(), (d) => {
      d.state.tail = (c) => tailFor(1, tailTask(c));
      d.state.post = resolved;
    });
    expect(within(decisions()).getByText("Keep legacy v1 webhook payload compatibility?")).toBeInTheDocument();
    await user.click(within(decisions()).getByRole("option", { name: /2\. Drop v1, update failing tests/ }));
    await waitFor(() => expect(posts(daemon)).toHaveLength(1));
    const call = posts(daemon)[0]!;
    expect(call.path).toBe("/v1/decisions/dec_01J9X/resolve");
    expect(call.body).toStrictEqual({ expectedDecisionRevision: 3, choiceId: "opt_drop_v1" });
    expect(call.headers.get("Authorization")).toBe("Bearer tok-test-123");
    expect(await screen.findByText("Resolved dec_01J9X")).toBeInTheDocument();
    await waitFor(() => expect(daemon.callsTo("GET", "/v1/view").length).toBeGreaterThanOrEqual(2));
  });

  it("digit shortcuts only move the selection; they never resolve", async () => {
    const { user, daemon } = await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    const first = within(decisions()).getByRole("option", { name: /1\. Keep v1 compat/ });
    first.focus();
    await user.keyboard("2");
    expect(within(decisions()).getByRole("option", { name: /2\. Drop v1/ })).toHaveFocus();
    expect(posts(daemon)).toHaveLength(0);
  });

  it("409 stale_revision keeps the card visible with an explanation and refreshes the view", async () => {
    const { user, daemon } = await mountApp(fleetDoc(), (d) => {
      d.state.tail = (c) => tailFor(1, tailTask(c));
      d.state.post = () => apiError(409, "stale_revision", "decision is at revision 4, expected 3");
    });
    const before = daemon.callsTo("GET", "/v1/view").length;
    await user.click(within(decisions()).getByRole("option", { name: /1\. Keep v1 compat/ }));
    expect(await within(decisions()).findByText("This decision changed while you were looking at it")).toBeInTheDocument();
    expect(within(decisions()).getByText(/Nothing was recorded/)).toBeInTheDocument();
    expect(within(decisions()).getByRole("option", { name: /1\. Keep v1 compat/ })).toBeEnabled(); // can choose again
    await waitFor(() => expect(daemon.callsTo("GET", "/v1/view").length).toBeGreaterThan(before));
  });

  it("409 decision_closed shows the server's reply and keeps showing it after the decision leaves the inbox", async () => {
    const { user, daemon } = await mountApp(fleetDoc(), (d) => {
      d.state.tail = (c) => tailFor(1, tailTask(c));
      d.state.post = () => apiError(409, "decision_closed", "decision already closed", { outcome: "closed", decisionId: "dec_01J9X", reply: "Closed by usr_bob via Slack: chose opt_drop_v1" });
    });
    const gone = fleetDoc();
    gone.snapshotEtag = "etag_2";
    gone.decisionInbox = [];
    daemon.setDoc(gone);
    await user.click(within(decisions()).getByRole("option", { name: /1\. Keep v1 compat/ }));
    expect(await screen.findByText("dec_01J9X was already closed")).toBeInTheDocument();
    expect(screen.getAllByText("Closed by usr_bob via Slack: chose opt_drop_v1").length).toBeGreaterThan(0);
    await waitFor(() => expect(screen.queryByTestId("inline-decisions")).toBeNull()); // card gone, notice remains
    expect(screen.getByText("dec_01J9X was already closed")).toBeInTheDocument();
  });

  it("a decision-level 403 stays signed in and renders the refusal on the card", async () => {
    const { user } = await mountApp(fleetDoc(), (d) => {
      d.state.tail = (c) => tailFor(1, tailTask(c));
      d.state.post = () => apiError(403, "no_authority", "principal has no authority over this decision");
    });
    await user.click(within(decisions()).getByRole("option", { name: /1\. Keep v1 compat/ }));
    expect(await within(decisions()).findByText("Not permitted to resolve this decision")).toBeInTheDocument();
    expect(screen.getByLabelText("Signed in principal")).toHaveTextContent("usr_alice");
    expect(window.sessionStorage.getItem("wolong.operatorToken")).toBe("tok-test-123");
  });

  it("a 401 while resolving signs out", async () => {
    const { user } = await mountApp(fleetDoc(), (d) => {
      d.state.tail = (c) => tailFor(1, tailTask(c));
      d.state.post = () => apiError(401, "invalid_token", "bearer token is not valid for this daemon");
    });
    await user.click(within(decisions()).getByRole("option", { name: /1\. Keep v1 compat/ }));
    expect(await screen.findByLabelText("Operator token")).toBeInTheDocument();
    expect(window.sessionStorage.getItem("wolong.operatorToken")).toBeNull();
  });

  it("disables every choice while a request is in flight (no double submit)", async () => {
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    const { user, daemon } = await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    const orig = daemon.fetch.getMockImplementation()!;
    daemon.fetch.mockImplementation(async (i, init) => {
      if (init?.method === "POST") await gate;
      return orig(i, init);
    });
    await user.click(within(decisions()).getByRole("option", { name: /1\. Keep v1 compat/ }));
    expect(within(decisions()).getByRole("option", { name: /2\. Drop v1/ })).toBeDisabled();
    release();
    await waitFor(() => expect(within(decisions()).getByRole("option", { name: /2\. Drop v1/ })).toBeEnabled());
    expect(posts(daemon)).toHaveLength(1);
  });

  it("an irreversible / policy-loosening decision gets the risk-framed approval card and resolves the same way", async () => {
    const doc = fleetDoc();
    doc.decisionInbox = [inboxItem({ authorityTier: "irreversible", summary: "Force-push to main?", choices: [{ choiceId: "c_yes", label: "Approve push" }, { choiceId: "c_no", label: "Deny push" }], defaultChoiceId: "c_no" })];
    const { user, daemon } = await mountApp(doc, (d) => {
      d.state.tail = (c) => tailFor(1, tailTask(c));
      d.state.post = resolved;
    });
    const group = within(decisions()).getByRole("group", { name: "Force-push to main?" });
    expect(within(group).getByText("High")).toBeInTheDocument();
    expect(within(group).getByRole("button", { name: "Deny push" })).toHaveClass("ui-apc__btn--primary"); // the daemon's default
    await user.keyboard("{Escape}");
    expect(posts(daemon)).toHaveLength(0); // no keyboard auto-deny
    await user.click(within(group).getByRole("button", { name: "Approve push" }));
    await waitFor(() => expect(posts(daemon)).toHaveLength(1));
    expect(posts(daemon)[0]!.body).toStrictEqual({ expectedDecisionRevision: 3, choiceId: "c_yes" });
  });

  it("a principal without resolve_decision sees the choices as inert text, in both card kinds", async () => {
    const doc = readOnlyDoc();
    doc.decisionInbox = [inboxItem({ allowedActions: [] }), inboxItem({ decisionId: "dec_hi", authorityTier: "policy_loosen", summary: "Loosen the policy?", allowedActions: [] })];
    const { daemon } = await mountApp(doc, (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    const box = decisions();
    expect(within(box).queryByRole("option")).toBeNull();
    const routine = box.querySelector(".ui-dcc") as HTMLElement;
    expect(within(routine).getByText(/1\. Keep v1 compat/)).toBeInTheDocument();
    expect(within(routine).getByText(/2\. Drop v1, update failing tests/)).toBeInTheDocument();
    expect(within(routine).getByText("Default")).toBeInTheDocument();
    const approval = within(box).getByRole("group", { name: "Loosen the policy?" });
    expect(within(approval).queryAllByRole("button")).toHaveLength(1); // the task link, no choice
    expect(within(approval).getByText(/1\. Keep v1 compat/)).toBeInTheDocument();
    expect(posts(daemon)).toHaveLength(0);
  });

  it("a decision the principal may not rule on stays inert beside one it may", async () => {
    const doc = fleetDoc();
    doc.decisionInbox = [inboxItem(), inboxItem({ decisionId: "dec_other", summary: "Other project call", allowedActions: [] })];
    const { user } = await mountApp(doc, (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    expect(within(decisions()).getAllByRole("option").length).toBeGreaterThan(0);
    await user.click(within(decisions()).getByRole("button", { name: "Next decision" }));
    expect(within(decisions()).getByText("Other project call")).toBeInTheDocument();
    expect(within(decisions()).queryByRole("option")).toBeNull();
  });
});

describe("Task Board section badge (carried P3)", () => {
  it("counts active / non-done rows, like the board's default view and the server's All Active tab", async () => {
    const doc = fleetDoc(); // 5 rows, 1 done
    expect(doc.board.rows).toHaveLength(5);
    const { user } = await mountApp(doc, (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    const tab = screen.getByRole("tab", { name: /Task Board/ });
    expect(tab).toHaveTextContent(/Task Board\s*4$/);
    expect(tab).not.toHaveTextContent(/5/);

    await gotoSection(user, /Task Board/);
    const all = screen.getByRole("radio", { name: /All Active/ });
    expect(all).toHaveTextContent(/4$/); // server tab
    expect(screen.getByRole("heading", { name: "Task Board" }).parentElement).toHaveTextContent(/4/); // visible rows
    await user.click(screen.getByRole("button", { name: "Show done (1)" }));
    expect(tab).toHaveTextContent(/Task Board\s*4$/); // showing done rows does not change the section badge
  });
});
