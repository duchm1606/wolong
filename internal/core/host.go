package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/harness"
)

// SurfaceHost attributes ledger records written on behalf of an execution host.
const SurfaceHost = "host"

// Waiting reasons of a parked_waiting task. The first three are queue
// reasons (the scheduler retries them); the rest are held until a human acts.
const (
	WaitHostQuotaExhausted = contract.WaitHostQuotaExhausted
	WaitNoHostAvailable    = contract.WaitNoHostAvailable
	WaitHomeHostUnavail    = contract.WaitHomeHostUnavail
	WaitHomeHostDraining   = contract.WaitHomeHostDraining
	WaitPaused             = contract.WaitPaused
	WaitStopped            = contract.WaitStopped
	WaitStopRequested      = contract.WaitStopRequested
	WaitLeaseRevoked       = contract.WaitLeaseRevoked
)

// ---- Row loaders ---------------------------------------------------------

// taskRow is the Milestone 3 view of a tasks row.
type taskRow struct {
	ID, Project, Status, Tier string
	WriteAuth                 bool
	Epoch                     int
	Home                      string
	Stop                      contract.StopState
	FrozenFrom, WaitReason    string
	WaitDeadline              sql.NullInt64
	QueuedAt                  sql.NullInt64
	EverStarted               bool
	ArchiveGrace              sql.NullInt64
	ArchiveClaimed            sql.NullInt64
	CheckpointRef             string
	RunnerKind                contract.RunnerKind
}

const taskCols = `task_id, project_id, status, lifecycle_tier, write_authority, lease_epoch, home_host_id, COALESCE(stop_state,''), COALESCE(frozen_from_status,''), waiting_reason,
	wait_deadline_at, queued_at, ever_started, archive_grace_until, archive_claimed_at, COALESCE(checkpoint_ref,''), runner_kind`

type rowScanner interface{ Scan(dest ...any) error }

func scanTask(r rowScanner) (taskRow, error) {
	var k taskRow
	var wa, es int
	var stop, kind string
	err := r.Scan(&k.ID, &k.Project, &k.Status, &k.Tier, &wa, &k.Epoch, &k.Home, &stop, &k.FrozenFrom, &k.WaitReason, &k.WaitDeadline, &k.QueuedAt, &es, &k.ArchiveGrace, &k.ArchiveClaimed, &k.CheckpointRef, &kind)
	k.WriteAuth, k.EverStarted, k.Stop, k.RunnerKind = wa == 1, es == 1, contract.StopState(stop), contract.RunnerKind(kind)
	return k, err
}

func (t *tc) loadTask(id string) (taskRow, error) {
	k, err := scanTask(t.tx.QueryRowContext(t.ctx, `SELECT `+taskCols+` FROM tasks WHERE task_id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return k, notFound("unknown_task", "task %q does not exist", id)
	}
	return k, err
}

func (k taskRow) facts() contract.TaskFacts {
	return contract.TaskFacts{
		Status: k.Status, LifecycleTier: k.Tier, StopState: k.Stop, HomeHostID: k.Home, WriteAuthority: k.WriteAuth,
		Queued: k.QueuedAt.Valid, ArchiveGrace: k.ArchiveGrace.Valid, ArchiveClaimed: k.ArchiveClaimed.Valid,
	}
}

// hostRow is a hosts row.
type hostRow struct {
	ID, Label, Status string
	Draining          bool
	LastHeartbeat     int64
	Harnesses         []string
	Capabilities      map[string][]string
	QuotaLimit        int
	OpenTasksLimit    int
	PartitionedAt     sql.NullInt64
}

const hostCols = `host_id, label, status, draining, last_heartbeat_at, harnesses, capabilities, quota_limit, open_tasks_limit, partitioned_at`

func scanHost(r rowScanner) (hostRow, error) {
	var h hostRow
	var dr int
	var hs, cs string
	if err := r.Scan(&h.ID, &h.Label, &h.Status, &dr, &h.LastHeartbeat, &hs, &cs, &h.QuotaLimit, &h.OpenTasksLimit, &h.PartitionedAt); err != nil {
		return h, err
	}
	h.Draining = dr == 1
	if err := json.Unmarshal([]byte(hs), &h.Harnesses); err != nil {
		return h, err
	}
	return h, json.Unmarshal([]byte(cs), &h.Capabilities)
}

func (t *tc) loadHost(id string) (hostRow, error) {
	h, err := scanHost(t.tx.QueryRowContext(t.ctx, `SELECT `+hostCols+` FROM hosts WHERE host_id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return h, notFound("unknown_host", "host %q is not registered", id)
	}
	return h, err
}

// effectiveStatus is the displayed host status: dead > partitioned > draining > online.
func (h hostRow) effectiveStatus() contract.HostStatus {
	return EffectiveHostStatus(h.Status, h.Draining)
}

// EffectiveHostStatus derives the displayed host status from the stored status and drain flag.
func EffectiveHostStatus(stored string, draining bool) contract.HostStatus {
	return contract.EffectiveHostStatus(stored, draining)
}

// hostUsed is the live quota usage of a host: COUNT of its active slots,
// evaluated inside the caller's single-writer transaction.
func (t *tc) hostUsed(hostID string) (int, error) {
	var n int
	err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM seat_slots WHERE host_id=? AND state='active'`, hostID).Scan(&n)
	return n, err
}

func capSet(caps []string) harness.CapabilitySet {
	s := make(harness.CapabilitySet, len(caps))
	for _, c := range caps {
		s[harness.Capability(c)] = struct{}{}
	}
	return s
}

// ---- Slots ---------------------------------------------------------------

// releaseSlots releases every active slot a task holds (entering PARKED yields
// compute immediately) and reports how many it released.
func (t *tc) releaseSlots(taskID string) (int, error) {
	// Every squad turn that held one of these slots ends with it, and the Lead
	// capability of the task dies with the lease the slots belonged to.
	if err := t.interruptTaskTurns(taskID, "task_slots_released"); err != nil {
		return 0, err
	}
	res, err := t.tx.ExecContext(t.ctx, `UPDATE seat_slots SET state='released', released_at=? WHERE task_id=? AND state='active'`, t.now, taskID)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func (t *tc) hasLeadSlot(taskID string) (bool, error) {
	var n int
	err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND seat_id='lead' AND state='active'`, taskID).Scan(&n)
	return n > 0, err
}

// yieldLeadSlot gives back the Lead slot of a task whose Lead is idle (its
// verified commit awaits independent review). The task stays active and keeps
// its lease: only the compute is yielded, so a quota-bound host can seat the
// reviewers the task is waiting for. The freed capacity goes to the queue.
func (t *tc) yieldLeadSlot(task taskRow, why string) error {
	res, err := t.tx.ExecContext(t.ctx, `UPDATE seat_slots SET state='released', released_at=? WHERE task_id=? AND seat_id='lead' AND state='active'`, t.now, task.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	if _, err := t.event(task.ID, task.Project, "task.lead_yielded", "Lead slot yielded: "+why, who{surface: "core", channel: "scheduler"}, "ok",
		map[string]any{"leaseEpoch": task.Epoch, "reason": why}); err != nil {
		return err
	}
	_, err = t.schedule()
	return err
}

// leadIdle reports whether the task's Lead has deliberately yielded its slot: a
// verified commit awaits independent review.
func (t *tc) leadIdle(taskID string) (bool, error) {
	var status, kind string
	err := t.tx.QueryRowContext(t.ctx, `SELECT evidence_floor_status, runner_kind FROM tasks WHERE task_id=?`, taskID).Scan(&status, &kind)
	// A squad task's Lead holds compute only while one of its turns runs.
	return status == string(contract.FloorPendingBeforeAcceptance) || contract.RunnerKind(kind) == contract.RunnerSLP, err
}

// leadAwaitingReviewAtEpoch reports whether reactivating the task should not
// give its Lead compute: a verified commit at the task's current, still-open
// lease epoch is already awaiting independent review. An ended lease fails this
// check even if the stale floor row still says pending; placement must advance
// the epoch and start a real Lead instead.
func (t *tc) leadAwaitingReviewAtEpoch(taskID string, epoch int) (bool, error) {
	var n int
	err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM tasks k
		JOIN task_leases l ON l.task_id=k.task_id AND l.lease_epoch=? AND l.state='active'
		WHERE k.task_id=? AND k.evidence_floor_status=?
		AND EXISTS (SELECT 1 FROM task_facts f WHERE f.task_id=k.task_id AND f.lease_epoch=? AND f.verify_exit_code=0)`,
		epoch, taskID, string(contract.FloorPendingBeforeAcceptance), epoch).Scan(&n)
	return n > 0, err
}

// resetFloorForNewEpoch clears the evidence floor STATUS when the lease epoch
// advances: facts are per epoch, so "satisfied" or "pending" from the previous
// epoch must not be shown at a new epoch that has no commit yet. The ratchet
// (required_reviewers, topology and rule) is deliberately kept.
func (t *tc) resetFloorForNewEpoch(taskID string) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET evidence_floor_status='' WHERE task_id=? AND evidence_floor_status<>''`, taskID)
	return err
}

// pickHost returns the least-loaded online, non-draining host with a free
// slot (ties broken by host ID). When there is none the reason says why.
func (t *tc) pickHost(kind contract.RunnerKind) (hostID, reason string, err error) {
	const used = `(SELECT COUNT(*) FROM seat_slots s WHERE s.host_id=h.host_id AND s.state='active')`
	// A host is a candidate only for the runner kinds it reported.
	const runs = `EXISTS (SELECT 1 FROM json_each(h.runner_kinds) WHERE value=?)`
	err = t.tx.QueryRowContext(t.ctx, `SELECT h.host_id FROM hosts h WHERE h.status='online' AND h.draining=0 AND `+runs+` AND `+used+` < h.quota_limit
		ORDER BY `+used+`, h.host_id LIMIT 1`, string(kind)).Scan(&hostID)
	if err == nil {
		return hostID, "", nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}
	var eligible int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM hosts h WHERE h.status='online' AND h.draining=0 AND `+runs, string(kind)).Scan(&eligible); err != nil {
		return "", "", err
	}
	if eligible == 0 {
		return "", WaitNoHostAvailable, nil
	}
	return "", WaitHostQuotaExhausted, nil
}

// place tries to give a write-authority task its Lead slot. A task that
// already has a home host re-acquires on that host only (write locality);
// a task with none is homed on the least-loaded eligible host. On success the
// task is active; otherwise reason says why it still waits.
func (t *tc) place(task taskRow) (bool, string, error) {
	// A placement is a natural boundary: queued lateral and loosen config changes
	// (host quotas among them) take effect before the slot decision is made.
	if err := t.promoteConfig(); err != nil {
		return false, "", err
	}
	if task.Stop != "" {
		return false, waitReasonForStop(task.Stop), nil
	}
	// A Lead awaiting independent review is deliberately idle. Reactivating the
	// task after a decision round-trip must not consume compute: at quota 1 that
	// slot is needed by the reviewer the task is waiting for. Because no slot is
	// acquired, host capacity and availability do not gate this activation.
	idle, err := t.leadAwaitingReviewAtEpoch(task.ID, task.Epoch)
	if err != nil {
		return false, "", err
	}
	if idle {
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET status='active', lifecycle_tier='ACTIVE', waiting_reason='', queued_at=NULL, wait_deadline_at=NULL, ever_started=1, archive_grace_until=NULL, archive_claimed_at=NULL, updated_at=? WHERE task_id=?`, t.now, task.ID); err != nil {
			return false, "", err
		}
		_, err := t.event(task.ID, task.Project, "task.lead_idle", fmt.Sprintf("Task active without Lead slot: verified commit awaits independent review (lease epoch %d)", task.Epoch), who{surface: "core", channel: "scheduler"}, "ok",
			map[string]any{"leaseEpoch": task.Epoch, "reason": "awaiting_independent_review"})
		if err == nil && task.RunnerKind == contract.RunnerSLP {
			return true, "", t.wakeLead(task, "task_placed")
		}
		return true, "", err
	}
	hostID := task.Home
	if hostID == "" {
		var reason string
		var err error
		if hostID, reason, err = t.pickHost(task.RunnerKind); err != nil || hostID == "" {
			return false, reason, err
		}
	} else {
		h, err := scanHost(t.tx.QueryRowContext(t.ctx, `SELECT `+hostCols+` FROM hosts WHERE host_id=?`, hostID))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return false, WaitHomeHostUnavail, nil
		case err != nil:
			return false, "", err
		case h.Status != "online":
			return false, WaitHomeHostUnavail, nil
		case h.Draining:
			return false, WaitHomeHostDraining, nil
		}
		can, err := t.hostRunsKind(hostID, task.RunnerKind)
		if err != nil {
			return false, "", err
		}
		if !can {
			return false, WaitHomeHostUnavail, nil
		}
		used, err := t.hostUsed(hostID)
		if err != nil {
			return false, "", err
		}
		if used >= h.QuotaLimit {
			return false, WaitHostQuotaExhausted, nil
		}
	}
	// One lease row per (task, epoch): opened on first placement at that epoch.
	// A task re-placed at an epoch whose row is still open (it only yielded its
	// slot to a decision) keeps it. If the row at the current epoch already
	// ended (pause followed by decision resolution), placement first advances
	// the epoch; reusing it would make pre-pause writes indistinguishable.
	for {
		var leaseState string
		err := t.tx.QueryRowContext(t.ctx, `SELECT state FROM task_leases WHERE task_id=? AND lease_epoch=?`, task.ID, task.Epoch).Scan(&leaseState)
		if errors.Is(err, sql.ErrNoRows) || leaseState == "active" {
			break
		}
		if err != nil {
			return false, "", err
		}
		next := task.Epoch + 1
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET lease_epoch=?, updated_at=? WHERE task_id=?`, next, t.now, task.ID); err != nil {
			return false, "", err
		}
		if err := t.revokeLeadCapabilities(task.ID, "lease_epoch_changed"); err != nil {
			return false, "", err
		}
		if _, err := t.event(task.ID, task.Project, "lease.advanced", fmt.Sprintf("Lease epoch %d -> %d on placement after the prior row had already ended (host %s)", task.Epoch, next, hostID), who{surface: "core", channel: "scheduler"}, "ok",
			map[string]any{"hostId": hostID, "previousEpoch": task.Epoch, "leaseEpoch": next, "reason": "placement_after_ended_lease"}); err != nil {
			return false, "", err
		}
		if err := t.resetFloorForNewEpoch(task.ID); err != nil {
			return false, "", err
		}
		task.Epoch = next
	}
	// A squad task's Lead is charged compute per turn (ClaimHostTurn), not per
	// placement: placing it grants the lease and homes it, and wakes its Lead.
	if task.RunnerKind != contract.RunnerSLP {
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, driver_id, read_only, lease_epoch, state, started_at) VALUES (?,?,?,?,?,?,?,?,?)`,
			newID("slot_"), task.ID, hostID, "lead", "", 0, task.Epoch, "active", t.now); err != nil {
			return false, "", err
		}
	}
	if task.Home == "" {
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET home_host_id=? WHERE task_id=?`, hostID, task.ID); err != nil {
			return false, "", err
		}
	}
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO task_leases(task_id, lease_epoch, host_id, state, granted_at)
		SELECT ?,?,?,?,? WHERE NOT EXISTS (SELECT 1 FROM task_leases WHERE task_id=? AND lease_epoch=?)`, task.ID, task.Epoch, hostID, "active", t.now, task.ID, task.Epoch); err != nil {
		return false, "", err
	}
	// An ACTIVE task carries no archive claim: becoming active supersedes any
	// archive in flight (archiveOne re-verifies the claim before it tears down).
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET status='active', lifecycle_tier='ACTIVE', waiting_reason='', queued_at=NULL, wait_deadline_at=NULL, ever_started=1, archive_grace_until=NULL, archive_claimed_at=NULL, updated_at=? WHERE task_id=?`, t.now, task.ID); err != nil {
		return false, "", err
	}
	if _, err = t.event(task.ID, task.Project, "task.placed", fmt.Sprintf("Lead slot acquired on host %s (lease epoch %d)", hostID, task.Epoch), who{surface: "core", channel: "scheduler"}, "ok",
		map[string]any{"hostId": hostID, "leaseEpoch": task.Epoch}); err != nil {
		return false, "", err
	}
	if task.RunnerKind == contract.RunnerSLP {
		task.Home = hostID
		return true, "", t.wakeLead(task, "task_placed")
	}
	return true, "", nil
}

func waitReasonForStop(s contract.StopState) string {
	switch s {
	case contract.StopRequested:
		return WaitStopRequested
	case contract.StopHostConfirmed:
		return WaitStopped
	}
	return WaitLeaseRevoked
}

// hold parks a task as parked_waiting outside the scheduling queue: it stays
// until a human resumes it.
func (t *tc) hold(taskID, reason string) error {
	if err := t.revokeLeadCapabilities(taskID, "task_held:"+reason); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET status='parked_waiting', lifecycle_tier='PARKED', waiting_reason=?, queued_at=NULL, wait_deadline_at=NULL, updated_at=? WHERE task_id=?`, reason, t.now, taskID)
	return err
}

// settle moves a task that just lost its last blocker towards running: it
// leaves a task with an open decision parked, holds a stopped one, activates a
// read-only one, and queues-then-places a write-authority one. Returns the
// task's status afterwards.
func (t *tc) settle(taskID string) (string, error) {
	task, err := t.loadTask(taskID)
	if err != nil {
		return "", err
	}
	var open int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM decisions WHERE task_id=? AND status='open'`, taskID).Scan(&open); err != nil {
		return "", err
	}
	switch {
	case open > 0:
		return task.Status, nil
	case task.Stop != "":
		return "parked_waiting", t.hold(taskID, waitReasonForStop(task.Stop))
	case !task.WriteAuth:
		_, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET status='active', lifecycle_tier='ACTIVE', waiting_reason='', queued_at=NULL, archive_grace_until=NULL, archive_claimed_at=NULL, updated_at=? WHERE task_id=?`, t.now, taskID)
		return "active", err
	}
	// Join the queue (keeping an earlier position), then try to place.
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET status='parked_waiting', lifecycle_tier='PARKED', queued_at=COALESCE(queued_at,?), archive_grace_until=NULL, updated_at=? WHERE task_id=?`, t.now, t.now, taskID); err != nil {
		return "", err
	}
	task.Status = "parked_waiting"
	placed, reason, err := t.place(task)
	if err != nil {
		return "", err
	}
	if placed {
		return "active", nil
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET waiting_reason=? WHERE task_id=?`, reason, taskID); err != nil {
		return "", err
	}
	_, err = t.event(taskID, task.Project, "task.waiting", "Waiting: "+reason, who{surface: "core", channel: "scheduler"}, "info", map[string]any{"reason": reason})
	return "parked_waiting", err
}

// schedule hands free capacity to the queue, in order: previously-started
// tasks before never-started ones, then first-come. Idempotent; it runs after
// anything that frees or adds capacity.
func (t *tc) schedule() ([]string, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT `+taskCols+` FROM tasks
		WHERE status='parked_waiting' AND queued_at IS NOT NULL AND write_authority=1 AND stop_state IS NULL AND lifecycle_tier='PARKED'
		ORDER BY ever_started DESC, queued_at ASC, task_id ASC`)
	if err != nil {
		return nil, err
	}
	var queue []taskRow
	for rows.Next() {
		k, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		queue = append(queue, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var placedIDs []string
	for _, k := range queue {
		ok, reason, err := t.place(k)
		if err != nil {
			return placedIDs, err
		}
		if !ok {
			if reason != k.WaitReason {
				if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET waiting_reason=? WHERE task_id=?`, reason, k.ID); err != nil {
					return placedIDs, err
				}
			}
			continue
		}
		placedIDs = append(placedIDs, k.ID)
		if err := t.enqueueStatusCard(k.ID); err != nil {
			return placedIDs, err
		}
	}
	return placedIDs, nil
}

// ScheduleWaitingTasks runs one scheduling pass over the queue and reports the
// tasks it activated. Core runs it after every transition that frees capacity;
// a periodic caller makes it a safety net.
func (e *Engine) ScheduleWaitingTasks(ctx context.Context) ([]string, error) {
	var ids []string
	err := e.run(ctx, func(t *tc) (err error) {
		ids, err = t.schedule()
		return err
	})
	return ids, err
}

// ---- Read-only seats ------------------------------------------------------

// DispatchReadOnlySeat places a read-only seat on ANY online, non-draining
// host that has a free slot and whose declared capabilities can mechanically
// enforce read-only for the driver. The seat is pinned to an explicit
// snapshotRef. It needs neither write authority nor the task's home host:
// read mobility, write locality.
//
// Hosts are tried least-used first, ties by host ID, so the choice is
// deterministic: a host whose slots are busy with a task's Lead is passed over
// for an idle one, unless the request names a host to avoid (AvoidHostID), which
// is then tried only after every other candidate. A host that has not yet advertised a driver (a freshly
// registered remote host before its first heartbeat) is never a candidate.
// The dispatch metadata of the request is stored with the slot (seat_dispatches)
// for the host that will run the seat to read back (ListPlacedSeats).
//
// This is the local, unfenced entry: the caller is the daemon itself.
// DispatchReadOnlySeatFrom is the one a host credential reaches.
func (e *Engine) DispatchReadOnlySeat(ctx context.Context, req contract.SeatDispatchRequest) (contract.SeatSlot, error) {
	return e.dispatchReadOnlySeat(ctx, "", req)
}

// DispatchReadOnlySeatFrom is DispatchReadOnlySeat on behalf of the host
// callerHostID, which must be registered, not dead, and either the task's home
// host or (while the task still has no home) any host: the same hosts that
// ListRunnableTasks offers the task to. A host that is neither cannot place
// seats on a task it does not own.
func (e *Engine) DispatchReadOnlySeatFrom(ctx context.Context, callerHostID string, req contract.SeatDispatchRequest) (contract.SeatSlot, error) {
	if callerHostID == "" {
		return contract.SeatSlot{}, invalid("missing_fields", "hostId is required")
	}
	return e.dispatchReadOnlySeat(ctx, callerHostID, req)
}

// Bounds on the dispatch metadata a dispatcher may attach to a seat.
const (
	maxDispatchLabel = 64  // role, model, thinking, avoidHostId
	maxDispatchRef   = 256 // baseCommit
)

func validateDispatchMetadata(req contract.SeatDispatchRequest) error {
	for field, v := range map[string]string{"role": req.Role, "model": req.Model, "thinking": req.Thinking, "avoidHostId": req.AvoidHostID, "baseCommit": req.BaseCommit} {
		max := maxDispatchLabel
		if field == "baseCommit" {
			max = maxDispatchRef
		}
		if len(v) > max {
			return invalid("text_too_large", "%s exceeds %d bytes", field, max)
		}
		if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			return invalid("bad_text", "%s must be valid text", field)
		}
	}
	if req.ReviewIndex < 0 || req.ReviewTotal < 0 || req.ReviewIndex > req.ReviewTotal || req.ReviewTotal > 0 && req.ReviewIndex == 0 {
		return invalid("bad_review_position", "reviewIndex (1-based) must be within reviewTotal; both are zero for a seat that is not a team member")
	}
	if req.LeaseEpoch < 0 {
		return invalid("bad_lease_epoch", "leaseEpoch must not be negative")
	}
	if req.SeatTimeoutMS < 0 || req.SeatTimeoutMS > contract.MaxSeatTimeoutMS {
		return invalid("bad_seat_timeout", "seatTimeoutMs must be between 0 and %d", contract.MaxSeatTimeoutMS)
	}
	if len(req.DeclinedHostIDs) > contract.MaxDeclinedHosts {
		return invalid("too_many_declined_hosts", "at most %d declinedHostIds", contract.MaxDeclinedHosts)
	}
	for _, h := range req.DeclinedHostIDs {
		if len(h) > maxDispatchLabel || !utf8.ValidString(h) || strings.ContainsRune(h, 0) {
			return invalid("bad_text", "declinedHostIds entries must be valid text of at most %d bytes", maxDispatchLabel)
		}
	}
	return nil
}

func (e *Engine) dispatchReadOnlySeat(ctx context.Context, callerHostID string, req contract.SeatDispatchRequest) (contract.SeatSlot, error) {
	var out contract.SeatSlot
	if req.TaskID == "" || req.SeatID == "" || req.DriverID == "" {
		return out, invalid("missing_fields", "taskId, seatId and driverId are required")
	}
	if strings.TrimSpace(req.SnapshotRef) == "" {
		return out, invalid("missing_snapshot_ref", "a read-only seat must be pinned to an explicit snapshotRef")
	}
	if req.SeatID == "lead" {
		return out, invalid("reserved_seat_id", "seatId %q is reserved for the task's write-authority Lead slot", req.SeatID)
	}
	if err := validateDispatchMetadata(req); err != nil {
		return out, err
	}
	err := e.run(ctx, func(t *tc) error {
		task, err := t.loadTask(req.TaskID)
		if err != nil {
			return err
		}
		w := who{surface: "core", channel: "seat_dispatch"}
		if callerHostID != "" {
			w = who{surface: SurfaceHost, channel: callerHostID}
			if err := t.requireLiveHost(callerHostID, task, w, "seat.dispatch"); err != nil {
				return err
			}
			if task.Home != "" && task.Home != callerHostID {
				return t.deny(task.ID, task.Project, w, "seat.dispatch", "fence_wrong_host", fmt.Sprintf("host %s is not the home host of task %s: only the home host places its seats", callerHostID, task.ID))
			}
		}
		if task.Status == "done" || task.Tier == "ARCHIVED" || task.Tier == "PURGED" {
			return t.conflict(task.ID, task.Project, w, "seat.dispatch", "task_not_live", fmt.Sprintf("task is %s/%s; no seat can be dispatched", task.Status, task.Tier))
		}
		if req.LeaseEpoch > 0 && req.LeaseEpoch != task.Epoch {
			return t.conflict(task.ID, task.Project, w, "seat.dispatch", "fence_stale_epoch", fmt.Sprintf("dispatch is for lease epoch %d; the task's lease epoch is %d", req.LeaseEpoch, task.Epoch))
		}
		var dup int
		if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND seat_id=? AND state='active'`, task.ID, req.SeatID).Scan(&dup); err != nil {
			return err
		}
		if dup > 0 {
			return t.conflict(task.ID, task.Project, w, "seat.dispatch", "seat_already_placed", fmt.Sprintf("seat %q already holds a slot", req.SeatID))
		}
		rows, err := t.tx.QueryContext(t.ctx, `SELECT `+hostCols+`, (SELECT COUNT(*) FROM seat_slots s WHERE s.host_id=hosts.host_id AND s.state='active') FROM hosts
			WHERE status='online' AND draining=0 ORDER BY host_id`)
		if err != nil {
			return err
		}
		type cand struct {
			h    hostRow
			used int
		}
		var cands []cand
		for rows.Next() {
			var c cand
			var dr int
			var hs, cs string
			if err := rows.Scan(&c.h.ID, &c.h.Label, &c.h.Status, &dr, &c.h.LastHeartbeat, &hs, &cs, &c.h.QuotaLimit, &c.h.OpenTasksLimit, &c.h.PartitionedAt, &c.used); err != nil {
				rows.Close()
				return err
			}
			c.h.Draining = dr == 1
			if err := json.Unmarshal([]byte(cs), &c.h.Capabilities); err != nil {
				rows.Close()
				return err
			}
			cands = append(cands, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		declined := map[string]bool{}
		for _, h := range req.DeclinedHostIDs {
			declined[h] = true
		}
		// Preference classes, tried in order: an ordinary host, the host the
		// dispatcher asked to avoid, then a host that already gave this seat back
		// without a result in this cycle. All are soft: a declined host is still
		// chosen when it is the only one that can take the seat.
		class := func(id string) int {
			switch {
			case declined[id]:
				return 2
			case id == req.AvoidHostID:
				return 1
			}
			return 0
		}
		sort.SliceStable(cands, func(i, j int) bool {
			if ci, cj := class(cands[i].h.ID), class(cands[j].h.ID); ci != cj {
				return ci < cj
			}
			return cands[i].used < cands[j].used
		})
		capable, full := 0, 0
		var chosen *hostRow
		for i := range cands {
			c := cands[i]
			caps, ok := c.h.Capabilities[req.DriverID]
			if !ok {
				continue
			}
			if harness.EnforceCeiling(req.DriverID, harness.Authority{ReadOnly: true}, capSet(caps)) != nil {
				continue
			}
			capable++
			if c.used >= c.h.QuotaLimit {
				full++
				continue
			}
			chosen = &cands[i].h
			break
		}
		if chosen == nil {
			if capable == 0 {
				return &Error{Kind: KindConflict, Code: contract.CodeNoCapableHost, Message: fmt.Sprintf("no online, non-draining host can enforce a read-only seat for driver %q", req.DriverID)}
			}
			return &Error{Kind: KindConflict, Code: WaitHostQuotaExhausted, Message: fmt.Sprintf("all %d capable hosts are at quota", full)}
		}
		id := newID("slot_")
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, driver_id, read_only, lease_epoch, snapshot_ref, state, started_at) VALUES (?,?,?,?,?,?,?,?,?,?)`,
			id, task.ID, chosen.ID, req.SeatID, req.DriverID, 1, task.Epoch, req.SnapshotRef, "active", t.now); err != nil {
			return err
		}
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO seat_dispatches(slot_id, task_id, host_id, role, model, thinking, lease_epoch, review_index, review_total, base_commit, created_at, seat_timeout_ms) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, task.ID, chosen.ID, req.Role, req.Model, req.Thinking, task.Epoch, req.ReviewIndex, req.ReviewTotal, req.BaseCommit, t.now, req.SeatTimeoutMS); err != nil {
			return err
		}
		if _, err := t.event(task.ID, task.Project, "seat.dispatched", fmt.Sprintf("Read-only seat %s dispatched to host %s at snapshot %s", req.SeatID, chosen.ID, req.SnapshotRef), w, "ok",
			map[string]any{"hostId": chosen.ID, "seatId": req.SeatID, "driverId": req.DriverID, "snapshotRef": req.SnapshotRef, "role": req.Role, "leaseEpoch": task.Epoch}); err != nil {
			return err
		}
		out = contract.SeatSlot{SlotID: id, TaskID: task.ID, HostID: chosen.ID, SeatID: req.SeatID, DriverID: req.DriverID, ReadOnly: true, LeaseEpoch: task.Epoch,
			SnapshotRef: req.SnapshotRef, State: "active", StartedAt: t.now}
		return nil
	})
	return out, err
}

// ReleaseSeat frees the slot of a finished seat (an ephemeral read-only role
// that delivered its findings) and lets the queue use the capacity. Releasing
// a slot that is already released is a no-op. This is the local, unfenced
// entry; ReleaseHostSeat is the one a host credential reaches.
func (e *Engine) ReleaseSeat(ctx context.Context, slotID string) error {
	return e.releaseSeat(ctx, "", slotID)
}

func (e *Engine) releaseSeat(ctx context.Context, hostID, slotID string) error {
	if slotID == "" {
		return invalid("missing_fields", "slotId is required")
	}
	return e.releaseSlot(ctx, hostID, "", "", slotID)
}

// releaseSlot releases one read-only slot, named either by slotID or by the
// (taskID, seatID) it is active under (slotID ""). A seat that holds no active slot
// is a no-op in the second form: it is already free.
func (e *Engine) releaseSlot(ctx context.Context, hostID, taskID, seatID, slotID string) error {
	return e.run(ctx, func(t *tc) error {
		if slotID == "" {
			err := t.tx.QueryRowContext(t.ctx, `SELECT slot_id FROM seat_slots WHERE task_id=? AND seat_id=? AND state='active'`, taskID, seatID).Scan(&slotID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
		}
		var task, project, state, seat, slotHost, home string
		err := t.tx.QueryRowContext(t.ctx, `SELECT s.task_id, t.project_id, s.state, s.seat_id, s.host_id, t.home_host_id FROM seat_slots s JOIN tasks t ON t.task_id=s.task_id WHERE s.slot_id=?`, slotID).Scan(&task, &project, &state, &seat, &slotHost, &home)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound("unknown_slot", "slot %q does not exist", slotID)
		}
		if err != nil {
			return err
		}
		w := who{surface: "core", channel: "seat_dispatch"}
		if hostID != "" {
			// A host releases the slots it holds, and the home host of a task
			// releases the seats of its own task wherever they were placed. No host
			// releases another host's slot of a task that is not its own.
			w = who{surface: SurfaceHost, channel: hostID}
			if slotHost != hostID && home != hostID {
				return t.deny(task, project, w, "seat.release", "slot_not_owned", fmt.Sprintf("host %s neither holds slot %s nor is the home host of its task", hostID, slotID))
			}
		}
		if state != "active" {
			return nil
		}
		if seat == "lead" {
			return invalid("lead_slot_not_releasable", "the Lead slot follows the task's state (park, stop, archive); it is not released directly")
		}
		if bound, err := t.count(`SELECT COUNT(*) FROM seat_turns WHERE slot_id=?`, slotID); err != nil {
			return err
		} else if bound > 0 {
			return invalid("turn_bound_slot", "the slot belongs to a squad turn: it is released by completing, failing or reconciling the turn")
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE seat_slots SET state='released', released_at=? WHERE slot_id=?`, t.now, slotID); err != nil {
			return err
		}
		if _, err := t.event(task, project, "seat.released", "Seat slot "+slotID+" released", w, "ok", map[string]any{"slotId": slotID}); err != nil {
			return err
		}
		_, err = t.schedule()
		return err
	})
}

// ReleaseHostTaskSeat releases the active read-only seat (taskID, seatID) on
// behalf of hostID, under the same ownership rule as ReleaseHostSeat (the host
// holding the slot, or the task's home host): it is how a home host
// that lost track of the slot id (a restart, a dispatch refused with
// seat_already_placed) frees a seat whose remote host went away. A seat that
// holds no active slot is already free (a no-op); the Lead slot is never
// releasable this way.
func (e *Engine) ReleaseHostTaskSeat(ctx context.Context, hostID, taskID, seatID string) error {
	if hostID == "" || taskID == "" || seatID == "" {
		return invalid("missing_fields", "hostId, taskId and seatId are required")
	}
	if seatID == "lead" {
		return invalid("lead_slot_not_releasable", "the Lead slot follows the task's state (park, stop, archive); it is not released directly")
	}
	return e.releaseSlot(ctx, hostID, taskID, seatID, "")
}

// ReleaseHostSeat is ReleaseSeat on behalf of the host hostID, which may release
// only a slot it holds or a slot of a task it is the home host of (the host that
// dispatched it). A slot of another host's unrelated task is refused with a
// recorded denial (slot_not_owned). Releasing a released slot is a no-op.
func (e *Engine) ReleaseHostSeat(ctx context.Context, hostID, slotID string) error {
	if hostID == "" {
		return invalid("missing_fields", "hostId is required")
	}
	return e.releaseSeat(ctx, hostID, slotID)
}

// AcquireLeadSlot gives a task's Lead its compute back after it yielded it while
// its commit awaited independent review (a fix cycle is needed). Fenced like every
// lease-holder write; idempotent when the Lead already holds a slot. When the
// host is at quota it reports host_quota_exhausted and the caller retries.
func (e *Engine) AcquireLeadSlot(ctx context.Context, hostID string, leaseEpoch int, taskID string) error {
	return e.run(ctx, func(t *tc) error {
		task, err := e.fencedTask(t, hostID, taskID, leaseEpoch, "task.lead_slot", false)
		if err != nil {
			return err
		}
		if task.RunnerKind == contract.RunnerSLP {
			return t.conflict(task.ID, task.Project, who{surface: SurfaceHost, channel: hostID}, "task.lead_slot", contract.CodeRunnerKind, "a squad task's Lead holds compute per turn, never a task-wide Lead slot")
		}
		has, err := t.hasLeadSlot(task.ID)
		if err != nil || has {
			return err
		}
		h, err := t.loadHost(hostID)
		if err != nil {
			return err
		}
		used, err := t.hostUsed(hostID)
		if err != nil {
			return err
		}
		if used >= h.QuotaLimit {
			return &Error{Kind: KindConflict, Code: WaitHostQuotaExhausted, Message: fmt.Sprintf("host %s is at quota (%d/%d)", hostID, used, h.QuotaLimit)}
		}
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, driver_id, read_only, lease_epoch, state, started_at) VALUES (?,?,?,?,?,?,?,?,?)`,
			newID("slot_"), task.ID, hostID, "lead", "", 0, task.Epoch, "active", t.now); err != nil {
			return err
		}
		_, err = t.event(task.ID, task.Project, "task.lead_resumed", fmt.Sprintf("Lead slot re-acquired on host %s (lease epoch %d)", hostID, task.Epoch), who{surface: "core", channel: "scheduler"}, "ok",
			map[string]any{"hostId": hostID, "leaseEpoch": task.Epoch})
		return err
	})
}

// ReleaseHostReadOnlySlots releases every read-only seat slot a host still holds
// and reports how many. A runner calls it once when it starts: a read-only seat
// (scout, verifier, reviewer) is ephemeral and lives only inside the runner's
// own process, so a slot still active at startup was leaked by a daemon that was
// killed mid-seat and would otherwise hold host quota forever. Write (Lead)
// slots are untouched: they follow their task's lease.
func (e *Engine) ReleaseHostReadOnlySlots(ctx context.Context, hostID string) (int, error) {
	if hostID == "" {
		return 0, invalid("missing_fields", "hostId is required")
	}
	released := 0
	err := e.run(ctx, func(t *tc) error {
		released = 0
		rows, err := t.tx.QueryContext(t.ctx, `SELECT s.slot_id, s.task_id, t.project_id, s.seat_id FROM seat_slots s JOIN tasks t ON t.task_id=s.task_id
			WHERE s.host_id=? AND s.state='active' AND s.read_only=1
			AND NOT EXISTS (SELECT 1 FROM seat_turns u WHERE u.slot_id=s.slot_id) ORDER BY s.rowid`, hostID)
		if err != nil {
			return err
		}
		type orphan struct{ slot, task, project, seat string }
		var list []orphan
		for rows.Next() {
			var o orphan
			if err := rows.Scan(&o.slot, &o.task, &o.project, &o.seat); err != nil {
				rows.Close()
				return err
			}
			list = append(list, o)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, o := range list {
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE seat_slots SET state='released', released_at=? WHERE slot_id=?`, t.now, o.slot); err != nil {
				return err
			}
			if _, err := t.event(o.task, o.project, "seat.released", fmt.Sprintf("Read-only seat %s slot %s reclaimed: its runner process is gone", o.seat, o.slot), who{surface: "core", channel: "seat_dispatch"}, "ok",
				map[string]any{"slotId": o.slot, "seatId": o.seat, "reason": "orphaned_read_only_slot"}); err != nil {
				return err
			}
			released++
		}
		if released == 0 {
			return nil
		}
		_, err = t.schedule()
		return err
	})
	return released, err
}
