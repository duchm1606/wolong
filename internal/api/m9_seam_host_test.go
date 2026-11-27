package api_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/runner"
	"github.com/duchoang/wolong/internal/runner/inproc"
)

// Milestone 9 seam: POST /v1/hosts/{hostId}/blocked and /usage, and the optional
// delivery on /complete, over real HTTP against a real Core, with the host
// credential rules of every other host route. The same calls are then made
// through both runner.CoreClient implementations (the HTTP one across the wire,
// the in-process one beside Core) to show a runner cannot tell them apart.

func m9Blocked(task string, epoch int) contract.EscalateBlockedRequest {
	return contract.EscalateBlockedRequest{TaskID: task, LeaseEpoch: epoch, Summary: "the reviewer could not be reached", ErrorExcerpt: "dial tcp 10.0.0.7:443: connect: connection refused"}
}

func m9Usage(task, seat, key string) contract.RecordSeatUsageRequest {
	cost := 0.42
	return contract.RecordSeatUsageRequest{TaskID: task, LeaseEpoch: 1, SeatID: seat, Role: "builder", DriverID: m8Driver, Model: "model-x", DedupKey: key,
		InputTokens: 1200, OutputTokens: 300, CostUSD: &cost, UsageSource: contract.UsageReported, DurationMS: 900}
}

// The new routes keep the credential classes apart exactly like the others: an
// Operator or connector credential is the wrong type, a token bound to another
// host cannot speak for this one, and no or an unknown token is a 401.
func TestM9HostRoutesKeepTheCredentialClassesApart(t *testing.T) {
	r := newM8Rig(t)
	r.registerRemote("host_b", m8BToken, 4)
	p := "/v1/hosts/host_local"
	for _, rt := range []m8Route{
		{"POST", p + "/blocked", m9Blocked("t", 1)},
		{"POST", p + "/usage", m9Usage("t", "lead", "k")},
		{"POST", p + "/complete", contract.CompleteTaskRequest{TaskID: "t", LeaseEpoch: 1, Delivery: &contract.Delivery{Mode: "branch", Status: "delivered"}}},
	} {
		name := rt.method + " " + rt.path
		r.refused(rt.method, rt.path, aliceToken, rt.body, 403, "denied", "wrong_credential_type")
		r.refused(rt.method, rt.path, leadToken, rt.body, 403, "denied", "wrong_credential_type")
		r.refused(rt.method, rt.path, connAToken, rt.body, 403, "denied", "wrong_credential_type")
		r.refused(rt.method, rt.path, m8BToken, rt.body, 403, "denied", "host_not_bound")
		if status, _ := r.call(rt.method, rt.path, "", rt.body, nil); status != 401 {
			t.Fatalf("%s without a token: %d", name, status)
		}
		r.refused(rt.method, rt.path, "not-a-token", rt.body, 401, "unauthenticated", "invalid_token")
		if status, e := r.call(rt.method, rt.path, m8LocalToken, rt.body, nil); status == 401 || e.Error.Code == "wrong_credential_type" || e.Error.Code == "host_not_bound" {
			t.Fatalf("%s: the bound host token was refused by the credential layer: %d %+v", name, status, e.Error)
		}
	}
	// A refused credential changed nothing.
	if n := r.env.Count(`SELECT COUNT(*) FROM decisions`) + r.env.Count(`SELECT COUNT(*) FROM seat_usage`); n != 0 {
		t.Fatalf("%d rows written by refused calls", n)
	}
}

func TestM9BlockedOverHTTP(t *testing.T) {
	r := newM8Rig(t)
	id := r.env.Task("M9-B1")
	r.registerRemote("host_b", m8BToken, 4)
	local, b := "/v1/hosts/host_local", "/v1/hosts/host_b"
	untouched := func() {
		t.Helper()
		if st := r.env.Str(`SELECT status FROM tasks WHERE task_id=?`, id); st != "active" || r.env.Count(`SELECT COUNT(*) FROM decisions WHERE task_id=?`, id) != 0 {
			t.Fatalf("a refused escalation changed the task: %s", st)
		}
	}

	noExcerpt := m9Blocked(id, 1)
	noExcerpt.ErrorExcerpt = ""
	r.refused("POST", local+"/blocked", m8LocalToken, noExcerpt, 400, "invalid", "missing_error_excerpt")
	r.refused("POST", local+"/blocked", m8LocalToken, m9Blocked(id, 2), 409, "conflict", "fence_stale_epoch")
	r.refused("POST", b+"/blocked", m8BToken, m9Blocked(id, 1), 403, "denied", "fence_wrong_host")
	r.refused("POST", local+"/blocked", m8LocalToken, m9Blocked("task_nope", 1), 404, "not_found", "unknown_task")
	untouched()

	var resp contract.EscalateBlockedResponse
	r.ok("POST", local+"/blocked", m8LocalToken, m9Blocked(id, 1), &resp)
	if resp.DecisionID == "" {
		t.Fatalf("%+v", resp)
	}
	if st := r.env.Str(`SELECT status FROM tasks WHERE task_id=?`, id); st != "parked_blocked" {
		t.Fatalf("status %s", st)
	}
	if k := r.env.Str(`SELECT escalation_kind FROM decisions WHERE decision_id=?`, resp.DecisionID); k != "blocked" {
		t.Fatalf("kind %s", k)
	}
	if ev := r.env.Str(`SELECT r.evidence FROM decision_revisions r WHERE r.decision_id=?`, resp.DecisionID); !strings.Contains(ev, "connection refused") {
		t.Fatalf("evidence %s", ev)
	}
	if r.env.Count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND state='active'`, id) != 0 {
		t.Fatal("the blocked task still holds compute")
	}
	// An unknown body field is refused by the strict decoder, not ignored.
	r.refused("POST", local+"/blocked", m8LocalToken, map[string]any{"taskId": id, "leaseEpoch": 1, "summary": "s", "errorExcerpt": "e", "severity": "high"}, 400, "invalid", "invalid_json")
}

func TestM9UsageOverHTTP(t *testing.T) {
	r := newM8Rig(t)
	r.setReviewPolicy()
	id := r.env.Task("M9-U1")
	r.registerRemote("host_b", m8BToken, 4)
	r.registerRemote("host_c", m8CToken, 4)
	local, b, c := "/v1/hosts/host_local", "/v1/hosts/host_b", "/v1/hosts/host_c"
	// host_b runs a read-only seat of the task.
	r.ok("POST", local+"/facts", m8LocalToken, contract.CompletionFactsRequest{TaskID: id, LeaseEpoch: 1, Facts: contract.CompletionFacts{CommitSHA: "sha1", ChangedPaths: []string{"a.go"}}}, nil)
	var slot contract.SeatSlot
	r.ok("POST", local+"/seats/dispatch", m8LocalToken, contract.SeatDispatchRequest{TaskID: id, SeatID: "verifier", DriverID: m8Driver, SnapshotRef: "sha1", Role: "verifier", Model: "model-x",
		ReviewIndex: 1, ReviewTotal: 1, LeaseEpoch: 1, BaseCommit: "base0", AvoidHostID: "host_local"}, &slot)
	if slot.HostID != "host_b" {
		t.Fatalf("fixture: %+v", slot)
	}

	var resp contract.RecordSeatUsageResponse
	r.ok("POST", local+"/usage", m8LocalToken, m9Usage(id, "lead", "k-lead"), &resp)
	if !resp.Recorded || resp.Duplicate {
		t.Fatalf("%+v", resp)
	}
	r.ok("POST", local+"/usage", m8LocalToken, m9Usage(id, "lead", "k-lead"), &resp) // a retry
	if resp.Recorded || !resp.Duplicate || r.env.Count(`SELECT COUNT(*) FROM seat_usage`) != 1 {
		t.Fatalf("a retry must be a no-op: %+v", resp)
	}
	// Unavailable usage over the wire stays absent: no cost, no tokens.
	unavailable := contract.RecordSeatUsageRequest{TaskID: id, LeaseEpoch: 1, SeatID: "verifier", DedupKey: "k-ver", UsageSource: contract.UsageUnavailable}
	r.ok("POST", b+"/usage", m8BToken, unavailable, &resp)
	if !resp.Recorded {
		t.Fatalf("%+v", resp)
	}
	if n := r.env.Count(`SELECT COUNT(*) FROM seat_usage WHERE dedup_key='k-ver' AND cost_usd IS NULL AND usage_source='unavailable' AND host_id='host_b'`); n != 1 {
		t.Fatal("unavailable usage was not stored as absent")
	}
	if n := r.env.Count(`SELECT COUNT(*) FROM seat_usage WHERE dedup_key='k-lead' AND cost_usd=0.42 AND host_id='host_local'`); n != 1 {
		t.Fatal("reported usage lost its cost")
	}

	// Refusals: shape, and who ran what.
	bad := m9Usage(id, "lead", "k-bad")
	bad.UsageSource = "guessed"
	r.refused("POST", local+"/usage", m8LocalToken, bad, 400, "invalid", "bad_usage_source")
	inconsistent := unavailable
	inconsistent.DedupKey, inconsistent.InputTokens = "k-bad", 10
	r.refused("POST", b+"/usage", m8BToken, inconsistent, 400, "invalid", "bad_usage")
	r.refused("POST", c+"/usage", m8CToken, m9Usage(id, "verifier", "k-c"), 403, "denied", "no_seat_on_task")
	r.refused("POST", b+"/usage", m8BToken, m9Usage(id, "lead", "k-b"), 403, "denied", "no_seat_on_task")
	r.refused("POST", local+"/usage", m8LocalToken, m9Usage("task_nope", "lead", "k-n"), 404, "not_found", "unknown_task")
	if n := r.env.Count(`SELECT COUNT(*) FROM seat_usage`); n != 2 {
		t.Fatalf("%d usage rows; refusals must write none", n)
	}
}

func TestM9CompleteCarriesDeliveryOverHTTP(t *testing.T) {
	r := newM8Rig(t)
	r.setReviewPolicy()
	id := r.env.Task("M9-D1")
	local := "/v1/hosts/host_local"
	r.ok("POST", local+"/facts", m8LocalToken, contract.CompletionFactsRequest{TaskID: id, LeaseEpoch: 1, Facts: contract.CompletionFacts{CommitSHA: "sha1", ChangedPaths: []string{"a.go"}}}, nil)
	r.refused("POST", local+"/complete", m8LocalToken, contract.CompleteTaskRequest{TaskID: id, LeaseEpoch: 1, Delivery: &contract.Delivery{Mode: "branch"}}, 400, "invalid", "bad_delivery")
	r.refused("POST", local+"/complete", m8LocalToken, contract.CompleteTaskRequest{TaskID: id, LeaseEpoch: 1, Delivery: &contract.Delivery{Mode: "branch", TargetBranch: "main", CommitSHA: "sha1", Status: "delivered"}}, 409, "conflict", "evidence_floor_unsatisfied")
	if err := r.env.E.RecordReviewVerdict(bg, id, 1, "sha1", "verifier", m8Driver, "model-x", contract.VerdictClean, "ok"); err != nil {
		t.Fatal(err)
	}
	r.ok("POST", local+"/complete", m8LocalToken, contract.CompleteTaskRequest{TaskID: id, LeaseEpoch: 1, Delivery: &contract.Delivery{Mode: "branch", TargetBranch: "main", CommitSHA: "sha1", Status: "delivered"}}, nil)
	if d := r.env.Str(`SELECT detail FROM events WHERE task_id=? AND kind='task.completed'`, id); !strings.Contains(d, `"targetBranch":"main"`) || !strings.Contains(d, `"status":"delivered"`) {
		t.Fatalf("detail %s", d)
	}
	// The request without a delivery is the request of before.
	id2 := r.env.Task("M9-D2")
	r.ok("POST", local+"/facts", m8LocalToken, contract.CompletionFactsRequest{TaskID: id2, LeaseEpoch: 1, Facts: contract.CompletionFacts{CommitSHA: "sha2", ChangedPaths: []string{"a.go"}}}, nil)
	if err := r.env.E.RecordReviewVerdict(bg, id2, 1, "sha2", "verifier", m8Driver, "model-x", contract.VerdictClean, "ok"); err != nil {
		t.Fatal(err)
	}
	r.ok("POST", local+"/complete", m8LocalToken, map[string]any{"taskId": id2, "leaseEpoch": 1}, nil)
	if r.env.Str(`SELECT status FROM tasks WHERE task_id=?`, id2) != "done" {
		t.Fatal("the task did not complete")
	}
}

// Both runner.CoreClient implementations answer the three seam calls alike: the
// same successes, and a *contract.CoreError with the same kind and code for every refusal.
func TestM9RunnerClientsAgree(t *testing.T) {
	r := newM8Rig(t)
	r.setReviewPolicy()
	httpc, err := runner.NewHTTPClient(r.base, "host_local", m8LocalToken)
	if err != nil {
		t.Fatal(err)
	}
	clients := map[string]runner.CoreClient{"http": httpc, "inproc": inproc.New(r.env.E, "host_local")}

	wantCore := func(name string, err error, kind contract.ErrorKind, code string) {
		t.Helper()
		var ce *contract.CoreError
		if !errors.As(err, &ce) || ce.Kind != kind || ce.Code != code {
			t.Fatalf("%s: got %v, want %s/%s", name, err, kind, code)
		}
	}
	for name, c := range clients {
		ctx := context.Background()
		blocked, usage, done := r.env.Task("M9-C-"+name+"-1"), r.env.Task("M9-C-"+name+"-2"), r.env.Task("M9-C-"+name+"-3")

		// EscalateBlocked
		_, err := c.EscalateBlocked(ctx, contract.EscalateBlockedRequest{TaskID: blocked, LeaseEpoch: 1, Summary: "s", ErrorExcerpt: " "})
		wantCore(name+" no excerpt", err, contract.ErrInvalid, "missing_error_excerpt")
		_, err = c.EscalateBlocked(ctx, m9Blocked(blocked, 7))
		wantCore(name+" stale epoch", err, contract.ErrConflict, "fence_stale_epoch")
		id, err := c.EscalateBlocked(ctx, m9Blocked(blocked, 1))
		if err != nil || id == "" || r.env.Str(`SELECT escalation_kind FROM decisions WHERE decision_id=?`, id) != "blocked" {
			t.Fatalf("%s: %q %v", name, id, err)
		}

		// RecordSeatUsage
		resp, err := c.RecordSeatUsage(ctx, m9Usage(usage, "lead", "k-"+name))
		if err != nil || !resp.Recorded || resp.Duplicate {
			t.Fatalf("%s: %+v %v", name, resp, err)
		}
		resp, err = c.RecordSeatUsage(ctx, m9Usage(usage, "lead", "k-"+name))
		if err != nil || resp.Recorded || !resp.Duplicate {
			t.Fatalf("%s repeat: %+v %v", name, resp, err)
		}
		_, err = c.RecordSeatUsage(ctx, contract.RecordSeatUsageRequest{TaskID: usage, SeatID: "lead", DedupKey: "k2-" + name, UsageSource: contract.UsageUnavailable, InputTokens: 3})
		wantCore(name+" unavailable with figures", err, contract.ErrInvalid, "bad_usage")
		_, err = c.RecordSeatUsage(ctx, m9Usage("task_nope", "lead", "k3-"+name))
		wantCore(name+" unknown task", err, contract.ErrNotFound, "unknown_task")

		// CompleteTaskDelivered
		if _, err := c.RecordCompletionFacts(ctx, 1, done, contract.CompletionFacts{CommitSHA: "sha-" + name, ChangedPaths: []string{"a.go"}}); err != nil {
			t.Fatal(err)
		}
		d := &contract.Delivery{Mode: "branch", TargetBranch: "main", CommitSHA: "sha-" + name, Status: "delivered"}
		wantCore(name+" floor", c.CompleteTaskDelivered(ctx, contract.CompleteTaskRequest{TaskID: done, LeaseEpoch: 1, Delivery: d}), contract.ErrConflict, "evidence_floor_unsatisfied")
		wantCore(name+" bad delivery", c.CompleteTaskDelivered(ctx, contract.CompleteTaskRequest{TaskID: done, LeaseEpoch: 1, Delivery: &contract.Delivery{Mode: "x"}}), contract.ErrInvalid, "bad_delivery")
		if err := r.env.E.RecordReviewVerdict(ctx, done, 1, "sha-"+name, "verifier", m8Driver, "model-x", contract.VerdictClean, "ok"); err != nil {
			t.Fatal(err)
		}
		if err := c.CompleteTaskDelivered(ctx, contract.CompleteTaskRequest{TaskID: done, LeaseEpoch: 1, Delivery: d}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if r.env.Str(`SELECT status FROM tasks WHERE task_id=?`, done) != "done" || !strings.Contains(r.env.Str(`SELECT detail FROM events WHERE task_id=? AND kind='task.completed'`, done), `"delivery"`) {
			t.Fatalf("%s: the delivery was not recorded with the acceptance", name)
		}
	}
}
