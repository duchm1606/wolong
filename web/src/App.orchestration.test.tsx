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
const inbox = () => screen.getByTestId("task-inbox");
const taskRow = (taskId: string) => inbox().querySelector<HTMLElement>(`li[data-id="${taskId}"]`)!;
const lane = (name: string) => within(inbox()).getByRole("region", { name });
const laneIds = (name: string) => [...lane(name).querySelectorAll("li[data-id]")].map((li) => li.getAttribute("data-id"));
const fleetOf = () => screen.getByText("Hosts and their seats").closest(".ui-agfc") as HTMLElement;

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

describe("task list: one row per task, grouped by who moves next", () => {
  it("puts each task in its lane and says where it stands", async () => {
    await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    expect(laneIds("Needs you")).toEqual(["task_D"]);
    expect(laneIds("Running").sort()).toEqual(["task_B", "task_C"]);

    // task_A waits on a ruling: it is shown once, as its decision card under the name the operator knows it by
    expect(taskRow("task_A")).toBeNull();
    const ruling = within(screen.getByTestId("decisions")).getByRole("article", { name: /Keep legacy v1/ });
    expect(within(ruling).getByRole("button", { name: "Open task task_A" })).toHaveTextContent("Scout me");
    // the line under the title says where the task is; the status word says what state it is in, once
    expect(taskRow("task_B")).toHaveTextContent("Build, step 3 of 6 · on host_1 · 1 seat");
    expect(taskRow("task_B")).toHaveTextContent(/Running ·/);
    expect(taskRow("task_C")).toHaveTextContent("Review, step 5 of 6 · on host_2 · 1 seat");
    expect(taskRow("task_D")).toHaveTextContent("Build, step 3 of 6 · on host_2");
    expect(taskRow("task_D")).toHaveTextContent("Frozen");
    expect(taskRow("task_D")).not.toHaveTextContent(/seat|Failed/); // no seat runs there, and the upstream word is gone
  });

  it("hides done tasks until asked, then lists them as delivered", async () => {
    const { user } = await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    expect(taskRow("task_E")).toBeNull();
    expect(within(inbox()).queryByRole("region", { name: "Done" })).toBeNull();
    const fold = screen.getByRole("button", { name: /^Done/ });
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(fold).toHaveTextContent(/1$/);
    await user.click(fold);
    expect(fold).toHaveAttribute("aria-expanded", "true");
    const done = screen.getByTestId("done-tasks");
    expect([...done.querySelectorAll("li[data-id]")].map((li) => li.getAttribute("data-id"))).toEqual(["task_E"]);
    expect(done.querySelector('li[data-id="task_E"]')).toHaveTextContent("Delivered");
    // The fold sits above the group it opens, so closing it never means scrolling past the list.
    expect(fold.compareDocumentPosition(done) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    await user.click(fold);
    expect(screen.queryByTestId("done-tasks")).toBeNull();
  });

  it("counts filter matches inside the folded Done group", async () => {
    const { user } = await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    await user.type(screen.getByRole("textbox", { name: "Filter tasks" }), "no-such-task");
    expect(screen.getByRole("button", { name: /^Done/ })).toHaveTextContent(/0$/);
    await user.clear(screen.getByRole("textbox", { name: "Filter tasks" }));
    await user.type(screen.getByRole("textbox", { name: "Filter tasks" }), "task_E");
    expect(screen.getByRole("button", { name: /^Done/ })).toHaveTextContent(/1$/);
  });

  it("says why a task is blocked or waiting", async () => {
    const doc = fleetDoc();
    doc.board.rows = [row({ taskId: "task_X", title: "Stuck", status: "parked_blocked", waitingReason: "ci_red", allowedActions: [] }), row({ taskId: "task_Y", title: "Idle", status: "parked_waiting", waitingReason: "quota", allowedActions: [] })];
    doc.decisionInbox = [];
    doc.details = { task_X: seats(), task_Y: seats() };
    await mountApp(doc);
    expect(laneIds("Needs you")).toEqual(["task_X"]);
    expect(taskRow("task_X")).toHaveTextContent("Blocked");
    expect(taskRow("task_X")).not.toHaveTextContent("Failed");
    expect(taskRow("task_Y")).toHaveTextContent(/step \d of 6 .*waiting for quota/);
    expect(taskRow("task_Y")).toHaveTextContent(/Waiting ·/);
  });

  it("a row unfolds to the task id and the latest ledger events, in words", async () => {
    const doc = fleetDoc();
    doc.details.task_B = { activeSeats: ["lead"], recordedAssumptions: [], recentEvents: [{ seq: 7, kind: "task.facts_recorded", at: NOW - 5000, summary: "ignored free text" }] };
    const { user } = await mountApp(doc, (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    await user.click(within(taskRow("task_B")).getByRole("button", { expanded: false }));
    expect(taskRow("task_B")).toHaveTextContent("Task facts recorded");
    expect(taskRow("task_B")).toHaveTextContent("#7");
    expect(taskRow("task_B")).not.toHaveTextContent("ignored free text");
  });
});

describe("running now: fleet and live monitors", () => {
  it("shows every host with its slots, and under it only the tasks that hold a seat", async () => {
    await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    const fleet = fleetOf();
    expect(within(fleet).getByText("box-one")).toBeInTheDocument();
    expect(within(fleet).getByText("box-two")).toBeInTheDocument();
    expect(within(fleet).getByText("2/4 seat slots")).toBeInTheDocument();
    expect(within(fleet).getByText("Online")).toBeInTheDocument();
    expect(within(fleet).getByText("Partitioned")).toBeInTheDocument();
    // the first host with work is open: its seated tasks and their seats are visible
    expect(within(fleet).getByRole("button", { name: "Open Scout me" })).toBeInTheDocument();
    expect(within(fleet).getByRole("button", { name: "Open scout" })).toBeInTheDocument();
    expect(within(fleet).queryByRole("button", { name: "Open Frozen one" })).toBeNull(); // parked, no seat: it is in the task list, not here
    expect(within(fleet).queryByText(/\$\d/)).toBeNull(); // the ViewDoc has no cost: none is invented
  });

  it("says in one line when nothing is running, instead of drawing an empty fleet", async () => {
    const doc = fleetDoc();
    doc.details = Object.fromEntries(Object.keys(doc.details).map((k) => [k, seats()]));
    await mountApp(doc);
    expect(screen.getByTestId("nothing-running")).toHaveTextContent("No seat is running. 2 hosts online, 3 of 6 seat slots in use.");
    expect(screen.queryByText("Hosts and their seats")).toBeNull();
    expect(document.querySelector('[data-testid^="monitor-"]')).toBeNull();
  });

  it("shows live elapsed timers that keep counting", async () => {
    await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    expect(taskRow("task_B")).toHaveTextContent("30s");
    const clock = within(screen.getByTestId("monitor-task_A")).getByTestId("monitor-clock");
    expect(clock).toHaveTextContent("1:05");
    vi.setSystemTime(NOW + 10_000); // only Date is faked: the components' own 1s intervals pick the new time up
    await waitFor(() => expect(taskRow("task_B")).toHaveTextContent("40s"), { timeout: 3000 });
    await waitFor(() => expect(clock).toHaveTextContent("1:15"), { timeout: 3000 });
    expect(within(screen.getByTestId("monitor-task_A")).getByText("Working").parentElement).toHaveTextContent(/Working\s*\d+[ms]/);
  });

  it("drills down from a task row, a fleet task and a fleet seat into the full TaskDetail / tail", async () => {
    const { user } = await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    expect(screen.queryByTestId("task-detail")).toBeNull();

    await user.click(within(taskRow("task_B")).getByRole("button", { expanded: false }));
    await user.click(within(taskRow("task_B")).getByRole("button", { name: "Open detail" }));
    expect(await screen.findByRole("region", { name: "Task task_B" })).toBeInTheDocument();
    expect(await within(screen.getByTestId("task-detail")).findByTestId("tail-lines")).toBeInTheDocument();

    await user.click(within(fleetOf()).getByRole("button", { name: "Open Scout me" }));
    expect(await screen.findByRole("region", { name: "Task task_A" })).toBeInTheDocument();
    await user.click(within(fleetOf()).getByRole("button", { name: "Open scout" }));
    expect(screen.getByRole("region", { name: "Task task_A" })).toBeInTheDocument();

    await user.click(within(taskRow("task_D")).getByRole("button", { expanded: false }));
    await user.click(within(taskRow("task_D")).getByRole("button", { name: "Open detail" }));
    expect(await screen.findByRole("region", { name: "Task task_D" })).toBeInTheDocument();
    expect(await within(screen.getByTestId("task-detail")).findByText("task_D line 1")).toBeInTheDocument();
  });

  it("Decide on a row whose decision is not in this principal's inbox opens the task; it never rules", async () => {
    const doc = fleetDoc();
    doc.decisionInbox = []; // task_A may be decided, but its decision is not visible here, so it stays a row
    const { user, daemon } = await mountApp(doc, (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    await user.click(within(taskRow("task_A")).getByRole("button", { expanded: false }));
    await user.click(within(taskRow("task_A")).getByRole("button", { name: "Decide" }));
    expect(await screen.findByRole("region", { name: "Task task_A" })).toBeInTheDocument();
    expect(daemon.calls.filter((c) => c.method === "POST")).toHaveLength(0);
  });

  it("offers Decide only on a task the daemon lets you decide, and says when a blocked task was aborted", async () => {
    const doc = fleetDoc();
    doc.board.rows = [
      row({ taskId: "task_X", title: "Still blocked", status: "parked_blocked", waitingReason: "needs_decision", allowedActions: ["decide", "stop"] }),
      row({ taskId: "task_Z", title: "Aborted one", status: "parked_blocked", waitingReason: "", allowedActions: ["archive", "stop"] }),
    ];
    doc.decisionInbox = []; // neither decision is in this inbox, so both stay rows
    doc.details = { task_X: seats(), task_Z: { activeSeats: [], recordedAssumptions: [], recentEvents: [{ seq: 8, kind: "decision.closed", at: NOW - 2000, summary: "" }, { seq: 9, kind: "task.aborted", at: NOW - 1000, summary: "" }] } };
    const { user } = await mountApp(doc);
    for (const id of ["task_X", "task_Z"]) await user.click(within(taskRow(id)).getByRole("button", { expanded: false }));
    expect(within(taskRow("task_X")).getByRole("button", { name: "Decide" })).toBeInTheDocument();
    expect(taskRow("task_X")).toHaveTextContent("Blocked");
    expect(within(taskRow("task_Z")).queryByRole("button", { name: "Decide" })).toBeNull();
    expect(within(taskRow("task_Z")).getByRole("button", { name: "Open detail" })).toBeInTheDocument();
    expect(taskRow("task_Z")).toHaveTextContent(/step \d of 6 .*ready to archive/);
    expect(taskRow("task_Z")).toHaveTextContent("Aborted");
    expect(taskRow("task_Z")).not.toHaveTextContent(/Blocked|Failed/);
  });

  it("task controls follow allowedActions on the live monitors", async () => {
    await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    const buttons = (g: HTMLElement) => within(g).getAllByRole("button").map((b) => b.textContent);
    const monitor = (id: string) => screen.getByTestId(`monitor-${id}`);
    expect(buttons(within(monitor("task_B")).getByRole("group", { name: "Actions for task_B" }))).toEqual(["Pause", "Stop"]);
    expect(buttons(within(monitor("task_A")).getByRole("group", { name: "Actions for task_A" }))).toEqual(["Decide", "Stop"]);
    expect(within(monitor("task_C")).queryByRole("group", { name: /Actions for/ })).toBeNull(); // nothing offered
    expect(document.body.textContent).not.toMatch(/update_quota|update quota/i);
    expect(screen.queryByRole("button", { name: /quota|drain|declare/i })).toBeNull(); // host commands live on the Hosts tab only
  });

  it("a read-only service principal sees the picture with no command controls at all", async () => {
    const doc = fleetDoc();
    doc.principal = { principalId: "svc_dash", principalKind: "service", roles: [], projectScopes: ["proj_core_app"] };
    doc.board.rows = doc.board.rows.map((r) => ({ ...r, allowedActions: [] }));
    doc.decisionInbox = doc.decisionInbox.map((i) => ({ ...i, allowedActions: [] }));
    doc.hosts = doc.hosts.map((h) => ({ ...h, allowedActions: [] }));
    const { user } = await mountApp(doc, (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    await user.click(within(taskRow("task_D")).getByRole("button", { expanded: false }));
    expect(screen.queryAllByRole("group", { name: /Actions for/ })).toHaveLength(0);
    for (const name of ["Pause", "Resume", "Stop", "Decide", "Approve", "Reject", "Retry", "Archive", "Reopen", "Drain"]) expect(screen.queryByRole("button", { name })).toBeNull();
    expect(within(taskRow("task_D")).getByRole("button", { name: "Open detail" })).toBeInTheDocument(); // still readable and drillable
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
    expect(within(mon).getByText(/Curated seat activity, untrusted external text/)).toBeInTheDocument();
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
    expect(await screen.findByLabelText("Access key")).toBeInTheDocument();
    expect(fresh.every((c) => c.signal?.aborted === true)).toBe(true);
  });
});

describe("auth errors from preview polls go through the client", () => {
  it("a 401 on a preview poll signs out and clears the stored token", async () => {
    await mountApp(fleetDoc(), (d) => (d.state.tail = () => apiError(401, "invalid_token", "bearer token is not valid for this daemon")));
    expect(await screen.findByLabelText("Access key")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent(/rejected this token \(401\)/);
    expect(window.sessionStorage.getItem("wolong.operatorToken")).toBeNull();
  });

  it("a credential-level 403 (unknown_principal) signs out everywhere", async () => {
    await mountApp(fleetDoc(), (d) => (d.state.tail = () => apiError(403, "unknown_principal", "authenticated principal is not known to the ledger")));
    expect(await screen.findByLabelText("Access key")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent(/refused this token \(403\)/);
    expect(window.sessionStorage.getItem("wolong.operatorToken")).toBeNull();
  });

  it("a resource-level 403 (no_authority) stays local: signed in, the monitor says so, the rest renders", async () => {
    await mountApp(fleetDoc(), (d) => (d.state.tail = () => apiError(403, "no_authority", "principal has no authority over this task")));
    const mon = await screen.findByTestId("monitor-task_B");
    expect(await within(mon).findByText(/Tail unavailable/)).toHaveTextContent(/no_authority/);
    expect(screen.getByRole("button", { name: "Sign out" })).toBeInTheDocument(); // still signed in
    expect(window.sessionStorage.getItem("wolong.operatorToken")).toBe("tok-test-123");
    expect(taskRow("task_D")).toBeInTheDocument();
  });
});

describe("inline decisions", () => {
  const resolved = () => new Response(JSON.stringify({ outcome: "resolved", decisionId: "dec_01J9X", revision: 4, choiceId: "opt_drop_v1" }), { status: 200, headers: { "Content-Type": "application/json" } });
  const posts = (d: MockDaemon) => d.calls.filter((c) => c.method === "POST");
  const decisions = () => screen.getByTestId("decisions");

  it("resolves in place with exactly {expectedDecisionRevision, choiceId}", async () => {
    const { user, daemon } = await mountApp(fleetDoc(), (d) => {
      d.state.tail = (c) => tailFor(1, tailTask(c));
      d.state.post = resolved;
    });
    expect(within(decisions()).getByText("Keep legacy v1 webhook payload compatibility?")).toBeInTheDocument();
    await user.click(within(decisions()).getByRole("option", { name: /2\. Drop v1, update failing tests/ }));
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(posts(daemon)).toHaveLength(1));
    const call = posts(daemon)[0]!;
    expect(call.path).toBe("/v1/decisions/dec_01J9X/resolve");
    expect(call.body).toStrictEqual({ expectedDecisionRevision: 3, choiceId: "opt_drop_v1" });
    expect(call.headers.get("Authorization")).toBe("Bearer tok-test-123");
    expect(await screen.findByText("Resolved dec_01J9X")).toBeInTheDocument();
    await waitFor(() => expect(daemon.callsTo("GET", "/v1/view").length).toBeGreaterThanOrEqual(2));
  });

  it("choosing an option only stages it: Cancel sends nothing, Confirm takes focus so Enter rules", async () => {
    const { user, daemon } = await mountApp(fleetDoc(), (d) => {
      d.state.tail = (c) => tailFor(1, tailTask(c));
      d.state.post = resolved;
    });
    await user.click(within(decisions()).getByRole("option", { name: /2\. Drop v1/ }));
    const bar = within(decisions()).getByRole("group", { name: "Confirm the ruling for dec_01J9X" });
    expect(bar).toHaveTextContent("Rule 2. Drop v1, update failing tests? This cannot be undone.");
    expect(posts(daemon)).toHaveLength(0);
    await user.click(within(bar).getByRole("button", { name: "Cancel" }));
    expect(within(decisions()).queryByRole("group", { name: /Confirm the ruling/ })).toBeNull();
    expect(posts(daemon)).toHaveLength(0);

    await user.click(within(decisions()).getByRole("option", { name: /1\. Keep v1 compat/ }));
    expect(within(decisions()).getByRole("button", { name: "Confirm" })).toHaveFocus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(posts(daemon)).toHaveLength(1));
    expect(posts(daemon)[0]!.body).toStrictEqual({ expectedDecisionRevision: 3, choiceId: "opt_keep_compat" });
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
    await user.click(screen.getByRole("button", { name: "Confirm" }));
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
    await user.click(screen.getByRole("button", { name: "Confirm" }));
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
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    expect(await within(decisions()).findByText("Not permitted to resolve this decision")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Sign out" })).toBeInTheDocument(); // still signed in
    expect(window.sessionStorage.getItem("wolong.operatorToken")).toBe("tok-test-123");
  });

  it("a 401 while resolving signs out", async () => {
    const { user } = await mountApp(fleetDoc(), (d) => {
      d.state.tail = (c) => tailFor(1, tailTask(c));
      d.state.post = () => apiError(401, "invalid_token", "bearer token is not valid for this daemon");
    });
    await user.click(within(decisions()).getByRole("option", { name: /1\. Keep v1 compat/ }));
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    expect(await screen.findByLabelText("Access key")).toBeInTheDocument();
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
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    expect(within(decisions()).getByRole("option", { name: /2\. Drop v1/ })).toBeDisabled();
    release();
    await waitFor(() => expect(within(decisions()).getByRole("option", { name: /2\. Drop v1/ })).toBeEnabled());
    expect(posts(daemon)).toHaveLength(1);
  });

  it("an irreversible / policy-loosening decision uses the same card with a risk badge, and resolves the same way", async () => {
    const doc = fleetDoc();
    doc.decisionInbox = [inboxItem({ authorityTier: "irreversible", summary: "Force-push to main?", choices: [{ choiceId: "c_yes", label: "Approve push" }, { choiceId: "c_no", label: "Deny push" }], defaultChoiceId: "c_no" })];
    const { user, daemon } = await mountApp(doc, (d) => {
      d.state.tail = (c) => tailFor(1, tailTask(c));
      d.state.post = resolved;
    });
    const group = within(decisions()).getByRole("group", { name: "Force-push to main?" });
    expect(within(group).getByText("High risk")).toBeInTheDocument();
    expect(within(group).queryByText("Needs you")).toBeNull();
    expect(within(group).getByText("Authority tier")).toBeInTheDocument();
    expect(within(group).getByRole("option", { name: /Deny push/ })).toHaveAttribute("aria-selected", "true"); // the daemon's default
    await user.keyboard("{Escape}");
    expect(posts(daemon)).toHaveLength(0); // no keyboard auto-deny
    await user.click(within(group).getByRole("option", { name: /Approve push/ }));
    expect(posts(daemon)).toHaveLength(0); // choosing only stages the ruling
    await user.click(screen.getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(posts(daemon)).toHaveLength(1));
    expect(posts(daemon)[0]!.body).toStrictEqual({ expectedDecisionRevision: 3, choiceId: "c_yes" });
  });

  it("a principal without resolve_decision sees the choices as inert text, risky or routine", async () => {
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
    await mountApp(doc, (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    // every open decision is on screen at once: no pager hides one behind another
    const mine = within(decisions()).getByRole("article", { name: /Keep legacy v1/ });
    const other = within(decisions()).getByRole("article", { name: /Other project call/ });
    expect(within(mine).getAllByRole("option").length).toBeGreaterThan(0);
    expect(within(other).queryByRole("option")).toBeNull();
    expect(within(decisions()).queryByRole("button", { name: /Next decision|Previous decision/ })).toBeNull();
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

describe("finding a task and moving between decisions", () => {
  const filter = () => screen.getByRole("textbox", { name: "Filter tasks" });
  const posts = (d: MockDaemon) => d.calls.filter((c) => c.method === "POST");

  it("the filter narrows the task list, says how many are shown, and Escape clears it", async () => {
    const { user } = await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    expect(inbox().querySelectorAll("li[data-id]")).toHaveLength(3); // B, C, D; task_A is a decision card
    await user.type(filter(), "frozen");
    expect([...inbox().querySelectorAll("li[data-id]")].map((li) => li.getAttribute("data-id"))).toEqual(["task_D"]);
    expect(screen.getByRole("status")).toHaveTextContent("1 of 3 tasks");
    await user.keyboard("{Escape}");
    expect(filter()).toHaveValue("");
    expect(inbox().querySelectorAll("li[data-id]")).toHaveLength(3);
  });

  it("says so when nothing matches and offers the way back", async () => {
    const { user } = await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    await user.type(filter(), "no-such-task");
    expect(screen.queryByTestId("task-inbox")).toBeNull();
    expect(screen.getByText(/No task matches “no-such-task”/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Clear the filter" }));
    expect(inbox().querySelectorAll("li[data-id]")).toHaveLength(3);
  });

  it("the same filter follows you to the Task Board", async () => {
    const { user } = await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    await user.type(filter(), "build me");
    await gotoSection(user, /Task Board/);
    expect(filter()).toHaveValue("build me");
    expect(screen.getAllByRole("article").map((a) => a.getAttribute("data-task-id"))).toEqual(["task_B"]);
  });

  it("slash focuses the filter from anywhere, and letters typed into it are text, not shortcuts", async () => {
    const { user } = await mountApp(fleetDoc(), (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    await user.keyboard("/");
    expect(filter()).toHaveFocus();
    await user.keyboard("np");
    expect(filter()).toHaveValue("np"); // n and p did not jump to a decision
    await user.keyboard("{Escape}{Escape}");
    expect(filter()).not.toHaveFocus();

    await gotoSection(user, /Hosts & Connections/); // a section with no filter: slash goes to the task list first
    await user.keyboard("/");
    await waitFor(() => expect(filter()).toHaveFocus());
    expect(screen.getByRole("tab", { name: /Orchestration/ })).toHaveAttribute("aria-selected", "true");
  });

  it("n and p move focus between the open decisions and never rule on one", async () => {
    const doc = fleetDoc();
    doc.decisionInbox = [inboxItem({ taskId: "task_A" }), inboxItem({ decisionId: "dec_two", taskId: "task_D", summary: "Second call?" })];
    const { user, daemon } = await mountApp(doc, (d) => (d.state.tail = (c) => tailFor(1, tailTask(c))));
    const card = (id: string) => document.querySelector<HTMLElement>(`[data-decision-id="${id}"]`)!;
    expect(screen.getByTestId("decisions")).toHaveTextContent(/next.*previous/); // the shortcut is said where it applies

    await user.keyboard("n");
    expect(card("dec_01J9X")).toContainElement(document.activeElement as HTMLElement);
    await user.keyboard("n");
    expect(card("dec_two")).toContainElement(document.activeElement as HTMLElement);
    await user.keyboard("n"); // already on the last one: stays
    expect(card("dec_two")).toContainElement(document.activeElement as HTMLElement);
    await user.keyboard("p");
    expect(card("dec_01J9X")).toContainElement(document.activeElement as HTMLElement);
    expect(posts(daemon)).toHaveLength(0);

    await gotoSection(user, /Task Board/); // no decision cards here: n goes to the inbox first
    await user.keyboard("n");
    await waitFor(() => expect(screen.getByRole("tab", { name: /Decision Inbox/ })).toHaveAttribute("aria-selected", "true"));
    await waitFor(() => expect(card("dec_01J9X")).toContainElement(document.activeElement as HTMLElement));
    expect(posts(daemon)).toHaveLength(0);
  });
});
