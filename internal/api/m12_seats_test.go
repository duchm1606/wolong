package api_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"testing"

	"github.com/duchoang/wolong/internal/api"
	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core/coretest"
)

// Milestone 12: GET /v1/seats over real HTTP against a real Core.

const (
	m12PaToken    = "m12-pa-token"
	m12GhostToken = "m12-ghost-token"
	m12CarolToken = "m12-carol-token"
)

// m12Rig serves the operator tokens of the auth and scoping matrix: alice (both
// projects), proj_a-only, a principal with no grants, and one the ledger does
// not know.
func m12Rig(t *testing.T) (*m8Rig, int64) {
	t.Helper()
	env := coretest.New(t)
	t0 := env.Clk.Now().UnixMilli()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := env.St.DB().Exec(query, args...); err != nil {
			t.Fatalf("fixture SQL failed: %v\n%s", err, query)
		}
	}
	if err := env.St.PutPrincipal(bg, "usr_pa", contract.PrincipalHuman, "pa"); err != nil {
		t.Fatal(err)
	}
	if err := env.St.PutGrant(bg, "usr_pa", coretest.ProjA, contract.TierRoutine); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO hosts(host_id,label,status,last_heartbeat_at,harnesses,quota_limit,open_tasks_limit) VALUES ('host_b','host b','online',?,'[]',3,8)`, t0)
	for _, tk := range [][2]string{{"ta", coretest.ProjA}, {"tb", coretest.ProjB}} {
		exec(`INSERT INTO tasks(task_id,project_id,origin_connection_id,ref_kind,ref_id,ref_url,title,status,lifecycle_tier,write_authority,lease_epoch,created_at,updated_at,home_host_id,ever_started)
			VALUES (?,?,?,'issue',?,?,?,'active','ACTIVE',0,1,?,?,'host_local',1)`, tk[0], tk[1], coretest.ConnA, tk[0], "https://example.invalid/"+tk[0], "title "+tk[0], t0, t0)
	}
	slot := func(id, task, host, seat, driver string, ro int, startedAgo, releasedAgo int64) {
		state, released := "active", any(nil)
		if releasedAgo != 0 {
			state, released = "released", t0-releasedAgo
		}
		exec(`INSERT INTO seat_slots(slot_id,task_id,host_id,seat_id,driver_id,read_only,lease_epoch,state,started_at,released_at) VALUES (?,?,?,?,?,?,1,?,?,?)`,
			id, task, host, seat, driver, ro, state, t0-startedAgo, released)
	}
	slot("sl_1_active", "ta", "host_local", "lead", "drv_rw", 0, 10_000, 0)
	slot("sl_2_unavailable", "ta", "host_b", "scout", "drv_ro", 1, 20_000, 15_000)
	slot("sl_3_zero", "ta", "host_b", "verifier", "drv_ro", 1, 30_000, 25_000)
	slot("sl_4_unpriced", "ta", "host_b", "reviewer", "drv_ro", 1, 40_000, 35_000)
	slot("sl_5_other_project", "tb", "host_local", "lead", "drv_rw", 0, 50_000, 0)
	exec(`INSERT INTO seat_dispatches(slot_id,task_id,host_id,role,model,created_at) VALUES ('sl_2_unavailable','ta','host_b','scout','m-scout',?)`, t0-20_000)
	usage := func(key, task, project, host, seat, source string, in int64, cost any, agoRecorded int64) {
		exec(`INSERT INTO seat_usage(dedup_key,task_id,project_id,host_id,seat_id,role,driver_id,model,lease_epoch,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,cost_usd,usage_source,duration_ms,recorded_at)
			VALUES (?,?,?,?,?,'','drv_ro','',1,?,0,0,0,?,?,0,?)`, key, task, project, host, seat, in, cost, source, t0-agoRecorded)
	}
	usage("u2", "ta", coretest.ProjA, "host_b", "scout", contract.UsageUnavailable, 0, nil, 16_000)
	usage("u3", "ta", coretest.ProjA, "host_b", "verifier", contract.UsageReported, 0, 0.0, 26_000)
	usage("u4", "ta", coretest.ProjA, "host_b", "reviewer", contract.UsageReported, 1200, nil, 36_000)

	srv, err := api.NewServer(api.Config{
		Store: env.St, Engine: env.E, Harnesses: env.Reg,
		Tokens:          map[string]string{aliceToken: coretest.Alice, m12PaToken: "usr_pa", m12GhostToken: "usr_ghost", m12CarolToken: coretest.Carol},
		ConnectorTokens: map[string][]string{connAToken: {coretest.ConnA}},
		HostTokens:      map[string][]string{m8LocalToken: {"host_local"}, m8BToken: {"host_b"}},
		Now:             env.Clk.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(func() { srv.Close(); ts.Close() })
	return &m8Rig{t: t, env: env, base: ts.URL}, t0
}

func (r *m8Rig) rawGet(path, token string) (int, []byte) {
	r.t.Helper()
	status, _, raw := doJSON(r.t, "GET", r.base+path, token, nil)
	return status, raw
}

func TestM12SeatsEndpointAuthMatrix(t *testing.T) {
	r, _ := m12Rig(t)

	var resp contract.SeatsResponse
	r.ok("GET", "/v1/seats", aliceToken, nil, &resp)
	if len(resp.Seats) != 5 || len(resp.Hosts) != 2 {
		t.Fatalf("operator: %+v", resp)
	}
	if status, _ := r.call("GET", "/v1/seats", "", nil, nil); status != 401 {
		t.Fatalf("missing token: status %d", status)
	}
	r.refused("GET", "/v1/seats", "not-a-token", nil, 401, "unauthenticated", "invalid_token")
	for _, token := range []string{connAToken, m8LocalToken, m8BToken} {
		r.refused("GET", "/v1/seats", token, nil, 403, "denied", "wrong_credential_type")
	}
	// Read-only: no other method is routed.
	if status, _, _ := doJSON(t, "POST", r.base+"/v1/seats", aliceToken, map[string]any{}); status != 405 && status != 404 {
		t.Fatalf("POST /v1/seats: status %d", status)
	}
}

func TestM12SeatsEndpointIsScopedToTheOperatorsGrants(t *testing.T) {
	r, _ := m12Rig(t)

	r.refused("GET", "/v1/seats", m12GhostToken, nil, 403, "denied", "unknown_principal")
	r.refused("GET", "/v1/seats?project="+coretest.ProjA, m12GhostToken, nil, 403, "denied", "unknown_principal")
	r.refused("GET", "/v1/seats?project="+coretest.ProjB, m12PaToken, nil, 403, "denied", "no_authority")
	r.refused("GET", "/v1/seats?project="+coretest.ProjB+"&task=tb", m12PaToken, nil, 403, "denied", "no_authority")
	r.refused("GET", "/v1/seats?project="+coretest.ProjA, m12CarolToken, nil, 403, "denied", "no_authority")

	var pa, leak contract.SeatsResponse
	r.ok("GET", "/v1/seats", m12PaToken, nil, &pa)
	if len(pa.Seats) != 4 {
		t.Fatalf("proj_a-only principal sees %d seats", len(pa.Seats))
	}
	for _, s := range pa.Seats {
		if s.ProjectID != coretest.ProjA {
			t.Fatalf("leaked %+v", s)
		}
	}
	r.ok("GET", "/v1/seats?task=tb", m12PaToken, nil, &leak)
	if len(leak.Seats) != 0 {
		t.Fatalf("task filter leaked %+v", leak.Seats)
	}

	// No grants: 200 with empty lists that are arrays on the wire, never null.
	status, raw := r.rawGet("/v1/seats", m12CarolToken)
	if status != 200 {
		t.Fatalf("no grants: status %d %s", status, raw)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if string(wire["seats"]) != "[]" || string(wire["hosts"]) != "[]" || wire["nextCursor"] != nil || wire["asOf"] == nil {
		t.Fatalf("no grants wire shape: %s", raw)
	}
}

func TestM12SeatsEndpointQueryValidation(t *testing.T) {
	r, _ := m12Rig(t)
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	for name, query := range map[string]string{
		"duplicate project":        "?project=proj_a&project=proj_a",
		"duplicate host":           "?host=a&host=b",
		"duplicate task":           "?task=a&task=b",
		"duplicate state":          "?state=active&state=active",
		"duplicate since":          "?since=1&since=2",
		"duplicate limit":          "?limit=1&limit=2",
		"duplicate cursor":         "?cursor=x&cursor=x",
		"duplicate empty":          "?project=&project=",
		"malformed cursor escape":  "?limit=2&cursor=%zz",
		"malformed state escape":   "?state=%zz",
		"semicolon in task":        "?task=ta;x",
		"malformed project escape": "?project=%zz",
		"unknown state":            "?state=running",
		"empty state":              "?state=",
		"state case":               "?state=ACTIVE",
		"negative since":           "?since=-1",
		"fractional since":         "?since=1.5",
		"non-numeric since":        "?since=abc",
		"empty since":              "?since=",
		"overflowing since":        "?since=999999999999999999999999",
		"zero limit":               "?limit=0",
		"negative limit":           "?limit=-5",
		"limit over the max":       "?limit=501",
		"fractional limit":         "?limit=1.5",
		"non-numeric limit":        "?limit=many",
		"empty limit":              "?limit=",
		"empty cursor":             "?cursor=",
		"cursor not base64":        "?cursor=" + url.QueryEscape("!!!"),
		"cursor not json":          "?cursor=" + enc("nope"),
		"cursor without a slot id": "?cursor=" + enc(`{"startedAt":5}`),
	} {
		status, e := r.call("GET", "/v1/seats"+query, aliceToken, nil, nil)
		if status != 400 || e.Error.Kind != "invalid" || e.Error.Code != "bad_seats_query" || e.Error.Message == "" {
			t.Errorf("%s: status %d kind %q code %q, want 400 invalid bad_seats_query", name, status, e.Error.Kind, e.Error.Code)
		}
	}
	// Invalid input is judged before the caller's grants: never a 403 that hides a 400, never a read.
	r.refused("GET", "/v1/seats?state=bogus", m12GhostToken, nil, 400, "invalid", "bad_seats_query")

	for _, query := range []string{"?limit=500", "?limit=1", "?state=all", "?state=active&state2=x", "?project=&host=&task=", "?since=0"} {
		if status, e := r.call("GET", "/v1/seats"+query, aliceToken, nil, nil); status != 200 {
			t.Errorf("%s: status %d %+v", query, status, e.Error)
		}
	}
}

func TestM12SeatsEndpointPagesAndFilters(t *testing.T) {
	r, t0 := m12Rig(t)
	ids := func(resp contract.SeatsResponse) []string {
		var out []string
		for _, s := range resp.Seats {
			out = append(out, s.SlotID)
		}
		return out
	}
	var got []string
	cursor := ""
	for range 10 {
		var page contract.SeatsResponse
		path := "/v1/seats?limit=2"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		r.ok("GET", path, aliceToken, nil, &page)
		got = append(got, ids(page)...)
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	if want := []string{"sl_1_active", "sl_2_unavailable", "sl_3_zero", "sl_4_unpriced", "sl_5_other_project"}; !slices.Equal(got, want) {
		t.Fatalf("paged walk: %v want %v", got, want)
	}

	var active, host, since, task contract.SeatsResponse
	r.ok("GET", "/v1/seats?state=active", aliceToken, nil, &active)
	r.ok("GET", "/v1/seats?host=host_b", aliceToken, nil, &host)
	r.ok("GET", "/v1/seats?since="+itoa(t0-30_000), aliceToken, nil, &since)
	r.ok("GET", "/v1/seats?task=ta&project="+coretest.ProjA+"&state=released", aliceToken, nil, &task)
	if !slices.Equal(ids(active), []string{"sl_1_active", "sl_5_other_project"}) ||
		!slices.Equal(ids(host), []string{"sl_2_unavailable", "sl_3_zero", "sl_4_unpriced"}) ||
		!slices.Equal(ids(since), []string{"sl_1_active", "sl_2_unavailable", "sl_3_zero"}) ||
		!slices.Equal(ids(task), []string{"sl_2_unavailable", "sl_3_zero", "sl_4_unpriced"}) {
		t.Fatalf("filters: active %v host %v since %v task %v", ids(active), ids(host), ids(since), ids(task))
	}
	if len(host.Hosts) != 1 || host.Hosts[0].HostID != "host_b" {
		t.Fatalf("host filter on hosts: %+v", host.Hosts)
	}
}

// The wire shape, byte for meaning: an unreported seat has no usage member, an
// unavailable one has a source and nothing else, a reported zero is a real 0, and
// an unpriced cost is absent.
func TestM12SeatsEndpointWireShape(t *testing.T) {
	r, t0 := m12Rig(t)
	status, raw := r.rawGet("/v1/seats?project="+coretest.ProjA, aliceToken)
	if status != 200 {
		t.Fatalf("status %d %s", status, raw)
	}
	t.Logf("GET /v1/seats?project=%s\n%s", coretest.ProjA, raw)
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{}
	wantJSON := `{
	  "asOf": ` + itoa(t0) + `,
	  "seats": [
	    {"slotId":"sl_1_active","taskId":"ta","projectId":"proj_a","hostId":"host_local","seatId":"lead","role":"lead","driverId":"drv_rw","readOnly":false,
	     "state":"active","startedAt":` + itoa(t0-10_000) + `,"durationMs":10000},
	    {"slotId":"sl_2_unavailable","taskId":"ta","projectId":"proj_a","hostId":"host_b","seatId":"scout","role":"scout","driverId":"drv_ro","model":"m-scout","readOnly":true,
	     "state":"released","startedAt":` + itoa(t0-20_000) + `,"releasedAt":` + itoa(t0-15_000) + `,"durationMs":5000,"usage":{"source":"unavailable"}},
	    {"slotId":"sl_3_zero","taskId":"ta","projectId":"proj_a","hostId":"host_b","seatId":"verifier","role":"verifier","driverId":"drv_ro","readOnly":true,
	     "state":"released","startedAt":` + itoa(t0-30_000) + `,"releasedAt":` + itoa(t0-25_000) + `,"durationMs":5000,
	     "usage":{"source":"reported","inputTokens":0,"outputTokens":0,"cacheReadTokens":0,"cacheWriteTokens":0,"totalTokens":0,"costUsd":0}},
	    {"slotId":"sl_4_unpriced","taskId":"ta","projectId":"proj_a","hostId":"host_b","seatId":"reviewer","role":"reviewer","driverId":"drv_ro","readOnly":true,
	     "state":"released","startedAt":` + itoa(t0-40_000) + `,"releasedAt":` + itoa(t0-35_000) + `,"durationMs":5000,
	     "usage":{"source":"reported","inputTokens":1200,"outputTokens":0,"cacheReadTokens":0,"cacheWriteTokens":0,"totalTokens":1200}}
	  ],
	  "hosts": [
	    {"hostId":"host_b","label":"host b","status":"online","draining":false,"quotaUsed":0,"quotaLimit":3,"quotaIdle":3},
	    {"hostId":"host_local","label":"local","status":"online","draining":false,"quotaUsed":2,"quotaLimit":4,"quotaIdle":2}
	  ]
	}`
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.MarshalIndent(got, "", " ")
		wantIndented, _ := json.MarshalIndent(want, "", " ")
		t.Fatalf("wire shape differs:\n got %s\nwant %s", gotJSON, wantIndented)
	}
	// And pagination's one extra member appears only when there is another page.
	_, raw = r.rawGet("/v1/seats?limit=1", aliceToken)
	var paged map[string]any
	if err := json.Unmarshal(raw, &paged); err != nil {
		t.Fatal(err)
	}
	if c, ok := paged["nextCursor"].(string); !ok || c == "" {
		t.Fatalf("a page with more behind it has no nextCursor: %s", raw)
	}
}
