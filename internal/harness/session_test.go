package harness_test

import (
	"context"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/harness"
)

// fakeSession proves the Session seam is implementable and travels on a Seat.
type fakeSession struct{ stopped bool }

func (f *fakeSession) PID() int                   { return 4242 }
func (f *fakeSession) Wait(context.Context) error { return nil }
func (f *fakeSession) Stop(context.Context) error { f.stopped = true; return nil }
func (f *fakeSession) Output() string             { return "out" }

type sessionDriver struct{ *harness.Stub }

func (d sessionDriver) Launch(ctx context.Context, spec harness.SeatSpec) (harness.Seat, error) {
	seat, err := d.Stub.Launch(ctx, spec)
	seat.Session = &fakeSession{}
	return seat, err
}

func TestStubSeatHasNoSession(t *testing.T) {
	st := harness.NewStub("d", harness.NewCapabilitySet())
	seat, err := st.Launch(context.Background(), harness.SeatSpec{SeatID: "s"})
	if err != nil || seat.Session != nil {
		t.Fatalf("the stub runs no process: %+v %v", seat, err)
	}
}

func TestStubRecordsProcessFieldsWithoutAliasingEnv(t *testing.T) {
	st := harness.NewStub("d", harness.NewCapabilitySet())
	env := map[string]string{"K": "v"}
	spec := harness.SeatSpec{SeatID: "s", Workdir: "/w", Prompt: "p", SessionID: "sess", Model: "m", Thinking: "high", Env: env, Timeout: time.Minute}
	if _, err := st.Launch(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	env["K"] = "changed"
	got := st.Launched()[0]
	if got.Workdir != "/w" || got.Prompt != "p" || got.SessionID != "sess" || got.Model != "m" || got.Thinking != "high" || got.Timeout != time.Minute {
		t.Fatalf("%+v", got)
	}
	if got.Env["K"] != "v" {
		t.Fatalf("the recorded Env aliases the caller's map: %v", got.Env)
	}
}

func TestSessionRidesOnSeatThroughRegistry(t *testing.T) {
	reg := harness.NewRegistry()
	if err := reg.Register(sessionDriver{harness.NewStub("live", harness.NewCapabilitySet())}); err != nil {
		t.Fatal(err)
	}
	seat, err := reg.Launch(context.Background(), "live", harness.SeatSpec{SeatID: "s"})
	if err != nil || seat.Session == nil || seat.Session.PID() != 4242 {
		t.Fatalf("%+v %v", seat, err)
	}
	if err := seat.Session.Stop(context.Background()); err != nil || !seat.Session.(*fakeSession).stopped {
		t.Fatal("Stop must reach the session")
	}
	if seat.Session.Output() != "out" || seat.Session.Wait(context.Background()) != nil {
		t.Fatal("Output/Wait")
	}
}
