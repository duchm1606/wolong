package runner

import (
	"context"
	"strings"
	"testing"
	"time"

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
