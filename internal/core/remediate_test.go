package core_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
)

func isOpen(v *Env, dec string) bool {
	return v.Str(`SELECT status FROM decisions WHERE decision_id=?`, dec) == "open"
}

// Item 1: bare free text closes only via the current revision's primary delivery.
func TestFreeTextClosureRequiresCurrentPrimaryDelivery(t *testing.T) {
	v := New(t)
	_, dec := v.Decision("REM-1", contract.TierRoutine)
	// Bob is linked on the mirror connection, so identity passes and only the delivery gate can stop him.
	must(t, v.E.BindIdentity(bg, core.Caller{PrincipalID: Alice}, ConnM, "U_BOB", Bob))
	mirrorKey := fmt.Sprintf("del_%s_r1_mirror_%s", dec, ConnM)

	// Mirror connection + mirror deliveryKey, bare "1".
	_, err := v.E.IngestDecisionReply(bg, v.FreeText(ConnM, dec, mirrorKey, "1", "U_BOB"))
	asErr(t, err, core.KindDenied, "delivery_not_actionable")
	// Mirror connection with no key at all.
	_, err = v.E.IngestDecisionReply(bg, v.FreeText(ConnM, dec, "", "1", "U_BOB"))
	asErr(t, err, core.KindDenied, "delivery_not_actionable")
	// Mirror connection carrying the primary connection's key.
	_, err = v.E.IngestDecisionReply(bg, v.FreeText(ConnM, dec, PrimaryKey(dec, 1), "1", "U_BOB"))
	asErr(t, err, core.KindConflict, "unknown_delivery_key")
	// Primary connection but no delivery evidence at all.
	_, err = v.E.IngestDecisionReply(bg, v.FreeText(ConnA, dec, "", "1", "U_BOB"))
	asErr(t, err, core.KindConflict, "missing_delivery_key")
	if !isOpen(v, dec) {
		t.Fatal("a mirror or keyless free-text reply closed the decision")
	}
	// Non-closing context from a mirror is still just an amendment.
	res, err := v.E.IngestDecisionReply(bg, v.FreeText(ConnM, dec, mirrorKey, "1 but drop the migration", "U_BOB"))
	if err != nil || res.Outcome != "amendment_recorded" || !isOpen(v, dec) {
		t.Fatal(res, err)
	}

	// A stale revision-1 key cannot close the revision-2 choices by free text.
	old := PrimaryKey(dec, 1)
	ref, err := v.E.AmendDecision(bg, core.Caller{PrincipalID: Lead}, core.AmendRequest{DecisionID: dec, ExpectedDecisionRevision: 1,
		Summary: "Different question?", Evidence: []string{"e2"}, Choices: []contract.Choice{{ChoiceID: "opt_a", Label: "1. A"}, {ChoiceID: "opt_b", Label: "2. B"}},
		DefaultChoiceID: "opt_a", CostOfWaiting: "blocks merge"})
	if err != nil || ref.Revision != 2 {
		t.Fatal(ref, err)
	}
	_, err = v.E.IngestDecisionReply(bg, v.FreeText(ConnA, dec, old, "2", "U_BOB"))
	asErr(t, err, core.KindConflict, "stale_delivery_key")
	if !isOpen(v, dec) {
		t.Fatal("a stale-revision free-text reply closed the decision")
	}
	// The current revision's primary key does close it, against revision 2's choices.
	res, err = v.E.IngestDecisionReply(bg, v.FreeText(ConnA, dec, PrimaryKey(dec, 2), "2", "U_BOB"))
	if err != nil || res.Outcome != "closed" || res.ChoiceID != "opt_b" || res.Revision != 2 {
		t.Fatal(res, err)
	}
}

// Item 3: identity bindings cannot launder authority across projects or be overwritten.
func TestBindIdentityCrossProjectAndConflict(t *testing.T) {
	v := New(t)
	const dave, erin = "usr_dave", "usr_erin"
	must(t, v.St.PutPrincipal(bg, dave, contract.PrincipalHuman, "Dave"))
	must(t, v.St.PutPrincipal(bg, erin, contract.PrincipalHuman, "Erin"))
	must(t, v.St.PutGrant(bg, dave, ProjA, contract.TierRoutine))
	must(t, v.St.PutGrant(bg, dave, ProjB, contract.TierRoutine))
	// Erin can loosen proj_a only.
	must(t, v.St.PutGrant(bg, erin, ProjA, contract.TierRoutine, contract.TierPolicyLoosen))

	// Binding Dave (who also holds proj_b) through proj_a's connection needs loosen in proj_b too.
	err := v.E.BindIdentity(bg, core.Caller{PrincipalID: erin}, ConnA, "U_DAVE", dave)
	asErr(t, err, core.KindDenied, "cross_project_authority")
	if v.Count(`SELECT COUNT(*) FROM identity_bindings WHERE external_actor_id='U_DAVE'`) != 0 {
		t.Fatal("denied cross-project bind left a binding")
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='identity.bind.denied' AND principal_id=? AND outcome='denied'`, erin) != 1 {
		t.Fatal("cross-project denial not audited")
	}
	// A principal whose grants are all inside Erin's reach is fine.
	must(t, v.St.PutPrincipal(bg, "usr_fay", contract.PrincipalHuman, "Fay"))
	must(t, v.St.PutGrant(bg, "usr_fay", ProjA, contract.TierRoutine))
	must(t, v.E.BindIdentity(bg, core.Caller{PrincipalID: erin}, ConnA, "U_FAY", "usr_fay"))
	// Alice (loosen in both) can bind Dave.
	must(t, v.E.BindIdentity(bg, core.Caller{PrincipalID: Alice}, ConnA, "U_DAVE", dave))

	// Overwriting an existing binding with a different principal is a conflict.
	err = v.E.BindIdentity(bg, core.Caller{PrincipalID: Alice}, ConnA, "U_ALICE", Bob)
	asErr(t, err, core.KindConflict, "binding_conflict")
	if got := v.Str(`SELECT principal_id FROM identity_bindings WHERE external_actor_id='U_ALICE'`); got != Alice {
		t.Fatalf("binding silently overwritten to %q", got)
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='identity.bind.conflict' AND outcome='conflict'`) != 1 {
		t.Fatal("binding conflict not audited")
	}
	// Re-binding the same principal stays idempotent.
	must(t, v.E.BindIdentity(bg, core.Caller{PrincipalID: Alice}, ConnA, "U_ALICE", Alice))
	if v.Count(`SELECT COUNT(*) FROM identity_bindings WHERE external_actor_id='U_ALICE'`) != 1 {
		t.Fatal("idempotent re-bind duplicated the binding")
	}
}

// Item 4: amending a closed start-gate decision keeps its purpose, so ruling grant_write grants the lease.
func TestAmendedStartGateStillGrantsWrite(t *testing.T) {
	v := New(t)
	alice := core.Caller{PrincipalID: Alice}
	r, err := v.E.IngestSignal(bg, v.Signal(ConnB, contract.WorkRequested, "issue", "REM-4"))
	must(t, err)
	if r.WriteAuthority || r.DecisionID == "" {
		t.Fatalf("expected a failed start gate: %+v", r)
	}
	_, err = v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: r.DecisionID, ExpectedDecisionRevision: 1, ChoiceID: core.ChoiceKeepReadOnly})
	must(t, err)
	ref, err := v.E.AmendDecision(bg, alice, core.AmendRequest{DecisionID: r.DecisionID, ExpectedDecisionRevision: 1,
		Summary: "Reconsider: grant write?", Evidence: []string{"new evidence"}, DefaultChoiceID: core.ChoiceKeepReadOnly, CostOfWaiting: "stays read-only",
		Choices: []contract.Choice{{ChoiceID: core.ChoiceGrantWrite, Label: "1. Grant"}, {ChoiceID: core.ChoiceKeepReadOnly, Label: "2. Keep"}}})
	must(t, err)
	if got := v.Str(`SELECT purpose FROM decisions WHERE decision_id=?`, ref.DecisionID); got != "start_gate" {
		t.Fatalf("superseding decision purpose=%q, want start_gate", got)
	}
	if v.Count(`SELECT write_authority FROM tasks WHERE task_id=?`, r.TaskID) != 0 {
		t.Fatal("task already writable")
	}
	_, err = v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: ref.DecisionID, ExpectedDecisionRevision: 1, ChoiceID: core.ChoiceGrantWrite})
	must(t, err)
	if v.Count(`SELECT write_authority FROM tasks WHERE task_id=?`, r.TaskID) != 1 {
		t.Fatal("ruling grant_write on the amended start-gate decision did not grant write authority")
	}
}

// Item 8: outbox DecisionDelivery intents are routable.
func TestOutboxDeliveryCarriesTargetAndPortalURL(t *testing.T) {
	v := New(t)
	_, dec := v.Decision("REM-8", contract.TierRoutine)
	raw := v.Str(`SELECT payload FROM outbox WHERE delivery_key=?`, PrimaryKey(dec, 1))
	var d contract.DecisionDelivery
	must(t, json.Unmarshal([]byte(raw), &d))
	if d.Target == nil || d.Target.ChannelID != Tenant {
		t.Fatalf("target=%+v in %s", d.Target, raw)
	}
	if want := "http://127.0.0.1:7420/v1/decisions/" + dec; d.PortalURL != want {
		t.Fatalf("portalUrl=%q, want %q", d.PortalURL, want)
	}
	// Surfaced to connectors too, and the mirror delivery routes to the mirror's own tenant.
	pend, err := v.E.PendingDeliveries(bg, ConnM, 10)
	must(t, err)
	if len(pend) != 1 || pend[0].Target == nil || pend[0].Target.ChannelID != "tenant_2" || pend[0].PortalURL == "" {
		t.Fatalf("mirror pending: %+v", pend)
	}
	// Configurable base, trailing slash tolerated; applies to a revision's new deliveries.
	e2 := core.New(v.St, core.Options{Now: v.Clk.Now, PortalBaseURL: "https://wolong.example.test/"})
	ref, err := e2.AmendDecision(bg, core.Caller{PrincipalID: Lead}, core.AmendRequest{DecisionID: dec, ExpectedDecisionRevision: 1,
		Summary: "again?", Evidence: []string{"e"}, Choices: Choices(), DefaultChoiceID: "opt_keep", CostOfWaiting: "blocks"})
	must(t, err)
	var d2 contract.DecisionDelivery
	must(t, json.Unmarshal([]byte(v.Str(`SELECT payload FROM outbox WHERE delivery_key=?`, PrimaryKey(dec, ref.Revision))), &d2))
	if want := "https://wolong.example.test/v1/decisions/" + dec; d2.PortalURL != want {
		t.Fatalf("portalUrl=%q, want %q", d2.PortalURL, want)
	}
}

// Item 9: a needs_decision packet states its (never auto-applied) default and the cost of waiting.
func TestNeedsDecisionRequiresDefaultAndCost(t *testing.T) {
	v := New(t)
	task := v.Task("REM-9")
	lead := core.Caller{PrincipalID: Lead}
	base := core.OpenDecisionRequest{TaskID: task, Escalation: contract.EscalationNeedsDecision, Tier: contract.TierRoutine,
		Summary: "q?", Evidence: []string{"e"}, Choices: Choices(), DefaultChoiceID: "opt_keep", CostOfWaiting: "blocks merge"}
	noDefault, noCost, blankCost := base, base, base
	noDefault.DefaultChoiceID = ""
	noCost.CostOfWaiting = ""
	blankCost.CostOfWaiting = "   "
	asErr(t, errOf(v.E.OpenDecision(bg, lead, noDefault)), core.KindInvalid, "missing_default_choice")
	asErr(t, errOf(v.E.OpenDecision(bg, lead, noCost)), core.KindInvalid, "missing_cost_of_waiting")
	asErr(t, errOf(v.E.OpenDecision(bg, lead, blankCost)), core.KindInvalid, "missing_cost_of_waiting")
	if v.Count(`SELECT COUNT(*) FROM decisions`) != 0 {
		t.Fatal("rejected packets left rows behind")
	}
	// A revision of an open needs_decision packet is held to the same bar.
	ref, err := v.E.OpenDecision(bg, lead, base)
	must(t, err)
	asErr(t, errOf(v.E.AmendDecision(bg, lead, core.AmendRequest{DecisionID: ref.DecisionID, ExpectedDecisionRevision: 1,
		Summary: "q2?", Evidence: []string{"e"}, Choices: Choices(), DefaultChoiceID: "opt_keep"})), core.KindInvalid, "missing_cost_of_waiting")
	// A blocked packet does not carry a default.
	blocked := base
	blocked.Escalation, blocked.DefaultChoiceID, blocked.CostOfWaiting = contract.EscalationBlocked, "", ""
	if _, err := v.E.OpenDecision(bg, lead, blocked); err != nil {
		t.Fatal(err)
	}
}

// Item 10a: events on a disabled connection leave a ledger denial.
func TestDisabledConnectionDenialIsPersisted(t *testing.T) {
	v := New(t)
	must(t, v.E.BindConnection(bg, core.Caller{PrincipalID: Alice}, core.ConnectionBinding{ConnectionID: ConnM, ConnectorType: "typeY", ProjectID: ProjA, ExternalTenantID: "tenant_2", Enabled: false}))
	_, err := v.E.IngestSignal(bg, v.Signal(ConnM, contract.WorkRequested, "issue", "REM-10"))
	asErr(t, err, core.KindDenied, "connection_disabled")
	if got := v.Count(`SELECT COUNT(*) FROM events WHERE kind='signal.ingest.denied' AND outcome='denied' AND channel=? AND project_id=?`, ConnM, ProjA); got != 1 {
		t.Fatalf("disabled-connection signal denial events=%d, want 1", got)
	}
	_, dec := v.Decision("REM-10b", contract.TierRoutine)
	_, err = v.E.IngestDecisionReply(bg, v.Structured(ConnM, dec, "k", "opt_keep", "U_X"))
	asErr(t, err, core.KindDenied, "connection_disabled")
	if got := v.Count(`SELECT COUNT(*) FROM events WHERE kind='decision.reply.denied' AND outcome='denied' AND channel=?`, ConnM); got != 1 {
		t.Fatalf("disabled-connection reply denial events=%d, want 1", got)
	}
}

// Item 10b: a receipt keeps the connector's attemptedAt.
func TestReceiptPreservesAttemptedAt(t *testing.T) {
	v := New(t)
	_, dec := v.Decision("REM-10c", contract.TierRoutine)
	attempted := v.Clk.Now().Add(-90 * time.Minute).UTC()
	must(t, v.E.RecordReceipt(bg, contract.DeliveryReceipt{SchemaVersion: 1, DeliveryKey: PrimaryKey(dec, 1), ConnectionID: ConnA,
		Status: contract.DeliveryDelivered, ExternalMessageID: "m1", AttemptedAt: attempted.Format(time.RFC3339)}))
	var got int64
	if err := v.St.DB().QueryRow(`SELECT attempted_at FROM delivery_receipts WHERE delivery_key=?`, PrimaryKey(dec, 1)).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != attempted.UnixMilli() {
		t.Fatalf("attempted_at=%d, want caller-supplied %d (recorded_at is now=%d)", got, attempted.UnixMilli(), v.Clk.Now().UnixMilli())
	}
}
