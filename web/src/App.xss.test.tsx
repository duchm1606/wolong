import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { safeHttpUrl } from "./lib/safe-url";
import { gotoSection, mountApp } from "./test/render";
import { alert, connection, host, inboxItem, row, tailView, viewDoc } from "./test/fixtures";

const SCRIPT = "<script>window.__xss='script'</script>";
const IMG = '<img src=x onerror="window.__xss=\'img\'">';
const SVG = '"><svg onload="window.__xss=\'svg\'">';

function hostile() {
  const doc = viewDoc();
  doc.board.rows = [
    row({
      title: `T ${SCRIPT}`,
      externalRef: { kind: "issue", id: `ID ${IMG}`, url: "javascript:window.__xss='href'" },
      allowedActions: [],
    }),
    row({ taskId: "task_http", title: "http ref", externalRef: { kind: "issue", id: "OK-1", url: "https://tracker.example/OK-1" }, status: "active", allowedActions: [] }),
    row({ taskId: "task_data", title: "data ref", externalRef: { kind: "issue", id: "DATA-1", url: "data:text/html,<script>alert(1)</script>" }, status: "active", allowedActions: [] }),
    row({ taskId: "task_ws", title: "ws ref", externalRef: { kind: "issue", id: "WS-1", url: "  JaVaScRiPt:alert(1)" }, status: "active", allowedActions: [] }),
  ];
  doc.decisionInbox = [
    inboxItem({
      summary: `S ${IMG}`,
      evidence: [`E1 ${SCRIPT}`, `E2 ${SVG}`],
      choices: [{ choiceId: "c1", label: `L ${SCRIPT}` }],
      defaultChoiceId: "c1",
      costOfWaiting: `C ${IMG}`,
      pendingAmendments: [{ amendmentId: "a1", untrustedText: `A ${SCRIPT}`, at: 1 }],
    }),
  ];
  doc.hosts = [host({ label: `H ${IMG}`, harnesses: [SCRIPT] })];
  doc.connections = [connection({ lastError: `LE ${SCRIPT}` })];
  doc.alerts = [alert({ message: `AL ${IMG}` })];
  doc.details = {
    task_CORE_184: { activeSeats: [], recordedAssumptions: [], recentEvents: [] },
    [doc.board.rows[0]!.taskId]: {
      activeSeats: [],
      recordedAssumptions: [{ id: "asm", text: `AS ${SCRIPT}`, status: "open" }],
      recentEvents: [{ seq: 1, at: 1, kind: "k", summary: `EV ${IMG}` }],
    },
  };
  return doc;
}

function expectInert() {
  expect((window as unknown as { __xss?: string }).__xss).toBeUndefined();
  expect(document.querySelectorAll("script")).toHaveLength(0);
  expect(document.querySelectorAll("img, svg[onload], [onerror], [onload]")).toHaveLength(0);
  expect(document.body.innerHTML).not.toMatch(/<script/i);
}

describe("untrusted text is rendered as inert text", () => {
  it("decision inbox: summary, evidence, choice labels, cost of waiting, amendments", async () => {
    const { user } = await mountApp(hostile());
    await gotoSection(user, /Decision Inbox/);
    const card = screen.getByRole("article", { name: new RegExp("S <img") });
    expect(within(card).getByText(`S ${IMG}`)).toBeInTheDocument();
    expect(within(card).getByText(`E1 ${SCRIPT}`)).toBeInTheDocument();
    expect(within(card).getByText(`E2 ${SVG}`)).toBeInTheDocument();
    expect(within(card).getByRole("option", { name: (n) => n.includes(`L ${SCRIPT}`) })).toBeInTheDocument();
    expect(within(card).getByText(`C ${IMG}`)).toBeInTheDocument();
    const amend = within(card).getByText(`A ${SCRIPT}`).closest("[data-untrusted]");
    expect(amend).toHaveTextContent("Untrusted external text");
    expectInert();
  });

  it("board, detail (assumptions, events), hosts, connections, alerts", async () => {
    const { user } = await mountApp(hostile());
    await gotoSection(user, /Task Board/);
    expect(screen.getByRole("button", { name: `T ${SCRIPT}` })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: `T ${SCRIPT}` }));
    expect(await screen.findByText(`AS ${SCRIPT}`)).toBeInTheDocument();
    expect(screen.getByText(`EV ${IMG}`)).toBeInTheDocument();
    await gotoSection(user, /Hosts & Connections/);
    expect(screen.getByText(`H ${IMG}`)).toBeInTheDocument();
    expect(screen.getByText(SCRIPT)).toBeInTheDocument(); // harness badge
    expect(screen.getByText(`LE ${SCRIPT}`, { exact: false })).toBeInTheDocument();
    await gotoSection(user, /Alerts/);
    expect(screen.getByText(`AL ${IMG}`)).toBeInTheDocument();
    expectInert();
  });

  it("tail lines render literally", async () => {
    const { user } = await mountApp(hostile(), (d) => {
      d.state.tail = tailView({ lines: [{ at: 1, kind: SCRIPT, text: `TL ${IMG}`, seq: 1 }] });
    });
    await gotoSection(user, /Task Board/);
    await user.click(screen.getByRole("button", { name: `T ${SCRIPT}` }));
    const lines = await screen.findByTestId("tail-lines");
    expect(await within(lines).findByText(`TL ${IMG}`)).toBeInTheDocument();
    expect(within(lines).getByText(SCRIPT)).toBeInTheDocument(); // hostile `kind` is text too
    expectInert();
  });

  it("externalRef.url: only http(s) becomes a link; javascript:/data: are inert text", async () => {
    const { user } = await mountApp(hostile());
    await gotoSection(user, /Task Board/);
    expect(document.querySelectorAll('a[href^="javascript" i], a[href^="data:" i]')).toHaveLength(0);
    const ok = screen.getByRole("link", { name: "issue OK-1" });
    expect(ok).toHaveAttribute("href", "https://tracker.example/OK-1");
    expect(ok).toHaveAttribute("rel", expect.stringContaining("noopener"));
    expect(ok).toHaveAttribute("target", "_blank");
    expect(screen.queryByRole("link", { name: /DATA-1/ })).toBeNull();
    expect(screen.queryByRole("link", { name: /WS-1/ })).toBeNull();
    expect(screen.getByText("issue DATA-1")).toBeInTheDocument(); // still shown, just not clickable
    expect(screen.getAllByRole("link").every((a) => /^https?:/.test(a.getAttribute("href") ?? ""))).toBe(true);
    expectInert();
  });
});

describe("safeHttpUrl", () => {
  it.each([
    ["https://a.example/x?y=1", "https://a.example/x?y=1"],
    ["http://a.example", "http://a.example/"],
    ["javascript:alert(1)", null],
    ["JAVASCRIPT:alert(1)", null],
    [" javascript:alert(1)", null],
    ["java\nscript:alert(1)", null],
    ["java\tscript:alert(1)", null],
    ["data:text/html,hi", null],
    ["vbscript:x", null],
    ["file:///etc/passwd", null],
    ["//evil.example/x", null],
    ["/relative", null],
    ["", null],
    [undefined, null],
  ])("%j -> %j", (input, out) => {
    expect(safeHttpUrl(input as string | undefined)).toBe(out);
  });
});

describe("source guard", () => {
  it("no component feeds untrusted data to dangerouslySetInnerHTML / innerHTML", () => {
    const hits: string[] = [];
    const walk = (dir: string) => {
      for (const f of readdirSync(dir)) {
        const p = join(dir, f);
        if (statSync(p).isDirectory()) walk(p);
        else if (/\.(tsx?|jsx?)$/.test(f) && !/\.test\./.test(f) && /dangerouslySetInnerHTML|\.innerHTML\s*=|insertAdjacentHTML|document\.write/.test(readFileSync(p, "utf8"))) hits.push(p);
      }
    };
    walk(join(__dirname));
    expect(hits).toEqual([]);
  });
});
