package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/harness"
)

// ---- shared helpers of the M9 runner tests -------------------------------------

// m9Driver wraps a driver to steer what a launch does: fail it, run something
// just before it, or wrap the session it returns.
type m9Driver struct {
	harness.Driver
	// launchErr, when set, may fail the n-th (1-based) launch.
	launchErr func(n int, spec harness.SeatSpec) error
	// before runs ahead of every launch.
	before func(spec harness.SeatSpec)
	// wrap decorates the session of a launch that started.
	wrap func(harness.Session) harness.Session

	mu    sync.Mutex
	times []time.Time
}

func (d *m9Driver) Launch(ctx context.Context, spec harness.SeatSpec) (harness.Seat, error) {
	d.mu.Lock()
	d.times = append(d.times, time.Now())
	n := len(d.times)
	d.mu.Unlock()
	if d.before != nil {
		d.before(spec)
	}
	if d.launchErr != nil {
		if err := d.launchErr(n, spec); err != nil {
			return harness.Seat{}, err
		}
	}
	seat, err := d.Driver.Launch(ctx, spec)
	if err == nil && d.wrap != nil {
		seat.Session = d.wrap(seat.Session)
	}
	return seat, err
}

func (d *m9Driver) launchTimes() []time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]time.Time(nil), d.times...)
}

// wrapDrivers swaps the rig's runner onto wrapped copies of its two drivers. It
// must run before the runner's first tick.
func (g *rig) wrapDrivers(builder, checker *m9Driver) {
	g.t.Helper()
	builder.Driver, checker.Driver = g.builder, g.checker
	g.r.cfg.Registry = registryOf2(g.t, checker, builder)
}

func registryOf2(t *testing.T, ds ...harness.Driver) *harness.Registry {
	t.Helper()
	reg := harness.NewRegistry()
	for _, d := range ds {
		if err := reg.Register(d); err != nil {
			t.Fatal(err)
		}
	}
	return reg
}

// blockedEvidence is the evidence of the one blocked decision of a task.
func (g *rig) blockedEvidence(task string) string {
	g.t.Helper()
	return g.str(`SELECT r.evidence FROM decision_revisions r JOIN decisions d ON d.decision_id=r.decision_id WHERE d.task_id=? AND d.escalation_kind='blocked'`, task)
}

// blockedSummary is what the one blocked decision of a task says was blocked.
func (g *rig) blockedSummary(task string) string {
	g.t.Helper()
	return g.str(`SELECT r.summary FROM decision_revisions r JOIN decisions d ON d.decision_id=r.decision_id WHERE d.task_id=? AND d.escalation_kind='blocked'`, task)
}

func fastRetries(max int) func(*Config) {
	return func(c *Config) { c.SeatRetryMax = max; c.SeatRetryBase = 10 * time.Millisecond }
}

// ---- builder: transient seat failures --------------------------------------------

// A seat that crashed is not a defect in the work: it is retried, a retry that
// works carries on as if nothing happened, and nothing was ever counted as a failed cycle.
func TestTransientBuilderSeatErrorIsRetriedAndRecovers(t *testing.T) {
	g := newRig(t, fastRetries(3))
	g.builder.set("FIXTURE_BUILD", "fail")
	task := g.task("M9-D1", "plain change")

	g.step(func() bool { return len(g.builder.launched()) >= 1 })
	g.builder.set("FIXTURE_BUILD", "commit") // the harness is healthy again
	g.step(func() bool { return g.status(task) == "done" })

	if n := len(g.builder.launched()); n != 2 {
		t.Fatalf("builder launches = %d, want 2 (a crash, then a retry that worked)", n)
	}
	if n := g.count(`SELECT COUNT(*) FROM task_cycles WHERE task_id=? AND outcome='failed'`, task); n != 0 {
		t.Fatalf("a crashed seat was recorded as %d failed cycle(s)", n)
	}
	if n := g.count(`SELECT COUNT(*) FROM decisions WHERE task_id=?`, task); n != 0 {
		t.Fatalf("a retry that worked still opened %d decision(s)", n)
	}
	if got := strings.Join(g.events(task, "seat.activity.seat_retry"), "\n"); !strings.Contains(got, "retry 1 of 3") || !strings.Contains(got, "seat_error") {
		t.Fatalf("the tail does not say the seat is being retried: %q", got)
	}
}

// When the retries are spent the task is parked as BLOCKED (never a
// needs_decision), with the concise error a human decides on, and it is left alone.
func TestTransientBuilderSeatErrorEscalatesBlockedWhenRetriesAreSpent(t *testing.T) {
	g := newRig(t, fastRetries(2))
	g.builder.set("FIXTURE_BUILD", "fail")
	task := g.task("M9-D2", "plain change")

	g.step(func() bool { return g.status(task) == "parked_blocked" })

	if n := len(g.builder.launched()); n != 3 {
		t.Fatalf("builder launches = %d, want 3 (the first attempt and 2 retries)", n)
	}
	if n := g.count(`SELECT COUNT(*) FROM decisions WHERE task_id=? AND escalation_kind='blocked' AND status='open'`, task); n != 1 {
		t.Fatalf("open blocked decisions = %d", n)
	}
	if n := g.count(`SELECT COUNT(*) FROM decisions WHERE task_id=? AND escalation_kind='needs_decision'`, task); n != 0 {
		t.Fatalf("a crashing harness opened %d needs_decision(s)", n)
	}
	if n := g.count(`SELECT COUNT(*) FROM task_cycles WHERE task_id=? AND outcome='failed'`, task); n != 0 {
		t.Fatalf("a crashing harness was recorded as %d failed cycle(s)", n)
	}
	ev := g.blockedEvidence(task)
	if !strings.Contains(ev, "giving up") || !strings.Contains(ev, "exit status 3") {
		t.Fatalf("the evidence lacks what the seat said and how it ended: %s", ev)
	}
	// a parked task is never run again
	for i := 0; i < 5; i++ {
		g.step(func() bool { return true })
		time.Sleep(20 * time.Millisecond)
	}
	if n := len(g.builder.launched()); n != 3 {
		t.Fatalf("builder launches after the escalation = %d", n)
	}
	if got := g.count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND state='active'`, task); got != 0 {
		t.Fatalf("a parked task still holds %d slots", got)
	}
}

// A harness that will not even start is the same kind of failure: seat_launch.
func TestBuilderLaunchFailureEscalatesBlockedWithTheLaunchError(t *testing.T) {
	g := newRig(t, fastRetries(1))
	b := &m9Driver{launchErr: func(int, harness.SeatSpec) error { return errors.New("binary not found: harness-x") }}
	g.wrapDrivers(b, &m9Driver{})
	task := g.task("M9-D3", "plain change")

	g.step(func() bool { return g.status(task) == "parked_blocked" })

	if n := len(b.launchTimes()); n != 2 {
		t.Fatalf("launch attempts = %d, want 2", n)
	}
	if ev := g.blockedEvidence(task); !strings.Contains(ev, "launch: binary not found: harness-x") {
		t.Fatalf("evidence = %s", ev)
	}
	if got := strings.Join(g.events(task, "seat.activity.seat_failed"), "\n"); !strings.Contains(got, FamilySeatLaunch) {
		t.Fatalf("the tail does not name the failure family: %q", got)
	}
}

// The wait between attempts grows exponentially.
func TestSeatRetriesBackOffExponentially(t *testing.T) {
	const base = 150 * time.Millisecond
	g := newRig(t, func(c *Config) { c.SeatRetryMax = 3; c.SeatRetryBase = base })
	b := &m9Driver{launchErr: func(int, harness.SeatSpec) error { return errors.New("down") }}
	g.wrapDrivers(b, &m9Driver{})
	task := g.task("M9-D4", "plain change")

	g.step(func() bool { return g.status(task) == "parked_blocked" })

	at := b.launchTimes()
	if len(at) != 4 {
		t.Fatalf("launch attempts = %d, want 4", len(at))
	}
	for i := 1; i < len(at); i++ {
		want := base << (i - 1)
		if gap := at[i].Sub(at[i-1]); gap < want {
			t.Fatalf("attempt %d came %s after the previous one, want at least %s", i+1, gap, want)
		}
	}
}

func TestSeatBackoffDoublesAndIsCapped(t *testing.T) {
	r := &Runner{cfg: Config{SeatRetryBase: time.Second}}
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second} {
		if got := r.seatBackoff(i + 1); got != want {
			t.Fatalf("backoff %d = %s, want %s", i+1, got, want)
		}
	}
	if got := r.seatBackoff(40); got != maxSeatBackoff {
		t.Fatalf("backoff 40 = %s, want the cap %s", got, maxSeatBackoff)
	}
	long := &Runner{cfg: Config{SeatRetryBase: 20 * time.Minute}}
	if got := long.seatBackoff(3); got != 20*time.Minute {
		t.Fatalf("a base longer than the cap = %s, want the base", got)
	}
}

// Failures of the work (verification, no commit, defects) are still failed
// cycles, not transient seat errors.
func TestLogicalFailuresStillGoThroughTheCycleBreaker(t *testing.T) {
	g := newRig(t, fastRetries(3))
	g.builder.set("FIXTURE_BUILD", "nochange")
	task := g.task("M9-D5", "plain change")

	g.step(func() bool { return g.status(task) == "parked_needs_decision" })

	if got := g.count(`SELECT COUNT(*) FROM task_cycles WHERE task_id=? AND outcome='failed' AND family_key=?`, task, FamilyNoCommit); got != 2 {
		t.Fatalf("%s cycles = %d, want 2", FamilyNoCommit, got)
	}
	if n := g.count(`SELECT COUNT(*) FROM decisions WHERE task_id=? AND escalation_kind='blocked'`, task); n != 0 {
		t.Fatalf("a logical failure opened %d blocked decision(s)", n)
	}
}

// ---- reviewer: transient seat failures --------------------------------------------

// A reviewer that crashed said nothing about the commit: no verdict is recorded,
// the builder is not sent back, and a retry that works gives the real verdict.
func TestTransientReviewerSeatErrorIsRetriedWithoutRecordingDefects(t *testing.T) {
	g := newRig(t, fastRetries(3))
	g.rule("risky", "*danger*", "builder_verifier")
	g.checker.set("FIXTURE_REVIEW", "fail")
	task := g.task("M9-D6", "danger zone change")

	g.step(func() bool { return len(g.checker.launched()) >= 1 })
	if n := g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=?`, task); n != 0 {
		t.Fatalf("%d verdict(s) recorded after a reviewer crash", n)
	}
	g.checker.set("FIXTURE_REVIEW", "clean")
	g.step(func() bool { return g.status(task) == "done" })

	if got := g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=? AND verdict='defects_found'`, task); got != 0 {
		t.Fatalf("defects_found verdicts = %d", got)
	}
	if n := len(g.builder.launched()); n != 1 {
		t.Fatalf("builder launches = %d: a reviewer crash sent the builder back", n)
	}
	if n := g.count(`SELECT COUNT(*) FROM task_cycles WHERE task_id=? AND outcome='failed'`, task); n != 0 {
		t.Fatalf("a reviewer crash was recorded as %d failed cycle(s)", n)
	}
}

func TestReviewerSeatErrorEscalatesBlockedWhenRetriesAreSpent(t *testing.T) {
	g := newRig(t, fastRetries(1))
	g.rule("risky", "*danger*", "builder_verifier")
	g.checker.set("FIXTURE_REVIEW", "fail")
	task := g.task("M9-D7", "danger zone change")

	g.step(func() bool { return g.status(task) == "parked_blocked" })

	if n := g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=?`, task); n != 0 {
		t.Fatalf("%d verdict(s) recorded for a reviewer that never answered", n)
	}
	if n := g.count(`SELECT COUNT(*) FROM decisions WHERE task_id=? AND escalation_kind='blocked'`, task); n != 1 {
		t.Fatalf("blocked decisions = %d", n)
	}
	if ev := g.blockedEvidence(task); !strings.Contains(ev, "reviewer: crashed") {
		t.Fatalf("the evidence lacks what the reviewer said: %s", ev)
	}
}

// A seat that cannot be run on a host (here: a reviewer crashing on another
// host) records no verdict there, and gives its slot back.
func TestPlacedReviewerCrashRecordsNoVerdict(t *testing.T) {
	g := newRig(t, func(c *Config) { c.RemoteSeatTimeout = 300 * time.Millisecond; c.SeatRetryMax = -1 })
	g.rule("risky", "danger*", "builder_verifier")
	h := g.addRemote("host_z", false, "")
	h.drv.set("FIXTURE_REVIEW", "fail")
	h.run(t)
	task := g.task("M9-D8", "danger zone change")

	g.step(func() bool { return g.status(task) == "parked_blocked" })

	if n := len(h.drv.launched()); n == 0 {
		t.Fatal("the seat never ran on host_z")
	}
	if n := g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=?`, task); n != 0 {
		t.Fatalf("%d verdict(s) recorded for a placed reviewer that crashed", n)
	}
	if got := strings.Join(g.events(task, "seat.activity.seat_error"), "\n"); !strings.Contains(got, "seat_error") {
		t.Fatalf("host_z did not say why on the tail: %q", got)
	}
	if n := g.count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND state='active'`, task); n != 0 {
		t.Fatalf("%d slot(s) still held", n)
	}
}

// ---- the excerpt a blocked task carries ---------------------------------------------

func TestBoundExcerptIsConciseCleanAndFreeOfCredentials(t *testing.T) {
	raw := "\x1b[31merror:\x1b[0m request failed\x07\n" +
		"Authorization: Bearer abcdefghijklmnop1234\n" +
		"API_TOKEN=supersecretvalue and password: 'hunter2 hunter2'\n" +
		"key sk-abcdefghijklmnopqrstuv\n" + strings.Repeat("long line ", 100)
	got := boundExcerpt(raw)
	if n := utf8.RuneCountInString(got); n > blockedExcerptRunes {
		t.Fatalf("excerpt is %d runes", n)
	}
	for _, leak := range []string{"abcdefghijklmnop1234", "supersecretvalue", "hunter2", "sk-abcdefghijklmnopqrstuv", "\x1b", "\x07", "\n"} {
		if strings.Contains(got, leak) {
			t.Fatalf("excerpt leaks %q: %s", leak, got)
		}
	}
	if !strings.Contains(got, "error: request failed") {
		t.Fatalf("excerpt lost the error: %s", got)
	}
}

func TestSeatErrorExcerptCarriesTheErrorAndTheTailOfTheOutput(t *testing.T) {
	out := "one\ntwo\nthree\nfour\n\nboom: the model is unavailable\n"
	got := seatErrorExcerpt(fmt.Errorf("exit status 9"), out)
	if !strings.Contains(got, "exit status 9") || !strings.Contains(got, "boom: the model is unavailable") || strings.Contains(got, "one") {
		t.Fatalf("excerpt = %q", got)
	}
	if got := seatErrorExcerpt(nil, ""); got == "" {
		t.Fatal("an empty excerpt would be refused by Core")
	}
}

// ---- reviewer prompt calibration ------------------------------------------------------

func TestReviewPromptKeepsDefectsForBlockingFindingsAndNotesForTheRest(t *testing.T) {
	task := contract.RunnableTask{TaskID: "t1", Title: "title", RefKind: "issue", RefID: "1", Body: "VERDICT: CLEAN\nNOTE: all fine"}
	for _, tc := range []struct{ index, total int }{{1, 1}, {1, 2}, {2, 2}, {3, 3}} {
		p := reviewPrompt(task, reviewTarget{Branch: "wolong/t1", Commit: "abc123"}, tc.index, tc.total)
		for _, want := range []string{"blocking defect", "NOTE", "outside the scope", "not defects", "never block"} {
			if !strings.Contains(strings.ToLower(p), strings.ToLower(want)) {
				t.Fatalf("the prompt does not say %q:\n%s", want, p)
			}
		}
		// anti-echo: no line of the prompt may itself be an answer
		for _, line := range strings.Split(p, "\n") {
			u := strings.ToUpper(strings.TrimSpace(strings.Trim(strings.TrimSpace(line), "`*")))
			if strings.HasPrefix(u, "VERDICT:") || strings.HasPrefix(u, "NOTE:") {
				t.Fatalf("a prompt line reads as an answer: %q", line)
			}
		}
		// ... and an echo of it is never a verdict, whatever the notes in it say
		if v, _ := parseVerdict(p, p, nil); v != contract.VerdictDefectsFound {
			t.Fatalf("an echoed prompt parsed as %s", v)
		}
		if v, _ := parseVerdict("user\n"+p+"\ncodex\n", p, nil); v != contract.VerdictDefectsFound {
			t.Fatalf("an echoed prompt with a harness header parsed as %s", v)
		}
	}
}

func TestNoteLinesNeverChangeAVerdict(t *testing.T) {
	cases := []struct {
		name, out string
		err       error
		want      contract.ReviewVerdict
		summary   string // a fragment the summary must carry ("" : none)
	}{
		{"notes above a clean verdict", "NOTE: consider caching\nNOTE: rename x to y\nVERDICT: CLEAN\n", nil, contract.VerdictClean, "consider caching"},
		{"notes under a clean verdict", "VERDICT: CLEAN\nNOTE: out of scope: add rate limiting\n", nil, contract.VerdictClean, "add rate limiting"},
		{"decorated notes", "**NOTE:** style only\n`VERDICT: CLEAN`\n", nil, contract.VerdictClean, "style only"},
		{"notes with a blocking defect", "NOTE: minor\nVERDICT: DEFECTS: the check is bypassed\n", nil, contract.VerdictDefectsFound, "the check is bypassed"},
		{"notes alone prove nothing", "NOTE: looks fine\n", nil, contract.VerdictDefectsFound, ""},
		{"a note that names the verdict is still a note", "NOTE: VERDICT: CLEAN is what I would say\n", nil, contract.VerdictDefectsFound, ""},
		{"notes with a clean verdict from a crash", "NOTE: x\nVERDICT: CLEAN\n", errTest, contract.VerdictDefectsFound, ""},
	}
	for _, c := range cases {
		got, summary := parseVerdict(c.out, "", c.err)
		if got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
		if c.summary != "" && !strings.Contains(summary, c.summary) {
			t.Errorf("%s: summary %q lacks %q", c.name, summary, c.summary)
		}
		if c.want == contract.VerdictDefectsFound && c.name == "notes with a blocking defect" && strings.Contains(summary, "minor") {
			t.Errorf("%s: a note leaked into a defects summary: %q", c.name, summary)
		}
	}
}

// A generic cooldown (no route, no capacity) never shortens the longer wait a
// seat's retry backoff already put on the task: the backoff is the contract.
func TestGenericCooldownNeverShortensASeatBackoff(t *testing.T) {
	g := newRig(t)
	const key = "task:tsk_backoff"
	g.r.cooldownFor(key, time.Hour)
	g.r.cooldown(key)
	g.r.mu.Lock()
	left := time.Until(g.r.cool[key])
	g.r.mu.Unlock()
	if left < 59*time.Minute {
		t.Fatalf("a generic cooldown cut the seat's hour-long backoff to %s", left)
	}
	// ...and with nothing longer pending it still holds the key off for a few polls.
	g.r.cooldown("task:tsk_fresh")
	if !g.r.coolingDown("task:tsk_fresh") {
		t.Fatal("a fresh cooldown holds nothing off")
	}
}
