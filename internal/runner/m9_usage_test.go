package runner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/harness"
)

// usageSession is a session that, like a harness that can say what a run cost,
// implements harness.UsageReporter.
type usageSession struct {
	harness.Session
	u harness.Usage
}

func (s usageSession) Usage() harness.Usage { return s.u }

func reportedUsage(u harness.Usage) func(harness.Session) harness.Session {
	return func(s harness.Session) harness.Session { return usageSession{Session: s, u: u} }
}

// Every seat run reports what it consumed, once its session has ended: a seat
// whose session can say reports "reported" with its figures, one that cannot
// reports "unavailable" with no figures at all (an absent cost is NULL, not 0).
func TestSeatRunsReportUsageReportedAndUnavailable(t *testing.T) {
	g := newRig(t)
	g.rule("risky", "*danger*", "builder_verifier")
	cost := 0.0123
	b := &m9Driver{wrap: reportedUsage(harness.Usage{Reported: true, InputTokens: 1200, OutputTokens: 340, CacheReadTokens: 50, CacheWriteTokens: 7, CostUSD: &cost, Model: "model-ran"})}
	c := &m9Driver{} // its sessions cannot report
	g.wrapDrivers(b, c)
	task := g.task("M9-U1", "danger zone change")

	g.step(func() bool { return g.status(task) == "done" })

	if n := g.count(`SELECT COUNT(*) FROM seat_usage WHERE task_id=?`, task); n != 2 {
		t.Fatalf("usage rows = %d, want 2 (the builder and its reviewer)", n)
	}
	row := func(seat string) string {
		return g.str(`SELECT role||'|'||driver_id||'|'||model||'|'||lease_epoch||'|'||usage_source||'|'||input_tokens||'|'||output_tokens||'|'||cache_read_tokens||'|'||cache_write_tokens||'|'||COALESCE(cost_usd,'NULL')||'|'||host_id FROM seat_usage WHERE task_id=? AND seat_id=?`, task, seat)
	}
	if got, want := row(contract.LeadSeatID), "builder|codex|model-ran|1|reported|1200|340|50|7|0.0123|host_local"; got != want {
		t.Fatalf("builder usage = %q, want %q", got, want)
	}
	if got, want := row("verifier-1"), "verifier|claude-code||1|unavailable|0|0|0|0|NULL|host_local"; got != want {
		t.Fatalf("reviewer usage = %q, want %q", got, want)
	}
	if n := g.count(`SELECT COUNT(*) FROM seat_usage WHERE task_id=? AND duration_ms < 0`, task); n != 0 {
		t.Fatal("a negative duration was reported")
	}
}

// A reported run with tokens but no price keeps the cost unknown.
func TestUsageWithoutAPriceKeepsTheCostUnknown(t *testing.T) {
	g := newRig(t)
	g.wrapDrivers(&m9Driver{wrap: reportedUsage(harness.Usage{Reported: true, InputTokens: 10, OutputTokens: 5})}, &m9Driver{})
	task := g.task("M9-U2", "plain change")

	g.step(func() bool { return g.status(task) == "done" })

	if got := g.str(`SELECT usage_source||'|'||input_tokens||'|'||COALESCE(cost_usd,'NULL') FROM seat_usage WHERE task_id=?`, task); got != "reported|10|NULL" {
		t.Fatalf("usage = %q", got)
	}
}

// A usage report that Core refuses (or cannot be sent) never fails or delays the task.
type usageFailingCore struct {
	CoreClient
	calls int
}

func (c *usageFailingCore) RecordSeatUsage(context.Context, contract.RecordSeatUsageRequest) (contract.RecordSeatUsageResponse, error) {
	c.calls++
	return contract.RecordSeatUsageResponse{}, errors.New("core is unreachable")
}

func TestUsageReportingIsBestEffort(t *testing.T) {
	g := newRig(t)
	core := &usageFailingCore{CoreClient: g.r.cfg.Core}
	g.r.cfg.Core = core
	task := g.task("M9-U3", "plain change")

	g.step(func() bool { return g.status(task) == "done" })

	if core.calls == 0 {
		t.Fatal("usage was never reported")
	}
	if !strings.Contains(g.log.String(), "usage not recorded") {
		t.Fatalf("the failure was not logged:\n%s", g.log.String())
	}
}

// The same seat run reported twice is recorded once; two runs never share a key.
func TestSeatUsageKeyIdentifiesOneRun(t *testing.T) {
	at := time.Unix(1700000000, 123)
	key := seatUsageKey("host_a", "task_1", "lead", 2, 4242, at)
	if key != seatUsageKey("host_a", "task_1", "lead", 2, 4242, at) {
		t.Fatal("the key of one run is not stable")
	}
	for name, other := range map[string]string{
		"host":    seatUsageKey("host_b", "task_1", "lead", 2, 4242, at),
		"task":    seatUsageKey("host_a", "task_2", "lead", 2, 4242, at),
		"seat":    seatUsageKey("host_a", "task_1", "verifier-1", 2, 4242, at),
		"epoch":   seatUsageKey("host_a", "task_1", "lead", 3, 4242, at),
		"process": seatUsageKey("host_a", "task_1", "lead", 2, 4243, at),
		"start":   seatUsageKey("host_a", "task_1", "lead", 2, 4242, at.Add(time.Nanosecond)),
	} {
		if other == key {
			t.Fatalf("two runs that differ in their %s share a key", name)
		}
	}
	if long := seatUsageKey(strings.Repeat("h", 500), strings.Repeat("t", 500), strings.Repeat("s", 500), 1, 1, at); len(long) > 256 {
		t.Fatalf("a key of %d bytes exceeds what Core accepts", len(long))
	}
}

type endedSession struct{ harness.Session }

func (endedSession) PID() int { return 4242 }

func TestRepeatedUsageReportOfOneRunIsRecordedOnce(t *testing.T) {
	g := newRig(t)
	task := g.task("M9-U4", "plain change")
	started := time.Now().Add(-time.Second)
	spec := harness.SeatSpec{TaskID: task, SeatID: contract.LeadSeatID, Role: RoleBuilder}
	route := Route{DriverID: "codex", Model: "m"}
	for i := 0; i < 3; i++ {
		g.r.reportSeatUsage(spec, route, 1, endedSession{}, started)
	}
	if n := g.count(`SELECT COUNT(*) FROM seat_usage WHERE task_id=?`, task); n != 1 {
		t.Fatalf("usage rows after three reports of one run = %d", n)
	}
	// endedSession cannot say what it consumed: an unavailable run, so it
	// contributes no figure at all, its wall-clock duration included.
	if got := g.str(`SELECT usage_source||'|'||duration_ms FROM seat_usage WHERE task_id=?`, task); got != "unavailable|0" {
		t.Fatalf("usage of a session that cannot report = %q, want unavailable with no duration", got)
	}
}

type reportingSession struct{ endedSession }

func (reportingSession) Usage() harness.Usage {
	return harness.Usage{Reported: true, InputTokens: 11, OutputTokens: 5}
}

// A run that reports carries the time it took; one that cannot report carries no
// duration, so a total of seat time only ever sums what was measured.
func TestOnlyReportedUsageCarriesADuration(t *testing.T) {
	g := newRig(t)
	task := g.task("M9-U4b", "plain change")
	started := time.Now().Add(-2 * time.Second)
	route := Route{DriverID: "codex", Model: "m"}
	g.r.reportSeatUsage(harness.SeatSpec{TaskID: task, SeatID: contract.LeadSeatID, Role: RoleBuilder}, route, 1, reportingSession{}, started)
	g.r.reportSeatUsage(harness.SeatSpec{TaskID: task, SeatID: "verifier-1", Role: RoleVerifier}, route, 1, endedSession{}, started)

	if got := g.count(`SELECT duration_ms FROM seat_usage WHERE task_id=? AND usage_source='reported'`, task); got < 2000 {
		t.Fatalf("reported duration = %dms, want at least the two seconds the run took", got)
	}
	if got := g.count(`SELECT duration_ms FROM seat_usage WHERE task_id=? AND usage_source='unavailable'`, task); got != 0 {
		t.Fatalf("unavailable duration = %dms, want 0", got)
	}
}

// A seat placed on another host reports from THAT host; a scout reports too.
func TestPlacedReviewerAndScoutReportUsage(t *testing.T) {
	g := newRig(t)
	g.rule("risky", "danger*", "builder_verifier")
	h := g.addRemote("host_z", false, "")
	cost := 0.5
	host := &m9Driver{Driver: h.drv, wrap: reportedUsage(harness.Usage{Reported: true, InputTokens: 9, OutputTokens: 3, CostUSD: &cost})}
	h.r.cfg.Registry = registryOf2(t, host)
	h.run(t)
	task := g.task("M9-U5", "danger zone change")

	g.step(func() bool { return g.status(task) == "done" })

	if got := g.str(`SELECT host_id||'|'||usage_source||'|'||input_tokens||'|'||cost_usd FROM seat_usage WHERE task_id=? AND seat_id='verifier-1'`, task); got != "host_z|reported|9|0.5" {
		t.Fatalf("placed reviewer usage = %q", got)
	}
	if got := g.str(`SELECT host_id FROM seat_usage WHERE task_id=? AND seat_id='lead'`, task); got != "host_local" {
		t.Fatalf("builder usage reported by %q", got)
	}
}

func TestScoutReportsUsage(t *testing.T) {
	g := newRig(t)
	res, err := g.env.E.IngestSignal(context.Background(), g.env.Signal(coretest.ConnB, contract.WorkRequested, "issue", "M9-U6"))
	if err != nil || !res.Created || res.WriteAuthority {
		t.Fatalf("setup: %+v %v", res, err)
	}
	g.step(func() bool {
		return g.count(`SELECT COUNT(*) FROM seat_usage WHERE task_id=? AND seat_id='scout'`, res.TaskID) == 1
	})
	if got := g.str(`SELECT role||'|'||usage_source FROM seat_usage WHERE task_id=?`, res.TaskID); got != "scout|unavailable" {
		t.Fatalf("scout usage = %q", got)
	}
}
