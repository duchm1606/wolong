import { describe, expect, it } from "vitest";
import { host, row, viewDoc } from "../test/fixtures";
import { buildFleet, buildQueue, UNPLACED_HOST_ID } from "./fleet";
import type { FleetAgent } from "../components/confluence/agent-fleet";

const seats = (...s: string[]) => ({ activeSeats: s, recordedAssumptions: [], recentEvents: [] });

function doc() {
  const d = viewDoc();
  d.hosts = [host({ hostId: "h1", label: "one", quotaUsed: 2, quotaLimit: 4 }), host({ hostId: "h2", label: "two", status: "partitioned", quotaUsed: 0, quotaLimit: 0, openTasksLimit: 0 }), host({ hostId: "h3", label: "three", status: "draining" }), host({ hostId: "h4", label: "four", status: "dead" })];
  d.board.rows = [
    row({ taskId: "a", title: "A", status: "active", homeHostId: "h1" }),
    row({ taskId: "b", title: "B", status: "parked_needs_decision", homeHostId: "h1" }),
    row({ taskId: "c", title: "C", status: "frozen_partition", homeHostId: "h2" }),
    row({ taskId: "d", title: "D", status: "done", homeHostId: "h1" }),
    row({ taskId: "e", title: "E", status: "parked_waiting", homeHostId: "h-unknown" }),
    row({ taskId: "f", title: "F", status: "active", homeHostId: undefined }),
    row({ taskId: "g", title: "G", status: "parked_blocked", homeHostId: "h1" }),
  ];
  d.details = { a: seats("lead", "scout"), b: seats("scout"), c: seats(), d: seats(), e: seats(), f: seats(), g: seats() };
  return d;
}
const byId = (list: FleetAgent[], id: string) => list.find((a) => a.id === id)!;

describe("buildFleet", () => {
  it("nests hosts -> tasks homed there -> active seats, leaving done tasks out by default", () => {
    const f = buildFleet(doc());
    const h1 = byId(f, "host:h1");
    expect(h1.children!.map((t) => t.taskId)).toEqual(["a", "b", "g"]);
    expect(byId(h1.children!, "task:a").children!.map((s) => s.name)).toEqual(["lead", "scout"]);
    expect(buildFleet(doc(), { showDone: true }).find((a) => a.id === "host:h1")!.children!.map((t) => t.taskId)).toEqual(["a", "b", "d", "g"]);
  });

  it("collects tasks with no known home host under an explicit 'unplaced' node, and never hides them", () => {
    const f = buildFleet(doc());
    const un = byId(f, UNPLACED_HOST_ID);
    expect(un.children!.map((t) => t.taskId)).toEqual(["e", "f"]);
    expect(un.label).toBe("Unplaced");
    const d = doc();
    d.board.rows = d.board.rows.filter((r) => r.homeHostId !== undefined && r.homeHostId !== "h-unknown");
    expect(buildFleet(d).some((a) => a.id === UNPLACED_HOST_ID)).toBe(false);
  });

  it("does not collide with a real host whose hostId is '-'", () => {
    const d = viewDoc();
    d.hosts = [host({ hostId: "-", label: "dash host" })];
    d.board.rows = [row({ taskId: "homed", status: "active", homeHostId: "-" }), row({ taskId: "unplaced", status: "active", homeHostId: undefined })];
    d.details = { homed: seats(), unplaced: seats() };
    const f = buildFleet(d);
    expect(UNPLACED_HOST_ID).not.toBe("host:-");
    expect(byId(f, "host:-").children!.map((t) => t.taskId)).toEqual(["homed"]);
    expect(byId(f, UNPLACED_HOST_ID).children!.map((t) => t.taskId)).toEqual(["unplaced"]);
    expect(new Set(f.map((a) => a.id)).size).toBe(f.length);
  });

  it("maps wire states to status + wording without inventing anything", () => {
    const f = buildFleet(doc());
    expect(byId(f, "host:h1")).toMatchObject({ status: "running", label: "Online", model: "2/4 seat slots", task: "4/8 open tasks" });
    expect(byId(f, "host:h2")).toMatchObject({ status: "failed", label: "Partitioned", model: "0/∞ seat slots" });
    expect(byId(f, "host:h3")).toMatchObject({ status: "waiting", label: "Draining" });
    expect(byId(f, "host:h4")).toMatchObject({ status: "stopped", label: "Dead" });
    const t = (id: string) => f.flatMap((h) => h.children ?? []).find((x) => x.taskId === id)!;
    expect(t("a")).toMatchObject({ status: "running", label: "Running" });
    expect(t("b")).toMatchObject({ status: "waiting", label: "Needs decision" });
    expect(t("c")).toMatchObject({ status: "failed", label: "Frozen" });
    expect(t("e")).toMatchObject({ status: "queued", label: "Waiting" });
    expect(t("f")).toMatchObject({ status: "queued", label: "No active seat" });
    expect(t("g")).toMatchObject({ status: "failed", label: "Blocked" });
    const all = (n: FleetAgent): FleetAgent[] => [n, ...(n.children ?? []).flatMap(all)];
    expect(f.flatMap(all).every((n) => n.cost === undefined)).toBe(true);
  });

  it("timers are anchored to the daemon's own timestamps", () => {
    const d = doc();
    const f = buildFleet(d);
    expect(byId(f, "host:h1").started).toBe(d.hosts[0]!.lastHeartbeatAt);
    expect(byId(byId(f, "host:h1").children!, "task:a").started).toBe(d.board.rows[0]!.updatedAt);
    expect(byId(byId(f, "host:h1").children!, "task:a").children![0]!.started).toBeUndefined(); // seats carry no timestamp, so none is shown
  });
});

describe("buildQueue", () => {
  it("reports summary slots, active seats, parked work and per-host lanes", () => {
    const q = buildQueue(doc());
    const stat = (l: string) => q.stats.find((s) => s.label === l)!;
    expect(stat("Seat slots").value).toBe("3/6");
    expect(stat("Active seats").value).toBe("3");
    expect(stat("Parked").value).toBe("4"); // b, c, e, g (d is done)
    expect(q.running).toBe(3);
    expect(q.lanes.map((l) => [l.id, l.used, l.capacity, l.tone])).toEqual([["h1", 2, 4, "ok"], ["h2", 0, 0, "error"], ["h3", 2, 4, "warn"], ["h4", 2, 4, "error"]]);
  });

  it("groups queued/parked work by why it waits; running work and done work are not queued", () => {
    const q = buildQueue(doc());
    const ids = (g: string) => q.groups.find((x) => x.id === g)!.jobs.map((j) => j.id);
    expect(ids("needs_decision")).toEqual(["b"]);
    expect(ids("blocked")).toEqual(["g"]);
    expect(ids("frozen")).toEqual(["c"]);
    expect(ids("waiting")).toEqual(["e"]);
    expect(ids("no_seat")).toEqual(["f"]);
    expect(q.groups.flatMap((g) => g.jobs.map((j) => j.id))).not.toContain("a"); // has a running seat
    expect(q.groups.flatMap((g) => g.jobs.map((j) => j.id))).not.toContain("d"); // done
  });

  it("flags a full or nearly full slot pool", () => {
    const d = doc();
    d.summary.slotsUsed = 6;
    d.summary.slotsCapacity = 6;
    expect(buildQueue(d).stats.find((s) => s.label === "Seat slots")!.tone).toBe("error");
    d.summary.slotsUsed = 5;
    expect(buildQueue(d).stats.find((s) => s.label === "Seat slots")!.tone).toBe("warn");
    d.summary.slotsUsed = 1;
    expect(buildQueue(d).stats.find((s) => s.label === "Seat slots")!.tone).toBe("ok");
  });
});
