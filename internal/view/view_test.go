package view_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/view"
)

var bg = context.Background()

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func build(t *testing.T, v *Env, principal string) view.Doc {
	t.Helper()
	d, err := view.Build(bg, v.St, principal, v.Clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// fingerprint hashes every row of every table: a read-only projection must not change it.
func fingerprint(t *testing.T, v *Env) string {
	t.Helper()
	rows, err := v.St.DB().Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	must(t, err)
	var tables []string
	for rows.Next() {
		var n string
		must(t, rows.Scan(&n))
		tables = append(tables, n)
	}
	rows.Close()
	h := sha256.New()
	for _, tb := range tables {
		r, err := v.St.DB().Query(`SELECT * FROM ` + tb)
		must(t, err)
		cols, _ := r.Columns()
		fmt.Fprintf(h, "%s:", tb)
		for r.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			must(t, r.Scan(ptrs...))
			fmt.Fprintf(h, "%v|", vals)
		}
		r.Close()
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// populate builds a ledger with every kind of row the view renders.
func populate(t *testing.T, v *Env) (routineDec, irrevDec, gateDec string) {
	t.Helper()
	_, routineDec = v.Decision("CORE-184", contract.TierRoutine)
	_, irrevDec = v.Decision("CORE-185", contract.TierIrreversible)
	g, err := v.E.IngestSignal(bg, v.Signal(ConnB, contract.WorkRequested, "issue", "BILL-1"))
	must(t, err)
	gateDec = g.DecisionID
	_, err = v.E.IngestDecisionReply(bg, v.FreeText(ConnA, routineDec, PrimaryKey(routineDec, 1), "2 if tests pass", "U_BOB"))
	must(t, err)
	return
}

// Acceptance 11.
func TestViewDocV1Shape(t *testing.T) {
	v := New(t)
	routine, _, gate := populate(t, v)
	must(t, v.E.RecordReceipt(bg, contract.DeliveryReceipt{SchemaVersion: 1, DeliveryKey: PrimaryKey(routine, 1), ConnectionID: ConnA, Status: contract.DeliveryDelivered, AttemptedAt: v.Ts()}))
	d := build(t, v, Alice)

	if view.Version != 1 || d.Version != 1 {
		t.Fatalf("version %d / %d", view.Version, d.Version)
	}
	if d.GeneratedAt != v.Clk.Now().UnixMilli() {
		t.Fatalf("generatedAt %d, want Unix ms %d", d.GeneratedAt, v.Clk.Now().UnixMilli())
	}
	if d.SnapshotEtag == "" {
		t.Fatal("snapshotEtag missing")
	}
	// board columns, exactly the spec's six in order
	var st []string
	for _, c := range d.Board.Columns {
		st = append(st, c.Status)
		if c.Label == "" {
			t.Fatal("column label")
		}
	}
	if !reflect.DeepEqual(st, []string{"active", "parked_needs_decision", "parked_blocked", "parked_waiting", "frozen_partition", "done"}) {
		t.Fatalf("columns %v", st)
	}
	// rows: 2 proj_a tasks with decisions (parked), 1 proj_b gate task
	if len(d.Board.Rows) != 3 {
		t.Fatalf("rows %d", len(d.Board.Rows))
	}
	for _, r := range d.Board.Rows {
		if r.Status != "parked_needs_decision" || r.LifecycleTier != "PARKED" || r.WaitingReason == "" || r.WaitDeadlineAt == nil || r.StopState != nil {
			t.Fatalf("row %+v", r)
		}
		if r.TaskID == "" || r.ProjectID == "" || r.ExternalRef.ID == "" || r.UpdatedAt == 0 {
			t.Fatalf("row identity %+v", r)
		}
	}
	if d.Summary.TasksParked != 3 || d.Summary.TasksActive != 0 || d.Summary.OpenDecisions != 3 || d.Summary.OpenBlockers != 0 {
		t.Fatalf("summary %+v", d.Summary)
	}
	if d.Tabs[0].ID != "all" || d.Tabs[0].Count != 3 || d.Tabs[len(d.Tabs)-1].ID != "archived" {
		t.Fatalf("tabs %+v", d.Tabs)
	}
	// decision inbox
	var item *view.InboxItem
	for i := range d.DecisionInbox {
		if d.DecisionInbox[i].DecisionID == routine {
			item = &d.DecisionInbox[i]
		}
	}
	if item == nil || len(d.DecisionInbox) != 3 {
		t.Fatalf("inbox %+v", d.DecisionInbox)
	}
	if item.DecisionRevision != 1 || item.Status != "open" || item.EscalationKind != "needs_decision" || item.AuthorityTier != "routine" ||
		item.PrimaryChannel != ConnA || item.DeliveryStatus != "delivered" || item.DefaultChoiceID != "opt_keep" || len(item.Choices) != 2 ||
		len(item.Evidence) != 1 || item.ExpiresAt == nil || item.CreatedAt == 0 || item.CostOfWaiting == "" {
		t.Fatalf("inbox item %+v", *item)
	}
	if len(item.PendingAmendments) != 1 || item.PendingAmendments[0].UntrustedText != "2 if tests pass" {
		t.Fatalf("pendingAmendments %+v", item.PendingAmendments)
	}
	if !reflect.DeepEqual(item.AllowedActions, []string{"resolve_decision"}) {
		t.Fatalf("alice allowedActions %v", item.AllowedActions)
	}
	// the gate decision of proj_b is in the inbox, tier policy_loosen
	found := false
	for _, it := range d.DecisionInbox {
		if it.DecisionID == gate && it.AuthorityTier == "policy_loosen" {
			found = true
		}
	}
	if !found {
		t.Fatal("start-gate decision missing from inbox")
	}
	// hosts declare both harnesses, from the registry
	if len(d.Hosts) != 1 || !reflect.DeepEqual(d.Hosts[0].Harnesses, []string{"claude-code", "codex"}) || d.Hosts[0].Status != "online" || d.Hosts[0].QuotaLimit != 4 {
		t.Fatalf("hosts %+v", d.Hosts)
	}
	if d.Summary.HostsOnline != 1 || d.Summary.SlotsCapacity != 4 {
		t.Fatalf("host summary %+v", d.Summary)
	}
	// recentEvents for the task, ascending seq
	det, ok := d.Details[item.TaskID]
	if !ok || len(det.RecentEvents) < 3 {
		t.Fatalf("details %+v", det)
	}
	kinds := map[string]bool{}
	for i, e := range det.RecentEvents {
		kinds[e.Kind] = true
		if e.Seq == 0 || e.At == 0 || e.Summary == "" || (i > 0 && e.Seq <= det.RecentEvents[i-1].Seq) {
			t.Fatalf("event %+v", e)
		}
	}
	if !kinds["task.opened"] || !kinds["decision.opened"] || !kinds["decision.amendment_recorded"] {
		t.Fatalf("recentEvents kinds %v", kinds)
	}
	// connections carry opaque connectorType
	if len(d.Connections) != 3 {
		t.Fatalf("connections %+v", d.Connections)
	}
	if d.Principal.PrincipalID != Alice || d.Principal.PrincipalKind != "human" || !reflect.DeepEqual(d.Principal.ProjectScopes, []string{ProjA, ProjB}) {
		t.Fatalf("principal %+v", d.Principal)
	}
}

// The wire shape uses the spec's field names.
func TestViewDocJSONFieldNames(t *testing.T) {
	v := New(t)
	populate(t, v)
	raw, err := json.Marshal(build(t, v, Alice))
	must(t, err)
	var m map[string]any
	must(t, json.Unmarshal(raw, &m))
	keys := func(x any) []string {
		var out []string
		for k := range x.(map[string]any) {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	want := []string{"alerts", "board", "connections", "decisionInbox", "details", "generatedAt", "hosts", "principal", "snapshotEtag", "summary", "tabs", "version"}
	if got := keys(m); !reflect.DeepEqual(got, want) {
		t.Fatalf("top-level keys %v", got)
	}
	if m["version"].(float64) != 1 {
		t.Fatal("version")
	}
	item := m["decisionInbox"].([]any)[0].(map[string]any)
	for _, k := range []string{"decisionId", "decisionRevision", "taskId", "projectId", "escalationKind", "authorityTier", "status", "primaryChannel", "deliveryStatus",
		"summary", "evidence", "choices", "defaultChoiceId", "costOfWaiting", "pendingAmendments", "createdAt", "expiresAt", "allowedActions"} {
		if _, ok := item[k]; !ok {
			t.Errorf("decisionInbox item lacks %q", k)
		}
	}
	row := m["board"].(map[string]any)["rows"].([]any)[0].(map[string]any)
	for _, k := range []string{"taskId", "projectId", "externalRef", "title", "status", "lifecycleTier", "leaseEpoch", "stopState", "waitingReason", "waitDeadlineAt", "updatedAt", "allowedActions"} {
		if _, ok := row[k]; !ok {
			t.Errorf("row lacks %q", k)
		}
	}
	if sum := m["summary"].(map[string]any); sum["deliveryUncertainCount"] == nil || sum["slotsCapacity"] == nil || sum["hostsOnline"] == nil {
		t.Fatalf("summary keys %v", keys(sum))
	}
	host := m["hosts"].([]any)[0].(map[string]any)
	for _, k := range []string{"hostId", "label", "status", "lastHeartbeatAt", "harnesses", "quotaUsed", "quotaLimit", "openTasksCount", "openTasksLimit", "allowedActions"} {
		if _, ok := host[k]; !ok {
			t.Errorf("host lacks %q", k)
		}
	}
	// stopState is explicit null, never "killed"
	if row["stopState"] != nil {
		t.Fatalf("stopState %v", row["stopState"])
	}
}

// Pure projection: it never writes, and leaves the connection usable.
func TestViewIsReadOnly(t *testing.T) {
	v := New(t)
	populate(t, v)
	before := fingerprint(t, v)
	for i := 0; i < 3; i++ {
		build(t, v, Alice)
		build(t, v, Lead)
	}
	if fingerprint(t, v) != before {
		t.Fatal("Build mutated the ledger")
	}
	// query_only was restored: writes still work afterwards.
	var qo int
	must(t, v.St.DB().QueryRow(`PRAGMA query_only`).Scan(&qo))
	if qo != 0 {
		t.Fatal("query_only leaked out of Build")
	}
	if _, err := v.E.IngestSignal(bg, v.Signal(ConnA, contract.WorkRequested, "issue", "AFTER-1")); err != nil {
		t.Fatal(err)
	}
	// A failed Build (unknown principal) also restores writability.
	if _, err := view.Build(bg, v.St, "usr_ghost", v.Clk.Now()); !errors.Is(err, view.ErrUnknownPrincipal) {
		t.Fatal(err)
	}
	if _, err := v.E.IngestSignal(bg, v.Signal(ConnA, contract.WorkRequested, "issue", "AFTER-2")); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotEtagTracksState(t *testing.T) {
	v := New(t)
	_, dec := v.Decision("CORE-100", contract.TierRoutine)
	a := build(t, v, Alice)
	v.Clk.Advance(time.Second)
	b := build(t, v, Alice)
	if a.SnapshotEtag != b.SnapshotEtag || a.GeneratedAt == b.GeneratedAt {
		t.Fatalf("unchanged state: etags %q %q, generatedAt %d %d", a.SnapshotEtag, b.SnapshotEtag, a.GeneratedAt, b.GeneratedAt)
	}
	if c := build(t, v, Bob); c.SnapshotEtag == a.SnapshotEtag {
		t.Fatal("etag must be principal-scoped")
	}
	_, err := v.E.ResolveDecision(bg, core.Caller{PrincipalID: Alice}, core.ResolveRequest{DecisionID: dec, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
	must(t, err)
	if d := build(t, v, Alice); d.SnapshotEtag == a.SnapshotEtag || len(d.DecisionInbox) != 0 || d.Summary.TasksActive != 1 {
		t.Fatalf("etag/inbox after close: %q %+v", d.SnapshotEtag, d.Summary)
	}
	// A receipt-only change (no decision change) must flip the etag too.
	_, dec2 := v.Decision("CORE-101", contract.TierRoutine)
	e1 := build(t, v, Alice).SnapshotEtag
	must(t, v.E.RecordReceipt(bg, contract.DeliveryReceipt{SchemaVersion: 1, DeliveryKey: PrimaryKey(dec2, 1), ConnectionID: ConnA, Status: contract.DeliveryDelivered, AttemptedAt: v.Ts()}))
	if build(t, v, Alice).SnapshotEtag == e1 {
		t.Fatal("deliveryStatus change did not change the etag")
	}
}

// allowedActions is a per-principal hint; Core still re-validates on write.
func TestAllowedActionsArePrincipalScopedHints(t *testing.T) {
	v := New(t)
	routine, irrev, _ := populate(t, v)
	actions := func(d view.Doc, id string) []string {
		for _, it := range d.DecisionInbox {
			if it.DecisionID == id {
				return it.AllowedActions
			}
		}
		t.Fatalf("%s not in inbox", id)
		return nil
	}
	alice, bob, lead := build(t, v, Alice), build(t, v, Bob), build(t, v, Lead)
	resolve := []string{"resolve_decision"}
	if !reflect.DeepEqual(actions(alice, irrev), resolve) || !reflect.DeepEqual(actions(alice, routine), resolve) {
		t.Fatal("human with tier grants should see resolve")
	}
	if !reflect.DeepEqual(actions(bob, routine), resolve) || len(actions(bob, irrev)) != 0 {
		t.Fatalf("bob (routine only): %v / %v", actions(bob, routine), actions(bob, irrev))
	}
	// service principal: holds the grant, kind forbids irreversible.
	if !reflect.DeepEqual(actions(lead, routine), resolve) || len(actions(lead, irrev)) != 0 {
		t.Fatalf("lead: %v / %v", actions(lead, routine), actions(lead, irrev))
	}
	if lead.Principal.PrincipalKind != "service" || len(lead.Principal.Roles) != 1 || lead.Principal.Roles[0] != "decision_owner" {
		t.Fatalf("lead principal %+v", lead.Principal)
	}
	// Even though the hint says no, forcing the write is refused (the hint is never a permit).
	_, err := v.E.ResolveDecision(bg, core.Caller{PrincipalID: Lead}, core.ResolveRequest{DecisionID: irrev, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
	var ee *core.Error
	if !errors.As(err, &ee) || ee.Code != "human_principal_required" {
		t.Fatal(err)
	}
	// ...and the reverse: a stale hint is no permit either. Alice saw "resolve"; after it closes, a replay is refused.
	_, err = v.E.ResolveDecision(bg, core.Caller{PrincipalID: Alice}, core.ResolveRequest{DecisionID: routine, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
	must(t, err)
	_, err = v.E.ResolveDecision(bg, core.Caller{PrincipalID: Alice}, core.ResolveRequest{DecisionID: routine, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
	if !errors.As(err, &ee) || ee.Code != "decision_closed" {
		t.Fatal(err)
	}
	// Row-level "decide" follows the same rule. Milestone 3 adds task commands
	// (pause/stop/...) for human operators only: Bob (routine grants, no
	// policy_loosen) and the service Lead never see one.
	for _, r := range alice.Board.Rows {
		if len(r.AllowedActions) == 0 || r.AllowedActions[0] != "decide" {
			t.Fatalf("alice row actions %v: a decision-parked task offers decide first", r.AllowedActions)
		}
	}
	for name, d := range map[string]view.Doc{"bob": bob, "lead": lead} {
		for _, r := range d.Board.Rows {
			for _, a := range r.AllowedActions {
				if a != "decide" {
					t.Fatalf("%s must not be offered the task command %q (row %s)", name, a, r.TaskID)
				}
			}
		}
	}
}

func TestViewScopesToPrincipalProjects(t *testing.T) {
	v := New(t)
	populate(t, v)
	c := build(t, v, Carol) // exists, no grants
	if len(c.Board.Rows) != 0 || len(c.DecisionInbox) != 0 || len(c.Connections) != 0 || len(c.Details) != 0 || c.Summary.OpenDecisions != 0 || len(c.Principal.ProjectScopes) != 0 {
		t.Fatalf("carol sees %+v", c)
	}
	// A principal scoped to one project sees only that project.
	must(t, v.St.PutPrincipal(bg, "usr_dan", contract.PrincipalHuman, "Dan"))
	must(t, v.St.PutGrant(bg, "usr_dan", ProjB, contract.TierRoutine))
	d := build(t, v, "usr_dan")
	if len(d.Board.Rows) != 1 || d.Board.Rows[0].ProjectID != ProjB || len(d.DecisionInbox) != 1 {
		t.Fatalf("dan sees %+v", d.Board.Rows)
	}
	for _, it := range d.DecisionInbox {
		if it.ProjectID != ProjB {
			t.Fatal("cross-project decision leaked")
		}
	}
	// ...and not Alice's alert from proj_a.
	_, dec := v.Decision("CORE-110", contract.TierRoutine)
	v.Clk.Advance(48 * time.Hour)
	_, err := v.E.ExpireDecisions(bg)
	must(t, err)
	for _, a := range build(t, v, "usr_dan").Alerts {
		if a.SubjectID == dec {
			t.Fatal("alert from another project leaked")
		}
	}
	alerts := build(t, v, Alice).Alerts
	has := false
	for _, a := range alerts {
		if a.Kind == "decision_expired" && a.SubjectID == dec {
			has = true
		}
	}
	if !has {
		t.Fatalf("expiry alert not visible: %+v (decision %s)", alerts, dec)
	}
}

func TestDeliveryStatusProgression(t *testing.T) {
	v := New(t)
	_, dec := v.Decision("CORE-120", contract.TierRoutine)
	status := func() string {
		for _, it := range build(t, v, Alice).DecisionInbox {
			if it.DecisionID == dec {
				return it.DeliveryStatus
			}
		}
		return ""
	}
	if s := status(); s != "pending" {
		t.Fatal(s)
	}
	rc := func(st contract.DeliveryStatus) {
		must(t, v.E.RecordReceipt(bg, contract.DeliveryReceipt{SchemaVersion: 1, DeliveryKey: PrimaryKey(dec, 1), ConnectionID: ConnA, Status: st, AttemptedAt: v.Ts()}))
	}
	rc(contract.DeliveryRetryableError)
	if s := status(); s != "pending" {
		t.Fatal(s)
	}
	rc(contract.DeliveryUncertain)
	d := build(t, v, Alice)
	if s := status(); s != "delivery_uncertain" || d.Summary.DeliveryUncertain != 1 {
		t.Fatal(s, d.Summary)
	}
	rc(contract.DeliveryDelivered)
	if s := status(); s != "delivered" {
		t.Fatal(s)
	}
}

// Connection health reflects only live deliveries: an open decision at the
// revision the delivery was written for (the set PendingDeliveries serves).
// The task's latest status card is a queued ExternalWriteback on its origin
// connection and is part of queueDepth (card), whatever happens to the prompts.
func TestConnectionHealthIgnoresClosedAndSupersededDeliveries(t *testing.T) {
	const card = 1
	conn := func(d view.Doc, id string) view.Connection {
		for _, c := range d.Connections {
			if c.ConnectionID == id {
				return c
			}
		}
		t.Fatalf("no connection %s in view", id)
		return view.Connection{}
	}
	uncertain := func(v *Env, key string) {
		must(t, v.E.RecordReceipt(bg, contract.DeliveryReceipt{SchemaVersion: 1, DeliveryKey: key, ConnectionID: ConnA, Status: contract.DeliveryUncertain, AttemptedAt: v.Ts()}))
	}

	t.Run("close", func(t *testing.T) {
		v := New(t)
		_, dec := v.Decision("CORE-130", contract.TierRoutine)
		uncertain(v, PrimaryKey(dec, 1))
		c := conn(build(t, v, Alice), ConnA)
		if c.QueueDepth != 1+card || c.DeliveryUncertain != 1 || c.Status != "degraded" {
			t.Fatalf("open decision: %+v", c)
		}
		_, err := v.E.ResolveDecision(bg, core.Caller{PrincipalID: Alice}, core.ResolveRequest{DecisionID: dec, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
		must(t, err)
		d := build(t, v, Alice)
		c = conn(d, ConnA)
		if c.QueueDepth != card || c.DeliveryUncertain != 0 || c.Status != "healthy" || d.Summary.DeliveryUncertain != 0 {
			t.Fatalf("closed decision left phantom backlog: %+v summary=%+v", c, d.Summary)
		}
		if m := conn(d, ConnM); m.QueueDepth != 0 {
			t.Fatalf("mirror backlog for a closed decision: %+v", m)
		}
	})

	t.Run("amend", func(t *testing.T) {
		v := New(t)
		_, dec := v.Decision("CORE-131", contract.TierRoutine)
		uncertain(v, PrimaryKey(dec, 1))
		_, err := v.E.AmendDecision(bg, core.Caller{PrincipalID: Lead}, core.AmendRequest{DecisionID: dec, ExpectedDecisionRevision: 1,
			Summary: "revised?", Evidence: []string{"e"}, Choices: Choices(), DefaultChoiceID: "opt_keep", CostOfWaiting: "blocks merge"})
		must(t, err)
		c := conn(build(t, v, Alice), ConnA)
		// Only the revision-2 primary delivery is live; the uncertain revision-1 one is superseded.
		if c.QueueDepth != 1+card || c.DeliveryUncertain != 0 || c.Status != "healthy" {
			t.Fatalf("amended decision: %+v", c)
		}
	})
}
