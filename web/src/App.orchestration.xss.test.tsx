import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { NOW, host, inboxItem, row, tailView, viewDoc } from "./test/fixtures";
import { mountApp } from "./test/render";

const SCRIPT = "<script>window.__xss='script'</script>";
const IMG = '<img src=x onerror="window.__xss=\'img\'">';
const SVG = '"><svg onload="window.__xss=\'svg\'">';

function hostile() {
  const doc = viewDoc();
  doc.board.rows = [
    row({ taskId: "task_h", title: `T ${SCRIPT}`, status: "active", writeAuthority: true, externalRef: { kind: "issue", id: `ID ${IMG}`, url: "javascript:window.__xss='href'" }, homeHostId: "host_h", allowedActions: [] }),
    row({ taskId: "task_ok", title: "linked", status: "active", writeAuthority: true, externalRef: { kind: "issue", id: "OK-1", url: "https://tracker.example/OK-1" }, homeHostId: "host_h", allowedActions: [] }),
    row({ taskId: "task_data", title: "data ref", status: "active", writeAuthority: true, externalRef: { kind: "issue", id: "DATA-1", url: "data:text/html,<script>alert(1)</script>" }, homeHostId: "host_h", allowedActions: [] }),
  ];
  doc.decisionInbox = [
    inboxItem({ taskId: "task_h", summary: `S ${IMG}`, evidence: [`E1 ${SCRIPT}`, `E2 ${SVG}`], choices: [{ choiceId: "c1", label: `L ${SCRIPT}` }], defaultChoiceId: "c1", costOfWaiting: `C ${IMG}`, pendingAmendments: [{ amendmentId: "a1", untrustedText: `A ${SCRIPT}`, at: 1 }] }),
    inboxItem({ decisionId: "dec_2", taskId: "task_h", authorityTier: "irreversible", summary: `S2 ${IMG}`, evidence: [`E3 ${SVG}`], choices: [{ choiceId: "c2", label: `L2 ${IMG}` }], defaultChoiceId: "c2", costOfWaiting: `C2 ${SCRIPT}` }),
  ];
  doc.hosts = [host({ hostId: "host_h", label: `H ${IMG}`, harnesses: [SCRIPT], allowedActions: [] })];
  doc.details = Object.fromEntries(doc.board.rows.map((r) => [r.taskId, { activeSeats: [`seat ${SCRIPT}`, "lead"], recordedAssumptions: [], recentEvents: [{ seq: 1, at: NOW, kind: `k ${SVG}`, summary: `ev ${IMG}` }] }]));
  return doc;
}

const inertDom = () => {
  expect((window as unknown as { __xss?: string }).__xss).toBeUndefined();
  expect(document.querySelector("script, img")).toBeNull();
  expect(document.querySelector("svg[onload], [onerror], [onload], [onclick]")).toBeNull();
  expect(document.querySelectorAll('a[href^="javascript" i], a[href^="data:" i], a[href^="vbscript" i]')).toHaveLength(0);
  expect(screen.queryAllByRole("link").every((a) => /^https?:/.test(a.getAttribute("href") ?? ""))).toBe(true);
};

describe("orchestration renders untrusted text inertly", () => {
  it("titles, refs, seat ids, hosts, events, decisions, evidence, choices, amendments and tail text are plain text", async () => {
    await mountApp(hostile(), (d) => {
      d.state.tail = tailView({ taskId: "task_h", lines: [{ at: NOW, kind: "output", text: `TAIL ${SCRIPT}`, seq: 1 }, { at: NOW, kind: `weird ${IMG}`, text: `TAIL2 ${IMG}`, seq: 2 }] });
    });
    // let the monitors' first tail poll land
    await waitFor(() => expect(screen.getAllByText(`TAIL ${SCRIPT}`).length).toBeGreaterThan(0));
    for (const text of [`T ${SCRIPT}`, `H ${IMG}`, `S ${IMG}`, `S2 ${IMG}`, `E1 ${SCRIPT}`, `E2 ${SVG}`, `E3 ${SVG}`, `C ${IMG}`, `TAIL2 ${IMG}`]) {
      expect(screen.getAllByText(text, { exact: false }).length, text).toBeGreaterThan(0);
    }
    expect(screen.getByRole("option", { name: new RegExp("L <script>") })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: new RegExp("L2 <img") })).toBeInTheDocument();
    expect(screen.getAllByText(`seat ${SCRIPT}`, { exact: false }).length).toBeGreaterThan(0);
    inertDom();
  });

  it("only http(s) externalRef URLs become links in the thinking preview; the task list shows the ref as text", async () => {
    await mountApp(hostile(), (d) => (d.state.tail = tailView({ taskId: "task_h", lines: [] })));
    await waitFor(() => expect(screen.getAllByRole("link", { name: /OK-1/ }).length).toBeGreaterThan(0)); // the preview source chip
    for (const a of screen.getAllByRole("link", { name: /OK-1/ })) {
      expect(a).toHaveAttribute("href", "https://tracker.example/OK-1");
      expect(a).toHaveAttribute("target", "_blank");
      expect(a.getAttribute("rel")).toMatch(/noopener/);
    }
    expect(screen.queryByRole("link", { name: /DATA-1/ })).toBeNull();
    expect(screen.getAllByText(/DATA-1/).length).toBeGreaterThan(0); // still shown as text
    expect(screen.queryByRole("link", { name: /ID </ })).toBeNull();
    inertDom();
  });

  it("seat activity previews are framed as untrusted", async () => {
    await mountApp(hostile(), (d) => (d.state.tail = tailView({ taskId: "task_h", lines: [{ at: NOW, kind: "output", text: "hello", seq: 1 }] })));
    const mon = await screen.findByTestId("monitor-task_h");
    const frame = (await within(mon).findByText("hello")).closest("[data-untrusted]");
    expect(frame).not.toBeNull();
    expect(frame).toHaveTextContent(/untrusted/i);
  });
});

describe("source guard", () => {
  const files: string[] = [];
  const walk = (dir: string) => {
    for (const f of readdirSync(dir)) {
      const p = join(dir, f);
      if (statSync(p).isDirectory()) walk(p);
      else if (/\.(tsx?|jsx?)$/.test(f) && !/\.test\./.test(f)) files.push(p);
    }
  };
  walk(__dirname);
  const read = (p: string) => readFileSync(p, "utf8");

  it("has no @ts-nocheck / @ts-ignore / @ts-expect-error directive, eval or Function constructors anywhere in src", () => {
    expect(files.length).toBeGreaterThan(30);
    const directive = /^\s*\/[/*]\s*@ts-(nocheck|ignore|expect-error)/m; // a real directive, not a comment that mentions one
    const bad = files.filter((p) => directive.test(read(p)) || /\beval\s*\(|new Function\s*\(|\bdocument\.write\b/.test(read(p)));
    expect(bad).toEqual([]);
  });

  it("every file that renders an href validates it with safeHttpUrl", () => {
    // <style href="key"> is React's stylesheet-hoisting key, not a URL anyone can follow.
    const withHref = files.filter((p) => /\bhref=/.test(read(p).replace(/<style href="[\w-]+"/g, "<style")));
    expect(withHref.length).toBeGreaterThan(0);
    // stat-card is the upstream file, unmodified: it can link a whole card through an `href` prop. That prop is
    // closed off instead of patched: only stats/kit.tsx may import the card, and kit.tsx never passes an href.
    const statCard = "confluence/stat-card/index.tsx";
    expect(withHref.filter((p) => !p.endsWith(statCard) && !/safeHttpUrl/.test(read(p)))).toEqual([]);
    const importers = files.filter((p) => /from "[^"]*\/stat-card"/.test(read(p)));
    expect(importers.map((p) => p.replace(/^.*src\//, ""))).toEqual(["components/stats/kit.tsx"]);
    expect(read(importers[0]!)).not.toMatch(/\bhref\b/);
  });

  it("adapted Confluence components carry their provenance header", () => {
    for (const name of ["agent-fleet", "agent-monitor", "agent-queue", "thinking-state", "decision-card"]) {
      const p = files.find((f) => f.endsWith(`confluence/${name}.tsx`));
      expect(p, name).toBeDefined();
      expect(read(p!).slice(0, 1200)).toMatch(/cavaldos\/confluenceUI/);
    }
  });
});
