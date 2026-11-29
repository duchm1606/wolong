package runner

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/harness"
)

// Soft working_for alert (--seat-warn-after): a seat running past SeatWarnAfter
// emits seat.activity.long_running and raises a deduplicated seat_long_running
// alert in Core, WITHOUT killing the seat.
func TestSeatWarnAfterEmitsSoftAlertWithoutKilling(t *testing.T) {
	g := newRig(t, func(c *Config) {
		c.SeatTimeout = 0      // endless wall-clock
		c.SeatIdleTimeout = -1 // disabled
		c.SeatWarnAfter = 80 * time.Millisecond
	})
	orig := g.builder
	delayed := &slowSessionDriver{inner: orig, sleep: 250 * time.Millisecond}
	reg := harness.NewRegistry()
	_ = reg.Register(delayed)
	_ = reg.Register(g.checker)
	g.r.cfg.Registry = reg

	task := g.task("M10-WARN1", "plain change")
	g.step(func() bool { return g.status(task) == "done" })

	if got := strings.Join(g.events(task, "seat.activity.long_running"), "\n"); !strings.Contains(got, "not killed") {
		t.Fatalf("expected seat.activity.long_running event, got %q", got)
	}
	if n := g.count(`SELECT COUNT(*) FROM alerts WHERE kind='seat_long_running'`); n != 1 {
		t.Fatalf("seat_long_running alerts = %d, want 1", n)
	}
}

type slowSessionDriver struct {
	inner *fixtureDriver
	sleep time.Duration
}

func (d *slowSessionDriver) ID() string                        { return d.inner.ID() }
func (d *slowSessionDriver) Capabilities() harness.CapabilitySet { return d.inner.Capabilities() }
func (d *slowSessionDriver) Launch(ctx context.Context, spec harness.SeatSpec) (harness.Seat, error) {
	seat, err := d.inner.Launch(ctx, spec)
	if err != nil {
		return seat, err
	}
	return harness.Seat{SeatID: seat.SeatID, Driver: seat.Driver, Session: &delayedSession{Session: seat.Session, delay: d.sleep}}, nil
}

type delayedSession struct {
	harness.Session
	delay time.Duration
}

func (s *delayedSession) Wait(ctx context.Context) error {
	select {
	case <-time.After(s.delay):
	case <-ctx.Done():
		return ctx.Err()
	}
	return s.Session.Wait(ctx)
}

// Endless wall-clock (SeatTimeout=0) paired with a short SeatIdleTimeout kills
// a silent hanging seat and classifies it as seat_timeout.
func TestSeatIdleTimeoutKillsSilentSeatUnderEndlessWallClock(t *testing.T) {
	g := newRig(t, func(c *Config) {
		c.SeatTimeout = 0 // endless wall-clock
		c.SeatIdleTimeout = 200 * time.Millisecond
		c.SeatWarnAfter = -1
		c.SeatRetryMax = -1
	})
	g.builder.set("FIXTURE_BUILD", "hang")
	task := g.task("M10-IDLE1", "plain change")

	g.step(func() bool { return g.status(task) == "parked_blocked" })
	if got := strings.Join(g.events(task, "seat.activity.seat_failed"), "\n"); !strings.Contains(got, FamilySeatTimeout) {
		t.Fatalf("expected seat_timeout failure on silent seat, got %q", got)
	}
}

// Regression test for team_of_reviewers stuck-loop cancellation:
//   - Round 1 (normal defects_found, no stuck_loop): reviewer-2 is NOT cancelled
//     when reviewer-1 returns defects first; both verdicts are recorded.
//   - Round 2 (stuck_loop trips on reviewer-1 + immediate retry_fresh ruling on
//     the same lease epoch): Core has already revoked all active review slots,
//     so reviewer-2 MUST be cancelled immediately (never burning time/tokens or
//     later hitting seat.review.denied).
func TestStuckLoopCancelsSiblingReviewerEvenAfterImmediateRetryFresh(t *testing.T) {
	g := newRig(t, func(c *Config) {
		c.Interval = 30 * time.Millisecond
		c.SeatTimeout = 0
		c.SeatIdleTimeout = -1
		c.SeatWarnAfter = -1
	})
	g.rule("risky", "*danger*", "team_of_reviewers")

	r2Round2Started := make(chan struct{})
	r2Round2Cancelled := make(chan struct{})
	r2Round2Released := make(chan struct{})
	drv := &siblingCancelDriver{
		inner:             g.checker,
		r2Round2Started:   r2Round2Started,
		r2Round2Cancelled: r2Round2Cancelled,
		r2Round2Released:  r2Round2Released,
	}
	reg := harness.NewRegistry()
	_ = reg.Register(g.builder)
	_ = reg.Register(drv)
	g.r.cfg.Registry = reg

	task := g.task("M10-SIBLING", "danger zone change")

	// Drive cleanly through build 1 -> review 1 (2 defects) -> build 2 -> review 2 launch.
	ctx := context.Background()
	r2Launched := false
	for !r2Launched {
		if err := g.r.Tick(ctx); err != nil {
			t.Fatalf("tick: %v", err)
		}
		select {
		case <-r2Round2Started:
			r2Launched = true
		case <-time.After(25 * time.Millisecond):
		}
	}

	// Now reviewer-1 finishes round 2 and trips stuck_loop while NO Tick runs.
	// Resolve retry_fresh immediately so the task is already back to "active" at
	// the same lease epoch before any future Tick could observe it parked.
	decDeadline := time.Now().Add(5 * time.Second)
	for g.count(`SELECT COUNT(*) FROM decisions WHERE task_id=? AND status='open'`, task) == 0 {
		if time.Now().After(decDeadline) {
			t.Fatal("timed out waiting for stuck_loop decision to open")
		}
		time.Sleep(10 * time.Millisecond)
	}
	decID := g.str(`SELECT decision_id FROM decisions WHERE task_id=? AND status='open' ORDER BY created_at DESC LIMIT 1`, task)
	if _, err := g.env.E.ResolveDecision(ctx, g.alice(), core.ResolveRequest{
		DecisionID: decID, ExpectedDecisionRevision: 1, ChoiceID: "retry_fresh",
	}); err != nil {
		t.Fatalf("resolve retry_fresh: %v", err)
	}

	// Without any Tick having observed the parked state, runReview itself MUST
	// cancel sibling reviewer-2 promptly because Core revoked its slot.
	select {
	case <-r2Round2Cancelled:
	case <-time.After(2 * time.Second):
		close(r2Round2Released)
		_ = g.r.WaitIdle(ctx)
		t.Fatal("round 2 sibling reviewer-2 was NOT cancelled promptly after reviewer-1 tripped stuck_loop")
	}

	// Complete the round and let build 3 + review 3 finish to done.
	if err := g.r.WaitIdle(ctx); err != nil {
		t.Fatalf("waitIdle: %v", err)
	}
	g.builder.set("FIXTURE_CONTENT", "round 3 fix")
	g.step(func() bool { return g.status(task) == "done" })

	// Round 1 commit must have recorded BOTH reviewers (normal defects_found did not cancel sibling).
	firstCommit := g.str(`SELECT commit_sha FROM task_facts WHERE task_id=? ORDER BY rowid ASC LIMIT 1`, task)
	if n := g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=? AND commit_sha=?`, task, firstCommit); n != 2 {
		t.Fatalf("round 1 reviews on %s = %d, want 2 (normal defects_found must not cancel sibling)", firstCommit, n)
	}
	if n := g.count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind='seat.review.denied'`, task); n != 0 {
		t.Fatalf("unexpected seat.review.denied events = %d, want 0", n)
	}
}

type siblingCancelDriver struct {
	inner             *fixtureDriver
	mu                sync.Mutex
	roundBySeat       map[string]int
	r2Round2Started   chan struct{}
	r2Round2Cancelled chan struct{}
	r2Round2Released  chan struct{}
}

func (d *siblingCancelDriver) ID() string                        { return d.inner.ID() }
func (d *siblingCancelDriver) Capabilities() harness.CapabilitySet { return d.inner.Capabilities() }
func (d *siblingCancelDriver) Launch(ctx context.Context, spec harness.SeatSpec) (harness.Seat, error) {
	d.mu.Lock()
	if d.roundBySeat == nil {
		d.roundBySeat = map[string]int{}
	}
	d.roundBySeat[spec.SeatID]++
	round := d.roundBySeat[spec.SeatID]
	d.mu.Unlock()

	var sess harness.Session
	switch {
	case round == 1 && spec.SeatID == "reviewer-1":
		sess = &staticSession{out: "checked\nVERDICT: DEFECTS: round 1 r1 defect\n"}
	case round == 1 && spec.SeatID == "reviewer-2":
		sess = &staticSession{out: "checked\nVERDICT: DEFECTS: round 1 r2 defect\n", delay: 120 * time.Millisecond}
	case round == 2 && spec.SeatID == "reviewer-1":
		sess = &staticSession{out: "checked\nVERDICT: DEFECTS: round 2 r1 stuck defect\n", waitFor: d.r2Round2Started}
	case round == 2 && spec.SeatID == "reviewer-2":
		sess = &blockingCancelSession{
			started:   d.r2Round2Started,
			cancelled: d.r2Round2Cancelled,
			released:  d.r2Round2Released,
		}
	default:
		sess = &staticSession{out: "all good\nVERDICT: CLEAN\n"}
	}
	return harness.Seat{SeatID: spec.SeatID, Driver: d.ID(), Session: sess}, nil
}

type staticSession struct {
	out     string
	delay   time.Duration
	waitFor <-chan struct{}
}

func (s *staticSession) PID() int                      { return 0 }
func (s *staticSession) Output() string                { return s.out }
func (s *staticSession) Stop(context.Context) error    { return nil }
func (s *staticSession) Wait(ctx context.Context) error {
	if s.waitFor != nil {
		select {
		case <-s.waitFor:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

type blockingCancelSession struct {
	started   chan struct{}
	cancelled chan struct{}
	released  chan struct{}
	onceStart sync.Once
	onceCan   sync.Once
}

func (s *blockingCancelSession) PID() int       { return 0 }
func (s *blockingCancelSession) Output() string { return "VERDICT: DEFECTS\nlate sibling\n" }
func (s *blockingCancelSession) Stop(context.Context) error {
	s.onceCan.Do(func() { close(s.cancelled) })
	return nil
}

func (s *blockingCancelSession) Wait(ctx context.Context) error {
	s.onceStart.Do(func() { close(s.started) })
	select {
	case <-ctx.Done():
		s.onceCan.Do(func() { close(s.cancelled) })
		return ctx.Err()
	case <-s.cancelled:
		return context.Canceled
	case <-s.released:
		return nil
	}
}
