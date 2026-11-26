package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/api"
	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/view"
)

const (
	hostLocalToken = "test-host-local"
	hostBToken     = "test-host-b"
	hostBothToken  = "test-host-both"
)

// hostRig is a real Core + the real HTTP API with all three credential classes.
// Only host_local is registered, so tasks are homed on it deterministically;
// tests that need a second live host call addHostB after creating their tasks.
type hostRig struct {
	t    *testing.T
	env  *coretest.Env
	base string
}

func newHostRig(t *testing.T) *hostRig {
	t.Helper()
	env := coretest.New(t)
	srv, err := api.NewServer(api.Config{
		Store: env.St, Engine: env.E, Harnesses: env.Reg,
		Tokens:          map[string]string{aliceToken: coretest.Alice, leadToken: coretest.Lead},
		ConnectorTokens: map[string][]string{connAToken: {coretest.ConnA}},
		HostTokens: map[string][]string{
			hostLocalToken: {"host_local"}, hostBToken: {"host_b"}, hostBothToken: {"host_local", "host_b"},
		},
		Now: env.Clk.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return &hostRig{t: t, env: env, base: ts.URL}
}

func (r *hostRig) addHostB() {
	r.t.Helper()
	if err := r.env.E.RegisterHost(bg, "host_b", "b", 4, 8); err != nil {
		r.t.Fatal(err)
	}
}

func (r *hostRig) post(path, token string, body any) (int, errBody, []byte) {
	r.t.Helper()
	status, _, raw := doJSON(r.t, http.MethodPost, r.base+path, token, body)
	var e errBody
	if status >= 400 {
		e = decodeBody[errBody](r.t, raw)
	}
	return status, e, raw
}

func (r *hostRig) row(taskID string) view.Row {
	r.t.Helper()
	status, _, body := doJSON(r.t, http.MethodGet, r.base+"/v1/view", aliceToken, nil)
	if status != http.StatusOK {
		r.t.Fatalf("view status=%d %s", status, body)
	}
	for _, row := range decodeBody[view.Doc](r.t, body).Board.Rows {
		if row.TaskID == taskID {
			return row
		}
	}
	r.t.Fatalf("task %s not in the view", taskID)
	return view.Row{}
}

func (r *hostRig) denials(kind, principal string) int {
	return r.env.Count(`SELECT COUNT(*) FROM events WHERE kind=? AND principal_id=? AND outcome='denied'`, kind+".denied", principal)
}

func wantStatusCode(t *testing.T, what string, status int, e errBody, wantStatus int, wantCode string) {
	t.Helper()
	if status != wantStatus || (wantCode != "" && e.Error.Code != wantCode) {
		t.Fatalf("%s: status=%d code=%q (%s), want %d %q", what, status, e.Error.Code, e.Error.Message, wantStatus, wantCode)
	}
}

func stopStateOf(row view.Row) string {
	if row.StopState == nil {
		return ""
	}
	return *row.StopState
}

func TestNewServerRejectsOverlappingAndUnboundHostTokens(t *testing.T) {
	env := coretest.New(t)
	base := api.Config{Store: env.St, Engine: env.E}
	cases := map[string]func(c *api.Config){
		"host token equal to an Operator token": func(c *api.Config) {
			c.Tokens = map[string]string{"shared": coretest.Alice}
			c.HostTokens = map[string][]string{"shared": {"host_local"}}
		},
		"host token equal to a connector token": func(c *api.Config) {
			c.ConnectorTokens = map[string][]string{"shared": {coretest.ConnA}}
			c.HostTokens = map[string][]string{"shared": {"host_local"}}
		},
		"host token bound to nothing": func(c *api.Config) {
			c.HostTokens = map[string][]string{"lonely": nil}
		},
		"host token bound only to empty hostIds": func(c *api.Config) {
			c.HostTokens = map[string][]string{"lonely": {""}}
		},
	}
	for name, mut := range cases {
		cfg := base
		mut(&cfg)
		if _, err := api.NewServer(cfg); err == nil {
			t.Errorf("%s: NewServer accepted it", name)
		}
	}
	cfg := base
	cfg.Tokens = map[string]string{"op": coretest.Alice}
	cfg.ConnectorTokens = map[string][]string{"conn": {coretest.ConnA}}
	cfg.HostTokens = map[string][]string{"host": {"host_local"}}
	if _, err := api.NewServer(cfg); err != nil {
		t.Fatalf("three disjoint classes rejected: %v", err)
	}
}

// Every credential class is a 403 wrong_credential_type on the routes of the
// other two classes, and nothing it asked for happens; a nonsense or missing
// token is a 401.
func TestThreeWayCredentialSeparation(t *testing.T) {
	r := newHostRig(t)
	task := r.env.Task("SEP-1")

	type route struct {
		name, method, path, class string
		body                      any
	}
	routes := []route{
		{"view", http.MethodGet, "/v1/view", "operator", nil},
		{"decision resolve", http.MethodPost, "/v1/decisions/dec_x/resolve", "operator", map[string]any{}},
		{"task command", http.MethodPost, "/v1/tasks/" + task + "/commands", "operator", map[string]any{"command": "pause"}},
		{"host command", http.MethodPost, "/v1/hosts/host_local/commands", "operator", map[string]any{"command": "drain"}},
		{"ingress", http.MethodPost, "/v1/ingress/signals", "connector", map[string]any{}},
		{"outbound claim", http.MethodPost, "/v1/outbound/claim", "connector", map[string]any{}},
		{"heartbeat", http.MethodPost, "/v1/hosts/host_local/heartbeat", "host", contract.HostHeartbeat{}},
		{"stop confirmation", http.MethodPost, "/v1/hosts/host_local/stop-confirmations", "host", contract.StopConfirmation{TaskID: task, LeaseEpoch: 1}},
		{"checkpoint", http.MethodPost, "/v1/hosts/host_local/checkpoints", "host", contract.CheckpointReport{TaskID: task, LeaseEpoch: 1}},
	}
	tokens := map[string]string{"operator": aliceToken, "connector": connAToken, "host": hostLocalToken}
	for _, rt := range routes {
		for class, token := range tokens {
			if class == rt.class {
				continue // its own routes are exercised by the tests below
			}
			status, _, raw := doJSON(t, rt.method, r.base+rt.path, token, rt.body)
			var e errBody
			_ = json.Unmarshal(raw, &e)
			if status != http.StatusForbidden || e.Error.Code != "wrong_credential_type" {
				t.Errorf("%s: %s token got %d %q (%s), want 403 wrong_credential_type", rt.name, class, status, e.Error.Code, raw)
			}
		}
		if status, _, _ := doJSON(t, rt.method, r.base+rt.path, "no-such-token", rt.body); status != http.StatusUnauthorized {
			t.Errorf("%s: unknown token got %d, want 401", rt.name, status)
		}
		if status, _, _ := doJSON(t, rt.method, r.base+rt.path, "", rt.body); status != http.StatusUnauthorized {
			t.Errorf("%s: missing token got %d, want 401", rt.name, status)
		}
	}
	// The refused calls must not have changed anything.
	if row := r.row(task); row.Status != "active" || row.StopState != nil {
		t.Fatalf("a refused credential still changed the task: %+v", row)
	}
	if r.env.Str(`SELECT draining FROM hosts WHERE host_id='host_local'`) != "0" {
		t.Fatal("a refused credential still drained the host")
	}
}

func TestHostTokenBindingIsEnforced(t *testing.T) {
	r := newHostRig(t)
	task := r.env.Task("BIND-1") // homed on host_local at epoch 1
	bodies := map[string]any{
		"heartbeat":          contract.HostHeartbeat{},
		"stop-confirmations": contract.StopConfirmation{TaskID: task, LeaseEpoch: 1},
		"checkpoints":        contract.CheckpointReport{TaskID: task, LeaseEpoch: 1, WIPBranch: "wip/x"},
	}
	for path, body := range bodies {
		// host_b's token speaking for host_local.
		status, e, _ := r.post("/v1/hosts/host_local/"+path, hostBToken, body)
		wantStatusCode(t, path+" unbound", status, e, http.StatusForbidden, "host_not_bound")
		// a hostId nobody bound.
		status, e, _ = r.post("/v1/hosts/host_zzz/"+path, hostLocalToken, body)
		wantStatusCode(t, path+" unknown host", status, e, http.StatusForbidden, "host_not_bound")
	}
	if n := r.env.Count(`SELECT COUNT(*) FROM task_checkpoints`); n != 0 {
		t.Fatalf("%d checkpoints recorded by unbound credentials", n)
	}
	status, e, _ := r.post("/v1/hosts/host_local/heartbeat", hostLocalToken, contract.HostHeartbeat{})
	wantStatusCode(t, "bound heartbeat", status, e, http.StatusOK, "")
}

func TestTaskCommandsRejectServicePrincipalsAndRunForHumans(t *testing.T) {
	r := newHostRig(t)
	task := r.env.Task("CMD-1")
	path := "/v1/tasks/" + task + "/commands"

	// service principal: 403 human_principal_required, audited, nothing changed.
	for _, cmd := range []string{"stop", "pause", "archive", "unarchive", "reopen", "resume"} {
		status, e, _ := r.post(path, leadToken, map[string]any{"command": cmd})
		wantStatusCode(t, "service "+cmd, status, e, http.StatusForbidden, "human_principal_required")
		if r.denials("task."+cmd, coretest.Lead) != 1 {
			t.Fatalf("service %s denial was not audited", cmd)
		}
	}
	if row := r.row(task); row.StopState != nil || row.Status != "active" {
		t.Fatalf("service principal changed the task: %+v", row)
	}

	status, e, _ := r.post(path, aliceToken, map[string]any{"command": "kill"})
	wantStatusCode(t, "unknown command", status, e, http.StatusBadRequest, "bad_task_command")
	status, e, _ = r.post(path, aliceToken, map[string]any{"command": "stop", "force": true})
	wantStatusCode(t, "unknown field", status, e, http.StatusBadRequest, "invalid_json")
	status, e, _ = r.post("/v1/tasks/tsk_nope/commands", aliceToken, map[string]any{"command": "pause"})
	wantStatusCode(t, "unknown task", status, e, http.StatusNotFound, "")

	// pause -> resume for the human.
	status, e, raw := r.post(path, aliceToken, map[string]any{"command": "pause"})
	wantStatusCode(t, "pause", status, e, http.StatusOK, "")
	if got := decodeBody[map[string]any](t, raw); got["status"] != "parked_waiting" || got["stopState"] != nil || got["command"] != "pause" {
		t.Fatalf("pause result %v", got)
	}
	status, e, _ = r.post(path, aliceToken, map[string]any{"command": "pause"})
	wantStatusCode(t, "second pause", status, e, http.StatusConflict, "command_not_allowed")
	status, e, _ = r.post(path, aliceToken, map[string]any{"command": "resume"})
	wantStatusCode(t, "resume", status, e, http.StatusOK, "")

	// stop records stop_requested verbatim at the current epoch (2: the resume
	// after a pause opened the next lease epoch) and keeps the home host.
	status, e, raw = r.post(path, aliceToken, map[string]any{"command": "stop"})
	wantStatusCode(t, "stop", status, e, http.StatusOK, "")
	got := decodeBody[map[string]any](t, raw)
	if got["stopState"] != "stop_requested" || got["homeHostId"] != "host_local" || got["leaseEpoch"] != float64(2) {
		t.Fatalf("stop result %v", got)
	}
	status, e, _ = r.post(path, aliceToken, map[string]any{"command": "stop"})
	wantStatusCode(t, "second stop", status, e, http.StatusConflict, "stop_pending")
	status, e, _ = r.post(path, aliceToken, map[string]any{"command": "resume"})
	wantStatusCode(t, "resume during stop", status, e, http.StatusConflict, "stop_pending")
}

func TestTaskArchiveUnarchiveAndReopenCommands(t *testing.T) {
	r := newHostRig(t)
	task := r.env.Task("CMD-2")
	path := "/v1/tasks/" + task + "/commands"

	// reopen is for a done or archived task: an active one refuses it.
	status, e, _ := r.post(path, aliceToken, map[string]any{"command": "reopen"})
	wantStatusCode(t, "reopen of an active task", status, e, http.StatusConflict, "command_not_allowed")
	// archive needs the task to be held first.
	status, e, _ = r.post(path, aliceToken, map[string]any{"command": "archive"})
	wantStatusCode(t, "archive of an active task", status, e, http.StatusConflict, "command_not_allowed")

	if status, e, _ := r.post(path, aliceToken, map[string]any{"command": "pause"}); status != http.StatusOK {
		t.Fatalf("pause %d %+v", status, e)
	}
	if row := r.row(task); !contains(row.AllowedActions, "archive") {
		t.Fatalf("a paused task must offer archive (allowedActions %v)", row.AllowedActions)
	}
	if status, e, _ := r.post(path, aliceToken, map[string]any{"command": "archive"}); status != http.StatusOK {
		t.Fatalf("archive %d %+v", status, e)
	}
	// inside the undo window only unarchive is accepted, and it cancels.
	status, e, _ = r.post(path, aliceToken, map[string]any{"command": "resume"})
	wantStatusCode(t, "resume inside the undo window", status, e, http.StatusConflict, "command_not_allowed")
	if status, e, _ := r.post(path, aliceToken, map[string]any{"command": "unarchive"}); status != http.StatusOK {
		t.Fatalf("unarchive %d %+v", status, e)
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func TestHostCommandsRejectServicePrincipalsAndRunForHumans(t *testing.T) {
	r := newHostRig(t)
	r.addHostB()
	path := "/v1/hosts/host_b/commands"

	for _, cmd := range []string{"drain", "undrain", "declare_dead"} {
		status, e, _ := r.post(path, leadToken, map[string]any{"command": cmd, "reason": "because"})
		wantStatusCode(t, "service "+cmd, status, e, http.StatusForbidden, "human_principal_required")
		if r.denials("host."+cmd, coretest.Lead) != 1 {
			t.Fatalf("service %s denial was not audited", cmd)
		}
	}
	if r.env.Str(`SELECT draining FROM hosts WHERE host_id='host_b'`) != "0" || r.env.Str(`SELECT status FROM hosts WHERE host_id='host_b'`) != "online" {
		t.Fatal("service principal changed the host")
	}

	// Bob is a human with routine authority only: no policy_loosen anywhere -> 403 no_authority.
	srv, err := api.NewServer(api.Config{Store: r.env.St, Engine: r.env.E, Tokens: map[string]string{"bob-token": coretest.Bob}, Now: r.env.Clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	status, _, raw := doJSON(t, http.MethodPost, ts.URL+path, "bob-token", map[string]any{"command": "drain"})
	if e := decodeBody[errBody](t, raw); status != http.StatusForbidden || e.Error.Code != "no_authority" {
		t.Fatalf("routine-only human drain: %d %s", status, raw)
	}

	status, e, _ := r.post(path, aliceToken, map[string]any{"command": "teleport"})
	wantStatusCode(t, "invalid command", status, e, http.StatusBadRequest, "bad_host_command")
	status, e, _ = r.post("/v1/hosts/host_nope/commands", aliceToken, map[string]any{"command": "drain"})
	wantStatusCode(t, "unknown host", status, e, http.StatusNotFound, "")

	status, e, raw = r.post(path, aliceToken, map[string]any{"command": "drain"})
	wantStatusCode(t, "drain", status, e, http.StatusOK, "")
	if got := decodeBody[map[string]any](t, raw); got["hostId"] != "host_b" || got["command"] != "drain" || got["applied"] != true {
		t.Fatalf("drain result %v", got)
	}
	if r.env.Str(`SELECT draining FROM hosts WHERE host_id='host_b'`) != "1" {
		t.Fatal("drain did not take")
	}
	status, e, _ = r.post(path, aliceToken, map[string]any{"command": "undrain"})
	wantStatusCode(t, "undrain", status, e, http.StatusOK, "")
	if r.env.Str(`SELECT draining FROM hosts WHERE host_id='host_b'`) != "0" {
		t.Fatal("undrain did not take")
	}

	status, e, _ = r.post(path, aliceToken, map[string]any{"command": "declare_dead"})
	wantStatusCode(t, "declare_dead without reason", status, e, http.StatusBadRequest, "missing_reason")
	status, e, _ = r.post(path, aliceToken, map[string]any{"command": "declare_dead", "reason": "power cut"})
	wantStatusCode(t, "declare_dead of a reachable host", status, e, http.StatusConflict, "host_reachable")
	if r.env.Str(`SELECT status FROM hosts WHERE host_id='host_b'`) != "online" {
		t.Fatal("a reachable host was declared dead")
	}
}

func TestDeclareDeadRevokesLeaseUnconfirmedThenResumeReassignsAtNextEpoch(t *testing.T) {
	r := newHostRig(t)
	task := r.env.Task("DEAD-1")
	r.addHostB()
	// host_local goes silent; host_b stays fresh.
	r.env.Clk.Advance(31 * time.Second)
	if status, e, _ := r.post("/v1/hosts/host_b/heartbeat", hostBToken, contract.HostHeartbeat{}); status != http.StatusOK {
		t.Fatalf("host_b heartbeat %d %+v", status, e)
	}
	if _, err := r.env.E.SweepHosts(bg); err != nil {
		t.Fatal(err)
	}
	row := r.row(task)
	if row.Status != "frozen_partition" || row.WaitDeadlineAt == nil {
		t.Fatalf("partition did not freeze the task visibly: %+v", row)
	}
	status, e, _ := r.post("/v1/tasks/"+task+"/commands", aliceToken, map[string]any{"command": "resume"})
	if status != http.StatusConflict {
		t.Fatalf("resume while frozen: %d %+v", status, e)
	}
	status, e, _ = r.post("/v1/hosts/host_local/commands", leadToken, map[string]any{"command": "declare_dead", "reason": "x"})
	wantStatusCode(t, "service declare_dead", status, e, http.StatusForbidden, "human_principal_required")

	status, e, _ = r.post("/v1/hosts/host_local/commands", aliceToken, map[string]any{"command": "declare_dead", "reason": "rack lost power"})
	wantStatusCode(t, "human declare_dead", status, e, http.StatusOK, "")
	if got := stopStateOf(r.row(task)); got != "lease_revoked_unconfirmed" {
		t.Fatalf("stopState=%q, want lease_revoked_unconfirmed", got)
	}
	// A dead host is refused further heartbeats and told every lease it reports is void.
	status, _, raw := doJSON(t, http.MethodPost, r.base+"/v1/hosts/host_local/heartbeat", hostLocalToken,
		contract.HostHeartbeat{HeldLeases: []contract.HeldLease{{TaskID: task, LeaseEpoch: 1}}})
	ack := decodeBody[contract.HostHeartbeatAck](t, raw)
	if status != http.StatusOK || ack.Accepted || len(ack.Fenced) != 1 || ack.Fenced[0].Reason != "host_declared_dead" {
		t.Fatalf("dead host heartbeat: %d %+v", status, ack)
	}
	status, e, _ = r.post("/v1/hosts/host_local/stop-confirmations", hostLocalToken, contract.StopConfirmation{TaskID: task, LeaseEpoch: 1})
	if status != http.StatusConflict {
		t.Fatalf("stop confirmation after lease revocation: %d %+v", status, e)
	}

	// Lead reassignment: resume bumps the epoch and places it on the live host.
	status, e, _ = r.post("/v1/tasks/"+task+"/commands", aliceToken, map[string]any{"command": "resume"})
	wantStatusCode(t, "resume after declare_dead", status, e, http.StatusOK, "")
	row = r.row(task)
	if row.LeaseEpoch != 2 || row.HomeHostID != "host_b" || row.Status != "active" || row.StopState != nil {
		t.Fatalf("reassignment: %+v", row)
	}
}

func TestStopConfirmationFencing(t *testing.T) {
	r := newHostRig(t)
	task := r.env.Task("FENCE-1") // host_local, epoch 1
	confirm := func(token, host string, epoch int) (int, errBody) {
		status, e, _ := r.post("/v1/hosts/"+host+"/stop-confirmations", token, contract.StopConfirmation{TaskID: task, LeaseEpoch: epoch})
		return status, e
	}

	if status, e := confirm(hostLocalToken, "host_local", 1); status != http.StatusConflict || e.Error.Code != "no_stop_requested" {
		t.Fatalf("confirmation without a stop: %d %+v", status, e)
	}
	if status, e, _ := r.post("/v1/tasks/"+task+"/commands", aliceToken, map[string]any{"command": "stop"}); status != http.StatusOK {
		t.Fatalf("stop %d %+v", status, e)
	}
	if got := stopStateOf(r.row(task)); got != "stop_requested" {
		t.Fatalf("after stop: %q", got)
	}

	// Wrong host: the credential is bound to host_b, but host_b is not the task's home. 403, audited.
	status, e := confirm(hostBothToken, "host_b", 1)
	if status != http.StatusForbidden || e.Error.Code != "fence_wrong_host" {
		t.Fatalf("wrong-host confirmation: %d %+v", status, e)
	}
	if n := r.env.Count(`SELECT COUNT(*) FROM events WHERE kind='task.confirm_stopped.denied' AND outcome='denied'`); n != 1 {
		t.Fatalf("wrong-host confirmation not audited: %d", n)
	}
	// Stale epoch (the lease is at 1): 409.
	for _, epoch := range []int{2, 7} {
		if status, e := confirm(hostLocalToken, "host_local", epoch); status != http.StatusConflict || e.Error.Code != "fence_stale_epoch" {
			t.Fatalf("epoch %d confirmation: %d %+v", epoch, status, e)
		}
	}
	if got := stopStateOf(r.row(task)); got != "stop_requested" {
		t.Fatalf("a refused confirmation changed the stop state: %q", got)
	}

	// The heartbeat ack tells the home host which stop is pending.
	status, _, raw := doJSON(t, http.MethodPost, r.base+"/v1/hosts/host_local/heartbeat", hostLocalToken, contract.HostHeartbeat{})
	ack := decodeBody[contract.HostHeartbeatAck](t, raw)
	if status != http.StatusOK || len(ack.StopRequested) != 1 || ack.StopRequested[0].TaskID != task || ack.StopRequested[0].LeaseEpoch != 1 {
		t.Fatalf("heartbeat ack stopRequested: %d %+v", status, ack)
	}

	// The owning host at the exact epoch: recorded as host_confirmed_stopped; repeating is a no-op.
	for i := 0; i < 2; i++ {
		status, e, raw := r.post("/v1/hosts/host_local/stop-confirmations", hostLocalToken, contract.StopConfirmation{TaskID: task, LeaseEpoch: 1})
		wantStatusCode(t, "owning-host confirmation", status, e, http.StatusOK, "")
		if got := decodeBody[map[string]any](t, raw); got["stopState"] != "host_confirmed_stopped" || got["recorded"] != true {
			t.Fatalf("confirmation result %v", got)
		}
	}
	if row := r.row(task); stopStateOf(row) != "host_confirmed_stopped" || row.LeaseEpoch != 1 {
		t.Fatalf("after confirmation: %+v", row)
	}
	status, e, _ = r.post("/v1/tasks/"+task+"/commands", aliceToken, map[string]any{"command": "resume"})
	wantStatusCode(t, "resume after confirmed stop", status, e, http.StatusOK, "")
	if row := r.row(task); row.LeaseEpoch != 2 || row.StopState != nil {
		t.Fatalf("reassignment after confirmed stop: %+v", row)
	}
	// The old epoch can no longer checkpoint.
	status, e, _ = r.post("/v1/hosts/host_local/checkpoints", hostLocalToken, contract.CheckpointReport{TaskID: task, LeaseEpoch: 1, WIPBranch: "wip/old"})
	if status != http.StatusConflict && status != http.StatusForbidden {
		t.Fatalf("stale-epoch checkpoint: %d %+v", status, e)
	}
}

func TestHostCheckpointIsFenced(t *testing.T) {
	r := newHostRig(t)
	task := r.env.Task("CKPT-1")
	rep := contract.CheckpointReport{TaskID: task, LeaseEpoch: 1, WIPBranch: "wip/ckpt-1", NativeSessionID: "sess_1", WorkspacePath: "/tmp/ws", Summary: "midway"}

	status, _, raw := doJSON(t, http.MethodPost, r.base+"/v1/hosts/host_local/checkpoints", hostLocalToken, rep)
	if status != http.StatusOK {
		t.Fatalf("checkpoint %d %s", status, raw)
	}
	if got := decodeBody[map[string]any](t, raw); got["checkpointId"] == nil || got["checkpointId"] == "" {
		t.Fatalf("checkpoint result %v", got)
	}
	if r.env.Str(`SELECT wip_branch FROM tasks WHERE task_id=?`, task) != "wip/ckpt-1" {
		t.Fatal("checkpoint did not point the task at the WIP branch")
	}
	before := r.env.Count(`SELECT COUNT(*) FROM task_checkpoints`)
	status, e, _ := r.post("/v1/hosts/host_b/checkpoints", hostBothToken, rep)
	wantStatusCode(t, "wrong-host checkpoint", status, e, http.StatusForbidden, "fence_wrong_host")
	rep.LeaseEpoch = 3
	status, e, _ = r.post("/v1/hosts/host_local/checkpoints", hostLocalToken, rep)
	wantStatusCode(t, "stale-epoch checkpoint", status, e, http.StatusConflict, "fence_stale_epoch")
	if after := r.env.Count(`SELECT COUNT(*) FROM task_checkpoints`); after != before {
		t.Fatalf("refused checkpoints wrote rows: %d -> %d", before, after)
	}
}

func TestHeartbeatRefreshesLivenessAndCannotCarryQuotas(t *testing.T) {
	r := newHostRig(t)
	r.env.Clk.Advance(20 * time.Second)
	status, _, raw := doJSON(t, http.MethodPost, r.base+"/v1/hosts/host_local/heartbeat", hostLocalToken, contract.HostHeartbeat{Harnesses: []string{"claude-code"}})
	ack := decodeBody[contract.HostHeartbeatAck](t, raw)
	if status != http.StatusOK || !ack.Accepted || ack.HostID != "host_local" || ack.Status != contract.HostOnline {
		t.Fatalf("ack %d %+v", status, ack)
	}
	if ack.ServerTime != r.env.Clk.Now().UnixMilli() {
		t.Fatalf("serverTime %d", ack.ServerTime)
	}
	status, e, _ := r.post("/v1/hosts/host_local/heartbeat", hostLocalToken, map[string]any{"quotaLimit": 999})
	wantStatusCode(t, "quota in heartbeat", status, e, http.StatusBadRequest, "invalid_json")
	if r.env.Str(`SELECT quota_limit FROM hosts WHERE host_id='host_local'`) != "4" {
		t.Fatal("a host loosened its own quota")
	}
	// The refreshed heartbeat keeps the host out of the partition sweep.
	r.env.Clk.Advance(20 * time.Second)
	res, err := r.env.E.SweepHosts(bg)
	if err != nil || res.Partitioned != 0 {
		t.Fatalf("sweep after a heartbeat 20s ago: %+v %v", res, err)
	}
}
