package core

import (
	"context"
	"fmt"

	"github.com/duchoang/wolong/internal/contract"
)

// TaskCommandResult is a task's state after a command.
type TaskCommandResult struct {
	TaskID        string
	Status        string
	LifecycleTier string
	StopState     contract.StopState
	LeaseEpoch    int
	HomeHostID    string
}

// TaskCommand applies a human operator command to a task: pause, resume,
// stop, archive, unarchive or reopen. The caller must be a human principal
// holding policy_loosen in the task's project (a service principal is refused
// and audited even with every grant). The command must be one the task's
// current state accepts (contract.AllowedTaskCommands, the same function the
// ViewDoc's allowedActions come from); anything else is a recorded conflict.
//
//   - stop records stop_requested for the current lease epoch. Slots are kept
//     (the host's compute is still running) and writes are fenced at once; the
//     owning host's confirmation, or a human declare_dead, is what ends it.
//   - resume of a paused task re-enters the queue on its home host. Resume of a
//     task whose lease ended (host_confirmed_stopped or lease_revoked_unconfirmed)
//     is the Lead reassignment: epoch+1, a fresh placement on any healthy host.
//     It is refused while a stop is merely requested or the home host is
//     partitioned (the task is frozen): a possibly-still-running old Lead must
//     never coexist with a new one.
//   - archive opens the undo grace window; unarchive within it cancels, and
//     after it rehydrates an archived task (ARCHIVED -> PARKED -> queue).
func (e *Engine) TaskCommand(ctx context.Context, c Caller, taskID string, cmd contract.TaskCommand) (TaskCommandResult, error) {
	var res TaskCommandResult
	if taskID == "" || !cmd.Valid() {
		return res, invalid("bad_task_command", "taskId and a command of pause|resume|stop|archive|unarchive|reopen are required")
	}
	err := e.run(ctx, func(t *tc) error {
		task, err := t.loadTask(taskID)
		if err != nil {
			return err
		}
		action := "task." + string(cmd)
		w, err := t.authorizeTier(c, task.Project, task.ID, contract.TierPolicyLoosen, action)
		if err != nil {
			return err
		}
		if err := t.checkCommandAllowed(task, cmd, w, action); err != nil {
			return err
		}
		if err := t.applyTaskCommand(task, cmd, w); err != nil {
			return err
		}
		after, err := t.loadTask(taskID)
		if err != nil {
			return err
		}
		res = TaskCommandResult{TaskID: after.ID, Status: after.Status, LifecycleTier: after.Tier, StopState: after.Stop, LeaseEpoch: after.Epoch, HomeHostID: after.Home}
		return nil
	})
	return res, err
}

func (t *tc) checkCommandAllowed(task taskRow, cmd contract.TaskCommand, w who, action string) error {
	for _, a := range contract.AllowedTaskCommands(task.facts()) {
		if a == cmd {
			return nil
		}
	}
	code, msg := "command_not_allowed", fmt.Sprintf("%s is not allowed while the task is %s/%s", cmd, task.Status, task.Tier)
	switch {
	case task.Tier == "PURGED":
		code, msg = "task_purged", "the task was purged"
	case task.ArchiveClaimed.Valid:
		code, msg = "archive_in_progress", "the task is being checkpointed and torn down; retry after the archive completes"
	case task.Stop == contract.StopRequested:
		code, msg = "stop_pending", "a stop is pending: reassignment is blocked until the owning host confirms it stopped at this lease epoch, or a human declares the host dead"
	case task.Status == "frozen_partition" && cmd == contract.CmdResume:
		code, msg = "host_partitioned", fmt.Sprintf("home host %s is partitioned: reassignment is blocked until it confirms a stop or a human declares it dead", task.Home)
	case task.Status == "frozen_partition":
		code, msg = "task_frozen", fmt.Sprintf("home host %s is partitioned: only stop is accepted", task.Home)
	case cmd == contract.CmdStop && task.Home == "":
		code, msg = "no_lease_holder", "the task has no home host holding its lease; there is nothing to stop (use pause)"
	}
	return t.conflict(task.ID, task.Project, w, action, code, msg)
}

func (t *tc) applyTaskCommand(task taskRow, cmd contract.TaskCommand, w who) error {
	summary := func(s string) string { return fmt.Sprintf("%s (by %s)", s, w.principalID) }
	switch cmd {
	case contract.CmdPause:
		if err := t.hold(task.ID, WaitPaused); err != nil {
			return err
		}
		// Pausing yields the compute AND ends the lease: whatever the holder
		// writes under this epoch from now on is stale (resume opens the next one).
		if err := t.endLease(task, "paused"); err != nil {
			return err
		}
		if _, err := t.event(task.ID, task.Project, "task.paused", summary("Task paused; slot yielded"), w, "ok", nil); err != nil {
			return err
		}
		if _, err := t.schedule(); err != nil {
			return err
		}
	case contract.CmdResume:
		if task.Stop.LeaseEnded() {
			if err := t.reassign(task, w); err != nil {
				return err
			}
		} else {
			if err := t.advanceEpoch(task, "resume"); err != nil {
				return err
			}
			if _, err := t.event(task.ID, task.Project, "task.resumed", summary("Task resumed"), w, "ok", nil); err != nil {
				return err
			}
		}
		if _, err := t.settle(task.ID); err != nil {
			return err
		}
	case contract.CmdStop:
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET stop_state='stop_requested', stop_epoch=lease_epoch, queued_at=NULL, updated_at=? WHERE task_id=?`, t.now, task.ID); err != nil {
			return err
		}
		if err := t.revokeLeadCapabilities(task.ID, "stop_requested"); err != nil {
			return err
		}
		if task.Status == "parked_waiting" {
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET waiting_reason=? WHERE task_id=?`, WaitStopRequested, task.ID); err != nil {
				return err
			}
		}
		if _, err := t.event(task.ID, task.Project, "task.stop_requested", summary(fmt.Sprintf("Stop requested for lease epoch %d on host %s", task.Epoch, task.Home)), w, "ok",
			map[string]any{"hostId": task.Home, "leaseEpoch": task.Epoch}); err != nil {
			return err
		}
	case contract.CmdArchive:
		until := t.now + t.e.archiveGrace.Milliseconds()
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET archive_grace_until=?, updated_at=? WHERE task_id=?`, until, t.now, task.ID); err != nil {
			return err
		}
		if _, err := t.event(task.ID, task.Project, "task.archive_requested", summary("Archive requested; undo window open"), w, "ok", map[string]any{"archiveGraceUntil": until}); err != nil {
			return err
		}
	case contract.CmdUnarchive, contract.CmdReopen:
		if err := t.reviveTask(task, w, string(cmd)); err != nil {
			return err
		}
	}
	return t.enqueueStatusCard(task.ID)
}

// reviveTask serves unarchive and reopen. Inside the undo window it only
// cancels the pending archive. Otherwise it rehydrates an ARCHIVED task and
// queues it (reopen also restarts a done one); a task still waiting on a
// decision stays parked on it.
func (t *tc) reviveTask(task taskRow, w who, cmd string) error {
	if task.Tier != "ARCHIVED" && task.Status != "done" {
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET archive_grace_until=NULL, updated_at=? WHERE task_id=?`, t.now, task.ID); err != nil {
			return err
		}
		_, err := t.event(task.ID, task.Project, "task.archive_cancelled", fmt.Sprintf("Archive undone within the grace window (by %s)", w.principalID), w, "ok", nil)
		return err
	}
	if task.Tier == "ARCHIVED" {
		if err := t.rehydrate(task, w, cmd); err != nil {
			return err
		}
	}
	if task.Status == "done" {
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET status='parked_waiting', lifecycle_tier='PARKED', ever_started=1, updated_at=? WHERE task_id=?`, t.now, task.ID); err != nil {
			return err
		}
		if _, err := t.event(task.ID, task.Project, "task.reopened", fmt.Sprintf("Task reopened by %s", w.principalID), w, "ok", nil); err != nil {
			return err
		}
	}
	_, err := t.settle(task.ID)
	return err
}

// rehydrate brings an ARCHIVED task back to PARKED. The checkpoint reference,
// WIP branch and native session are kept for restoration, and the task counts
// as previously started so it re-enters the queue ahead of never-started work.
func (t *tc) rehydrate(task taskRow, w who, why string) error {
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET lifecycle_tier='PARKED', archived_at=NULL, purge_after=NULL, archive_grace_until=NULL, archive_claimed_at=NULL, ever_started=1, updated_at=? WHERE task_id=?`, t.now, task.ID); err != nil {
		return err
	}
	// The archive ended the old lease; the rehydrated task gets a new epoch.
	if err := t.advanceEpoch(task, "rehydrate"); err != nil {
		return err
	}
	_, err := t.event(task.ID, task.Project, "task.rehydrated", fmt.Sprintf("Rehydrated from ARCHIVED (%s); checkpoint %q preserved", why, task.CheckpointRef), w, "ok",
		map[string]any{"checkpointRef": task.CheckpointRef, "reason": why})
	return err
}

// reassign ends the dead lease's claim on the task and opens a new epoch: the
// task is un-homed at epoch+1 and the next placement picks any healthy host.
// Anything the old holder still tries at the old epoch is fenced.
func (t *tc) reassign(task taskRow, w who) error {
	next := task.Epoch + 1
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET lease_epoch=?, home_host_id='', stop_state=NULL, stop_epoch=NULL, updated_at=? WHERE task_id=?`, next, t.now, task.ID); err != nil {
		return err
	}
	if err := t.revokeLeadCapabilities(task.ID, "lease_epoch_changed"); err != nil {
		return err
	}
	if err := t.resetFloorForNewEpoch(task.ID); err != nil {
		return err
	}
	_, err := t.event(task.ID, task.Project, "lease.reassigned", fmt.Sprintf("Lead reassignment: epoch %d -> %d (previous host %s, %s) by %s", task.Epoch, next, task.Home, task.Stop, w.principalID), w, "ok",
		map[string]any{"previousHostId": task.Home, "previousEpoch": task.Epoch, "leaseEpoch": next, "previousStopState": task.Stop})
	return err
}

// advanceEpoch moves a task that has a home host and write authority to the
// next lease epoch after its lease was ended (paused, archived). The next
// placement opens the lease row for the new epoch, so a write the previous
// holder made, or still attempts, under the old epoch can never be mistaken for
// one made after the task came back.
func (t *tc) advanceEpoch(task taskRow, why string) error {
	if task.Home == "" || !task.WriteAuth {
		return nil
	}
	next := task.Epoch + 1
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET lease_epoch=?, updated_at=? WHERE task_id=?`, next, t.now, task.ID); err != nil {
		return err
	}
	if err := t.revokeLeadCapabilities(task.ID, "lease_epoch_changed"); err != nil {
		return err
	}
	if err := t.resetFloorForNewEpoch(task.ID); err != nil {
		return err
	}
	_, err := t.event(task.ID, task.Project, "lease.advanced", fmt.Sprintf("Lease epoch %d -> %d on %s (host %s)", task.Epoch, next, why, task.Home), who{surface: "core", channel: "lifecycle"}, "ok",
		map[string]any{"hostId": task.Home, "previousEpoch": task.Epoch, "leaseEpoch": next, "reason": why})
	return err
}
