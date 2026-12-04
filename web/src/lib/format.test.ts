import { describe, expect, it } from "vitest";
import { costLabel, eventLabel, reportedRunCount, sentence } from "./format";

describe("usage run and cost accounting", () => {
  it("counts only usage-reporting runs as reported runs", () => {
    expect(reportedRunCount({ records: 10, unavailableRecords: 2 })).toBe(8);
    expect(reportedRunCount({ records: 1, unavailableRecords: 3 })).toBe(0);
  });

  it("treats unavailable runs as unknown cost, never as free", () => {
    const cost = costLabel({ records: 10, unavailableRecords: 2, costRecords: 8, costUsd: 5 });
    expect(cost.kind).toBe("partial");
    expect(cost.text).toBe("≥ $5.00");
    expect(cost.note).toContain("8 of 10");
  });
});

describe("sentence", () => {
  it("turns wire values and server labels into sentence case", () => {
    expect(sentence("PARKED")).toBe("Parked");
    expect(sentence("half_open")).toBe("Half open");
    expect(sentence("online")).toBe("Online");
    expect(sentence("Needs Decision")).toBe("Needs decision");
    expect(sentence("")).toBe("");
  });

  it("leaves acronyms inside mixed-case text alone", () => {
    expect(sentence("Waiting (CI / Quota)")).toBe("Waiting (CI / quota)");
  });
});

describe("eventLabel", () => {
  it("reads a ledger event kind as words", () => {
    expect(eventLabel("task.facts_recorded")).toBe("Task facts recorded");
    expect(eventLabel("")).toBe("Event");
  });
});
