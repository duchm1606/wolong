package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/api"
	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/core/coretest"
)

const (
	aOnlyToken = "test-a-only-token"
	bOnlyToken = "test-b-only-token"
	carolToken = "test-carol-token"
)

// m4Rig is a test server with the extra principals the Milestone 4 surfaces need.
type m4Rig struct {
	env *coretest.Env
	srv *api.Server
	url string
	// inflight counts handlers currently running.
	inflight atomic.Int64
}

func newM4Rig(t *testing.T) *m4Rig {
	t.Helper()
	env := coretest.New(t)
	ctx := context.Background()
	for _, p := range []struct{ id, project string }{{"usr_a_only", coretest.ProjA}, {"usr_b_only", coretest.ProjB}} {
		if err := env.St.PutPrincipal(ctx, p.id, contract.PrincipalHuman, p.id); err != nil {
			t.Fatal(err)
		}
		if err := env.St.PutGrant(ctx, p.id, p.project, contract.TierRoutine); err != nil {
			t.Fatal(err)
		}
	}
	srv, err := api.NewServer(api.Config{
		Store: env.St, Engine: env.E, Harnesses: env.Reg,
		Tokens:          map[string]string{aliceToken: coretest.Alice, leadToken: coretest.Lead, aOnlyToken: "usr_a_only", bOnlyToken: "usr_b_only", carolToken: coretest.Carol},
		ConnectorTokens: map[string][]string{connAToken: {coretest.ConnA}, connBToken: {coretest.ConnB}},
		Now:             env.Clk.Now, SSEKeepAlive: 60 * time.Millisecond, SSEDebounce: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := &m4Rig{env: env, srv: srv}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.inflight.Add(1)
		defer r.inflight.Add(-1)
		srv.ServeHTTP(w, req)
	}))
	t.Cleanup(func() { srv.Close(); ts.Close() })
	r.url = ts.URL
	return r
}

func (r *m4Rig) do(t *testing.T, method, path, token string, body any) (int, []byte) {
	t.Helper()
	code, _, raw := doJSON(t, method, r.url+path, token, body)
	return code, raw
}

func (r *m4Rig) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	return r.env.Count(q, args...)
}

type putBody struct {
	ExpectedConfigRev int64  `json:"expectedConfigRev"`
	Config            any    `json:"config"`
	Reason            string `json:"reason,omitempty"`
	Direction         string `json:"direction,omitempty"`
}

func connPayload(mut func(*contract.ConnectionConfigPayload)) contract.ConnectionConfigPayload {
	p := contract.ConnectionConfigPayload{Enabled: true, PrimaryDecisionChannel: true, RateLimit: core.DefaultRateLimit, CircuitBreaker: core.DefaultCircuitBreaker}
	if mut != nil {
		mut(&p)
	}
	return p
}

// ---- Config API ---------------------------------------------------------------

func TestConfigRoutesRequireOperatorBearerHeader(t *testing.T) {
	r := newM4Rig(t)
	paths := []struct{ method, path string }{
		{"GET", "/v1/config/routing"}, {"GET", "/v1/config/policy"}, {"GET", "/v1/config/connections"},
		{"GET", "/v1/config/connections/" + coretest.ConnA}, {"GET", "/v1/config/identity-bindings"},
		{"PUT", "/v1/config/routing"}, {"PUT", "/v1/config/connections/" + coretest.ConnA},
		{"GET", "/v1/view/events"}, {"GET", "/v1/tasks/task_x/tail"},
	}
	for _, p := range paths {
		if code, _ := r.do(t, p.method, p.path, "", nil); code != http.StatusUnauthorized {
			t.Errorf("%s %s without a token: %d", p.method, p.path, code)
		}
		if code, _ := r.do(t, p.method, p.path+"?token="+aliceToken+"&access_token="+aliceToken, "", nil); code != http.StatusUnauthorized {
			t.Errorf("%s %s with the token in the query string: %d", p.method, p.path, code)
		}
		if code, _ := r.do(t, p.method, p.path, "not-a-token", nil); code != http.StatusUnauthorized {
			t.Errorf("%s %s bad token: %d", p.method, p.path, code)
		}
		if code, _ := r.do(t, p.method, p.path, connAToken, nil); code != http.StatusForbidden {
			t.Errorf("%s %s connector credential: %d", p.method, p.path, code)
		}
	}
}

func TestConfigGetShapes(t *testing.T) {
	r := newM4Rig(t)
	for _, res := range []string{"routing", "policy", "identity-bindings"} {
		code, raw := r.do(t, "GET", "/v1/config/"+res, aliceToken, nil)
		if code != 200 {
			t.Fatalf("%s: %d %s", res, code, raw)
		}
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		if m["version"] != 1.0 || m["resource"] != res || m["resourceKey"] != "default" || m["configRev"] != 0.0 || m["effectiveRev"] != 0.0 {
			t.Fatalf("%s: %s", res, raw)
		}
		if v, ok := m["effective"]; !ok || v != nil {
			t.Fatalf("%s: effective must be present and null: %s", res, raw)
		}
		if p, ok := m["pending"].([]any); !ok || len(p) != 0 {
			t.Fatalf("%s: pending must be []: %s", res, raw)
		}
	}
	code, raw := r.do(t, "GET", "/v1/config/connections", aliceToken, nil)
	list := decodeBody[struct {
		Version     int                          `json:"version"`
		Resource    string                       `json:"resource"`
		Connections []contract.ConfigGetResponse `json:"connections"`
	}](t, raw)
	if code != 200 || list.Version != 1 || list.Resource != "connections" || len(list.Connections) != 3 || list.Connections[0].ResourceKey != coretest.ConnA {
		t.Fatalf("%d %s", code, raw)
	}
	code, raw = r.do(t, "GET", "/v1/config/connections/"+coretest.ConnB, aliceToken, nil)
	if one := decodeBody[contract.ConfigGetResponse](t, raw); code != 200 || one.ResourceKey != coretest.ConnB || one.Resource != contract.ResourceConnections {
		t.Fatalf("%d %s", code, raw)
	}
	if code, _ := r.do(t, "GET", "/v1/config/connections/conn_nope", aliceToken, nil); code != 404 {
		t.Fatalf("unknown connection: %d", code)
	}
	if code, _ := r.do(t, "GET", "/v1/config/nonsense", aliceToken, nil); code != 404 {
		t.Fatalf("unknown resource: %d", code)
	}
	// project scoping
	code, raw = r.do(t, "GET", "/v1/config/connections", aOnlyToken, nil)
	scoped := decodeBody[struct {
		Connections []contract.ConfigGetResponse `json:"connections"`
	}](t, raw)
	if code != 200 || len(scoped.Connections) != 2 {
		t.Fatalf("a proj_a principal sees only proj_a connections: %d %s", code, raw)
	}
	for _, c := range scoped.Connections {
		if c.ResourceKey == coretest.ConnB {
			t.Fatal("proj_b connection leaked")
		}
	}
	if code, _ := r.do(t, "GET", "/v1/config/connections/"+coretest.ConnB, aOnlyToken, nil); code != 403 {
		t.Fatalf("cross-project read: %d", code)
	}
	if code, _ := r.do(t, "GET", "/v1/config/routing", carolToken, nil); code != 403 {
		t.Fatalf("a principal with no grants: %d", code)
	}
}

func TestConfigPutRejectsBadRequestsWithoutMutation(t *testing.T) {
	r := newM4Rig(t)
	valid := connPayload(func(p *contract.ConnectionConfigPayload) { p.RateLimit.RPM = 10 })
	cases := []struct {
		name, path string
		body       any
		raw        string
		want       int
	}{
		{"missing expectedConfigRev", "/v1/config/connections/" + coretest.ConnA, nil, `{"config":{"enabled":true}}`, 400},
		{"missing config", "/v1/config/connections/" + coretest.ConnA, nil, `{"expectedConfigRev":0}`, 400},
		{"unknown field", "/v1/config/connections/" + coretest.ConnA, putBody{Config: valid, Direction: "tighten"}, "", 400},
		{"unknown config field", "/v1/config/connections/" + coretest.ConnA, nil, `{"expectedConfigRev":0,"config":{"enabled":true,"nope":1}}`, 400},
		{"negative rev", "/v1/config/connections/" + coretest.ConnA, putBody{ExpectedConfigRev: -1, Config: valid}, "", 400},
		{"bad rate", "/v1/config/connections/" + coretest.ConnA, putBody{Config: connPayload(func(p *contract.ConnectionConfigPayload) { p.RateLimit.RPM = 0 })}, "", 400},
		{"not json", "/v1/config/policy", nil, `<<<`, 400},
		{"unknown driver", "/v1/config/routing", putBody{Config: contract.RoutingConfig{Routes: []contract.SeatRoute{{Role: "builder", DriverID: "no_such_driver"}}}}, "", 400},
		{"unknown host", "/v1/config/policy", putBody{Config: contract.PolicyConfig{HostQuotas: []contract.HostQuota{{HostID: "nope", Limit: 1}}, BlastRadiusRules: []contract.BlastRadiusRule{}}}, "", 400},
		{"unknown principal binding", "/v1/config/identity-bindings", putBody{Config: contract.IdentityBindingsConfig{Bindings: []contract.IdentityBinding{{ConnectorType: "typeX", ExternalTenantID: coretest.Tenant, ExternalActorID: "U", PrincipalID: "usr_ghost"}}}}, "", 400},
		{"connections without id", "/v1/config/connections", putBody{Config: valid}, "", 400},
		{"unknown connection", "/v1/config/connections/conn_nope", putBody{Config: valid}, "", 404},
		{"unknown resource", "/v1/config/nonsense", putBody{Config: valid}, "", 404},
	}
	ev := r.count(t, `SELECT COUNT(*) FROM events`)
	for _, c := range cases {
		var code int
		if c.raw != "" {
			req, _ := http.NewRequest("PUT", r.url+c.path, strings.NewReader(c.raw))
			req.Header.Set("Authorization", "Bearer "+aliceToken)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			code = resp.StatusCode
		} else {
			code, _ = r.do(t, "PUT", c.path, aliceToken, c.body)
		}
		if code != c.want {
			t.Errorf("%s: %d, want %d", c.name, code, c.want)
		}
	}
	if n := r.count(t, `SELECT (SELECT COUNT(*) FROM config_revisions)+(SELECT COUNT(*) FROM config_state)+(SELECT COUNT(*) FROM config_pending)`); n != 0 {
		t.Fatalf("rejected requests mutated config storage: %d rows", n)
	}
	if r.count(t, `SELECT COUNT(*) FROM events`) != ev {
		t.Fatal("a 400 is not a ledger fact")
	}
	if r.count(t, `SELECT rate_limit_rpm FROM connections WHERE connection_id=?`, coretest.ConnA) != 60 {
		t.Fatal("live connection changed")
	}
}

func TestConfigPutFlowTightenConflictDenialAndBoundary(t *testing.T) {
	r := newM4Rig(t)
	path := "/v1/config/connections/" + coretest.ConnM
	mirror := func(mut func(*contract.ConnectionConfigPayload)) contract.ConnectionConfigPayload {
		return connPayload(func(p *contract.ConnectionConfigPayload) {
			p.PrimaryDecisionChannel, p.MirrorDecisionStatus = false, true
			if mut != nil {
				mut(p)
			}
		})
	}
	put := func(token string, rev int64, p contract.ConnectionConfigPayload) (int, []byte) {
		return r.do(t, "PUT", path, token, putBody{ExpectedConfigRev: rev, Config: p, Reason: "test"})
	}

	// tighten by a SERVICE principal: effective at once
	code, raw := put(leadToken, 0, mirror(func(p *contract.ConnectionConfigPayload) { p.Enabled = false }))
	resp := decodeBody[contract.ConfigPutResponse](t, raw)
	if code != 200 || resp.Status != contract.ApplyEffective || resp.Direction != contract.DirectionTighten || resp.ConfigRev != 1 || resp.Resource != contract.ResourceConnections || resp.ResourceKey != coretest.ConnM || resp.Version != 1 {
		t.Fatalf("%d %s", code, raw)
	}
	if r.count(t, `SELECT enabled FROM connections WHERE connection_id=?`, coretest.ConnM) != 0 {
		t.Fatal("tighten not in force")
	}

	// 409: a second writer still holding rev 0; audited
	code, raw = put(aliceToken, 0, mirror(nil))
	if eb := decodeBody[errBody](t, raw); code != 409 || eb.Error.Kind != "conflict" || eb.Error.Code != "stale_config_rev" {
		t.Fatalf("%d %s", code, raw)
	}
	if r.count(t, `SELECT COUNT(*) FROM events WHERE kind='config.conflict' AND principal_id=?`, coretest.Alice) != 1 {
		t.Fatal("conflict not audited")
	}

	// 403: a service principal may not loosen (enable the connection); audited, nothing changes
	code, raw = put(leadToken, 1, mirror(nil))
	if eb := decodeBody[errBody](t, raw); code != 403 || eb.Error.Code != "human_principal_required" {
		t.Fatalf("%d %s", code, raw)
	}
	if r.count(t, `SELECT COUNT(*) FROM events WHERE kind='config.denied' AND outcome='denied' AND principal_id=?`, coretest.Lead) != 1 {
		t.Fatal("denial not audited")
	}
	if r.count(t, `SELECT COUNT(*) FROM config_revisions WHERE resource='connections' AND resource_key=?`, coretest.ConnM) != 1 {
		t.Fatal("a denied loosen left a revision")
	}

	// a human loosen is accepted for the next boundary
	code, raw = put(aliceToken, 1, mirror(nil))
	resp = decodeBody[contract.ConfigPutResponse](t, raw)
	if code != 200 || resp.Status != contract.ApplyNextBoundary || resp.Direction != contract.DirectionLoosen || resp.ConfigRev != 2 {
		t.Fatalf("%d %s", code, raw)
	}
	code, raw = r.do(t, "GET", path, aliceToken, nil)
	got := decodeBody[contract.ConfigGetResponse](t, raw)
	if code != 200 || got.ConfigRev != 2 || got.EffectiveRev != 1 || len(got.Pending) != 1 || got.Pending[0].Direction != contract.DirectionLoosen || got.Pending[0].ProposedBy != coretest.Alice {
		t.Fatalf("%d %s", code, raw)
	}
	if r.count(t, `SELECT enabled FROM connections WHERE connection_id=?`, coretest.ConnM) != 0 {
		t.Fatal("a loosen must wait for the boundary")
	}

	// boundary: an inbound signal opens a task (over the connector surface)
	code, _, body := doJSON(t, "POST", r.url+"/v1/ingress/signals", connAToken, r.env.Signal(coretest.ConnA, contract.WorkRequested, "issue", "HTTP-BOUNDARY"))
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	code, raw = r.do(t, "GET", path, aliceToken, nil)
	got = decodeBody[contract.ConfigGetResponse](t, raw)
	if code != 200 || got.EffectiveRev != 2 || len(got.Pending) != 0 || r.count(t, `SELECT enabled FROM connections WHERE connection_id=?`, coretest.ConnM) != 1 {
		t.Fatalf("promotion at the boundary: %d %s", code, raw)
	}
	if r.count(t, `SELECT COUNT(*) FROM events WHERE kind='config.promoted'`) != 1 {
		t.Fatal("promotion not audited")
	}
}

func TestConfigPutRoutingPolicyAndBindings(t *testing.T) {
	r := newM4Rig(t)
	ids := r.env.Reg.IDs()
	routing := contract.RoutingConfig{Routes: []contract.SeatRoute{{Role: "builder", DriverID: ids[0], Model: "m1", Thinking: "high"}}}
	if code, _ := r.do(t, "PUT", "/v1/config/routing", leadToken, putBody{Config: routing}); code != 403 {
		t.Fatalf("service routing change (lateral): %d", code)
	}
	code, raw := r.do(t, "PUT", "/v1/config/routing", aliceToken, putBody{Config: routing})
	if resp := decodeBody[contract.ConfigPutResponse](t, raw); code != 200 || resp.Direction != contract.DirectionLateral || resp.Status != contract.ApplyNextBoundary || resp.ResourceKey != "default" {
		t.Fatalf("%d %s", code, raw)
	}
	// policy: lowering a host quota is a tighten for anyone, effective at once
	code, raw = r.do(t, "PUT", "/v1/config/policy", leadToken, putBody{Config: contract.PolicyConfig{HostQuotas: []contract.HostQuota{{HostID: "host_local", Limit: 1}}, BlastRadiusRules: []contract.BlastRadiusRule{}}})
	if resp := decodeBody[contract.ConfigPutResponse](t, raw); code != 200 || resp.Status != contract.ApplyEffective || r.count(t, `SELECT quota_limit FROM hosts WHERE host_id='host_local'`) != 1 {
		t.Fatalf("%d %s", code, raw)
	}
	// identity bindings: removing one is a tighten, but like UnbindIdentity it is human-only
	// (a service principal is refused and nothing moves)
	live := func() int { return r.count(t, `SELECT COUNT(*) FROM identity_bindings`) }
	if live() != 2 {
		t.Fatalf("fixture bindings: %d", live())
	}
	keep := contract.IdentityBindingsConfig{Bindings: []contract.IdentityBinding{
		{ConnectorType: "typeX", ExternalTenantID: coretest.Tenant, ExternalActorID: "U_ALICE", PrincipalID: coretest.Alice},
	}}
	// the fixture binds U_ALICE and U_BOB on typeX/tenant_1 (conn_a and conn_b share typeX/tenant_1, so there are two rows)
	if code, _ := r.do(t, "PUT", "/v1/config/identity-bindings", leadToken, putBody{Config: keep}); code != 403 || live() != 2 {
		t.Fatalf("a service principal must not remove bindings: %d, %d bindings", code, live())
	}
	code, raw = r.do(t, "PUT", "/v1/config/identity-bindings", aliceToken, putBody{Config: keep})
	if resp := decodeBody[contract.ConfigPutResponse](t, raw); code != 200 || resp.Direction != contract.DirectionTighten || resp.Status != contract.ApplyEffective {
		t.Fatalf("%d %s", code, raw)
	}
	if live() != 1 {
		t.Fatalf("revocation not in force: %d bindings left", live())
	}
	// the existing unbind route is untouched
	code, raw = r.do(t, "POST", "/v1/config/identity-bindings/unbind", aliceToken, map[string]string{"connectionId": coretest.ConnA, "externalActorId": "U_ALICE"})
	if code != 200 || !strings.Contains(string(raw), `"unbound":true`) || live() != 0 {
		t.Fatalf("%d %s", code, raw)
	}
}

// ---- TailView -----------------------------------------------------------------

func TestTailEndpoint(t *testing.T) {
	r := newM4Rig(t)
	id := r.env.Task("HTTP-TAIL")
	seq, err := r.env.E.RecordFencedWrite(context.Background(), "host_local", contract.FencedWrite{TaskID: id, LeaseEpoch: 1, Kind: "progress", Summary: "Scout inspected a file"})
	if err != nil {
		t.Fatal(err)
	}
	type tailDoc struct {
		Version       int    `json:"version"`
		TaskID        string `json:"taskId"`
		SeatID        string `json:"seatId"`
		HostID        string `json:"hostId"`
		LifecycleTier string `json:"lifecycleTier"`
		Availability  string `json:"availability"`
		Lines         []struct {
			At   int64  `json:"at"`
			Kind string `json:"kind"`
			Text string `json:"text"`
			Seq  int64  `json:"seq"`
		} `json:"lines"`
	}
	code, raw := r.do(t, "GET", "/v1/tasks/"+id+"/tail", aliceToken, nil)
	tv := decodeBody[tailDoc](t, raw)
	if code != 200 || tv.Version != 1 || tv.TaskID != id || tv.SeatID != "lead" || tv.HostID != "host_local" || tv.LifecycleTier != "ACTIVE" || tv.Availability != "available" {
		t.Fatalf("%d %s", code, raw)
	}
	var fact bool
	for _, l := range tv.Lines {
		fact = fact || (l.Seq == seq && l.Kind == "fact" && l.Text == "Scout inspected a file" && l.At > 0)
	}
	if !fact {
		t.Fatalf("%s", raw)
	}
	// afterSeq: only newer lines
	code, raw = r.do(t, "GET", "/v1/tasks/"+id+"/tail?afterSeq="+itoa(seq), aliceToken, nil)
	if tv := decodeBody[tailDoc](t, raw); code != 200 || len(tv.Lines) != 0 || !strings.Contains(string(raw), `"lines":[]`) {
		t.Fatalf("%d %s", code, raw)
	}
	seq2, _ := r.env.E.RecordFencedWrite(context.Background(), "host_local", contract.FencedWrite{TaskID: id, LeaseEpoch: 1, Kind: "progress", Summary: "second"})
	code, raw = r.do(t, "GET", "/v1/tasks/"+id+"/tail?afterSeq="+itoa(seq), aliceToken, nil)
	if tv := decodeBody[tailDoc](t, raw); code != 200 || len(tv.Lines) != 1 || tv.Lines[0].Seq != seq2 {
		t.Fatalf("%d %s", code, raw)
	}
	// errors
	for _, q := range []string{"?afterSeq=-1", "?afterSeq=abc", "?afterSeq=1.5"} {
		if code, _ := r.do(t, "GET", "/v1/tasks/"+id+"/tail"+q, aliceToken, nil); code != 400 {
			t.Errorf("%s: %d", q, code)
		}
	}
	if code, _ := r.do(t, "GET", "/v1/tasks/"+id+"/tail?seat=nope", aliceToken, nil); code != 404 {
		t.Fatalf("unknown seat: %d", code)
	}
	if code, _ := r.do(t, "GET", "/v1/tasks/task_nope/tail", aliceToken, nil); code != 404 {
		t.Fatalf("unknown task: %d", code)
	}
	if code, _ := r.do(t, "GET", "/v1/tasks/"+id+"/tail", bOnlyToken, nil); code != 403 {
		t.Fatalf("a proj_b principal reading a proj_a task: %d", code)
	}
	if code, _ := r.do(t, "GET", "/v1/tasks/"+id+"/tail", carolToken, nil); code != 403 {
		t.Fatalf("no grants: %d", code)
	}
	if code, _ := r.do(t, "GET", "/v1/tasks/"+id+"/tail", aOnlyToken, nil); code != 200 {
		t.Fatalf("a proj_a principal: %d", code)
	}
	// the existing command route on the same path prefix still works
	if code, _ := r.do(t, "POST", "/v1/tasks/"+id+"/commands", aliceToken, map[string]string{"command": "pause"}); code != 200 {
		t.Fatalf("task command route: %d", code)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

// ---- SSE ----------------------------------------------------------------------

type sseFrame struct {
	id, event, data string
	comment         string
}

// openStream connects to /v1/view/events and returns a channel of parsed frames.
func openStream(t *testing.T, ctx context.Context, url, token string) (*http.Response, <-chan sseFrame) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, "GET", url+"/v1/view/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	frames := make(chan sseFrame, 64)
	go func() {
		defer close(frames)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		var f sseFrame
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if f != (sseFrame{}) {
					frames <- f
				}
				f = sseFrame{}
			case strings.HasPrefix(line, ":"):
				frames <- sseFrame{comment: strings.TrimSpace(line[1:])}
			case strings.HasPrefix(line, "id: "):
				f.id = line[4:]
			case strings.HasPrefix(line, "event: "):
				f.event = line[7:]
			case strings.HasPrefix(line, "data: "):
				f.data = line[6:]
			}
		}
	}()
	return resp, frames
}

// nextEvent returns the next non-comment frame, or ok=false after d.
func nextEvent(frames <-chan sseFrame, d time.Duration) (sseFrame, bool) {
	deadline := time.After(d)
	for {
		select {
		case f, ok := <-frames:
			if !ok {
				return sseFrame{}, false
			}
			if f.comment == "" {
				return f, true
			}
		case <-deadline:
			return sseFrame{}, false
		}
	}
}

func TestViewEventsStreamsViewChangedOnCommit(t *testing.T) {
	r := newM4Rig(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, frames := openStream(t, ctx, r.url, aliceToken)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	// idle: keepalive comments, no events
	sawKeepalive := false
	for deadline := time.After(2 * time.Second); !sawKeepalive; {
		select {
		case f := <-frames:
			if f.comment == "keepalive" {
				sawKeepalive = true
			} else if f.comment == "" {
				t.Fatalf("event with no commit: %+v", f)
			}
		case <-deadline:
			t.Fatal("no keepalive comment on an idle stream")
		}
	}

	r.env.Task("SSE-1")
	f, ok := nextEvent(frames, 3*time.Second)
	if !ok || f.event != "view_changed" {
		t.Fatalf("no view_changed after a commit: %+v", f)
	}
	var data struct {
		Version      int    `json:"version"`
		SnapshotEtag string `json:"snapshotEtag"`
		Seq          int64  `json:"seq"`
	}
	if err := json.Unmarshal([]byte(f.data), &data); err != nil {
		t.Fatalf("data %q: %v", f.data, err)
	}
	if data.Version != 1 || data.Seq <= 0 || f.id != itoa(data.Seq) || !strings.HasPrefix(data.SnapshotEtag, "etag_") || !strings.HasSuffix(data.SnapshotEtag, "_"+coretest.Alice) {
		t.Fatalf("frame %+v data %+v", f, data)
	}
	// the invalidation names an etag a client does not hold; GET /v1/view then returns it
	code, hdr, _ := doJSON(t, "GET", r.url+"/v1/view", aliceToken, nil)
	if code != 200 || strings.SplitN(hdr.Get("ETag"), "_", 4)[2] != strings.SplitN(data.SnapshotEtag, "_", 4)[2] {
		t.Fatalf("view etag %q vs event %q", hdr.Get("ETag"), data.SnapshotEtag)
	}
	// raw wire format of a frame: id, event, data, blank line
	if strings.Contains(f.data, "\n") {
		t.Fatal("data must be one line")
	}
}

func TestViewEventsIsolatesPrincipalsAcrossProjects(t *testing.T) {
	r := newM4Rig(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, aFrames := openStream(t, ctx, r.url, aOnlyToken)
	_, bFrames := openStream(t, ctx, r.url, bOnlyToken)

	// a commit in proj_b (a read-only task: no slot, so no shared host usage moves)
	if res, err := r.env.E.IngestSignal(context.Background(), r.env.Signal(coretest.ConnB, contract.WorkRequested, "issue", "ISO-B")); err != nil || !res.Created {
		t.Fatalf("%+v %v", res, err)
	}
	if _, ok := nextEvent(bFrames, 3*time.Second); !ok {
		t.Fatal("the proj_b subscriber must be invalidated by a proj_b change")
	}
	if f, ok := nextEvent(aFrames, 500*time.Millisecond); ok {
		t.Fatalf("a proj_b change leaked an invalidation to a proj_a-only subscriber: %+v", f)
	}
	if res, err := r.env.E.IngestSignal(context.Background(), r.env.Signal(coretest.ConnA, contract.WorkUpdated, "issue", "ISO-A")); err != nil || !res.Created {
		t.Fatalf("%+v %v", res, err)
	}
	if _, ok := nextEvent(aFrames, 3*time.Second); !ok {
		t.Fatal("the proj_a subscriber must be invalidated by a proj_a change")
	}
	if f, ok := nextEvent(bFrames, 500*time.Millisecond); ok {
		t.Fatalf("a proj_a change leaked an invalidation to a proj_b-only subscriber: %+v", f)
	}
}

func TestViewEventsHandlerExitsOnClientCancel(t *testing.T) {
	r := newM4Rig(t)
	ctx, cancel := context.WithCancel(context.Background())
	_, frames := openStream(t, ctx, r.url, aliceToken)
	deadline := time.Now().Add(3 * time.Second)
	for r.inflight.Load() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("stream handler not running: %d", r.inflight.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	for r.inflight.Load() != 0 {
		if time.Now().After(deadline.Add(3 * time.Second)) {
			t.Fatal("handler did not exit after the request context was cancelled")
		}
		time.Sleep(5 * time.Millisecond)
	}
	for range frames { // reader goroutine ends
	}
}

func TestViewEventsRejectsUnknownPrincipal(t *testing.T) {
	r := newM4Rig(t)
	srv, err := api.NewServer(api.Config{Store: r.env.St, Engine: r.env.E, Tokens: map[string]string{"tok-ghost": "usr_ghost"}, Now: r.env.Clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	defer srv.Close()
	code, _, raw := doJSON(t, "GET", ts.URL+"/v1/view/events", "tok-ghost", nil)
	if code != 403 || decodeBody[errBody](t, raw).Error.Code != "unknown_principal" {
		t.Fatalf("%d %s", code, raw)
	}
}

// http.Server.Shutdown does not cancel in-flight request contexts: without
// Server.Close an open event stream would hold Shutdown until its deadline.
func TestViewEventsEndOnServerShutdown(t *testing.T) {
	env := coretest.New(t)
	srv, err := api.NewServer(api.Config{Store: env.St, Engine: env.E, Tokens: map[string]string{aliceToken: coretest.Alice}, Now: env.Clk.Now, SSEKeepAlive: 50 * time.Millisecond, SSEDebounce: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: srv, WriteTimeout: 200 * time.Millisecond}
	hs.RegisterOnShutdown(srv.Close)
	go hs.Serve(ln)
	url := "http://" + ln.Addr().String()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, frames := openStream(t, ctx, url, aliceToken)
	// the stream outlives the server's WriteTimeout: it is cleared per stream
	time.Sleep(500 * time.Millisecond)
	env.Task("SSE-SHUT")
	if _, ok := nextEvent(frames, 3*time.Second); !ok {
		t.Fatal("stream died at the server's WriteTimeout, or missed an event")
	}

	sctx, scancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer scancel()
	start := time.Now()
	if err := hs.Shutdown(sctx); err != nil {
		t.Fatalf("Shutdown did not complete with an open event stream: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("Shutdown took %v", time.Since(start))
	}
	deadline := time.After(2 * time.Second)
	for open := true; open; {
		select {
		case _, ok := <-frames:
			open = ok
		case <-deadline:
			t.Fatal("client stream still open after Shutdown")
		}
	}
	srv.Close() // idempotent
}
