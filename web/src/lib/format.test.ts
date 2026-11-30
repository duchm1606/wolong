import { describe, expect, it } from "vitest";
import { costLabel, reportedRunCount } from "./format";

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
