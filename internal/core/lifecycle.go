package core

import (
	"context"
	"fmt"

	"github.com/duchoang/wolong/internal/contract"
)

// LifecycleSweepResult reports one SweepLifecycle pass.
type LifecycleSweepResult struct {
	// Archived tasks that were checkpointed, torn down and moved to ARCHIVED.
	Archived int
	// Aborted archives (the checkpoint or teardown failed, or the task was
	// brought back meanwhile); the task stays PARKED.
	Aborted int
	// Deferred archives due but not attempted because no hooks were given.
	Deferred int
	// Purged tasks moved from ARCHIVED to PURGED.
	Purged int
}

type archiveJob struct {
	taskRow
	claim         int64
	workspacePath string
	wipBranch     string
}

// SweepLifecycle advances the 4-tier lifecycle (ACTIVE -> PARKED -> ARCHIVED ->
// PURGED), idempotent.
//
// A task whose archive undo window has passed is checkpointed and torn down:
// hooks.Checkpoint runs first and SYNCHRONOUSLY; only if it succeeds does
// hooks.Teardown run. A checkpoint failure aborts the archive, leaves the task
// PARKED with its workspace untouched, and raises archive_checkpoint_failed.
// The checkpoint row is persisted before teardown starts, so a crash cannot
// lose the only copy of where the work lives. The hooks run outside any ledger
// transaction (they may kill process trees and delete directories); a claim on
// the task keeps a concurrent undo honest meanwhile.
//
// An ARCHIVED task whose retention has expired becomes PURGED. Immutable
// ledger events are never touched.
func (e *Engine) SweepLifecycle(ctx context.Context, hooks contract.TeardownHooks) (LifecycleSweepResult, error) {
	var res LifecycleSweepResult
	var jobs []archiveJob
	err := e.run(ctx, func(t *tc) error {
		jobs = nil
		rows, err := t.tx.QueryContext(t.ctx, `SELECT `+taskCols+`, COALESCE(wip_branch,''), COALESCE((SELECT c.workspace_path FROM task_checkpoints c WHERE c.task_id=tasks.task_id ORDER BY c.created_at DESC, c.rowid DESC LIMIT 1),'')
			FROM tasks WHERE archive_grace_until IS NOT NULL AND archive_grace_until <= ? AND lifecycle_tier IN ('ACTIVE','PARKED')
			AND status NOT IN ('active','frozen_partition') AND (stop_state IS NULL OR stop_state<>'stop_requested')
			AND (archive_claimed_at IS NULL OR archive_claimed_at <= ?) ORDER BY archive_grace_until, task_id`, t.now, t.now-t.e.lifecycleClaimTTL.Milliseconds())
		if err != nil {
			return err
		}
		for rows.Next() {
			var j archiveJob
			var wa, es int
			var stop, kind string
			if err := rows.Scan(&j.ID, &j.Project, &j.Status, &j.Tier, &wa, &j.Epoch, &j.Home, &stop, &j.FrozenFrom, &j.WaitReason, &j.WaitDeadline, &j.QueuedAt, &es, &j.ArchiveGrace, &j.ArchiveClaimed, &j.CheckpointRef, &kind, &j.wipBranch, &j.workspacePath); err != nil {
				rows.Close()
				return err
			}
			j.WriteAuth, j.EverStarted, j.Stop, j.RunnerKind = wa == 1, es == 1, contract.StopState(stop), contract.RunnerKind(kind)
			jobs = append(jobs, j)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if hooks == nil {
			res.Deferred = len(jobs)
			jobs = nil
			return nil
		}
		for i := range jobs {
			jobs[i].claim = t.now
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET archive_claimed_at=? WHERE task_id=?`, t.now, jobs[i].ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	for _, j := range jobs {
		ok, err := e.archiveOne(ctx, hooks, j)
		if err != nil {
			return res, err
		}
		if ok {
			res.Archived++
		} else {
			res.Aborted++
		}
	}
	err = e.run(ctx, func(t *tc) error {
		res.Purged = 0
		rows, err := t.tx.QueryContext(t.ctx, `SELECT task_id, project_id FROM tasks WHERE lifecycle_tier='ARCHIVED' AND purge_after IS NOT NULL AND purge_after <= ? ORDER BY task_id`, t.now)
		if err != nil {
			return err
		}
		type pt struct{ id, project string }
		var list []pt
		for rows.Next() {
			var p pt
			if err := rows.Scan(&p.id, &p.project); err != nil {
				rows.Close()
				return err
			}
			list = append(list, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, p := range list {
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET lifecycle_tier='PURGED', checkpoint_ref=NULL, wip_branch=NULL, native_session_id=NULL, purge_after=NULL, updated_at=? WHERE task_id=?`, t.now, p.id); err != nil {
				return err
			}
			if _, err := t.event(p.id, p.project, "task.purged", "Retention expired: ARCHIVED -> PURGED (checkpoint reference dropped; ledger events are kept)", who{surface: "core", channel: "lifecycle_sweep"}, "info", nil); err != nil {
				return err
			}
			res.Purged++
		}
		return nil
	})
	return res, err
}

// archiveOne checkpoints, tears down and archives one claimed task. It
// reports whether the task ended ARCHIVED.
func (e *Engine) archiveOne(ctx context.Context, hooks contract.TeardownHooks, j archiveJob) (bool, error) {
	sys := who{surface: "core", channel: "lifecycle_sweep"}
	claim := j.claim
	abort := func(alertKind, why string) (bool, error) {
		return false, e.run(ctx, func(t *tc) error {
			r, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET archive_grace_until=NULL, archive_claimed_at=NULL, updated_at=? WHERE task_id=? AND archive_claimed_at=?`, t.now, j.ID, claim)
			if err != nil {
				return err
			}
			if n, _ := r.RowsAffected(); n == 0 {
				return nil // superseded: the task was brought back meanwhile
			}
			if err := t.alert(j.Project, "critical", alertKind, fmt.Sprintf("%s@%d", j.ID, t.now), fmt.Sprintf("Archive of task %s aborted: %s. The task stays PARKED.", j.ID, why)); err != nil {
				return err
			}
			if _, err := t.event(j.ID, j.Project, "task.archive_aborted", "Archive aborted: "+why, sys, "conflict", map[string]any{"code": alertKind}); err != nil {
				return err
			}
			// A ruling that arrived while the claim held the task was deferred; the claim is gone, so apply it.
			_, err = t.reactivateClosed(j.ID, sys)
			return err
		})
	}
	ck, err := hooks.Checkpoint(ctx, contract.CheckpointRequest{TaskID: j.ID, HostID: j.Home, LeaseEpoch: j.Epoch, WorkspacePath: j.workspacePath, WIPBranch: j.wipBranch})
	if err != nil {
		return abort("archive_checkpoint_failed", "checkpoint failed ("+err.Error()+"); workspace left untouched")
	}
	// Verify, in the ledger and atomically with persisting the checkpoint, that
	// the claim is still ours and the task is still PARKED. Teardown kills
	// processes and deletes a directory, so this is the last point at which a
	// task that came back to life (a ruling closed its decision while the
	// checkpoint ran) can be spared: it is superseded here, before teardown, with
	// its workspace untouched.
	superseded := false
	refreshedClaim := int64(0)
	if err := e.run(ctx, func(t *tc) error {
		superseded = false
		r, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET archive_claimed_at=? WHERE task_id=? AND archive_claimed_at=? AND lifecycle_tier='PARKED'`, t.now, j.ID, claim)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			superseded = true
			return nil
		}
		refreshedClaim = t.now
		revived, err := t.reactivateClosed(j.ID, sys)
		if err != nil {
			return err
		}
		if revived {
			superseded = true
			_, err = t.event(j.ID, j.Project, "task.archive_aborted", "Archive superseded before teardown: the task's last open decision was closed while the checkpoint ran", sys, "info", map[string]any{"code": "decision_closed_during_archive"})
			return err
		}
		_, err = t.saveCheckpoint(j.taskRow, ck.WIPBranch, ck.NativeSessionID, ck.WorkspacePath, ck.Summary, sys)
		return err
	}); err != nil {
		return false, err
	}
	if superseded {
		return false, nil
	}
	claim = refreshedClaim
	ws := ck.WorkspacePath
	if ws == "" {
		ws = j.workspacePath
	}
	if err := hooks.Teardown(ctx, contract.TeardownRequest{TaskID: j.ID, HostID: j.Home, LeaseEpoch: j.Epoch, WorkspacePath: ws}); err != nil {
		return abort("archive_teardown_failed", "teardown failed after a successful checkpoint ("+err.Error()+")")
	}
	done := false
	err = e.run(ctx, func(t *tc) error {
		purgeAfter := t.now + t.e.purgeRetention.Milliseconds()
		// Re-verified here as well: an ACTIVE task is never marked ARCHIVED.
		r, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET lifecycle_tier='ARCHIVED', archived_at=?, purge_after=?, archive_grace_until=NULL, archive_claimed_at=NULL, queued_at=NULL, updated_at=?
			WHERE task_id=? AND archive_claimed_at=? AND lifecycle_tier='PARKED'`, t.now, purgeAfter, t.now, j.ID, claim)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			if err := t.alert(j.Project, "critical", "archive_finalize_lost", fmt.Sprintf("%s@%d", j.ID, t.now), fmt.Sprintf("Archive of task %s tore down its workspace but the final ARCHIVED update matched no row; inspect the task before retrying.", j.ID)); err != nil {
				return err
			}
			_, err := t.event(j.ID, j.Project, "task.archive_finalize_lost", "Teardown executed but the final ARCHIVED update matched no row", sys, "conflict", map[string]any{"code": "archive_finalize_lost", "leaseEpoch": j.Epoch})
			return err
		}
		done = true
		if _, err := t.releaseSlots(j.ID); err != nil {
			return err
		}
		if _, err := t.event(j.ID, j.Project, "task.archived", "Checkpointed, torn down and archived; workspace reclaimed", sys, "ok", map[string]any{"purgeAfter": purgeAfter}); err != nil {
			return err
		}
		after, err := t.loadTask(j.ID)
		if err != nil {
			return err
		}
		if err := t.closeArchivedFences(after); err != nil {
			return err
		}
		if err := t.enqueueStatusCard(j.ID); err != nil {
			return err
		}
		// A ruling that closed the task's last decision while the teardown ran was
		// deferred: the task was archived, so it comes straight back (late-reply semantics).
		if _, err := t.reactivateClosed(j.ID, sys); err != nil {
			return err
		}
		_, err = t.schedule()
		return err
	})
	return done, err
}

// reactivateClosed applies a closure that was deferred because an archive held
// the task: a decision-parked task with no open decision left is rehydrated (if
// the archive finished meanwhile) and settled. It reports whether it did.
func (t *tc) reactivateClosed(taskID string, w who) (bool, error) {
	task, err := t.loadTask(taskID)
	if err != nil {
		return false, err
	}
	if task.Status != "parked_needs_decision" && task.Status != "parked_blocked" || task.Tier == "PURGED" {
		return false, nil
	}
	if task.WaitReason == WaitAbortedByHuman {
		return false, nil // an abort is final: no sweep revives it
	}
	var open int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM decisions WHERE task_id=? AND status='open'`, taskID).Scan(&open); err != nil {
		return false, err
	}
	if open > 0 {
		return false, nil
	}
	if task.Tier == "ARCHIVED" {
		if err := t.rehydrate(task, w, "decision_closed_during_archive"); err != nil {
			return false, err
		}
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET archive_claimed_at=NULL, archive_grace_until=NULL WHERE task_id=?`, taskID); err != nil {
		return false, err
	}
	if _, err := t.settle(taskID); err != nil {
		return false, err
	}
	return true, t.enqueueStatusCard(taskID)
}
