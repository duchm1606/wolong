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

func alertKinds(d view.Doc, kind, subject string) int {
	n := 0
	for _, a := range d.Alerts {
		if a.Kind == kind && a.SubjectID == subject {
			n++
		}
	}
	return n
}

func resolve(t *testing.T, v *Env, dec string) {
	t.Helper()
	_, err := v.E.ResolveDecision(bg, core.Caller{PrincipalID: Alice}, core.ResolveRequest{DecisionID: dec, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
	must(t, err)
}

// delivery_uncertain, circuit_open and no_fallback_channel are raised once; the
// view must stop showing them when the condition resolved, or `wolong doctor`
// prints a stale alert next to a healthy connection.
func TestAlertsAreFilteredByLivenessOnRecovery(t *testing.T) {
	t.Run("delivery_uncertain clears on delivery", func(t *testing.T) {
		v := New(t)
		_, dec := v.Decision("AL-1", contract.TierRoutine)
		key := PrimaryKey(dec, 1)
		rcpt(t, v, ConnA, key, contract.DeliveryUncertain, "HTTP 504")
		if alertKinds(build(t, v, Alice), "delivery_uncertain", key) != 1 {
			t.Fatal("a live delivery_uncertain alert must be shown")
		}
		v.Clk.Advance(time.Minute)
		rcpt(t, v, ConnA, key, contract.DeliveryDelivered, "")
		if n := alertKinds(build(t, v, Alice), "delivery_uncertain", key); n != 0 {
			t.Fatalf("alert for a delivered key still shown (%d)", n)
		}
		// The ledger keeps the alert; only the view is liveness-filtered.
		if v.Count(`SELECT COUNT(*) FROM alerts WHERE kind='delivery_uncertain' AND subject_id=?`, key) != 1 {
			t.Fatal("the stored alert must not be deleted")
		}
	})
	t.Run("delivery_uncertain clears when the decision closes", func(t *testing.T) {
		v := New(t)
		_, dec := v.Decision("AL-2", contract.TierRoutine)
		key := PrimaryKey(dec, 1)
		rcpt(t, v, ConnA, key, contract.DeliveryUncertain, "HTTP 504")
		resolve(t, v, dec)
		if n := alertKinds(build(t, v, Alice), "delivery_uncertain", key); n != 0 {
			t.Fatalf("alert for a closed decision still shown (%d)", n)
		}
	})
	t.Run("delivery_uncertain clears when a newer revision supersedes", func(t *testing.T) {
		v := New(t)
		_, dec := v.Decision("AL-3", contract.TierRoutine)
		key := PrimaryKey(dec, 1)
		rcpt(t, v, ConnA, key, contract.DeliveryUncertain, "HTTP 504")
		_, err := v.E.AmendDecision(bg, core.Caller{PrincipalID: Lead}, core.AmendRequest{DecisionID: dec, ExpectedDecisionRevision: 1,
			Summary: "revised?", Evidence: []string{"e"}, Choices: Choices(), DefaultChoiceID: "opt_keep", CostOfWaiting: "blocks"})
		must(t, err)
		if n := alertKinds(build(t, v, Alice), "delivery_uncertain", key); n != 0 {
			t.Fatalf("alert for a superseded revision still shown (%d)", n)
		}
		// An uncertain delivery of the current revision is still shown.
		key2 := PrimaryKey(dec, 2)
		rcpt(t, v, ConnA, key2, contract.DeliveryUncertain, "HTTP 504")
		if alertKinds(build(t, v, Alice), "delivery_uncertain", key2) != 1 {
			t.Fatal("live alert of the current revision missing")
		}
	})
	t.Run("circuit_open clears once the circuit closes", func(t *testing.T) {
		v := New(t)
		must(t, v.E.ReportConnectionHealth(bg, ConnA, contract.ConnectionHealth{CircuitState: contract.CircuitOpen, ConsecutiveFailures: 5}))
		count := func() int {
			n := 0
			for _, a := range build(t, v, Alice).Alerts {
				if a.Kind == "circuit_open" && strings.HasPrefix(a.SubjectID, ConnA+"@") {
					n++
				}
			}
			return n
		}
		if count() != 1 {
			t.Fatal("open circuit must be alerted")
		}
		v.Clk.Advance(time.Minute)
		must(t, v.E.ReportConnectionHealth(bg, ConnA, contract.ConnectionHealth{CircuitState: contract.CircuitHalfOpen}))
		if count() != 1 {
			t.Fatal("a half_open circuit has not recovered yet")
		}
		v.Clk.Advance(time.Minute)
		must(t, v.E.ReportConnectionHealth(bg, ConnA, contract.ConnectionHealth{CircuitState: contract.CircuitClosed}))
		if count() != 0 {
			t.Fatal("circuit_open alert still shown after the circuit closed")
		}
		if v.Count(`SELECT COUNT(*) FROM alerts WHERE kind='circuit_open'`) != 1 {
			t.Fatal("the stored alert must not be deleted")
		}
	})
	t.Run("no_fallback_channel clears when the decision closes", func(t *testing.T) {
		v := New(t)
		r, err := v.E.IngestSignal(bg, v.Signal(ConnB, contract.WorkRequested, "issue", "AL-4"))
		must(t, err)
		key := PrimaryKey(r.DecisionID, 1)
		rcpt(t, v, ConnB, key, contract.DeliveryPermanentError, "revoked")
		_, err = v.E.SweepOutbound(bg)
		must(t, err)
		if alertKinds(build(t, v, Alice), "no_fallback_channel", key) != 1 {
			t.Fatal("no_fallback_channel must be shown while the decision is open")
		}
		choice := v.Str(`SELECT json_extract(choices,'$[0].choiceId') FROM decision_revisions WHERE decision_id=? AND revision=1`, r.DecisionID)
		_, err = v.E.ResolveDecision(bg, core.Caller{PrincipalID: Alice}, core.ResolveRequest{DecisionID: r.DecisionID, ExpectedDecisionRevision: 1, ChoiceID: choice})
		must(t, err)
		if n := alertKinds(build(t, v, Alice), "no_fallback_channel", key); n != 0 {
			t.Fatalf("no_fallback_channel for a closed decision still shown (%d)", n)
		}
	})
	t.Run("no_fallback_channel clears once a fallback delivery exists", func(t *testing.T) {
		v := New(t)
		// The only secondary starts disabled, so the sweep alerts; enabling it lets the next sweep fall back.
		bind := func(enabled bool) {
			must(t, v.E.BindConnection(bg, core.Caller{PrincipalID: Alice}, core.ConnectionBinding{ConnectionID: ConnM, ConnectorType: "typeY", ProjectID: ProjA, ExternalTenantID: "tenant_2", Enabled: enabled, MirrorDecisionStatus: true}))
		}
		bind(false)
		_, dec := v.Decision("AL-5", contract.TierRoutine)
		key := PrimaryKey(dec, 1)
		rcpt(t, v, ConnA, key, contract.DeliveryPermanentError, "revoked")
		_, err := v.E.SweepOutbound(bg)
		must(t, err)
		if alertKinds(build(t, v, Alice), "no_fallback_channel", key) != 1 {
			t.Fatal("no_fallback_channel missing")
		}
		bind(true)
		_, err = v.E.SweepOutbound(bg)
		must(t, err)
		if n := alertKinds(build(t, v, Alice), "no_fallback_channel", key); n != 0 {
			t.Fatalf("no_fallback_channel still shown with a fallback delivery queued (%d)", n)
		}
	})
}

// A mirror "Closed" update or a status card that is stuck (parked
// delivery_uncertain, or permanent_error) is a failed delivery like any other:
// connection health, lastError and the summary count must show it.
func TestStuckExternalWritebackDegradesConnectionHealth(t *testing.T) {
	cardKey := func(v *Env, task string) string {
		return v.Str(`SELECT delivery_key FROM outbox WHERE task_id=? AND intent_type='ExternalWriteback' ORDER BY rowid DESC LIMIT 1`, task)
	}
	for _, tc := range []struct {
		name    string
		status  contract.DeliveryStatus
		stopped bool
	}{
		{"parked delivery_uncertain", contract.DeliveryUncertain, true},
		{"permanent_error", contract.DeliveryPermanentError, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := New(t)
			task := v.Task("WB-V1")
			key := cardKey(v, task)
			if key == "" {
				t.Fatal("task has no status card")
			}
			d := build(t, v, Alice)
			if c := connOf(t, d, ConnA); c.QueueDepth != 1 || c.DeliveryUncertain != 0 || c.Status != "healthy" {
				t.Fatalf("a queued card is queueDepth but not a failure: %+v", c)
			}
			msg := "retry refused: neither idempotent nor reconcilable"
			must(t, v.E.RecordReceipt(bg, contract.DeliveryReceipt{SchemaVersion: 1, DeliveryKey: key, ConnectionID: ConnA, Status: tc.status, AttemptedAt: v.Ts(), Error: &msg, RetriesStopped: tc.stopped}))
			d = build(t, v, Alice)
			c := connOf(t, d, ConnA)
			if c.Status != "degraded" || c.DeliveryUncertain != 1 || c.LastError != msg || c.QueueDepth != 0 || d.Summary.DeliveryUncertain != 1 {
				t.Fatalf("stuck writeback not surfaced: %+v summary=%+v", c, d.Summary)
			}
			if alertKinds(d, "delivery_uncertain", key) != 1 {
				t.Fatal("the stuck writeback's alert must stay visible")
			}
			// A reconciliation that finds it landed (a delivered receipt) clears everything.
			v.Clk.Advance(time.Minute)
			rcpt(t, v, ConnA, key, contract.DeliveryDelivered, "")
			d = build(t, v, Alice)
			if c := connOf(t, d, ConnA); c.Status != "healthy" || c.DeliveryUncertain != 0 || c.LastError != "" || d.Summary.DeliveryUncertain != 0 || alertKinds(d, "delivery_uncertain", key) != 0 {
				t.Fatalf("recovered writeback still shown: %+v summary=%+v", c, d.Summary)
			}
		})
	}

	t.Run("a superseded status card is not live", func(t *testing.T) {
		v := New(t)
		// Opening a decision parks the task, which queues a second (newer) card.
		task, _ := v.Decision("WB-V2", contract.TierRoutine)
		old := v.Str(`SELECT delivery_key FROM outbox WHERE task_id=? AND intent_type='ExternalWriteback' ORDER BY rowid LIMIT 1`, task)
		newest := cardKey(v, task)
		if old == newest {
			t.Fatal("expected a newer status card after the task parked")
		}
		rcpt(t, v, ConnA, old, contract.DeliveryPermanentError, "gone")
		if c := connOf(t, build(t, v, Alice), ConnA); c.DeliveryUncertain != 0 || c.Status != "healthy" || c.LastError != "" {
			t.Fatalf("a replaced card still degrades the connection: %+v", c)
		}
		// The newest card failing does degrade it.
		rcpt(t, v, ConnA, newest, contract.DeliveryPermanentError, "gone")
		if c := connOf(t, build(t, v, Alice), ConnA); c.DeliveryUncertain != 1 || c.Status != "degraded" || c.LastError != "gone" {
			t.Fatalf("%+v", c)
		}
	})

	t.Run("a closed-decision Closed update that fails is surfaced", func(t *testing.T) {
		v := New(t)
		_, dec := v.Decision("WB-V3", contract.TierRoutine)
		rcpt(t, v, ConnM, "del_"+dec+"_r1_mirror_"+ConnM, contract.DeliveryDelivered, "")
		v.Clk.Advance(time.Minute)
		must(t, v.E.RecordReceipt(bg, contract.DeliveryReceipt{SchemaVersion: 1, DeliveryKey: "del_" + dec + "_r1_mirror_" + ConnM, ConnectionID: ConnM, Status: contract.DeliveryDelivered, ExternalMessageID: "m1", AttemptedAt: v.Ts()}))
		resolve(t, v, dec)
		wb := "wb_closed_del_" + dec + "_r1_mirror_" + ConnM
		if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key=?`, wb) != 1 {
			t.Fatal("no Closed update queued")
		}
		msg := "message_not_found"
		must(t, v.E.RecordReceipt(bg, contract.DeliveryReceipt{SchemaVersion: 1, DeliveryKey: wb, ConnectionID: ConnM, Status: contract.DeliveryPermanentError, AttemptedAt: v.Ts(), Error: &msg}))
		d := build(t, v, Alice)
		if c := connOf(t, d, ConnM); c.Status != "degraded" || c.DeliveryUncertain != 1 || c.LastError != msg || d.Summary.DeliveryUncertain != 1 {
			t.Fatalf("failed Closed update not surfaced: %+v summary=%+v", c, d.Summary)
		}
	})
}
