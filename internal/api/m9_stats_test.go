package api_test

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/duchoang/wolong/internal/api"
	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core/coretest"
)

// A small, hand-computed telemetry fixture. Core's own tests prove the
// aggregation semantics; these rows give the HTTP boundary non-empty data to
// carry without depending on the execution workflow that produced them.
func insertM9StatsFixture(t *testing.T, env *coretest.Env) int64 {
	t.Helper()
	t0 := env.Clk.Now().UnixMilli()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := env.St.DB().Exec(query, args...); err != nil {
			t.Fatalf("fixture SQL failed: %v\n%s", err, query)
		}
	}

	exec(`INSERT INTO hosts(host_id,label,status,last_heartbeat_at,harnesses,quota_limit,open_tasks_limit)
		VALUES ('host_b','host_b','online',?,'[]',4,8)`, t0)
	insertTask := func(id, project, status string, created int64) {
		exec(`INSERT INTO tasks(task_id,project_id,origin_connection_id,ref_kind,ref_id,ref_url,title,status,lifecycle_tier,write_authority,lease_epoch,created_at,updated_at,home_host_id,ever_started)
			VALUES (?,?,?,?,?,?,?,?,?,0,1,?,?,?,1)`,
			id, project, coretest.ConnA, "issue", id, "https://example.invalid/"+id, "title "+id, status, map[string]string{
				"done": "ACTIVE", "active": "ACTIVE", "parked_blocked": "PARKED",
			}[status], created, created, "host_local")
	}
	insertTask("task_done_a", coretest.ProjA, "done", t0)
	insertTask("task_done_b", coretest.ProjA, "done", t0+60_000)
	insertTask("task_active", coretest.ProjA, "active", t0+120_000)
	insertTask("task_blocked", coretest.ProjB, "parked_blocked", t0+180_000)

	insertEvent := func(at int64, task, project, kind string) {
		exec(`INSERT INTO events(at,task_id,project_id,kind,summary,outcome) VALUES (?,?,?,?,?,'ok')`, at, task, project, kind, kind)
	}
	insertEvent(t0+300_000, "task_done_a", coretest.ProjA, "task.completed") // 5m after creation
	insertEvent(t0+660_000, "task_done_b", coretest.ProjA, "task.completed") // 10m after creation
	insertEvent(t0+4_000, "task_active", coretest.ProjA, "task.cycle_escalated")

	insertDecision := func(id, task, project, escalation, status string, created, closed int64) {
		if closed == 0 {
			exec(`INSERT INTO decisions(decision_id,task_id,project_id,escalation_kind,authority_tier,purpose,status,revision,created_at)
				VALUES (?,?,?,?,'routine','generic',?,1,?)`, id, task, project, escalation, status, created)
			return
		}
		// A human ruled: only a human's ruling is decision turnaround.
		exec(`INSERT INTO decisions(decision_id,task_id,project_id,escalation_kind,authority_tier,purpose,status,revision,created_at,closed_at,closed_principal_id)
			VALUES (?,?,?,?,'routine','generic',?,1,?,?,?)`, id, task, project, escalation, status, created, closed, coretest.Alice)
	}
	insertDecision("dec_closed", "task_done_a", coretest.ProjA, "needs_decision", "closed", t0+1_000, t0+61_000)
	insertDecision("dec_open", "task_active", coretest.ProjA, "needs_decision", "open", t0+2_000, 0)
	insertDecision("dec_blocked", "task_blocked", coretest.ProjB, "blocked", "open", t0+3_000, 0)

	insertReview := func(id, task, verdict string, at int64) {
		exec(`INSERT INTO task_reviews(review_id,task_id,lease_epoch,commit_sha,seat_id,driver_id,model,verdict,summary,created_at)
			VALUES (?,?,1,'sha1','verifier','claude-code','m-big',?,?,?)`, id, task, verdict, verdict, at)
	}
	insertReview("rev_clean_a", "task_done_a", "clean", t0+1_000)
	insertReview("rev_defects_b", "task_done_b", "defects_found", t0+1_000)
	insertReview("rev_clean_b", "task_done_b", "clean", t0+2_000)

	insertUsage := func(key, task, project, host, driver, model string, at, in, out, cacheRead, cacheWrite, duration int64, cost *float64, source string) {
		exec(`INSERT INTO seat_usage(dedup_key,task_id,project_id,host_id,seat_id,role,driver_id,model,lease_epoch,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,cost_usd,usage_source,duration_ms,recorded_at)
			VALUES (?,?,?,?, 'lead', 'builder', ?,?,?,?,?,?,?,?,?,?,?)`,
			key, task, project, host, driver, model, 1, in, out, cacheRead, cacheWrite, cost, source, duration, at)
	}
	cost50, cost10 := 0.50, 0.10
	insertUsage("u1", "task_done_a", coretest.ProjA, "host_local", "claude-code", "m-big", t0+1_000, 1000, 500, 200, 100, 4000, &cost50, contract.UsageReported)
	insertUsage("u2", "task_done_b", coretest.ProjA, "host_local", "codex", "m-small", t0+2_000, 2000, 800, 0, 0, 2000, nil, contract.UsageReported)
	insertUsage("u3", "task_done_b", coretest.ProjA, "host_b", "codex", "m-small", t0+3_000, 0, 0, 0, 0, 0, nil, contract.UsageUnavailable)
	insertUsage("u4", "task_blocked", coretest.ProjB, "host_b", "codex", "m-small", t0+4_000, 100, 50, 0, 0, 500, &cost10, contract.UsageReported)
	return t0
}

func TestM9StatsEndpointAuthAndQueryValidation(t *testing.T) {
	r := newM8Rig(t)
	t0 := insertM9StatsFixture(t, r.env)

	// The Operator credential reads the filtered response, with the query echoed
	// in the contract exactly as it was mapped.
	since, until := t0, t0+700_000
	path := fmt.Sprintf("/v1/stats?project=%s&since=%d&until=%d", coretest.ProjA, since, until)
	var stats contract.StatsResponse
	r.ok("GET", path, aliceToken, nil, &stats)
	if stats.Query.ProjectID != coretest.ProjA || stats.Query.Since != since || stats.Query.Until != until {
		t.Fatalf("query echo: %+v", stats.Query)
	}
	if stats.Usage.Records != 3 || stats.Usage.UnavailableRecords != 1 || stats.Usage.InputTokens != 3000 || stats.Usage.OutputTokens != 1300 ||
		stats.Usage.CacheReadTokens != 200 || stats.Usage.CacheWriteTokens != 100 || stats.Usage.CostRecords != 1 || stats.Usage.CostUSD != 0.50 {
		t.Fatalf("usage: %+v", stats.Usage)
	}
	if len(stats.ByProject) != 1 || stats.ByProject[0].ProjectID != coretest.ProjA || len(stats.ByHost) != 2 || len(stats.ByDriverModel) != 2 {
		t.Fatalf("breakdowns: projects %+v hosts %+v drivers %+v", stats.ByProject, stats.ByHost, stats.ByDriverModel)
	}
	if stats.Decisions.Opened != 2 || stats.Decisions.Closed != 1 || stats.Decisions.Open != 1 || stats.Decisions.Turnaround.MeanMS != 60_000 {
		t.Fatalf("decisions: %+v", stats.Decisions)
	}
	if stats.Reviews.ReviewedTasks != 2 || stats.Reviews.FirstPassTasks != 1 || stats.Reviews.RemediatedTasks != 1 || stats.Reviews.FirstPassRate != 0.5 {
		t.Fatalf("reviews: %+v", stats.Reviews)
	}
	if stats.Tasks.Total != 3 || stats.Tasks.Completed != 2 || stats.Tasks.ByStatus["done"] != 2 || stats.Tasks.ByStatus["active"] != 1 ||
		stats.Tasks.CompletionTime.MeanMS != 450_000 || stats.Tasks.CompletionTime.P50MS != 300_000 || stats.Tasks.CompletionTime.MaxMS != 600_000 ||
		stats.StuckLoops != 1 || stats.Blocked != 0 {
		t.Fatalf("operational stats: %+v stuck=%d blocked=%d", stats.Tasks, stats.StuckLoops, stats.Blocked)
	}

	// Missing and unknown credentials are 401; valid connector and host
	// credentials are the wrong credential type, never an operator upgrade.
	if status, _ := r.call("GET", "/v1/stats", "", nil, nil); status != 401 {
		t.Fatalf("missing token: status %d", status)
	}
	r.refused("GET", "/v1/stats", "not-a-token", nil, 401, "unauthenticated", "invalid_token")
	for _, token := range []string{connAToken, m8LocalToken, m8BToken} {
		r.refused("GET", "/v1/stats", token, nil, 403, "denied", "wrong_credential_type")
	}

	for name, query := range map[string]string{
		"non-numeric since":       "?since=abc",
		"non-numeric until":       "?until=abc",
		"empty since":             "?since=",
		"fractional since":        "?since=1.5",
		"negative since":          "?since=-1",
		"negative until":          "?until=-1",
		"until before since":      "?since=2000&until=1000",
		"until equal to since":    "?since=1000&until=1000",
		"negative until alone":    "?since=0&until=-2",
		"overflowing millisecond": "?since=999999999999999999999999",
	} {
		status, e := r.call("GET", "/v1/stats"+query, aliceToken, nil, nil)
		if status != 400 || e.Error.Kind != "invalid" || e.Error.Code != "bad_stats_query" {
			t.Errorf("%s: status %d kind %q code %q, want 400 invalid bad_stats_query", name, status, e.Error.Kind, e.Error.Code)
		}
	}
}

// GET /v1/stats is scoped to the authenticated operator's grants: an unknown
// principal and a principal with no grant in the project asked for are refused
// (403), and an unfiltered request by a principal granted only proj_a counts only
// proj_a. The fixture has data in both projects, so a leak shows as a figure.
func TestM9StatsEndpointIsScopedToTheOperatorsGrants(t *testing.T) {
	env := coretest.New(t)
	insertM9StatsFixture(t, env)
	const paToken, ghostToken, carolToken = "pa-token", "ghost-token", "carol-token"
	if err := env.St.PutPrincipal(bg, "usr_pa", contract.PrincipalHuman, "pa"); err != nil {
		t.Fatal(err)
	}
	if err := env.St.PutGrant(bg, "usr_pa", coretest.ProjA, contract.TierRoutine); err != nil {
		t.Fatal(err)
	}
	srv, err := api.NewServer(api.Config{
		Store: env.St, Engine: env.E, Harnesses: env.Reg,
		Tokens: map[string]string{aliceToken: coretest.Alice, paToken: "usr_pa", ghostToken: "usr_ghost", carolToken: coretest.Carol},
		Now:    env.Clk.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	r := &m8Rig{t: t, env: env, base: ts.URL}

	// Refused: unknown principal (either way), and no grant in the project asked for.
	r.refused("GET", "/v1/stats", ghostToken, nil, 403, "denied", "unknown_principal")
	r.refused("GET", "/v1/stats?project="+coretest.ProjA, ghostToken, nil, 403, "denied", "unknown_principal")
	r.refused("GET", "/v1/stats?project="+coretest.ProjB, paToken, nil, 403, "denied", "no_authority")
	r.refused("GET", "/v1/stats?project="+coretest.ProjA, carolToken, nil, 403, "denied", "no_authority")

	// The principal granted in both projects sees both; proj_a-only sees only proj_a.
	var all, pa, onlyA contract.StatsResponse
	r.ok("GET", "/v1/stats", aliceToken, nil, &all)
	r.ok("GET", "/v1/stats", paToken, nil, &pa)
	r.ok("GET", "/v1/stats?project="+coretest.ProjA, paToken, nil, &onlyA)
	if all.Usage.Records != 4 || len(all.ByProject) != 2 || all.Blocked != 1 || all.Tasks.Total != 4 {
		t.Fatalf("operator granted in both projects sees: %+v", all)
	}
	if pa.Usage.Records != 3 || pa.Usage.InputTokens != 3000 || len(pa.ByProject) != 1 || pa.ByProject[0].ProjectID != coretest.ProjA ||
		pa.Blocked != 0 || pa.Tasks.Total != 3 || pa.Decisions.Opened != 2 || pa.StuckLoops != 1 {
		t.Fatalf("an unfiltered request by a proj_a-only principal leaks proj_b: %+v", pa)
	}
	for _, h := range pa.ByHost {
		if h.HostID == "host_b" && h.Records != 1 { // host_b's proj_b row (u4) must not be counted
			t.Fatalf("by host leaks proj_b: %+v", h)
		}
	}
	pa.Query, onlyA.Query = contract.StatsQuery{}, contract.StatsQuery{}
	if pa.Usage != onlyA.Usage || pa.Decisions != onlyA.Decisions || pa.Reviews != onlyA.Reviews || pa.Blocked != onlyA.Blocked || pa.Tasks.Total != onlyA.Tasks.Total {
		t.Fatalf("unfiltered %+v differs from the proj_a filter %+v", pa, onlyA)
	}

	// No grants at all: an answer with nothing in it, not another project's figures.
	var none contract.StatsResponse
	r.ok("GET", "/v1/stats", carolToken, nil, &none)
	if none.Usage.Records != 0 || none.Tasks.Total != 0 || none.Decisions.Opened != 0 || none.Blocked != 0 || len(none.ByProject) != 0 {
		t.Fatalf("a principal with no grants sees: %+v", none)
	}
}
