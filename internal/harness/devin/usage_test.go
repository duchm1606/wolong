package devin_test

import (
	"context"
	"testing"

	"github.com/duchoang/wolong/internal/harness"
)

func usageOf(t *testing.T, seat harness.Seat) harness.Usage {
	t.Helper()
	r, ok := seat.Session.(harness.UsageReporter)
	if !ok {
		t.Fatalf("%T does not implement harness.UsageReporter", seat.Session)
	}
	return r.Usage()
}

func launchFakeACP(t *testing.T, opts string) harness.Seat {
	t.Helper()
	d, _ := fake(t, opts, nil)
	seat, err := d.Launch(context.Background(), spec(t))
	if err != nil {
		t.Fatal(err)
	}
	waitOK(t, seat)
	return seat
}

func TestACPUsageUpdatesAccumulateAndOutputStaysThePlainTranscript(t *testing.T) {
	seat := launchFakeACP(t, "usage_updates")
	if got, want := seat.Session.Output(), "Hello \n[tool: Read main.go]\nworld"; got != want {
		t.Fatalf("transcript changed: %q want %q", got, want)
	}
	u := usageOf(t, seat)
	if !u.Reported || u.InputTokens != 15 || u.OutputTokens != 9 || u.CacheReadTokens != 11 || u.CacheWriteTokens != 5 {
		t.Fatalf("usage = %+v, want the two updates accumulated", u)
	}
	if u.CostUSD == nil || *u.CostUSD != 0.02 {
		t.Fatalf("cost = %v, want the newest reported cost", u.CostUSD)
	}
	if u.Model != "swe-test" {
		t.Fatalf("model = %q", u.Model)
	}
}

func TestFinalPromptUsageReplacesAccumulatedUpdates(t *testing.T) {
	seat := launchFakeACP(t, "usage_updates,usage_result")
	u := usageOf(t, seat)
	if !u.Reported || u.InputTokens != 100 || u.OutputTokens != 50 || u.CacheReadTokens != 80 || u.CacheWriteTokens != 20 {
		t.Fatalf("usage = %+v, want the final prompt result rather than summed progress", u)
	}
	if u.CostUSD == nil || *u.CostUSD != 0.5 {
		t.Fatalf("cost = %v", u.CostUSD)
	}
	if u.Model != "final-model" {
		t.Fatalf("model = %q", u.Model)
	}
}

func TestACPUsageSnapshotsUseTheNewestTotal(t *testing.T) {
	seat := launchFakeACP(t, "usage_snapshots")
	u := usageOf(t, seat)
	if !u.Reported || u.InputTokens != 31 || u.OutputTokens != 14 || u.CacheReadTokens != 20 || u.CacheWriteTokens != 6 {
		t.Fatalf("usage = %+v, want the newest cumulative snapshot", u)
	}
	if u.CostUSD != nil {
		t.Fatalf("missing cost became %v", *u.CostUSD)
	}
}

func TestACPResultUsageWithoutCostLeavesCostUnknown(t *testing.T) {
	seat := launchFakeACP(t, "usage_result_no_cost")
	u := usageOf(t, seat)
	if !u.Reported || u.InputTokens != 12 || u.OutputTokens != 6 || u.CacheReadTokens != 9 || u.CacheWriteTokens != 4 {
		t.Fatalf("usage = %+v", u)
	}
	if u.CostUSD != nil {
		t.Fatalf("a missing cost is unknown, not zero: %v", *u.CostUSD)
	}
}

func TestACPExplicitZeroCostIsKept(t *testing.T) {
	seat := launchFakeACP(t, "usage_zero_cost")
	u := usageOf(t, seat)
	if u.CostUSD == nil || *u.CostUSD != 0 {
		t.Fatalf("an explicit zero cost is reported, not unknown: %v", u.CostUSD)
	}
}

func TestACPStandardCostObjectIsReadAsUSD(t *testing.T) {
	seat := launchFakeACP(t, "usage_cost_object")
	u := usageOf(t, seat)
	if !u.Reported || u.CostUSD == nil || *u.CostUSD != 0.045 {
		t.Fatalf("usage = %+v cost = %v", u, u.CostUSD)
	}
	if u.InputTokens != 0 || u.OutputTokens != 0 {
		t.Fatalf("context-window used/size are not turn input/output tokens: %+v", u)
	}
}

func TestACPInvalidFiguresAreIgnored(t *testing.T) {
	seat := launchFakeACP(t, "usage_invalid")
	u := usageOf(t, seat)
	if !u.Reported {
		t.Fatal("an explicit usage object was not reported")
	}
	if u.InputTokens != 0 || u.OutputTokens != 6 || u.CacheReadTokens != 0 || u.CacheWriteTokens != 4 {
		t.Fatalf("negative figures leaked: %+v", u)
	}
	if u.CostUSD != nil {
		t.Fatalf("overflow cost became %v", *u.CostUSD)
	}
	if u.Model != "invalid-cost-model" {
		t.Fatalf("model = %q", u.Model)
	}
}

func TestACPWithoutUsageIsUnreported(t *testing.T) {
	seat := launchFakeACP(t, "")
	u := usageOf(t, seat)
	if u.Reported || u.CostUSD != nil || u.InputTokens != 0 || u.OutputTokens != 0 || u.CacheReadTokens != 0 || u.CacheWriteTokens != 0 || u.Model != "" {
		t.Fatalf("ACP without usage must not invent usage: %+v", u)
	}
}
