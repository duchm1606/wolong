package cli

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/api"
	"github.com/duchoang/wolong/internal/core/coretest"
)

// The M4 CLI tests elsewhere in this package run against hand-written stub
// servers, which can only prove that the CLI agrees with the stub. These drive
// cli.Run against the real api.NewServer over real HTTP on a real ledger, so a
// drift between internal/cli and internal/api in paths, bodies, auth or the
// shapes of the answers fails here.

const (
	e2eOperatorToken  = "m4-e2e-operator-token"
	e2eServiceToken   = "m4-e2e-service-token"
	e2eConnectorToken = "m4-e2e-connector-token"
)

func newM4E2E(t *testing.T) (*coretest.Env, string) {
	t.Helper()
	env := coretest.New(t)
	srv, err := api.NewServer(api.Config{
		Store: env.St, Engine: env.E, Harnesses: env.Reg,
		Tokens:          map[string]string{e2eOperatorToken: coretest.Alice, e2eServiceToken: coretest.Lead},
		ConnectorTokens: map[string][]string{e2eConnectorToken: {coretest.ConnA}},
		Now:             env.Clk.Now, SSEKeepAlive: time.Second, SSEDebounce: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(func() { srv.Close(); ts.Close() })
	return env, ts.URL
}

func TestM4CLIAgainstTheRealAPI(t *testing.T) {
	env, url := newM4E2E(t)

	// ingest-signal: a direct-flag signal over the connector token opens a task in the ledger.
	code, stdout, stderr := runM4CLI("ingest-signal",
		"--title", "Fix payment reconciliation", "--body", "Investigate the failed webhook.",
		"--ref", "PAY-184", "--kind", "work_requested", "--connection", coretest.ConnA,
		"--source-event-id", "m4-e2e-1", "--api", url, "--token", e2eConnectorToken)
	if code != 0 {
		t.Fatalf("ingest-signal exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	for _, want := range []string{"signal accepted", "sourceEventId: m4-e2e-1", "created: true", "taskId: task_"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("ingest-signal output lacks %q:\n%s", want, stdout)
		}
	}
	if n := env.Count(`SELECT COUNT(*) FROM tasks`); n != 1 {
		t.Fatalf("the real ledger holds %d tasks, want 1", n)
	}
	taskID := env.Str(`SELECT task_id FROM tasks LIMIT 1`)
	if !strings.Contains(stdout, "taskId: "+taskID) {
		t.Fatalf("the CLI reported a task other than the ledger's %s:\n%s", taskID, stdout)
	}
	// the same sourceEventId again is a dedup, not a second task
	code, stdout, _ = runM4CLI("ingest-signal", "--title", "Fix payment reconciliation", "--ref", "PAY-184",
		"--kind", "work_requested", "--connection", coretest.ConnA, "--source-event-id", "m4-e2e-1", "--api", url, "--token", e2eConnectorToken)
	if code != 0 || env.Count(`SELECT COUNT(*) FROM tasks`) != 1 {
		t.Fatalf("replayed signal: exit %d tasks=%d\n%s", code, env.Count(`SELECT COUNT(*) FROM tasks`), stdout)
	}
	// an operator token is not a connector credential for this connection
	if code, _, _ := runM4CLI("ingest-signal", "--title", "x", "--ref", "PAY-1", "--connection", coretest.ConnA, "--api", url, "--token", "wrong"); code == 0 {
		t.Fatal("a bad token must fail")
	}

	// tail: the CLI reads the real curated tail of the task it just caused.
	code, stdout, stderr = runM4CLI("tail", taskID, "--api", url, "--token", e2eOperatorToken)
	if code != 0 {
		t.Fatalf("tail exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "taskId: "+taskID) || !strings.Contains(stdout, "lifecycleTier:") || !strings.Contains(stdout, "availability:") {
		t.Fatalf("tail output:\n%s", stdout)
	}
	code, raw, stderr := runM4CLI("tail", taskID, "--json", "--api", url, "--token", e2eOperatorToken)
	if code != 0 {
		t.Fatalf("tail --json exit %d: %s", code, stderr)
	}
	var tv struct {
		TaskID string `json:"taskId"`
	}
	if err := json.Unmarshal([]byte(raw), &tv); err != nil || tv.TaskID != taskID {
		t.Fatalf("tail --json: %v\n%s", err, raw)
	}
	if code, _, _ := runM4CLI("tail", "task_nope", "--api", url, "--token", e2eOperatorToken); code == 0 {
		t.Fatal("tailing an unknown task must fail")
	}

	// top --once: the real ViewDoc, rendered.
	code, stdout, stderr = runM4CLI("top", "--once", "--api", url, "--token", e2eOperatorToken)
	if code != 0 {
		t.Fatalf("top --once exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	for _, want := range []string{"snapshotEtag:", "TASK ID", taskID, "principal: " + coretest.Alice + " (human)"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("top --once lacks %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "\x1b[") {
		t.Fatalf("non-TTY output has ANSI escapes:\n%q", stdout)
	}
}

func TestM4CLIConfigAgainstTheRealAPI(t *testing.T) {
	env, url := newM4E2E(t)
	route := `{"routes":[{"role":"lead","driverId":"claude-code"}]}`

	// never written: rev 0
	code, stdout, stderr := runM4CLI("config", "get", "routing", "--api", url, "--token", e2eOperatorToken)
	if code != 0 || !strings.Contains(stdout, "resource: routing") || !strings.Contains(stdout, "configRev: 0") {
		t.Fatalf("config get exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}

	// a route is a lateral change: a human's PUT is queued for the next boundary
	code, stdout, stderr = runM4CLI("config", "put", "routing", "--expected-rev", "0", "--json", route, "--reason", "route leads", "--api", url, "--token", e2eOperatorToken)
	if code != 0 {
		t.Fatalf("config put exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	for _, want := range []string{"config routing/default accepted at revision 1", "direction: lateral", "status: accepted_next_boundary"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("config put output lacks %q:\n%s", want, stdout)
		}
	}
	if env.Count(`SELECT COUNT(*) FROM config_pending WHERE resource='routing'`) != 1 {
		t.Fatal("the real ledger must hold the queued change")
	}
	code, stdout, stderr = runM4CLI("config", "get", "routing", "--api", url, "--token", e2eOperatorToken)
	if code != 0 || !strings.Contains(stdout, "configRev: 1") || !strings.Contains(stdout, "pending: 1") || !strings.Contains(stdout, "direction: lateral") {
		t.Fatalf("config get after put: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}

	// a stale revision is a recorded conflict (409), reported as a failure
	code, _, stderr = runM4CLI("config", "put", "routing", "--expected-rev", "0", "--json", route, "--api", url, "--token", e2eOperatorToken)
	if code == 0 || !strings.Contains(stderr, "stale_config_rev") {
		t.Fatalf("a stale expectedConfigRev must fail with its code: exit %d stderr=%q", code, stderr)
	}
	if env.Count(`SELECT COUNT(*) FROM events WHERE kind='config.conflict'`) != 1 {
		t.Fatal("the conflict must be audited in the real ledger")
	}
	// a service principal may not make a lateral change: refused with a recorded denial
	code, _, stderr = runM4CLI("config", "put", "routing", "--expected-rev", "1", "--json", `{"routes":[{"role":"reviewer","driverId":"claude-code"}]}`, "--api", url, "--token", e2eServiceToken)
	if code == 0 || !strings.Contains(stderr, "human_principal_required") {
		t.Fatalf("a service principal must be refused: exit %d stderr=%q", code, stderr)
	}
	if env.Count(`SELECT COUNT(*) FROM events WHERE kind='config.denied' AND principal_id=?`, coretest.Lead) != 1 {
		t.Fatal("the denial must be audited in the real ledger")
	}

	// per-connection config: list and keyed get
	code, stdout, stderr = runM4CLI("config", "get", "connections", "--api", url, "--token", e2eOperatorToken)
	if code != 0 || !strings.Contains(stdout, "connections: 3") || !strings.Contains(stdout, "resourceKey: "+coretest.ConnA) {
		t.Fatalf("config connections list: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	code, stdout, stderr = runM4CLI("config", "get", "connections", "--key", coretest.ConnA, "--api", url, "--token", e2eOperatorToken)
	if code != 0 || !strings.Contains(stdout, "resourceKey: "+coretest.ConnA) {
		t.Fatalf("config get connection: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}

	// a tighten (lower the rate limit) is effective at once and reaches the live connection
	conn := `{"enabled":true,"primaryDecisionChannel":true,"mirrorDecisionStatus":false,"targetChannelId":"","targetThreadId":"","rateLimit":{"rpm":30,"burst":10},"circuitBreaker":{"consecutiveFailures":5,"cooldownSec":120}}`
	code, stdout, stderr = runM4CLI("config", "put", "connections", "--key", coretest.ConnA, "--expected-rev", "0", "--json", conn, "--api", url, "--token", e2eOperatorToken)
	if code != 0 || !strings.Contains(stdout, "direction: tighten") || !strings.Contains(stdout, "status: effective") {
		t.Fatalf("config put connection: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if got := env.Count(`SELECT rate_limit_rpm FROM connections WHERE connection_id=?`, coretest.ConnA); got != 30 {
		t.Fatalf("the tighten did not reach the live connection: rpm=%d", got)
	}
}

// --bd-state-file names one file, so it is refused where it could not be honoured
// (without a baseline to persist, or shared by several connections).
func TestWorkerBdStateFileFlagValidation(t *testing.T) {
	base := []string{"worker", "--adapter", "beads", "--token", "t", "--api", "http://127.0.0.1:1"}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"without a baseline":  {[]string{"--connection", "c1", "--bd-state-file", "/tmp/x.json"}, "only applies with --bd-seed-baseline"},
		"several connections": {[]string{"--connection", "c1,c2", "--bd-seed-baseline", "--bd-state-file", "/tmp/x.json"}, "exactly one --connection"},
	} {
		code, _, stderr := runM4CLI(append(append([]string{}, base...), tc.args...)...)
		if code != 2 || !strings.Contains(stderr, tc.want) {
			t.Errorf("%s: exit %d stderr=%q, want exit 2 mentioning %q", name, code, stderr, tc.want)
		}
	}
}
