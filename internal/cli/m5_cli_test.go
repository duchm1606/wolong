package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/lifecycle"
)

// With a runner the daemon answers a stop by stopping the task's seats and
// confirming only after they are gone; it does not wait on a slot-free ledger
// (which a running task never has), and one stuck task does not keep another
// from being stopped.
func TestLocalHeartbeatWithRunnerDelegatesTheStop(t *testing.T) {
	ctx := context.Background()
	human := core.Caller{PrincipalID: localHumanPrincipal}
	parts, task := startLocalLedger(t, defaultHostOptions())
	if _, err := parts.engine.TaskCommand(ctx, human, task, contract.CmdStop); err != nil {
		t.Fatal(err)
	}
	var stopped []string
	err := localHeartbeatWith(ctx, parts.store, parts.engine, func(ctx context.Context, taskID string, epoch int) error {
		stopped = append(stopped, taskID)
		if epoch != 1 {
			t.Errorf("stop for lease epoch %d", epoch)
		}
		return parts.engine.ConfirmHostStopped(ctx, localHostID, contract.StopConfirmation{TaskID: taskID, LeaseEpoch: epoch})
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(stopped) != 1 || stopped[0] != task {
		t.Fatalf("stop delegated for %v, want [%s]", stopped, task)
	}
	var stop string
	if err := parts.store.DB().QueryRow(`SELECT stop_state FROM tasks WHERE task_id=?`, task).Scan(&stop); err != nil || stop != "host_confirmed_stopped" {
		t.Fatalf("stop_state = %q %v", stop, err)
	}

	// a failing stop (a seat that would not die) is reported, and nothing is confirmed
	parts2, task2 := startLocalLedger(t, defaultHostOptions())
	if _, err := parts2.engine.TaskCommand(ctx, human, task2, contract.CmdStop); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("processes survived")
	if err := localHeartbeatWith(ctx, parts2.store, parts2.engine, func(context.Context, string, int) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("a failed stop must surface: %v", err)
	}
	if err := parts2.store.DB().QueryRow(`SELECT stop_state FROM tasks WHERE task_id=?`, task2).Scan(&stop); err != nil || stop != "stop_requested" {
		t.Fatalf("an unconfirmed stop changed state: %q %v", stop, err)
	}
}

// The archive teardown kills the task's live seat process trees (the runner's
// ActivePIDs) before it removes the workspace, so a worktree is never deleted
// out from under a live process.
func TestTeardownKillsLiveSeatTreesBeforeRemovingTheWorkspace(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspaces")
	ws := filepath.Join(root, "t1")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "60")
	cmd.Dir = ws
	lifecycle.Isolate(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() { _ = cmd.Wait(); close(reaped) }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	var asked []string
	h := localTeardownHooks{root: root, pids: func(taskID string) []int {
		asked = append(asked, taskID)
		return []int{cmd.Process.Pid}
	}}
	if err := h.Teardown(context.Background(), contract.TeardownRequest{HostID: localHostID, TaskID: "t1", WorkspacePath: ws}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "t1" {
		t.Fatalf("pids asked for %v", asked)
	}
	select {
	case <-reaped:
	case <-time.After(10 * time.Second):
		t.Fatal("the seat process survived the teardown")
	}
	if _, err := os.Lstat(ws); err == nil {
		t.Fatal("the workspace was not removed")
	}
}

func serveExit(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(append([]string{"serve", "--db", filepath.Join(t.TempDir(), "l.db"), "--listen", "127.0.0.1:0"}, args...), &stdout, &stderr)
	return code, stderr.String()
}

func TestServeRunnerFlagsFailFast(t *testing.T) {
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-q", "-m", "c")
	bin, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no `true` binary")
	}
	for _, tc := range []struct {
		name string
		args []string
		code int
		msg  string
	}{
		{"verify-cmd without a repo", []string{"--verify-cmd", "true"}, 2, "need --repo"},
		{"runner-interval without a repo", []string{"--runner-interval", "1s"}, 2, "need --repo"},
		{"a repo with no verification", []string{"--repo", repo, "--claude-bin", bin}, 2, "needs --verify-cmd"},
		{"a non-positive interval", []string{"--repo", repo, "--verify-cmd", "true", "--runner-interval", "0s"}, 2, "must be positive"},
		{"a repo that is not a git work tree", []string{"--repo", t.TempDir(), "--verify-cmd", "true", "--claude-bin", bin}, 1, "not a git work tree"},
		{"workspaces inside the source repo", []string{"--repo", repo, "--verify-cmd", "true", "--claude-bin", bin, "--workspace-root", filepath.Join(repo, "ws")}, 1, "inside the source repository"},
		{"no live harness driver", []string{"--repo", repo, "--verify-cmd", "true"}, 1, "live harness driver"},
	} {
		code, stderr := serveExit(t, tc.args...)
		if code != tc.code || !strings.Contains(stderr, tc.msg) {
			t.Errorf("%s: exit %d, stderr %q; want exit %d containing %q", tc.name, code, stderr, tc.code, tc.msg)
		}
	}
}

// Two consecutive same-family builder failures park the task for a human ruling,
// visible through the CLI: ps lists the open needs_decision with retry_fresh as
// the (never auto-applied) default, and the runner stops launching builders.
func TestCompiledStuckLoopBreakerSurfacesADecision(t *testing.T) {
	t.Setenv("FIXTURE_BUILD", "nocommit")
	s := startM5Stack(t)
	s.configure()
	taskID, gate := s.ingest("E2E-LOOP", "plain change")
	s.run(s.human("decide", gate, "--choice", "grant_write")...)

	s.waitFor("the stuck-loop breaker", 45*time.Second, func() bool {
		status, _ := s.row(taskID)
		return status == "parked_needs_decision"
	})
	why := s.run(s.human("why", taskID)...)
	doc := decodePSJSON(t, s.run(s.human("ps", "--json")...))
	if len(doc.DecisionInbox) != 1 {
		t.Fatalf("decision inbox = %+v", doc.DecisionInbox)
	}
	d := doc.DecisionInbox[0]
	var choices []string
	for _, c := range d.Choices {
		choices = append(choices, c.ChoiceID)
	}
	if d.TaskID != taskID || d.EscalationKind != "needs_decision" || d.DefaultChoiceID != "retry_fresh" || strings.Join(choices, ",") != "retry_fresh,abort_task" {
		t.Fatalf("escalation decision: %+v", d)
	}
	// the default is never auto-applied: the task is still parked
	if status, _ := s.row(taskID); status != "parked_needs_decision" {
		t.Fatalf("task = %q", status)
	}
	if !strings.Contains(why, "task.cycle_escalated") || strings.Count(why, "task.cycle_failed") != 2 {
		t.Errorf("why does not show exactly two failed cycles then the escalation:\n%s", why)
	}
	// parked means parked: the runner launches no third builder
	time.Sleep(1500 * time.Millisecond)
	if again := s.run(s.human("why", taskID)...); strings.Count(again, "task.cycle_failed") != 2 {
		t.Fatalf("the runner kept running a parked task:\n%s", again)
	}
	t.Logf("=== wolong why %s (verbatim) ===\n%s", taskID, why)
}
