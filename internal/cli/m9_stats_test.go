package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/api"
	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core/coretest"
)

const m9StatsOperatorToken = "m9-stats-operator-token"

// The same hand-computed telemetry shape as the API test, inserted directly
// because these tests exercise the CLI/API boundary rather than Core's already
// tested aggregation logic.
func insertM9CLIStatsFixture(t *testing.T, env *coretest.Env) int64 {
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
		tier := "ACTIVE"
		if status == "parked_blocked" {
			tier = "PARKED"
		}
		exec(`INSERT INTO tasks(task_id,project_id,origin_connection_id,ref_kind,ref_id,ref_url,title,status,lifecycle_tier,write_authority,lease_epoch,created_at,updated_at,home_host_id,ever_started)
			VALUES (?,?,?,?,?,?,?,?,?,0,1,?,?,?,1)`,
			id, project, coretest.ConnA, "issue", id, "https://example.invalid/"+id, "title "+id, status, tier, created, created, "host_local")
	}
	insertTask("task_done_a", coretest.ProjA, "done", t0)
	insertTask("task_done_b", coretest.ProjA, "done", t0+60_000)
	insertTask("task_active", coretest.ProjA, "active", t0+120_000)
	insertTask("task_blocked", coretest.ProjB, "parked_blocked", t0+180_000)

	insertEvent := func(at int64, task, project, kind string) {
		exec(`INSERT INTO events(at,task_id,project_id,kind,summary,outcome) VALUES (?,?,?,?,?,'ok')`, at, task, project, kind, kind)
	}
	insertEvent(t0+300_000, "task_done_a", coretest.ProjA, "task.completed")
	insertEvent(t0+660_000, "task_done_b", coretest.ProjA, "task.completed")
	insertEvent(t0+4_000, "task_active", coretest.ProjA, "task.cycle_escalated")

	insertDecision := func(id, task, project, escalation, status string, created, closed int64) {
		if closed == 0 {
			exec(`INSERT INTO decisions(decision_id,task_id,project_id,escalation_kind,authority_tier,purpose,status,revision,created_at)
				VALUES (?,?,?,?,'routine','generic',?,1,?)`, id, task, project, escalation, status, created)
			return
		}
		exec(`INSERT INTO decisions(decision_id,task_id,project_id,escalation_kind,authority_tier,purpose,status,revision,created_at,closed_at)
			VALUES (?,?,?,?,'routine','generic',?,1,?,?)`, id, task, project, escalation, status, created, closed)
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

func newM9StatsServer(t *testing.T) (*coretest.Env, string) {
	t.Helper()
	env := coretest.New(t)
	srv, err := api.NewServer(api.Config{
		Store: env.St, Engine: env.E, Harnesses: env.Reg,
		Tokens: map[string]string{m9StatsOperatorToken: coretest.Alice},
		Now:    env.Clk.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(func() { srv.Close(); ts.Close() })
	return env, ts.URL
}

func m9StatsResponseForOutputTest() contract.StatsResponse {
	at := time.Date(2026, 11, 24, 10, 13, 0, 0, time.UTC).UnixMilli()
	return contract.StatsResponse{
		GeneratedAt: at,
		Query:       contract.StatsQuery{ProjectID: coretest.ProjA, Since: at - 13*60_000, Until: at - 3*60_000},
		Usage:       contract.UsageTotals{Records: 4, UnavailableRecords: 1, InputTokens: 3100, OutputTokens: 1350, CacheReadTokens: 200, CacheWriteTokens: 100, CostRecords: 2, CostUSD: 0.60, DurationMS: 6500},
		ByProject: []contract.UsageGroup{
			{ProjectID: coretest.ProjA, UsageTotals: contract.UsageTotals{Records: 3, UnavailableRecords: 1, InputTokens: 3000, OutputTokens: 1300, CacheReadTokens: 200, CacheWriteTokens: 100, CostRecords: 1, CostUSD: 0.50, DurationMS: 6000}},
			{ProjectID: coretest.ProjB, UsageTotals: contract.UsageTotals{Records: 1, InputTokens: 100, OutputTokens: 50, CostRecords: 1, CostUSD: 0.10, DurationMS: 500}},
		},
		ByHost: []contract.UsageGroup{
			{HostID: "host_b", UsageTotals: contract.UsageTotals{Records: 2, UnavailableRecords: 1, InputTokens: 100, OutputTokens: 50, CostRecords: 1, CostUSD: 0.10, DurationMS: 500}},
			{HostID: "host_local", UsageTotals: contract.UsageTotals{Records: 2, InputTokens: 3000, OutputTokens: 1300, CacheReadTokens: 200, CacheWriteTokens: 100, CostRecords: 1, CostUSD: 0.50, DurationMS: 6000}},
		},
		ByDriverModel: []contract.UsageGroup{
			{DriverID: "claude-code", Model: "m-big", UsageTotals: contract.UsageTotals{Records: 1, InputTokens: 1000, OutputTokens: 500, CacheReadTokens: 200, CacheWriteTokens: 100, CostRecords: 1, CostUSD: 0.50, DurationMS: 4000}},
			{DriverID: "codex", Model: "m-small", UsageTotals: contract.UsageTotals{Records: 3, UnavailableRecords: 1, InputTokens: 2100, OutputTokens: 850, CostRecords: 1, CostUSD: 0.10, DurationMS: 2500}},
		},
		Decisions:  contract.DecisionStats{Opened: 3, Closed: 1, Open: 2, Turnaround: contract.DurationStats{Count: 1, MeanMS: 60_000, P50MS: 60_000, MaxMS: 60_000}},
		Reviews:    contract.ReviewStats{ReviewedTasks: 2, FirstPassTasks: 1, RemediatedTasks: 1, FirstPassRate: 0.5},
		StuckLoops: 1,
		Blocked:    1,
		Tasks: contract.TaskStats{Total: 4, Completed: 2, ByStatus: map[string]int{"active": 1, "done": 2, "parked_blocked": 1},
			CompletionTime: contract.DurationStats{Count: 2, MeanMS: 450_000, P50MS: 300_000, MaxMS: 600_000}},
	}
}

func TestRenderStatsHumanOutput(t *testing.T) {
	var out bytes.Buffer
	renderStats(&out, m9StatsResponseForOutputTest())
	const want = `stats generated: 2026-11-24T10:13:00Z
query: project=proj_a since=2026-11-24T10:00:00Z until=2026-11-24T10:10:00Z

USAGE
  seat runs: 4 total, 3 reported, 1 unavailable
  tokens: input 3100, output 1350, cache read 200, cache write 100
  cost USD: $0.6000 reported (2/3 reported runs priced; unknown is not free)
  seat time: 6.5s
  by project:
    PROJECT  RUNS  REPORTED  UNAVAIL  INPUT  OUTPUT  CACHE R/W  PRICED  COST USD
    proj_a   3     2         1        3000   1300    200/100    1       $0.5000
    proj_b   1     1         0        100    50      0/0        1       $0.1000
  by host:
    HOST        RUNS  REPORTED  UNAVAIL  INPUT  OUTPUT  CACHE R/W  PRICED  COST USD
    host_b      2     1         1        100    50      0/0        1       $0.1000
    host_local  2     2         0        3000   1300    200/100    1       $0.5000
  by driver/model:
    DRIVER/MODEL       RUNS  REPORTED  UNAVAIL  INPUT  OUTPUT  CACHE R/W  PRICED  COST USD
    claude-code/m-big  1     1         0        1000   500     200/100    1       $0.5000
    codex/m-small      3     2         1        2100   850     0/0        1       $0.1000

DECISIONS
  opened: 3, closed: 1, open: 2
  turnaround mean/p50/max: 1m0s/1m0s/1m0s (n=1)

REVIEWS
  reviewed tasks: 2 (1 first-pass, 1 remediated)
  first-pass rate: 50.0%

OPERATIONAL HEALTH
  tasks: 4 total, 2 completed
  by status: active=1, done=2, parked_blocked=1
  completion time mean/p50/max: 7m30s/5m0s/10m0s (n=2)
  stuck loops: 1
  blocked: 1
`
	text := out.String()
	if text != want {
		t.Errorf("rendered stats differ (-want +got):\nWANT:\n%s\nGOT:\n%s", want, text)
	}
	if strings.Contains(text, "\x1b[") {
		t.Errorf("terminal output contains ANSI escapes:\n%q", text)
	}
}

func TestM9StatsCLIAgainstTheRealAPI(t *testing.T) {
	env, url := newM9StatsServer(t)
	t0 := insertM9CLIStatsFixture(t, env)

	// Human-readable, unfiltered: every section and every non-empty breakdown is rendered.
	code, stdout, stderr := runM4CLI("stats", "--api", url, "--token", m9StatsOperatorToken)
	if code != 0 {
		t.Fatalf("stats exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	for _, want := range []string{
		"stats generated: 2026-11-24T10:00:00Z",
		"query: project=all since=beginning until=now",
		"seat runs: 4 total, 3 reported, 1 unavailable",
		"tokens: input 3100, output 1350, cache read 200, cache write 100",
		"cost USD: $0.6000 reported (2/3 reported runs priced; unknown is not free)",
		"by project:", "proj_a", "proj_b",
		"by host:", "host_local", "host_b",
		"by driver/model:", "claude-code/m-big", "codex/m-small",
		"opened: 3, closed: 1, open: 2",
		"reviewed tasks: 2 (1 first-pass, 1 remediated)",
		"first-pass rate: 50.0%",
		"tasks: 4 total, 2 completed",
		"by status: active=1, done=2, parked_blocked=1",
		"completion time mean/p50/max: 7m30s/5m0s/10m0s (n=2)",
		"stuck loops: 1",
		"blocked: 1",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("human stats output lacks %q:\n%s", want, stdout)
		}
	}

	// JSON with every filter: stdout is only the raw contract JSON, and the API
	// received the window and project the CLI put on the query string.
	since, until := t0, t0+700_000
	code, raw, stderr := runM4CLI("stats", "--project", coretest.ProjA, "--since", fmt.Sprint(since), "--until", fmt.Sprint(until), "--json", "--api", url, "--token", m9StatsOperatorToken)
	if code != 0 {
		t.Fatalf("stats --json exit %d\nstdout:\n%s\nstderr:\n%s", code, raw, stderr)
	}
	if !strings.HasPrefix(raw, "{") || !strings.HasSuffix(raw, "}\n") {
		t.Fatalf("--json output is not clean raw JSON:\n%q", raw)
	}
	var filtered contract.StatsResponse
	if err := json.Unmarshal([]byte(raw), &filtered); err != nil {
		t.Fatalf("decode --json output: %v\n%s", err, raw)
	}
	if filtered.Query.ProjectID != coretest.ProjA || filtered.Query.Since != since || filtered.Query.Until != until || filtered.Usage.Records != 3 || filtered.Tasks.Total != 3 {
		t.Fatalf("filtered stats: query %+v usage %+v tasks %+v", filtered.Query, filtered.Usage, filtered.Tasks)
	}

	// JSON without --project still carries every project.
	code, raw, stderr = runM4CLI("stats", "--json", "--api", url, "--token", m9StatsOperatorToken)
	if code != 0 {
		t.Fatalf("unfiltered stats --json exit %d: %s", code, stderr)
	}
	var unfiltered contract.StatsResponse
	if err := json.Unmarshal([]byte(raw), &unfiltered); err != nil {
		t.Fatalf("decode unfiltered --json output: %v", err)
	}
	if unfiltered.Query.ProjectID != "" || unfiltered.Usage.Records != 4 || len(unfiltered.ByProject) != 2 {
		t.Fatalf("unfiltered stats: query %+v usage %+v projects %+v", unfiltered.Query, unfiltered.Usage, unfiltered.ByProject)
	}

	// Human output with --project narrows the query and omits the other project's row.
	code, stdout, stderr = runM4CLI("stats", "--project", coretest.ProjA, "--api", url, "--token", m9StatsOperatorToken)
	if code != 0 {
		t.Fatalf("filtered human stats exit %d: %s", code, stderr)
	}
	if !strings.Contains(stdout, "query: project=proj_a ") || !strings.Contains(stdout, "seat runs: 3 total, 2 reported, 1 unavailable") {
		t.Fatalf("filtered human stats output:\n%s", stdout)
	}
	if strings.Contains(stdout, "proj_b") {
		t.Fatalf("filtered human stats included proj_b:\n%s", stdout)
	}
}

func TestM9StatsCLIRejectsBadFlagsBeforeCallingTheAPI(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"positional argument": {[]string{"stats", "extra"}, "does not accept positional arguments"},
		"negative since":      {[]string{"stats", "--since", "-1"}, "must be non-negative"},
		"negative until":      {[]string{"stats", "--until", "-1"}, "must be non-negative"},
		"until before since":  {[]string{"stats", "--since", "2000", "--until", "1000"}, "must be after --since"},
		"equal window":        {[]string{"stats", "--since", "1000", "--until", "1000"}, "must be after --since"},
	} {
		code, _, stderr := runM4CLI(tc.args...)
		if code != 2 || !strings.Contains(stderr, tc.want) {
			t.Errorf("%s: exit %d stderr %q, want exit 2 containing %q", name, code, stderr, tc.want)
		}
	}
}

// A total nobody could price is unknown, never free: with no priced run the cost
// renders "unknown" in the summary and in every breakdown row, while a priced
// run whose cost really was zero still renders $0.0000.
func TestRenderStatsUnknownCostIsNeverZeroDollars(t *testing.T) {
	var out bytes.Buffer
	renderStats(&out, contract.StatsResponse{
		Usage:         contract.UsageTotals{Records: 3, UnavailableRecords: 1, InputTokens: 10, OutputTokens: 5, CostRecords: 0},
		ByProject:     []contract.UsageGroup{{ProjectID: coretest.ProjA, UsageTotals: contract.UsageTotals{Records: 2, UnavailableRecords: 1, InputTokens: 10, OutputTokens: 5}}, {ProjectID: coretest.ProjB, UsageTotals: contract.UsageTotals{Records: 1, CostRecords: 1}}},
		ByHost:        []contract.UsageGroup{{HostID: "host_local", UsageTotals: contract.UsageTotals{Records: 3, UnavailableRecords: 1}}},
		ByDriverModel: []contract.UsageGroup{{DriverID: "codex", Model: "m-small", UsageTotals: contract.UsageTotals{Records: 3, UnavailableRecords: 1}}},
		Tasks:         contract.TaskStats{ByStatus: map[string]int{}},
	})
	text := out.String()
	for _, want := range []string{
		"cost USD: unknown reported (0/2 reported runs priced; unknown is not free)",
		"proj_a   2     1         1        10     5       0/0        0       unknown",
		"proj_b   1     1         0        0      0       0/0        1       $0.0000", // priced at zero is still $0.0000
		"host_local  3     2         1        0      0       0/0        0       unknown",
		"codex/m-small  3     2         1        0      0       0/0        0       unknown",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if n := strings.Count(text, "$0.0000"); n != 1 {
		t.Errorf("$0.0000 appears %d times, want exactly the one priced-at-zero row:\n%s", n, text)
	}
}

// A group with no reported run has unknown token totals: "-", never 0.
func TestRenderStatsUnreportedTokensAreADash(t *testing.T) {
	var out bytes.Buffer
	renderStats(&out, contract.StatsResponse{
		Usage:         contract.UsageTotals{Records: 2, UnavailableRecords: 2},
		ByDriverModel: []contract.UsageGroup{{DriverID: "codex", Model: "m", UsageTotals: contract.UsageTotals{Records: 2, UnavailableRecords: 2}}},
		Tasks:         contract.TaskStats{ByStatus: map[string]int{}},
	})
	text := out.String()
	for _, want := range []string{"tokens: input -, output -, cache read -, cache write -", "codex/m       2     0         2        -      -       -/-        0       unknown"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
}
