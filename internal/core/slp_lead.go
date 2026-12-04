package core

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/duchoang/wolong/internal/contract"
)

// The Lead's side of the squad: a revocable, turn-bound capability and the four
// tools it opens. The capability is the ONLY thing a Lead presents. Every fact
// the mutation acts on (task, home host, lease epoch, Lead seat, turn) is read
// from the capability's row inside the mutation's own transaction, together with
// the live state of the turn and the task's lease fence; nothing of the kind is
// taken from the request, and a request body that tries to name one is refused
// upstream as an unknown field.

// leadAuth is what one authenticated Lead call is allowed to act on.
type leadAuth struct {
	capID string
	task  taskRow
	turn  turnRow
	seat  seatRow
	w     who
}

type capRow struct {
	id, taskID, home, seat, turn, ops string
	epoch                             int
	revoked                           sql.NullInt64
	revokedReason                     sql.NullString
}

var opIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)

func invalidCapability() error {
	return &Error{Kind: KindDenied, Code: contract.CodeInvalidCapability, Message: "the Lead capability is missing, unknown or malformed"}
}

// authenticateLead validates a Lead bearer token for one operation inside the
// caller's transaction. Order matters and every refusal after the credential is
// identified is a recorded denial or conflict on the capability's task:
//
//  1. the token hashes to a stored capability (else an unrecorded refusal: there
//     is no task to attribute it to);
//  2. the capability is not revoked;
//  3. its turn is the live, running turn of its Lead seat at its lease epoch;
//  4. the operation is in its allowed_ops;
//  5. the task is an 'slp' task and requireFence holds for (home host, epoch):
//     write authority, home host, exact epoch, not frozen, no stop, ACTIVE.
func (t *tc) authenticateLead(token, op string) (leadAuth, error) {
	var a leadAuth
	if !strings.HasPrefix(token, leadTokenPrefix) {
		return a, invalidCapability()
	}
	var c capRow
	err := t.tx.QueryRowContext(t.ctx, `SELECT capability_id, task_id, home_host_id, lease_epoch, lead_seat_id, turn_id, allowed_ops, revoked_at, revoked_reason FROM lead_capabilities WHERE token_hash=?`,
		hashLeadToken(token)).Scan(&c.id, &c.taskID, &c.home, &c.epoch, &c.seat, &c.turn, &c.ops, &c.revoked, &c.revokedReason)
	if errors.Is(err, sql.ErrNoRows) {
		return a, invalidCapability()
	}
	if err != nil {
		return a, err
	}
	task, err := t.loadTask(c.taskID)
	if err != nil {
		return a, err
	}
	action := "lead." + op
	a.w = who{surface: SurfaceLead, channel: c.seat}
	if c.revoked.Valid {
		return a, t.deny(task.ID, task.Project, a.w, action, contract.CodeCapabilityRevoked, fmt.Sprintf("the Lead capability was revoked (%s)", c.revokedReason.String))
	}
	turn, err := t.loadTurn(c.turn)
	if err != nil {
		return a, err
	}
	if turn.State != contract.TurnRunning || turn.SeatID != c.seat || turn.Role != "lead" || turn.Epoch != c.epoch {
		return a, t.deny(task.ID, task.Project, a.w, action, contract.CodeStaleTurn, fmt.Sprintf("turn %s is %s: a Lead capability is valid only during its own running turn", turn.ID, turn.State))
	}
	var allowed []string
	if err := json.Unmarshal([]byte(c.ops), &allowed); err != nil {
		return a, fmt.Errorf("core: stored allowed_ops of capability %s are unreadable: %w", c.id, err)
	}
	ok := false
	for _, o := range allowed {
		ok = ok || o == op
	}
	if !ok {
		return a, t.deny(task.ID, task.Project, a.w, action, contract.CodeOpNotAllowed, fmt.Sprintf("operation %s is not among this capability's allowed operations", op))
	}
	if task.RunnerKind != contract.RunnerSLP {
		return a, t.conflict(task.ID, task.Project, a.w, action, contract.CodeRunnerKind, "the task does not run as a squad")
	}
	if err := t.requireFence(task, c.home, c.epoch, action, false); err != nil {
		return a, err
	}
	seat, err := t.loadSeat(c.seat)
	if err != nil {
		return a, err
	}
	a.capID, a.task, a.turn, a.seat = c.id, task, turn, seat
	return a, nil
}

// issueLeadCapability creates the credential of a Lead turn that is starting.
// The token is returned once; only its hash is stored.
func (t *tc) issueLeadCapability(task taskRow, seat seatRow, turnID string) (*contract.IssuedLeadCapability, error) {
	token := newLeadToken()
	ops := append([]string(nil), contract.LeadOps...)
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO lead_capabilities(capability_id, token_hash, task_id, home_host_id, lease_epoch, lead_seat_id, turn_id, allowed_ops, issued_at) VALUES (?,?,?,?,?,?,?,?,?)`,
		newID("cap_"), hashLeadToken(token), task.ID, task.Home, task.Epoch, seat.ID, turnID, mustJSON(ops), t.now); err != nil {
		return nil, err
	}
	return &contract.IssuedLeadCapability{Token: token, AllowedOps: ops}, nil
}

// ---- operation idempotency -------------------------------------------------------

func validateOpID(opID string) error {
	if len(opID) == 0 || len(opID) > contract.MaxOpIDBytes || !opIDPattern.MatchString(opID) {
		return invalid("bad_op_id", "opId is required: 1-%d characters of letters, digits, '.', '_', ':' or '-'", contract.MaxOpIDBytes)
	}
	return nil
}

// replayOp returns the stored response when (task, opId) was already applied.
// The same opId with a different operation or body is refused (op_id_reuse): an
// id never means two things.
func (t *tc) replayOp(a leadAuth, op, opID string, req any) (hash, stored string, replay bool, err error) {
	sum := sha256.Sum256([]byte(op + "\x00" + mustJSON(req)))
	hash = hex.EncodeToString(sum[:])
	var storedOp, storedHash string
	err = t.tx.QueryRowContext(t.ctx, `SELECT op, request_hash, response FROM slp_ops WHERE task_id=? AND op_id=?`, a.task.ID, opID).Scan(&storedOp, &storedHash, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return hash, "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	if storedOp != op || storedHash != hash {
		return "", "", false, t.conflict(a.task.ID, a.task.Project, a.w, "lead."+op, contract.CodeOpIDReuse, fmt.Sprintf("opId %q was already used for a different request", opID))
	}
	return hash, stored, true, nil
}

func (t *tc) storeOp(a leadAuth, op, opID, hash string, resp any) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO slp_ops(task_id, op_id, op, request_hash, response, turn_id, created_at) VALUES (?,?,?,?,?,?,?)`,
		a.task.ID, opID, op, hash, mustJSON(resp), a.turn.ID, t.now)
	return err
}

// leadMutation runs one idempotent Lead tool: authenticate, replay or apply.
func leadMutation[Req any, Resp any](e *Engine, ctx context.Context, token, op, opID string, req Req, apply func(t *tc, a leadAuth) (Resp, error)) (Resp, error) {
	var out Resp
	err := e.run(ctx, func(t *tc) error {
		a, err := t.authenticateLead(token, op)
		if err != nil {
			return err
		}
		hash, stored, replay, err := t.replayOp(a, op, opID, req)
		if err != nil {
			return err
		}
		if replay {
			return json.Unmarshal([]byte(stored), &out)
		}
		if out, err = apply(t, a); err != nil {
			return err
		}
		return t.storeOp(a, op, opID, hash, out)
	})
	if err != nil {
		var zero Resp
		return zero, err
	}
	return out, nil
}

func checkLabel(field, v string) error {
	if len(v) > maxDispatchLabel {
		return invalid("text_too_large", "%s exceeds %d bytes", field, maxDispatchLabel)
	}
	if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
		return invalid("bad_text", "%s must be valid text", field)
	}
	return nil
}

func checkPrompt(v string) error {
	if strings.TrimSpace(v) == "" {
		return invalid("missing_prompt", "prompt is required")
	}
	if err := checkText("prompt", v); err != nil {
		return err
	}
	if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
		return invalid("bad_text", "prompt must be valid text")
	}
	return nil
}

// ---- dispatch_peer ---------------------------------------------------------------

// LeadDispatchPeer is the dispatch_peer tool. It durably enqueues a Peer seat
// under the calling Lead and its first turn, and returns their ids at once: it
// never waits for compute, so a Lead never holds a slot while it waits for a
// Peer. The seat starts when a host with room claims its turn (and, for an
// Engineer, when the task's worktree is free).
func (e *Engine) LeadDispatchPeer(ctx context.Context, token string, req contract.DispatchPeerRequest) (contract.DispatchPeerResponse, error) {
	var zero contract.DispatchPeerResponse
	if err := validateOpID(req.OpID); err != nil {
		return zero, err
	}
	if !req.Disposition.ValidPeer() {
		return zero, invalid("bad_disposition", "disposition must be one of engineer, scout, reviewer, architect, auditor")
	}
	if err := checkPrompt(req.Prompt); err != nil {
		return zero, err
	}
	for field, v := range map[string]string{"driverId": req.DriverID, "model": req.Model} {
		if err := checkLabel(field, v); err != nil {
			return zero, err
		}
	}
	return leadMutation(e, ctx, token, contract.LeadOpDispatchPeer, req.OpID, req, func(t *tc, a leadAuth) (contract.DispatchPeerResponse, error) {
		n, err := t.count(`SELECT COUNT(*) FROM task_seats WHERE task_id=? AND role='peer'`, a.task.ID)
		if err != nil {
			return zero, err
		}
		if n >= contract.MaxSquadSeats {
			return zero, t.conflict(a.task.ID, a.task.Project, a.w, "lead.dispatch_peer", "squad_full", fmt.Sprintf("a squad holds at most %d Peer seats", contract.MaxSquadSeats))
		}
		seatID, turnID := newID("seat_"), newID("turn_")
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO task_seats(seat_id, task_id, parent_seat_id, role, disposition, host_id, driver_id, model, status, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,'queued',?,?)`,
			seatID, a.task.ID, a.seat.ID, "peer", string(req.Disposition), a.task.Home, req.DriverID, req.Model, t.now, t.now); err != nil {
			return zero, err
		}
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO seat_turns(turn_id, task_id, seat_id, role, host_id, lease_epoch, state, prompt, dispatched_by_turn_id, queued_at) VALUES (?,?,?,?,?,?,'queued',?,?,?)`,
			turnID, a.task.ID, seatID, "peer", a.task.Home, a.task.Epoch, req.Prompt, a.turn.ID, t.now); err != nil {
			return zero, err
		}
		if _, err := t.event(a.task.ID, a.task.Project, "slp.peer_dispatched", fmt.Sprintf("Lead dispatched %s seat %s (turn %s)", req.Disposition, seatID, turnID), a.w, "ok",
			map[string]any{"seatId": seatID, "turnId": turnID, "disposition": req.Disposition, "leaseEpoch": a.task.Epoch, "leadTurnId": a.turn.ID, "opId": req.OpID}); err != nil {
			return zero, err
		}
		return contract.DispatchPeerResponse{SeatID: seatID, TurnID: turnID, State: contract.TurnQueued}, nil
	})
}

// ---- resume_peer -----------------------------------------------------------------

// LeadResumePeer is the resume_peer tool: another turn for an existing Peer of
// THIS Lead. The seat must belong to the capability's task and be the Lead's own
// child; a seat of another task, or one parented elsewhere, is refused with the
// same denial whether or not it exists. A seat with a live turn is refused.
func (e *Engine) LeadResumePeer(ctx context.Context, token string, req contract.ResumePeerRequest) (contract.ResumePeerResponse, error) {
	var zero contract.ResumePeerResponse
	if err := validateOpID(req.OpID); err != nil {
		return zero, err
	}
	if strings.TrimSpace(req.SeatID) == "" || len(req.SeatID) > 128 {
		return zero, invalid("missing_fields", "seatId is required")
	}
	if err := checkPrompt(req.Prompt); err != nil {
		return zero, err
	}
	return leadMutation(e, ctx, token, contract.LeadOpResumePeer, req.OpID, req, func(t *tc, a leadAuth) (contract.ResumePeerResponse, error) {
		const action = "lead.resume_peer"
		seat, err := t.loadSeat(req.SeatID)
		var ee *Error
		switch {
		case errors.As(err, &ee) && ee.Kind == KindNotFound:
			return zero, t.deny(a.task.ID, a.task.Project, a.w, action, contract.CodeParentMismatch, "the seat is not a Peer of this Lead")
		case err != nil:
			return zero, err
		case seat.TaskID != a.task.ID || seat.Parent != a.seat.ID || seat.Role != "peer":
			return zero, t.deny(a.task.ID, a.task.Project, a.w, action, contract.CodeParentMismatch, "the seat is not a Peer of this Lead")
		case seat.Archived.Valid:
			return zero, t.conflict(a.task.ID, a.task.Project, a.w, action, "seat_archived", "the seat is archived")
		}
		live, err := t.count(`SELECT COUNT(*) FROM seat_turns WHERE seat_id=? AND state IN ('queued','running')`, seat.ID)
		if err != nil {
			return zero, err
		}
		if live > 0 {
			return zero, t.conflict(a.task.ID, a.task.Project, a.w, action, "seat_busy", "the seat already has a queued or running turn")
		}
		turnID := newID("turn_")
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO seat_turns(turn_id, task_id, seat_id, role, host_id, lease_epoch, state, prompt, dispatched_by_turn_id, queued_at) VALUES (?,?,?,?,?,?,'queued',?,?,?)`,
			turnID, a.task.ID, seat.ID, "peer", a.task.Home, a.task.Epoch, req.Prompt, a.turn.ID, t.now); err != nil {
			return zero, err
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE task_seats SET status='queued', updated_at=? WHERE seat_id=?`, t.now, seat.ID); err != nil {
			return zero, err
		}
		if _, err := t.event(a.task.ID, a.task.Project, "slp.peer_resumed", fmt.Sprintf("Lead resumed seat %s (turn %s)", seat.ID, turnID), a.w, "ok",
			map[string]any{"seatId": seat.ID, "turnId": turnID, "leaseEpoch": a.task.Epoch, "leadTurnId": a.turn.ID, "opId": req.OpID}); err != nil {
			return zero, err
		}
		return contract.ResumePeerResponse{SeatID: seat.ID, TurnID: turnID, State: contract.TurnQueued}, nil
	})
}

// ---- run_verify ------------------------------------------------------------------

// LeadRunVerify is the run_verify tool. It records ONE thing: a trusted request
// that the host verify the task's candidate commit with the host's own
// configured command. Its request type has no command, fact, verdict or done
// field and the API refuses an unknown one; the commit, if named, must be the
// candidate. Core refuses it while a write Engineer turn is running (the
// candidate may still move) or another verification is in flight.
func (e *Engine) LeadRunVerify(ctx context.Context, token string, req contract.RunVerifyRequest) (contract.RunVerifyResponse, error) {
	var zero contract.RunVerifyResponse
	if err := validateOpID(req.OpID); err != nil {
		return zero, err
	}
	if req.CandidateSHA != "" && !contract.ValidCandidateSHA(req.CandidateSHA) {
		return zero, invalid("bad_candidate_sha", "candidateSha must be 7-64 lowercase hex characters")
	}
	return leadMutation(e, ctx, token, contract.LeadOpRunVerify, req.OpID, req, func(t *tc, a leadAuth) (contract.RunVerifyResponse, error) {
		const action = "lead.run_verify"
		cand, err := t.currentCandidate(a.task.ID)
		if err != nil {
			return zero, err
		}
		switch {
		case cand == "":
			return zero, t.conflict(a.task.ID, a.task.Project, a.w, action, contract.CodeNoCandidate, "no Engineer turn has handed back a candidate commit to verify")
		case req.CandidateSHA != "" && req.CandidateSHA != cand:
			return zero, t.conflict(a.task.ID, a.task.Project, a.w, action, contract.CodeCandidateModified,
				fmt.Sprintf("commit %s is not the task's current candidate %s", shortSHA(req.CandidateSHA), shortSHA(cand)))
		}
		if why, err := t.candidateBusy(a.task.ID); err != nil {
			return zero, err
		} else if why != "" {
			return zero, t.conflict(a.task.ID, a.task.Project, a.w, action, contract.CodeCandidateBusy, "the candidate cannot be verified now: "+why)
		}
		id := newID("vreq_")
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO slp_candidate_ops(op_id, task_id, kind, lease_epoch, candidate_sha, state, requested_by_turn_id, created_at, updated_at) VALUES (?,?,'verify',?,?,'requested',?,?,?)`,
			id, a.task.ID, a.task.Epoch, cand, a.turn.ID, t.now, t.now); err != nil {
			return zero, err
		}
		if _, err := t.event(a.task.ID, a.task.Project, "slp.verify_requested", fmt.Sprintf("Verification of candidate %s requested", shortSHA(cand)), a.w, "ok",
			map[string]any{"requestId": id, "candidateSha": cand, "leaseEpoch": a.task.Epoch, "opId": req.OpID}); err != nil {
			return zero, err
		}
		return contract.RunVerifyResponse{RequestID: id, CandidateSHA: cand, State: "requested"}, nil
	})
}

// ---- list_squad ------------------------------------------------------------------

// LeadListSquad is the list_squad tool: the squad as the ledger holds it. It
// changes nothing, but it passes the same capability checks as a mutation.
func (e *Engine) LeadListSquad(ctx context.Context, token string) (contract.ListSquadResponse, error) {
	var out contract.ListSquadResponse
	err := e.run(ctx, func(t *tc) error {
		a, err := t.authenticateLead(token, contract.LeadOpListSquad)
		if err != nil {
			return err
		}
		out = contract.ListSquadResponse{TaskID: a.task.ID, LeaseEpoch: a.task.Epoch, TurnID: a.turn.ID, Seats: []contract.SquadSeat{}, Requests: []contract.CandidateOpView{}}
		if out.CandidateSHA, err = t.currentCandidate(a.task.ID); err != nil {
			return err
		}
		rows, err := t.tx.QueryContext(t.ctx, `SELECT `+seatCols+` FROM task_seats WHERE task_id=? AND archived_at IS NULL ORDER BY created_at, rowid`, a.task.ID)
		if err != nil {
			return err
		}
		var seats []seatRow
		for rows.Next() {
			s, err := scanSeat(rows)
			if err != nil {
				rows.Close()
				return err
			}
			seats = append(seats, s)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, s := range seats {
			v := contract.SquadSeat{SeatID: s.ID, ParentSeatID: s.Parent, Role: s.Role, Disposition: s.Disposition, DriverID: s.Driver, Model: s.Model, Status: s.Status, HandbackSummary: s.Handback}
			turns, err := t.queryTurns(`SELECT `+turnCols+` FROM seat_turns WHERE seat_id=? ORDER BY queued_at DESC, rowid DESC LIMIT 1`, s.ID)
			if err != nil {
				return err
			}
			if len(turns) == 1 {
				u := turns[0]
				v.LatestTurn = &contract.SquadTurn{TurnID: u.ID, State: u.State, ResultKind: u.ResultKind, HandbackSummary: u.Handback, CandidateSHA: u.Candidate, QueuedAt: u.QueuedAt}
				if u.StartedAt.Valid {
					v.LatestTurn.StartedAt = &u.StartedAt.Int64
				}
				if u.EndedAt.Valid {
					v.LatestTurn.EndedAt = &u.EndedAt.Int64
				}
			}
			out.Seats = append(out.Seats, v)
		}
		ops, err := t.candidateOps(a.task.ID, 20)
		if err != nil {
			return err
		}
		out.Requests = ops
		return nil
	})
	return out, err
}

func (t *tc) candidateOps(taskID string, limit int) ([]contract.CandidateOpView, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT op_id, kind, candidate_sha, state, summary FROM slp_candidate_ops WHERE task_id=? ORDER BY created_at DESC, rowid DESC LIMIT ?`, taskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contract.CandidateOpView{}
	for rows.Next() {
		var v contract.CandidateOpView
		if err := rows.Scan(&v.RequestID, &v.Kind, &v.CandidateSHA, &v.State, &v.Summary); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
