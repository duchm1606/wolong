package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	viewpkg "github.com/duchoang/wolong/internal/view"
)

func strp(s string) *string { return &s }

// A stop is only ever shown as one of the three ledger states; nothing is
// rendered as "killed", and an unknown value is quoted and flagged, not trusted.
func TestStopStateRenderingNeverSaysKilled(t *testing.T) {
	for _, s := range []contract.StopState{contract.StopRequested, contract.StopHostConfirmed, contract.StopLeaseRevoked} {
		if got := renderStopState(strp(string(s))); got != string(s) {
			t.Errorf("renderStopState(%q)=%q, want it verbatim", s, got)
		}
	}
	if got := renderStopState(nil); got != "-" {
		t.Errorf("no stop rendered as %q", got)
	}
	for _, bogus := range []string{"killed", "KILLED", "stopped", "host_confirmed_stopped\nstatus: active", "\x1b[31mkilled"} {
		got := renderStopState(strp(bogus))
		if !strings.HasPrefix(got, "unrecognized:") || strings.ContainsAny(got, "\n\x1b") {
			t.Errorf("renderStopState(%q)=%q: an unknown state must be quoted and flagged", bogus, got)
		}
	}
}

func hostileDoc() viewpkg.Doc {
	dl := int64(1_000_000 + 90_000)
	return viewpkg.Doc{
		Version: viewpkg.Version, GeneratedAt: 1_000_000,
		Principal: viewpkg.Principal{PrincipalID: "usr_x", PrincipalKind: "human"},
		Hosts:     []viewpkg.Host{{HostID: hostile, Status: "partitioned", Harnesses: []string{hostile}, QuotaUsed: 1, QuotaLimit: 4, OpenTasksCount: 1, OpenTasksLimit: 8, LastHeartbeatAt: 940_000}},
		Board: viewpkg.Board{Rows: []viewpkg.Row{{
			TaskID: "task_1", ProjectID: "proj_a", Status: "frozen_partition", LifecycleTier: "ACTIVE", Title: hostile, HomeHostID: hostile,
			WriteAuthority: true, LeaseEpoch: 3, StopState: strp(hostile), WaitingReason: hostile, WaitDeadlineAt: &dl,
		}}},
		Alerts:  []viewpkg.Alert{{Kind: "host_partition", Severity: "critical", SubjectID: hostile, Message: hostile}},
		Details: map[string]viewpkg.TaskDetail{},
	}
}

// Server-supplied host and task fields stay escaped in ps, why and doctor.
func TestHostAndStopFieldsStayEscaped(t *testing.T) {
	doc := hostileDoc()
	var ps, why, doctor strings.Builder
	renderPS(&ps, doc)
	if err := renderWhy(&why, doc, "task_1"); err != nil {
		t.Fatal(err)
	}
	degraded := reportHosts(&doctor, doc)
	for name, out := range map[string]string{"ps": ps.String(), "why": why.String(), "doctor": doctor.String()} {
		assertNoTerminalInjection(t, name, out)
		if !strings.Contains(out, `\n`) {
			t.Errorf("%s does not show the escaped newline:\n%s", name, out)
		}
	}
	if len(degraded) != 2 || !strings.Contains(strings.Join(degraded, "|"), "partitioned") {
		t.Fatalf("degraded=%v", degraded)
	}
	assertNoTerminalInjection(t, "degraded", strings.Join(degraded, "\n"))
	wantContains(t, "ps", ps.String(), "HOST ID", "1/4", "1m0s ago", "(in 1m30s)")
	wantContains(t, "why", why.String(), "lease epoch: 3", "wait deadline: ", "(in 1m30s)")
}

func TestRenderTaskCommandAndWaitDeadlines(t *testing.T) {
	var b strings.Builder
	renderTaskCommand(&b, contract.CmdStop, taskCommandResult{TaskID: "task_1", Status: "active", LifecycleTier: "ACTIVE", StopState: strp("stop_requested"), LeaseEpoch: 1, HomeHostID: "host_local"})
	wantContains(t, "stop output", b.String(), "task task_1: stop applied", "stop state: stop_requested", "lease epoch: 1", "home host: host_local", "Nothing is confirmed stopped")
	if strings.Contains(strings.ToLower(b.String()), "killed") {
		t.Fatalf("stop output says killed:\n%s", b.String())
	}
	past := int64(100_000)
	if got := renderDeadline(&past, 103_000); !strings.Contains(got, "expired 3s ago") {
		t.Fatalf("passed deadline rendered %q", got)
	}
	if got := renderDeadline(nil, 1); got != "-" {
		t.Fatalf("no deadline rendered %q", got)
	}
}

func TestHostOptionsValidation(t *testing.T) {
	if err := defaultHostOptions().validate(); err != nil {
		t.Fatalf("defaults invalid: %v", err)
	}
	cases := map[string]func(o *hostOptions){
		"negative heartbeat interval":       func(o *hostOptions) { o.heartbeatInterval = -time.Second },
		"heartbeat not faster than timeout": func(o *hostOptions) { o.heartbeatInterval, o.heartbeatTimeout = 30*time.Second, 30*time.Second },
		"heartbeat slower than timeout":     func(o *hostOptions) { o.heartbeatInterval, o.heartbeatTimeout = time.Minute, 30*time.Second },
		"zero timeout":                      func(o *hostOptions) { o.heartbeatTimeout = 0 },
		"negative partition ttl":            func(o *hostOptions) { o.partitionTTL = -1 },
		"zero archive grace":                func(o *hostOptions) { o.archiveGrace = 0 },
		"zero host sweep interval":          func(o *hostOptions) { o.hostSweepInterval = 0 },
		"negative lifecycle sweep interval": func(o *hostOptions) { o.lifecycleSweepInterval = -time.Second },
	}
	for name, mut := range cases {
		o := defaultHostOptions()
		mut(&o)
		if err := o.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// 0 hands host_local's liveness to an external agent: valid.
	o := defaultHostOptions()
	o.heartbeatInterval = 0
	if err := o.validate(); err != nil {
		t.Fatalf("heartbeat-interval 0: %v", err)
	}
}

func TestServeHostFlagValidationAndWorkerClaimTTLBounds(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"negative heartbeat interval", []string{"serve", "--db", "x.db", "--heartbeat-interval", "-1s"}, "--heartbeat-interval must not be negative"},
		{"heartbeat >= timeout", []string{"serve", "--db", "x.db", "--heartbeat-interval", "40s"}, "must be shorter than --heartbeat-timeout"},
		{"zero timeout", []string{"serve", "--db", "x.db", "--heartbeat-timeout", "0s"}, "must be positive"},
		{"zero partition ttl", []string{"serve", "--db", "x.db", "--partition-ttl", "0s"}, "must be positive"},
		{"zero archive grace", []string{"serve", "--db", "x.db", "--archive-grace", "0s"}, "must be positive"},
		{"zero host sweep", []string{"serve", "--db", "x.db", "--host-sweep-interval", "0s"}, "--host-sweep-interval"},
		{"zero lifecycle sweep", []string{"serve", "--db", "x.db", "--lifecycle-sweep-interval", "0s"}, "--lifecycle-sweep-interval"},
		// claim-ttl: whole milliseconds, one hour at most, exactly what the outbound API accepts.
		{"claim-ttl zero", []string{"worker", "--token", "t", "--connection", "c", "--claim-ttl", "0s"}, "--claim-ttl must be between 1ms and 1h0m0s"},
		{"claim-ttl below 1ms", []string{"worker", "--token", "t", "--connection", "c", "--claim-ttl", "999µs"}, "--claim-ttl must be between 1ms and 1h0m0s"},
		{"claim-ttl negative", []string{"worker", "--token", "t", "--connection", "c", "--claim-ttl", "-5s"}, "--claim-ttl must be between"},
		{"claim-ttl above 1h", []string{"worker", "--token", "t", "--connection", "c", "--claim-ttl", "1h0m1s"}, "--claim-ttl must be between"},
		{"claim-ttl way above 1h", []string{"worker", "--token", "t", "--connection", "c", "--claim-ttl", "24h"}, "--claim-ttl must be between"},
		// The limits themselves pass the range check and fail on the next rule instead.
		{"claim-ttl exactly 1ms is in range", []string{"worker", "--token", "t", "--connection", "c", "--claim-ttl", "1ms", "--attempt-timeout", "5s"}, "must exceed --attempt-timeout"},
		{"claim-ttl exactly 1h is in range", []string{"worker", "--token", "t", "--connection", "c", "--claim-ttl", "1h", "--adapter", "slack"}, "unknown adapter"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out, errb lockedBuffer
			// A regression that lets a bad value through would start a real worker
			// that never returns; fail instead of hanging.
			codeCh := make(chan int, 1)
			go func() { codeCh <- Run(c.args, &out, &errb) }()
			var code int
			select {
			case code = <-codeCh:
			case <-time.After(5 * time.Second):
				t.Fatalf("`wolong %s` was accepted and kept running (stderr %q); want exit 2 containing %q", strings.Join(c.args, " "), errb.String(), c.want)
			}
			if code != 2 || !strings.Contains(errb.String(), c.want) {
				t.Fatalf("exit %d, stderr %q (want 2 containing %q)", code, errb.String(), c.want)
			}
			if strings.Contains(c.name, "is in range") && strings.Contains(errb.String(), "--claim-ttl must be between") {
				t.Fatalf("a limit value was rejected by the range check: %s", errb.String())
			}
		})
	}
}

func TestCommandArgumentValidation(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"stop without a task", []string{"stop"}, "stop requires exactly one <taskId>"},
		{"stop with two tasks", []string{"stop", "a", "b"}, "exactly one <taskId>"},
		{"drain without a host", []string{"drain"}, "drain requires exactly one <hostId>"},
		{"declare-dead without a host", []string{"host", "declare-dead", "--reason", "x"}, "exactly one <hostId>"},
		{"declare-dead without a reason", []string{"host", "declare-dead", "h"}, `requires --reason`},
		{"host without a subcommand", []string{"host"}, "requires a subcommand"},
		{"unknown host subcommand", []string{"host", "bury", "h"}, "unknown host subcommand"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out, errb lockedBuffer
			if code := Run(c.args, &out, &errb); code != 2 || !strings.Contains(errb.String(), c.want) {
				t.Fatalf("exit %d, stderr %q (want 2 containing %q)", code, errb.String(), c.want)
			}
		})
	}
}

func TestLocalTokenFileIssuesDisjointHostToken(t *testing.T) {
	db := filepath.Join(t.TempDir(), "ledger.db")
	f, path, err := ensureLocalTokenFile(db)
	if err != nil {
		t.Fatal(err)
	}
	if f.Host.HostID != "host_local" || f.Host.Token == "" {
		t.Fatalf("host credential: %+v", f.Host)
	}
	for name, tok := range map[string]string{"human": f.Human.Token, "service": f.Service.Token, "connector": f.Connector.Token} {
		if tok == f.Host.Token {
			t.Fatalf("host token reuses the %s token", name)
		}
	}
	if _, ok := f.tokenMap()[f.Host.Token]; ok {
		t.Fatal("host token is accepted as an Operator token")
	}
	if _, ok := f.connectorTokenMap()[f.Host.Token]; ok {
		t.Fatal("host token is accepted as a connector token")
	}
	if got := f.hostTokenMap()[f.Host.Token]; len(got) != 1 || got[0] != "host_local" {
		t.Fatalf("host binding: %v", got)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file %v mode %v", err, info)
	}
	if again, _, err := ensureLocalTokenFile(db); err != nil || again != f {
		t.Fatalf("token file is not stable across restarts: %v", err)
	}
	// A file that reuses the host token for another credential does not validate.
	bad := f
	bad.Host.Token = f.Connector.Token
	if err := bad.validate(); err == nil {
		t.Fatal("a reused host token validated")
	}
}

// A Milestone 2 token file (connector token, no host token) keeps every existing
// credential and gains a host token; plain serve refuses it.
func TestPreHostTokenFileIsUpgradedOnBootstrap(t *testing.T) {
	db := filepath.Join(t.TempDir(), "ledger.db")
	m2 := `{"warning":"w","human":{"principalId":"usr_local_human","token":"human-tok"},"service":{"principalId":"svc_local_ingress","token":"service-tok"},"connector":{"connectionId":"conn_local","token":"conn-tok"}}`
	path := tokenFilePath(db)
	if err := os.WriteFile(path, []byte(m2), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareDaemon(context.Background(), db, daemonOptions{hosts: defaultHostOptions()}); err == nil || !strings.Contains(err.Error(), "--bootstrap-local") {
		t.Fatalf("serve without bootstrap accepted a host-token-less file: %v", err)
	}
	f, _, err := ensureLocalTokenFile(db)
	if err != nil {
		t.Fatal(err)
	}
	if f.Human.Token != "human-tok" || f.Service.Token != "service-tok" || f.Connector.Token != "conn-tok" || f.Host.HostID != "host_local" || f.Host.Token == "" {
		t.Fatalf("upgrade lost or missed credentials: %+v", f)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("upgraded token file mode: %v %v", err, info)
	}
	if _, err := readLocalTokenFile(path); err != nil {
		t.Fatalf("upgraded file does not validate: %v", err)
	}
}

// startLocalLedger prepares a bootstrapped daemon in-process and a human-granted
// write task homed on host_local.
func startLocalLedger(t *testing.T, hosts hostOptions) (*daemonParts, string) {
	t.Helper()
	db := filepath.Join(t.TempDir(), "ledger.db")
	parts, err := prepareDaemon(context.Background(), db, daemonOptions{bootstrap: true, hosts: hosts})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { parts.close() })
	ctx := context.Background()
	sig, err := sampleSignal()
	if err != nil {
		t.Fatal(err)
	}
	res, err := parts.engine.IngestSignal(ctx, sig)
	if err != nil || res.DecisionID == "" {
		t.Fatalf("ingest: %+v %v", res, err)
	}
	if _, err := parts.engine.ResolveDecision(ctx, core.Caller{PrincipalID: localHumanPrincipal}, core.ResolveRequest{DecisionID: res.DecisionID, ExpectedDecisionRevision: 1, ChoiceID: core.ChoiceGrantWrite}); err != nil {
		t.Fatal(err)
	}
	return parts, res.TaskID
}

func taskStatus(t *testing.T, parts *daemonParts, id string) string {
	t.Helper()
	var s string
	if err := parts.store.DB().QueryRow(`SELECT status FROM tasks WHERE task_id=?`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// The daemon's own host_local heartbeat reports the leases the ledger records,
// so a partitioned local host reconnects and its frozen tasks resume; a bare
// heartbeat would leave them frozen.
func TestLocalHeartbeatReportsHeldLeasesSoAPartitionHeals(t *testing.T) {
	hosts := defaultHostOptions()
	hosts.heartbeatTimeout, hosts.heartbeatInterval = 150*time.Millisecond, 50*time.Millisecond
	parts, task := startLocalLedger(t, hosts)
	ctx := context.Background()
	if got := taskStatus(t, parts, task); got != "active" {
		t.Fatalf("granted task is %s", got)
	}
	time.Sleep(250 * time.Millisecond)
	sweep, err := parts.engine.SweepHosts(ctx)
	if err != nil || sweep.Partitioned != 1 || sweep.Frozen != 1 {
		t.Fatalf("sweep %+v %v", sweep, err)
	}
	if got := taskStatus(t, parts, task); got != "frozen_partition" {
		t.Fatalf("task is %s", got)
	}
	// Control: liveness without held leases reconnects the host but strands the task.
	if _, err := parts.engine.HostHeartbeat(ctx, localHostID, contract.HostHeartbeat{}); err != nil {
		t.Fatal(err)
	}
	if got := taskStatus(t, parts, task); got != "frozen_partition" {
		t.Fatalf("a heartbeat with no held leases resumed the task (%s)", got)
	}
	// Partition again, then the daemon's heartbeat.
	time.Sleep(250 * time.Millisecond)
	if _, err := parts.engine.SweepHosts(ctx); err != nil {
		t.Fatal(err)
	}
	if err := localHeartbeat(ctx, parts.store, parts.engine); err != nil {
		t.Fatal(err)
	}
	if got := taskStatus(t, parts, task); got != "active" {
		t.Fatalf("localHeartbeat did not resume the frozen task (%s)", got)
	}
}

// A declared-dead local host is refused: the daemon reports it instead of
// quietly pretending the host is alive.
func TestLocalHeartbeatReportsADeadHost(t *testing.T) {
	hosts := defaultHostOptions()
	hosts.heartbeatTimeout = 100 * time.Millisecond
	parts, _ := startLocalLedger(t, hosts)
	ctx := context.Background()
	time.Sleep(200 * time.Millisecond)
	if err := parts.engine.HostCommand(ctx, core.Caller{PrincipalID: localHumanPrincipal}, localHostID, contract.HostCmdDeclareDead, "test"); err != nil {
		t.Fatal(err)
	}
	if err := localHeartbeat(ctx, parts.store, parts.engine); err == nil || !strings.Contains(err.Error(), "declared dead") {
		t.Fatalf("localHeartbeat on a dead host: %v", err)
	}
}

func TestLocalTeardownHooks(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspaces")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	h := localTeardownHooks{root: root}
	ctx := context.Background()
	mk := func(name string) string {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "work.txt"), []byte("unsaved"), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	exists := func(p string) bool { _, err := os.Lstat(p); return err == nil }

	// No checkpoint on record: the archive is aborted and the workspace is untouched.
	ws := mk("t1")
	if _, err := h.Checkpoint(ctx, contract.CheckpointRequest{HostID: localHostID, TaskID: "t1", WorkspacePath: ws}); err == nil {
		t.Fatal("checkpointed a workspace with no recorded WIP branch")
	}
	if !exists(filepath.Join(ws, "work.txt")) {
		t.Fatal("a refused checkpoint touched the workspace")
	}
	// A recorded checkpoint lets teardown reclaim it, through internal/lifecycle.
	res, err := h.Checkpoint(ctx, contract.CheckpointRequest{HostID: localHostID, TaskID: "t1", WorkspacePath: ws, WIPBranch: "wip/t1"})
	if err != nil || res.WIPBranch != "wip/t1" || res.WorkspacePath != ws {
		t.Fatalf("checkpoint %+v %v", res, err)
	}
	if err := h.Teardown(ctx, contract.TeardownRequest{HostID: localHostID, TaskID: "t1", WorkspacePath: ws}); err != nil {
		t.Fatal(err)
	}
	if exists(ws) {
		t.Fatal("teardown left the workspace behind")
	}
	// Repeating is a no-op; nothing to preserve and nothing to reclaim is fine.
	if err := h.Teardown(ctx, contract.TeardownRequest{HostID: localHostID, TaskID: "t1", WorkspacePath: ws}); err != nil {
		t.Fatalf("second teardown: %v", err)
	}
	if _, err := h.Checkpoint(ctx, contract.CheckpointRequest{HostID: localHostID, TaskID: "t0"}); err != nil {
		t.Fatalf("checkpoint with no workspace: %v", err)
	}
	if err := h.Teardown(ctx, contract.TeardownRequest{HostID: localHostID, TaskID: "t0"}); err != nil {
		t.Fatalf("teardown with no workspace: %v", err)
	}

	// Paths outside the root, the root itself, and symlinks are refused at the checkpoint, even with a WIP branch.
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "precious"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"outside the root": outside, "the root itself": root, "a symlink": link, "relative": "workspaces/t2", "dotdot": filepath.Join(root, "..", "x")} {
		if _, err := h.Checkpoint(ctx, contract.CheckpointRequest{HostID: localHostID, TaskID: "tx", WorkspacePath: path, WIPBranch: "wip/x"}); err == nil {
			t.Errorf("checkpoint accepted %s (%s)", name, path)
		}
		if err := h.Teardown(ctx, contract.TeardownRequest{HostID: localHostID, TaskID: "tx", WorkspacePath: path}); err == nil {
			t.Errorf("teardown accepted %s (%s)", name, path)
		}
	}
	if !exists(filepath.Join(outside, "precious")) || !exists(root) {
		t.Fatal("a refused teardown removed something outside its remit")
	}
}

// End to end through the real Engine: a due archive with no recorded checkpoint
// aborts, leaves the workspace and the task alone, and raises
// archive_checkpoint_failed; with a recorded checkpoint it is archived and the
// workspace is reclaimed.
func TestLifecycleSweepWithLocalHooksThroughCore(t *testing.T) {
	hosts := defaultHostOptions()
	hosts.archiveGrace = 50 * time.Millisecond
	parts, task := startLocalLedger(t, hosts)
	ctx := context.Background()
	human := core.Caller{PrincipalID: localHumanPrincipal}
	root := filepath.Join(t.TempDir(), "workspaces")
	ws := filepath.Join(root, task)
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "work.txt"), []byte("unsaved"), 0o600); err != nil {
		t.Fatal(err)
	}
	hooks := localTeardownHooks{root: root}
	// The home host reports where the workspace lives but has saved no WIP branch.
	if _, err := parts.engine.ReportCheckpoint(ctx, localHostID, contract.CheckpointReport{TaskID: task, LeaseEpoch: 1, WorkspacePath: ws}); err != nil {
		t.Fatal(err)
	}
	if _, err := parts.engine.TaskCommand(ctx, human, task, contract.CmdPause); err != nil {
		t.Fatal(err)
	}
	if _, err := parts.engine.TaskCommand(ctx, human, task, contract.CmdArchive); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	res, err := parts.engine.SweepLifecycle(ctx, hooks)
	if err != nil || res.Aborted != 1 || res.Archived != 0 {
		t.Fatalf("sweep without a checkpoint: %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(ws, "work.txt")); err != nil {
		t.Fatalf("the aborted archive touched the workspace: %v", err)
	}
	var n int
	if err := parts.store.DB().QueryRow(`SELECT COUNT(*) FROM alerts WHERE kind='archive_checkpoint_failed'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("archive_checkpoint_failed alerts=%d %v", n, err)
	}
	// Doctor surfaces it as degraded.
	if doc := buildDoc(t, parts); len(reportHosts(io.Discard, doc)) == 0 {
		t.Fatal("doctor does not flag a live archive_checkpoint_failed alert")
	}

	// The host saves a checkpoint; a new archive request succeeds.
	if _, err := parts.engine.ReportCheckpoint(ctx, localHostID, contract.CheckpointReport{TaskID: task, LeaseEpoch: 1, WorkspacePath: ws, WIPBranch: "wip/" + task}); err != nil {
		t.Fatal(err)
	}
	if _, err := parts.engine.TaskCommand(ctx, human, task, contract.CmdArchive); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	res, err = parts.engine.SweepLifecycle(ctx, hooks)
	if err != nil || res.Archived != 1 {
		t.Fatalf("sweep with a checkpoint: %+v %v", res, err)
	}
	if _, err := os.Stat(ws); !os.IsNotExist(err) {
		t.Fatalf("the archived task's workspace was not reclaimed: %v", err)
	}
	var tier string
	if err := parts.store.DB().QueryRow(`SELECT lifecycle_tier FROM tasks WHERE task_id=?`, task).Scan(&tier); err != nil || tier != "ARCHIVED" {
		t.Fatalf("tier=%s %v", tier, err)
	}
}

func buildDoc(t *testing.T, parts *daemonParts) viewpkg.Doc {
	t.Helper()
	doc, err := viewpkg.Build(context.Background(), parts.store, localHumanPrincipal, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// The daemon's own heartbeat keeps host_local online far past the timeout, and
// the daemon stops its sweeps cleanly on SIGTERM (startDaemon's cleanup asserts
// a clean exit).
func TestCompiledDaemonHeartbeatsLocalHost(t *testing.T) {
	tmp := t.TempDir()
	bin := buildWolong(t, tmp)
	dbPath := filepath.Join(tmp, "ledger.db")
	daemon := startDaemonWith(t, bin, dbPath, freeLocalAddr(t), "--heartbeat-interval", "100ms", "--heartbeat-timeout", "600ms", "--host-sweep-interval", "100ms", "--lifecycle-sweep-interval", "100ms")
	tk := readBootstrapTokens(t, dbPath)
	time.Sleep(1800 * time.Millisecond) // three timeouts
	code, out, errs := runCLI(t, bin, "doctor", "--api", daemon.api, "--token", tk.Human.Token)
	if code != 0 || !strings.Contains(out, "host host_local: status=online") {
		t.Fatalf("doctor exit %d\nstdout:\n%s\nstderr:\n%s", code, out, errs)
	}
	if got := daemon.stderr.String(); got != "" {
		t.Fatalf("daemon reported errors:\n%s", got)
	}
}
