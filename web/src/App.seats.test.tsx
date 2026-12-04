import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { SeatRecord, SeatsResponse, ViewDoc } from "./lib/types";
import { host, NOW, row, viewDoc } from "./test/fixtures";
import { gotoSection, mountApp } from "./test/render";

function seat(over: Partial<SeatRecord> = {}): SeatRecord {
  return { slotId: "s1", taskId: "task_A", projectId: "proj", hostId: "host_1", seatId: "lead", role: "lead", driverId: "codex", readOnly: false, state: "released", startedAt: NOW - 600_000, releasedAt: NOW - 540_000, durationMs: 60_000, ...over };
}

function doc(): ViewDoc {
  const d = viewDoc();
  d.board.rows = [row({ taskId: "task_A", title: "Ship the parser", status: "done", homeHostId: "host_1" }), row({ taskId: "task_B", title: "Build the store", status: "active", homeHostId: "host_1" })];
  d.hosts = [host({ hostId: "host_1", label: "box-one", quotaUsed: 1, quotaLimit: 4 })];
  d.details = { task_B: { activeSeats: ["lead"], recordedAssumptions: [], recentEvents: [] } };
  d.summary = { ...d.summary, slotsUsed: 1 };
  return d;
}

const roster = (over: Partial<SeatsResponse> = {}): SeatsResponse => ({
  asOf: NOW,
  seats: [
    seat({ slotId: "b1", taskId: "task_B", state: "active", releasedAt: undefined, startedAt: NOW - 120_000, durationMs: 120_000, model: "gpt-x" }),
    seat({ slotId: "a2", taskId: "task_A", seatId: "verifier-1", role: "verifier", readOnly: true, startedAt: NOW - 500_000, releasedAt: NOW - 400_000, durationMs: 100_000, usage: { source: "unavailable" } }),
    seat({ slotId: "a1", taskId: "task_A", usage: { source: "reported", inputTokens: 1000, outputTokens: 500, cacheReadTokens: 0, cacheWriteTokens: 0, totalTokens: 1500 } }),
  ],
  hosts: [{ hostId: "host_1", label: "box-one", status: "online", draining: false, quotaUsed: 1, quotaLimit: 4, quotaIdle: 3 }],
  ...over,
});

const panel = () => screen.getByTestId("seats");
const item = (name: RegExp) => within(panel()).getByRole("treeitem", { name });
const seatCalls = (d: { calls: { path: string; search: string }[] }) => d.calls.filter((c) => c.path === "/v1/seats").map((c) => c.search);

/** Opens a finished task's squad: they start folded. */
const unfold = (user: { click: (el: Element) => Promise<void> }, task: string) => user.click(within(panel()).getByRole("button", { name: new RegExp(`^Show \\d+ sub-agents of ${task}$`) }));
const hostGroup = (name: string) => within(panel()).getByRole("region", { name });
const labels = () =>
  within(panel())
    .getAllByRole("treeitem")
    .map((n) => n.getAttribute("aria-label"));

describe("Seats: every seat, past and present, grouped by host", () => {
  it("draws each host, its tasks and their seats from the roster, in Wolong's words", async () => {
    const { user } = await mountApp(doc(), (d) => (d.state.seats = roster()));
    await gotoSection(user, /^Seats/);
    await within(panel()).findByRole("tree", { name: "Seats of Build the store" });
    expect(hostGroup("box-one")).toHaveTextContent("1 running");
    // The host heading is the name and its state, nothing else.
    expect(within(hostGroup("box-one")).getByRole("heading", { name: "box-one" }).parentElement).toHaveTextContent(/^box-one1 running$/);
    // The task with a live seat comes first; names and statuses come from the board.
    expect(within(panel()).getAllByRole("tree").map((t) => t.getAttribute("aria-label"))).toEqual(["Seats of Build the store", "Seats of Ship the parser"]);
    // The squad at work is open; a finished one is a single card until asked for.
    expect(labels()).toEqual(["Build the store: Running", "Lead: Running", "Ship the parser: Done"]);
    await unfold(user, "Ship the parser");
    expect(labels()).toEqual(["Build the store: Running", "Lead: Running", "Ship the parser: Done", "Lead: Released", "Verifier: Released"]);
    expect(item(/^Ship the parser/)).toHaveTextContent("task_A · 2 seats · 2m 40s seat time");
    expect(item(/^Verifier/)).toHaveTextContent("verifier-1 · read-only");
    expect(screen.getByTestId("seats-summary")).toHaveTextContent(/^3 seats · 1 running · 1\.5K\+ tokens · as of /);
  });

  it("never prints a dollar figure for a seat nobody priced", async () => {
    const { user } = await mountApp(doc(), (d) => (d.state.seats = roster()));
    await gotoSection(user, /^Seats/);
    await within(panel()).findAllByRole("tree");
    await unfold(user, "Ship the parser");
    expect(panel()).not.toHaveTextContent("$");
    expect(item(/^Verifier/)).toHaveTextContent("Usage unavailable");
    expect(item(/^Lead: Running/)).toHaveTextContent("No usage yet");
    // The upstream header bar (agent count, dollar total, approve / reject popups) is not part of this page.
    expect(within(panel()).queryByRole("button", { name: /Approve|Reject|Retry|Dismiss/ })).toBeNull();
  });

  it("shows the provider's mark in a seat's tile, or the driver's initials when it cannot tell", async () => {
    const { user } = await mountApp(doc(), (d) => {
      d.state.seats = roster({
        seats: [
          seat({ slotId: "x1", seatId: "lead", role: "lead", driverId: "codex", model: "gpt-x" }),
          seat({ slotId: "x2", seatId: "verifier-1", role: "verifier", driverId: "claude-code", startedAt: NOW - 500_000 }),
          seat({ slotId: "x3", seatId: "scout", role: "scout", driverId: "devin", model: "gemini-4", startedAt: NOW - 400_000 }),
          seat({ slotId: "x4", seatId: "reviewer-1", role: "reviewer", driverId: "devin", model: "swe-2", startedAt: NOW - 300_000 }),
        ],
      });
    });
    await gotoSection(user, /^Seats/);
    await within(panel()).findAllByRole("tree");
    await unfold(user, "Ship the parser");
    const tile = (name: RegExp) => item(name).querySelector<HTMLElement>(".ui-agtc__avatar")!;
    expect(tile(/^Lead/).querySelector("svg title")).toHaveTextContent("OpenAI");
    expect(tile(/^Verifier/).querySelector("svg title")).toHaveTextContent("Claude");
    expect(tile(/^Scout/).querySelector("svg title")).toHaveTextContent("Gemini");
    expect(tile(/^Reviewer/).querySelector("svg")).toBeNull();
    expect(tile(/^Reviewer/)).toHaveTextContent(/^D$/);
    // The mark never replaces the words: the driver is still written on the card.
    expect(item(/^Scout/)).toHaveTextContent("devin");
    expect(item(/^Verifier/)).toHaveTextContent("claude-code");
  });

  it("opens the task behind a card, and changes nothing on the daemon", async () => {
    const { user, daemon } = await mountApp(doc(), (d) => (d.state.seats = roster()));
    await gotoSection(user, /^Seats/);
    await within(panel()).findAllByRole("tree");
    await unfold(user, "Ship the parser");
    const card = within(item(/^Verifier/)).getByText("Verifier").closest<HTMLElement>(".ui-agtc__node")!;
    await user.click(card);
    expect(await screen.findByRole("complementary", { name: "Task detail" })).toHaveTextContent("Ship the parser");
    expect(daemon.calls.filter((c) => c.method !== "GET")).toEqual([]);
  });

  it("asks the server for the chosen state", async () => {
    const { user, daemon } = await mountApp(doc(), (d) => {
      d.state.seats = (c) => (c.search.includes("state=active") ? roster({ seats: roster().seats.slice(0, 1) }) : roster());
    });
    await gotoSection(user, /^Seats/);
    await within(panel()).findAllByRole("tree");
    await user.click(screen.getByRole("radio", { name: "Running" }));
    await waitFor(() => expect(labels()).toEqual(["Build the store: Running", "Lead: Running"]));
    expect(seatCalls(daemon)).toEqual(["?limit=100", "?state=active&limit=100"]);
    expect(screen.getByTestId("seats-summary")).toHaveTextContent(/^1 seat · No usage yet/);
  });

  it("loads older seats with the server's cursor and keeps what is on screen", async () => {
    const all = roster().seats;
    const { user, daemon } = await mountApp(doc(), (d) => {
      d.state.seats = (c) => (c.search.includes("cursor=next-1") ? roster({ seats: all.slice(1) }) : roster({ seats: all.slice(0, 1), nextCursor: "next-1" }));
    });
    await gotoSection(user, /^Seats/);
    await within(panel()).findAllByRole("tree");
    expect(screen.getByTestId("seats-summary")).toHaveTextContent(/^Latest 1 seat · /);
    await user.click(screen.getByRole("button", { name: "Load older seats" }));
    await waitFor(() => expect(labels()).toEqual(["Build the store: Running", "Lead: Running", "Ship the parser: Done"]));
    expect(item(/^Ship the parser/)).toHaveTextContent("2 seats");
    expect(seatCalls(daemon)).toEqual(["?limit=100", "?limit=100&cursor=next-1"]);
    expect(screen.queryByRole("button", { name: "Load older seats" })).toBeNull();
  });

  it("says so when the daemon predates the roster, instead of showing an empty one", async () => {
    const { user } = await mountApp(doc());
    await gotoSection(user, /^Seats/);
    expect(await within(panel()).findByText("This daemon does not serve the seat roster")).toBeInTheDocument();
    expect(within(panel()).queryByRole("tree")).toBeNull();
    expect(within(panel()).queryByRole("alert")).toBeNull();
  });

  it("shows an idle host even when no seat has run", async () => {
    const { user } = await mountApp(doc(), (d) => (d.state.seats = roster({ seats: [], hosts: [{ hostId: "host_1", label: "box-one", status: "online", draining: false, quotaUsed: 0, quotaLimit: 4, quotaIdle: 4 }] })));
    await gotoSection(user, /^Seats/);
    const group = await within(panel()).findByRole("region", { name: "box-one" });
    expect(group).toHaveTextContent("Online");
    expect(group).toHaveTextContent("No seat on record for this host.");
    expect(screen.getByTestId("seats-summary")).toHaveTextContent("No seat has run yet.");
  });

  it("renders hostile ids and labels as text", async () => {
    const evil = '<img src=x onerror="window.__pwned=1">';
    const { user } = await mountApp(doc(), (d) => (d.state.seats = roster({ seats: [seat({ slotId: "x", taskId: "task_zz", seatId: evil, role: "", driverId: evil, model: evil })], hosts: [{ hostId: "host_1", label: evil, status: "online", draining: false, quotaUsed: 0, quotaLimit: 1, quotaIdle: 1 }] })));
    await gotoSection(user, /^Seats/);
    await within(panel()).findAllByRole("tree");
    await user.click(within(panel()).getByRole("button", { name: /^Show 1 sub-agents of / }));
    expect(panel().querySelector("img")).toBeNull();
    expect(panel()).toHaveTextContent(evil);
    expect((window as unknown as { __pwned?: number }).__pwned).toBeUndefined();
  });

  it("the task detail lists that task's seats in the order they started", async () => {
    const { user, daemon } = await mountApp(doc(), (d) => {
      d.state.seats = (c) => {
        const task = new URLSearchParams(c.search).get("task");
        return roster({ seats: roster().seats.filter((s) => !task || s.taskId === task) });
      };
    });
    await gotoSection(user, /^Task Board/);
    await user.click(screen.getByRole("button", { name: "Show done (1)" }));
    await user.click(screen.getByRole("button", { name: "Ship the parser" }));
    const detail = await screen.findByTestId("task-detail");
    const seats = await within(detail).findByRole("list", { name: "Seats, in the order they started" });
    expect(within(seats).getAllByRole("listitem").map((li) => li.getAttribute("aria-label"))).toEqual(["Lead: Released", "Verifier: Released"]);
    expect(within(seats).getAllByRole("listitem")[0]).toHaveTextContent("1.5K tokens · 1m 0s");
    expect(within(seats).getAllByRole("listitem")[1]).toHaveTextContent("verifier-1 · read-only · Usage unavailable · 1m 40s");
    expect(within(detail).getByTestId("task-seats")).toHaveTextContent("2 seats · 1.5K+ tokens");
    expect(seatCalls(daemon)).toEqual(["?task=task_A&limit=100"]);
  });

  it("the task detail has no Seats section on a daemon that predates the roster", async () => {
    const { user } = await mountApp(doc());
    await gotoSection(user, /^Task Board/);
    await user.click(screen.getByRole("button", { name: "Build the store" }));
    const detail = await screen.findByTestId("task-detail");
    await waitFor(() => expect(within(detail).queryByTestId("task-seats")).toBeNull());
    expect(within(detail).getByText("Recent events")).toBeInTheDocument();
  });
});
