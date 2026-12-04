import { screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { gotoSection, mountApp } from "./test/render";

/** Makes the window report itself as wide enough for three columns. */
function wideWindow() {
  vi.spyOn(window, "matchMedia").mockImplementation(
    (query: string) =>
      ({ matches: query === "(min-width: 1280px)", media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false }) as unknown as MediaQueryList,
  );
}

afterEach(() => vi.restoreAllMocks());

const detail = () => screen.getByRole("complementary", { name: "Task detail" });
const TASK = "Migrate webhook payload to v2";

describe("wide window: a double sidebar", () => {
  it("lists the sections down the left, with their counts, and switches between them", async () => {
    wideWindow();
    const { user } = await mountApp();
    const nav = screen.getByRole("tablist", { name: "Sections" });
    expect(nav).toHaveAttribute("aria-orientation", "vertical");
    expect(within(nav).getAllByRole("tab").map((t) => t.textContent)).toEqual(["Orchestration", "Decision Inbox1", "Task Board2", "Seats3", "Hosts & Connections2", "Alerts1", "Stats"]);
    expect(within(nav).getByRole("tab", { name: /^Orchestration/ })).toHaveAttribute("aria-selected", "true");

    await user.click(within(nav).getByRole("tab", { name: /^Task Board/ }));
    expect(screen.getByRole("tabpanel", { name: "Task Board" })).toBeInTheDocument();
    expect(within(nav).getByRole("tab", { name: /^Task Board/ })).toHaveAttribute("aria-selected", "true");
  });

  it("moves through the sections with the arrow keys, one tab stop for the whole list", async () => {
    wideWindow();
    const { user } = await mountApp();
    const tabs = within(screen.getByRole("tablist", { name: "Sections" })).getAllByRole("tab");
    expect(tabs.filter((t) => t.tabIndex === 0)).toHaveLength(1);
    tabs[0]!.focus();
    await user.keyboard("{ArrowDown}");
    expect(screen.getByRole("tabpanel", { name: "Decision Inbox" })).toBeInTheDocument();
    expect(document.activeElement).toBe(tabs[1]);
    await user.keyboard("{End}");
    expect(screen.getByRole("tabpanel", { name: "Stats" })).toBeInTheDocument();
    await user.keyboard("{ArrowDown}");
    expect(screen.getByRole("tabpanel", { name: "Orchestration" })).toBeInTheDocument();
  });

  it("folds the detail away until a task is opened, and again when it is closed", async () => {
    wideWindow();
    const { user } = await mountApp();
    await gotoSection(user, /^Task Board/);
    const panel = screen.getByRole("tabpanel", { name: "Task Board" });
    const column = panel.closest("[data-rszc-panel]");
    expect(column).not.toBeNull();
    expect(screen.queryByRole("complementary", { name: "Task detail" })).toBeNull();
    expect(screen.queryByRole("separator")).toBeNull();

    await user.click(screen.getByRole("button", { name: TASK }));
    expect(within(detail()).getByTestId("task-detail")).toHaveTextContent(TASK);
    expect(screen.getByRole("separator", { name: "Resize the task detail" })).toBeInTheDocument();
    // The section is the same node in the same column: it re-flows to its new width, it is not rebuilt.
    expect(screen.getByRole("tabpanel", { name: "Task Board" })).toBe(panel);
    expect(panel.closest("[data-rszc-panel]")).toBe(column);

    await user.click(within(detail()).getByRole("button", { name: "Close" }));
    expect(screen.queryByRole("complementary", { name: "Task detail" })).toBeNull();
    expect(screen.queryByRole("separator")).toBeNull();
    expect(screen.getByRole("tabpanel", { name: "Task Board" })).toBe(panel);
  });

  it("closes the detail on Escape", async () => {
    wideWindow();
    const { user } = await mountApp();
    await gotoSection(user, /^Task Board/);
    await user.click(screen.getByRole("button", { name: TASK }));
    expect(detail()).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("complementary", { name: "Task detail" })).toBeNull();
  });

  it("carries the page controls in the sidebar", async () => {
    wideWindow();
    await mountApp();
    const side = screen.getByRole("tablist", { name: "Sections" }).parentElement!;
    expect(within(side).getByRole("heading", { level: 1, name: "Wolong Operator" })).toBeInTheDocument();
    expect(within(side).getByLabelText("Event stream Live")).toBeInTheDocument();
    expect(within(side).getByRole("button", { name: "Toggle light or dark theme" })).toBeInTheDocument();
    expect(within(side).getByRole("button", { name: "Sign out" })).toBeInTheDocument();
  });
});

describe("narrow window: one column and a sheet", () => {
  it("has no detail until a task is opened, then shows it over the page and closes on Escape", async () => {
    const { user } = await mountApp();
    await gotoSection(user, /^Task Board/);
    expect(screen.queryByRole("complementary", { name: "Task detail" })).toBeNull();
    expect(screen.queryByRole("separator")).toBeNull();

    await user.click(screen.getByRole("button", { name: TASK }));
    expect(within(detail()).getByTestId("task-detail")).toHaveTextContent(TASK);
    expect(detail()).toHaveFocus();
    // The board is still there underneath: the sheet covers, it does not replace.
    expect(screen.getByRole("tabpanel", { name: "Task Board" })).toBeInTheDocument();

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("complementary", { name: "Task detail" })).toBeNull();
  });
});
