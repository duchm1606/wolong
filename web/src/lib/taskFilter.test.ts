import { describe, expect, it } from "vitest";
import { row } from "../test/fixtures";
import { matchesTask } from "./taskFilter";

describe("matchesTask", () => {
  const r = row({ taskId: "task_77f3", title: "Build Your Own Mini-Git", status: "parked_blocked", homeHostId: "host_local", projectId: "proj_local", externalRef: { kind: "issue", id: "BYOX-3", url: "" } });

  it("matches everything on an empty or blank query", () => {
    expect(matchesTask(r, "")).toBe(true);
    expect(matchesTask(r, "   ")).toBe(true);
  });

  it("finds a task by title, id, tracker ref, host, project or status, ignoring case", () => {
    for (const q of ["mini-git", "TASK_77", "byox-3", "host_local", "proj_local", "blocked", "parked blocked"]) expect(matchesTask(r, q), q).toBe(true);
  });

  it("needs every word to appear, in any order", () => {
    expect(matchesTask(r, "git blocked")).toBe(true);
    expect(matchesTask(r, "blocked git")).toBe(true);
    expect(matchesTask(r, "git redis")).toBe(false);
  });
});
