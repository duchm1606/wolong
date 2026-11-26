package core_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/lifecycle"
)

// fakeHooks records the order of calls.
type fakeHooks struct {
	mu           sync.Mutex
	calls        []string
	ckErr        error
	tdErr        error
	onCheckpoint func()
}

func (h *fakeHooks) Checkpoint(_ context.Context, r contract.CheckpointRequest) (contract.CheckpointResult, error) {
	h.mu.Lock()
	h.calls = append(h.calls, "checkpoint:"+r.TaskID)
	cb := h.onCheckpoint
	h.mu.Unlock()
	if cb != nil {
		cb()
	}
	if h.ckErr != nil {
		return contract.CheckpointResult{}, h.ckErr
	}
	return contract.CheckpointResult{WIPBranch: "wip/" + r.TaskID, NativeSessionID: "sess_" + r.TaskID, WorkspacePath: "/ws/" + r.TaskID, Summary: "saved"}, nil
}

func (h *fakeHooks) Teardown(_ context.Context, r contract.TeardownRequest) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, "teardown:"+r.TaskID+":"+r.WorkspacePath)
	return h.tdErr
}

func (h *fakeHooks) log() string { h.mu.Lock(); defer h.mu.Unlock(); return strings.Join(h.calls, ",") }

func sweep(t *testing.T, v *Env, h contract.TeardownHooks) core.LifecycleSweepResult {
	t.Helper()
	r, err := v.E.SweepLifecycle(bg, h)
	must(t, err)
	return r
}

// parkedTask returns a task parked on a decision, ready to be archived.
func parkedTask(t *testing.T, v *Env, ref string) (id, dec string) {
	t.Helper()
	id = v.Task(ref)
	return id, openDec(t, v, id)
}

func TestArchiveUndoWithinGraceCancelsAndNothingIsTornDown(t *testing.T) {
	v := New(t)
	id, _ := parkedTask(t, v, "AR-1")
	h := &fakeHooks{}
	cmd(t, v, alice, id, contract.CmdArchive)
	if s := task(t, v, id); !s.GraceSet || s.Tier != "PARKED" {
		t.Fatalf("archive request: %+v", s)
	}
	v.Clk.Advance(archGrace - time.Second)
	if r := sweep(t, v, h); r.Archived != 0 || h.log() != "" {
		t.Fatalf("archived inside the grace window: %+v %q", r, h.log())
	}
	// only unarchive is offered now
	_, err := v.E.TaskCommand(bg, alice, id, contract.CmdPause)
	wantCode(t, err, "command_not_allowed")
	cmd(t, v, alice, id, contract.CmdUnarchive)
	if s := task(t, v, id); s.GraceSet || s.Tier != "PARKED" || s.Status != "parked_needs_decision" {
		t.Fatalf("undo: %+v", s)
	}
	v.Clk.Advance(time.Hour)
	if r := sweep(t, v, h); r.Archived != 0 || r.Aborted != 0 || h.log() != "" {
		t.Fatalf("an undone archive ran anyway: %+v %q", r, h.log())
	}
	if taskEvents(v, id, "task.archive_cancelled") != 1 {
		t.Fatal("undo not recorded")
	}
}

func TestArchiveCheckpointFailureAbortsTeardownAndLeavesTaskParked(t *testing.T) {
	v := New(t)
	id, _ := parkedTask(t, v, "AR-2")
	h := &fakeHooks{ckErr: errors.New("push rejected: non-fast-forward")}
	cmd(t, v, alice, id, contract.CmdArchive)
	v.Clk.Advance(archGrace + time.Second)
	r := sweep(t, v, h)
	if r.Archived != 0 || r.Aborted != 1 {
		t.Fatalf("sweep %+v", r)
	}
	if strings.Contains(h.log(), "teardown") {
		t.Fatalf("teardown ran after a failed checkpoint: %s", h.log())
	}
	s := task(t, v, id)
	if s.Tier != "PARKED" || s.Status != "parked_needs_decision" || s.GraceSet || s.Checkpoint != "" {
		t.Fatalf("task after aborted archive: %+v", s)
	}
	if alertCount(v, "archive_checkpoint_failed") != 1 || taskEvents(v, id, "task.archive_aborted") != 1 {
		t.Fatal("abort must be visible: alert + event")
	}
	if v.Count(`SELECT COUNT(*) FROM task_checkpoints WHERE task_id=?`, id) != 0 {
		t.Fatal("a failed checkpoint must not leave a checkpoint row")
	}
	// The abort is not sticky: a later request, with a working hook, succeeds.
	h.ckErr = nil
	cmd(t, v, alice, id, contract.CmdArchive)
	v.Clk.Advance(archGrace + time.Second)
	if r := sweep(t, v, h); r.Archived != 1 {
		t.Fatalf("retry %+v", r)
	}
}

func TestArchiveTeardownFailureKeepsCheckpointAndTaskParked(t *testing.T) {
	v := New(t)
	id, _ := parkedTask(t, v, "AR-3")
	h := &fakeHooks{tdErr: errors.New("processes survived")}
	cmd(t, v, alice, id, contract.CmdArchive)
	v.Clk.Advance(archGrace + time.Second)
	if r := sweep(t, v, h); r.Aborted != 1 || r.Archived != 0 {
		t.Fatalf("%+v", r)
	}
	s := task(t, v, id)
	if s.Tier != "PARKED" || s.Checkpoint == "" || alertCount(v, "archive_teardown_failed") != 1 {
		t.Fatalf("a teardown failure must keep the (already persisted) checkpoint and not archive: %+v", s)
	}
}

// With no hooks the archive is deferred, never silently skipped past the checkpoint.
func TestSweepWithoutHooksDefersArchive(t *testing.T) {
	v := New(t)
	id, _ := parkedTask(t, v, "AR-4")
	cmd(t, v, alice, id, contract.CmdArchive)
	v.Clk.Advance(archGrace + time.Second)
	if r := sweep(t, v, nil); r.Deferred != 1 || r.Archived != 0 {
		t.Fatalf("%+v", r)
	}
	if s := task(t, v, id); s.Tier != "PARKED" || !s.GraceSet {
		t.Fatalf("%+v", s)
	}
}

// A real checkpoint, real isolated child and grandchild processes, a real temp worktree.
type realHooks struct {
	mu      sync.Mutex
	order   []string
	workdir map[string]string
	root    map[string]int
	ckFails bool
}

func (h *realHooks) Checkpoint(_ context.Context, r contract.CheckpointRequest) (contract.CheckpointResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.order = append(h.order, "checkpoint")
	if h.ckFails {
		return contract.CheckpointResult{}, errors.New("cannot reach the remote")
	}
	return contract.CheckpointResult{WIPBranch: "wip/" + r.TaskID, NativeSessionID: "native-1", WorkspacePath: h.workdir[r.TaskID], Summary: "wip commit pushed"}, nil
}

func (h *realHooks) Teardown(ctx context.Context, r contract.TeardownRequest) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.order = append(h.order, "teardown")
	// The checkpoint already happened (Core's order); the gate here just attests to it.
	_, err := lifecycle.Teardown(ctx, lifecycle.Spec{Workdir: r.WorkspacePath, RootPIDs: []int{h.root[r.TaskID]}, TermGrace: 200 * time.Millisecond,
		Checkpointer: lifecycle.CheckpointFunc(func(context.Context) (lifecycle.CheckpointInfo, error) { return lifecycle.CheckpointInfo{}, nil })})
	return err
}

// startTree launches sh -> sh -> sleep (a real child and grandchild) in its own process group.
func startTree(t *testing.T) (root int, pids []int) {
	t.Helper()
	cmdx := exec.Command("sh", "-c", `sh -c 'sleep 300 & sleep 301; wait' & wait`)
	lifecycle.Isolate(cmdx)
	if err := cmdx.Start(); err != nil {
		t.Fatal(err)
	}
	go cmdx.Wait()
	root = cmdx.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(-root, syscall.SIGKILL) })
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		out, _ := exec.Command("ps", "-A", "-o", "pid=,pgid=,stat=").Output()
		pids = nil
		for _, l := range strings.Split(string(out), "\n") {
			f := strings.Fields(l)
			if len(f) == 3 && f[1] == strconv.Itoa(root) && !strings.HasPrefix(f[2], "Z") {
				p, _ := strconv.Atoi(f[0])
				pids = append(pids, p)
			}
		}
		if len(pids) >= 4 { // root sh, child sh, two sleeps
			return root, pids
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("process tree did not come up: %v", pids)
	return
}

func pidAlive(pid int) bool {
	out, _ := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "stat=").Output()
	s := strings.TrimSpace(string(out))
	return s != "" && !strings.HasPrefix(s, "Z")
}

func TestArchiveRunsCheckpointThenKillsRealProcessTreeAndRemovesWorktree(t *testing.T) {
	v := New(t)
	id, _ := parkedTask(t, v, "AR-5")
	wt := filepath.Join(t.TempDir(), "worktree")
	must(t, os.MkdirAll(filepath.Join(wt, "src"), 0o755))
	must(t, os.WriteFile(filepath.Join(wt, "src", "a.go"), []byte("package a"), 0o644))
	root, pids := startTree(t)
	h := &realHooks{workdir: map[string]string{id: wt}, root: map[string]int{id: root}}

	// Failure first: the checkpoint cannot run, so the real workspace and processes are untouched.
	h.ckFails = true
	cmd(t, v, alice, id, contract.CmdArchive)
	v.Clk.Advance(archGrace + time.Second)
	if r := sweep(t, v, h); r.Aborted != 1 {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat(filepath.Join(wt, "src", "a.go")); err != nil {
		t.Fatalf("workspace touched although the checkpoint failed: %v", err)
	}
	for _, p := range pids {
		if !pidAlive(p) {
			t.Fatalf("pid %d was killed although the checkpoint failed", p)
		}
	}
	if strings.Join(h.order, ",") != "checkpoint" {
		t.Fatalf("order %v", h.order)
	}

	// Now it works.
	h.ckFails, h.order = false, nil
	cmd(t, v, alice, id, contract.CmdArchive)
	v.Clk.Advance(archGrace + time.Second)
	r := sweep(t, v, h)
	if r.Archived != 1 {
		t.Fatalf("%+v", r)
	}
	if strings.Join(h.order, ",") != "checkpoint,teardown" {
		t.Fatalf("checkpoint must run synchronously BEFORE teardown: %v", h.order)
	}
	for _, p := range pids {
		deadline := time.Now().Add(3 * time.Second)
		for pidAlive(p) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if pidAlive(p) {
			t.Fatalf("pid %d survived the archive", p)
		}
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("worktree not reclaimed: %v", err)
	}
	s := task(t, v, id)
	if s.Tier != "ARCHIVED" || s.Checkpoint == "" || s.GraceSet {
		t.Fatalf("task %+v", s)
	}
	var wip, sess, ws string
	must(t, v.St.DB().QueryRow(`SELECT wip_branch, native_session_id, workspace_path FROM task_checkpoints WHERE checkpoint_id=?`, s.Checkpoint).Scan(&wip, &sess, &ws))
	if wip != "wip/"+id || sess != "native-1" || ws != wt {
		t.Fatalf("checkpoint row %q %q %q", wip, sess, ws)
	}
	if v.Str(`SELECT wip_branch||'|'||native_session_id FROM tasks WHERE task_id=?`, id) != "wip/"+id+"|native-1" {
		t.Fatal("task must point at its restoration data")
	}
	var purge, archived int64
	must(t, v.St.DB().QueryRow(`SELECT purge_after, archived_at FROM tasks WHERE task_id=?`, id).Scan(&purge, &archived))
	if purge != archived+purgeAfter.Milliseconds() {
		t.Fatalf("purge_after %d vs archived_at %d", purge, archived)
	}
	if taskEvents(v, id, "task.archived") != 1 || taskEvents(v, id, "task.checkpointed") != 1 {
		t.Fatal("archive/checkpoint events missing")
	}
}

// A claim keeps an undo honest while the (slow, outside-the-ledger) hooks run.
func TestUnarchiveDuringInProgressArchiveIsRefused(t *testing.T) {
	v := New(t)
	id, _ := parkedTask(t, v, "AR-6")
	cmd(t, v, alice, id, contract.CmdArchive)
	v.Clk.Advance(archGrace + time.Second)
	var during error
	h := &fakeHooks{onCheckpoint: func() { _, during = v.E.TaskCommand(bg, alice, id, contract.CmdUnarchive) }}
	if r := sweep(t, v, h); r.Archived != 1 {
		t.Fatalf("%+v", r)
	}
	wantCode(t, during, "archive_in_progress")
}

func TestPurgeAfterRetentionKeepsImmutableLedger(t *testing.T) {
	v := New(t)
	id, dec := parkedTask(t, v, "PU-1")
	h := &fakeHooks{}
	cmd(t, v, alice, id, contract.CmdArchive)
	v.Clk.Advance(archGrace + time.Second)
	sweep(t, v, h)
	if task(t, v, id).Tier != "ARCHIVED" {
		t.Fatal("fixture")
	}
	v.Clk.Advance(purgeAfter - time.Hour)
	if r := sweep(t, v, h); r.Purged != 0 {
		t.Fatalf("purged early: %+v", r)
	}
	nEvents := v.Count(`SELECT COUNT(*) FROM events WHERE task_id=?`, id)
	nDecisions := v.Count(`SELECT COUNT(*) FROM decisions WHERE task_id=?`, id)
	v.Clk.Advance(2 * time.Hour)
	if r := sweep(t, v, h); r.Purged != 1 {
		t.Fatalf("%+v", r)
	}
	s := task(t, v, id)
	if s.Tier != "PURGED" || s.Checkpoint != "" {
		t.Fatalf("%+v", s)
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE task_id=?`, id) < nEvents || v.Count(`SELECT COUNT(*) FROM decisions WHERE task_id=?`, id) != nDecisions {
		t.Fatal("purge must keep the ledger intact")
	}
	if v.Count(`SELECT COUNT(*) FROM task_checkpoints WHERE task_id=?`, id) != 1 {
		t.Fatal("checkpoint history is kept as ledger history")
	}
	if _, err := v.St.DB().Exec(`DELETE FROM events WHERE task_id=?`, id); err == nil {
		t.Fatal("events stay immutable")
	}
	// PURGED is terminal: nothing rehydrates it.
	_, err := v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: dec, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
	wantCode(t, err, "task_purged")
	_, err = v.E.TaskCommand(bg, alice, id, contract.CmdUnarchive)
	wantCode(t, err, "task_purged")
	if r := sweep(t, v, h); r.Purged != 0 {
		t.Fatal("purge must be idempotent")
	}
}

// archiveAndSweep drives a decision-parked task all the way to ARCHIVED.
func archiveAndSweep(t *testing.T, v *Env, id string) {
	t.Helper()
	cmd(t, v, alice, id, contract.CmdArchive)
	v.Clk.Advance(archGrace + time.Second)
	if r := sweep(t, v, &fakeHooks{}); r.Archived != 1 {
		t.Fatalf("archive %+v", r)
	}
}

// A valid late ruling on an ARCHIVED task rehydrates it into the queue ahead of never-started work.
func TestLateReplyOnArchivedTaskRehydratesAheadOfNeverStarted(t *testing.T) {
	for _, path := range []string{"operator", "connector"} {
		t.Run(path, func(t *testing.T) {
			v := New(t)
			setQuota(t, v, hostLocal, 1)
			a := v.Task("LR-A")
			decA := openDec(t, v, a)
			archiveAndSweep(t, v, a)
			ckpt := task(t, v, a).Checkpoint
			x := v.Task("LR-X") // takes the slot
			y := v.Task("LR-Y") // never started, queued first
			if task(t, v, x).Status != "active" || task(t, v, y).Status != "parked_waiting" {
				t.Fatal("fixture")
			}
			v.Clk.Advance(time.Second)
			switch path {
			case "operator":
				resolve(t, v, decA)
			case "connector":
				res, err := v.E.IngestDecisionReply(bg, v.Structured(ConnA, decA, PrimaryKey(decA, 1), "opt_keep", "U_ALICE"))
				must(t, err)
				if res.Outcome != "closed" {
					t.Fatalf("%+v", res)
				}
			}
			s := task(t, v, a)
			if s.Tier != "PARKED" || s.Status != "parked_waiting" || s.Reason != "host_quota_exhausted" || s.Everstarted != 1 || !s.Queued {
				t.Fatalf("late reply must rehydrate ARCHIVED -> PARKED and queue: %+v", s)
			}
			if s.Checkpoint != ckpt || ckpt == "" {
				t.Fatalf("checkpoint ref must be preserved for restoration: %q vs %q", s.Checkpoint, ckpt)
			}
			if taskEvents(v, a, "task.rehydrated") != 1 {
				t.Fatal("rehydration not recorded")
			}
			// the slot frees: the rehydrated task beats the earlier-queued never-started one
			openDec(t, v, x)
			if task(t, v, a).Status != "active" || task(t, v, y).Status != "parked_waiting" {
				t.Fatalf("a=%+v y=%+v", task(t, v, a), task(t, v, y))
			}
		})
	}
}

// A reply that does not close (free text amendment) does not rehydrate.
func TestNonClosingReplyDoesNotRehydrateArchivedTask(t *testing.T) {
	v := New(t)
	a, decA := parkedTask(t, v, "LR-F")
	archiveAndSweep(t, v, a)
	res, err := v.E.IngestDecisionReply(bg, v.FreeText(ConnA, decA, PrimaryKey(decA, 1), "can we also bump the version?", "U_ALICE"))
	must(t, err)
	if res.Outcome != "amendment_recorded" || task(t, v, a).Tier != "ARCHIVED" {
		t.Fatalf("%+v %+v", res, task(t, v, a))
	}
}

func TestUnarchiveCommandRehydratesAndQueues(t *testing.T) {
	v := New(t)
	setQuota(t, v, hostLocal, 1)
	a, _ := parkedTask(t, v, "UN-A")
	v.Task("UN-X") // takes the slot
	// With the decision still open, unarchive rehydrates but the task stays on its decision.
	archiveAndSweep(t, v, a)
	r := cmd(t, v, alice, a, contract.CmdUnarchive)
	if r.LifecycleTier != "PARKED" || r.Status != "parked_needs_decision" {
		t.Fatalf("%+v", r)
	}
	if task(t, v, a).Everstarted != 1 {
		t.Fatal("ever_started")
	}
	// A paused, then archived task is queued by unarchive (no decision to wait on).
	b := v.Task("UN-B")
	cmd(t, v, alice, b, contract.CmdPause)
	archiveAndSweep(t, v, b)
	r = cmd(t, v, alice, b, contract.CmdUnarchive)
	if r.LifecycleTier != "PARKED" || r.Status != "active" && r.Status != "parked_waiting" {
		t.Fatalf("%+v", r)
	}
	if s := task(t, v, b); s.Everstarted != 1 || s.Checkpoint == "" {
		t.Fatalf("%+v", s)
	}
}

// Archive is for parked tasks: an active task must be parked first.
func TestArchiveRefusedOnActiveAndQueuedTasks(t *testing.T) {
	v := New(t)
	setQuota(t, v, hostLocal, 1)
	a := v.Task("AA-1")
	q := v.Task("AA-2")
	for _, id := range []string{a, q} {
		_, err := v.E.TaskCommand(bg, alice, id, contract.CmdArchive)
		wantCode(t, err, "command_not_allowed")
	}
}

// A partition must neither silently cancel an archive request nor let the
// archive run against a frozen (possibly still running) host.
func TestArchiveRequestSurvivesPartitionAndIsNotRunWhileFrozen(t *testing.T) {
	v := New(t)
	id, _ := parkedTask(t, v, "AR-7")
	addHost(t, v, hostB, 4)
	cmd(t, v, alice, id, contract.CmdArchive)
	partition(t, v, hostB)
	if s := task(t, v, id); s.Status != "frozen_partition" || !s.GraceSet {
		t.Fatalf("freeze must keep the archive request: %+v", s)
	}
	v.Clk.Advance(archGrace + time.Minute)
	beat(t, v, hostB)
	h := &fakeHooks{}
	if r := sweep(t, v, h); r.Archived != 0 || h.log() != "" {
		t.Fatalf("a frozen task was torn down: %+v %q", r, h.log())
	}
	_, err := v.E.HostHeartbeat(bg, hostLocal, contract.HostHeartbeat{HeldLeases: []contract.HeldLease{{TaskID: id, LeaseEpoch: 1}}})
	must(t, err)
	if r := sweep(t, v, h); r.Archived != 1 {
		t.Fatalf("after reconnect the pending archive proceeds: %+v", r)
	}
}

func TestLeadSlotCannotBeReleasedDirectly(t *testing.T) {
	v := New(t)
	id := v.Task("RL-1")
	slot := v.Str(`SELECT slot_id FROM seat_slots WHERE task_id=? AND seat_id='lead'`, id)
	wantCode(t, v.E.ReleaseSeat(bg, slot), "lead_slot_not_releasable")
	wantCode(t, v.E.ReleaseSeat(bg, "slot_nope"), "unknown_slot")
	if taskSlots(v, id) != 1 {
		t.Fatal("the Lead slot must stay")
	}
}
