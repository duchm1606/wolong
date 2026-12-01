package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/duchoang/wolong/internal/contract"
)

// authorizeOperator authorizes a host-level (project-less) operator command:
// the caller must be a human principal holding policy_loosen authority in at
// least one project, the same derivation the ViewDoc uses for the "operator"
// role. A service principal is ALWAYS refused, whatever grants it holds. Every
// refusal is a recorded denial.
func (t *tc) authorizeOperator(c Caller, action string) (who, error) {
	w := who{principalID: c.PrincipalID, surface: SurfaceOperatorAPI, channel: SurfaceOperatorAPI}
	p, ok, err := t.loadPrincipal(c.PrincipalID)
	if err != nil {
		return w, err
	}
	if !ok {
		return w, t.deny("", "", w, action, "unknown_principal", "principal is not known to the ledger")
	}
	w.kind = p.Kind
	if p.Kind != contract.PrincipalHuman {
		return w, t.deny("", "", w, action, "human_principal_required", fmt.Sprintf("%s requires a human principal; caller is %s", action, p.Kind))
	}
	var n int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM principal_grants WHERE principal_id=? AND (','||tiers||',') LIKE '%,policy_loosen,%'`, p.ID).Scan(&n); err != nil {
		return w, err
	}
	if n == 0 {
		return w, t.deny("", "", w, action, "no_authority", "principal holds no policy_loosen authority in any project")
	}
	return w, nil
}

// UpdateHostQuota sets a host's hard concurrency quota and open-task limit.
// Raising a ceiling is a Loosen, so (like every host-level command) it needs a
// human operator; a service principal is refused and audited. Lowering the
// quota below current usage evicts nothing: running seats finish, new
// placements wait.
func (e *Engine) UpdateHostQuota(ctx context.Context, c Caller, hostID string, quotaLimit, openTasksLimit int) error {
	if hostID == "" {
		return invalid("missing_fields", "hostId is required")
	}
	return e.run(ctx, func(t *tc) error {
		w, err := t.authorizeOperator(c, "host.update_quota")
		if err != nil {
			return err
		}
		if quotaLimit < 0 || openTasksLimit < 0 {
			return invalid("bad_quota", "quotaLimit and openTasksLimit must not be negative")
		}
		h, err := t.loadHost(hostID)
		if err != nil {
			return err
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE hosts SET quota_limit=?, open_tasks_limit=? WHERE host_id=?`, quotaLimit, openTasksLimit, hostID); err != nil {
			return err
		}
		if _, err := t.event("", "", "host.quota_updated", fmt.Sprintf("Host %s quota %d -> %d, open tasks %d -> %d", hostID, h.QuotaLimit, quotaLimit, h.OpenTasksLimit, openTasksLimit), w, "ok",
			map[string]any{"hostId": hostID, "quotaLimit": quotaLimit, "openTasksLimit": openTasksLimit, "previousQuotaLimit": h.QuotaLimit}); err != nil {
			return err
		}
		// A stale queued policy document must not re-raise a quota set here at the next boundary.
		if err := t.supersedePending(contract.ResourcePolicy, contract.DefaultConfigKey, "", w, "host.update_quota"); err != nil {
			return err
		}
		_, err = t.schedule()
		return err
	})
}

// ---- Heartbeat ------------------------------------------------------------

// HostHeartbeat records a host's liveness. It updates only the heartbeat time,
// harnesses and capabilities (a nil list is left unchanged): quotas are never
// taken from a host. A partitioned host that reconnects has its tasks
// unfrozen, but only those whose held lease epoch matches the ledger; every
// held lease the ledger has already moved past is reported back as fenced. A
// host declared dead is refused: it learns every lease it reports is void.
func (e *Engine) HostHeartbeat(ctx context.Context, hostID string, hb contract.HostHeartbeat) (contract.HostHeartbeatAck, error) {
	ack := contract.HostHeartbeatAck{HostID: hostID, Resumed: []contract.HeldLease{}, Fenced: []contract.FencedLease{}, StopRequested: []contract.HeldLease{}}
	if hostID == "" {
		return ack, invalid("missing_fields", "hostId is required")
	}
	runnerKinds, kerr := contract.NormalizeRunnerKinds(hb.RunnerKinds)
	if kerr != nil {
		return ack, invalid("bad_runner_kinds", "%v", kerr)
	}
	err := e.run(ctx, func(t *tc) error {
		ack.Resumed, ack.Fenced, ack.StopRequested = []contract.HeldLease{}, []contract.FencedLease{}, []contract.HeldLease{}
		ack.ServerTime = t.now
		h, err := t.loadHost(hostID)
		if err != nil {
			return err
		}
		held := map[string]int{}
		for _, l := range hb.HeldLeases {
			held[l.TaskID] = l.LeaseEpoch
		}
		ack.Status = h.effectiveStatus()
		if h.Status == "dead" {
			ack.Accepted = false
			for _, l := range hb.HeldLeases {
				cur := 0
				if k, err := t.loadTask(l.TaskID); err == nil {
					cur = k.Epoch
				}
				ack.Fenced = append(ack.Fenced, contract.FencedLease{TaskID: l.TaskID, HeldEpoch: l.LeaseEpoch, CurrentEpoch: cur, Reason: "host_declared_dead"})
			}
			return nil
		}
		ack.Accepted = true
		if hb.Harnesses != nil {
			h.Harnesses = hb.Harnesses
		}
		if hb.Capabilities != nil {
			h.Capabilities = hb.Capabilities
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE hosts SET last_heartbeat_at=?, harnesses=?, capabilities=?, runner_kinds=? WHERE host_id=?`, t.now, mustJSON(nonNilStrings(h.Harnesses)), mustJSON(nonNilCaps(h.Capabilities)), mustJSON(runnerKinds), hostID); err != nil {
			return err
		}
		reconnected := h.Status == "partitioned"
		if reconnected {
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE hosts SET status='online', partitioned_at=NULL WHERE host_id=?`, hostID); err != nil {
				return err
			}
			ack.Status = EffectiveHostStatus("online", h.Draining)
			if _, err := t.event("", "", "host.reconnected", fmt.Sprintf("Host %s reconnected after partition", hostID), who{surface: SurfaceHost, channel: hostID}, "ok", map[string]any{"hostId": hostID}); err != nil {
				return err
			}
		}
		// Frozen leases are reconciled on EVERY accepted heartbeat, not only the one
		// that ends the partition: a bare reconnect that omitted a lease must not
		// strand its task frozen for good. A lease the host reports at the ledger's
		// epoch unfreezes; one it omits is reported back as fenced.
		var omitted []taskRow
		if ack.Resumed, omitted, err = t.unfreezeHostTasks(hostID, held); err != nil {
			return err
		}
		for _, k := range omitted {
			ack.Fenced = append(ack.Fenced, contract.FencedLease{TaskID: k.ID, HeldEpoch: 0, CurrentEpoch: k.Epoch, Reason: "frozen_lease_not_reported"})
			if !reconnected {
				continue // the ledger record is written once, on the reconnect, not on every beat
			}
			if _, err := t.event(k.ID, k.Project, "host.fenced_lease_reported", fmt.Sprintf("Host %s reconnected without reporting frozen task %s (lease epoch %d); it stays frozen until the lease is reported", hostID, k.ID, k.Epoch),
				who{surface: SurfaceHost, channel: hostID}, "denied", map[string]any{"hostId": hostID, "heldEpoch": 0, "currentEpoch": k.Epoch, "reason": "frozen_lease_not_reported"}); err != nil {
				return err
			}
		}
		// Anything the host believes it holds that the ledger disagrees with is fenced.
		for _, l := range hb.HeldLeases {
			k, err := t.loadTask(l.TaskID)
			reason := ""
			cur := 0
			switch {
			case err != nil:
				reason = "unknown_task"
			case k.Home != hostID:
				reason, cur = "not_home_host", k.Epoch
			case k.Epoch != l.LeaseEpoch:
				reason, cur = "stale_epoch", k.Epoch
			case k.Stop.LeaseEnded():
				reason, cur = string(k.Stop), k.Epoch
			}
			if reason == "" {
				continue
			}
			ack.Fenced = append(ack.Fenced, contract.FencedLease{TaskID: l.TaskID, HeldEpoch: l.LeaseEpoch, CurrentEpoch: cur, Reason: reason})
			if _, err := t.event(l.TaskID, "", "host.fenced_lease_reported", fmt.Sprintf("Host %s holds task %s at epoch %d: %s", hostID, l.TaskID, l.LeaseEpoch, reason),
				who{surface: SurfaceHost, channel: hostID}, "denied", map[string]any{"hostId": hostID, "heldEpoch": l.LeaseEpoch, "currentEpoch": cur, "reason": reason}); err != nil {
				return err
			}
		}
		// The host is online and has capacity to offer: queued work is placed now
		// (a task that arrived while it was partitioned waits for exactly this
		// beat), not only when some unrelated transition next frees a slot.
		if !h.Draining {
			if _, err := t.schedule(); err != nil {
				return err
			}
		}
		rows, err := t.tx.QueryContext(t.ctx, `SELECT task_id, lease_epoch FROM tasks WHERE home_host_id=? AND stop_state='stop_requested' AND stop_epoch=lease_epoch ORDER BY task_id`, hostID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l contract.HeldLease
			if err := rows.Scan(&l.TaskID, &l.LeaseEpoch); err != nil {
				return err
			}
			ack.StopRequested = append(ack.StopRequested, l)
		}
		return rows.Err()
	})
	return ack, err
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilCaps(m map[string][]string) map[string][]string {
	if m == nil {
		return map[string][]string{}
	}
	return m
}

// unfreezeHostTasks restores the frozen tasks of a host whose lease epoch the
// host reports exactly, and returns the frozen tasks it did not report at all.
func (t *tc) unfreezeHostTasks(hostID string, held map[string]int) ([]contract.HeldLease, []taskRow, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT `+taskCols+` FROM tasks WHERE home_host_id=? AND status='frozen_partition' ORDER BY task_id`, hostID)
	if err != nil {
		return nil, nil, err
	}
	var frozen []taskRow
	for rows.Next() {
		k, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, nil, err
		}
		frozen = append(frozen, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	out := []contract.HeldLease{}
	var omitted []taskRow
	for _, k := range frozen {
		ep, ok := held[k.ID]
		if !ok {
			omitted = append(omitted, k)
			continue
		}
		if ep != k.Epoch {
			continue // reported at a stale epoch: HostHeartbeat fences it
		}
		if err := t.unfreeze(k); err != nil {
			return nil, nil, err
		}
		out = append(out, contract.HeldLease{TaskID: k.ID, LeaseEpoch: k.Epoch})
	}
	return out, omitted, nil
}

// unfreeze puts a frozen task back where it was. A task that was running but
// lost its slot meanwhile (its decision opened and closed while frozen) goes
// back through the queue instead.
func (t *tc) unfreeze(k taskRow) error {
	restore := k.FrozenFrom
	if restore == "" {
		restore = "parked_waiting"
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET status=?, frozen_from_status=NULL, wait_deadline_at=NULL, updated_at=? WHERE task_id=?`, restore, t.now, k.ID); err != nil {
		return err
	}
	if _, err := t.event(k.ID, k.Project, "task.unfrozen", fmt.Sprintf("Host %s reconnected with matching epoch %d; restored to %s", k.Home, k.Epoch, restore), who{surface: SurfaceHost, channel: k.Home}, "ok",
		map[string]any{"hostId": k.Home, "leaseEpoch": k.Epoch, "restoredStatus": restore}); err != nil {
		return err
	}
	if restore == "active" {
		has, err := t.hasLeadSlot(k.ID)
		if err != nil {
			return err
		}
		idle, err := t.leadIdle(k.ID) // a Lead awaiting independent review holds no slot on purpose
		if err != nil {
			return err
		}
		if !has && !idle {
			if _, err := t.settle(k.ID); err != nil {
				return err
			}
		}
	}
	return t.enqueueStatusCard(k.ID)
}

// ---- Partition sweep ------------------------------------------------------

// HostSweepResult reports one SweepHosts pass.
type HostSweepResult struct {
	// Partitioned hosts newly marked partitioned.
	Partitioned int
	// Frozen tasks newly frozen.
	Frozen int
	// TTLExpired frozen tasks whose wait deadline newly passed (alerted).
	TTLExpired int
}

// SweepHosts is the fail-closed partition detector, idempotent. A host whose
// last heartbeat is older than HeartbeatTimeout becomes partitioned: every
// write-authority task homed on it freezes into frozen_partition (the prior
// status is kept) with a visible wait deadline of now+PartitionTTL, and a
// host_partition alert is raised. When a deadline passes Core raises
// partition_ttl_expired and does NOTHING else: it never transfers authority.
// Only a heartbeat from the owning host, a host-confirmed stop, or a human
// declare_dead moves the task on.
func (e *Engine) SweepHosts(ctx context.Context) (HostSweepResult, error) {
	var res HostSweepResult
	err := e.run(ctx, func(t *tc) error {
		res = HostSweepResult{}
		rows, err := t.tx.QueryContext(t.ctx, `SELECT host_id FROM hosts WHERE status='online' AND last_heartbeat_at < ? ORDER BY host_id`, t.now-t.e.heartbeatTimeout.Milliseconds())
		if err != nil {
			return err
		}
		var stale []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			stale = append(stale, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		sys := who{surface: "core", channel: "host_sweep"}
		for _, id := range stale {
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE hosts SET status='partitioned', partitioned_at=? WHERE host_id=?`, t.now, id); err != nil {
				return err
			}
			res.Partitioned++
			if _, err := t.event("", "", "host.partitioned", fmt.Sprintf("Host %s missed heartbeats for more than %s; partitioned", id, t.e.heartbeatTimeout), sys, "info", map[string]any{"hostId": id}); err != nil {
				return err
			}
			if err := t.alert("", "critical", "host_partition", fmt.Sprintf("%s@%d", id, t.now), fmt.Sprintf("Host %s is unreachable; its write-authority tasks are frozen.", id)); err != nil {
				return err
			}
			n, err := t.freezeHostTasks(id)
			if err != nil {
				return err
			}
			res.Frozen += n
		}
		return t.expirePartitionTTLs(&res)
	})
	return res, err
}

func (t *tc) freezeHostTasks(hostID string) (int, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT `+taskCols+` FROM tasks
		WHERE home_host_id=? AND write_authority=1 AND status NOT IN ('done','frozen_partition') AND lifecycle_tier IN ('ACTIVE','PARKED')
		AND (stop_state IS NULL OR stop_state='stop_requested') ORDER BY task_id`, hostID)
	if err != nil {
		return 0, err
	}
	var tasks []taskRow
	for rows.Next() {
		k, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		tasks = append(tasks, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	deadline := t.now + t.e.partitionTTL.Milliseconds()
	for _, k := range tasks {
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET status='frozen_partition', frozen_from_status=?, wait_deadline_at=?, updated_at=? WHERE task_id=?`, k.Status, deadline, t.now, k.ID); err != nil {
			return 0, err
		}
		if err := t.revokeLeadCapabilities(k.ID, "host_partitioned"); err != nil {
			return 0, err
		}
		if _, err := t.event(k.ID, k.Project, "task.frozen_partition", fmt.Sprintf("Host %s unreachable: writes and acceptance frozen (was %s); wait deadline in %s", hostID, k.Status, t.e.partitionTTL),
			who{surface: "core", channel: "host_sweep"}, "info", map[string]any{"hostId": hostID, "from": k.Status, "waitDeadlineAt": deadline}); err != nil {
			return 0, err
		}
		if err := t.enqueueStatusCard(k.ID); err != nil {
			return 0, err
		}
	}
	return len(tasks), nil
}

func (t *tc) expirePartitionTTLs(res *HostSweepResult) error {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT task_id, project_id, home_host_id, wait_deadline_at FROM tasks k
		WHERE status='frozen_partition' AND wait_deadline_at IS NOT NULL AND wait_deadline_at < ?
		AND NOT EXISTS (SELECT 1 FROM alerts a WHERE a.kind='partition_ttl_expired' AND a.subject_id=k.task_id||'@'||k.wait_deadline_at) ORDER BY task_id`, t.now)
	if err != nil {
		return err
	}
	type exp struct {
		task, project, host string
		deadline            int64
	}
	var list []exp
	for rows.Next() {
		var x exp
		if err := rows.Scan(&x.task, &x.project, &x.host, &x.deadline); err != nil {
			rows.Close()
			return err
		}
		list = append(list, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, x := range list {
		if err := t.alert(x.project, "critical", "partition_ttl_expired", fmt.Sprintf("%s@%d", x.task, x.deadline),
			fmt.Sprintf("Task %s has waited past its partition deadline for host %s. Authority was NOT transferred: a human may declare the host dead.", x.task, x.host)); err != nil {
			return err
		}
		if _, err := t.event(x.task, x.project, "task.partition_ttl_expired", fmt.Sprintf("Partition wait on host %s expired; authority NOT transferred", x.host), who{surface: "core", channel: "host_sweep"}, "info",
			map[string]any{"hostId": x.host, "waitDeadlineAt": x.deadline}); err != nil {
			return err
		}
		res.TTLExpired++
	}
	return nil
}

// ---- Stop confirmation ----------------------------------------------------

// ConfirmHostStopped records a host's statement that it stopped a task's work.
// It is accepted ONLY from the task's home host at exactly the lease epoch of
// a pending stop; a wrong host or a stale epoch is rejected and audited.
// Repeating an accepted confirmation is a no-op. Accepting it ends the lease,
// releases the task's slots, and is what permits Lead reassignment.
func (e *Engine) ConfirmHostStopped(ctx context.Context, hostID string, sc contract.StopConfirmation) error {
	if hostID == "" || sc.TaskID == "" || sc.LeaseEpoch <= 0 {
		return invalid("missing_fields", "hostId, taskId and a positive leaseEpoch are required")
	}
	return e.run(ctx, func(t *tc) error {
		task, err := t.loadTask(sc.TaskID)
		if err != nil {
			return err
		}
		w := who{surface: SurfaceHost, channel: hostID}
		switch {
		case task.Home != hostID:
			return t.deny(task.ID, task.Project, w, "task.confirm_stopped", "fence_wrong_host", fmt.Sprintf("host %s is not the home host of task %s", hostID, task.ID))
		case task.Epoch != sc.LeaseEpoch:
			return t.conflict(task.ID, task.Project, w, "task.confirm_stopped", "fence_stale_epoch", fmt.Sprintf("confirmation is for epoch %d; the task's lease epoch is %d", sc.LeaseEpoch, task.Epoch))
		case task.Stop == contract.StopHostConfirmed:
			return nil
		case task.Stop != contract.StopRequested:
			return t.conflict(task.ID, task.Project, w, "task.confirm_stopped", "no_stop_requested", "no stop is pending for this lease epoch")
		}
		return t.applyConfirmedStop(task, w)
	})
}

func (t *tc) applyConfirmedStop(task taskRow, w who) error {
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET stop_state='host_confirmed_stopped', frozen_from_status=NULL, wait_deadline_at=NULL, updated_at=? WHERE task_id=?`, t.now, task.ID); err != nil {
		return err
	}
	if err := t.endLease(task, "host_confirmed_stopped"); err != nil {
		return err
	}
	if err := t.parkAfterLeaseEnd(task, WaitStopped); err != nil {
		return err
	}
	if _, err := t.event(task.ID, task.Project, "task.host_confirmed_stopped", fmt.Sprintf("Host %s confirmed it stopped task %s at lease epoch %d", task.Home, task.ID, task.Epoch), w, "ok",
		map[string]any{"hostId": task.Home, "leaseEpoch": task.Epoch}); err != nil {
		return err
	}
	if err := t.enqueueStatusCard(task.ID); err != nil {
		return err
	}
	_, err := t.schedule()
	return err
}

// endLease marks a task's active lease row ended and releases its slots.
func (t *tc) endLease(task taskRow, reason string) error {
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE task_leases SET state='ended', ended_at=?, ended_reason=? WHERE task_id=? AND lease_epoch=? AND state='active'`, t.now, reason, task.ID, task.Epoch); err != nil {
		return err
	}
	_, err := t.releaseSlots(task.ID)
	return err
}

// parkAfterLeaseEnd leaves a task whose lease ended where a human must act: a
// task parked on a decision keeps that status (the decision is still open),
// anything else is held in parked_waiting.
func (t *tc) parkAfterLeaseEnd(task taskRow, reason string) error {
	status := task.Status
	if status == "frozen_partition" {
		status = task.FrozenFrom // the freeze ends with the lease; the status it hid is what counts
	}
	if status == "parked_needs_decision" || status == "parked_blocked" {
		_, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET status=?, lifecycle_tier='PARKED', queued_at=NULL, waiting_reason=?, updated_at=? WHERE task_id=?`, status, reason, t.now, task.ID)
		return err
	}
	return t.hold(task.ID, reason)
}

// ---- Host commands --------------------------------------------------------

// HostCommand applies a human operator command to a host: drain (stop new
// placement while existing work continues), undrain, or declare_dead.
// Strictly human: a service principal is refused and audited even when it
// holds every grant.
//
// declare_dead is the break-glass lease revocation for an unreachable host. It
// needs a non-empty reason and refuses a host that is reachable (heartbeat
// within HeartbeatTimeout). It marks the host dead and every write-authority
// task homed there stop_state=lease_revoked_unconfirmed: authority is revoked
// in the ledger, the slots are released and reassignment at epoch+1 becomes
// possible, but Core never claims the remote process exited ("killed" is not a
// state).
func (e *Engine) HostCommand(ctx context.Context, c Caller, hostID string, cmd contract.HostCommand, reason string) error {
	if hostID == "" || !cmd.Valid() {
		return invalid("bad_host_command", "hostId and a command of drain|undrain|declare_dead are required")
	}
	reason = strings.TrimSpace(reason)
	return e.run(ctx, func(t *tc) error {
		action := "host." + string(cmd)
		w, err := t.authorizeOperator(c, action)
		if err != nil {
			return err
		}
		h, err := t.loadHost(hostID)
		if err != nil {
			return err
		}
		if h.Status == "dead" {
			return t.conflict("", "", w, action, "host_dead", fmt.Sprintf("host %s was declared dead", hostID))
		}
		switch cmd {
		case contract.HostCmdDrain, contract.HostCmdUndrain:
			want := cmd == contract.HostCmdDrain
			if h.Draining == want {
				return nil
			}
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE hosts SET draining=? WHERE host_id=?`, b2i(want), hostID); err != nil {
				return err
			}
			if _, err := t.event("", "", "host."+string(cmd), fmt.Sprintf("Host %s %s", hostID, map[bool]string{true: "draining: no new placement", false: "undrained"}[want]), w, "ok", map[string]any{"hostId": hostID}); err != nil {
				return err
			}
			if !want {
				_, err = t.schedule()
			}
			return err
		}
		if reason == "" {
			return invalid("missing_reason", "declare_dead requires a non-empty reason")
		}
		if t.now-h.LastHeartbeat <= t.e.heartbeatTimeout.Milliseconds() {
			return t.conflict("", "", w, action, "host_reachable", fmt.Sprintf("host %s sent a heartbeat %s ago (timeout %s); it is not unreachable", hostID, msSince(t.now, h.LastHeartbeat), t.e.heartbeatTimeout))
		}
		return t.declareDead(h, w, reason)
	})
}

func msSince(now, then int64) string {
	return fmt.Sprintf("%dms", now-then)
}

func (t *tc) declareDead(h hostRow, w who, reason string) error {
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE hosts SET status='dead', declared_dead_at=?, declared_dead_by=?, declared_dead_reason=? WHERE host_id=?`, t.now, w.principalID, reason, h.ID); err != nil {
		return err
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT `+taskCols+` FROM tasks
		WHERE home_host_id=? AND write_authority=1 AND status<>'done' AND lifecycle_tier IN ('ACTIVE','PARKED')
		AND (stop_state IS NULL OR stop_state='stop_requested') ORDER BY task_id`, h.ID)
	if err != nil {
		return err
	}
	var tasks []taskRow
	for rows.Next() {
		k, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return err
		}
		tasks = append(tasks, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range tasks {
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET stop_state='lease_revoked_unconfirmed', stop_epoch=lease_epoch, frozen_from_status=NULL, wait_deadline_at=NULL, updated_at=? WHERE task_id=?`, t.now, k.ID); err != nil {
			return err
		}
		if err := t.endLease(k, "lease_revoked_unconfirmed"); err != nil {
			return err
		}
		if err := t.parkAfterLeaseEnd(k, WaitLeaseRevoked); err != nil {
			return err
		}
		if _, err := t.event(k.ID, k.Project, "task.lease_revoked", fmt.Sprintf("Lease epoch %d revoked: host %s declared dead by %s. The process is NOT confirmed stopped.", k.Epoch, h.ID, w.principalID), w, "ok",
			map[string]any{"hostId": h.ID, "leaseEpoch": k.Epoch, "stopState": contract.StopLeaseRevoked}); err != nil {
			return err
		}
		if err := t.enqueueStatusCard(k.ID); err != nil {
			return err
		}
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE seat_slots SET state='released', released_at=? WHERE host_id=? AND state='active'`, t.now, h.ID); err != nil {
		return err
	}
	if _, err := t.event("", "", "host.declared_dead", fmt.Sprintf("Host %s declared dead by %s: %s (%d task leases revoked)", h.ID, w.principalID, reason, len(tasks)), w, "ok",
		map[string]any{"hostId": h.ID, "reason": reason, "revokedTasks": len(tasks)}); err != nil {
		return err
	}
	_, err = t.schedule()
	return err
}
