import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import AgentFleet, { type FleetAgent } from "./agent-fleet";
import AgentMonitor from "./agent-monitor";
import AgentQueue from "./agent-queue";
import ApprovalCard from "./approval-card";
import DecisionCard from "./decision-card";
import ThinkingState from "./thinking-state";

const HOSTILE_HREFS = ["javascript:alert(1)", "JaVaScRiPt:alert(1)", " javascript:alert(1)", "java\nscript:alert(1)", "data:text/html,<script>alert(1)</script>", "vbscript:x", "file:///etc/passwd", "//evil.example/x", "/relative", ""];

describe("thinking-state: every href goes through safeHttpUrl", () => {
  it.each(HOSTILE_HREFS)("%j never becomes a link", (href) => {
    const { container } = render(<ThinkingState status="thinking" steps={[{ kind: "search", label: "Looking", sources: [{ label: "evil", href }], moreSources: [{ label: "evil2", href }] }]} />);
    expect(container.querySelectorAll("a")).toHaveLength(0);
    expect(container.innerHTML).not.toMatch(/javascript:|vbscript:|data:text/i);
    expect(screen.getByText("evil")).toBeInTheDocument(); // still readable, just inert
  });

  it("links http(s) with a safe rel/target, including the expandable 'more' sources", async () => {
    render(<ThinkingState status="done" steps={[{ kind: "search", label: "Looking", sources: [{ label: "ok", href: "https://tracker.example/a?b=1" }], moreSources: [{ label: "more", href: "javascript:alert(1)" }, { label: "more2", href: "http://x.example" }] }]} />);
    const ok = screen.getByRole("link", { name: /ok/ });
    expect(ok).toHaveAttribute("href", "https://tracker.example/a?b=1");
    expect(ok).toHaveAttribute("target", "_blank");
    expect(ok.getAttribute("rel")).toMatch(/noopener/);
    expect(ok.getAttribute("rel")).toMatch(/noreferrer/);
    await userEvent.setup().click(screen.getByRole("button", { name: "+2 more" }));
    expect(screen.getAllByRole("link").map((a) => a.getAttribute("href"))).toEqual(["https://tracker.example/a?b=1", "http://x.example/"]);
    expect(screen.getByText("more")).toBeInTheDocument();
    expect(document.querySelectorAll('a[href^="javascript" i]')).toHaveLength(0);
  });

  it("does not echo an unsafe URL in the tooltip either, and renders labels as plain text", () => {
    const { container } = render(<ThinkingState status="thinking" steps={[{ kind: "step", label: "<img src=x onerror=alert(1)>" }, { kind: "search", label: "<b>bold</b>", sources: [{ label: "<script>x</script>", href: "javascript:alert(1)" }] }]} />);
    expect(container.querySelector("img")).toBeNull();
    expect(container.querySelector("script")).toBeNull();
    expect(container.querySelector("b")).toBeNull();
    expect(screen.getByText("<img src=x onerror=alert(1)>")).toBeInTheDocument();
    expect(container.querySelector(".ui-thinkc__tip")).toBeNull();
  });

  it("settles into a 'Worked for' header and live-ticks while thinking", () => {
    const { rerender } = render(<ThinkingState status="thinking" since={Date.now() - 5000} busyLabel="Working" steps={[{ kind: "step", label: "one" }]} />);
    expect(screen.getByText("Working")).toBeInTheDocument();
    expect(screen.getByText("5s")).toBeInTheDocument();
    rerender(<ThinkingState status="done" since={1000} until={66_000} steps={[{ kind: "step", label: "one" }]} />);
    expect(screen.getAllByText("Worked for 1m 05s").length).toBeGreaterThan(0);
  });
});

describe("approval-card (adapted)", () => {
  const choices = [{ id: "a", label: "Allow it" }, { id: "b", label: "Hold off", primary: true }];

  it("offers exactly the caller's choices, marks the default as primary and only acts on a click", async () => {
    const onChoose = vi.fn();
    const user = userEvent.setup();
    render(<ApprovalCard title="Force push?" risk="high" choices={choices} onChoose={onChoose} />);
    expect(screen.getAllByRole("button").map((b) => b.textContent)).toEqual(["Allow it", "Hold off"]);
    expect(screen.getByRole("button", { name: "Hold off" })).toHaveClass("ui-apc__btn--primary");
    await user.keyboard("{Escape}{Control>}{Enter}{/Control}");
    screen.getByRole("group", { name: "Force push?" }).focus();
    await user.keyboard("{Escape}");
    expect(onChoose).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "Allow it" }));
    expect(onChoose).toHaveBeenCalledExactlyOnceWith("a");
  });

  it("is inert when read-only and when busy", () => {
    const { rerender } = render(<ApprovalCard title="t" choices={choices} readOnly onChoose={() => {}} />);
    expect(screen.queryAllByRole("button")).toHaveLength(0);
    expect(screen.getByText(/Hold off/)).toBeInTheDocument();
    rerender(<ApprovalCard title="t" choices={choices} busyChoiceId="a" onChoose={() => {}} />);
    for (const b of screen.getAllByRole("button")) expect(b).toBeDisabled();
  });

  it("renders title, description and details as plain text", () => {
    const { container } = render(<ApprovalCard title="<img src=x onerror=alert(1)>" description="<script>1</script>" details={[{ label: "<b>k</b>", value: "<i>v</i>" }]} choices={choices} onChoose={() => {}} />);
    expect(container.querySelector("img, script, b, i")).toBeNull();
  });
});

describe("decision-card (adapted)", () => {
  const item = { id: "d1", task: "task_1", question: "Keep it?", options: [{ id: "k", title: "Keep" }, { id: "d", title: "Drop", recommended: true }] };

  it("submits only on activation of an option; digits move the selection; no free-text box exists", async () => {
    const onDecide = vi.fn();
    const user = userEvent.setup();
    render(<DecisionCard decisions={[item]} onDecide={onDecide} />);
    expect(screen.queryByRole("textbox")).toBeNull();
    const keep = screen.getByRole("option", { name: /Keep/ });
    const drop = screen.getByRole("option", { name: /Drop/ });
    expect(drop).toHaveAttribute("aria-selected", "true"); // the recommended one starts selected
    keep.focus();
    await user.keyboard("2");
    expect(drop).toHaveFocus();
    await user.keyboard("{ArrowUp}");
    expect(keep).toHaveFocus();
    expect(onDecide).not.toHaveBeenCalled();
    await user.keyboard("{Enter}");
    expect(onDecide).toHaveBeenCalledExactlyOnceWith("d1", "k");
  });

  it("keeps aria-selected and keyboard focus aligned when the parent passes a fresh options array", async () => {
    const user = userEvent.setup();
    const fresh = () => ({ ...item, options: item.options.map((o) => ({ ...o })) });
    const { rerender } = render(<DecisionCard decisions={[fresh()]} onDecide={() => {}} />);
    const keep = () => screen.getByRole("option", { name: /Keep/ });
    const drop = () => screen.getByRole("option", { name: /Drop/ });

    drop().focus();
    await user.keyboard("{ArrowUp}");
    expect(keep()).toHaveFocus();
    expect(keep()).toHaveAttribute("aria-selected", "true");
    expect(drop()).toHaveAttribute("aria-selected", "false");

    rerender(<DecisionCard decisions={[fresh()]} onDecide={() => {}} />);
    expect(keep()).toHaveFocus();
    expect(keep()).toHaveAttribute("aria-selected", "true");
    expect(drop()).toHaveAttribute("aria-selected", "false");

    await user.keyboard("{ArrowDown}");
    expect(drop()).toHaveFocus();
    expect(drop()).toHaveAttribute("aria-selected", "true");
    expect(keep()).toHaveAttribute("aria-selected", "false");

    rerender(<DecisionCard decisions={[fresh()]} onDecide={() => {}} />);
    expect(drop()).toHaveFocus();
    expect(drop()).toHaveAttribute("aria-selected", "true");
    expect(keep()).toHaveAttribute("aria-selected", "false");
  });

  it("read-only options are plain text; busy disables every option", () => {
    const { rerender } = render(<DecisionCard decisions={[{ ...item, readOnly: true }]} onDecide={() => {}} />);
    expect(screen.queryAllByRole("button")).toHaveLength(0);
    expect(screen.queryAllByRole("option")).toHaveLength(0);
    expect(screen.getByText("Drop")).toBeInTheDocument();
    rerender(<DecisionCard decisions={[{ ...item, busyOptionId: "k" }]} onDecide={() => {}} />);
    for (const o of screen.getAllByRole("option")) expect(o).toBeDisabled();
  });

  it("pages between decisions and keeps the index valid when the list shrinks", async () => {
    const user = userEvent.setup();
    const two = [item, { ...item, id: "d2", question: "Second?" }];
    const { rerender } = render(<DecisionCard decisions={two} onDecide={() => {}} />);
    await user.click(screen.getByRole("button", { name: "Next decision" }));
    expect(screen.getByText("Second?")).toBeInTheDocument();
    rerender(<DecisionCard decisions={[item]} onDecide={() => {}} />);
    expect(screen.getByText("Keep it?")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Next decision" })).toBeNull();
  });
});

describe("agent-fleet (adapted)", () => {
  // built per test: the suite pins Date to a fixed clock in beforeEach
  const make = (): FleetAgent[] => [
    { id: "h", name: "box", task: "2/4 slots", status: "running", label: "Online", started: Date.now() - 62_000, startedTitle: "since heartbeat", children: [{ id: "t", taskId: "task_1", name: "<img src=x onerror=1>", task: "task_1", status: "waiting", label: "Needs decision", children: [{ id: "s", taskId: "task_1", name: "scout", task: "seat", status: "running", label: "Active" }] }] },
  ];
  let agents: FleetAgent[];
  beforeEach(() => {
    agents = make();
  });

  it("shows the wire label, a live timer with its meaning, no cost, and reports the selected task", async () => {
    const onSelect = vi.fn();
    const user = userEvent.setup();
    const { container } = render(<AgentFleet agents={agents} onSelect={onSelect} />);
    expect(screen.getByText("Online")).toBeInTheDocument();
    expect(screen.getByText("Needs decision")).toBeInTheDocument();
    expect(container.querySelector(".ui-agfc__time")).toHaveTextContent("1m 02s");
    expect(container.querySelector(".ui-agfc__time")).toHaveAttribute("title", "since heartbeat");
    expect(container.textContent).not.toMatch(/\$/);
    expect(container.querySelector("img")).toBeNull(); // the hostile name is text
    await user.click(screen.getByRole("button", { name: /Open <img/ }));
    expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({ id: "t", taskId: "task_1" }));
    await user.click(screen.getByRole("button", { name: "Open scout" }));
    expect(onSelect).toHaveBeenLastCalledWith(expect.objectContaining({ id: "s", taskId: "task_1" }));
  });

  it("without onSelect, sub-agents are not controls", () => {
    render(<AgentFleet agents={agents} />);
    expect(screen.queryByRole("button", { name: /^Open / })).toBeNull();
  });

  it("only shows a cost when something carries one", () => {
    const { container } = render(<AgentFleet agents={[{ ...agents[0]!, cost: 1.5 }]} />);
    expect(container.textContent).toMatch(/\$1\.50/);
  });
});

describe("agent-monitor and agent-queue (adapted)", () => {
  it("monitor: state, live clock and caller-supplied actions; steps are plain text", () => {
    const { container } = render(
      <AgentMonitor name="<b>x</b>" state="running" since={Date.now() - 65_000} steps={[{ id: "1", label: "<script>1</script>", state: "running", title: "<img>" }]} current="now" actions={<button>Go</button>} />,
    );
    expect(container.querySelector("b, script, img")).toBeNull();
    expect(screen.getByTestId("monitor-clock")).toHaveTextContent("1:05");
    expect(screen.getByRole("button", { name: "Go" })).toBeInTheDocument();
    expect(container.querySelector(".ui-agm")).toHaveAttribute("data-status", "running");
  });

  it("monitor: a finished agent shows no live clock unless it has an end", () => {
    const { rerender } = render(<AgentMonitor name="a" state="finished" since={1000} steps={[]} />);
    expect(screen.queryByTestId("monitor-clock")).toBeNull();
    rerender(<AgentMonitor name="a" state="finished" since={1000} until={66_000} steps={[]} />);
    expect(screen.getByTestId("monitor-clock")).toHaveTextContent("1:05");
  });

  it("queue: lanes, groups and a drill-down callback; names are plain text", async () => {
    const onOpenJob = vi.fn();
    const { container } = render(
      <AgentQueue
        stats={[{ label: "Seat slots", value: "1/2" }]}
        lanes={[{ id: "h", name: "<i>h</i>", statusLabel: "Online", tone: "ok", used: 1, capacity: 2 }]}
        groups={[{ id: "g", label: "Waiting", tone: "muted", jobs: [{ id: "task_1", name: "<img src=x>", since: Date.now() - 3000 }] }, { id: "e", label: "Empty", tone: "ok", jobs: [] }]}
        onOpenJob={onOpenJob}
      />,
    );
    expect(container.querySelector(".ui-agq__lane-name i, img")).toBeNull();
    expect(container.querySelectorAll(".ui-agq__pips i")).toHaveLength(2);
    expect(container.querySelectorAll(".ui-agq__pips i[data-busy]")).toHaveLength(1);
    expect(screen.queryByRole("region", { name: /^Empty/ })).toBeNull(); // empty groups are not drawn
    await userEvent.setup().click(within(screen.getByRole("region", { name: /Waiting: 1/ })).getByRole("button"));
    expect(onOpenJob).toHaveBeenCalledExactlyOnceWith("task_1");
  });
});
