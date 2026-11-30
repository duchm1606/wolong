import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { gotoSection, mountApp } from "./test/render";
import { statsResponse, tailView, viewDoc, row, inboxItem } from "./test/fixtures";

describe("ViewDoc v1 rendering", () => {
  it("shows the operational summary bar and the signed-in principal", async () => {
    await mountApp();
    const bar = screen.getByRole("region", { name: "Operational summary" });
    const stat = (k: string) => within(bar).getByText(k).previousElementSibling!.textContent;
    expect(stat("Active")).toBe("3");
    expect(stat("Parked")).toBe("4");
    expect(stat("Decisions")).toBe("1");
    expect(stat("Blockers")).toBe("1");
    expect(stat("Delivery uncertain")).toBe("1");
    expect(stat("Hosts online")).toBe("2");
    expect(stat("Hosts degraded")).toBe("1");
    expect(stat("Slots")).toBe("3/6");
    expect(within(bar).getByText("12 archived recently")).toBeInTheDocument();
    const who = screen.getByLabelText("Signed in principal");
    expect(within(who).getByText("usr_alice")).toBeInTheDocument();
    expect(within(who).getByText("human")).toBeInTheDocument();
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
    expect(within(card).getByText(/Evidence from the seat — untrusted/)).toBeInTheDocument();
    expect(within(card).getByText(/Blocks PR merge; independent cleanup continues\./)).toBeInTheDocument();
    expect(within(card).getByText("Cost of waiting:")).toBeInTheDocument();
    // choices as buttons + the default badge
    const choices = within(card).getByRole("group", { name: "Choices for dec_01J9X" });
    expect(within(choices).getByRole("button", { name: "1. Keep v1 compat (recommended)" })).toBeEnabled();
    expect(within(choices).getByRole("button", { name: "2. Drop v1, update failing tests" })).toBeEnabled();
    expect(within(choices).getByText(/default: 1\. Keep v1 compat/)).toBeInTheDocument();
    // amendments are framed as untrusted external text
    const amend = within(card).getByText("Please also keep the v0 fields").closest("[data-untrusted]")!;
    expect(amend).toHaveTextContent(/Untrusted external text · from usr_bob/);
    expect(within(card).getByText("delivered")).toBeInTheDocument();
    expect(within(card).getByText("r3", { exact: false })).toBeInTheDocument();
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
    expect(within(t1).getByText("write authority")).toBeInTheDocument();
    const frozen = within(screen.getByRole("region", { name: "Partition Frozen column" })).getByRole("article");
    expect(within(frozen).getByText("Rotate signing keys")).toBeInTheDocument();
    expect(within(frozen).getByText("partition TTL")).toBeInTheDocument(); // waitDeadlineAt on a frozen row
    expect(within(frozen).getByText("in 2h 0m")).toBeInTheDocument();
    expect(within(frozen).getByText("host partitioned")).toBeInTheDocument();
    // an empty server column still renders
    expect(within(screen.getByRole("region", { name: "Done column" })).getByText("Empty")).toBeInTheDocument();
  });

  it("hides done rows by default so active tab counts match, with an explicit show-done toggle", async () => {
    const doc = viewDoc();
    doc.board.rows.push(row({ taskId: "task_DONE-1", title: "Completed migration", status: "done", lifecycleTier: "ACTIVE", allowedActions: [] }));
    const { user } = await mountApp(doc);
    await gotoSection(user, /Task Board/);

    expect(screen.queryByText("Completed migration")).toBeNull();
    expect(within(screen.getByRole("region", { name: "Done column" })).getByText("Empty")).toBeInTheDocument();
    expect(screen.getByRole("radio", { name: /All Active/ })).toHaveTextContent("2");

    await user.click(screen.getByRole("radio", { name: /core-app/ }));
    expect(screen.queryByText("Completed migration")).toBeNull();
    const toggle = screen.getByRole("button", { name: "Show done (1)" });
    await user.click(toggle);
    expect(screen.getByText("Completed migration")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Hide done (1)" })).toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "Done column" })).queryByText("Empty")).toBeNull();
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
    expect(asm).toHaveTextContent(/Seat-recorded assumption · open — untrusted/);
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
    expect(within(h).getByText("online")).toBeInTheDocument();
    expect(within(h).getByRole("progressbar", { name: "Seat quota" })).toHaveAttribute("aria-valuenow", "2");
    expect(within(h).getByRole("progressbar", { name: "Seat quota" })).toHaveAttribute("aria-valuemax", "4");
    expect(within(h).getByRole("progressbar", { name: "Open tasks" })).toHaveAttribute("aria-valuenow", "4");
    expect(within(h).getByText("claude-code")).toBeInTheDocument();
    expect(within(h).getByText("12s ago")).toBeInTheDocument();
    const c = document.querySelector('[data-connection-id="conn_slack_eng"]') as HTMLElement;
    expect(within(c).getByText("circuit half open")).toBeInTheDocument();
    expect(within(c).getByText("queue 3")).toBeInTheDocument();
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
    await user.selectOptions(screen.getByLabelText("Project"), "proj_core_app");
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
    expect(within(usage).getByRole("note")).toHaveTextContent("Only 4 of 10 runs reported a cost; the total is a lower bound.");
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
    expect(screen.getByRole("note")).toHaveTextContent("spend is unknown — not zero");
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
    expect(within(screen.getByRole("region", { name: "Tasks" })).getByText("done 5")).toBeInTheDocument();
  });

  it("surfaces a stats error without breaking the dashboard", async () => {
    const m = await mountApp();
    await gotoSection(m.user, /Stats/);
    expect(await screen.findByRole("alert")).toHaveTextContent(/no stats/);
    expect(screen.getByRole("region", { name: "Operational summary" })).toBeInTheDocument();
  });
});
