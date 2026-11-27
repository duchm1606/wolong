package core_test

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
)

// Milestone 9 seam: the host-initiated blocked escalation, the append-only seat
// usage ledger, and the statistics read out of it.

func blockedReq(id string, epoch int, mut ...func(*contract.EscalateBlockedRequest)) contract.EscalateBlockedRequest {
	r := contract.EscalateBlockedRequest{TaskID: id, LeaseEpoch: epoch, Summary: "the reviewer could not be reached", ErrorExcerpt: "dial tcp 10.0.0.7:443: connect: connection refused"}
	for _, m := range mut {
		m(&r)
	}
	return r
}

// A blocked escalation is fenced, needs the error a human decides on, parks the
// task as parked_blocked (never needs_decision), frees its compute, queues the
// status delivery, and a retry_fresh ruling resumes it.
func TestEscalateBlockedParksBlockedNotNeedsDecision(t *testing.T) {
	v := New(t)
	id := v.Task("BL-1")
	remoteHost(t, v, hostB, 4, readOnlyCaps)
	if taskSlots(v, id) != 1 {
		t.Fatal("fixture: the task holds its Lead slot")
	}
	cards := func() int {
		return v.Count(`SELECT COUNT(*) FROM outbox WHERE task_id=? AND delivery_key LIKE 'wb_%_status_%'`, id)
	}
	cardsBefore := cards()

	// What is refused leaves the task exactly as it was.
	_, err := v.E.EscalateBlocked(bg, hostLocal, blockedReq(id, 1, func(r *contract.EscalateBlockedRequest) { r.ErrorExcerpt = "  \n\t " }))
	wantCode(t, err, "missing_error_excerpt")
	_, err = v.E.EscalateBlocked(bg, hostLocal, blockedReq(id, 1, func(r *contract.EscalateBlockedRequest) { r.ErrorExcerpt = "" }))
	wantCode(t, err, "missing_error_excerpt")
	_, err = v.E.EscalateBlocked(bg, hostLocal, blockedReq(id, 1, func(r *contract.EscalateBlockedRequest) { r.Summary = " " }))
	wantCode(t, err, "missing_summary")
	_, err = v.E.EscalateBlocked(bg, hostLocal, blockedReq(id, 2)) // stale epoch
	wantCode(t, err, "fence_stale_epoch")
	_, err = v.E.EscalateBlocked(bg, hostLocal, blockedReq(id, 0))
	wantCode(t, err, "fence_stale_epoch")
	_, err = v.E.EscalateBlocked(bg, hostB, blockedReq(id, 1)) // not the home host
	wantCode(t, err, "fence_wrong_host")
	_, err = v.E.EscalateBlocked(bg, hostLocal, blockedReq("task_nope", 1))
	wantCode(t, err, "unknown_task")
	if st := task(t, v, id); st.Status != "active" || taskSlots(v, id) != 1 || v.Count(`SELECT COUNT(*) FROM decisions WHERE task_id=?`, id) != 0 || cards() != cardsBefore {
		t.Fatalf("a refused escalation changed the task: %+v", st)
	}

	long := strings.Repeat("panic: étage ", 100) + "\nsecond line"
	dec, err := v.E.EscalateBlocked(bg, hostLocal, blockedReq(id, 1, func(r *contract.EscalateBlockedRequest) { r.ErrorExcerpt = long }))
	must(t, err)
	if st := task(t, v, id); st.Status != "parked_blocked" || st.Tier != "PARKED" || st.Epoch != 1 {
		t.Fatalf("the task must park as parked_blocked and keep its lease: %+v", st)
	}
	if taskSlots(v, id) != 0 || slots(v, hostLocal) != 0 {
		t.Fatal("the blocked task still holds compute")
	}
	var kind, purpose, status, evidence, choices, def string
	if err := v.St.DB().QueryRow(`SELECT d.escalation_kind, d.purpose, d.status, r.evidence, r.choices, r.default_choice_id FROM decisions d JOIN decision_revisions r ON r.decision_id=d.decision_id AND r.revision=d.revision WHERE d.decision_id=?`, dec).
		Scan(&kind, &purpose, &status, &evidence, &choices, &def); err != nil {
		t.Fatal(err)
	}
	if kind != "blocked" || purpose != "generic" || status != "open" || def != "" {
		t.Fatalf("decision: %s %s %s default %q", kind, purpose, status, def)
	}
	if !strings.Contains(choices, core.ChoiceRetryFresh) || !strings.Contains(choices, core.ChoiceAbortTask) {
		t.Fatalf("choices %s", choices)
	}
	if !strings.Contains(evidence, "connection refused") && !strings.Contains(evidence, "panic:") {
		t.Fatalf("evidence must carry the error excerpt: %s", evidence)
	}
	if strings.Contains(evidence, `\n`) || utf8.RuneCountInString(evidence) > 600 {
		t.Fatalf("the excerpt must be clipped to one concise line: %d runes, %s", utf8.RuneCountInString(evidence), evidence)
	}
	if v.Count(`SELECT COUNT(*) FROM decisions WHERE task_id=? AND escalation_kind='needs_decision'`, id) != 0 {
		t.Fatal("a blocked escalation must never open a needs_decision")
	}
	if cards() != cardsBefore+1 {
		t.Fatalf("the status delivery was not queued: %d -> %d", cardsBefore, cards())
	}
	if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key=?`, PrimaryKey(dec, 1)) != 1 {
		t.Fatal("the decision delivery was not queued")
	}
	if taskEvents(v, id, "task.blocked_escalated") != 1 {
		t.Fatal("no task.blocked_escalated event")
	}

	// It is parked now: the lease is yielded, so a second escalation is fenced out.
	_, err = v.E.EscalateBlocked(bg, hostLocal, blockedReq(id, 1))
	wantCode(t, err, "fence_task_not_active")
	if v.Count(`SELECT COUNT(*) FROM decisions WHERE task_id=?`, id) != 1 {
		t.Fatal("a second escalation opened a second decision")
	}

	_, err = v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: dec, ExpectedDecisionRevision: 1, ChoiceID: core.ChoiceRetryFresh})
	must(t, err)
	if st := task(t, v, id); st.Status != "active" || taskSlots(v, id) != 1 {
		t.Fatalf("retry_fresh must resume it: %+v", st)
	}
}

// abort_task on a blocked decision ends the lease like every other abort.
func TestEscalateBlockedAbortEndsTheTask(t *testing.T) {
	v := New(t)
	id := v.Task("BL-2")
	dec, err := v.E.EscalateBlocked(bg, hostLocal, blockedReq(id, 1))
	must(t, err)
	_, err = v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: dec, ExpectedDecisionRevision: 1, ChoiceID: core.ChoiceAbortTask})
	must(t, err)
	if st := task(t, v, id); st.Status != "parked_blocked" || st.Reason != core.WaitAbortedByHuman || taskSlots(v, id) != 0 {
		t.Fatalf("%+v", st)
	}
}

// A frozen task and one with a stop request refuse it like any lease-holder write.
func TestEscalateBlockedIsFencedLikeEveryLeaseWrite(t *testing.T) {
	v := New(t)
	id := v.Task("BL-3")
	v.Clk.Advance(hbTimeout + time.Second)
	partition(t, v)
	if st := task(t, v, id); st.Status != "frozen_partition" {
		t.Fatalf("fixture: %+v", st)
	}
	_, err := v.E.EscalateBlocked(bg, hostLocal, blockedReq(id, 1))
	wantCode(t, err, "fence_frozen_partition")
	if v.Count(`SELECT COUNT(*) FROM decisions WHERE task_id=?`, id) != 0 {
		t.Fatal("a frozen task opened a decision")
	}
}

func usageReq(id, seat, key string, mut ...func(*contract.RecordSeatUsageRequest)) contract.RecordSeatUsageRequest {
	cost := 0.25
	r := contract.RecordSeatUsageRequest{TaskID: id, LeaseEpoch: 1, SeatID: seat, Role: "builder", DriverID: "drv-a", Model: "model-x", DedupKey: key,
		InputTokens: 1000, OutputTokens: 400, CacheReadTokens: 50, CacheWriteTokens: 25, CostUSD: &cost, UsageSource: contract.UsageReported, DurationMS: 1234}
	for _, m := range mut {
		m(&r)
	}
	return r
}

type usageRow struct {
	in, out, cr, cw, dur  int64
	cost                  *float64
	source, host, project string
}

func usageOf(t *testing.T, v *Env, key string) usageRow {
	t.Helper()
	var u usageRow
	var cost *float64
	if err := v.St.DB().QueryRow(`SELECT input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, duration_ms, cost_usd, usage_source, host_id, project_id FROM seat_usage WHERE dedup_key=?`, key).
		Scan(&u.in, &u.out, &u.cr, &u.cw, &u.dur, &cost, &u.source, &u.host, &u.project); err != nil {
		t.Fatalf("usage %q: %v", key, err)
	}
	u.cost = cost
	return u
}

// A usage report is idempotent on its dedup key, keeps unknown cost unknown and
// unavailable usage unavailable, and is only accepted from a host that ran the seat.
func TestRecordSeatUsage(t *testing.T) {
	v := New(t)
	id := verifierSetup(t, v, "US-1")
	remoteHost(t, v, hostB, 4, readOnlyCaps)
	remoteHost(t, v, hostC, 4, readOnlyCaps)
	slot := dispatchVerifier(t, v, id)
	if slot.HostID != hostB {
		t.Fatalf("fixture: %s", slot.HostID)
	}
	rows := func() int { return v.Count(`SELECT COUNT(*) FROM seat_usage`) }

	// Reported with a cost.
	resp, err := v.E.RecordSeatUsage(bg, hostLocal, usageReq(id, "lead", "k-lead"))
	must(t, err)
	if !resp.Recorded || resp.Duplicate {
		t.Fatalf("%+v", resp)
	}
	u := usageOf(t, v, "k-lead")
	if u.in != 1000 || u.out != 400 || u.cr != 50 || u.cw != 25 || u.dur != 1234 || u.cost == nil || *u.cost != 0.25 || u.source != "reported" || u.host != hostLocal || u.project != ProjA {
		t.Fatalf("%+v", u)
	}

	// The same key again is a clean no-op, even with different figures: the first report stands.
	resp, err = v.E.RecordSeatUsage(bg, hostLocal, usageReq(id, "lead", "k-lead", func(r *contract.RecordSeatUsageRequest) { r.InputTokens = 999999 }))
	must(t, err)
	if resp.Recorded || !resp.Duplicate || rows() != 1 || usageOf(t, v, "k-lead").in != 1000 {
		t.Fatalf("a repeat must be a no-op: %+v rows=%d", resp, rows())
	}

	// Tokens without a price: cost stays NULL, it is not 0.
	_, err = v.E.RecordSeatUsage(bg, hostLocal, usageReq(id, "lead", "k-nocost", func(r *contract.RecordSeatUsageRequest) { r.CostUSD = nil }))
	must(t, err)
	if u := usageOf(t, v, "k-nocost"); u.cost != nil || u.source != "reported" || u.in != 1000 {
		t.Fatalf("%+v", u)
	}
	// A real zero cost is a zero.
	zero := 0.0
	_, err = v.E.RecordSeatUsage(bg, hostLocal, usageReq(id, "lead", "k-free", func(r *contract.RecordSeatUsageRequest) { r.CostUSD = &zero }))
	must(t, err)
	if u := usageOf(t, v, "k-free"); u.cost == nil || *u.cost != 0 {
		t.Fatalf("%+v", u)
	}
	// Unavailable carries nothing.
	unavailable := func(r *contract.RecordSeatUsageRequest) {
		r.UsageSource, r.CostUSD, r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWriteTokens = contract.UsageUnavailable, nil, 0, 0, 0, 0
		r.DurationMS = 0 // a run nobody could measure has no duration either
	}
	_, err = v.E.RecordSeatUsage(bg, hostLocal, usageReq(id, "lead", "k-unavail", unavailable))
	must(t, err)
	if u := usageOf(t, v, "k-unavail"); u.cost != nil || u.source != "unavailable" || u.in != 0 || u.out != 0 {
		t.Fatalf("%+v", u)
	}

	// Shape refusals record nothing.
	n := rows()
	nan, inf, neg := math.NaN(), math.Inf(1), -0.01
	for code, mut := range map[string]func(*contract.RecordSeatUsageRequest){
		"missing_dedup_key": func(r *contract.RecordSeatUsageRequest) { r.DedupKey = "  " },
		"bad_usage_source":  func(r *contract.RecordSeatUsageRequest) { r.UsageSource = "estimated" },
		"missing_fields":    func(r *contract.RecordSeatUsageRequest) { r.SeatID = "" },
		"text_too_large":    func(r *contract.RecordSeatUsageRequest) { r.DedupKey = strings.Repeat("k", 300) },
	} {
		_, err := v.E.RecordSeatUsage(bg, hostLocal, usageReq(id, "lead", "k-bad", mut))
		wantCode(t, err, code)
	}
	for name, mut := range map[string]func(*contract.RecordSeatUsageRequest){
		"negative tokens":             func(r *contract.RecordSeatUsageRequest) { r.OutputTokens = -1 },
		"negative cache":              func(r *contract.RecordSeatUsageRequest) { r.CacheWriteTokens = -1 },
		"negative duration":           func(r *contract.RecordSeatUsageRequest) { r.DurationMS = -1 },
		"negative epoch":              func(r *contract.RecordSeatUsageRequest) { r.LeaseEpoch = -1 },
		"NaN cost":                    func(r *contract.RecordSeatUsageRequest) { r.CostUSD = &nan },
		"infinite cost":               func(r *contract.RecordSeatUsageRequest) { r.CostUSD = &inf },
		"negative cost":               func(r *contract.RecordSeatUsageRequest) { r.CostUSD = &neg },
		"unavailable with a cost":     func(r *contract.RecordSeatUsageRequest) { unavailable(r); r.CostUSD = &zero },
		"unavailable with tokens":     func(r *contract.RecordSeatUsageRequest) { unavailable(r); r.InputTokens = 1 },
		"unavailable with cache use":  func(r *contract.RecordSeatUsageRequest) { unavailable(r); r.CacheReadTokens = 1 },
		"unavailable with a duration": func(r *contract.RecordSeatUsageRequest) { unavailable(r); r.DurationMS = 1 },
	} {
		_, err := v.E.RecordSeatUsage(bg, hostLocal, usageReq(id, "lead", "k-bad", mut))
		if e := wantCode(t, err, "bad_usage"); e.Kind != core.KindInvalid {
			t.Fatalf("%s: %v", name, e)
		}
	}
	_, err = v.E.RecordSeatUsage(bg, hostLocal, usageReq("task_nope", "lead", "k-bad"))
	wantCode(t, err, "unknown_task")
	if rows() != n {
		t.Fatalf("a refused report wrote a row: %d -> %d", n, rows())
	}

	// Who may report: the seat's own host, the task's home host; nobody else.
	_, err = v.E.RecordSeatUsage(bg, hostB, usageReq(id, "verifier", "k-ver", func(r *contract.RecordSeatUsageRequest) { r.Role = "verifier" }))
	must(t, err)
	if u := usageOf(t, v, "k-ver"); u.host != hostB {
		t.Fatalf("%+v", u)
	}
	wantCode(t, recordErr(v, hostC, usageReq(id, "verifier", "k-c")), "no_seat_on_task")       // never ran it
	wantCode(t, recordErr(v, hostB, usageReq(id, "lead", "k-b-lead")), "no_seat_on_task")      // not its seat
	wantCode(t, recordErr(v, "host_nope", usageReq(id, "verifier", "k-nope")), "unknown_host") // not registered
	if rows() != n+1 || deniedHost(v, "seat.usage.denied", hostC) != 1 || deniedHost(v, "seat.usage.denied", hostB) != 1 {
		t.Fatalf("refusals must record nothing but their audit: rows=%d", rows())
	}

	// A released seat still gets its consumption recorded: usage is a fact about
	// work already done, not a lease-fenced write.
	must(t, v.E.ReleaseHostSeat(bg, slot.HostID, slot.SlotID))
	_, err = v.E.RecordSeatUsage(bg, hostB, usageReq(id, "verifier", "k-ver-late"))
	must(t, err)
	// ... and so does one reported at an old epoch, after the task is done.
	must(t, v.E.RecordReviewVerdict(bg, id, 1, "sha1", "verifier", drvRO, "model-x", contract.VerdictClean, "ok"))
	must(t, v.E.CompleteTask(bg, hostLocal, 1, id))
	_, err = v.E.RecordSeatUsage(bg, hostLocal, usageReq(id, "lead", "k-after-done", func(r *contract.RecordSeatUsageRequest) { r.LeaseEpoch = 0 }))
	must(t, err)

	// A dead host's report is refused.
	v.Clk.Advance(hbTimeout + time.Second)
	beat(t, v, hostLocal)
	must(t, v.E.HostCommand(bg, alice, hostB, contract.HostCmdDeclareDead, "gone"))
	wantCode(t, recordErr(v, hostB, usageReq(id, "verifier", "k-dead")), "host_dead")

	// Append-only: the ledger refuses every rewrite and delete.
	for _, q := range []string{`UPDATE seat_usage SET input_tokens=1`, `UPDATE seat_usage SET cost_usd=NULL`, `DELETE FROM seat_usage`} {
		if _, err := v.St.DB().Exec(q); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Fatalf("%s must be refused as append-only, got %v", q, err)
		}
	}
}

func recordErr(v *Env, host string, r contract.RecordSeatUsageRequest) error {
	_, err := v.E.RecordSeatUsage(bg, host, r)
	return err
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// Stats over a scripted history whose every figure is worked out by hand:
//
//	t=0     T1 and T2 created, T2's verifier runs on host_b. T1's first review finds defects, T2's is clean.
//	t=2m    T1's second commit is reviewed clean.      t=5m  T1 accepted (5m after creation).
//	t=10m   T2 accepted (10m).  T3 created, reviewed clean at once, then trips the stuck-loop breaker.
//	t=13m   a human rules on T3's decision (3m turnaround).  T4 is parked blocked.
func TestStats(t *testing.T) {
	v := New(t)
	t0 := v.Clk.Now().UnixMilli()
	minute := int64(time.Minute / time.Millisecond)
	setPolicy(t, v, rule("any", "independent_review", globs("a.go")))

	t1, t2 := v.Task("ST-1"), v.Task("ST-2")
	record(t, v, t1, 1, passing("sha1", "a.go"))
	record(t, v, t2, 1, passing("sha1", "a.go"))
	remoteHost(t, v, hostB, 4, readOnlyCaps)
	slot := dispatchVerifier(t, v, t2)
	if slot.HostID != hostB {
		t.Fatalf("fixture: %s", slot.HostID)
	}
	must(t, review(v, t1, 1, "sha1", "verifier", contract.VerdictDefectsFound))
	must(t, v.E.RecordHostReviewVerdict(bg, hostB, contract.ReviewVerdictRequest{TaskID: t2, LeaseEpoch: 1, CommitSHA: "sha1", SeatID: "verifier", DriverID: drvRO, Model: "model-x", Verdict: contract.VerdictClean}))

	use := func(host, task, seat, key, drv, model string, mut ...func(*contract.RecordSeatUsageRequest)) {
		t.Helper()
		r := usageReq(task, seat, key, func(r *contract.RecordSeatUsageRequest) { r.DriverID, r.Model = drv, model })
		for _, m := range mut {
			m(&r)
		}
		_, err := v.E.RecordSeatUsage(bg, host, r)
		must(t, err)
	}
	cost := func(c float64) func(*contract.RecordSeatUsageRequest) {
		return func(r *contract.RecordSeatUsageRequest) { r.CostUSD = &c }
	}
	tokens := func(in, out, cr, cw, dur int64) func(*contract.RecordSeatUsageRequest) {
		return func(r *contract.RecordSeatUsageRequest) {
			r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWriteTokens, r.DurationMS = in, out, cr, cw, dur
		}
	}
	use(hostLocal, t1, "lead", "u1", "claude-code", "m-big", tokens(1000, 500, 200, 100, 4000), cost(0.50))
	use(hostLocal, t1, "verifier", "u2", "claude-code", "m-big", tokens(300, 100, 0, 0, 1000), cost(0.10))
	use(hostLocal, t2, "lead", "u3", "codex", "m-small", tokens(2000, 800, 0, 0, 2000), func(r *contract.RecordSeatUsageRequest) { r.CostUSD = nil })
	must(t, v.E.ReleaseHostSeat(bg, hostB, slot.SlotID))
	use(hostB, t2, "verifier", "u4", "codex", "m-small", tokens(0, 0, 0, 0, 0), func(r *contract.RecordSeatUsageRequest) {
		r.UsageSource, r.CostUSD = contract.UsageUnavailable, nil
	})
	use(hostLocal, t1, "lead", "u1", "claude-code", "m-big", tokens(7, 7, 7, 7, 7), cost(9)) // a retry of u1: counted once

	v.Clk.Advance(2 * time.Minute)
	beat(t, v, hostLocal)
	// host_b has said its piece; it is retired so the tasks created later stay on host_local.
	must(t, v.E.HostCommand(bg, alice, hostB, contract.HostCmdDeclareDead, "retired"))
	record(t, v, t1, 1, passing("sha2", "a.go"))
	must(t, review(v, t1, 1, "sha2", "verifier", contract.VerdictClean))
	v.Clk.Advance(3 * time.Minute)
	beat(t, v, hostLocal)
	must(t, v.E.CompleteTask(bg, hostLocal, 1, t1))
	v.Clk.Advance(5 * time.Minute)
	beat(t, v, hostLocal)
	must(t, v.E.CompleteTask(bg, hostLocal, 1, t2))

	t3 := v.Task("ST-3")
	record(t, v, t3, 1, passing("sha1", "a.go"))
	must(t, review(v, t3, 1, "sha1", "verifier", contract.VerdictClean))
	for i := 0; i < 2; i++ {
		esc, dec, err := v.E.RecordCycleFailure(bg, hostLocal, 1, t3, "build", "verify_failed", "tests fail")
		must(t, err)
		if esc != (i == 1) || (dec != "") != esc {
			t.Fatalf("cycle %d: escalated=%v decision=%q", i, esc, dec)
		}
	}
	d3 := v.Str(`SELECT decision_id FROM decisions WHERE task_id=?`, t3)
	v.Clk.Advance(3 * time.Minute)
	beat(t, v, hostLocal)
	_, err := v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: d3, ExpectedDecisionRevision: 1, ChoiceID: core.ChoiceRetryFresh})
	must(t, err)
	t4 := v.Task("ST-4")
	_, err = v.E.EscalateBlocked(bg, hostLocal, blockedReq(t4, 1))
	must(t, err)
	use(hostLocal, t3, "lead", "u5", "claude-code", "m-big", tokens(100, 50, 0, 0, 500), cost(0.05))

	s, err := v.E.Stats(bg, alice, contract.StatsQuery{})
	must(t, err)
	if s.GeneratedAt != v.Clk.Now().UnixMilli() {
		t.Fatalf("generatedAt %d", s.GeneratedAt)
	}

	// Usage: five distinct reports (u1's retry is not one of them).
	u := s.Usage
	if u.Records != 5 || u.UnavailableRecords != 1 || u.InputTokens != 3400 || u.OutputTokens != 1450 || u.CacheReadTokens != 200 || u.CacheWriteTokens != 100 ||
		u.CostRecords != 3 || !near(u.CostUSD, 0.65) || u.DurationMS != 7500 {
		t.Fatalf("usage totals: %+v", u)
	}
	if len(s.ByProject) != 1 || s.ByProject[0].ProjectID != ProjA || s.ByProject[0].Records != 5 || !near(s.ByProject[0].CostUSD, 0.65) {
		t.Fatalf("by project: %+v", s.ByProject)
	}
	if len(s.ByHost) != 2 {
		t.Fatalf("by host: %+v", s.ByHost)
	}
	if h := s.ByHost[0]; h.HostID != hostB || h.Records != 1 || h.UnavailableRecords != 1 || h.InputTokens != 0 || h.CostRecords != 0 || h.CostUSD != 0 {
		t.Fatalf("host_b: %+v", h)
	}
	if h := s.ByHost[1]; h.HostID != hostLocal || h.Records != 4 || h.UnavailableRecords != 0 || h.InputTokens != 3400 || h.OutputTokens != 1450 || h.CostRecords != 3 || !near(h.CostUSD, 0.65) || h.DurationMS != 7500 {
		t.Fatalf("host_local: %+v", h)
	}
	if len(s.ByDriverModel) != 2 {
		t.Fatalf("by driver/model: %+v", s.ByDriverModel)
	}
	if g := s.ByDriverModel[0]; g.DriverID != "claude-code" || g.Model != "m-big" || g.Records != 3 || g.InputTokens != 1400 || g.OutputTokens != 650 || g.CacheReadTokens != 200 || g.CacheWriteTokens != 100 ||
		g.CostRecords != 3 || !near(g.CostUSD, 0.65) || g.DurationMS != 5500 {
		t.Fatalf("claude-code/m-big: %+v", g)
	}
	if g := s.ByDriverModel[1]; g.DriverID != "codex" || g.Model != "m-small" || g.Records != 2 || g.UnavailableRecords != 1 || g.InputTokens != 2000 || g.OutputTokens != 800 ||
		g.CostRecords != 0 || g.CostUSD != 0 || g.DurationMS != 2000 {
		t.Fatalf("codex/m-small: %+v", g)
	}

	// Decisions: T3's stuck-loop ruling took 3 minutes; T4's blocked one is still open.
	if d := s.Decisions; d.Opened != 2 || d.Closed != 1 || d.Open != 1 || d.Turnaround != (contract.DurationStats{Count: 1, MeanMS: 3 * minute, P50MS: 3 * minute, MaxMS: 3 * minute}) {
		t.Fatalf("decisions: %+v", d)
	}
	// Reviews: T1 needed a remediation round, T2 and T3 passed first time.
	if r := s.Reviews; r.ReviewedTasks != 3 || r.FirstPassTasks != 2 || r.RemediatedTasks != 1 || !near(r.FirstPassRate, 2.0/3) {
		t.Fatalf("reviews: %+v", r)
	}
	if s.StuckLoops != 1 || s.Blocked != 1 {
		t.Fatalf("stuck loops %d, blocked %d", s.StuckLoops, s.Blocked)
	}
	tk := s.Tasks
	if tk.Total != 4 || tk.Completed != 2 || tk.ByStatus["done"] != 2 || tk.ByStatus["active"] != 1 || tk.ByStatus["parked_blocked"] != 1 || len(tk.ByStatus) != 3 ||
		tk.CompletionTime != (contract.DurationStats{Count: 2, MeanMS: 450_000, P50MS: 5 * minute, MaxMS: 10 * minute}) {
		t.Fatalf("tasks: %+v", tk)
	}

	// The window and the project narrow every figure.
	late, err := v.E.Stats(bg, alice, contract.StatsQuery{Since: t0 + 10*minute})
	must(t, err)
	if late.Usage.Records != 1 || late.Usage.InputTokens != 100 || late.Tasks.Total != 2 || late.Decisions.Opened != 2 || late.Reviews != (contract.ReviewStats{ReviewedTasks: 1, FirstPassTasks: 1, FirstPassRate: 1}) || late.StuckLoops != 1 || late.Blocked != 1 || late.Tasks.Completed != 0 {
		t.Fatalf("since 10m: %+v", late)
	}
	early, err := v.E.Stats(bg, alice, contract.StatsQuery{Until: t0 + 10*minute})
	must(t, err)
	// T3 and T4 were created at 10m and 13m, so only T1 and T2 fall before 10m.
	if early.Usage.Records != 4 || early.Tasks.Total != 2 || early.Decisions.Opened != 0 || early.Reviews != (contract.ReviewStats{ReviewedTasks: 2, FirstPassTasks: 1, RemediatedTasks: 1, FirstPassRate: 0.5}) || early.StuckLoops != 0 || early.Blocked != 0 {
		t.Fatalf("until 10m: %+v", early)
	}
	other, err := v.E.Stats(bg, alice, contract.StatsQuery{ProjectID: ProjB})
	must(t, err)
	if other.Usage.Records != 0 || other.Tasks.Total != 0 || other.Decisions.Opened != 0 || other.Reviews.ReviewedTasks != 0 || other.StuckLoops != 0 || other.Blocked != 0 ||
		other.ByProject == nil || other.ByHost == nil || other.ByDriverModel == nil || other.Tasks.ByStatus == nil || other.Reviews.FirstPassRate != 0 {
		t.Fatalf("project_b: %+v", other)
	}
	for _, bad := range []contract.StatsQuery{{Since: -1}, {Until: -1}, {Since: 100, Until: 100}, {Since: 200, Until: 100}} {
		_, err := v.E.Stats(bg, alice, bad)
		wantCode(t, err, "bad_window")
	}
}

// An empty ledger answers with zeros and empty (not nil) collections.
func TestStatsOfAnEmptyLedger(t *testing.T) {
	v := New(t)
	s, err := v.E.Stats(bg, alice, contract.StatsQuery{})
	must(t, err)
	if s.Usage != (contract.UsageTotals{}) || s.Decisions != (contract.DecisionStats{}) || s.Reviews != (contract.ReviewStats{}) || s.StuckLoops != 0 || s.Blocked != 0 ||
		s.Tasks.Total != 0 || s.Tasks.CompletionTime != (contract.DurationStats{}) || s.ByProject == nil || s.ByHost == nil || s.ByDriverModel == nil || s.Tasks.ByStatus == nil {
		t.Fatalf("%+v", s)
	}
}

// Delivery metadata on completion is recorded with the acceptance and never decides it.
func TestCompleteTaskWithDelivery(t *testing.T) {
	v := New(t)
	id := verifierSetup(t, v, "DL-1")
	d := &contract.Delivery{Mode: "branch", TargetBranch: "main", CommitSHA: "sha1", Status: "delivered"}

	wantCode(t, v.E.CompleteTaskWithDelivery(bg, hostLocal, 1, id, &contract.Delivery{Mode: "branch"}), "bad_delivery")
	wantCode(t, v.E.CompleteTaskWithDelivery(bg, hostLocal, 1, id, &contract.Delivery{Status: "delivered"}), "bad_delivery")
	wantCode(t, v.E.CompleteTaskWithDelivery(bg, hostLocal, 1, id, &contract.Delivery{Mode: "branch", Status: "ok", TargetBranch: strings.Repeat("b", 600)}), "bad_delivery")
	// A delivery cannot buy acceptance: the evidence floor is still owed.
	wantCode(t, v.E.CompleteTaskWithDelivery(bg, hostLocal, 1, id, d), "evidence_floor_unsatisfied")
	if task(t, v, id).Status == "done" {
		t.Fatal("a delivery completed an unreviewed task")
	}
	must(t, review(v, id, 1, "sha1", "verifier", contract.VerdictClean))
	must(t, v.E.CompleteTaskWithDelivery(bg, hostLocal, 1, id, d))
	if summary := v.Str(`SELECT summary FROM events WHERE task_id=? AND kind='task.completed'`, id); !strings.Contains(summary, "delivery branch: delivered") {
		t.Fatalf("summary %q", summary)
	}
	if detail := v.Str(`SELECT detail FROM events WHERE task_id=? AND kind='task.completed'`, id); !strings.Contains(detail, `"targetBranch":"main"`) || !strings.Contains(detail, `"commitSha":"sha1"`) {
		t.Fatalf("detail %q", detail)
	}
	// Without one, completion is what it always was.
	id2 := verifierSetup(t, v, "DL-2")
	must(t, review(v, id2, 1, "sha1", "verifier", contract.VerdictClean))
	must(t, v.E.CompleteTask(bg, hostLocal, 1, id2))
	if detail := v.Str(`SELECT detail FROM events WHERE task_id=? AND kind='task.completed'`, id2); strings.Contains(detail, "delivery") {
		t.Fatalf("detail %q", detail)
	}
}

// ---- Stats: authorization and scoping (M9 review P1) --------------------------

// seedStatsProjects builds a ledger with data in BOTH projects: proj_a has a
// reported usage row and a clean review; proj_b has a usage row, an open start-gate
// decision and a review that found defects. The proj_b rows are inserted straight
// into the ledger (the facts a host in that project would have reported).
func seedStatsProjects(t *testing.T, v *Env) {
	t.Helper()
	setPolicy(t, v, rule("any", "independent_review", globs("a.go")))
	taskA := v.Task("SC-A")
	record(t, v, taskA, 1, passing("sha1", "a.go"))
	must(t, review(v, taskA, 1, "sha1", "verifier", contract.VerdictClean))
	_, err := v.E.RecordSeatUsage(bg, hostLocal, usageReq(taskA, "lead", "sc-a"))
	must(t, err)

	r, err := v.E.IngestSignal(bg, v.Signal(ConnB, contract.WorkRequested, "issue", "SC-B"))
	must(t, err)
	if !r.Created || r.WriteAuthority {
		t.Fatalf("fixture: %+v", r)
	}
	db := v.St.DB()
	_, err = db.Exec(`INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, input_tokens, output_tokens, cost_usd, usage_source, duration_ms, recorded_at)
		VALUES ('sc-b', ?, ?, ?, 'scout', 7000, 3000, 9.0, 'reported', 777, ?)`, r.TaskID, ProjB, hostLocal, v.Clk.Now().UnixMilli())
	must(t, err)
	_, err = db.Exec(`INSERT INTO task_reviews(review_id, task_id, lease_epoch, commit_sha, seat_id, verdict, created_at) VALUES ('rv_b1', ?, 1, 'shaB', 'verifier', 'defects_found', ?)`, r.TaskID, v.Clk.Now().UnixMilli())
	must(t, err)
}

// Stats is an authorized read: an unknown principal is refused, a principal with
// no grant in the project asked for is refused, and an unfiltered query counts
// only the projects the caller holds a grant in (never another project's data).
func TestStatsIsScopedToTheCallersGrants(t *testing.T) {
	v := New(t)
	seedStatsProjects(t, v)
	must(t, v.St.PutPrincipal(bg, "usr_pa", contract.PrincipalHuman, "pa"))
	must(t, v.St.PutGrant(bg, "usr_pa", ProjA, contract.TierRoutine))
	pa := core.Caller{PrincipalID: "usr_pa"}

	denied := func(err error, code string) {
		t.Helper()
		if e := wantCode(t, err, code); e.Kind != core.KindDenied {
			t.Fatalf("%s is a %v, want denied", code, e.Kind)
		}
	}
	_, err := v.E.Stats(bg, core.Caller{PrincipalID: "usr_ghost"}, contract.StatsQuery{})
	denied(err, "unknown_principal")
	_, err = v.E.Stats(bg, core.Caller{PrincipalID: "usr_ghost"}, contract.StatsQuery{ProjectID: ProjA})
	denied(err, "unknown_principal")
	_, err = v.E.Stats(bg, core.Caller{}, contract.StatsQuery{})
	denied(err, "unknown_principal")
	_, err = v.E.Stats(bg, pa, contract.StatsQuery{ProjectID: ProjB})
	denied(err, "no_authority")
	_, err = v.E.Stats(bg, core.Caller{PrincipalID: Carol}, contract.StatsQuery{ProjectID: ProjA})
	denied(err, "no_authority")

	// The whole-ledger view of a principal granted in both projects sees both.
	all, err := v.E.Stats(bg, alice, contract.StatsQuery{})
	must(t, err)
	if all.Usage.Records != 2 || all.Usage.InputTokens != 8000 || len(all.ByProject) != 2 || all.Reviews.ReviewedTasks != 2 {
		t.Fatalf("alice sees: %+v", all)
	}

	// pa's unfiltered view is exactly proj_a: not a figure of proj_b leaks.
	got, err := v.E.Stats(bg, pa, contract.StatsQuery{})
	must(t, err)
	onlyA, err := v.E.Stats(bg, alice, contract.StatsQuery{ProjectID: ProjA})
	must(t, err)
	onlyA.Query = contract.StatsQuery{}
	if !reflect.DeepEqual(got, onlyA) {
		t.Fatalf("an unfiltered query by a proj_a-only principal differs from proj_a:\n got  %+v\n want %+v", got, onlyA)
	}
	if got.Usage.Records != 1 || got.Usage.InputTokens != 1000 || len(got.ByProject) != 1 || got.ByProject[0].ProjectID != ProjA ||
		got.Reviews.ReviewedTasks != 1 || got.Reviews.RemediatedTasks != 0 || got.Tasks.Total != 1 {
		t.Fatalf("proj_a-only view: %+v", got)
	}

	// No grant at all: empty, zeroed, collections present, nothing of anyone's.
	none, err := v.E.Stats(bg, core.Caller{PrincipalID: Carol}, contract.StatsQuery{})
	must(t, err)
	if none.Usage != (contract.UsageTotals{}) || none.Decisions != (contract.DecisionStats{}) || none.Reviews != (contract.ReviewStats{}) || none.Tasks.Total != 0 ||
		none.StuckLoops != 0 || none.Blocked != 0 || none.ByProject == nil || none.ByHost == nil || none.ByDriverModel == nil || none.Tasks.ByStatus == nil || none.GeneratedAt == 0 {
		t.Fatalf("a caller with no grants sees: %+v", none)
	}
}

// ---- Stats: metric accuracy (M9 review P2) ---------------------------------------

// A decision closed by a service principal (a routine closure) is closed, but it
// says nothing about how long a human took: only human closures are turnaround.
func TestStatsTurnaroundCountsOnlyHumanClosures(t *testing.T) {
	v := New(t)
	_, dSvc := v.Decision("TA-1", contract.TierRoutine)
	_, dHuman := v.Decision("TA-2", contract.TierRoutine)
	v.Clk.Advance(2 * time.Minute)
	_, err := v.E.ResolveDecision(bg, lead, core.ResolveRequest{DecisionID: dSvc, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
	must(t, err)
	v.Clk.Advance(4 * time.Minute)
	_, err = v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: dHuman, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
	must(t, err)

	s, err := v.E.Stats(bg, alice, contract.StatsQuery{})
	must(t, err)
	minute := int64(time.Minute / time.Millisecond)
	if d := s.Decisions; d.Closed != 2 || d.Turnaround != (contract.DurationStats{Count: 1, MeanMS: 6 * minute, P50MS: 6 * minute, MaxMS: 6 * minute}) {
		t.Fatalf("a service closure counted as human turnaround: %+v", d)
	}
}

// First-pass is judged on a task's whole history: defects found BEFORE the window
// make a task remediated even though only its later clean verdict is inside it.
func TestStatsFirstPassUsesWholeReviewHistory(t *testing.T) {
	v := New(t)
	minute := int64(time.Minute / time.Millisecond)
	setPolicy(t, v, rule("any", "independent_review", globs("a.go")))
	t0 := v.Clk.Now().UnixMilli()
	id := v.Task("FP-1")
	record(t, v, id, 1, passing("sha1", "a.go"))
	must(t, review(v, id, 1, "sha1", "verifier", contract.VerdictDefectsFound))
	v.Clk.Advance(20 * time.Minute)
	record(t, v, id, 1, passing("sha2", "a.go"))
	must(t, review(v, id, 1, "sha2", "verifier", contract.VerdictClean))

	window, err := v.E.Stats(bg, alice, contract.StatsQuery{Since: t0 + 10*minute})
	must(t, err)
	if r := window.Reviews; r != (contract.ReviewStats{ReviewedTasks: 1, RemediatedTasks: 1}) {
		t.Fatalf("a task whose defects predate the window counted as first-pass: %+v", r)
	}
	// ...and a task with no verdict inside the window is not reviewed in it at all.
	before, err := v.E.Stats(bg, alice, contract.StatsQuery{Until: t0 + 10*minute})
	must(t, err)
	if r := before.Reviews; r != (contract.ReviewStats{ReviewedTasks: 1, RemediatedTasks: 1}) {
		t.Fatalf("until 10m: %+v", r)
	}
	after, err := v.E.Stats(bg, alice, contract.StatsQuery{Since: t0 + 30*minute})
	must(t, err)
	if after.Reviews != (contract.ReviewStats{}) {
		t.Fatalf("no verdict in the window yet reviewed: %+v", after.Reviews)
	}
}

// A run nobody could measure adds nothing to a total: unavailable usage carries no
// duration, whether it is refused at the door or (a row recorded before that rule)
// found already in the ledger.
func TestUnavailableUsageContributesNoDuration(t *testing.T) {
	v := New(t)
	id := v.Task("UD-1")
	unavailable := func(r *contract.RecordSeatUsageRequest) {
		r.UsageSource, r.CostUSD = contract.UsageUnavailable, nil
		r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWriteTokens = 0, 0, 0, 0
	}
	_, err := v.E.RecordSeatUsage(bg, hostLocal, usageReq(id, "lead", "ud-bad", unavailable, func(r *contract.RecordSeatUsageRequest) { r.DurationMS = 5000 }))
	wantCode(t, err, "bad_usage")
	_, err = v.E.RecordSeatUsage(bg, hostLocal, usageReq(id, "lead", "ud-ok", unavailable, func(r *contract.RecordSeatUsageRequest) { r.DurationMS = 0 }))
	must(t, err)
	_, err = v.E.RecordSeatUsage(bg, hostLocal, usageReq(id, "verifier", "ud-rep", func(r *contract.RecordSeatUsageRequest) { r.DurationMS = 1500 }))
	must(t, err)
	// A legacy row: unavailable, with a wall-clock duration the ledger once accepted.
	_, err = v.St.DB().Exec(`INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, usage_source, duration_ms, recorded_at) VALUES ('ud-legacy', ?, ?, ?, 'scout', 'unavailable', 9000, ?)`,
		id, ProjA, hostLocal, v.Clk.Now().UnixMilli())
	must(t, err)

	s, err := v.E.Stats(bg, alice, contract.StatsQuery{})
	must(t, err)
	if s.Usage.Records != 3 || s.Usage.UnavailableRecords != 2 || s.Usage.DurationMS != 1500 {
		t.Fatalf("usage totals: %+v", s.Usage)
	}
	if len(s.ByHost) != 1 || s.ByHost[0].DurationMS != 1500 || len(s.ByProject) != 1 || s.ByProject[0].DurationMS != 1500 {
		t.Fatalf("groups: %+v %+v", s.ByHost, s.ByProject)
	}
}

// ListRunnableTasks tells the home host which read-only seats of a task still hold
// a slot, so a seat another host gave back without a verdict is seen at once. The
// list is empty (never absent) when none is active.
func TestRunnableTasksListTheActiveReadOnlySeats(t *testing.T) {
	v := New(t)
	id := verifierSetup(t, v, "RS-1")
	remoteHost(t, v, hostB, 4, readOnlyCaps)
	seats := func() []string {
		t.Helper()
		ts, err := v.E.ListRunnableTasks(bg, hostLocal)
		must(t, err)
		for _, rt := range ts {
			if rt.TaskID == id {
				return rt.ActiveReadOnlySeats
			}
		}
		t.Fatalf("task %s is not runnable on %s: %+v", id, hostLocal, ts)
		return nil
	}
	if got := seats(); got == nil || len(got) != 0 {
		t.Fatalf("before any dispatch: %#v, want an empty non-nil list", got)
	}
	slot := dispatchVerifier(t, v, id)
	if got := seats(); !reflect.DeepEqual(got, []string{"verifier"}) {
		t.Fatalf("with the seat placed: %#v", got)
	}
	must(t, v.E.ReleaseHostSeat(bg, slot.HostID, slot.SlotID))
	if got := seats(); got == nil || len(got) != 0 {
		t.Fatalf("after the host released the slot: %#v, want an empty non-nil list", got)
	}
}
