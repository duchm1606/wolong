package api_test

import (
	"net/http"
	"testing"

	"github.com/duchoang/wolong/internal/contract"
)

// Milestone 12a: the Lead surface (/v1/lead/*) and the squad host routes, over
// real HTTP against a real Core. The Lead presents ONLY its turn-bound
// capability; no other credential class opens these routes, and the capability
// opens no other route.

type squadRig struct {
	*m8Rig
	task string
}

func newSquadRig(t *testing.T) *squadRig {
	t.Helper()
	r := newM8Rig(t)
	r.env.EnableSLP("host_local")
	return &squadRig{m8Rig: r, task: r.env.SLPTask("M12A-1")}
}

func (r *squadRig) claim() *contract.ClaimedTurn {
	r.t.Helper()
	var resp contract.ClaimTurnResponse
	r.ok("POST", "/v1/hosts/host_local/slp/turns/claim", m8LocalToken, nil, &resp)
	return resp.Turn
}

func TestM12aLeadRoutesAcceptOnlyTheLeadCapability(t *testing.T) {
	r := newSquadRig(t)
	lead := r.claim()
	if lead == nil || lead.LeadCapability == nil || lead.Role != "lead" {
		t.Fatalf("%+v", lead)
	}
	cap := lead.LeadCapability.Token
	dispatch := contract.DispatchPeerRequest{OpID: "api-1", Disposition: contract.DispositionScout, Prompt: "look around"}

	routes := []m8Route{
		{"POST", "/v1/lead/dispatch-peer", dispatch},
		{"POST", "/v1/lead/resume-peer", contract.ResumePeerRequest{OpID: "api-2", SeatID: "seat_x", Prompt: "p"}},
		{"POST", "/v1/lead/run-verify", contract.RunVerifyRequest{OpID: "api-3"}},
		{"GET", "/v1/lead/squad", nil},
	}
	for _, rt := range routes {
		name := rt.method + " " + rt.path
		// Operator, the Lead's principal token, connector and host credentials are all the wrong class.
		for _, tok := range []string{aliceToken, leadToken, connAToken, m8LocalToken, m8BToken} {
			r.refused(rt.method, rt.path, tok, rt.body, 403, "denied", "wrong_credential_type")
		}
		if status, _ := r.call(rt.method, rt.path, "", rt.body, nil); status != 401 {
			t.Fatalf("%s without a token: %d", name, status)
		}
		r.refused(rt.method, rt.path, "not-a-token", rt.body, 401, "unauthenticated", "invalid_token")
		r.refused(rt.method, rt.path, "wlc_"+string(make([]byte, 0))+"deadbeef", rt.body, 401, "unauthenticated", "invalid_token")
	}
	if n := r.env.Count(`SELECT COUNT(*) FROM task_seats WHERE role='peer'`); n != 0 {
		t.Fatalf("%d seats written by refused calls", n)
	}

	// The capability works...
	var d contract.DispatchPeerResponse
	r.ok("POST", "/v1/lead/dispatch-peer", cap, dispatch, &d)
	var again contract.DispatchPeerResponse
	r.ok("POST", "/v1/lead/dispatch-peer", cap, dispatch, &again)
	if d.SeatID == "" || d != again || r.env.Count(`SELECT COUNT(*) FROM task_seats WHERE role='peer'`) != 1 {
		t.Fatalf("%+v %+v", d, again)
	}
	var squad contract.ListSquadResponse
	r.ok("GET", "/v1/lead/squad", cap, nil, &squad)
	if squad.TaskID != r.task || squad.TurnID != lead.TurnID || len(squad.Seats) != 2 {
		t.Fatalf("%+v", squad)
	}
	r.refused("POST", "/v1/lead/dispatch-peer", cap, contract.DispatchPeerRequest{OpID: "api-1", Disposition: contract.DispositionScout, Prompt: "different"}, 409, "conflict", "op_id_reuse")

	// ...and nothing else: not the host, operator, connector or config surfaces.
	for _, rt := range []m8Route{
		{"POST", "/v1/hosts/host_local/slp/turns/claim", nil},
		{"POST", "/v1/hosts/host_local/heartbeat", contract.HostHeartbeat{}},
		{"GET", "/v1/hosts/host_local/runnable", nil},
		{"POST", "/v1/hosts/host_local/slp/reconcile", nil},
		{"POST", "/v1/tasks/" + r.task + "/commands", map[string]any{"command": "pause"}},
		{"GET", "/v1/view", nil},
		{"GET", "/v1/config/routing", nil},
		{"POST", "/v1/ingress/signals", map[string]any{}},
		{"POST", "/v1/outbound/claim", map[string]any{}},
	} {
		r.refused(rt.method, rt.path, cap, rt.body, 401, "unauthenticated", "invalid_token")
	}
	if st := r.env.Str(`SELECT status FROM tasks WHERE task_id=?`, r.task); st != "active" || r.env.Count(`SELECT COUNT(*) FROM seat_turns WHERE state='interrupted'`) != 0 {
		t.Fatal("a capability call reached a non-Lead surface")
	}
}

func TestM12aRunVerifyBodyCannotCarryCommandsFactsVerdictsOrDone(t *testing.T) {
	r := newSquadRig(t)
	lead := r.claim()
	cap := lead.LeadCapability.Token
	for _, extra := range []map[string]any{
		{"command": "rm -rf /"},
		{"cmd": "make"},
		{"verifyCmd": "true"},
		{"fact": map[string]any{"commitSha": "aaaaaaa1", "verifyExitCode": 0}},
		{"facts": map[string]any{"commitSha": "aaaaaaa1"}},
		{"verdict": "clean"},
		{"done": true},
		{"taskId": "task_other"},
		{"leaseEpoch": 7},
		{"hostId": "host_b"},
		{"turnId": "turn_x"},
	} {
		body := map[string]any{"opId": "rv-1", "candidateSha": "aaaaaaa1"}
		for k, v := range extra {
			body[k] = v
		}
		r.refused("POST", "/v1/lead/run-verify", cap, body, 400, "invalid", "invalid_json")
	}
	// The same holds for the other tools: a body that names identity is refused, not ignored.
	r.refused("POST", "/v1/lead/dispatch-peer", cap, map[string]any{"opId": "d1", "disposition": "scout", "prompt": "p", "taskId": "task_other"}, 400, "invalid", "invalid_json")
	r.refused("POST", "/v1/lead/resume-peer", cap, map[string]any{"opId": "d2", "seatId": "s", "prompt": "p", "leaseEpoch": 9}, 400, "invalid", "invalid_json")
	if r.env.Count(`SELECT COUNT(*) FROM slp_candidate_ops`)+r.env.Count(`SELECT COUNT(*) FROM task_facts`)+r.env.Count(`SELECT COUNT(*) FROM slp_ops`) != 0 {
		t.Fatal("a refused body left a request, a fact or an operation record")
	}
	if st := r.env.Str(`SELECT status FROM tasks WHERE task_id=?`, r.task); st != "active" {
		t.Fatalf("task %s", st)
	}
}

func TestM12aSquadHostRoutesCompleteTheLoopOverHTTP(t *testing.T) {
	r := newSquadRig(t)
	r.registerRemote("host_b", m8BToken, 4)
	hl := "/v1/hosts/host_local"
	lead := r.claim()
	cap := lead.LeadCapability.Token
	var eng contract.DispatchPeerResponse
	r.ok("POST", "/v1/lead/dispatch-peer", cap, contract.DispatchPeerRequest{OpID: "e1", Disposition: contract.DispositionEngineer, Prompt: "implement"}, &eng)

	// Host credentials are bound: host_b cannot drive host_local's squad, and the capability is no host credential.
	r.refused("POST", "/v1/hosts/host_local/slp/turns/claim", m8BToken, nil, 403, "denied", "host_not_bound")
	r.refused("POST", hl+"/slp/turns/claim", aliceToken, nil, 403, "denied", "wrong_credential_type")
	r.refused("POST", hl+"/slp/turns/claim", cap, nil, 401, "unauthenticated", "invalid_token")
	var none contract.ClaimTurnResponse
	r.ok("POST", "/v1/hosts/host_b/slp/turns/claim", m8BToken, nil, &none)
	if none.Turn != nil {
		t.Fatalf("a pipeline-only host started %+v", none.Turn)
	}

	// The Lead's own turn ends; the Engineer starts and hands back a candidate.
	var ack contract.TurnAck
	r.ok("POST", hl+"/slp/turns/"+lead.TurnID+"/complete", m8LocalToken, contract.CompleteTurnRequest{LeaseEpoch: lead.LeaseEpoch, HandbackSummary: "dispatched"}, &ack)
	r.refused("POST", hl+"/slp/turns/"+lead.TurnID+"/complete", m8LocalToken, contract.CompleteTurnRequest{LeaseEpoch: lead.LeaseEpoch, HandbackSummary: "again"}, 409, "conflict", "stale_turn")
	r.refused("GET", "/v1/lead/squad", cap, nil, 403, "denied", "capability_revoked")
	e := r.claim()
	if e == nil || e.SeatID != eng.SeatID || e.ReadOnly {
		t.Fatalf("%+v", e)
	}
	r.refused("POST", hl+"/slp/turns/"+e.TurnID+"/complete", m8LocalToken, contract.CompleteTurnRequest{LeaseEpoch: 2, HandbackSummary: "x"}, 409, "conflict", "fence_stale_epoch")
	r.ok("POST", hl+"/slp/turns/"+e.TurnID+"/complete", m8LocalToken, contract.CompleteTurnRequest{LeaseEpoch: e.LeaseEpoch, HandbackSummary: "done", CandidateSHA: "aaaaaaa1", NativeSessionID: "s1"}, &ack)
	if !ack.WakeQueued || ack.State != contract.TurnCompleted {
		t.Fatalf("%+v", ack)
	}

	// The woken Lead gets a fresh capability and the Engineer's handback.
	lead2 := r.claim()
	if lead2 == nil || lead2.Role != "lead" || len(lead2.Handbacks) != 1 || lead2.Handbacks[0].CandidateSHA != "aaaaaaa1" || lead2.LeadCapability.Token == cap {
		t.Fatalf("%+v", lead2)
	}
	if again := r.claim(); again != nil {
		t.Fatalf("the Lead was woken twice: %+v", again)
	}
	cap2 := lead2.LeadCapability.Token
	var v contract.RunVerifyResponse
	r.ok("POST", "/v1/lead/run-verify", cap2, contract.RunVerifyRequest{OpID: "v1"}, &v)
	var claimed contract.ClaimVerifyResponse
	r.ok("POST", hl+"/slp/verify/claim", m8LocalToken, nil, &claimed)
	if claimed.Request == nil || claimed.Request.RequestID != v.RequestID {
		t.Fatalf("%+v", claimed)
	}
	r.refused("POST", hl+"/slp/verify/"+v.RequestID+"/result", m8BToken, contract.VerifyResultRequest{LeaseEpoch: 2}, 403, "denied", "host_not_bound")
	var res contract.VerifyResultResponse
	r.ok("POST", hl+"/slp/verify/"+v.RequestID+"/result", m8LocalToken, contract.VerifyResultRequest{LeaseEpoch: lead2.LeaseEpoch,
		Facts: contract.CompletionFacts{CommitSHA: "aaaaaaa1", ChangedPaths: []string{"a.go"}, VerifyCmd: "make check"}}, &res)
	if res.State != "passed" {
		t.Fatalf("%+v", res)
	}
	// Reconcile (a host restart) revokes the live Lead capability.
	var rec contract.ReconcileTurnsResponse
	r.ok("POST", hl+"/slp/reconcile", m8LocalToken, nil, &rec)
	if rec.InterruptedTurns != 1 || rec.RevokedCapabilities != 1 {
		t.Fatalf("%+v", rec)
	}
	r.refused("GET", "/v1/lead/squad", cap2, nil, 403, "denied", "capability_revoked")
	if status, _ := r.call("GET", "/v1/lead/squad", cap2, nil, nil); status != http.StatusForbidden {
		t.Fatalf("%d", status)
	}
}
