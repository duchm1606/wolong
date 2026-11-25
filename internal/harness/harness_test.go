package harness_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/claude"
	"github.com/duchoang/wolong/internal/harness/codex"
)

// Acceptance 10 (harness half): both stub drivers register behind harness.Driver
// and the ceiling rejects authority above what a driver can enforce.
func TestStubDriversRegisterBehindDriverInterface(t *testing.T) {
	var _ harness.Driver = claude.New()
	var _ harness.Driver = codex.New()
	r := harness.NewRegistry()
	if err := r.Register(claude.New()); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(codex.New()); err != nil {
		t.Fatal(err)
	}
	if got := r.IDs(); !reflect.DeepEqual(got, []string{"claude-code", "codex"}) {
		t.Fatalf("ids %v", got)
	}
	if err := r.Register(claude.New()); err == nil {
		t.Fatal("duplicate driver ID must be rejected")
	}
	if err := r.Register(harness.NewStub("", nil)); err == nil {
		t.Fatal("empty driver ID must be rejected")
	}
}

func TestCeilingRejectsAuthorityAboveCapabilities(t *testing.T) {
	cl, cx := claude.New(), codex.New()
	r := harness.NewRegistry()
	_ = r.Register(cl)
	_ = r.Register(cx)
	allowlisted := harness.SeatSpec{SeatID: "s1", TaskID: "t1", Role: "builder",
		Authority: harness.Authority{WriteScope: []string{"src/"}, ToolAllowlist: []string{"read", "edit"}}}

	if _, err := r.Launch(context.Background(), "claude-code", allowlisted); err != nil {
		t.Fatalf("claude-code can enforce an allowlist: %v", err)
	}
	_, err := r.Launch(context.Background(), "codex", allowlisted)
	var ce *harness.CeilingError
	if !errors.As(err, &ce) || !reflect.DeepEqual(ce.Missing, []harness.Capability{harness.CapEnforceToolAllowlist}) {
		t.Fatalf("codex must be refused an allowlisted seat, got %v", err)
	}
	// The driver is never reached when the ceiling refuses.
	if n := len(cx.Launched()); n != 0 {
		t.Fatalf("codex stub was launched %d times despite the ceiling", n)
	}
	if n := len(cl.Launched()); n != 1 {
		t.Fatalf("claude stub launches: %d", n)
	}
	// Read-only seats fit both.
	ro := harness.SeatSpec{SeatID: "s2", Authority: harness.Authority{ReadOnly: true}}
	for _, id := range []string{"claude-code", "codex"} {
		if _, err := r.Launch(context.Background(), id, ro); err != nil {
			t.Fatalf("%s read-only: %v", id, err)
		}
	}
	// A harness with no enforcement at all cannot hold any restricted role.
	r2 := harness.NewRegistry()
	_ = r2.Register(harness.NewStub("bare", harness.NewCapabilitySet()))
	for _, a := range []harness.Authority{{ReadOnly: true}, {WriteScope: []string{"x"}}, {ToolAllowlist: []string{"x"}}} {
		if err := r2.CheckCeiling("bare", a); err == nil {
			t.Fatalf("bare harness accepted %+v", a)
		}
	}
	// Unrestricted authority requires nothing.
	if err := r2.CheckCeiling("bare", harness.Authority{}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Launch(context.Background(), "nope", ro); err == nil {
		t.Fatal("unknown driver")
	}
}
