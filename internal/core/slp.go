package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/duchoang/wolong/internal/contract"
)

// Milestone 12a, stage 1: the squad ledger. A task whose runner_kind is 'slp' is
// executed by a squad: one Lead seat (a coordinator, never a writer) and the
// Peer seats it dispatches. This file is the ledger half: seats, turns, slots,
// the single-writer guard, wake intents and reconciliation. The Lead's own
// capability and tools are in slp_lead.go; what a host does to run a turn is in
// slp_host.go.
//
// Three rules shape all of it:
//
//   - Membership is not compute. task_seats is durable identity and holds no
//     slot. A slot (seat_slots) is charged to an ACTIVE TURN of a seat for
//     exactly as long as that turn runs, so a Lead waiting for its Peers costs
//     nothing. A task is never parked task-wide to wait for a child.
//   - One writer. At most one active write slot exists per task, enforced by a
//     partial unique index in the ledger AND by admission in Core; and while a
//     verification or delivery of the candidate commit is live, no Engineer
//     turn may start, so the candidate cannot change underneath it.
//   - Nothing is lost between "the Peer finished" and "the Lead was woken". The
//     handback, the released slot and the wake intent commit together; the host
//     later consumes the intent by starting the Lead turn, also in one
//     transaction. A restart in between loses nothing and wakes the Lead once.

// SurfaceLead attributes ledger records written under a Lead capability.
const SurfaceLead = "lead"

// ---- runner kinds -------------------------------------------------------------

// hostRunnerKinds returns the runner kinds a host reported (pipeline-only for a
// host that never reported any).
func (t *tc) hostRunnerKinds(hostID string) ([]string, error) {
	var raw string
	if err := t.tx.QueryRowContext(t.ctx, `SELECT runner_kinds FROM hosts WHERE host_id=?`, hostID).Scan(&raw); err != nil {
		return nil, err
	}
	var kinds []string
	if err := json.Unmarshal([]byte(raw), &kinds); err != nil {
		return nil, fmt.Errorf("core: stored runner kinds of host %s are unreadable: %w", hostID, err)
	}
	return contract.NormalizeRunnerKinds(kinds)
}

func (t *tc) hostRunsKind(hostID string, kind contract.RunnerKind) (bool, error) {
	kinds, err := t.hostRunnerKinds(hostID)
	if err != nil {
		return false, err
	}
	for _, k := range kinds {
		if contract.RunnerKind(k) == kind {
			return true, nil
		}
	}
	return false, nil
}

// ---- rows ---------------------------------------------------------------------

type seatRow struct {
	ID, TaskID, Parent, Role string
	Disposition              contract.SeatDisposition
	Host, Driver, Model      string
	Session                  string
	Status                   contract.SeatStatus
	Handback                 string
	Archived                 sql.NullInt64
}

const seatCols = `seat_id, task_id, COALESCE(parent_seat_id,''), role, disposition, host_id, driver_id, model, native_session_id, status, handback_summary, archived_at`

func scanSeat(r rowScanner) (seatRow, error) {
	var s seatRow
	var disp, status string
	err := r.Scan(&s.ID, &s.TaskID, &s.Parent, &s.Role, &disp, &s.Host, &s.Driver, &s.Model, &s.Session, &status, &s.Handback, &s.Archived)
	s.Disposition, s.Status = contract.SeatDisposition(disp), contract.SeatStatus(status)
	return s, err
}

func (t *tc) loadSeat(id string) (seatRow, error) {
	s, err := scanSeat(t.tx.QueryRowContext(t.ctx, `SELECT `+seatCols+` FROM task_seats WHERE seat_id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return s, notFound("unknown_seat", "seat %q does not exist", id)
	}
	return s, err
}

type turnRow struct {
	ID, TaskID, SeatID, Role, Host string
	Epoch                          int
	State                          contract.TurnState
	Prompt                         string
	ResultKind                     contract.TurnResultKind
	Handback, Candidate, Session   string
	Slot                           sql.NullString
	DispatchedBy                   string
	ConsumedBy                     sql.NullString
	QueuedAt                       int64
	StartedAt, EndedAt             sql.NullInt64
}

const turnCols = `turn_id, task_id, seat_id, role, host_id, lease_epoch, state, prompt, result_kind, handback_summary, candidate_sha, native_session_id, slot_id,
	COALESCE(dispatched_by_turn_id,''), consumed_by_turn_id, queued_at, started_at, ended_at`

func scanTurn(r rowScanner) (turnRow, error) {
	var u turnRow
	var state, result string
	err := r.Scan(&u.ID, &u.TaskID, &u.SeatID, &u.Role, &u.Host, &u.Epoch, &state, &u.Prompt, &result, &u.Handback, &u.Candidate, &u.Session, &u.Slot,
		&u.DispatchedBy, &u.ConsumedBy, &u.QueuedAt, &u.StartedAt, &u.EndedAt)
	u.State, u.ResultKind = contract.TurnState(state), contract.TurnResultKind(result)
	return u, err
}

func (t *tc) loadTurn(id string) (turnRow, error) {
	u, err := scanTurn(t.tx.QueryRowContext(t.ctx, `SELECT `+turnCols+` FROM seat_turns WHERE turn_id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return u, notFound("unknown_turn", "turn %q does not exist", id)
	}
	return u, err
}

func (t *tc) queryTurns(q string, args ...any) ([]turnRow, error) {
	rows, err := t.tx.QueryContext(t.ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []turnRow
	for rows.Next() {
		u, err := scanTurn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (t *tc) count(q string, args ...any) (int, error) {
	var n int
	err := t.tx.QueryRowContext(t.ctx, q, args...).Scan(&n)
	return n, err
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// ---- tokens -------------------------------------------------------------------

const leadTokenPrefix = "wlc_"

func newLeadToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand failure is unrecoverable
	}
	return leadTokenPrefix + hex.EncodeToString(b[:])
}

// hashLeadToken is what the ledger stores of a Lead credential.
func hashLeadToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ---- the Lead seat ------------------------------------------------------------

// ensureLeadSeat returns the task's single Lead seat, creating it on first use.
// A Lead seat keeps its native session for the task's whole life; one that an
// earlier completion archived is revived (a reopened task).
func (t *tc) ensureLeadSeat(task taskRow) (seatRow, error) {
	s, err := scanSeat(t.tx.QueryRowContext(t.ctx, `SELECT `+seatCols+` FROM task_seats WHERE task_id=? AND role='lead'`, task.ID))
	switch {
	case err == nil:
		if s.Archived.Valid {
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE task_seats SET archived_at=NULL, status='idle', host_id=?, updated_at=? WHERE seat_id=?`, task.Home, t.now, s.ID); err != nil {
				return s, err
			}
			s.Archived, s.Status = sql.NullInt64{}, contract.SeatIdle
		}
		return s, nil
	case !errors.Is(err, sql.ErrNoRows):
		return s, err
	}
	s = seatRow{ID: newID("seat_"), TaskID: task.ID, Role: "lead", Disposition: contract.DispositionCoordinator, Host: task.Home, Status: contract.SeatIdle}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO task_seats(seat_id, task_id, parent_seat_id, role, disposition, host_id, status, created_at, updated_at) VALUES (?,?,NULL,'lead','coordinator',?,'idle',?,?)`,
		s.ID, task.ID, task.Home, t.now, t.now)
	return s, err
}

// ---- candidate ----------------------------------------------------------------

// currentCandidate is the commit the task's squad has produced: the newest
// candidate any completed Engineer turn handed back ("" when none yet).
func (t *tc) currentCandidate(taskID string) (string, error) {
	var sha string
	err := t.tx.QueryRowContext(t.ctx, `SELECT candidate_sha FROM seat_turns WHERE task_id=? AND state='completed' AND candidate_sha<>'' ORDER BY ended_at DESC, rowid DESC LIMIT 1`, taskID).Scan(&sha)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return sha, err
}

// candidateBusy explains why the candidate may not change (or be verified or
// delivered) right now: "" when it is free. It is the one serialization point
// between Engineer turns and the verification / delivery of their output.
func (t *tc) candidateBusy(taskID string) (string, error) {
	if n, err := t.count(`SELECT COUNT(*) FROM slp_candidate_ops WHERE task_id=? AND state IN ('requested','claimed')`, taskID); err != nil || n > 0 {
		return "a verification or delivery of the candidate is in flight", err
	}
	if n, err := t.count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND read_only=0 AND state='active'`, taskID); err != nil || n > 0 {
		return "a write Engineer turn holds the task's worktree", err
	}
	return "", nil
}

// requireCandidateStable is the gate a verification or delivery passes: sha must
// be the task's current candidate and nothing may be changing it.
func (t *tc) requireCandidateStable(task taskRow, sha string, w who, action string) error {
	cand, err := t.currentCandidate(task.ID)
	if err != nil {
		return err
	}
	switch {
	case cand == "":
		return t.conflict(task.ID, task.Project, w, action, contract.CodeNoCandidate, "no Engineer turn has handed back a candidate commit")
	case cand != sha:
		return t.conflict(task.ID, task.Project, w, action, contract.CodeCandidateModified,
			fmt.Sprintf("commit %s is not the task's current candidate %s: the candidate changed after it was requested", shortSHA(sha), shortSHA(cand)))
	}
	n, err := t.count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND read_only=0 AND state='active'`, task.ID)
	if err != nil {
		return err
	}
	if n > 0 {
		return t.conflict(task.ID, task.Project, w, action, contract.CodeCandidateBusy, "a write Engineer turn is running: the candidate may still change")
	}
	return nil
}

// ---- capabilities -------------------------------------------------------------

// revokeLeadCapabilities revokes every live Lead capability of a task. It is
// called on every transition after which the lease it was issued under no
// longer lets a Lead act: park, pause, stop, partition, epoch change, done.
func (t *tc) revokeLeadCapabilities(taskID, reason string) error {
	res, err := t.tx.ExecContext(t.ctx, `UPDATE lead_capabilities SET revoked_at=?, revoked_reason=? WHERE task_id=? AND revoked_at IS NULL`, t.now, reason, taskID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		_, err = t.event(taskID, "", "slp.capability_revoked", fmt.Sprintf("Lead capability revoked (%s)", reason), who{surface: "core", channel: "slp"}, "ok", map[string]any{"reason": reason, "revoked": n})
	}
	return err
}

func (t *tc) revokeTurnCapability(turnID, reason string) (int64, error) {
	res, err := t.tx.ExecContext(t.ctx, `UPDATE lead_capabilities SET revoked_at=?, revoked_reason=? WHERE turn_id=? AND revoked_at IS NULL`, t.now, reason, turnID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---- turns --------------------------------------------------------------------

// endTurnRows is the common tail of every way a turn ends: the turn row, its
// slot, its seat and its capability change together.
func (t *tc) endTurnRows(u turnRow, state contract.TurnState, kind contract.TurnResultKind, summary, candidate, session string) error {
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE seat_turns SET state=?, result_kind=?, handback_summary=?, candidate_sha=?, native_session_id=?, ended_at=? WHERE turn_id=?`,
		string(state), string(kind), summary, candidate, session, t.now, u.ID); err != nil {
		return err
	}
	if u.Slot.Valid {
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE seat_slots SET state='released', released_at=? WHERE slot_id=? AND state='active'`, t.now, u.Slot.String); err != nil {
			return err
		}
	}
	if _, err := t.revokeTurnCapability(u.ID, "turn_ended:"+string(state)); err != nil {
		return err
	}
	// A seat that has another turn queued stays queued; otherwise it is idle.
	// handback_summary / native_session_id on the seat are the latest ones.
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE task_seats SET status=CASE WHEN EXISTS (SELECT 1 FROM seat_turns q WHERE q.seat_id=task_seats.seat_id AND q.state='queued') THEN 'queued' ELSE 'idle' END,
		native_session_id=CASE WHEN ?<>'' THEN ? ELSE native_session_id END,
		handback_summary=CASE WHEN role='peer' THEN ? ELSE handback_summary END, updated_at=? WHERE seat_id=? AND archived_at IS NULL`,
		session, session, summary, t.now, u.SeatID); err != nil {
		return err
	}
	return nil
}

// interruptTaskTurns ends every running turn of a task as interrupted (its lease
// is going away or its slots were just taken) and voids the verification /
// delivery requests of the ended lease. It never wakes the Lead: the task is
// not active, and placement wakes it when it is again.
func (t *tc) interruptTaskTurns(taskID, reason string) error {
	if err := t.revokeLeadCapabilities(taskID, reason); err != nil {
		return err
	}
	running, err := t.queryTurns(`SELECT `+turnCols+` FROM seat_turns WHERE task_id=? AND state='running' ORDER BY rowid`, taskID)
	if err != nil {
		return err
	}
	for _, u := range running {
		if err := t.interruptTurn(u, reason); err != nil {
			return err
		}
	}
	_, err = t.tx.ExecContext(t.ctx, `UPDATE slp_candidate_ops SET state='stale', summary=?, updated_at=? WHERE task_id=? AND state IN ('requested','claimed')`, "lease ended: "+reason, t.now, taskID)
	return err
}

func (t *tc) interruptTurn(u turnRow, reason string) error {
	if err := t.endTurnRows(u, contract.TurnInterrupted, contract.ResultInterrupted, "interrupted: "+reason, "", ""); err != nil {
		return err
	}
	var project string
	if err := t.tx.QueryRowContext(t.ctx, `SELECT project_id FROM tasks WHERE task_id=?`, u.TaskID).Scan(&project); err != nil {
		return err
	}
	_, err := t.event(u.TaskID, project, "slp.turn_interrupted", fmt.Sprintf("Turn %s of seat %s interrupted: %s", u.ID, u.SeatID, reason), who{surface: "core", channel: "slp"}, "info",
		map[string]any{"turnId": u.ID, "seatId": u.SeatID, "reason": reason, "leaseEpoch": u.Epoch})
	return err
}

// ---- wake intents -------------------------------------------------------------

// wakeLead makes sure the Lead of an active squad task has a durable reason to
// run again, if it has one. See tryWakeLead.
func (t *tc) wakeLead(task taskRow, reason string) error {
	_, err := t.tryWakeLead(task.ID, reason)
	return err
}

// tryWakeLead records a pending wake intent for the task's Lead and reports
// whether it queued one. The intent is written only when the task is active and
// every precondition of the Lead's next turn is met: no Lead turn is live, no
// Peer turn is queued or running, no verification is in flight, no decision is
// open, and there is something to tell the Lead (an unconsumed outcome) or the
// wake is a placement (the Lead must start or resume). It is idempotent: at most
// one intent is pending per task, so the Lead is woken once however many
// handbacks race to it.
func (t *tc) tryWakeLead(taskID, reason string) (bool, error) {
	task, err := t.loadTask(taskID)
	if err != nil {
		return false, err
	}
	if task.RunnerKind != contract.RunnerSLP || task.Status != "active" || task.Tier != "ACTIVE" || !task.WriteAuth || task.Stop != "" || task.Home == "" {
		return false, nil
	}
	// An intent of an older lease epoch can never be consumed: void it.
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE lead_wake_intents SET state='void', resolved_at=? WHERE task_id=? AND state='pending' AND lease_epoch<>?`, t.now, taskID, task.Epoch); err != nil {
		return false, err
	}
	for _, q := range []string{
		`SELECT COUNT(*) FROM lead_wake_intents WHERE task_id=? AND state='pending'`,
		`SELECT COUNT(*) FROM seat_turns WHERE task_id=? AND role='lead' AND state IN ('queued','running')`,
		`SELECT COUNT(*) FROM seat_turns WHERE task_id=? AND role='peer' AND state IN ('queued','running')`,
		`SELECT COUNT(*) FROM slp_candidate_ops WHERE task_id=? AND kind='verify' AND state IN ('requested','claimed')`,
		`SELECT COUNT(*) FROM decisions WHERE task_id=? AND status='open'`,
	} {
		n, err := t.count(q, taskID)
		if err != nil {
			return false, err
		}
		if n > 0 {
			return false, nil
		}
	}
	if reason != "task_placed" {
		n, err := t.count(`SELECT (SELECT COUNT(*) FROM seat_turns WHERE task_id=? AND role='peer' AND state IN ('completed','failed','interrupted') AND consumed_by_turn_id IS NULL)
			+ (SELECT COUNT(*) FROM slp_candidate_ops WHERE task_id=? AND kind='verify' AND state IN ('passed','failed','stale') AND consumed_by_turn_id IS NULL)`, taskID, taskID)
		if err != nil || n == 0 {
			return false, err
		}
	}
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO lead_wake_intents(intent_id, task_id, lease_epoch, reason, state, created_at) VALUES (?,?,?,?,'pending',?)`,
		newID("wake_"), taskID, task.Epoch, reason, t.now); err != nil {
		return false, err
	}
	_, err = t.event(taskID, task.Project, "slp.lead_wake_queued", fmt.Sprintf("Lead wake queued (%s) at lease epoch %d", reason, task.Epoch), who{surface: "core", channel: "slp"}, "ok",
		map[string]any{"reason": reason, "leaseEpoch": task.Epoch})
	return err == nil, err
}

// ---- reconciliation -----------------------------------------------------------

// ReconcileHostTurns is what a host calls when it (re)starts: whatever squad
// work the host had in flight died with its process. Every running turn on the
// host ends as interrupted with its slot released and its Lead capability
// revoked; a verification the host had claimed goes back to requested (it never
// reported a result) and a delivery it had claimed is abandoned; each affected
// task's Lead is then woken (once) to decide what to do. Queued turns are left
// queued: the scheduler picks them up.
func (e *Engine) ReconcileHostTurns(ctx context.Context, hostID string) (contract.ReconcileTurnsResponse, error) {
	var out contract.ReconcileTurnsResponse
	if hostID == "" {
		return out, invalid("missing_fields", "hostId is required")
	}
	err := e.run(ctx, func(t *tc) error {
		out = contract.ReconcileTurnsResponse{}
		if _, err := t.readLiveHost(hostID); err != nil {
			return err
		}
		var err error
		if out.RevokedCapabilities, err = t.count(`SELECT COUNT(*) FROM lead_capabilities WHERE revoked_at IS NULL AND home_host_id=?`, hostID); err != nil {
			return err
		}
		running, err := t.queryTurns(`SELECT `+turnCols+` FROM seat_turns WHERE host_id=? AND state='running' ORDER BY rowid`, hostID)
		if err != nil {
			return err
		}
		affected := map[string]bool{}
		for _, u := range running {
			if u.Slot.Valid {
				out.ReleasedSlots++
			}
			if err := t.interruptTurn(u, "host_restarted"); err != nil {
				return err
			}
			out.InterruptedTurns++
			affected[u.TaskID] = true
		}
		// Whatever a dead process held is dead, including a capability whose turn row
		// somehow was not running.
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE lead_capabilities SET revoked_at=?, revoked_reason='host_restarted' WHERE revoked_at IS NULL AND home_host_id=?`, t.now, hostID); err != nil {
			return err
		}
		ops, err := t.tx.QueryContext(t.ctx, `SELECT o.op_id, o.task_id, o.kind FROM slp_candidate_ops o JOIN tasks k ON k.task_id=o.task_id WHERE o.state='claimed' AND k.home_host_id=? ORDER BY o.rowid`, hostID)
		if err != nil {
			return err
		}
		type claimed struct{ id, task, kind string }
		var list []claimed
		for ops.Next() {
			var c claimed
			if err := ops.Scan(&c.id, &c.task, &c.kind); err != nil {
				ops.Close()
				return err
			}
			list = append(list, c)
		}
		ops.Close()
		if err := ops.Err(); err != nil {
			return err
		}
		for _, c := range list {
			if c.kind == "verify" {
				_, err = t.tx.ExecContext(t.ctx, `UPDATE slp_candidate_ops SET state='requested', updated_at=? WHERE op_id=?`, t.now, c.id)
				out.RequeuedVerifies++
			} else {
				_, err = t.tx.ExecContext(t.ctx, `UPDATE slp_candidate_ops SET state='failed', summary='delivery abandoned: host restarted', updated_at=? WHERE op_id=?`, t.now, c.id)
				out.AbortedDeliveries++
			}
			if err != nil {
				return err
			}
			affected[c.task] = true
		}
		for id := range affected {
			if _, err := t.tryWakeLead(id, "interrupted"); err != nil {
				return err
			}
		}
		if out.InterruptedTurns > 0 {
			_, err = t.schedule()
		}
		return err
	})
	return out, err
}

// squadReviewConflict says why seat may not review commit of a squad task ("" when it may):
// it is the task's Lead, or it authored that commit as an Engineer turn.
func (t *tc) squadReviewConflict(taskID, seatID, commit string) (string, error) {
	if n, err := t.count(`SELECT COUNT(*) FROM task_seats WHERE task_id=? AND seat_id=? AND role='lead'`, taskID, seatID); err != nil || n > 0 {
		return "the Lead of this squad", err
	}
	if n, err := t.count(`SELECT COUNT(*) FROM seat_turns WHERE task_id=? AND seat_id=? AND candidate_sha=? AND state='completed'`, taskID, seatID, commit); err != nil || n > 0 {
		return "the author of this candidate", err
	}
	return "", nil
}
