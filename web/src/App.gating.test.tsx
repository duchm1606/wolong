import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { gotoSection, mountApp } from "./test/render";
import { host, inboxItem, readOnlyDoc, row, viewDoc } from "./test/fixtures";

const buttons = (root: HTMLElement) => within(root).queryAllByRole("button").map((b) => b.textContent);

describe("allowedActions gating", () => {
  it("human principal: choices, task commands and host commands render exactly as offered", async () => {
    const doc = viewDoc();
    doc.board.rows = [row({ allowedActions: ["decide", "pause", "stop"] }), row({ taskId: "t2", title: "Done one", status: "done", lifecycleTier: "ACTIVE", allowedActions: ["archive", "reopen"] })];
    doc.hosts = [host({ allowedActions: ["drain", "update_quota"] }), host({ hostId: "h2", label: "box-2", status: "partitioned", allowedActions: ["declare_dead", "update_quota"] }), host({ hostId: "h3", label: "box-3", status: "draining", allowedActions: ["undrain", "update_quota"] })];
    const { user } = await mountApp(doc);
    await gotoSection(user, /Decision Inbox/);
    expect(screen.getByRole("button", { name: "1. Keep v1 compat (recommended)" })).toBeEnabled();

    await gotoSection(user, /Task Board/);
    const t1 = screen.getByRole("group", { name: "Actions for task_CORE-184" });
    expect(buttons(t1)).toEqual(["Decide", "Pause", "Stop"]);
    await user.click(screen.getByRole("button", { name: "Show done (1)" }));
    expect(buttons(screen.getByRole("group", { name: "Actions for t2" }))).toEqual(["Archive", "Reopen"]);

    await gotoSection(user, /Hosts & Connections/);
    expect(buttons(screen.getByRole("article", { name: "Host mac-mini-01" }))).toEqual(["Drain"]);
    expect(buttons(screen.getByRole("article", { name: "Host box-2" }))).toEqual(["Declare dead"]);
    expect(buttons(screen.getByRole("article", { name: "Host box-3" }))).toEqual(["Undrain"]);
  });

  it("update_quota has no HTTP route yet, so it never becomes a control", async () => {
    const { user } = await mountApp(viewDoc());
    await gotoSection(user, /Hosts & Connections/);
    expect(screen.queryByText(/quota/i, { selector: "button, [role=button], a" })).toBeNull();
    expect(screen.queryByRole("button", { name: /update.?quota/i })).toBeNull();
    expect(document.body.innerHTML).not.toMatch(/update_quota|update quota/i);
  });

  it("declare_dead is absent unless the daemon offered it (online hosts only get drain)", async () => {
    const { user } = await mountApp(viewDoc());
    await gotoSection(user, /Hosts & Connections/);
    expect(screen.queryByRole("button", { name: /declare dead/i })).toBeNull();
  });

  it("an action the UI does not know is ignored rather than rendered as a broken button", async () => {
    const doc = viewDoc();
    doc.board.rows = [row({ allowedActions: ["inspect_tail", "teleport", "pause"] })];
    doc.hosts = [host({ allowedActions: ["drain_host", "reboot"] })];
    const { user } = await mountApp(doc);
    await gotoSection(user, /Task Board/);
    expect(buttons(screen.getByRole("group", { name: "Actions for task_CORE-184" }))).toEqual(["Pause"]);
    await gotoSection(user, /Hosts & Connections/);
    expect(buttons(screen.getByRole("article", { name: "Host mac-mini-01" }))).toEqual([]);
  });

  it("service principal gets a clean read-only UI: no choices, no commands, labelled read-only", async () => {
    const { user } = await mountApp(readOnlyDoc());
    await gotoSection(user, /Decision Inbox/);
    const who = screen.getByLabelText("Signed in principal");
    expect(within(who).getByText("service")).toBeInTheDocument();
    expect(within(who).getByText("read-only")).toBeInTheDocument();

    const card = screen.getByRole("article", { name: /Keep legacy v1/ });
    expect(within(card).queryByRole("group", { name: /Choices for/ })).toBeNull();
    expect(within(card).getByText("You cannot resolve this decision.")).toBeInTheDocument();
    // choices are still readable, just not buttons
    expect(within(card).getByText(/1\. Keep v1 compat/)).toBeInTheDocument();
    expect(within(card).queryAllByRole("button").map((b) => b.textContent)).toEqual(["task_CORE-184"]); // the task link only

    await gotoSection(user, /Task Board/);
    expect(screen.queryAllByRole("group", { name: /Actions for/ })).toHaveLength(0);
    await gotoSection(user, /Hosts & Connections/);
    for (const art of screen.getAllByRole("article")) expect(within(art).queryAllByRole("button")).toHaveLength(0);
  });

  it("a decision the principal may not rule on stays read-only even beside one it may", async () => {
    const doc = viewDoc();
    doc.decisionInbox = [inboxItem(), inboxItem({ decisionId: "dec_other", summary: "Other project call", allowedActions: [] })];
    const { user } = await mountApp(doc);
    await gotoSection(user, /Decision Inbox/);
    const mine = screen.getByRole("article", { name: /Keep legacy v1/ });
    const other = screen.getByRole("article", { name: /Other project call/ });
    expect(within(mine).getByRole("group", { name: /Choices/ })).toBeInTheDocument();
    expect(within(other).queryByRole("group", { name: /Choices/ })).toBeNull();
  });
});
