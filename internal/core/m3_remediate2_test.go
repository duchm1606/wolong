package core_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	. "github.com/duchoang/wolong/internal/core/coretest"
)

const claimTTL = 5 * time.Minute

// batchDirHooks checkpoints and removes one real workspace per task, with
// hooks that can distinguish the jobs inside one SweepLifecycle batch.
type batchDirHooks struct {
	dirs         map[string]string
	onCheckpoint func(taskID string)
	onTeardown   func(taskID string)
	teardownRuns map[string]int
}

func (h *batchDirHooks) Checkpoint(_ context.Context, r contract.CheckpointRequest) (contract.CheckpointResult, error) {
	if h.onCheckpoint != nil {
		h.onCheckpoint(r.TaskID)
	}
	return contract.CheckpointResult{WIPBranch: "wip/" + r.TaskID, WorkspacePath: h.dirs[r.TaskID], Summary: "saved"}, nil
}

func (h *batchDirHooks) Teardown(_ context.Context, r contract.TeardownRequest) error {
	if h.teardownRuns == nil {
		h.teardownRuns = map[string]int{}
	}
	h.teardownRuns[r.TaskID]++
	if h.onTeardown != nil {
		h.onTeardown(r.TaskID)
	}
	return os.RemoveAll(r.WorkspacePath)
}

// Even after the original claim is older than LifecycleClaimTTL, a ruling that
// arrives while teardown is executing is deferred. The workspace is reclaimed
// only while the task is still parked under the archive claim; when the archive
// step finishes, the ruling is applied from the ledger.
func TestDecisionClosedDuringTeardownAfterClaimTTLStaysDeferred(t *testing.T) {
	v := New(t)
	id, dec := parkedTask(t, v, "RC-1")
	h := &dirHooks{dir: newWorkspace(t)}
	h.onTeardown = func() {
		v.Clk.Advance(claimTTL + time.Second)
		resolve(t, v, dec)
		s := task(t, v, id)
		if s.Status == "active" || s.Tier != "PARKED" {
			t.Errorf("the expired claim let the ruling reactivate the task underneath teardown: %+v", s)
		}
		if claimed, _ := claimCols(v, id); claimed != 1 {
			t.Error("the ruling cleared the archive claim underneath teardown")
		}
	}
	cmd(t, v, alice, id, contract.CmdArchive)
	v.Clk.Advance(archGrace + time.Second)

	r := sweep(t, v, h)
	if r.Archived != 1 || r.Aborted != 0 || h.runs() != 1 {
		t.Fatalf("sweep %+v runs=%d", r, h.runs())
	}
	if _, err := os.Stat(filepath.Join(h.dir, "wip.txt")); !os.IsNotExist(err) {
		t.Fatalf("the parked task's workspace was not reclaimed by teardown: %v", err)
	}
	s := task(t, v, id)
	if s.Status != "active" || s.Tier != "ACTIVE" || s.Epoch != 2 || s.Checkpoint == "" {
		t.Fatalf("the deferred ruling must rehydrate the archived task with its checkpoint: %+v", s)
	}
	if taskEvents(v, id, "task.reactivation_deferred") != 1 || taskEvents(v, id, "task.archived") != 1 || taskEvents(v, id, "task.rehydrated") != 1 {
		t.Fatal("deferral, archive and rehydration must all be on the ledger")
	}
	if alertCount(v, "archive_finalize_lost") != 0 || taskEvents(v, id, "task.archive_finalize_lost") != 0 {
		t.Fatal("the final archive update was lost although the claim should have been retained")
	}
	if v.Count(`SELECT COUNT(*) FROM tasks WHERE lifecycle_tier='ARCHIVED' AND status='active'`) != 0 {
		t.Fatal("active + ARCHIVED")
	}
}

// A batch claims every job at the start of the sweep. When job 1's checkpoint
// runs past LifecycleClaimTTL, job 2's pre-teardown check must refresh its
// claim; a ruling during job 2's teardown must still be deferred rather than
// reactivating it under the hook.
func TestLifecycleBatchRefreshesLaterClaimBeforeTeardown(t *testing.T) {
	v := New(t)
	first, _ := parkedTask(t, v, "RC-2A")
	second, secondDec := parkedTask(t, v, "RC-2B")
	h := &batchDirHooks{dirs: map[string]string{first: newWorkspace(t), second: newWorkspace(t)}}
	h.onCheckpoint = func(taskID string) {
		if taskID == first {
			v.Clk.Advance(claimTTL + time.Second)
		}
	}
	h.onTeardown = func(taskID string) {
		if taskID != second {
			return
		}
		now := v.Clk.Now().UnixMilli()
		var claim int64
		if err := v.St.DB().QueryRow(`SELECT archive_claimed_at FROM tasks WHERE task_id=?`, second).Scan(&claim); err != nil {
			t.Errorf("read claim: %v", err)
		} else if claim != now {
			t.Errorf("job 2 entered teardown with the stale batch claim %d; want refreshed claim %d", claim, now)
		}
		resolve(t, v, secondDec)
		if s := task(t, v, second); s.Status == "active" || s.Tier != "PARKED" {
			t.Errorf("job 2 was reactivated underneath teardown: %+v", s)
		}
	}
	cmd(t, v, alice, first, contract.CmdArchive)
	v.Clk.Advance(time.Second) // make job 1 unambiguously first in archive_grace_until order
	cmd(t, v, alice, second, contract.CmdArchive)
	v.Clk.Advance(archGrace + 2*time.Second)

	r := sweep(t, v, h)
	if r.Archived != 2 || r.Aborted != 0 {
		t.Fatalf("sweep %+v", r)
	}
	if h.teardownRuns[first] != 1 || h.teardownRuns[second] != 1 {
		t.Fatalf("teardown runs %+v", h.teardownRuns)
	}
	if s := task(t, v, first); s.Tier != "ARCHIVED" {
		t.Fatalf("job 1 must remain archived on its open decision: %+v", s)
	}
	if s := task(t, v, second); s.Status != "active" || s.Tier != "ACTIVE" || s.Epoch != 2 || s.Checkpoint == "" {
		t.Fatalf("job 2's deferred ruling must apply after its archive step: %+v", s)
	}
	if taskEvents(v, second, "task.reactivation_deferred") != 1 || taskEvents(v, second, "task.archive_finalize_lost") != 0 {
		t.Fatal("job 2 must defer exactly once and must not lose its final archive update")
	}
	if alertCount(v, "archive_finalize_lost") != 0 {
		t.Fatal("unexpected finalize-loss alert")
	}
}

// If teardown has run but the final ARCHIVED update no longer matches the
// claim, the divergence is operator-visible instead of silent.
func TestArchiveFinalizeMismatchAfterTeardownRaisesAlert(t *testing.T) {
	v := New(t)
	id, _ := parkedTask(t, v, "RC-3")
	h := &dirHooks{dir: newWorkspace(t)}
	h.onTeardown = func() {
		if _, err := v.St.DB().Exec(`UPDATE tasks SET archive_claimed_at=NULL WHERE task_id=?`, id); err != nil {
			t.Errorf("break the final claim match: %v", err)
		}
	}
	cmd(t, v, alice, id, contract.CmdArchive)
	v.Clk.Advance(archGrace + time.Second)

	r := sweep(t, v, h)
	if r.Archived != 0 || r.Aborted != 1 || h.runs() != 1 {
		t.Fatalf("sweep %+v runs=%d", r, h.runs())
	}
	if alertCount(v, "archive_finalize_lost") != 1 || taskEvents(v, id, "task.archive_finalize_lost") != 1 {
		t.Fatal("a lost post-teardown archive update must raise both an alert and an audit event")
	}
}

// Resolving a decision opened after a pause reactivates the task without a
// separate resume command. The pre-pause lease row is already ended, so the
// placement must move to the next epoch instead of reusing it.
func TestPauseOpenDecisionResolveAdvancesEndedLeaseEpoch(t *testing.T) {
	v := New(t)
	id := v.Task("PE-1")
	must(t, v.E.EnqueueFencedWriteback(bg, hostLocal, 1, id, fencedWB("wb_pause_decision")))
	cmd(t, v, alice, id, contract.CmdPause)
	if s := task(t, v, id); s.Epoch != 1 || s.Status != "parked_waiting" {
		t.Fatalf("fixture after pause: %+v", s)
	}
	dec := openDec(t, v, id)
	resolve(t, v, dec)

	s := task(t, v, id)
	if s.Status != "active" || s.Tier != "ACTIVE" || s.Epoch != 2 || s.Home != hostLocal {
		t.Fatalf("resolution must place the task at the next lease epoch: %+v", s)
	}
	if v.Count(`SELECT COUNT(*) FROM task_leases WHERE task_id=? AND lease_epoch=1 AND state='ended' AND ended_reason='paused'`, id) != 1 {
		t.Fatal("the pre-pause lease row must stay ended")
	}
	if v.Count(`SELECT COUNT(*) FROM task_leases WHERE task_id=? AND lease_epoch=2 AND state='active' AND host_id=?`, id, hostLocal) != 1 ||
		v.Count(`SELECT COUNT(*) FROM task_leases WHERE task_id=? AND state='active'`, id) != 1 {
		t.Fatal("the active task must hold exactly one active lease row, at epoch 2")
	}
	if v.Count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND seat_id='lead' AND state='active' AND lease_epoch=2`, id) != 1 {
		t.Fatal("the active Lead slot must be fenced at epoch 2")
	}
	wantCode(t, write(t, v, hostLocal, id, 1), "fence_stale_epoch")
	wantCode(t, v.E.EnqueueFencedWriteback(bg, hostLocal, 1, id, fencedWB("wb_pause_decision_late")), "fence_stale_epoch")
	if err := write(t, v, hostLocal, id, 2); err != nil {
		t.Fatalf("the epoch-2 holder must write: %v", err)
	}
	if writebackClaimable(t, v, "wb_pause_decision") {
		t.Fatal("a writeback queued at the ended pre-pause epoch was claimable")
	}
	if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key='wb_pause_decision' AND terminal=1`) != 1 {
		t.Fatal("the pre-pause writeback must be closed when claimed")
	}
}
