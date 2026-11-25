package core_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
)

func ptr[T any](v T) *T { return &v }

func mirrorKey(dec string, rev int, conn string) string {
	return fmt.Sprintf("del_%s_r%d_mirror_%s", dec, rev, conn)
}
func fallbackKey(dec string, rev int, conn string) string {
	return fmt.Sprintf("del_%s_r%d_fallback_%s", dec, rev, conn)
}

func receipt(v *Env, conn, key string, st contract.DeliveryStatus, msgID, errText string) error {
	r := contract.DeliveryReceipt{SchemaVersion: 1, DeliveryKey: key, ConnectionID: conn, Status: st, ExternalMessageID: msgID, AttemptedAt: v.Ts()}
	if errText != "" {
		r.Error = &errText
	}
	return v.E.RecordReceipt(bg, r)
}

func claim(t *testing.T, v *Env, conn string, limit int, ttl time.Duration) []contract.OutboundIntent {
	t.Helper()
	out, err := v.E.ClaimOutbound(bg, conn, "worker-1", limit, ttl)
	must(t, err)
	return out
}

func byKey(in []contract.OutboundIntent) map[string]contract.OutboundIntent {
	m := map[string]contract.OutboundIntent{}
	for _, i := range in {
		m[i.DeliveryKey()] = i
	}
	return m
}

// bindMirrorIdentities lets Alice and Bob reply from the mirror connection.
func bindMirrorIdentities(t *testing.T, v *Env) {
	t.Helper()
	must(t, v.E.BindIdentity(bg, core.Caller{PrincipalID: Alice}, ConnM, "M_ALICE", Alice))
	must(t, v.E.BindIdentity(bg, core.Caller{PrincipalID: Alice}, ConnM, "M_BOB", Bob))
}

// ---- 2. explicit target & settings -----------------------------------------

func TestExplicitTargetFlowsIntoDeliveryAndSettingsPersist(t *testing.T) {
	v := New(t)
	alice := core.Caller{PrincipalID: Alice}
	rl, cb := contract.RateLimitConfig{RPM: 30, Burst: 3}, contract.CircuitBreakerConfig{ConsecutiveFailures: 2, CooldownSec: 45}
	must(t, v.E.BindConnection(bg, alice, core.ConnectionBinding{ConnectionID: ConnA, ConnectorType: "typeX", ProjectID: ProjA, ExternalTenantID: Tenant, Enabled: true, PrimaryDecisionChannel: true,
		TargetChannelID: ptr("C_ALERTS"), TargetThreadID: ptr("T_77"), RateLimit: &rl, CircuitBreaker: &cb}))
	_, dec := v.Decision("M2-T1", contract.TierRoutine)
	var d contract.DecisionDelivery
	d = *mustDecode(t, v.Str(`SELECT payload FROM outbox WHERE delivery_key=?`, PrimaryKey(dec, 1))).DecisionDelivery
	if d.Target == nil || d.Target.ChannelID != "C_ALERTS" || d.Target.ThreadID != "T_77" {
		t.Fatalf("explicit target not used: %+v", d.Target)
	}
	// The mirror has no explicit target: it still routes to its own tenant, no thread.
	md := *mustDecode(t, v.Str(`SELECT payload FROM outbox WHERE delivery_key=?`, mirrorKey(dec, 1, ConnM))).DecisionDelivery
	if md.Target == nil || md.Target.ChannelID != "tenant_2" || md.Target.ThreadID != "" {
		t.Fatalf("tenant fallback broken: %+v", md.Target)
	}
	cfg, err := v.E.ConnectionConfig(bg, ConnA)
	must(t, err)
	if cfg.TargetChannelID != "C_ALERTS" || cfg.TargetThreadID != "T_77" || cfg.RateLimit != rl || cfg.CircuitBreaker != cb || cfg.Health.CircuitState != contract.CircuitClosed || !cfg.Enabled {
		t.Fatalf("%+v", cfg)
	}
	// A later bind that does not mention the settings must not reset them (nil = unchanged).
	must(t, v.E.BindConnection(bg, alice, core.ConnectionBinding{ConnectionID: ConnA, ConnectorType: "typeX", ProjectID: ProjA, ExternalTenantID: Tenant, Enabled: true, PrimaryDecisionChannel: true}))
	if cfg2, _ := v.E.ConnectionConfig(bg, ConnA); cfg2.TargetChannelID != "C_ALERTS" || cfg2.RateLimit != rl || cfg2.CircuitBreaker != cb {
		t.Fatalf("settings were reset by an unrelated bind: %+v", cfg2)
	}
	// Explicit empty target clears it back to the tenant.
	must(t, v.E.BindConnection(bg, alice, core.ConnectionBinding{ConnectionID: ConnA, ConnectorType: "typeX", ProjectID: ProjA, ExternalTenantID: Tenant, Enabled: true, PrimaryDecisionChannel: true, TargetChannelID: ptr(""), TargetThreadID: ptr("")}))
	if cfg3, _ := v.E.ConnectionConfig(bg, ConnA); cfg3.TargetChannelID != Tenant || cfg3.TargetThreadID != "" {
		t.Fatalf("%+v", cfg3)
	}
	// Defaults on a fresh connection, and invalid limits are refused.
	if cfgM, _ := v.E.ConnectionConfig(bg, ConnM); cfgM.RateLimit != core.DefaultRateLimit || cfgM.CircuitBreaker != core.DefaultCircuitBreaker {
		t.Fatalf("defaults: %+v", cfgM)
	}
	bad := core.ConnectionBinding{ConnectionID: ConnA, ConnectorType: "typeX", ProjectID: ProjA, ExternalTenantID: Tenant, Enabled: true, RateLimit: &contract.RateLimitConfig{RPM: 0, Burst: 1}}
	asErr(t, v.E.BindConnection(bg, alice, bad), core.KindInvalid, "bad_rate_limit")
	bad.RateLimit, bad.CircuitBreaker = nil, &contract.CircuitBreakerConfig{ConsecutiveFailures: 1}
	asErr(t, v.E.BindConnection(bg, alice, bad), core.KindInvalid, "bad_circuit_breaker")
	// Setting routing is a Loosen: a routine-only human cannot.
	asErr(t, v.E.BindConnection(bg, core.Caller{PrincipalID: Bob}, core.ConnectionBinding{ConnectionID: ConnA, ConnectorType: "typeX", ProjectID: ProjA, ExternalTenantID: Tenant, Enabled: true, TargetChannelID: ptr("EVIL")}), core.KindDenied, "no_authority")
	if cfg4, _ := v.E.ConnectionConfig(bg, ConnA); cfg4.TargetChannelID == "EVIL" {
		t.Fatal("denied bind changed the target")
	}
	_, err = v.E.ConnectionConfig(bg, "conn_nope")
	asErr(t, err, core.KindNotFound, "unknown_connection")
}

func mustDecode(t *testing.T, raw string) contract.OutboundIntent {
	t.Helper()
	o, err := contract.DecodeOutbound([]byte(raw))
	must(t, err)
	return o
}

func TestReportConnectionHealthPersistsAndAudits(t *testing.T) {
	v := New(t)
	must(t, v.E.ReportConnectionHealth(bg, ConnA, contract.ConnectionHealth{CircuitState: contract.CircuitOpen, ConsecutiveFailures: 5, LastError: "HTTP 503"}))
	cfg, _ := v.E.ConnectionConfig(bg, ConnA)
	if cfg.Health.CircuitState != contract.CircuitOpen || cfg.Health.ConsecutiveFailures != 5 || cfg.CircuitChangedAt != v.Clk.Now().UnixMilli() {
		t.Fatalf("%+v", cfg)
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='connection.circuit_changed' AND channel=?`, ConnA) != 1 || v.Count(`SELECT COUNT(*) FROM alerts WHERE kind='circuit_open'`) != 1 {
		t.Fatal("transition to open must be audited and alerted")
	}
	// Same state again: refreshes the counter only, no new transition record.
	v.Clk.Advance(time.Minute)
	must(t, v.E.ReportConnectionHealth(bg, ConnA, contract.ConnectionHealth{CircuitState: contract.CircuitOpen, ConsecutiveFailures: 6}))
	cfg2, _ := v.E.ConnectionConfig(bg, ConnA)
	if cfg2.Health.ConsecutiveFailures != 6 || cfg2.CircuitChangedAt != cfg.CircuitChangedAt || v.Count(`SELECT COUNT(*) FROM events WHERE kind='connection.circuit_changed'`) != 1 {
		t.Fatalf("%+v", cfg2)
	}
	must(t, v.E.ReportConnectionHealth(bg, ConnA, contract.ConnectionHealth{CircuitState: contract.CircuitHalfOpen}))
	must(t, v.E.ReportConnectionHealth(bg, ConnA, contract.ConnectionHealth{CircuitState: contract.CircuitClosed}))
	if c, _ := v.E.ConnectionConfig(bg, ConnA); c.Health.CircuitState != contract.CircuitClosed || v.Count(`SELECT COUNT(*) FROM events WHERE kind='connection.circuit_changed'`) != 3 {
		t.Fatalf("%+v", c)
	}
	asErr(t, v.E.ReportConnectionHealth(bg, ConnA, contract.ConnectionHealth{CircuitState: "ajar"}), core.KindInvalid, "bad_circuit_state")
	asErr(t, v.E.ReportConnectionHealth(bg, ConnA, contract.ConnectionHealth{CircuitState: contract.CircuitClosed, ConsecutiveFailures: -1}), core.KindInvalid, "bad_failure_count")
	asErr(t, v.E.ReportConnectionHealth(bg, "conn_nope", contract.ConnectionHealth{CircuitState: contract.CircuitClosed}), core.KindNotFound, "unknown_connection")
}

// ---- 3. UnbindIdentity -------------------------------------------------------

func TestUnbindIdentityClearsBindingConflict(t *testing.T) {
	v := New(t)
	alice := core.Caller{PrincipalID: Alice}
	// U_BOB is bound to Bob; binding it to Alice is a conflict that is never overwritten.
	asErr(t, v.E.BindIdentity(bg, alice, ConnA, "U_BOB", Alice), core.KindConflict, "binding_conflict")

	// Authority: routine-only human, service account and a stranger cannot unbind.
	asErr(t, v.E.UnbindIdentity(bg, core.Caller{PrincipalID: Bob}, ConnA, "U_BOB"), core.KindDenied, "no_authority")
	asErr(t, v.E.UnbindIdentity(bg, core.Caller{PrincipalID: Lead}, ConnA, "U_BOB"), core.KindDenied, "human_principal_required")
	asErr(t, v.E.UnbindIdentity(bg, core.Caller{PrincipalID: Carol}, ConnA, "U_BOB"), core.KindDenied, "no_authority")
	asErr(t, v.E.UnbindIdentity(bg, core.Caller{PrincipalID: "nobody"}, ConnA, "U_BOB"), core.KindDenied, "unknown_principal")
	if v.Count(`SELECT COUNT(*) FROM identity_bindings WHERE external_actor_id='U_BOB'`) != 1 {
		t.Fatal("denied unbind removed the binding")
	}
	// Authority must also span every project the bound principal holds: Eve may
	// loosen proj_a only, but U_ALICE's principal (Alice) also rules in proj_b.
	const eve = "usr_eve"
	must(t, v.St.PutPrincipal(bg, eve, contract.PrincipalHuman, "Eve"))
	must(t, v.St.PutGrant(bg, eve, ProjA, contract.TierPolicyLoosen))
	asErr(t, v.E.UnbindIdentity(bg, core.Caller{PrincipalID: eve}, ConnA, "U_ALICE"), core.KindDenied, "cross_project_authority")
	if v.Count(`SELECT COUNT(*) FROM identity_bindings WHERE external_actor_id='U_ALICE'`) != 1 {
		t.Fatal("cross-project unbind must not remove the binding")
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='identity.unbind.denied' AND outcome='denied'`) != 5 {
		t.Fatal("every denied unbind must be audited")
	}

	// Alice (human, policy_loosen everywhere Bob holds grants) clears it.
	must(t, v.E.UnbindIdentity(bg, alice, ConnA, "U_BOB"))
	if v.Count(`SELECT COUNT(*) FROM identity_bindings WHERE external_actor_id='U_BOB'`) != 0 {
		t.Fatal("binding not removed")
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='identity.unbound' AND outcome='ok' AND principal_id=? AND surface='operator_api' AND project_id=?`, Alice, ProjA) != 1 {
		t.Fatal("identity.unbound must be audited with the operator")
	}
	// The unbound account no longer carries Bob's authority...
	_, dec := v.Decision("M2-U1", contract.TierRoutine)
	_, err := v.E.IngestDecisionReply(bg, v.Structured(ConnA, dec, PrimaryKey(dec, 1), "opt_keep", "U_BOB"))
	asErr(t, err, core.KindDenied, "unlinked_identity")
	// ...and re-binding to a different principal now succeeds, with no conflict.
	must(t, v.E.BindIdentity(bg, alice, ConnA, "U_BOB", Alice))
	if v.Str(`SELECT principal_id FROM identity_bindings WHERE external_actor_id='U_BOB'`) != Alice {
		t.Fatal("re-bind did not take effect")
	}
	// Absent row: idempotent, no extra audit row.
	must(t, v.E.UnbindIdentity(bg, alice, ConnA, "U_NEVER_BOUND"))
	must(t, v.E.UnbindIdentity(bg, alice, ConnA, "U_BOB"))
	must(t, v.E.UnbindIdentity(bg, alice, ConnA, "U_BOB"))
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='identity.unbound'`) != 2 {
		t.Fatal("no-op unbinds must not be audited as unbinds")
	}
	// ...but an unauthorized caller is still refused even when nothing is bound.
	asErr(t, v.E.UnbindIdentity(bg, core.Caller{PrincipalID: Bob}, ConnA, "U_NEVER_BOUND"), core.KindDenied, "no_authority")
	asErr(t, v.E.UnbindIdentity(bg, alice, "conn_nope", "x"), core.KindNotFound, "unknown_connection")
	asErr(t, v.E.UnbindIdentity(bg, alice, ConnA, ""), core.KindInvalid, "missing_fields")
	// Revoking authority works even when the connection is disabled.
	must(t, v.E.BindConnection(bg, alice, core.ConnectionBinding{ConnectionID: ConnA, ConnectorType: "typeX", ProjectID: ProjA, ExternalTenantID: Tenant, Enabled: false}))
	must(t, v.E.UnbindIdentity(bg, alice, ConnA, "U_ALICE"))
	if v.Count(`SELECT COUNT(*) FROM identity_bindings WHERE external_actor_id='U_ALICE'`) != 0 {
		t.Fatal("unbind on a disabled connection must still revoke")
	}
}

// ---- 4. receipts ---------------------------------------------------------------

func TestReceiptsAreIdempotentAndDeliveredIsTerminal(t *testing.T) {
	v := New(t)
	_, dec := v.Decision("M2-R1", contract.TierRoutine)
	key := PrimaryKey(dec, 1)
	r := contract.DeliveryReceipt{SchemaVersion: 1, DeliveryKey: key, ConnectionID: ConnA, Status: contract.DeliveryUncertain, AttemptedAt: v.Ts()}
	must(t, v.E.RecordReceipt(bg, r))
	must(t, v.E.RecordReceipt(bg, r))
	must(t, v.E.RecordReceipt(bg, r))
	if v.Count(`SELECT COUNT(*) FROM delivery_receipts WHERE delivery_key=?`, key) != 1 || v.Count(`SELECT COUNT(*) FROM events WHERE kind='delivery.receipt'`) != 1 {
		t.Fatal("a re-posted receipt must be a no-op")
	}
	// A different attempt (new attemptedAt) is a new receipt.
	v.Clk.Advance(10 * time.Second)
	must(t, receipt(v, ConnA, key, contract.DeliveryUncertain, "", ""))
	if v.Count(`SELECT COUNT(*) FROM delivery_receipts WHERE delivery_key=?`, key) != 2 {
		t.Fatal("a distinct attempt must be recorded")
	}

	v.Clk.Advance(10 * time.Second)
	must(t, receipt(v, ConnA, key, contract.DeliveryDelivered, "m1", ""))
	if v.Count(`SELECT terminal FROM outbox WHERE delivery_key=?`, key) != 1 {
		t.Fatal("delivered must close the outbox row")
	}
	alerts := v.Count(`SELECT COUNT(*) FROM alerts`)
	// Late non-delivered receipts neither reopen nor downgrade.
	for i, st := range []contract.DeliveryStatus{contract.DeliveryUncertain, contract.DeliveryRetryableError, contract.DeliveryPermanentError} {
		v.Clk.Advance(time.Duration(i+1) * time.Minute)
		must(t, receipt(v, ConnA, key, st, "", "late"))
	}
	if v.Count(`SELECT terminal FROM outbox WHERE delivery_key=?`, key) != 1 {
		t.Fatal("a late receipt reopened a delivered key")
	}
	if v.Count(`SELECT COUNT(*) FROM alerts`) != alerts {
		t.Fatal("a late receipt after delivered must not raise alerts")
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='delivery.receipt_late'`) != 3 {
		t.Fatal("late receipts must be audited as late")
	}
	if p, _ := v.E.PendingDeliveries(bg, ConnA, 10); len(p) != 0 {
		t.Fatalf("late receipt resurrected a delivered key: %+v", p)
	}
	v.Clk.Advance(time.Hour)
	for _, i := range claim(t, v, ConnA, 10, time.Minute) {
		if i.DeliveryKey() == key {
			t.Fatal("a delivered key was claimed again")
		}
	}
	// The delivered receipt is still what echo filtering matches.
	res, err := v.E.IngestSignal(bg, v.Signal(ConnA, contract.WorkUpdated, "issue", "M2-R1", func(s *contract.NormalizedSignal) { s.ExternalMessageID = "m1" }))
	if err != nil || !res.Echo {
		t.Fatal(res, err)
	}
}

// ---- 5. claim / backoff / sweep ----------------------------------------------

func TestClaimOutboundBackoffAttemptsAndRetryFlag(t *testing.T) {
	v := New(t)
	_, dec := v.Decision("M2-C1", contract.TierRoutine)
	key := PrimaryKey(dec, 1)

	got := claim(t, v, ConnA, 10, time.Minute)
	m := byKey(got)
	d, ok := m[key]
	if !ok || d.IntentType() != contract.IntentDecisionDelivery || d.DecisionDelivery.IsRetry || d.DecisionDelivery.DeliveryRole != contract.RolePrimary {
		t.Fatalf("first claim: %+v", got)
	}
	if v.Count(`SELECT attempt_count FROM outbox WHERE delivery_key=?`, key) != 1 || v.Str(`SELECT claim_owner FROM outbox WHERE delivery_key=?`, key) != "worker-1" {
		t.Fatal("claim not recorded")
	}
	// Under a live claim nothing is handed out twice.
	if again := claim(t, v, ConnA, 10, time.Minute); len(byKey(again)) != 0 && byKey(again)[key].DeliveryKey() != "" {
		t.Fatalf("live claim re-issued: %+v", again)
	}
	// A retryable error releases the claim but the backoff (5s after attempt 1) holds it back.
	must(t, receipt(v, ConnA, key, contract.DeliveryRetryableError, "", "HTTP 429"))
	if _, ok := byKey(claim(t, v, ConnA, 10, time.Minute))[key]; ok {
		t.Fatal("claimed inside the backoff window")
	}
	v.Clk.Advance(4 * time.Second)
	if _, ok := byKey(claim(t, v, ConnA, 10, time.Minute))[key]; ok {
		t.Fatal("claimed 1s before the backoff elapsed")
	}
	v.Clk.Advance(2 * time.Second)
	d2, ok := byKey(claim(t, v, ConnA, 10, time.Minute))[key]
	if !ok || !d2.DecisionDelivery.IsRetry || d2.IsRetry() != true {
		t.Fatal("retry after backoff must be flagged isRetry")
	}
	if v.Count(`SELECT attempt_count FROM outbox WHERE delivery_key=?`, key) != 2 {
		t.Fatal("attempt_count must be 2")
	}
	// Backoff grows with attempts: attempt 2 failing waits 10s.
	v.Clk.Advance(time.Second)
	must(t, receipt(v, ConnA, key, contract.DeliveryRetryableError, "", "HTTP 429"))
	v.Clk.Advance(9 * time.Second)
	if _, ok := byKey(claim(t, v, ConnA, 10, time.Minute))[key]; ok {
		t.Fatal("second backoff must be longer than the first")
	}
	v.Clk.Advance(2 * time.Second)
	if _, ok := byKey(claim(t, v, ConnA, 10, time.Minute))[key]; !ok {
		t.Fatal("not claimable after the second backoff")
	}
	// delivered closes it for good.
	must(t, receipt(v, ConnA, key, contract.DeliveryDelivered, "m1", ""))
	v.Clk.Advance(time.Hour)
	if _, ok := byKey(claim(t, v, ConnA, 10, time.Minute))[key]; ok {
		t.Fatal("delivered key claimed")
	}
	// A permanent error also stops attempts.
	_, dec2 := v.Decision("M2-C2", contract.TierRoutine)
	k2 := PrimaryKey(dec2, 1)
	if _, ok := byKey(claim(t, v, ConnA, 10, time.Minute))[k2]; !ok {
		t.Fatal("second decision not claimable")
	}
	must(t, receipt(v, ConnA, k2, contract.DeliveryPermanentError, "", "channel_not_found"))
	v.Clk.Advance(time.Hour)
	if _, ok := byKey(claim(t, v, ConnA, 10, time.Minute))[k2]; ok {
		t.Fatal("permanent_error key claimed again")
	}
}

func TestClaimOutboundRespectsEnabledLimitAndObsolescence(t *testing.T) {
	v := New(t)
	alice := core.Caller{PrincipalID: Alice}
	_, dec := v.Decision("M2-C3", contract.TierRoutine)
	_, dec4 := v.Decision("M2-C4", contract.TierRoutine)
	// The mirror connection has its own queue, and limit caps one claim.
	first := claim(t, v, ConnM, 1, time.Minute)
	if len(first) != 1 {
		t.Fatalf("limit ignored: %d", len(first))
	}
	rest := claim(t, v, ConnM, 10, time.Minute)
	if len(rest) != 1 || first[0].DeliveryKey() == rest[0].DeliveryKey() {
		t.Fatalf("second claim must return only the remaining delivery: %+v", rest)
	}
	if k := map[string]bool{first[0].DeliveryKey(): true, rest[0].DeliveryKey(): true}; !k[mirrorKey(dec, 1, ConnM)] || !k[mirrorKey(dec4, 1, ConnM)] {
		t.Fatal("mirror deliveries not served on their own connection")
	}
	// A connection never sees another connection's work.
	for _, i := range claim(t, v, ConnB, 10, time.Minute) {
		t.Fatalf("conn_b has no work, got %+v", i)
	}

	// Disabled: nothing is returned, nothing is recorded, nothing is claimed.
	must(t, v.E.BindConnection(bg, alice, core.ConnectionBinding{ConnectionID: ConnA, ConnectorType: "typeX", ProjectID: ProjA, ExternalTenantID: Tenant, Enabled: false, PrimaryDecisionChannel: true}))
	events := v.Count(`SELECT COUNT(*) FROM events`)
	for i := 0; i < 3; i++ {
		if out := claim(t, v, ConnA, 10, time.Minute); len(out) != 0 {
			t.Fatalf("disabled connection claimed: %+v", out)
		}
	}
	if v.Count(`SELECT COUNT(*) FROM events`) != events || v.Count(`SELECT COUNT(*) FROM outbox WHERE connection_id=? AND claimed_at IS NOT NULL`, ConnA) != 0 {
		t.Fatal("claim on a disabled connection must not write denial events or claims")
	}
	must(t, v.E.BindConnection(bg, alice, core.ConnectionBinding{ConnectionID: ConnA, ConnectorType: "typeX", ProjectID: ProjA, ExternalTenantID: Tenant, Enabled: true, PrimaryDecisionChannel: true}))

	// Closed decisions are not worth prompting; the row is closed out.
	_, err := v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: dec, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
	must(t, err)
	if _, ok := byKey(claim(t, v, ConnA, 10, time.Minute))[PrimaryKey(dec, 1)]; ok {
		t.Fatal("closed decision's prompt was claimed")
	}
	if v.Count(`SELECT terminal FROM outbox WHERE delivery_key=?`, PrimaryKey(dec, 1)) != 1 {
		t.Fatal("obsolete delivery not closed out")
	}
	// A superseded revision is dropped, the new revision is served.
	_, dec3 := v.Decision("M2-C5", contract.TierRoutine)
	ref, err := v.E.AmendDecision(bg, core.Caller{PrincipalID: Lead}, core.AmendRequest{DecisionID: dec3, ExpectedDecisionRevision: 1, Summary: "again?", Evidence: []string{"e"},
		Choices: Choices(), DefaultChoiceID: "opt_keep", CostOfWaiting: "blocks"})
	must(t, err)
	got := byKey(claim(t, v, ConnA, 10, time.Minute))
	if _, stale := got[PrimaryKey(dec3, 1)]; stale {
		t.Fatal("revision 1 prompt claimed after amendment")
	}
	if _, ok := got[PrimaryKey(dec3, ref.Revision)]; !ok {
		t.Fatal("revision 2 prompt not claimed")
	}
	// Argument validation.
	_, err = v.E.ClaimOutbound(bg, ConnA, "", 1, time.Minute)
	asErr(t, err, core.KindInvalid, "bad_claim")
	_, err = v.E.ClaimOutbound(bg, ConnA, "w", 0, time.Minute)
	asErr(t, err, core.KindInvalid, "bad_claim")
	_, err = v.E.ClaimOutbound(bg, ConnA, "w", 1, 0)
	asErr(t, err, core.KindInvalid, "bad_claim")
	_, err = v.E.ClaimOutbound(bg, "conn_nope", "w", 1, time.Minute)
	asErr(t, err, core.KindNotFound, "unknown_connection")
}

func TestSweepOutboundRecordsUncertainOnExpiredClaim(t *testing.T) {
	v := New(t)
	_, dec := v.Decision("M2-S1", contract.TierRoutine)
	key := PrimaryKey(dec, 1)
	if _, ok := byKey(claim(t, v, ConnA, 10, time.Minute))[key]; !ok {
		t.Fatal("not claimed")
	}
	// Before the lease runs out nothing is swept.
	v.Clk.Advance(59 * time.Second)
	res, err := v.E.SweepOutbound(bg)
	must(t, err)
	if res.ExpiredClaims != 0 || v.Count(`SELECT COUNT(*) FROM delivery_receipts WHERE delivery_key=?`, key) != 0 {
		t.Fatalf("live claim swept: %+v", res)
	}
	// The worker crashed: lease expired, no receipt.
	v.Clk.Advance(2 * time.Second)
	res, err = v.E.SweepOutbound(bg)
	must(t, err)
	if res.ExpiredClaims != 2 { // the prompt and the task's status card were both in flight
		t.Fatalf("%+v", res)
	}
	if v.Str(`SELECT status FROM delivery_receipts WHERE delivery_key=?`, key) != "delivery_uncertain" || v.Count(`SELECT COUNT(*) FROM alerts WHERE kind='delivery_uncertain' AND subject_id=?`, key) != 1 ||
		v.Count(`SELECT COUNT(*) FROM events WHERE kind='delivery.claim_expired'`) != 2 || v.Count(`SELECT claimed_at IS NULL FROM outbox WHERE delivery_key=?`, key) != 1 {
		t.Fatal("expired claim not surfaced as delivery_uncertain")
	}
	// Idempotent.
	if res, _ = v.E.SweepOutbound(bg); res.ExpiredClaims != 0 || v.Count(`SELECT COUNT(*) FROM delivery_receipts WHERE delivery_key=?`, key) != 1 {
		t.Fatalf("sweep is not idempotent: %+v", res)
	}
	// Eligible for retry once the backoff passed, flagged isRetry.
	if _, ok := byKey(claim(t, v, ConnA, 10, time.Minute))[key]; ok {
		t.Fatal("retried inside the backoff")
	}
	v.Clk.Advance(6 * time.Second)
	d, ok := byKey(claim(t, v, ConnA, 10, time.Minute))[key]
	if !ok || !d.DecisionDelivery.IsRetry {
		t.Fatal("swept delivery must be retried with isRetry")
	}
	// A late real receipt from the "crashed" worker still lands and is terminal.
	must(t, receipt(v, ConnA, key, contract.DeliveryDelivered, "m_late", ""))
	if v.Count(`SELECT terminal FROM outbox WHERE delivery_key=?`, key) != 1 {
		t.Fatal("late delivered receipt did not close the row")
	}

	// ClaimOutbound surfaces an expired claim on its own, without a Sweep call.
	_, dec2 := v.Decision("M2-S2", contract.TierRoutine)
	k2 := PrimaryKey(dec2, 1)
	claim(t, v, ConnA, 10, time.Minute)
	v.Clk.Advance(2 * time.Minute)
	claim(t, v, ConnA, 10, time.Minute)
	if v.Str(`SELECT status FROM delivery_receipts WHERE delivery_key=?`, k2) != "delivery_uncertain" {
		t.Fatal("claim did not sweep the expired lease first")
	}
	// A claim the worker finished with a receipt is never swept.
	_, dec3 := v.Decision("M2-S3", contract.TierRoutine)
	k3 := PrimaryKey(dec3, 1)
	v.Clk.Advance(time.Hour)
	claim(t, v, ConnA, 10, time.Minute)
	must(t, receipt(v, ConnA, k3, contract.DeliveryDelivered, "m3", ""))
	v.Clk.Advance(time.Hour)
	if _, err := v.E.SweepOutbound(bg); err != nil {
		t.Fatal(err)
	}
	if v.Count(`SELECT COUNT(*) FROM delivery_receipts WHERE delivery_key=? AND status='delivery_uncertain'`, k3) != 0 {
		t.Fatal("a completed attempt was swept as uncertain")
	}
}

// ---- 6. fallback ---------------------------------------------------------------

func TestFallbackOnPermanentErrorIsActionableAndMirrorIsNot(t *testing.T) {
	v := New(t)
	bindMirrorIdentities(t, v)
	_, dec := v.Decision("M2-F1", contract.TierRoutine)
	pk, mk, fk := PrimaryKey(dec, 1), mirrorKey(dec, 1, ConnM), fallbackKey(dec, 1, ConnM)

	// Healthy primary: nothing to fall back to.
	if res, _ := v.E.SweepOutbound(bg); res.FallbacksEnqueued != 0 {
		t.Fatalf("%+v", res)
	}
	// A permanent error on the primary triggers the fallback on the mirror connection.
	must(t, receipt(v, ConnA, pk, contract.DeliveryPermanentError, "", "channel_not_found"))
	res, err := v.E.SweepOutbound(bg)
	must(t, err)
	if res.FallbacksEnqueued != 1 {
		t.Fatalf("%+v", res)
	}
	fb := *mustDecode(t, v.Str(`SELECT payload FROM outbox WHERE delivery_key=?`, fk)).DecisionDelivery
	if fb.DeliveryRole != contract.RoleFallback || fb.ConnectionID != ConnM || fb.DecisionRevision != 1 || fb.IsRetry || fb.Target == nil || fb.Target.ChannelID != "tenant_2" || len(fb.Choices) != 2 {
		t.Fatalf("%+v", fb)
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='decision.fallback_enqueued'`) != 1 {
		t.Fatal("fallback must be audited")
	}
	// At most once per revision per secondary connection.
	if res, _ = v.E.SweepOutbound(bg); res.FallbacksEnqueued != 0 || v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_role='fallback'`) != 1 {
		t.Fatalf("fallback duplicated: %+v", res)
	}
	// The worker for the secondary connection receives both the read-only mirror and the fallback.
	got := byKey(claim(t, v, ConnM, 10, time.Minute))
	if got[mk].DecisionDelivery == nil || got[mk].DecisionDelivery.DeliveryRole != contract.RoleMirror || got[fk].DecisionDelivery == nil || got[fk].DecisionDelivery.DeliveryRole != contract.RoleFallback {
		t.Fatalf("%+v", got)
	}

	// The mirror prompt stays read-only, even from a fully authorized human.
	_, err = v.E.IngestDecisionReply(bg, v.Structured(ConnM, dec, mk, "opt_keep", "M_ALICE"))
	asErr(t, err, core.KindDenied, "delivery_not_actionable")
	_, err = v.E.IngestDecisionReply(bg, v.FreeText(ConnM, dec, mk, "1", "M_ALICE"))
	asErr(t, err, core.KindDenied, "delivery_not_actionable")
	// No key at all on a non-primary connection: still not actionable.
	_, err = v.E.IngestDecisionReply(bg, v.Structured(ConnM, dec, "", "opt_keep", "M_ALICE"))
	asErr(t, err, core.KindInvalid, "missing_delivery_key")
	_, err = v.E.IngestDecisionReply(bg, v.FreeText(ConnM, dec, "", "1", "M_ALICE"))
	asErr(t, err, core.KindDenied, "delivery_not_actionable")
	// A fallback key is bound to its own connection and revision.
	_, err = v.E.IngestDecisionReply(bg, v.Structured(ConnA, dec, fk, "opt_keep", "U_ALICE"))
	asErr(t, err, core.KindConflict, "unknown_delivery_key")
	if v.Str(`SELECT status FROM decisions WHERE decision_id=?`, dec) != "open" {
		t.Fatal("a non-actionable reply closed the decision")
	}
	// The fallback prompt closes it, by the verified, bound human.
	r, err := v.E.IngestDecisionReply(bg, v.Structured(ConnM, dec, fk, "opt_keep", "M_ALICE"))
	if err != nil || r.Outcome != "closed" || r.ChoiceID != "opt_keep" || r.Channel != ConnM || r.ClosedBy != Alice {
		t.Fatal(r, err)
	}
	// Free text on a fallback prompt follows the same bare-match rule.
	_, dec2 := v.Decision("M2-F1b", contract.TierRoutine)
	must(t, receipt(v, ConnA, PrimaryKey(dec2, 1), contract.DeliveryPermanentError, "", "gone"))
	_, err = v.E.SweepOutbound(bg)
	must(t, err)
	if r2, err := v.E.IngestDecisionReply(bg, v.FreeText(ConnM, dec2, fallbackKey(dec2, 1, ConnM), "2", "M_BOB")); err != nil || r2.Outcome != "closed" || r2.ChoiceID != "opt_drop" {
		t.Fatal(r2, err)
	}
}

func TestFallbackThresholdBeforeExpiry(t *testing.T) {
	for _, st := range []contract.DeliveryStatus{contract.DeliveryUncertain, contract.DeliveryRetryableError} {
		t.Run(string(st), func(t *testing.T) {
			v := New(t) // decisions live 24h; fallback threshold defaults to 1h before expiry
			_, dec := v.Decision("M2-F2", contract.TierRoutine)
			_, never := v.Decision("M2-F2-never-attempted", contract.TierRoutine)
			_, ok := v.Decision("M2-F2-delivered", contract.TierRoutine)
			must(t, receipt(v, ConnA, PrimaryKey(dec, 1), st, "", "HTTP 504"))
			must(t, receipt(v, ConnA, PrimaryKey(ok, 1), contract.DeliveryDelivered, "m_ok", ""))
			v.Clk.Advance(22*time.Hour + 59*time.Minute)
			if res, _ := v.E.SweepOutbound(bg); res.FallbacksEnqueued != 0 {
				t.Fatalf("fallback too early: %+v", res)
			}
			v.Clk.Advance(2 * time.Minute) // 23h01m: inside the last hour
			res, err := v.E.SweepOutbound(bg)
			must(t, err)
			if res.FallbacksEnqueued != 1 || v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key=?`, fallbackKey(dec, 1, ConnM)) != 1 {
				t.Fatalf("%+v", res)
			}
			// Never attempted (no failure on record) and delivered prompts do not fall back.
			if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key IN (?,?)`, fallbackKey(never, 1, ConnM), fallbackKey(ok, 1, ConnM)) != 0 {
				t.Fatal("fallback emitted for a healthy or untried primary")
			}
			// Delivered after the fact: no further fallbacks are created for it.
			must(t, receipt(v, ConnA, PrimaryKey(dec, 1), contract.DeliveryDelivered, "m_dec", ""))
		})
	}
	t.Run("custom threshold", func(t *testing.T) {
		v := New(t)
		e2 := core.New(v.St, core.Options{Now: v.Clk.Now, FallbackBefore: 6 * time.Hour})
		_, dec := v.Decision("M2-F3", contract.TierRoutine)
		must(t, receipt(v, ConnA, PrimaryKey(dec, 1), contract.DeliveryUncertain, "", "x"))
		v.Clk.Advance(17*time.Hour + 59*time.Minute)
		if res, _ := e2.SweepOutbound(bg); res.FallbacksEnqueued != 0 {
			t.Fatal("custom threshold ignored")
		}
		v.Clk.Advance(2 * time.Minute)
		if res, _ := e2.SweepOutbound(bg); res.FallbacksEnqueued != 1 {
			t.Fatal("custom threshold ignored")
		}
	})
}

func TestFallbackWithoutSecondaryRaisesAlertAndRespectsDisabled(t *testing.T) {
	v := New(t)
	// proj_b has no secondary connection at all.
	r, err := v.E.IngestSignal(bg, v.Signal(ConnB, contract.WorkRequested, "issue", "M2-F4"))
	must(t, err)
	must(t, receipt(v, ConnB, PrimaryKey(r.DecisionID, 1), contract.DeliveryPermanentError, "", "revoked"))
	res, err := v.E.SweepOutbound(bg)
	must(t, err)
	if res.FallbacksEnqueued != 0 || v.Count(`SELECT COUNT(*) FROM alerts WHERE kind='no_fallback_channel' AND subject_id=?`, PrimaryKey(r.DecisionID, 1)) != 1 {
		t.Fatalf("%+v", res)
	}
	// proj_a's only secondary is disabled: no fallback either.
	must(t, v.E.BindConnection(bg, core.Caller{PrincipalID: Alice}, core.ConnectionBinding{ConnectionID: ConnM, ConnectorType: "typeY", ProjectID: ProjA, ExternalTenantID: "tenant_2", Enabled: false, MirrorDecisionStatus: true}))
	_, dec := v.Decision("M2-F5", contract.TierRoutine)
	must(t, receipt(v, ConnA, PrimaryKey(dec, 1), contract.DeliveryPermanentError, "", "revoked"))
	if res, _ = v.E.SweepOutbound(bg); res.FallbacksEnqueued != 0 || v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_role='fallback'`) != 0 {
		t.Fatalf("fallback on a disabled connection: %+v", res)
	}
	// Re-enabling the secondary lets the next sweep deliver it.
	must(t, v.E.BindConnection(bg, core.Caller{PrincipalID: Alice}, core.ConnectionBinding{ConnectionID: ConnM, ConnectorType: "typeY", ProjectID: ProjA, ExternalTenantID: "tenant_2", Enabled: true, MirrorDecisionStatus: true}))
	if res, _ = v.E.SweepOutbound(bg); res.FallbacksEnqueued != 1 {
		t.Fatalf("%+v", res)
	}
}

// A mirror prompt stays read-only even after its connection is later promoted to
// the primary channel: the key's role was fixed when it was issued.
func TestMirrorKeyStaysReadOnlyAfterConnectionPromotedToPrimary(t *testing.T) {
	v := New(t)
	bindMirrorIdentities(t, v)
	alice := core.Caller{PrincipalID: Alice}
	_, dec := v.Decision("M2-F10", contract.TierRoutine)
	mk := mirrorKey(dec, 1, ConnM)
	// Demote conn_a, promote conn_m.
	must(t, v.E.BindConnection(bg, alice, core.ConnectionBinding{ConnectionID: ConnA, ConnectorType: "typeX", ProjectID: ProjA, ExternalTenantID: Tenant, Enabled: true}))
	must(t, v.E.BindConnection(bg, alice, core.ConnectionBinding{ConnectionID: ConnM, ConnectorType: "typeY", ProjectID: ProjA, ExternalTenantID: "tenant_2", Enabled: true, PrimaryDecisionChannel: true}))
	_, err := v.E.IngestDecisionReply(bg, v.Structured(ConnM, dec, mk, "opt_keep", "M_ALICE"))
	asErr(t, err, core.KindDenied, "delivery_not_actionable")
	if v.Str(`SELECT status FROM decisions WHERE decision_id=?`, dec) != "open" {
		t.Fatal("a mirror-role key closed the decision")
	}
	// The old primary's key is no longer actionable on the demoted connection either.
	_, err = v.E.IngestDecisionReply(bg, v.Structured(ConnA, dec, PrimaryKey(dec, 1), "opt_keep", "U_ALICE"))
	asErr(t, err, core.KindDenied, "delivery_not_actionable")
}

func TestFallbackStaleRevisionAndHumanOnlyTier(t *testing.T) {
	v := New(t)
	bindMirrorIdentities(t, v)
	_, dec := v.Decision("M2-F6", contract.TierRoutine)
	must(t, receipt(v, ConnA, PrimaryKey(dec, 1), contract.DeliveryPermanentError, "", "gone"))
	_, err := v.E.SweepOutbound(bg)
	must(t, err)
	ref, err := v.E.AmendDecision(bg, core.Caller{PrincipalID: Lead}, core.AmendRequest{DecisionID: dec, ExpectedDecisionRevision: 1, Summary: "again?", Evidence: []string{"e"}, Choices: Choices(), DefaultChoiceID: "opt_keep", CostOfWaiting: "blocks"})
	must(t, err)
	// The revision-1 fallback is stale after the amendment; a fresh fallback is only issued if revision 2's primary also fails.
	_, err = v.E.IngestDecisionReply(bg, v.Structured(ConnM, dec, fallbackKey(dec, 1, ConnM), "opt_keep", "M_ALICE"))
	asErr(t, err, core.KindConflict, "stale_delivery_key")
	if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key=?`, fallbackKey(dec, ref.Revision, ConnM)) != 0 {
		t.Fatal("fallback issued for a healthy revision")
	}
	// A stale-revision fallback prompt is obsolete for claiming too.
	if _, ok := byKey(claim(t, v, ConnM, 10, time.Minute))[fallbackKey(dec, 1, ConnM)]; ok {
		t.Fatal("stale fallback claimed")
	}

	// Human-only tiers never close from chat, fallback or not.
	_, irr := v.Decision("M2-F7", contract.TierIrreversible)
	must(t, receipt(v, ConnA, PrimaryKey(irr, 1), contract.DeliveryPermanentError, "", "gone"))
	_, err = v.E.SweepOutbound(bg)
	must(t, err)
	_, err = v.E.IngestDecisionReply(bg, v.Structured(ConnM, irr, fallbackKey(irr, 1, ConnM), "opt_keep", "M_ALICE"))
	asErr(t, err, core.KindDenied, "surface_not_permitted")
	// ...but the Operator API still can.
	if r, err := v.E.ResolveDecision(bg, core.Caller{PrincipalID: Alice}, core.ResolveRequest{DecisionID: irr, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"}); err != nil || r.Outcome != "closed" {
		t.Fatal(r, err)
	}
}

func TestSingleClosureAcrossPrimaryAndFallback(t *testing.T) {
	// Sequential, both orders: the first valid close wins, the other is told exactly why.
	for _, firstFallback := range []bool{false, true} {
		t.Run(fmt.Sprintf("fallbackFirst=%v", firstFallback), func(t *testing.T) {
			v := New(t)
			bindMirrorIdentities(t, v)
			_, dec := v.Decision("M2-F8", contract.TierRoutine)
			must(t, receipt(v, ConnA, PrimaryKey(dec, 1), contract.DeliveryUncertain, "", "x"))
			v.Clk.Advance(23*time.Hour + time.Minute)
			if res, _ := v.E.SweepOutbound(bg); res.FallbacksEnqueued != 1 {
				t.Fatal("no fallback")
			}
			prim := v.Structured(ConnA, dec, PrimaryKey(dec, 1), "opt_keep", "U_ALICE")
			fall := v.Structured(ConnM, dec, fallbackKey(dec, 1, ConnM), "opt_drop", "M_BOB")
			first, second := prim, fall
			winner, loserChoice := "opt_keep", "opt_drop"
			if firstFallback {
				first, second = fall, prim
				winner, loserChoice = "opt_drop", "opt_keep"
			}
			if r, err := v.E.IngestDecisionReply(bg, first); err != nil || r.Outcome != "closed" || r.ChoiceID != winner {
				t.Fatal(r, err)
			}
			r, err := v.E.IngestDecisionReply(bg, second)
			asErr(t, err, core.KindConflict, "decision_closed")
			if r.Reply == "" || v.Str(`SELECT closed_choice_id FROM decisions WHERE decision_id=?`, dec) != winner || loserChoice == winner {
				t.Fatal("loser reply or winner wrong", r)
			}
			if v.Count(`SELECT COUNT(*) FROM events WHERE kind='decision.closed' AND task_id IS NOT NULL AND detail LIKE ?`, "%"+dec+"%") != 1 {
				t.Fatal("decision must close exactly once")
			}
		})
	}
	// Concurrent race between both prompts.
	v := New(t)
	bindMirrorIdentities(t, v)
	_, dec := v.Decision("M2-F9", contract.TierRoutine)
	must(t, receipt(v, ConnA, PrimaryKey(dec, 1), contract.DeliveryPermanentError, "", "gone"))
	if _, err := v.E.SweepOutbound(bg); err != nil {
		t.Fatal(err)
	}
	const n = 16
	errs := make([]error, n)
	outs := make([]core.ResolveResult, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			if i%2 == 0 {
				outs[i], errs[i] = v.E.IngestDecisionReply(bg, v.Structured(ConnA, dec, PrimaryKey(dec, 1), "opt_keep", "U_ALICE"))
			} else {
				outs[i], errs[i] = v.E.IngestDecisionReply(bg, v.Structured(ConnM, dec, fallbackKey(dec, 1, ConnM), "opt_drop", "M_ALICE"))
			}
		}(i)
	}
	close(start)
	wg.Wait()
	closed := 0
	for i := range outs {
		if errs[i] == nil && outs[i].Outcome == "closed" {
			closed++
		} else {
			asErr(t, errs[i], core.KindConflict, "decision_closed")
		}
	}
	if closed != 1 || v.Count(`SELECT COUNT(*) FROM events WHERE kind='decision.closed'`) != 1 {
		t.Fatalf("closed %d times", closed)
	}
}

// ---- 7. writebacks ---------------------------------------------------------------

func TestStatusCardWritebacksOnTaskAndDecisionTransitions(t *testing.T) {
	v := New(t)
	task, dec := v.Decision("M2-W1", contract.TierRoutine)
	rows := func() []string {
		var keys []string
		rs, err := v.St.DB().Query(`SELECT delivery_key FROM outbox WHERE task_id=? AND intent_type='ExternalWriteback' ORDER BY rowid`, task)
		must(t, err)
		defer rs.Close()
		for rs.Next() {
			var k string
			must(t, rs.Scan(&k))
			keys = append(keys, k)
		}
		return keys
	}
	// Task creation (autostart) -> status_1; decision opened -> status_2.
	if k := rows(); len(k) != 2 || k[0] != "wb_"+task+"_status_1" || k[1] != "wb_"+task+"_status_2" {
		t.Fatalf("%v", k)
	}
	c1 := mustDecode(t, v.Str(`SELECT payload FROM outbox WHERE delivery_key=?`, "wb_"+task+"_status_1")).ExternalWriteback
	c2 := mustDecode(t, v.Str(`SELECT payload FROM outbox WHERE delivery_key=?`, "wb_"+task+"_status_2")).ExternalWriteback
	if c1.Action != contract.ActionUpsertStatusCard || c1.ConnectionID != ConnA || c1.ExternalRef.Kind != "issue" || c1.ExternalRef.ID != "M2-W1" || c1.Payload.CanonicalState != "active" || c1.Payload.Headline == "" {
		t.Fatalf("%+v", c1)
	}
	if c2.Payload.CanonicalState != "needs_decision" || c2.Payload.BodyMarkdown == "" || c2.Payload.Artifacts == nil {
		t.Fatalf("%+v", c2)
	}
	// Decision closed -> status_3 back to active.
	_, err := v.E.ResolveDecision(bg, core.Caller{PrincipalID: Alice}, core.ResolveRequest{DecisionID: dec, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
	must(t, err)
	if k := rows(); len(k) != 3 || k[2] != "wb_"+task+"_status_3" {
		t.Fatalf("%v", k)
	}
	c3 := mustDecode(t, v.Str(`SELECT payload FROM outbox WHERE delivery_key=?`, "wb_"+task+"_status_3")).ExternalWriteback
	if c3.Payload.CanonicalState != "active" {
		t.Fatalf("%+v", c3)
	}
	if v.Count(`SELECT writeback_seq FROM tasks WHERE task_id=?`, task) != 3 {
		t.Fatal("writeback_seq must track the last key")
	}
	// A failed start gate: task is born parked, one card (decision open) says so.
	r, err := v.E.IngestSignal(bg, v.Signal(ConnB, contract.WorkRequested, "issue", "M2-W2"))
	must(t, err)
	gate := mustDecode(t, v.Str(`SELECT payload FROM outbox WHERE task_id=? AND intent_type='ExternalWriteback' ORDER BY rowid DESC LIMIT 1`, r.TaskID)).ExternalWriteback
	if gate.ConnectionID != ConnB || gate.Payload.CanonicalState != "needs_decision" {
		t.Fatalf("%+v", gate)
	}
	// A closure arriving via a connector reply enqueues in the same transaction.
	task3, dec3 := v.Decision("M2-W3", contract.TierRoutine)
	before := v.Count(`SELECT COUNT(*) FROM outbox WHERE task_id=?`, task3)
	if rep, err := v.E.IngestDecisionReply(bg, v.Structured(ConnA, dec3, PrimaryKey(dec3, 1), "opt_keep", "U_ALICE")); err != nil || rep.Outcome != "closed" {
		t.Fatal(rep, err)
	}
	if v.Count(`SELECT COUNT(*) FROM outbox WHERE task_id=?`, task3) != before+1 || v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key=?`, "wb_"+task3+"_status_3") != 1 {
		t.Fatal("connector closure must enqueue the status card")
	}
	// A rejected closing reply enqueues nothing (same transaction rolls back or never starts).
	task4, dec4 := v.Decision("M2-W5", contract.TierRoutine)
	before = v.Count(`SELECT COUNT(*) FROM outbox WHERE task_id=?`, task4)
	_, err = v.E.IngestDecisionReply(bg, v.Structured(ConnA, dec4, PrimaryKey(dec4, 1), "no_such_choice", "U_ALICE"))
	asErr(t, err, core.KindInvalid, "unknown_choice")
	if v.Count(`SELECT COUNT(*) FROM outbox WHERE task_id=?`, task4) != before {
		t.Fatal("a rejected reply produced writebacks")
	}
}

func TestStatusCardLatestWinsOnClaim(t *testing.T) {
	v := New(t)
	task, dec := v.Decision("M2-W4", contract.TierRoutine)
	got := claim(t, v, ConnA, 10, time.Minute)
	cards := 0
	var latest string
	for _, i := range got {
		if i.IntentType() == contract.IntentExternalWriteback && i.ExternalWriteback.Action == contract.ActionUpsertStatusCard {
			cards++
			latest = i.DeliveryKey()
		}
	}
	if cards != 1 || latest != "wb_"+task+"_status_2" {
		t.Fatalf("latest wins: got %d cards, latest %q", cards, latest)
	}
	if v.Count(`SELECT terminal FROM outbox WHERE delivery_key=?`, "wb_"+task+"_status_1") != 1 {
		t.Fatal("superseded card not closed out")
	}
	// Close while the worker holds status_2 un-acked: status_3 supersedes it once its claim is released.
	_, err := v.E.ResolveDecision(bg, core.Caller{PrincipalID: Alice}, core.ResolveRequest{DecisionID: dec, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
	must(t, err)
	must(t, receipt(v, ConnA, "wb_"+task+"_status_2", contract.DeliveryDelivered, "card_msg", ""))
	got2 := claim(t, v, ConnA, 10, time.Minute)
	if len(got2) != 1 || got2[0].DeliveryKey() != "wb_"+task+"_status_3" || got2[0].IsRetry() {
		t.Fatalf("%+v", got2)
	}
	// A card receipt's message id is echo-filtered like any receipt.
	res, err := v.E.IngestSignal(bg, v.Signal(ConnA, contract.WorkUpdated, "issue", "M2-W4", func(s *contract.NormalizedSignal) { s.ExternalMessageID = "card_msg" }))
	if err != nil || !res.Echo {
		t.Fatal(res, err)
	}
}

func TestMirrorClosedUpdateMessageWriteback(t *testing.T) {
	v := New(t)
	// Delivered mirror prompt with a message id.
	_, dec := v.Decision("M2-M1", contract.TierRoutine)
	must(t, receipt(v, ConnM, mirrorKey(dec, 1, ConnM), contract.DeliveryDelivered, "mirror_msg_1", ""))
	// Never delivered mirror.
	_, never := v.Decision("M2-M2", contract.TierRoutine)
	// Delivered but the connector gave no message id: nothing to update.
	_, noID := v.Decision("M2-M3", contract.TierRoutine)
	must(t, receipt(v, ConnM, mirrorKey(noID, 1, ConnM), contract.DeliveryDelivered, "", ""))
	// A failed (not delivered) mirror.
	_, failed := v.Decision("M2-M4", contract.TierRoutine)
	must(t, receipt(v, ConnM, mirrorKey(failed, 1, ConnM), contract.DeliveryRetryableError, "ghost", "x"))

	if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key LIKE 'wb_closed_%'`) != 0 {
		t.Fatal("writeback enqueued before closure")
	}
	alice := core.Caller{PrincipalID: Alice}
	for _, d := range []string{dec, never, noID, failed} {
		_, err := v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: d, ExpectedDecisionRevision: 1, ChoiceID: "opt_drop"})
		must(t, err)
	}
	if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key LIKE 'wb_closed_%'`) != 1 {
		t.Fatal("exactly the delivered mirror with a message id gets a Closed update")
	}
	wb := mustDecode(t, v.Str(`SELECT payload FROM outbox WHERE delivery_key=?`, "wb_closed_"+mirrorKey(dec, 1, ConnM))).ExternalWriteback
	if wb == nil || wb.Action != contract.ActionUpdateMessage || wb.ConnectionID != ConnM || wb.ExternalRef.Kind != "message" || wb.ExternalRef.ID != "mirror_msg_1" ||
		wb.Payload.CanonicalState != "closed" || wb.Payload.BodyMarkdown == "" {
		t.Fatalf("%+v", wb)
	}
	// It is the connection's worker that receives it.
	var found bool
	for _, i := range claim(t, v, ConnM, 20, time.Minute) {
		if i.DeliveryKey() == wb.DeliveryKey {
			found = i.ExternalWriteback != nil && i.ExternalWriteback.ExternalRef.ID == "mirror_msg_1"
		}
	}
	if !found {
		t.Fatal("update_message writeback was not claimable on the mirror connection")
	}

	// Connector-path closure, with the mirror delivered at revision 1 and the decision amended to
	// revision 2 first: both mirror prompts are closed, and a delivered fallback prompt too.
	bindMirrorIdentities(t, v)
	_, d2 := v.Decision("M2-M5", contract.TierRoutine)
	must(t, receipt(v, ConnM, mirrorKey(d2, 1, ConnM), contract.DeliveryDelivered, "m5_r1", ""))
	ref, err := v.E.AmendDecision(bg, core.Caller{PrincipalID: Lead}, core.AmendRequest{DecisionID: d2, ExpectedDecisionRevision: 1, Summary: "again?", Evidence: []string{"e"}, Choices: Choices(), DefaultChoiceID: "opt_keep", CostOfWaiting: "blocks"})
	must(t, err)
	must(t, receipt(v, ConnM, mirrorKey(d2, 2, ConnM), contract.DeliveryDelivered, "m5_r2", ""))
	must(t, receipt(v, ConnA, PrimaryKey(d2, ref.Revision), contract.DeliveryPermanentError, "", "gone"))
	_, err = v.E.SweepOutbound(bg)
	must(t, err)
	must(t, receipt(v, ConnM, fallbackKey(d2, 2, ConnM), contract.DeliveryDelivered, "m5_fb", ""))
	if r, err := v.E.IngestDecisionReply(bg, v.Structured(ConnA, d2, PrimaryKey(d2, 2), "opt_keep", "U_ALICE")); err != nil || r.Outcome != "closed" {
		t.Fatal(r, err)
	}
	for _, k := range []string{mirrorKey(d2, 1, ConnM), mirrorKey(d2, 2, ConnM), fallbackKey(d2, 2, ConnM)} {
		if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key=?`, "wb_closed_"+k) != 1 {
			t.Fatalf("missing Closed update for %s", k)
		}
	}
	if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key LIKE 'wb_closed_%' AND delivery_key LIKE ?`, "%"+d2+"%") != 3 {
		t.Fatal("unexpected number of Closed updates")
	}
}

// A mirror (or fallback) prompt claimed before the decision closed can be delivered
// after it. The closure found no message id then, so the delivered receipt itself
// must queue the Closed update, or the prompt stays "open" in the mirror forever.
func TestLateDeliveredMirrorAndFallbackPromptGetClosedUpdate(t *testing.T) {
	v := New(t)
	_, dec := v.Decision("M2-LATE1", contract.TierRoutine)
	mk := mirrorKey(dec, 1, ConnM)
	// The mirror worker leases the prompt while the decision is still open.
	got := byKey(claim(t, v, ConnM, 20, time.Minute))
	if _, ok := got[mk]; !ok {
		t.Fatalf("mirror prompt was not claimed: %v", got)
	}
	// Primary prompt failed permanently -> fallback on the mirror connection, also leased.
	must(t, receipt(v, ConnA, PrimaryKey(dec, 1), contract.DeliveryPermanentError, "", "gone"))
	_, err := v.E.SweepOutbound(bg)
	must(t, err)
	fk := fallbackKey(dec, 1, ConnM)
	if _, ok := byKey(claim(t, v, ConnM, 20, time.Minute))[fk]; !ok {
		t.Fatal("fallback prompt was not claimed")
	}
	// The decision closes while both deliveries are in flight (no message ids yet).
	_, err = v.E.ResolveDecision(bg, core.Caller{PrincipalID: Alice}, core.ResolveRequest{DecisionID: dec, ExpectedDecisionRevision: 1, ChoiceID: "opt_drop"})
	must(t, err)
	if n := v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key LIKE 'wb_closed_%'`); n != 0 {
		t.Fatalf("closure had no message to update, got %d writebacks", n)
	}
	// Both prompts land after the close.
	must(t, receipt(v, ConnM, mk, contract.DeliveryDelivered, "late_mirror_msg", ""))
	must(t, receipt(v, ConnM, fk, contract.DeliveryDelivered, "late_fb_msg", ""))
	for key, msg := range map[string]string{mk: "late_mirror_msg", fk: "late_fb_msg"} {
		row := v.Str(`SELECT payload FROM outbox WHERE delivery_key=?`, "wb_closed_"+key)
		if row == "" {
			t.Fatalf("no Closed update queued for late-delivered %s", key)
		}
		wb := mustDecode(t, row).ExternalWriteback
		if wb == nil || wb.Action != contract.ActionUpdateMessage || wb.ConnectionID != ConnM || wb.ExternalRef.Kind != "message" || wb.ExternalRef.ID != msg ||
			wb.Payload.CanonicalState != "closed" || wb.Payload.BodyMarkdown == "" {
			t.Fatalf("%s: %+v", key, wb)
		}
	}
	// Re-posting the receipt, or a second delivered receipt, is idempotent.
	must(t, receipt(v, ConnM, mk, contract.DeliveryDelivered, "late_mirror_msg", ""))
	if n := v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key LIKE 'wb_closed_%'`); n != 2 {
		t.Fatalf("want exactly 2 Closed updates, got %d", n)
	}
	// The writebacks are claimable on the mirror connection.
	got = byKey(claim(t, v, ConnM, 20, time.Minute))
	for _, k := range []string{"wb_closed_" + mk, "wb_closed_" + fk} {
		if _, ok := got[k]; !ok {
			t.Fatalf("%s not claimable", k)
		}
	}

	// Negative cases: no message id, a non-delivered receipt, and delivery while the
	// decision is still open queue nothing.
	_, d2 := v.Decision("M2-LATE2", contract.TierRoutine)
	k2 := mirrorKey(d2, 1, ConnM)
	claim(t, v, ConnM, 20, time.Minute)
	_, err = v.E.ResolveDecision(bg, core.Caller{PrincipalID: Alice}, core.ResolveRequest{DecisionID: d2, ExpectedDecisionRevision: 1, ChoiceID: "opt_drop"})
	must(t, err)
	must(t, receipt(v, ConnM, k2, contract.DeliveryRetryableError, "ghost", "x"))
	must(t, receipt(v, ConnM, k2, contract.DeliveryDelivered, "", ""))
	if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key=?`, "wb_closed_"+k2) != 0 {
		t.Fatal("Closed update queued without a message id")
	}
}

// ---- 8. echo filtering on chat turns ----------------------------------------------

func TestChatTurnEchoAndSelfBotFiltering(t *testing.T) {
	v := New(t)
	_, dec := v.Decision("M2-E1", contract.TierRoutine)
	must(t, receipt(v, ConnA, PrimaryKey(dec, 1), contract.DeliveryDelivered, "msg_ours", ""))
	turn := func(mut ...func(*contract.HumanChatTurn)) contract.HumanChatTurn {
		c := contract.HumanChatTurn{SchemaVersion: 1, EnvelopeType: contract.EnvelopeHumanChatTurn, ConnectionID: ConnA, SourceEventID: fmt.Sprintf("chat_%d", time.Now().UnixNano()),
			OccurredAt: v.Ts(), Actor: contract.Actor{ExternalActorID: "U_ALICE", VerifiedByPlatform: true}, ConversationKey: "conv_1", UntrustedText: "hello"}
		for _, m := range mut {
			m(&c)
		}
		return c
	}
	stored := func() int { return v.Count(`SELECT COUNT(*) FROM chat_turns`) }

	// Our own message echoed back, even though the actor is not flagged self-bot.
	r, err := v.E.IngestChatTurn(bg, turn(func(c *contract.HumanChatTurn) { c.ExternalMessageID = "msg_ours" }))
	if err != nil || !r.Echo || !r.Observation || stored() != 0 {
		t.Fatal(r, err, stored())
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='chat.echo_filtered'`) != 1 {
		t.Fatal("echo must be audited")
	}
	// Self-bot before its receipt landed: not an echo, still never a human turn.
	r, err = v.E.IngestChatTurn(bg, turn(func(c *contract.HumanChatTurn) {
		c.ExternalMessageID = "msg_not_yet_receipted"
		c.Actor.IsSelfBot = true
	}))
	if err != nil || r.Echo || !r.Observation || stored() != 0 {
		t.Fatal(r, err, stored())
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='chat.self_bot_filtered'`) != 1 {
		t.Fatal("self-bot turn must be audited")
	}
	// A genuine human turn with an unrelated message id still lands.
	human := turn(func(c *contract.HumanChatTurn) { c.ExternalMessageID = "msg_theirs" })
	if r, err = v.E.IngestChatTurn(bg, human); err != nil || r.Observation || stored() != 1 {
		t.Fatal(r, err, stored())
	}
	// Redelivery of a filtered event is a duplicate, not a second audit row.
	echo := turn(func(c *contract.HumanChatTurn) { c.ExternalMessageID = "msg_ours"; c.SourceEventID = "chat_fixed" })
	if _, err := v.E.IngestChatTurn(bg, echo); err != nil {
		t.Fatal(err)
	}
	if r, err = v.E.IngestChatTurn(bg, echo); err != nil || !r.Duplicate {
		t.Fatal(r, err)
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='chat.echo_filtered'`) != 2 {
		t.Fatal("duplicate echo audited twice")
	}
	// The same guards still hold for signals.
	s, err := v.E.IngestSignal(bg, v.Signal(ConnA, contract.WorkUpdated, "issue", "M2-E1", func(s *contract.NormalizedSignal) { s.Actor.IsSelfBot = true }))
	if err != nil || !s.Observation {
		t.Fatal(s, err)
	}
}

// ---- 9. disabled-connection denial -----------------------------------------------

func TestDisabledConnectionDenialAttributionAndDedup(t *testing.T) {
	v := New(t)
	alice := core.Caller{PrincipalID: Alice}
	disable := func() {
		must(t, v.E.BindConnection(bg, alice, core.ConnectionBinding{ConnectionID: ConnM, ConnectorType: "typeY", ProjectID: ProjA, ExternalTenantID: "tenant_2", Enabled: false, MirrorDecisionStatus: true}))
	}
	disable()

	// Operator API caller: the denial is attributed to the operator, not the connector.
	asErr(t, v.E.BindIdentity(bg, alice, ConnM, "M_ALICE", Alice), core.KindDenied, "connection_disabled")
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='identity.bind.denied' AND principal_id=? AND principal_kind='human' AND surface='operator_api' AND channel='operator_api'`, Alice) != 1 {
		t.Fatal("disabled-connection denial must be attributed to the operator caller")
	}
	// An unauthorized caller learns nothing about the connection's state: authority is checked first.
	asErr(t, v.E.BindIdentity(bg, core.Caller{PrincipalID: Bob}, ConnM, "M_BOB", Bob), core.KindDenied, "no_authority")
	asErr(t, v.E.BindIdentity(bg, core.Caller{PrincipalID: Carol}, ConnM, "M_C", Carol), core.KindDenied, "no_authority")

	// Ingress retries of the SAME event append one denial row, not one per retry.
	sig := v.Signal(ConnM, contract.WorkRequested, "issue", "M2-D1")
	for i := 0; i < 6; i++ {
		_, err := v.E.IngestSignal(bg, sig)
		asErr(t, err, core.KindDenied, "connection_disabled")
	}
	if got := v.Count(`SELECT COUNT(*) FROM events WHERE kind='signal.ingest.denied' AND channel=?`, ConnM); got != 1 {
		t.Fatalf("signal retries wrote %d denial rows, want 1", got)
	}
	// A different event is a different denial.
	_, err := v.E.IngestSignal(bg, v.Signal(ConnM, contract.WorkRequested, "issue", "M2-D2"))
	asErr(t, err, core.KindDenied, "connection_disabled")
	if got := v.Count(`SELECT COUNT(*) FROM events WHERE kind='signal.ingest.denied' AND channel=?`, ConnM); got != 2 {
		t.Fatalf("got %d", got)
	}
	_, dec := v.Decision("M2-D3", contract.TierRoutine)
	rep := v.Structured(ConnM, dec, "k", "opt_keep", "M_X")
	turnEv := contract.HumanChatTurn{SchemaVersion: 1, EnvelopeType: contract.EnvelopeHumanChatTurn, ConnectionID: ConnM, SourceEventID: "chat_d", OccurredAt: v.Ts(), ConversationKey: "c", UntrustedText: "hi", Actor: contract.Actor{ExternalActorID: "x"}}
	for i := 0; i < 4; i++ {
		_, err := v.E.IngestDecisionReply(bg, rep)
		asErr(t, err, core.KindDenied, "connection_disabled")
		_, err = v.E.IngestChatTurn(bg, turnEv)
		asErr(t, err, core.KindDenied, "connection_disabled")
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='decision.reply.denied' AND channel=?`, ConnM) != 1 || v.Count(`SELECT COUNT(*) FROM events WHERE kind='chat.ingest.denied' AND channel=?`, ConnM) != 1 {
		t.Fatal("reply/chat retries must also dedup")
	}
	// A denied event is not consumed: once the connection is back, the very same event processes.
	if v.Count(`SELECT COUNT(*) FROM ingress WHERE connection_id=?`, ConnM) != 0 {
		t.Fatal("a denied event must not occupy the ingress dedup ledger")
	}
	must(t, v.E.BindConnection(bg, alice, core.ConnectionBinding{ConnectionID: ConnM, ConnectorType: "typeY", ProjectID: ProjA, ExternalTenantID: "tenant_2", Enabled: true, MirrorDecisionStatus: true}))
	if r, err := v.E.IngestSignal(bg, sig); err != nil || !r.Created {
		t.Fatalf("re-enabled connection rejected the retried event: %+v %v", r, err)
	}
	if r, err := v.E.IngestChatTurn(bg, turnEv); err != nil || r.Duplicate {
		t.Fatal(r, err)
	}
	// Disabled again: the already-ingested event is no longer a fresh denial candidate? It is
	// denied once more (disabled wins before dedup), and that single denial is recorded.
	disable()
	_, err = v.E.IngestSignal(bg, sig)
	asErr(t, err, core.KindDenied, "connection_disabled")
	_, err = v.E.IngestSignal(bg, sig)
	asErr(t, err, core.KindDenied, "connection_disabled")
}
