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
)

func pathExists(p string) bool { _, err := os.Lstat(p); return err == nil }

// A stored workspace path must never steer a deletion outside the task's own
// directory: not through a symlinked parent, not into another task's workspace,
// and never for a task homed on another host.
func TestLocalTeardownHooksRefuseSymlinkedParentCrossTaskAndRemoteHost(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspaces")
	victim := filepath.Join(base, "outside", "victim")
	mk := func(dir string) string {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "precious.txt"), []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	mk(filepath.Join(victim, "ws"))
	mk(victim)
	t1, t2 := mk(filepath.Join(root, "t1")), mk(filepath.Join(root, "t2"))
	if err := os.Symlink(victim, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	h := localTeardownHooks{root: root}
	ctx := context.Background()

	refused := func(name, host, task, path string) {
		t.Helper()
		if _, err := h.Checkpoint(ctx, contract.CheckpointRequest{HostID: host, TaskID: task, WorkspacePath: path, WIPBranch: "wip/x"}); err == nil {
			t.Errorf("checkpoint accepted %s (%s)", name, path)
		}
		if err := h.Teardown(ctx, contract.TeardownRequest{HostID: host, TaskID: task, WorkspacePath: path}); err == nil {
			t.Errorf("teardown accepted %s (%s)", name, path)
		}
	}
	// root/link -> outside/victim, so root/link/ws really is outside/victim/ws.
	refused("a symlinked parent", localHostID, "link", filepath.Join(root, "link", "ws"))
	refused("the symlink itself", localHostID, "link", filepath.Join(root, "link"))
	// task t1's checkpoint pointing at task t2's workspace, or a name that merely starts like it
	refused("another task's workspace", localHostID, "t1", t2)
	refused("a sibling sharing a prefix", localHostID, "t1", mk(filepath.Join(root, "t1x")))
	refused("the root's other children by an empty id", localHostID, "", t1)
	refused("a traversing task id", localHostID, "..", filepath.Join(base, "outside"))
	refused("a multi-element task id", localHostID, "t1/..", t1)
	for _, p := range []string{filepath.Join(victim, "precious.txt"), filepath.Join(victim, "ws", "precious.txt"), filepath.Join(t2, "precious.txt"), filepath.Join(root, "t1x", "precious.txt")} {
		if !pathExists(p) {
			t.Fatalf("a refused request removed %s", p)
		}
	}

	// A task homed on another host: its workspace is that host's, never touched from here.
	if _, err := h.Checkpoint(ctx, contract.CheckpointRequest{HostID: "host_b", TaskID: "t1", WorkspacePath: t1, WIPBranch: "wip/t1"}); err != nil {
		t.Fatalf("a remote host's checkpoint is not this daemon's to refuse or touch: %v", err)
	}
	if err := h.Teardown(ctx, contract.TeardownRequest{HostID: "host_b", TaskID: "t1", WorkspacePath: t1}); err != nil {
		t.Fatal(err)
	}
	if err := h.Teardown(ctx, contract.TeardownRequest{TaskID: "t1", WorkspacePath: t1}); err != nil {
		t.Fatal(err)
	}
	if !pathExists(filepath.Join(t1, "precious.txt")) {
		t.Fatal("teardown deleted a workspace of a non-local host")
	}

	// Positive control: the task's own directory, and a worktree nested in it, are removable.
	nested := mk(filepath.Join(t1, "repo"))
	if _, err := h.Checkpoint(ctx, contract.CheckpointRequest{HostID: localHostID, TaskID: "t1", WorkspacePath: nested, WIPBranch: "wip/t1"}); err != nil {
		t.Fatal(err)
	}
	if err := h.Teardown(ctx, contract.TeardownRequest{HostID: localHostID, TaskID: "t1", WorkspacePath: t1}); err != nil {
		t.Fatal(err)
	}
	if pathExists(t1) {
		t.Fatal("the task's own workspace was not reclaimed")
	}
	if !pathExists(filepath.Join(t2, "precious.txt")) || !pathExists(filepath.Join(victim, "precious.txt")) {
		t.Fatal("reclaiming t1 touched something else")
	}
}

// `wolong stop` on a parked local task: nothing runs, so the daemon's own
// heartbeat confirms the stop at its epoch; it does not wedge in stop_requested.
// A task that still holds compute is NOT confirmed (the daemon cannot see its
// process exit).
func TestLocalHeartbeatConfirmsStopOfParkedTaskButNotOfRunningOne(t *testing.T) {
	ctx := context.Background()
	human := core.Caller{PrincipalID: localHumanPrincipal}
	stopOf := func(parts *daemonParts, task string) (stop, status string, epoch int) {
		t.Helper()
		if err := parts.store.DB().QueryRow(`SELECT COALESCE(stop_state,''), status, lease_epoch FROM tasks WHERE task_id=?`, task).Scan(&stop, &status, &epoch); err != nil {
			t.Fatal(err)
		}
		return
	}

	// Control: a running task (it holds its slot) keeps stop_requested across heartbeats.
	running, runTask := startLocalLedger(t, defaultHostOptions())
	if _, err := running.engine.TaskCommand(ctx, human, runTask, contract.CmdStop); err != nil {
		t.Fatal(err)
	}
	if err := localHeartbeat(ctx, running.store, running.engine); err != nil {
		t.Fatal(err)
	}
	if stop, _, _ := stopOf(running, runTask); stop != "stop_requested" {
		t.Fatalf("a running task's stop was confirmed by a daemon that cannot see its process: %q", stop)
	}

	// A parked (paused) task has no compute to wait for.
	parked, task := startLocalLedger(t, defaultHostOptions())
	for _, c := range []contract.TaskCommand{contract.CmdPause, contract.CmdStop} {
		if _, err := parked.engine.TaskCommand(ctx, human, task, c); err != nil {
			t.Fatal(err)
		}
	}
	if stop, _, _ := stopOf(parked, task); stop != "stop_requested" {
		t.Fatalf("fixture: %q", stop)
	}
	if err := localHeartbeat(ctx, parked.store, parked.engine); err != nil {
		t.Fatal(err)
	}
	stop, status, epoch := stopOf(parked, task)
	if stop != "host_confirmed_stopped" || status != "parked_waiting" {
		t.Fatalf("stop on a parked local task must reach host_confirmed_stopped, got stop=%q status=%q", stop, status)
	}
	// Further beats change nothing, and the task resumes cleanly at the next epoch.
	if err := localHeartbeat(ctx, parked.store, parked.engine); err != nil {
		t.Fatal(err)
	}
	res, err := parked.engine.TaskCommand(ctx, human, task, contract.CmdResume)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "active" || res.LeaseEpoch != epoch+1 || res.HomeHostID != localHostID || res.StopState != "" {
		t.Fatalf("resume after the confirmed stop: %+v", res)
	}
}

// The shipped path end to end: a compiled daemon with its default (non-zero)
// host_local heartbeat, `wolong pause` then `wolong stop`. The stop reaches
// host_confirmed_stopped by itself and the task resumes.
func TestCompiledDaemonConfirmsStopOfParkedLocalTask(t *testing.T) {
	tmp := t.TempDir()
	bin := buildWolong(t, tmp)
	dbPath := filepath.Join(tmp, "ledger.db")
	daemon := startDaemonWith(t, bin, dbPath, freeLocalAddr(t), "--heartbeat-interval", "100ms", "--heartbeat-timeout", "2s", "--host-sweep-interval", "100ms")
	api := daemon.api
	tk := readBootstrapTokens(t, dbPath)
	tr := &strings.Builder{}
	task := grantedTask(t, tr, bin, api, tk)
	mustRunCLI(t, tr, bin, "pause", task, "--api", api, "--token", tk.Human.Token)
	stopOut := mustRunCLI(t, tr, bin, "stop", task, "--api", api, "--token", tk.Human.Token)
	wantContains(t, "stop", stopOut, "stop state: stop_requested")
	deadline := time.Now().Add(5 * time.Second)
	for stopOf(taskRow(t, psView(t, bin, api, tk.Human.Token), task)) != "host_confirmed_stopped" {
		if time.Now().After(deadline) {
			t.Fatalf("the stop of a parked local task never reached host_confirmed_stopped: %+v", taskRow(t, psView(t, bin, api, tk.Human.Token), task))
		}
		time.Sleep(100 * time.Millisecond)
	}
	mustRunCLI(t, tr, bin, "resume", task, "--api", api, "--token", tk.Human.Token)
	if r := taskRow(t, psView(t, bin, api, tk.Human.Token), task); r.Status != "active" || r.LeaseEpoch != 2 || r.StopState != nil {
		t.Fatalf("resume after the confirmed stop: %+v", r)
	}
	if got := daemon.stderr.String(); got != "" {
		t.Fatalf("daemon reported errors:\n%s", got)
	}
}

// The host sweep loop runs the scheduler as a safety net: queued work is placed
// even when no transition triggered a pass (here the quota is raised behind
// Core's back).
func TestHostSweepLoopRunsTheSchedulerAsASafetyNet(t *testing.T) {
	parts, task := startLocalLedger(t, defaultHostOptions())
	ctx := context.Background()
	human := core.Caller{PrincipalID: localHumanPrincipal}
	if err := parts.engine.UpdateHostQuota(ctx, human, localHostID, 0, 8); err != nil {
		t.Fatal(err)
	}
	if _, err := parts.engine.TaskCommand(ctx, human, task, contract.CmdPause); err != nil {
		t.Fatal(err)
	}
	if _, err := parts.engine.TaskCommand(ctx, human, task, contract.CmdResume); err != nil {
		t.Fatal(err)
	}
	if got := taskStatus(t, parts, task); got != "parked_waiting" {
		t.Fatalf("fixture: %s", got)
	}
	if _, err := parts.store.DB().Exec(`UPDATE hosts SET quota_limit=4 WHERE host_id=?`, localHostID); err != nil {
		t.Fatal(err)
	}
	sweepCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { runHostSweeps(sweepCtx, parts.engine, 20*time.Millisecond, io.Discard); close(done) }()
	defer func() { stop(); <-done }()
	deadline := time.Now().Add(3 * time.Second)
	for taskStatus(t, parts, task) != "active" {
		if time.Now().After(deadline) {
			t.Fatalf("the host sweep loop never placed the queued task (%s)", taskStatus(t, parts, task))
		}
		time.Sleep(20 * time.Millisecond)
	}
}
