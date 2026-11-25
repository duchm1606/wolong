package view_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/view"
)

func rcpt(t *testing.T, v *Env, conn, key string, st contract.DeliveryStatus, errText string) {
	t.Helper()
	r := contract.DeliveryReceipt{SchemaVersion: 1, DeliveryKey: key, ConnectionID: conn, Status: st, AttemptedAt: v.Ts()}
	if errText != "" {
		r.Error = &errText
	}
	must(t, v.E.RecordReceipt(bg, r))
}

func connOf(t *testing.T, d view.Doc, id string) view.Connection {
	t.Helper()
	for _, c := range d.Connections {
		if c.ConnectionID == id {
			return c
		}
	}
	t.Fatalf("no connection %s", id)
	return view.Connection{}
}

func deliveryStatus(t *testing.T, v *Env, dec string) string {
	t.Helper()
	for _, it := range build(t, v, Alice).DecisionInbox {
		if it.DecisionID == dec {
			return it.DeliveryStatus
		}
	}
	t.Fatalf("decision %s not in inbox", dec)
	return ""
}

func TestConnectionSurfacesCircuitState(t *testing.T) {
	v := New(t)
	if c := connOf(t, build(t, v, Alice), ConnA); c.CircuitState != "closed" || c.Status != "healthy" {
		t.Fatalf("%+v", c)
	}
	for _, tc := range []struct {
		state      contract.CircuitState
		wantStatus string
	}{{contract.CircuitOpen, "degraded"}, {contract.CircuitHalfOpen, "degraded"}, {contract.CircuitClosed, "healthy"}} {
		must(t, v.E.ReportConnectionHealth(bg, ConnA, contract.ConnectionHealth{CircuitState: tc.state, ConsecutiveFailures: 3}))
		d := build(t, v, Alice)
		if c := connOf(t, d, ConnA); c.CircuitState != string(tc.state) || c.Status != tc.wantStatus {
			t.Fatalf("%s: %+v", tc.state, c)
		}
		if other := connOf(t, d, ConnB); other.CircuitState != "closed" || other.Status != "healthy" {
			t.Fatalf("a breaker on conn_a leaked to conn_b: %+v", other)
		}
	}
	// A disabled connection reads disabled even with an open breaker.
	must(t, v.E.ReportConnectionHealth(bg, ConnM, contract.ConnectionHealth{CircuitState: contract.CircuitOpen}))
	must(t, v.E.BindConnection(bg, core.Caller{PrincipalID: Alice}, core.ConnectionBinding{ConnectionID: ConnM, ConnectorType: "typeY", ProjectID: ProjA, ExternalTenantID: "tenant_2", Enabled: false, MirrorDecisionStatus: true}))
	if c := connOf(t, build(t, v, Alice), ConnM); c.Status != "disabled" || c.CircuitState != "open" {
		t.Fatalf("%+v", c)
	}
	// The wire name is part of ViewDoc v1.
	raw, err := json.Marshal(build(t, v, Alice).Connections)
	must(t, err)
	if !strings.Contains(string(raw), `"circuitState":"closed"`) {
		t.Fatalf("circuitState missing from wire form: %s", raw)
	}
}

func TestDeliveryStatusFailedFallbackActive(t *testing.T) {
	v := New(t)
	_, dec := v.Decision("V2-1", contract.TierRoutine)
	pk, fk := PrimaryKey(dec, 1), "del_"+dec+"_r1_fallback_"+ConnM
	if s := deliveryStatus(t, v, dec); s != "pending" {
		t.Fatal(s)
	}
	rcpt(t, v, ConnA, pk, contract.DeliveryPermanentError, "channel_not_found")
	if s := deliveryStatus(t, v, dec); s != "delivery_uncertain" {
		t.Fatalf("failed primary with no fallback must read delivery_uncertain, got %s", s)
	}
	if _, err := v.E.SweepOutbound(bg); err != nil {
		t.Fatal(err)
	}
	if s := deliveryStatus(t, v, dec); s != "failed_fallback_active" {
		t.Fatalf("queued fallback: %s", s)
	}
	rcpt(t, v, ConnM, fk, contract.DeliveryDelivered, "")
	if s := deliveryStatus(t, v, dec); s != "failed_fallback_active" {
		t.Fatalf("delivered fallback: %s", s)
	}
	// The fallback fails permanently too: nothing is active any more.
	_, dec2 := v.Decision("V2-2", contract.TierRoutine)
	rcpt(t, v, ConnA, PrimaryKey(dec2, 1), contract.DeliveryUncertain, "x")
	v.Clk.Advance(23*time.Hour + time.Minute)
	if _, err := v.E.SweepOutbound(bg); err != nil {
		t.Fatal(err)
	}
	if s := deliveryStatus(t, v, dec2); s != "failed_fallback_active" {
		t.Fatal(s)
	}
	rcpt(t, v, ConnM, "del_"+dec2+"_r1_fallback_"+ConnM, contract.DeliveryPermanentError, "gone")
	if s := deliveryStatus(t, v, dec2); s != "delivery_uncertain" {
		t.Fatalf("dead fallback must not read active: %s", s)
	}
	// If the primary eventually lands, delivered wins over everything.
	rcpt(t, v, ConnA, PrimaryKey(dec2, 1), contract.DeliveryDelivered, "")
	if s := deliveryStatus(t, v, dec2); s != "delivered" {
		t.Fatal(s)
	}
	// A healthy primary never shows fallback even when a (healthy) mirror exists.
	_, dec3 := v.Decision("V2-3", contract.TierRoutine)
	rcpt(t, v, ConnA, PrimaryKey(dec3, 1), contract.DeliveryDelivered, "")
	if s := deliveryStatus(t, v, dec3); s != "delivered" {
		t.Fatal(s)
	}
}

func TestDeliveredIsMonotonicInView(t *testing.T) {
	v := New(t)
	_, dec := v.Decision("V2-4", contract.TierRoutine)
	key := PrimaryKey(dec, 1)
	rcpt(t, v, ConnA, key, contract.DeliveryDelivered, "")
	for _, st := range []contract.DeliveryStatus{contract.DeliveryUncertain, contract.DeliveryRetryableError, contract.DeliveryPermanentError} {
		v.Clk.Advance(time.Minute)
		rcpt(t, v, ConnA, key, st, "late boom")
		d := build(t, v, Alice)
		c := connOf(t, d, ConnA)
		if s := deliveryStatus(t, v, dec); s != "delivered" {
			t.Fatalf("late %s downgraded delivered to %s", st, s)
		}
		if c.DeliveryUncertain != 0 || d.Summary.DeliveryUncertain != 0 || c.Status != "healthy" || c.LastError != "" {
			t.Fatalf("late %s left connection degraded: %+v summary=%+v", st, c, d.Summary)
		}
	}
}

func TestLastErrorClearsWhenDeliveryClosesSupersedesOrRecovers(t *testing.T) {
	lastErr := func(v *Env) string { return connOf(t, build(t, v, Alice), ConnA).LastError }

	t.Run("recovered", func(t *testing.T) {
		v := New(t)
		_, dec := v.Decision("V2-5", contract.TierRoutine)
		rcpt(t, v, ConnA, PrimaryKey(dec, 1), contract.DeliveryRetryableError, "HTTP 429")
		if e := lastErr(v); e != "HTTP 429" {
			t.Fatalf("live error missing: %q", e)
		}
		v.Clk.Advance(time.Minute)
		rcpt(t, v, ConnA, PrimaryKey(dec, 1), contract.DeliveryDelivered, "")
		if e := lastErr(v); e != "" {
			t.Fatalf("recovered delivery still shows %q", e)
		}
	})
	t.Run("closed", func(t *testing.T) {
		v := New(t)
		_, dec := v.Decision("V2-6", contract.TierRoutine)
		rcpt(t, v, ConnA, PrimaryKey(dec, 1), contract.DeliveryPermanentError, "channel_not_found")
		if e := lastErr(v); e != "channel_not_found" {
			t.Fatalf("%q", e)
		}
		_, err := v.E.ResolveDecision(bg, core.Caller{PrincipalID: Alice}, core.ResolveRequest{DecisionID: dec, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
		must(t, err)
		if e := lastErr(v); e != "" {
			t.Fatalf("closed decision still shows %q", e)
		}
	})
	t.Run("superseded", func(t *testing.T) {
		v := New(t)
		_, dec := v.Decision("V2-7", contract.TierRoutine)
		rcpt(t, v, ConnA, PrimaryKey(dec, 1), contract.DeliveryUncertain, "HTTP 504")
		_, err := v.E.AmendDecision(bg, core.Caller{PrincipalID: Lead}, core.AmendRequest{DecisionID: dec, ExpectedDecisionRevision: 1,
			Summary: "revised?", Evidence: []string{"e"}, Choices: Choices(), DefaultChoiceID: "opt_keep", CostOfWaiting: "blocks"})
		must(t, err)
		if e := lastErr(v); e != "" {
			t.Fatalf("superseded revision still shows %q", e)
		}
	})
	t.Run("most recent live error wins", func(t *testing.T) {
		v := New(t)
		_, d1 := v.Decision("V2-8", contract.TierRoutine)
		_, d2 := v.Decision("V2-9", contract.TierRoutine)
		rcpt(t, v, ConnA, PrimaryKey(d1, 1), contract.DeliveryRetryableError, "older")
		v.Clk.Advance(time.Minute)
		rcpt(t, v, ConnA, PrimaryKey(d2, 1), contract.DeliveryRetryableError, "newer")
		if e := lastErr(v); e != "newer" {
			t.Fatal(e)
		}
		// Recovering the newest falls back to the still-live older error rather than going blank.
		v.Clk.Advance(time.Minute)
		rcpt(t, v, ConnA, PrimaryKey(d2, 1), contract.DeliveryDelivered, "")
		if e := lastErr(v); e != "older" {
			t.Fatalf("got %q", e)
		}
	})
}
