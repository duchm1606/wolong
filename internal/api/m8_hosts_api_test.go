package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/duchoang/wolong/internal/api"
	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/core/coretest"
)

// Milestone 8: the host runner surface of the API, driven over real HTTP against
// a real Core. host_local is the daemon's own host (it holds the Lead); host_b
// and host_c are remote hosts an operator registers through POST /v1/hosts.

const (
	m8LocalToken = "m8-host-local"
	m8BToken     = "m8-host-b"
	m8CToken     = "m8-host-c"
	m8Driver     = "claude-code"
)

type m8Rig struct {
	t    *testing.T
	env  *coretest.Env
	base string
}

func newM8Rig(t *testing.T) *m8Rig {
	t.Helper()
	env := coretest.New(t)
	srv, err := api.NewServer(api.Config{
		Store: env.St, Engine: env.E, Harnesses: env.Reg,
		Tokens:          map[string]string{aliceToken: coretest.Alice, leadToken: coretest.Lead},
		ConnectorTokens: map[string][]string{connAToken: {coretest.ConnA}},
		HostTokens:      map[string][]string{m8LocalToken: {"host_local"}, m8BToken: {"host_b"}, m8CToken: {"host_c"}},
		Now:             env.Clk.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return &m8Rig{t: t, env: env, base: ts.URL}
}

// call performs one request and, on a 2xx, decodes the body into out (when not nil).
func (r *m8Rig) call(method, path, token string, body any, out any) (int, errBody) {
	r.t.Helper()
	status, _, raw := doJSON(r.t, method, r.base+path, token, body)
	var e errBody
	switch {
	case status >= 400:
		e = decodeBody[errBody](r.t, raw)
	case out != nil:
		if err := json.Unmarshal(raw, out); err != nil {
			r.t.Fatalf("%s %s: decode %s: %v", method, path, raw, err)
		}
	}
	return status, e
}

func (r *m8Rig) ok(method, path, token string, body any, out any) {
	r.t.Helper()
	if status, e := r.call(method, path, token, body, out); status != http.StatusOK {
		r.t.Fatalf("%s %s: status %d %+v", method, path, status, e.Error)
	}
}

func (r *m8Rig) refused(method, path, token string, body any, status int, kind, code string) {
	r.t.Helper()
	got, e := r.call(method, path, token, body, nil)
	if got != status || e.Error.Kind != kind || e.Error.Code != code || e.Error.Message == "" {
		r.t.Fatalf("%s %s: status %d kind %q code %q msg %q, want %d %s %s", method, path, got, e.Error.Kind, e.Error.Code, e.Error.Message, status, kind, code)
	}
}

func (r *m8Rig) setReviewPolicy() {
	r.t.Helper()
	cfg, _ := json.Marshal(contract.PolicyConfig{HostQuotas: []contract.HostQuota{}, BlastRadiusRules: []contract.BlastRadiusRule{{RuleID: "any", PathGlobs: []string{"a.go"}, EvidenceFloor: "independent_review"}}})
	if _, err := r.env.E.PutConfig(bg, core.Caller{PrincipalID: coretest.Alice}, core.ConfigPut{Resource: contract.ResourcePolicy, Config: cfg}); err != nil {
		r.t.Fatal(err)
	}
}

// registerRemote has the operator register host id over HTTP and the host send
// its first heartbeat with the given capabilities.
func (r *m8Rig) registerRemote(id, token string, quota int) {
	r.t.Helper()
	var reg contract.RegisterHostResponse
	r.ok("POST", "/v1/hosts", aliceToken, contract.RegisterHostRequest{HostID: id, Label: id, QuotaLimit: quota, OpenTasksLimit: 10}, &reg)
	if reg.HostID != id || reg.Status != contract.HostPartitioned || reg.QuotaLimit != quota {
		r.t.Fatalf("register: %+v", reg)
	}
	var ack contract.HostHeartbeatAck
	r.ok("POST", "/v1/hosts/"+id+"/heartbeat", token, contract.HostHeartbeat{Harnesses: []string{m8Driver}, Capabilities: map[string][]string{m8Driver: {"enforce_read_only"}}}, &ack)
	if !ack.Accepted || ack.Status != contract.HostOnline {
		r.t.Fatalf("heartbeat: %+v", ack)
	}
}

// ---- (a) every route works end to end with a bound host token ---------------

func TestM8HostRunnerSurfaceEndToEnd(t *testing.T) {
	r := newM8Rig(t)
	r.setReviewPolicy()
	task := r.env.Task("M8-1")    // reviewed: its Lead runs on host_local
	asmTask := r.env.Task("M8-2") // funnel
	loop := r.env.Task("M8-3")    // stuck loop
	exh := r.env.Task("M8-4")     // exhausted retries
	r.registerRemote("host_b", m8BToken, 4)
	r.registerRemote("host_c", m8CToken, 4)
	local, b, c := "/v1/hosts/host_local", "/v1/hosts/host_b", "/v1/hosts/host_c"

	// runnable, routing, policy
	var runnable contract.RunnableTasksResponse
	r.ok("GET", local+"/runnable", m8LocalToken, nil, &runnable)
	if len(runnable.Tasks) != 4 || runnable.Tasks[0].Kind != contract.RunnableWrite || runnable.Tasks[0].LeaseEpoch != 1 {
		t.Fatalf("runnable: %+v", runnable)
	}
	var routing contract.RoutingConfig
	r.ok("GET", local+"/routing", m8LocalToken, nil, &routing)
	if routing.Routes == nil {
		t.Fatalf("routing: %+v", routing)
	}
	var pol contract.PolicyConfig
	r.ok("GET", local+"/policy", m8LocalToken, nil, &pol)
	if len(pol.BlastRadiusRules) != 1 || pol.BlastRadiusRules[0].RuleID != "any" {
		t.Fatalf("policy: %+v", pol)
	}

	// seat admission, judged by the host's own capabilities
	var adm contract.SeatAdmitResponse
	r.ok("POST", local+"/seats/admit", m8LocalToken, contract.SeatAdmitRequest{TaskID: task, DriverID: m8Driver, Authority: contract.SeatAuthority{WriteScope: []string{"src/"}}}, &adm)
	if !adm.Admitted {
		t.Fatal("home host's write seat refused")
	}
	r.ok("POST", b+"/seats/admit", m8BToken, contract.SeatAdmitRequest{TaskID: task, DriverID: m8Driver, Authority: contract.SeatAuthority{ReadOnly: true}}, &adm)
	r.refused("POST", b+"/seats/admit", m8BToken, contract.SeatAdmitRequest{TaskID: task, DriverID: m8Driver, Authority: contract.SeatAuthority{WriteScope: []string{"src/"}}}, 403, "denied", "fence_wrong_host")
	r.refused("POST", b+"/seats/admit", m8BToken, contract.SeatAdmitRequest{TaskID: task, DriverID: m8Driver, Authority: contract.SeatAuthority{ReadOnly: true, ToolAllowlist: []string{"x"}}}, 403, "denied", "harness_ceiling")

	// facts: the commit needs one independent review, so the Lead yields its slot
	var ev contract.BlastRadiusEvaluation
	r.ok("POST", local+"/facts", m8LocalToken, contract.CompletionFactsRequest{TaskID: task, LeaseEpoch: 1, Facts: contract.CompletionFacts{CommitSHA: "sha1", Branch: "wolong/m8", ChangedPaths: []string{"a.go"}, VerifyCmd: "go test", VerifyExitCode: 0}}, &ev)
	if ev.RequiredReviewers != 1 || ev.RuleID != "any" {
		t.Fatalf("facts: %+v", ev)
	}
	r.ok("POST", local+"/lead/acquire", m8LocalToken, contract.LeadAcquireRequest{TaskID: task, LeaseEpoch: 1}, nil)
	r.ok("POST", local+"/lead/acquire", m8LocalToken, contract.LeadAcquireRequest{TaskID: task, LeaseEpoch: 1}, nil) // idempotent
	r.refused("POST", local+"/lead/acquire", m8LocalToken, contract.LeadAcquireRequest{TaskID: task, LeaseEpoch: 9}, 409, "conflict", "fence_stale_epoch")
	r.refused("POST", b+"/lead/acquire", m8BToken, contract.LeadAcquireRequest{TaskID: task, LeaseEpoch: 1}, 403, "denied", "fence_wrong_host")

	// dispatch the verifier to another machine; host_b reads it back
	var slot contract.SeatSlot
	r.ok("POST", local+"/seats/dispatch", m8LocalToken, contract.SeatDispatchRequest{TaskID: task, SeatID: "verifier", DriverID: m8Driver, SnapshotRef: "sha1",
		Role: "verifier", Model: "m-1", Thinking: "high", ReviewIndex: 1, ReviewTotal: 1, LeaseEpoch: 1, BaseCommit: "base0", AvoidHostID: "host_local"}, &slot)
	if slot.HostID != "host_b" || slot.SnapshotRef != "sha1" || !slot.ReadOnly {
		t.Fatalf("dispatch: %+v", slot)
	}
	r.refused("POST", c+"/seats/dispatch", m8CToken, contract.SeatDispatchRequest{TaskID: task, SeatID: "other", DriverID: m8Driver, SnapshotRef: "sha1"}, 403, "denied", "fence_wrong_host")
	var placed contract.PlacedSeatsResponse
	r.ok("GET", b+"/seats", m8BToken, nil, &placed)
	if len(placed.Seats) != 1 {
		t.Fatalf("seats: %+v", placed)
	}
	p := placed.Seats[0]
	if p.SlotID != slot.SlotID || p.TaskID != task || p.ProjectID != coretest.ProjA || p.Role != "verifier" || p.SeatID != "verifier" || p.DriverID != m8Driver || p.Model != "m-1" || p.Thinking != "high" ||
		p.LeaseEpoch != 1 || p.SnapshotRef != "sha1" || p.ReviewIndex != 1 || p.ReviewTotal != 1 || p.BaseCommit != "base0" || p.Branch != "wolong/m8" || len(p.ChangedFiles) != 1 || p.ChangedFiles[0] != "a.go" || p.TaskTitle == "" {
		t.Fatalf("placed seat: %+v", p)
	}
	r.ok("GET", c+"/seats", m8CToken, nil, &placed)
	if len(placed.Seats) != 0 || placed.Seats == nil {
		t.Fatalf("host_c holds nothing: %+v", placed)
	}

	// activity from the seat's host; none from a host with no seat
	r.ok("POST", b+"/activity", m8BToken, contract.SeatActivityRequest{TaskID: task, SeatID: "verifier", Kind: "note", Summary: "reading the diff"}, nil)
	r.refused("POST", c+"/activity", m8CToken, contract.SeatActivityRequest{TaskID: task, SeatID: "verifier", Kind: "note", Summary: "forged"}, 403, "denied", "no_seat_on_task")

	// reviews: only the seat's host records; only the home host reads
	verdict := contract.ReviewVerdictRequest{TaskID: task, LeaseEpoch: 1, CommitSHA: "sha1", SeatID: "verifier", DriverID: m8Driver, Model: "m-1", Verdict: contract.VerdictClean, Summary: "fine"}
	r.refused("POST", c+"/reviews", m8CToken, verdict, 403, "denied", "no_review_seat")
	r.refused("POST", local+"/reviews", m8LocalToken, verdict, 403, "denied", "no_review_seat")
	r.refused("POST", local+"/complete", m8LocalToken, contract.CompleteTaskRequest{TaskID: task, LeaseEpoch: 1}, 409, "conflict", contract.CodeEvidenceFloorUnsatisfied)
	r.ok("POST", b+"/reviews", m8BToken, verdict, nil)
	var revs contract.ReviewVerdictsResponse
	r.ok("GET", local+"/tasks/"+task+"/reviews?epoch=1&commit=sha1", m8LocalToken, nil, &revs)
	if len(revs.Reviews) != 1 || revs.Reviews[0].Verdict != contract.VerdictClean || revs.Reviews[0].SeatID != "verifier" || revs.Reviews[0].CommitSHA != "sha1" {
		t.Fatalf("reviews: %+v", revs)
	}
	r.ok("GET", local+"/tasks/"+task+"/reviews?epoch=1&commit=other", m8LocalToken, nil, &revs)
	if len(revs.Reviews) != 0 || revs.Reviews == nil {
		t.Fatalf("%+v", revs)
	}
	r.refused("GET", b+"/tasks/"+task+"/reviews?epoch=1&commit=sha1", m8BToken, nil, 403, "denied", "fence_wrong_host")
	r.refused("GET", local+"/tasks/"+task+"/reviews?commit=sha1", m8LocalToken, nil, 400, "invalid", "bad_epoch")
	r.refused("GET", local+"/tasks/"+task+"/reviews?epoch=x&commit=sha1", m8LocalToken, nil, 400, "invalid", "bad_epoch")
	r.refused("GET", local+"/tasks/"+task+"/reviews?epoch=1", m8LocalToken, nil, 400, "invalid", "missing_fields")

	// release: another host may not, the holder may
	r.refused("POST", c+"/seats/"+slot.SlotID+"/release", m8CToken, nil, 403, "denied", "slot_not_owned")
	r.refused("POST", c+"/seats/slot_nope/release", m8CToken, nil, 404, "not_found", "unknown_slot")
	var ack contract.AckResponse
	r.ok("POST", b+"/seats/"+slot.SlotID+"/release", m8BToken, nil, &ack)
	if !ack.Recorded || r.env.Count(`SELECT COUNT(*) FROM seat_slots WHERE slot_id=? AND state='released'`, slot.SlotID) != 1 {
		t.Fatal("slot not released")
	}

	// release by name: the home host frees a seat of its task without its slot id; another host may not
	var byName contract.SeatSlot
	r.ok("POST", local+"/seats/dispatch", m8LocalToken, contract.SeatDispatchRequest{TaskID: task, SeatID: "verifier", DriverID: m8Driver, SnapshotRef: "sha1", AvoidHostID: "host_local"}, &byName)
	named := "/tasks/" + task + "/seats/verifier/release"
	r.refused("POST", c+named, m8CToken, nil, 403, "denied", "slot_not_owned")
	r.ok("POST", local+named, m8LocalToken, nil, &ack)
	if !ack.Recorded || r.env.Count(`SELECT COUNT(*) FROM seat_slots WHERE slot_id=? AND state='released'`, byName.SlotID) != 1 {
		t.Fatal("seat not released by name")
	}
	r.ok("POST", local+named, m8LocalToken, nil, &ack) // already free: a no-op
	// complete: driven by the ledger's verdicts
	r.ok("POST", local+"/complete", m8LocalToken, contract.CompleteTaskRequest{TaskID: task, LeaseEpoch: 1}, nil)
	if got := r.env.Str(`SELECT status FROM tasks WHERE task_id=?`, task); got != "done" {
		t.Fatalf("task is %s", got)
	}

	// release-read-only reclaims what a restarted runner leaked
	r.ok("POST", local+"/seats/dispatch", m8LocalToken, contract.SeatDispatchRequest{TaskID: asmTask, SeatID: "leak", DriverID: m8Driver, SnapshotRef: "head", AvoidHostID: "host_local"}, &slot)
	var rel contract.ReleaseSeatsResponse
	r.ok("POST", "/v1/hosts/"+slot.HostID+"/seats/release-read-only", tokenOf(slot.HostID), nil, &rel)
	if rel.Released != 1 {
		t.Fatalf("release-read-only: %+v", rel)
	}

	// funnel
	var asm contract.Assumption
	r.ok("POST", local+"/assumptions", m8LocalToken, contract.AssumptionInput{TaskID: asmTask, LeaseEpoch: 1, DedupKey: "k1", Text: "use snake_case"}, &asm)
	if !strings.HasPrefix(asm.ID, "asm_") || asm.Status != contract.AssumptionOpen {
		t.Fatalf("assumption: %+v", asm)
	}
	var again contract.Assumption
	r.ok("POST", local+"/assumptions", m8LocalToken, contract.AssumptionInput{TaskID: asmTask, LeaseEpoch: 1, DedupKey: "k1", Text: "use snake_case"}, &again)
	if again.ID != asm.ID {
		t.Fatalf("replay: %+v vs %+v", again, asm)
	}
	r.refused("POST", b+"/assumptions", m8BToken, contract.AssumptionInput{TaskID: asmTask, LeaseEpoch: 1, DedupKey: "k2", Text: "x"}, 403, "denied", "fence_wrong_host")
	var dec contract.HostDecisionResponse
	r.ok("POST", local+"/decisions", m8LocalToken, contract.HostDecisionInput{TaskID: asmTask, LeaseEpoch: 1, DedupKey: "d1", Summary: "snake or camel?", Evidence: []string{"api/dto.go:12"},
		Choices: []contract.Choice{{ChoiceID: "snake", Label: "snake_case"}, {ChoiceID: "camel", Label: "camelCase"}}, DefaultChoiceID: "snake", CostOfWaiting: "parked"}, &dec)
	if !strings.HasPrefix(dec.DecisionID, "dec_") || dec.Status != "open" || dec.Revision != 1 {
		t.Fatalf("decision: %+v", dec)
	}

	// failures and escalations
	var fail contract.CycleFailureResponse
	cf := contract.CycleFailureRequest{TaskID: loop, LeaseEpoch: 1, Phase: "verify", FamilyKey: "same", Summary: "boom"}
	r.ok("POST", local+"/failures", m8LocalToken, cf, &fail)
	if fail.Escalated {
		t.Fatalf("%+v", fail)
	}
	r.ok("POST", local+"/failures", m8LocalToken, cf, &fail)
	if !fail.Escalated || fail.DecisionID == "" {
		t.Fatalf("the breaker must trip on the second failure of a family: %+v", fail)
	}
	r.ok("POST", local+"/failures", m8LocalToken, contract.CycleFailureRequest{TaskID: exh, LeaseEpoch: 1, Phase: "verify", FamilyKey: "a", Summary: "x"}, &fail)
	r.ok("POST", local+"/failures", m8LocalToken, contract.CycleFailureRequest{TaskID: exh, LeaseEpoch: 1, Phase: "verify", FamilyKey: "b", Summary: "y"}, &fail)
	var esc contract.EscalationResponse
	r.ok("POST", local+"/escalations", m8LocalToken, contract.EscalationRequest{TaskID: exh, LeaseEpoch: 1, Attempts: 2, Summary: "alternating"}, &esc)
	if esc.DecisionID == "" {
		t.Fatalf("escalation: %+v", esc)
	}
	r.refused("POST", b+"/failures", m8BToken, contract.CycleFailureRequest{TaskID: exh, LeaseEpoch: 1, Phase: "verify", FamilyKey: "z", Summary: "x"}, 403, "denied", "fence_wrong_host")
}

// tokenOf maps a hostId to its test token.
func tokenOf(hostID string) string {
	return map[string]string{"host_local": m8LocalToken, "host_b": m8BToken, "host_c": m8CToken}[hostID]
}

// ---- (b) credential separation -------------------------------------------------

type m8Route struct {
	method, path string
	body         any
}

// every host-runner route under /v1/hosts/{hostId}/..., for host id h.
func m8HostRoutes(h string) []m8Route {
	p := "/v1/hosts/" + h
	return []m8Route{
		{"POST", p + "/heartbeat", contract.HostHeartbeat{}},
		{"POST", p + "/stop-confirmations", contract.StopConfirmation{TaskID: "t", LeaseEpoch: 1}},
		{"POST", p + "/checkpoints", contract.CheckpointReport{TaskID: "t", LeaseEpoch: 1}},
		{"GET", p + "/runnable", nil},
		{"GET", p + "/seats", nil},
		{"POST", p + "/seats/dispatch", contract.SeatDispatchRequest{TaskID: "t", SeatID: "s", DriverID: "d", SnapshotRef: "x"}},
		{"POST", p + "/seats/release-read-only", nil},
		{"POST", p + "/seats/slot_x/release", nil},
		{"POST", p + "/tasks/t/seats/s/release", nil},
		{"POST", p + "/seats/admit", contract.SeatAdmitRequest{TaskID: "t", DriverID: "d"}},
		{"POST", p + "/lead/acquire", contract.LeadAcquireRequest{TaskID: "t", LeaseEpoch: 1}},
		{"POST", p + "/activity", contract.SeatActivityRequest{TaskID: "t", SeatID: "s", Kind: "note"}},
		{"POST", p + "/facts", contract.CompletionFactsRequest{TaskID: "t", LeaseEpoch: 1}},
		{"POST", p + "/failures", contract.CycleFailureRequest{TaskID: "t", LeaseEpoch: 1, FamilyKey: "f"}},
		{"POST", p + "/escalations", contract.EscalationRequest{TaskID: "t", LeaseEpoch: 1, Attempts: 1}},
		{"POST", p + "/complete", contract.CompleteTaskRequest{TaskID: "t", LeaseEpoch: 1}},
		{"POST", p + "/reviews", contract.ReviewVerdictRequest{TaskID: "t", LeaseEpoch: 1, CommitSHA: "c", SeatID: "s", Verdict: contract.VerdictClean}},
		{"GET", p + "/tasks/t/reviews?epoch=1&commit=c", nil},
		{"POST", p + "/assumptions", contract.AssumptionInput{TaskID: "t", DedupKey: "k", Text: "x"}},
		{"POST", p + "/decisions", contract.HostDecisionInput{TaskID: "t", DedupKey: "k", Summary: "s"}},
		{"GET", p + "/routing", nil},
		{"GET", p + "/policy", nil},
	}
}

func TestM8HostRoutesKeepTheThreeCredentialClassesApart(t *testing.T) {
	r := newM8Rig(t)
	r.registerRemote("host_b", m8BToken, 4)
	routes := m8HostRoutes("host_local")
	if len(routes) < 20 {
		t.Fatalf("route table lost entries: %d", len(routes))
	}
	for _, rt := range routes {
		name := rt.method + " " + rt.path
		// Operator and connector credentials are valid, but for another surface.
		r.refused(rt.method, rt.path, aliceToken, rt.body, 403, "denied", "wrong_credential_type")
		r.refused(rt.method, rt.path, leadToken, rt.body, 403, "denied", "wrong_credential_type")
		r.refused(rt.method, rt.path, connAToken, rt.body, 403, "denied", "wrong_credential_type")
		// A token bound to host_b cannot speak for host_local.
		r.refused(rt.method, rt.path, m8BToken, rt.body, 403, "denied", "host_not_bound")
		// No token, a malformed one and an unknown one are 401, never a fall-through.
		if status, _ := r.call(rt.method, rt.path, "", rt.body, nil); status != 401 {
			t.Fatalf("%s without a token: %d", name, status)
		}
		r.refused(rt.method, rt.path, "not-a-token", rt.body, 401, "unauthenticated", "invalid_token")
		// ...and the host_local token is not refused by the credential layer.
		if status, e := r.call(rt.method, rt.path, m8LocalToken, rt.body, nil); status == 401 || e.Error.Code == "wrong_credential_type" || e.Error.Code == "host_not_bound" {
			t.Fatalf("%s: the bound host token was refused by the credential layer: %d %+v", name, status, e.Error)
		}
	}
	// A refused credential changed nothing.
	if n := r.env.Count(`SELECT COUNT(*) FROM events WHERE surface='host' AND outcome IN ('ok')`); n != 1 { // the one host.reconnected of host_b's first beat
		t.Fatalf("%d host events", n)
	}
}

func TestM8HostTokenIsRefusedOnEveryOtherSurface(t *testing.T) {
	r := newM8Rig(t)
	reg := contract.RegisterHostRequest{HostID: "host_x", QuotaLimit: 100, OpenTasksLimit: 100}
	for _, rt := range []m8Route{
		{"POST", "/v1/hosts", reg},
		{"POST", "/v1/hosts/host_local/commands", map[string]any{"command": "drain"}},
		{"POST", "/v1/tasks/t/commands", map[string]any{"command": "pause"}},
		{"GET", "/v1/view", nil},
		{"GET", "/v1/view/events", nil},
		{"GET", "/v1/config/policy", nil},
		{"PUT", "/v1/config/policy", map[string]any{"expectedConfigRev": 0, "config": map[string]any{"hostQuotas": []any{map[string]any{"hostId": "host_local", "limit": 9999}}, "blastRadiusRules": []any{}}}},
		{"POST", "/v1/decisions/d/resolve", map[string]any{"expectedDecisionRevision": 1, "choiceId": "c"}},
		{"GET", "/v1/tasks/t/tail", nil},
		{"POST", "/v1/ingress/signals", map[string]any{}},
		{"POST", "/v1/outbound/claim", map[string]any{}},
	} {
		r.refused(rt.method, rt.path, m8LocalToken, rt.body, 403, "denied", "wrong_credential_type")
	}
	if r.env.Count(`SELECT COUNT(*) FROM hosts WHERE host_id='host_x'`) != 0 {
		t.Fatal("a host token registered a host")
	}
	if got := r.env.Count(`SELECT quota_limit FROM hosts WHERE host_id='host_local'`); got != 4 {
		t.Fatalf("a host token changed its own quota to %d", got)
	}
}

func TestM8RegisterHostIsOperatorOnly(t *testing.T) {
	r := newM8Rig(t)
	reg := contract.RegisterHostRequest{HostID: "host_b", Label: "b", QuotaLimit: 2, OpenTasksLimit: 3}
	r.refused("POST", "/v1/hosts", m8BToken, reg, 403, "denied", "wrong_credential_type")
	r.refused("POST", "/v1/hosts", connAToken, reg, 403, "denied", "wrong_credential_type")
	if status, _ := r.call("POST", "/v1/hosts", "", reg, nil); status != 401 {
		t.Fatal(status)
	}
	// An Operator token whose principal is a service principal: the ledger says no.
	r.refused("POST", "/v1/hosts", leadToken, reg, 403, "denied", "human_principal_required")
	if r.env.Count(`SELECT COUNT(*) FROM hosts WHERE host_id='host_b'`) != 0 {
		t.Fatal("a refused registration created a host")
	}
	var out contract.RegisterHostResponse
	r.ok("POST", "/v1/hosts", aliceToken, reg, &out)
	if out.HostID != "host_b" || out.QuotaLimit != 2 || out.OpenTasksLimit != 3 {
		t.Fatalf("%+v", out)
	}
	if caps := r.env.Str(`SELECT capabilities FROM hosts WHERE host_id='host_b'`); caps != "{}" {
		t.Fatalf("a registered host starts with no capabilities, got %s", caps)
	}
	r.refused("POST", "/v1/hosts", aliceToken, reg, 409, "conflict", "host_exists")
	r.refused("POST", "/v1/hosts", aliceToken, contract.RegisterHostRequest{HostID: "bad id"}, 400, "invalid", "bad_host_id")
	r.refused("POST", "/v1/hosts", aliceToken, map[string]any{"hostId": "h", "quota": 1}, 400, "invalid", "invalid_json")

	// Registered, but silent: the host's first heartbeat is what advertises capabilities and brings it online.
	var ack contract.HostHeartbeatAck
	r.ok("POST", "/v1/hosts/host_b/heartbeat", m8BToken, contract.HostHeartbeat{Capabilities: map[string][]string{m8Driver: {"enforce_read_only"}}}, &ack)
	if !ack.Accepted || ack.Status != contract.HostOnline {
		t.Fatalf("%+v", ack)
	}
	if caps := r.env.Str(`SELECT capabilities FROM hosts WHERE host_id='host_b'`); !strings.Contains(caps, "enforce_read_only") {
		t.Fatal(caps)
	}
}

// ---- (c) errors keep {kind, code, message} -------------------------------------

func TestM8ErrorsKeepKindCodeMessageForClientReconstruction(t *testing.T) {
	r := newM8Rig(t)
	task := r.env.Task("M8-E")
	r.registerRemote("host_b", m8BToken, 4)
	cases := []struct {
		name         string
		method, path string
		token        string
		body         any
		status       int
		kind         contract.ErrorKind
		code         string
	}{
		{"invalid body", "POST", "/v1/hosts/host_local/complete", m8LocalToken, map[string]any{"taskId": task, "bogus": 1}, 400, contract.ErrInvalid, "invalid_json"},
		{"core invalid", "POST", "/v1/hosts/host_local/escalations", m8LocalToken, contract.EscalationRequest{TaskID: task, LeaseEpoch: 1, Attempts: 0}, 400, contract.ErrInvalid, "bad_attempts"},
		{"denied", "POST", "/v1/hosts/host_b/seats/dispatch", m8BToken, contract.SeatDispatchRequest{TaskID: task, SeatID: "s", DriverID: m8Driver, SnapshotRef: "x"}, 403, contract.ErrDenied, "fence_wrong_host"},
		{"conflict", "POST", "/v1/hosts/host_local/complete", m8LocalToken, contract.CompleteTaskRequest{TaskID: task, LeaseEpoch: 7}, 409, contract.ErrConflict, "fence_stale_epoch"},
		{"conflict codes are stable constants", "POST", "/v1/hosts/host_local/complete", m8LocalToken, contract.CompleteTaskRequest{TaskID: task, LeaseEpoch: 1}, 409, contract.ErrConflict, contract.CodeFactsRequired},
		{"not found", "POST", "/v1/hosts/host_local/seats/slot_nope/release", m8LocalToken, nil, 404, contract.ErrNotFound, "unknown_slot"},
		{"unauthenticated", "GET", "/v1/hosts/host_local/runnable", "nope", nil, 401, contract.ErrUnauthenticated, "invalid_token"},
	}
	for _, c := range cases {
		status, _, raw := doJSON(t, c.method, r.base+c.path, c.token, c.body)
		if status != c.status {
			t.Fatalf("%s: status %d %s", c.name, status, raw)
		}
		var env contract.ErrorEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if env.Error.Kind != c.kind || env.Error.Code != c.code || env.Error.Message == "" {
			t.Fatalf("%s: %+v", c.name, env.Error)
		}
		// The wire shape is exactly {error:{kind,code,message}}: nothing else for a client to guess at.
		var shape map[string]map[string]json.RawMessage
		if err := json.Unmarshal(raw, &shape); err != nil || len(shape) != 1 || len(shape["error"]) != 3 {
			t.Fatalf("%s: shape %s", c.name, raw)
		}
		// A client rebuilds the failure as a CoreError and can branch on Kind and Code.
		var err error = &env.Error
		if want := fmt.Sprintf("%s: %s: %s", c.kind, c.code, env.Error.Message); err.Error() != want {
			t.Fatalf("%s: %q", c.name, err.Error())
		}
	}
	// Core's own kinds and the contract's strings are one vocabulary.
	for k, want := range map[core.Kind]contract.ErrorKind{core.KindInvalid: contract.ErrInvalid, core.KindDenied: contract.ErrDenied, core.KindConflict: contract.ErrConflict, core.KindNotFound: contract.ErrNotFound} {
		if contract.ErrorKind(k.String()) != want {
			t.Fatalf("%v: %s != %s", k, k, want)
		}
	}
}
