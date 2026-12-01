package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/redact"
)

// Milestone 8: the host-scoped half of Core. A remote host reaches Core only
// through these methods (via the host surface of the API), and every one of
// them is bound to the host that is calling: it may read and write what that
// host owns or runs, never what another host does. The host ID is the
// authenticated binding of the credential, never a field of the request body.

// hostIDPattern is what a host ID may look like. It becomes a URL path segment
// and a token binding, so it is kept to plain, unambiguous characters.
var hostIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// requireLiveHost refuses a caller host that is not registered or was declared
// dead, with a recorded denial attributed to task. A partitioned host passes:
// whether it may still WRITE is the fence's decision, not the caller check's.
func (t *tc) requireLiveHost(hostID string, task taskRow, w who, action string) error {
	h, err := t.loadHost(hostID)
	if err != nil {
		var ee *Error
		if errors.As(err, &ee) && ee.Kind == KindNotFound {
			return t.deny(task.ID, task.Project, w, action, "unknown_host", fmt.Sprintf("host %q is not registered", hostID))
		}
		return err
	}
	if h.Status == string(contract.HostDead) {
		return t.deny(task.ID, task.Project, w, action, "host_dead", fmt.Sprintf("host %s was declared dead", hostID))
	}
	return nil
}

// readLiveHost is requireLiveHost for a read: the refusal is not recorded.
func (t *tc) readLiveHost(hostID string) (hostRow, error) {
	if hostID == "" {
		return hostRow{}, invalid("missing_fields", "hostId is required")
	}
	h, err := t.loadHost(hostID)
	if err != nil {
		return h, err
	}
	if h.Status == string(contract.HostDead) {
		return h, &Error{Kind: KindDenied, Code: "host_dead", Message: fmt.Sprintf("host %s was declared dead", hostID)}
	}
	return h, nil
}

// ---- registration ---------------------------------------------------------

// RegisterRemoteHost registers a host that runs on another machine. Strictly a
// human operator command (a service principal is refused and audited), because
// it creates compute capacity and its ceiling: a host credential can never
// register itself or raise its own quota.
//
// The host is created with the quotas given and NO capabilities: they are what
// the host advertises in its first authenticated heartbeat, never a copy of the
// daemon's own harness registry. Until that heartbeat the host has never been
// heard from, so it is created partitioned: it is offered no Lead placement
// and no read-only seat, and the heartbeat makes it online. Registering a host
// that already exists is refused (host_exists): quotas change only through
// UpdateHostQuota.
func (e *Engine) RegisterRemoteHost(ctx context.Context, c Caller, req contract.RegisterHostRequest) error {
	switch {
	case !hostIDPattern.MatchString(req.HostID):
		return invalid("bad_host_id", "hostId must be 1-64 characters of letters, digits, '.', '_' or '-', starting with a letter or digit")
	case req.QuotaLimit < 0 || req.OpenTasksLimit < 0:
		return invalid("bad_quota", "quotaLimit and openTasksLimit must not be negative")
	case req.QuotaLimit > MaxHostQuota || req.OpenTasksLimit > MaxHostQuota:
		return invalid("bad_quota", "quotaLimit and openTasksLimit must not exceed %d", MaxHostQuota)
	}
	if err := checkText("label", req.Label); err != nil {
		return err
	}
	return e.run(ctx, func(t *tc) error {
		const action = "host.register"
		w, err := t.authorizeOperator(c, action)
		if err != nil {
			return err
		}
		var n int
		if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM hosts WHERE host_id=?`, req.HostID).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return t.conflict("", "", w, action, "host_exists", fmt.Sprintf("host %s is already registered", req.HostID))
		}
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO hosts(host_id, label, status, last_heartbeat_at, harnesses, capabilities, quota_limit, open_tasks_limit, partitioned_at) VALUES (?,?,?,?,?,?,?,?,?)`,
			req.HostID, req.Label, "partitioned", t.now, "[]", "{}", req.QuotaLimit, req.OpenTasksLimit, t.now); err != nil {
			return err
		}
		_, err = t.event("", "", "host.registered", fmt.Sprintf("Remote host %s registered by %s (quota %d, open tasks %d); awaiting its first heartbeat", req.HostID, c.PrincipalID, req.QuotaLimit, req.OpenTasksLimit), w, "ok",
			map[string]any{"hostId": req.HostID, "remote": true, "quotaLimit": req.QuotaLimit, "openTasksLimit": req.OpenTasksLimit})
		return err
	})
}

// ---- seat admission -------------------------------------------------------

// AdmitHostSeat applies the Harness Enforcement Ceiling and the write gate to a
// seat that host hostID is about to run. The ceiling is checked against the
// capabilities the HOST advertised (hosts.capabilities), never the daemon's own
// harness registry: a remote host can enforce exactly what it says it can. A
// driver the host never advertised is unknown_driver; one advertised without
// the capability the authority needs is a recorded harness_ceiling denial. A
// write seat is admitted only on the task's home host. A refusal is recorded.
func (e *Engine) AdmitHostSeat(ctx context.Context, hostID, taskID, driverID string, a harness.Authority) error {
	if hostID == "" || taskID == "" || driverID == "" {
		return invalid("missing_fields", "hostId, taskId and driverId are required")
	}
	return e.run(ctx, func(t *tc) error {
		// A seat admission is a natural boundary: queued lateral and loosen config changes take effect now.
		if err := t.promoteConfig(); err != nil {
			return err
		}
		task, err := t.loadTask(taskID)
		if err != nil {
			return err
		}
		if task.Status == "done" {
			return notFound("unknown_task", "no live task %q", taskID)
		}
		const action = "seat.admit"
		w := who{surface: SurfaceHost, channel: hostID}
		if err := t.requireLiveHost(hostID, task, w, action); err != nil {
			return err
		}
		switch {
		case !a.ReadOnly && !task.WriteAuth:
			return t.deny(task.ID, task.Project, w, action, "no_write_authority", "task holds no write lease; only a read-only seat may be admitted")
		case !a.ReadOnly && task.Home != hostID:
			return t.deny(task.ID, task.Project, w, action, "fence_wrong_host", fmt.Sprintf("host %s is not the home host of task %s: only the home host runs its write seat", hostID, task.ID))
		}
		h, err := t.loadHost(hostID)
		if err != nil {
			return err
		}
		caps, ok := h.Capabilities[driverID]
		if !ok {
			return invalid("unknown_driver", "host %s does not advertise driver %q", hostID, driverID)
		}
		if err := harness.EnforceCeiling(driverID, a, capSet(caps)); err != nil {
			var ce *harness.CeilingError
			if errors.As(err, &ce) {
				return t.deny(task.ID, task.Project, w, action, "harness_ceiling", fmt.Sprintf("host %s: %s", hostID, ce.Error()))
			}
			return err
		}
		_, err = t.event(task.ID, task.Project, "seat.admitted", fmt.Sprintf("Seat admitted on host %s, driver %s (readOnly=%v)", hostID, driverID, a.ReadOnly), w, "ok",
			map[string]any{"hostId": hostID, "driver": driverID})
		return err
	})
}

// ---- placed seats ---------------------------------------------------------

// ListPlacedSeats returns the active read-only seats Core placed on host hostID,
// oldest first, each with what the host needs to run it: the task (project,
// title, body, change under review) and the dispatch metadata (role, model,
// thinking, review position, base commit) next to the slot's seat, driver, lease
// epoch and pinned snapshotRef. A seat dispatched without metadata lists with
// those fields empty. The host must be registered and not dead; the refusal of
// a read is not recorded.
func (e *Engine) ListPlacedSeats(ctx context.Context, hostID string) ([]contract.PlacedSeat, error) {
	out := []contract.PlacedSeat{}
	err := e.readTx(ctx, func(t *tc) error {
		if _, err := t.readLiveHost(hostID); err != nil {
			return err
		}
		rows, err := t.tx.QueryContext(t.ctx, `SELECT s.slot_id, s.task_id, t.project_id, t.home_host_id, t.title, t.ref_kind, t.ref_id,
				s.seat_id, COALESCE(d.role,''), s.driver_id, COALESCE(d.model,''), COALESCE(d.thinking,''), s.lease_epoch, s.snapshot_ref,
				COALESCE(d.review_index,0), COALESCE(d.review_total,0), COALESCE(d.base_commit,''), COALESCE(d.seat_timeout_ms,0), s.started_at
			FROM seat_slots s JOIN tasks t ON t.task_id=s.task_id LEFT JOIN seat_dispatches d ON d.slot_id=s.slot_id
			WHERE s.host_id=? AND s.state='active' AND s.read_only=1
			AND NOT EXISTS (SELECT 1 FROM seat_turns u WHERE u.slot_id=s.slot_id)
			ORDER BY s.started_at, s.rowid`, hostID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var p contract.PlacedSeat
			if err := rows.Scan(&p.SlotID, &p.TaskID, &p.ProjectID, &p.HomeHostID, &p.TaskTitle, &p.RefKind, &p.RefID, &p.SeatID, &p.Role, &p.DriverID, &p.Model, &p.Thinking,
				&p.LeaseEpoch, &p.SnapshotRef, &p.ReviewIndex, &p.ReviewTotal, &p.BaseCommit, &p.SeatTimeoutMS, &p.StartedAt); err != nil {
				rows.Close()
				return err
			}
			out = append(out, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for i := range out {
			p := &out[i]
			if p.TaskBody, err = t.signalBody(p.TaskID); err != nil {
				return err
			}
			// The funnel facts come from the ledger, never from the dispatch: a
			// dispatching host cannot hand a reviewer a ruling nobody made.
			if p.Rulings, err = t.hostRulings(p.TaskID); err != nil {
				return err
			}
			if p.Assumptions, err = t.openAssumptions(p.TaskID); err != nil {
				return err
			}
			p.ChangedFiles = []string{}
			var changed string
			err := t.tx.QueryRowContext(t.ctx, `SELECT branch, changed_paths_json FROM task_facts WHERE task_id=? AND lease_epoch=? AND commit_sha=? AND verify_exit_code=0
				ORDER BY created_at DESC, rowid DESC LIMIT 1`, p.TaskID, p.LeaseEpoch, p.SnapshotRef).Scan(&p.Branch, &changed)
			switch {
			case errors.Is(err, sql.ErrNoRows): // a scout, or a snapshot no fact names: nothing is claimed
			case err != nil:
				return err
			default:
				if err := json.Unmarshal([]byte(changed), &p.ChangedFiles); err != nil {
					return fmt.Errorf("core: stored changed paths of task %s are unreadable: %w", p.TaskID, err)
				}
				if p.ChangedFiles == nil {
					p.ChangedFiles = []string{}
				}
			}
		}
		return nil
	})
	return out, err
}

// ---- reviews --------------------------------------------------------------

// requireReviewSeat is the one check behind RecordHostReviewVerdict: hostID is
// live and holds an ACTIVE read-only slot of exactly this task and seat, at the
// lease epoch and pinned to the commit the verdict is about.
func (t *tc) requireReviewSeat(task taskRow, hostID, seatID string, epoch int, commit string, w who, action string) error {
	if err := t.requireLiveHost(hostID, task, w, action); err != nil {
		return err
	}
	var slotEpoch int
	var snapshot string
	err := t.tx.QueryRowContext(t.ctx, `SELECT lease_epoch, snapshot_ref FROM seat_slots WHERE task_id=? AND seat_id=? AND host_id=? AND read_only=1 AND state='active'`,
		task.ID, seatID, hostID).Scan(&slotEpoch, &snapshot)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return t.deny(task.ID, task.Project, w, action, "no_review_seat", fmt.Sprintf("host %s holds no active read-only seat %q of task %s: it cannot record a review for it", hostID, seatID, task.ID))
	case err != nil:
		return err
	case slotEpoch != epoch:
		return t.conflict(task.ID, task.Project, w, action, "fence_stale_epoch", fmt.Sprintf("seat %q was placed at lease epoch %d; the verdict is for epoch %d", seatID, slotEpoch, epoch))
	case snapshot != commit:
		return t.deny(task.ID, task.Project, w, action, "review_commit_not_pinned", fmt.Sprintf("seat %q is pinned to commit %s, not %s", seatID, shortSHA(snapshot), shortSHA(commit)))
	}
	return nil
}

// ListReviewVerdicts returns the verdicts recorded for one commit at one lease
// epoch of a task, oldest first, so the home host can decide whether the
// evidence floor is met from the ledger instead of from what its own process
// remembers. Only the task's home host may read them; the refusal is not recorded.
func (e *Engine) ListReviewVerdicts(ctx context.Context, hostID, taskID string, leaseEpoch int, commitSHA string) ([]contract.ReviewRecord, error) {
	if taskID == "" || commitSHA == "" || leaseEpoch < 1 {
		return nil, invalid("missing_fields", "taskId, a positive leaseEpoch and commitSha are required")
	}
	out := []contract.ReviewRecord{}
	err := e.readTx(ctx, func(t *tc) error {
		if _, err := t.readLiveHost(hostID); err != nil {
			return err
		}
		task, err := t.loadTask(taskID)
		if err != nil {
			return err
		}
		if task.Home != hostID {
			return &Error{Kind: KindDenied, Code: "fence_wrong_host", Message: fmt.Sprintf("host %s is not the home host of task %s", hostID, taskID)}
		}
		rows, err := t.tx.QueryContext(t.ctx, `SELECT review_id, task_id, lease_epoch, commit_sha, seat_id, driver_id, model, verdict, summary, created_at FROM task_reviews
			WHERE task_id=? AND lease_epoch=? AND commit_sha=? ORDER BY created_at, rowid`, taskID, leaseEpoch, commitSHA)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r contract.ReviewRecord
			var verdict string
			if err := rows.Scan(&r.ReviewID, &r.TaskID, &r.LeaseEpoch, &r.CommitSHA, &r.SeatID, &r.DriverID, &r.Model, &verdict, &r.Summary, &r.CreatedAt); err != nil {
				return err
			}
			r.Verdict = contract.ReviewVerdict(verdict)
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// ---- seat activity --------------------------------------------------------

// RecordHostSeatActivity is RecordSeatActivity on behalf of host hostID, which
// must be registered, not dead, and either the task's home host (which may
// speak for any of its seats) or hold an ACTIVE slot on the task: a seat host
// writes lines only for the seat it runs, so it cannot put words in the Lead's
// mouth. Anyone else is refused with a recorded denial.
func (e *Engine) RecordHostSeatActivity(ctx context.Context, hostID, taskID, seatID, kind, summary string) error {
	if hostID == "" {
		return invalid("missing_fields", "hostId is required")
	}
	if err := validateSeatActivity(taskID, seatID, kind); err != nil {
		return err
	}
	line := boundLine(redact.Secrets(summary)) // whatever a seat printed, a credential never reaches the ledger
	return e.run(ctx, func(t *tc) error {
		task, err := t.loadTask(taskID)
		if err != nil {
			return err
		}
		const action = "seat.activity"
		w := who{surface: SurfaceHost, channel: hostID}
		if err := t.requireLiveHost(hostID, task, w, action); err != nil {
			return err
		}
		if task.Home != hostID {
			var n int
			if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND host_id=? AND seat_id=? AND state='active'`, task.ID, hostID, seatID).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return t.deny(task.ID, task.Project, w, action, "no_seat_on_task", fmt.Sprintf("host %s neither owns task %s nor holds an active seat %q on it", hostID, task.ID, seatID))
			}
		}
		if task.Tier == "PURGED" {
			return t.conflict(task.ID, task.Project, w, action, "task_purged", "the task was purged")
		}
		_, err = t.event(task.ID, task.Project, "seat.activity."+kind, line, w, "ok", map[string]any{"seatId": seatID, "hostId": hostID})
		return err
	})
}
