import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { apiError } from "./test/daemon";
import { gotoSection, mountApp } from "./test/render";
import { statsResponse, tailView, viewDoc, row, inboxItem } from "./test/fixtures";

describe("ViewDoc v1 rendering", () => {
  it("shows the operational summary bar", async () => {
    await mountApp();
    const bar = screen.getByRole("region", { name: "Operational summary" });
    const card = (k: string) => bar.querySelector<HTMLElement>(`[data-stat="${k}"]`)!;
    // each card is one button whose name states the figure, so the number is never color- or position-only
    expect(within(card("decisions")).getByRole("button", { name: "Open decisions: 1" })).toBeInTheDocument();
    expect(card("decisions")).toHaveTextContent("1 blocker open");
    expect(within(card("tasks")).getByRole("button", { name: "Active tasks: 3" })).toBeInTheDocument();
    expect(card("tasks")).toHaveTextContent("4 parked · 12 archived recently");
    expect(within(card("capacity")).getByRole("button", { name: "Seat slots in use: 3/6" })).toBeInTheDocument();
    expect(card("capacity")).toHaveTextContent("2 hosts online · 1 degraded");
    expect(within(card("delivery")).getByRole("button", { name: "Unconfirmed deliveries: 1" })).toBeInTheDocument();
    // The header names nobody: there is one key and no roles to tell apart.
    expect(screen.queryByText("usr_alice")).toBeNull();
  });

  it("renders a Decision Inbox card with evidence, untrusted framing, choices, default badge and cost of waiting", async () => {
    const doc = viewDoc();
    doc.decisionInbox = [
      inboxItem({
        pendingAmendments: [{ amendmentId: "am_1", principalId: "usr_bob", untrustedText: "Please also keep the v0 fields", at: 1_795_434_000_000 }],
      }),
    ];
    const { user } = await mountApp(doc);
    await gotoSection(user, /Decision Inbox/);
    const card = screen.getByRole("article", { name: /Keep legacy v1 webhook payload compatibility/ });
    expect(within(card).getByText("tests/webhook.spec.ts:84 asserts legacy v1 fields")).toBeInTheDocument();
    expect(within(card).getByText(/Evidence from the seat, untrusted/)).toBeInTheDocument();
    expect(within(card).getByText(/Blocks PR merge; independent cleanup continues\./)).toBeInTheDocument();
    expect(within(card).getByText("Cost of waiting")).toBeInTheDocument();
    // choices as options + the default tag on the daemon's default
    const choices = within(card).getByRole("listbox");
    expect(within(choices).getByRole("option", { name: /1\. Keep v1 compat/ })).toBeEnabled();
    expect(within(choices).getByRole("option", { name: /2\. Drop v1/ })).toBeEnabled();
    expect(within(choices).getByRole("option", { name: /1\. Keep v1 compat/ })).toHaveTextContent("Default");
    // amendments are framed as untrusted external text
    const amend = within(card).getByText("Please also keep the v0 fields").closest("[data-untrusted]")!;
    expect(amend).toHaveTextContent(/Untrusted external text · from usr_bob/);
    // one quiet line closes the card: when it was opened and its id; a delivered notice and the revision say nothing
    expect(within(card).getByText(/^Opened /)).toBeInTheDocument();
    expect(within(card).getByText(doc.decisionInbox[0]!.decisionId)).toBeInTheDocument();
    expect(within(card).queryByText(/delivery|revision \d/i)).toBeNull();
  });

  it("says so on the card when a decision's notice was not delivered", async () => {
    const doc = viewDoc();
    doc.decisionInbox = [inboxItem({ deliveryStatus: "delivery_uncertain" })];
    const { user } = await mountApp(doc);
    await gotoSection(user, /Decision Inbox/);
    const card = screen.getByRole("article", { name: /Keep legacy v1 webhook payload compatibility/ });
    expect(within(card).getByText(/Notice delivery unconfirmed/)).toBeInTheDocument();
  });

  it("states a decision's deadline as a fact of its own, where a narrow header cannot cut it", async () => {
    const doc = viewDoc();
    doc.decisionInbox = [inboxItem({ expiresAt: doc.generatedAt + 2 * 3_600_000 })];
    const { user } = await mountApp(doc);
    await gotoSection(user, /Decision Inbox/);
    const card = screen.getByRole("article", { name: /Keep legacy v1/ });
    expect(within(card).getByText("Expires").nextElementSibling).toHaveTextContent(/^in \d+h \d+m$|^in \d+m$/);
  });

  it("renders the Task Board with the server's columns and per-task metadata", async () => {
    const { user } = await mountApp();
    await gotoSection(user, /Task Board/);
    const needs = screen.getByRole("region", { name: "Needs Decision column" });
    const t1 = within(needs).getByRole("article");
    expect(within(t1).getByText("Migrate webhook payload to v2")).toBeInTheDocument();
    expect(within(t1).getByText("builder verifier")).toBeInTheDocument(); // topology
    expect(within(t1).getByText("team of reviewers")).toBeInTheDocument(); // evidence floor
    expect(within(t1).getByText(/pending before acceptance/)).toBeInTheDocument();
    expect(within(t1).getByText("host_mac_mini_01")).toBeInTheDocument(); // home host
    expect(within(t1).getByText("lease epoch").nextElementSibling).toHaveTextContent("2");
    expect(within(t1).getByText("Write authority")).toBeInTheDocument();
    const frozen = within(screen.getByRole("region", { name: "Partition Frozen column" })).getByRole("article");
    expect(within(frozen).getByText("Rotate signing keys")).toBeInTheDocument();
    expect(within(frozen).getByText("partition TTL")).toBeInTheDocument(); // waitDeadlineAt on a frozen row
    expect(within(frozen).getByText("in 2h 0m")).toBeInTheDocument();
    expect(within(frozen).getByText("host partitioned")).toBeInTheDocument();
    // an empty server column takes no box, but is still named
    expect(screen.queryByRole("region", { name: "Done column" })).toBeNull();
    expect(screen.getByTestId("empty-columns")).toHaveTextContent(/Nothing in .*Done/);
  });

  it("hides done rows by default so active tab counts match, with an explicit show-done toggle", async () => {
    const doc = viewDoc();
    doc.board.rows.push(row({ taskId: "task_DONE-1", title: "Completed migration", status: "done", lifecycleTier: "ACTIVE", allowedActions: [] }));
    const { user } = await mountApp(doc);
    await gotoSection(user, /Task Board/);

    expect(screen.queryByText("Completed migration")).toBeNull();
    expect(screen.getByTestId("empty-columns")).toHaveTextContent(/Done/);
    expect(screen.getByRole("radio", { name: /All Active/ })).toHaveTextContent("2");

    await user.click(screen.getByRole("radio", { name: /core-app/ }));
    expect(screen.queryByText("Completed migration")).toBeNull();
    const toggle = screen.getByRole("button", { name: "Show done (1)" });
    await user.click(toggle);
    expect(screen.getByText("Completed migration")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Hide done (1)" })).toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "Done column" })).getByText("Completed migration")).toBeInTheDocument();
  });

  it("never drops a task whose status the UI does not know", async () => {
    const doc = viewDoc();
    doc.board.rows.push(row({ taskId: "task_new", title: "Brand-new status task", status: "quarantined_review", allowedActions: [] }));
    const { user } = await mountApp(doc);
    await gotoSection(user, /Task Board/);
    const col = screen.getByRole("region", { name: "quarantined review column" });
    expect(within(col).getByText("Brand-new status task")).toBeInTheDocument();
  });

  it("never renders 'killed' for stopState and says only what is known", async () => {
    const doc = viewDoc();
    doc.board.rows = [
      row({ taskId: "t_req", title: "A", status: "active", stopState: "stop_requested", allowedActions: [] }),
      row({ taskId: "t_conf", title: "B", status: "active", stopState: "host_confirmed_stopped", allowedActions: [] }),
      row({ taskId: "t_rev", title: "C", status: "active", stopState: "lease_revoked_unconfirmed", allowedActions: [] }),
    ];
    const { user } = await mountApp(doc);
    await gotoSection(user, /Task Board/);
    expect(screen.getByText("Stop requested")).toBeInTheDocument();
    expect(screen.getByText("Stopped (host confirmed)")).toBeInTheDocument();
    expect(screen.getByText("Lease revoked — process not confirmed stopped")).toBeInTheDocument();
    expect(document.body.textContent).not.toMatch(/killed/i);
  });

  it("task detail shows recorded assumptions as untrusted seat data and a live tail", async () => {
    const { user, daemon } = await mountApp(viewDoc(), (d) => {
      d.state.tail = tailView();
    });
    await gotoSection(user, /Task Board/);
    await user.click(screen.getByRole("button", { name: "Migrate webhook payload to v2" }));
    const detail = await screen.findByTestId("task-detail");
    const asm = within(detail).getByText("Use snake_case for internal DTO").closest("[data-untrusted]")!;
    expect(asm).toHaveTextContent(/Seat-recorded assumption, open, untrusted/);
    expect(within(detail).getByText("Opened dec_01J9X")).toBeInTheDocument();
    const lines = await within(detail).findByTestId("tail-lines");
    expect(within(lines).getByText("ran tests: 12 passed")).toBeInTheDocument();
    expect(within(detail).getAllByText("seat_lead").length).toBeGreaterThanOrEqual(2); // seat picker + tail header
    const tail = daemon.callsTo("GET", "/v1/tasks/task_CORE-184/tail")[0]!;
    expect(tail.headers.get("Authorization")).toMatch(/^Bearer /);
    expect(tail.search).toBe("");
  });

  it("resets a non-default seat selection when switching tasks", async () => {
    const doc = viewDoc();
    doc.board.rows.push(row({ taskId: "task_CORE-200", title: "Task B", status: "active", lifecycleTier: "ACTIVE", allowedActions: [] }));
    doc.details["task_CORE-200"] = { activeSeats: ["seat_builder"], recordedAssumptions: [], recentEvents: [] };
    doc.tabs = doc.tabs.map((t) => (t.id === "archived" ? t : { ...t, count: 3 }));
    const { user, daemon } = await mountApp(doc, (d) => {
      d.state.tail = (call) => {
        const taskId = decodeURIComponent(call.path.split("/")[3]!);
        const seat = new URLSearchParams(call.search).get("seat") ?? "seat_lead";
        return tailView({ taskId, seatId: seat, lines: [] });
      };
    });
    await gotoSection(user, /Task Board/);
    await user.click(screen.getByRole("button", { name: "Migrate webhook payload to v2" }));
    expect(await screen.findByTestId("task-detail")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "seat_builder" }));
    await waitFor(() => expect(daemon.callsTo("GET", "/v1/tasks/task_CORE-184/tail").some((c) => c.search.includes("seat=seat_builder"))).toBe(true));

    await user.click(screen.getByRole("button", { name: "Task B" }));
    await waitFor(() => expect(daemon.callsTo("GET", "/v1/tasks/task_CORE-200/tail").length).toBeGreaterThan(0));
    expect(daemon.callsTo("GET", "/v1/tasks/task_CORE-200/tail")[0]!.search).toBe("");
    expect(daemon.callsTo("GET", "/v1/tasks/task_CORE-200/tail").every((c) => !c.search.includes("seat_builder"))).toBe(true);
  });

  it("renders unknown tail line kinds instead of dropping them, and follows with afterSeq", async () => {
    // Keyed on the request (not a call counter): the default Orchestration view polls this task's tail too before the board is opened.
    const { user, daemon } = await mountApp(viewDoc(), (d) => {
      d.state.tail = (call) => {
        return new URL(call.path + call.search, "http://x").searchParams.get("afterSeq") === null
          ? tailView({ lines: [{ at: 1, kind: "lifecycle", text: "first", seq: 10 }, { at: 2, kind: "future_kind_v9", text: "mystery line", seq: 11 }] })
          : tailView({ lines: [{ at: 3, kind: "output", text: `second (after=${new URL(call.path + call.search, "http://x").searchParams.get("afterSeq")})`, seq: 12 }] });
      };
    });
    await gotoSection(user, /Task Board/);
    await user.click(screen.getByRole("button", { name: "Migrate webhook payload to v2" }));
    const lines = await screen.findByTestId("tail-lines");
    expect(await within(lines).findByText("mystery line")).toBeInTheDocument();
    expect(within(lines).getByText("future_kind_v9")).toBeInTheDocument();
    expect(await within(lines).findByText("second (after=11)", {}, { timeout: 4000 })).toBeInTheDocument();
    expect(within(lines).getAllByText("first")).toHaveLength(1);
    expect(daemon.callsTo("GET", "/v1/tasks/task_CORE-184/tail").some((c) => c.search === "?afterSeq=11")).toBe(true);
  }, 10_000);

  it("renders hosts with quotas, heartbeat, harnesses and connections with circuit state", async () => {
    const { user } = await mountApp();
    await gotoSection(user, /Hosts & Connections/);
    const h = screen.getByRole("article", { name: "Host mac-mini-01" });
    expect(within(h).getByText("Online")).toBeInTheDocument();
    expect(within(h).getByRole("progressbar", { name: "Seat quota" })).toHaveAttribute("aria-valuenow", "2");
    expect(within(h).getByRole("progressbar", { name: "Seat quota" })).toHaveAttribute("aria-valuemax", "4");
    expect(within(h).getByRole("progressbar", { name: "Open tasks" })).toHaveAttribute("aria-valuenow", "4");
    expect(within(h).getByText("claude-code")).toBeInTheDocument();
    expect(within(h).getByText("12s ago")).toBeInTheDocument();
    const c = document.querySelector('[data-connection-id="conn_slack_eng"]') as HTMLElement;
    expect(within(c).getByText("Circuit half open")).toBeInTheDocument();
    expect(within(c).getByText("Queue 3")).toBeInTheDocument();
    expect(within(c).getByText("1 delivery uncertain")).toBeInTheDocument();
    expect(within(c).getByText(/HTTP 504 timeout/)).toBeInTheDocument();
  });

  it("renders alerts", async () => {
    const { user } = await mountApp();
    await gotoSection(user, /Alerts/);
    expect(screen.getByText("Outbound comment timed out; reconciliation pending.")).toBeInTheDocument();
    expect(screen.getByText("warn")).toBeInTheDocument();
  });
});

describe("Stats / telemetry", () => {
  async function stats(over: Parameters<typeof statsResponse>[0]) {
    const m = await mountApp(viewDoc(), (d) => {
      d.state.stats = statsResponse(over);
    });
    await gotoSection(m.user, /Stats/);
    await screen.findByTestId("stats-view");
    return m;
  }

  it("requests /v1/stats with the project and since filters", async () => {
    const { daemon, user } = await stats({});
    expect(daemon.callsTo("GET", "/v1/stats")[0]!.search).toMatch(/^\?since=\d+$/); // default 7d window, all projects
    await user.click(screen.getByRole("combobox", { name: "Project" }));
    await user.click(await screen.findByRole("option", { name: "proj_core_app", hidden: true })); // jsdom does not open popovers
    await screen.findByTestId("stats-view");
    const last = daemon.callsTo("GET", "/v1/stats").at(-1)!;
    const q = new URLSearchParams(last.search);
    expect(q.get("project")).toBe("proj_core_app");
    expect(Number(q.get("since"))).toBeGreaterThan(0);
  });

  it("does not render partial cost as exact: shows a lower bound and how many runs priced", async () => {
    await stats({});
    const usage = screen.getByRole("region", { name: "Usage" });
    const cell = usage.querySelector('[data-cost-kind="partial"]') as HTMLElement;
    expect(cell).toHaveTextContent("≥ $1.25");
    expect(cell).toHaveTextContent("partial 4/10");
    expect(usage.querySelector('[data-cost-kind="partial"]')).toHaveTextContent("partial 4/10 runs priced"); // said once, on the cost card
  });

  it("reports usage run counts net of unavailable records without double-counting them", async () => {
    await stats({});
    const usage = screen.getByRole("region", { name: "Usage" });
    expect(usage).toHaveTextContent("8 runs reported usage, 2 of 10 total had none");

    const byProject = screen.getByRole("region", { name: "By project" });
    const projectRow = within(byProject).getByText("proj_core_app").closest("tr")!;
    expect(projectRow).toHaveTextContent("8");
    expect(projectRow).toHaveTextContent("(2 unavailable)");
    expect(projectRow).not.toHaveTextContent("+2");
  });

  it("does not render unknown cost (runs but zero costRecords) as $0.00 or free", async () => {
    await stats({ usage: { ...statsResponse().usage, records: 6, costRecords: 0, costUsd: 0 }, byProject: [], byDriverModel: [], byHost: [{ hostId: "h1", ...statsResponse().usage, records: 6, costRecords: 0, costUsd: 0 }] });
    expect(document.querySelectorAll('[data-cost-kind="unknown"]').length).toBeGreaterThanOrEqual(2);
    expect(document.body.textContent).not.toMatch(/\$0\.00/);
    expect(screen.getByRole("region", { name: "Usage" }).querySelector('[data-cost-kind="unknown"]')).toHaveTextContent("not reported by the driver");
    expect(screen.queryByRole("note")).toBeNull(); // no banner repeating it
  });

  it("shows a known cost plainly, and no cost when there were no runs", async () => {
    await stats({ usage: { ...statsResponse().usage, records: 3, unavailableRecords: 0, costRecords: 3, costUsd: 2.5 }, byProject: [], byHost: [], byDriverModel: [] });
    expect(screen.getByRole("region", { name: "Usage" }).querySelector('[data-cost-kind="known"]')).toHaveTextContent("$2.50");
  });

  it("renders decisions, review and task telemetry", async () => {
    await stats({});
    expect(within(screen.getByRole("region", { name: "Decisions" })).getByText(/median 1m 30s/)).toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "Reviews" })).getByText("75%")).toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "Reviews" })).getByText(/Stuck loops: 1/)).toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "Tasks" })).getByText("Done 5")).toBeInTheDocument();
  });

  it("draws the trend from bounded [since, until) buckets and a previous window, all for the same filters", async () => {
    const { daemon } = await stats({});
    await waitFor(() => expect(screen.getByTestId("stats-trend")).toHaveTextContent("Tokens per day"));
    const calls = daemon.callsTo("GET", "/v1/stats").map((c) => new URLSearchParams(c.search));
    expect(calls).toHaveLength(1 + 1 + 7); // totals, the previous 7 days, 7 daily buckets: once, not per render
    const ranged = calls.filter((q) => q.has("until"));
    expect(ranged).toHaveLength(8);
    for (const q of ranged) expect(Number(q.get("until"))).toBeGreaterThan(Number(q.get("since")));
    const buckets = ranged.slice(1).map((q) => [Number(q.get("since")), Number(q.get("until"))] as const);
    for (let i = 1; i < buckets.length; i++) expect(buckets[i]![0]).toBe(buckets[i - 1]![1]); // contiguous, no gap and no overlap
    expect(buckets[0]![0] - Number(ranged[0]!.get("since"))).toBe(7 * 24 * 3_600_000); // the previous window is the same length
  });

  it("never shows the chart components' demo defaults", async () => {
    await stats({});
    await waitFor(() => expect(screen.getByTestId("stats-trend")).toHaveTextContent("Tokens per day"));
    const text = screen.getByTestId("stats-view").textContent ?? "";
    for (const demo of ["Spend", "$2.7k", "vs last week", "API calls", "Sep 1", "Total volume", "Real-time", "Mar 3"]) expect(text).not.toContain(demo);
  });

  it("keeps the totals when the trend cannot be loaded", async () => {
    const m = await mountApp(viewDoc(), (d) => {
      d.state.stats = statsResponse({});
    });
    const orig = m.daemon.fetch.getMockImplementation()!;
    m.daemon.fetch.mockImplementation(async (i, init) => (String(i).includes("until=") ? apiError(500, "boom", "bucket query failed") : orig(i, init)));
    await gotoSection(m.user, /Stats/);
    await screen.findByTestId("stats-view");
    expect(await within(screen.getByTestId("stats-trend")).findByText(/The trend could not be loaded/)).toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Usage" })).toHaveTextContent("8 runs reported usage");
  });

  it("surfaces a stats error without breaking the dashboard", async () => {
    const m = await mountApp();
    await gotoSection(m.user, /Stats/);
    expect(await screen.findByRole("alert")).toHaveTextContent(/no stats/);
    expect(screen.getByRole("region", { name: "Operational summary" })).toBeInTheDocument();
  });
});
