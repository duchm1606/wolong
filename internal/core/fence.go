package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/duchoang/wolong/internal/contract"
)

// requireFence is the one guard every write made on behalf of a lease holder,
// and every external effect it queues, passes. The holder must present the
// task's home host and the exact current lease epoch, and the task must still
// have write authority, not be frozen by a partition, and carry no stop. Each
// refusal is a recorded denial or conflict with a stable code.
//
// Only an ACTIVE task has a live compute lease: an ARCHIVED or PURGED task has
// none at all, and a PARKED one has yielded it (paused, waiting on a decision,
// queued). allowParked admits the one write a parked task may still receive:
// the checkpoint its host reports so the work can be saved before an archive.
// ARCHIVED and PURGED are refused for every write, always.
func (t *tc) requireFence(task taskRow, hostID string, epoch int, action string, allowParked bool) error {
	w := who{surface: SurfaceHost, channel: hostID}
	switch {
	case task.Status == "done":
		return t.conflict(task.ID, task.Project, w, action, "task_done", "task is done")
	case !task.WriteAuth:
		return t.deny(task.ID, task.Project, w, action, "no_write_authority", "task holds no write lease")
	case task.Home != hostID:
		return t.deny(task.ID, task.Project, w, action, "fence_wrong_host", fmt.Sprintf("host %s is not the home host of task %s", hostID, task.ID))
	case task.Epoch != epoch:
		return t.conflict(task.ID, task.Project, w, action, "fence_stale_epoch", fmt.Sprintf("lease epoch %d is stale; the task's lease epoch is %d", epoch, task.Epoch))
	case task.Status == "frozen_partition":
		return t.conflict(task.ID, task.Project, w, action, "fence_frozen_partition", "task is frozen by a host partition: writes and acceptance are refused until the host reconnects or a human acts")
	case task.Stop == contract.StopRequested:
		return t.conflict(task.ID, task.Project, w, action, "fence_stop_requested", "a stop was requested for this lease epoch")
	case task.Stop != "":
		return t.conflict(task.ID, task.Project, w, action, "fence_lease_revoked", fmt.Sprintf("this lease epoch ended (%s)", task.Stop))
	case task.Tier == "ARCHIVED" || task.Tier == "PURGED" || task.Tier == "PARKED" && !allowParked:
		// Last, so a more specific refusal (stale epoch, wrong host, stop) still names itself.
		return t.conflict(task.ID, task.Project, w, action, "fence_task_not_active", fmt.Sprintf("task is %s: only an ACTIVE task holds a lease that may write", task.Tier))
	}
	return nil
}

func (e *Engine) fencedTask(t *tc, hostID, taskID string, epoch int, action string, allowParked bool) (taskRow, error) {
	if hostID == "" || taskID == "" {
		return taskRow{}, invalid("missing_fields", "hostId and taskId are required")
	}
	task, err := t.loadTask(taskID)
	if err != nil {
		return task, err
	}
	return task, t.requireFence(task, hostID, epoch, action, allowParked)
}

// RecordFencedWrite appends a lease holder's write to the task's ledger. It is
// the model of every state-changing write a Lead makes: fenced by host and
// lease epoch, so a stale, partitioned or revoked holder can mechanically not
// write. Returns the ledger sequence of the record.
func (e *Engine) RecordFencedWrite(ctx context.Context, hostID string, f contract.FencedWrite) (int64, error) {
	if strings.TrimSpace(f.Kind) == "" {
		return 0, invalid("missing_fields", "kind is required")
	}
	if err := checkText("summary", f.Summary); err != nil {
		return 0, err
	}
	var seq int64
	err := e.run(ctx, func(t *tc) error {
		task, err := e.fencedTask(t, hostID, f.TaskID, f.LeaseEpoch, "task.write", false)
		if err != nil {
			return err
		}
		detail := map[string]any{"hostId": hostID, "leaseEpoch": f.LeaseEpoch, "detail": f.Detail}
		if seq, err = t.event(task.ID, task.Project, "task.write."+f.Kind, f.Summary, who{surface: SurfaceHost, channel: hostID}, "ok", detail); err != nil {
			return err
		}
		_, err = t.tx.ExecContext(t.ctx, `UPDATE tasks SET updated_at=? WHERE task_id=?`, t.now, task.ID)
		return err
	})
	return seq, err
}

// ReportCheckpoint records where a task's resumable state lives (WIP branch,
// native session). Fenced like any write, except that a PARKED task still
// accepts it (a paused task's host saves its work before the archive); an
// ARCHIVED or PURGED task never does.
func (e *Engine) ReportCheckpoint(ctx context.Context, hostID string, r contract.CheckpointReport) (string, error) {
	var id string
	err := e.run(ctx, func(t *tc) error {
		task, err := e.fencedTask(t, hostID, r.TaskID, r.LeaseEpoch, "task.checkpoint", true)
		if err != nil {
			return err
		}
		id, err = t.saveCheckpoint(task, r.WIPBranch, r.NativeSessionID, r.WorkspacePath, r.Summary, who{surface: SurfaceHost, channel: hostID})
		return err
	})
	return id, err
}

// saveCheckpoint persists a checkpoint row and points the task at it.
func (t *tc) saveCheckpoint(task taskRow, wip, session, workspace, summary string, w who) (string, error) {
	id := newID("ckpt_")
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO task_checkpoints(checkpoint_id, task_id, lease_epoch, wip_branch, native_session_id, workspace_path, summary, created_at) VALUES (?,?,?,?,?,?,?,?)`,
		id, task.ID, task.Epoch, wip, session, workspace, summary, t.now); err != nil {
		return "", err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET checkpoint_ref=?, wip_branch=?, native_session_id=?, updated_at=? WHERE task_id=?`, id, wip, session, t.now, task.ID); err != nil {
		return "", err
	}
	_, err := t.event(task.ID, task.Project, "task.checkpointed", fmt.Sprintf("Checkpoint %s (wip %q)", id, wip), w, "ok", map[string]any{"checkpointId": id, "wipBranch": wip, "leaseEpoch": task.Epoch})
	return id, err
}

// EnqueueFencedWriteback queues an external effect on behalf of a lease holder.
// The outbox row carries the holder's lease epoch, so ClaimOutbound re-checks
// the fence at delivery time too: an effect queued under a lease that has since
// moved on is closed and never delivered.
func (e *Engine) EnqueueFencedWriteback(ctx context.Context, hostID string, leaseEpoch int, taskID string, wb contract.ExternalWriteback) error {
	if err := wb.Validate(); err != nil {
		return invalid("bad_writeback", "%v", err)
	}
	return e.run(ctx, func(t *tc) error {
		task, err := e.fencedTask(t, hostID, taskID, leaseEpoch, "task.writeback", false)
		if err != nil {
			return err
		}
		w := who{surface: SurfaceHost, channel: hostID}
		conn, err := t.loadConnection(wb.ConnectionID)
		if err != nil {
			return err
		}
		if conn.ProjectID != task.Project {
			return t.deny(task.ID, task.Project, w, "task.writeback", "cross_project", "connection is bound to a different project than the task")
		}
		if !conn.Enabled {
			return t.deny(task.ID, task.Project, w, "task.writeback", "connection_disabled", fmt.Sprintf("connection %q is disabled", conn.ID))
		}
		var taken int
		if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM outbox WHERE delivery_key=?`, wb.DeliveryKey).Scan(&taken); err != nil {
			return err
		}
		if taken > 0 {
			return t.conflict(task.ID, task.Project, w, "task.writeback", "delivery_key_taken", fmt.Sprintf("deliveryKey %q already exists", wb.DeliveryKey))
		}
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO outbox(delivery_key, connection_id, intent_type, delivery_role, task_id, payload, created_at, lease_epoch) VALUES (?,?,?,?,?,?,?,?)`,
			wb.DeliveryKey, wb.ConnectionID, contract.IntentExternalWriteback, contract.RoleWriteback, task.ID, mustJSON(wb), t.now, leaseEpoch); err != nil {
			return err
		}
		_, err = t.event(task.ID, task.Project, "task.writeback_enqueued", fmt.Sprintf("Fenced writeback %s queued at lease epoch %d", wb.DeliveryKey, leaseEpoch), w, "ok",
			map[string]any{"deliveryKey": wb.DeliveryKey, "leaseEpoch": leaseEpoch})
		return err
	})
}

// fenceVerdict decides at delivery time whether an outbox row written under a
// lease epoch may still leave. closed means it never can (stale or revoked
// lease): the row is closed. hold means not now (the task is frozen by a
// partition, or parked: a lease that is not ACTIVE writes nothing); the row
// stays queued and is re-checked on the next claim. An ARCHIVED or PURGED task
// closes it.
func (t *tc) fenceVerdict(taskID string, rowEpoch int) (closed, hold bool, reason string, err error) {
	task, err := t.loadTask(taskID)
	if err != nil {
		if ee, ok := err.(*Error); ok && ee.Kind == KindNotFound {
			return true, false, "unknown_task", nil
		}
		return false, false, "", err
	}
	switch {
	case task.Epoch != rowEpoch:
		return true, false, fmt.Sprintf("stale_epoch: row epoch %d, task epoch %d", rowEpoch, task.Epoch), nil
	case !task.WriteAuth:
		return true, false, "no_write_authority", nil
	case task.Home == "":
		return true, false, "no_home_host", nil
	case task.Stop != "":
		return true, false, "lease_stopped: " + string(task.Stop), nil
	case task.Tier == "ARCHIVED" || task.Tier == "PURGED":
		return true, false, "task_" + strings.ToLower(task.Tier), nil
	}
	var hostStatus string
	if err := t.tx.QueryRowContext(t.ctx, `SELECT COALESCE((SELECT status FROM hosts WHERE host_id=?),'dead')`, task.Home).Scan(&hostStatus); err != nil {
		return false, false, "", err
	}
	if hostStatus == "dead" {
		return true, false, "home_host_dead", nil
	}
	switch {
	case task.Status == "frozen_partition":
		return false, true, "frozen_partition", nil
	case task.Tier == "PARKED":
		return false, true, "task_parked", nil
	}
	return false, false, "", nil
}

// closeArchivedFences ends the lease of a task that was just archived and
// closes every external effect still queued under it: nothing fenced to that
// lease may leave once the task has no compute and no lease. Each closed row
// leaves an immutable delivery.fenced_rejected event. A row a connector is
// delivering right now (claimed) is left to finish its attempt; its next claim
// is refused by fenceVerdict.
func (t *tc) closeArchivedFences(task taskRow) error {
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE task_leases SET state='ended', ended_at=?, ended_reason='archived' WHERE task_id=? AND state='active'`, t.now, task.ID); err != nil {
		return err
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT delivery_key, lease_epoch FROM outbox WHERE task_id=? AND terminal=0 AND lease_epoch>0 AND claimed_at IS NULL ORDER BY rowid`, task.ID)
	if err != nil {
		return err
	}
	type pend struct {
		key   string
		epoch int
	}
	var list []pend
	for rows.Next() {
		var p pend
		if err := rows.Scan(&p.key, &p.epoch); err != nil {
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
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE outbox SET terminal=1, claimed_at=NULL, claim_owner='', claim_expires_at=NULL WHERE delivery_key=?`, p.key); err != nil {
			return err
		}
		if _, err := t.event(task.ID, task.Project, "delivery.fenced_rejected", fmt.Sprintf("%s closed, never delivered: the task was archived", p.key), who{surface: "core", channel: "lifecycle_sweep"}, "denied",
			map[string]any{"deliveryKey": p.key, "outboxLeaseEpoch": p.epoch, "reason": "task_archived"}); err != nil {
			return err
		}
	}
	return nil
}
