package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/duchoang/wolong/internal/contract"
)

// The host's side of the squad: starting turns, ending them, and carrying the
// verification and delivery of the candidate commit. Every method is bound to
// the calling host (the API passes the credential's hostId, never a body field)
// and fenced on the task's home host and exact lease epoch like every other
// lease-holder write.

const maxSessionIDBytes = 256

func checkTurnReport(summary, session string) error {
	if err := checkText("summary", summary); err != nil {
		return err
	}
	if !utf8.ValidString(summary) || strings.ContainsRune(summary, 0) {
		return invalid("bad_text", "summary must be valid text")
	}
	if len(session) > maxSessionIDBytes || !utf8.ValidString(session) || strings.ContainsRune(session, 0) {
		return invalid("bad_text", "nativeSessionId must be valid text of at most %d bytes", maxSessionIDBytes)
	}
	return nil
}

// squadTaskFilter selects the tasks whose squad a host may drive right now.
const squadTaskFilter = `k.runner_kind='slp' AND k.home_host_id=? AND k.status='active' AND k.lifecycle_tier='ACTIVE' AND k.write_authority=1 AND k.stop_state IS NULL`

// ClaimHostTurn starts the next turn that is due on host hostID, or returns nil.
// A turn is due when it is a queued Peer turn of an active squad task homed on
// the host (and, for an Engineer, the task's worktree is free), or when a
// pending wake intent says a Lead turn must run. Starting a turn charges ONE
// slot on the host for as long as the turn runs; a host at quota, draining,
// partitioned, or without the 'slp' capability starts nothing. A Lead turn is
// created, its capability issued and the wake intent consumed in this one
// transaction, so a crash can neither lose a wake nor start the Lead twice.
func (e *Engine) ClaimHostTurn(ctx context.Context, hostID string) (*contract.ClaimedTurn, error) {
	if hostID == "" {
		return nil, invalid("missing_fields", "hostId is required")
	}
	var out *contract.ClaimedTurn
	err := e.run(ctx, func(t *tc) error {
		out = nil
		h, err := t.readLiveHost(hostID)
		if err != nil {
			return err
		}
		if h.Status != "online" || h.Draining {
			return nil
		}
		can, err := t.hostRunsKind(hostID, contract.RunnerSLP)
		if err != nil || !can {
			return err
		}
		used, err := t.hostUsed(hostID)
		if err != nil || used >= h.QuotaLimit {
			return err
		}
		queued, err := t.queryTurns(`SELECT `+turnCols+` FROM seat_turns WHERE state='queued' AND role='peer'
			AND task_id IN (SELECT k.task_id FROM tasks k WHERE `+squadTaskFilter+`) ORDER BY queued_at, rowid`, hostID)
		if err != nil {
			return err
		}
		for _, u := range queued {
			seat, err := t.loadSeat(u.SeatID)
			if err != nil {
				return err
			}
			if seat.Archived.Valid {
				continue
			}
			if seat.Disposition.Writes() {
				// Serialize candidate mutation against verification and delivery, and
				// keep one writer per task: the Engineer waits its turn.
				if why, err := t.candidateBusy(u.TaskID); err != nil {
					return err
				} else if why != "" {
					continue
				}
			}
			task, err := t.loadTask(u.TaskID)
			if err != nil {
				return err
			}
			if out, err = t.startPeerTurn(task, seat, u, hostID); err != nil {
				return err
			}
			return nil
		}
		type wake struct {
			intent, task, reason string
			epoch                int
		}
		rows, err := t.tx.QueryContext(t.ctx, `SELECT w.intent_id, w.task_id, w.lease_epoch, w.reason FROM lead_wake_intents w JOIN tasks k ON k.task_id=w.task_id
			WHERE w.state='pending' AND w.lease_epoch=k.lease_epoch AND `+squadTaskFilter+` ORDER BY w.created_at, w.rowid`, hostID)
		if err != nil {
			return err
		}
		var wakes []wake
		for rows.Next() {
			var w wake
			if err := rows.Scan(&w.intent, &w.task, &w.epoch, &w.reason); err != nil {
				rows.Close()
				return err
			}
			wakes = append(wakes, w)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, w := range wakes {
			task, err := t.loadTask(w.task)
			if err != nil {
				return err
			}
			if out, err = t.startLeadTurn(task, w.intent, w.reason, hostID); err != nil {
				return err
			}
			return nil
		}
		return nil
	})
	return out, err
}

// takeSlot charges one active slot to a turn that is starting.
func (t *tc) takeSlot(task taskRow, seat seatRow, hostID string, writes bool, snapshot string) (string, error) {
	id := newID("slot_")
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, driver_id, read_only, lease_epoch, snapshot_ref, state, started_at) VALUES (?,?,?,?,?,?,?,?,'active',?)`,
		id, task.ID, hostID, seat.ID, seat.Driver, b2i(!writes), task.Epoch, snapshot, t.now)
	if isUniqueViolation(err) {
		return "", t.conflict(task.ID, task.Project, who{surface: SurfaceHost, channel: hostID}, "slp.turn_start", contract.CodeSingleWriter, "the task already has an active write slot")
	}
	return id, err
}

func (t *tc) claimedTurn(task taskRow, seat seatRow, turnID, prompt, slot string, writes bool) (*contract.ClaimedTurn, error) {
	body, err := t.signalBody(task.ID)
	if err != nil {
		return nil, err
	}
	var title string
	if err := t.tx.QueryRowContext(t.ctx, `SELECT title FROM tasks WHERE task_id=?`, task.ID).Scan(&title); err != nil {
		return nil, err
	}
	return &contract.ClaimedTurn{TurnID: turnID, TaskID: task.ID, ProjectID: task.Project, TaskTitle: title, TaskBody: body, LeaseEpoch: task.Epoch, SeatID: seat.ID,
		ParentSeatID: seat.Parent, Role: seat.Role, Disposition: seat.Disposition, DriverID: seat.Driver, Model: seat.Model, NativeSessionID: seat.Session,
		Prompt: prompt, SlotID: slot, ReadOnly: !writes}, nil
}

func (t *tc) startPeerTurn(task taskRow, seat seatRow, u turnRow, hostID string) (*contract.ClaimedTurn, error) {
	writes := seat.Disposition.Writes()
	snapshot := ""
	if !writes {
		// A read-only Peer reads the candidate as it stands; pinning the slot to it
		// lets the seat's review verdict be recorded against that exact commit.
		var err error
		if snapshot, err = t.currentCandidate(task.ID); err != nil {
			return nil, err
		}
	}
	slot, err := t.takeSlot(task, seat, hostID, writes, snapshot)
	if err != nil {
		return nil, err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE seat_turns SET state='running', host_id=?, lease_epoch=?, slot_id=?, started_at=? WHERE turn_id=?`, hostID, task.Epoch, slot, t.now, u.ID); err != nil {
		return nil, err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE task_seats SET status='running', host_id=?, updated_at=? WHERE seat_id=?`, hostID, t.now, seat.ID); err != nil {
		return nil, err
	}
	if _, err := t.event(task.ID, task.Project, "slp.turn_started", fmt.Sprintf("Turn %s of %s seat %s started on host %s (slot %s)", u.ID, seat.Disposition, seat.ID, hostID, slot),
		who{surface: SurfaceHost, channel: hostID}, "ok", map[string]any{"turnId": u.ID, "seatId": seat.ID, "slotId": slot, "readOnly": !writes, "leaseEpoch": task.Epoch}); err != nil {
		return nil, err
	}
	return t.claimedTurn(task, seat, u.ID, u.Prompt, slot, writes)
}

func (t *tc) startLeadTurn(task taskRow, intentID, reason, hostID string) (*contract.ClaimedTurn, error) {
	seat, err := t.ensureLeadSeat(task)
	if err != nil {
		return nil, err
	}
	slot, err := t.takeSlot(task, seat, hostID, false, "")
	if err != nil {
		return nil, err
	}
	turnID := newID("turn_")
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO seat_turns(turn_id, task_id, seat_id, role, host_id, lease_epoch, state, prompt, slot_id, queued_at, started_at) VALUES (?,?,?,?,?,?,'running',?,?,?,?)`,
		turnID, task.ID, seat.ID, "lead", hostID, task.Epoch, "wake: "+reason, slot, t.now, t.now); err != nil {
		return nil, err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE task_seats SET status='running', host_id=?, updated_at=? WHERE seat_id=?`, hostID, t.now, seat.ID); err != nil {
		return nil, err
	}
	// The wake is consumed, and the outcomes it carries are handed over, in the
	// same transaction that created the turn.
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE lead_wake_intents SET state='consumed', consumed_turn_id=?, resolved_at=? WHERE intent_id=? AND state='pending'`, turnID, t.now, intentID); err != nil {
		return nil, err
	}
	handbacks, err := t.takeHandbacks(task.ID, turnID)
	if err != nil {
		return nil, err
	}
	cap, err := t.issueLeadCapability(task, seat, turnID)
	if err != nil {
		return nil, err
	}
	if _, err := t.event(task.ID, task.Project, "slp.turn_started", fmt.Sprintf("Lead turn %s started on host %s (%s; %d handback(s))", turnID, hostID, reason, len(handbacks)),
		who{surface: SurfaceHost, channel: hostID}, "ok", map[string]any{"turnId": turnID, "seatId": seat.ID, "slotId": slot, "readOnly": true, "leaseEpoch": task.Epoch, "wakeReason": reason, "handbacks": len(handbacks)}); err != nil {
		return nil, err
	}
	ct, err := t.claimedTurn(task, seat, turnID, "wake: "+reason, slot, false)
	if err != nil {
		return nil, err
	}
	ct.LeadCapability, ct.Handbacks, ct.WakeReason = cap, handbacks, reason
	return ct, nil
}

// takeHandbacks marks every unconsumed outcome of the task as handed to Lead
// turn leadTurnID and returns them, oldest first.
func (t *tc) takeHandbacks(taskID, leadTurnID string) ([]contract.Handback, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT u.turn_id, u.seat_id, s.disposition, u.state, u.result_kind, u.handback_summary, u.candidate_sha
		FROM seat_turns u JOIN task_seats s ON s.seat_id=u.seat_id
		WHERE u.task_id=? AND u.role='peer' AND u.state IN ('completed','failed','interrupted') AND u.consumed_by_turn_id IS NULL ORDER BY u.ended_at, u.rowid`, taskID)
	if err != nil {
		return nil, err
	}
	out := []contract.Handback{}
	for rows.Next() {
		var h contract.Handback
		var disp, state, kind string
		if err := rows.Scan(&h.TurnID, &h.SeatID, &disp, &state, &kind, &h.HandbackSummary, &h.CandidateSHA); err != nil {
			rows.Close()
			return nil, err
		}
		h.Disposition, h.State, h.ResultKind = contract.SeatDisposition(disp), contract.TurnState(state), contract.TurnResultKind(kind)
		out = append(out, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE seat_turns SET consumed_by_turn_id=? WHERE task_id=? AND role='peer' AND state IN ('completed','failed','interrupted') AND consumed_by_turn_id IS NULL`, leadTurnID, taskID); err != nil {
		return nil, err
	}
	ops, err := t.tx.QueryContext(t.ctx, `SELECT op_id, kind, candidate_sha, state, summary FROM slp_candidate_ops WHERE task_id=? AND kind='verify' AND state IN ('passed','failed','stale') AND consumed_by_turn_id IS NULL ORDER BY updated_at, rowid`, taskID)
	if err != nil {
		return nil, err
	}
	for ops.Next() {
		var v contract.CandidateOpView
		if err := ops.Scan(&v.RequestID, &v.Kind, &v.CandidateSHA, &v.State, &v.Summary); err != nil {
			ops.Close()
			return nil, err
		}
		out = append(out, contract.Handback{Verification: &v})
	}
	ops.Close()
	if err := ops.Err(); err != nil {
		return nil, err
	}
	_, err = t.tx.ExecContext(t.ctx, `UPDATE slp_candidate_ops SET consumed_by_turn_id=? WHERE task_id=? AND kind='verify' AND state IN ('passed','failed','stale') AND consumed_by_turn_id IS NULL`, leadTurnID, taskID)
	return out, err
}

// CompleteHostTurn records that a turn finished: its handback (summary, native
// session, optional candidate commit), the slot it held released, its Lead
// capability revoked, and - in the same transaction - a durable wake intent for
// the Lead if this made the Lead's next turn due.
func (e *Engine) CompleteHostTurn(ctx context.Context, hostID, turnID string, req contract.CompleteTurnRequest) (contract.TurnAck, error) {
	if req.CandidateSHA != "" && !contract.ValidCandidateSHA(req.CandidateSHA) {
		return contract.TurnAck{}, invalid("bad_candidate_sha", "candidateSha must be 7-64 lowercase hex characters")
	}
	if err := checkTurnReport(req.HandbackSummary, req.NativeSessionID); err != nil {
		return contract.TurnAck{}, err
	}
	return e.endHostTurn(ctx, hostID, turnID, req.LeaseEpoch, false, req.HandbackSummary, req.CandidateSHA, req.NativeSessionID)
}

// FailHostTurn records that a turn could not finish. It ends like a completion
// (slot released, capability revoked, Lead woken to decide) but as 'failed'.
func (e *Engine) FailHostTurn(ctx context.Context, hostID, turnID string, req contract.FailTurnRequest) (contract.TurnAck, error) {
	if err := checkTurnReport(req.Summary, req.NativeSessionID); err != nil {
		return contract.TurnAck{}, err
	}
	return e.endHostTurn(ctx, hostID, turnID, req.LeaseEpoch, true, req.Summary, "", req.NativeSessionID)
}

func (e *Engine) endHostTurn(ctx context.Context, hostID, turnID string, epoch int, failed bool, summary, candidate, session string) (contract.TurnAck, error) {
	ack := contract.TurnAck{TurnID: turnID}
	if hostID == "" || turnID == "" || epoch <= 0 {
		return ack, invalid("missing_fields", "hostId, turnId and a positive leaseEpoch are required")
	}
	action := "slp.turn_complete"
	if failed {
		action = "slp.turn_fail"
	}
	err := e.run(ctx, func(t *tc) error {
		u, err := t.loadTurn(turnID)
		if err != nil {
			return err
		}
		task, err := t.loadTask(u.TaskID)
		if err != nil {
			return err
		}
		w := who{surface: SurfaceHost, channel: hostID}
		if u.Host != hostID {
			return t.deny(task.ID, task.Project, w, action, "turn_not_owned", fmt.Sprintf("host %s did not start turn %s", hostID, turnID))
		}
		if err := t.requireFence(task, hostID, epoch, action, false); err != nil {
			return err
		}
		switch {
		case u.State != contract.TurnRunning:
			return t.conflict(task.ID, task.Project, w, action, contract.CodeStaleTurn, fmt.Sprintf("turn %s is %s, not running", turnID, u.State))
		case u.Epoch != epoch:
			return t.conflict(task.ID, task.Project, w, action, "fence_stale_epoch", fmt.Sprintf("turn %s ran at lease epoch %d, not %d", turnID, u.Epoch, epoch))
		}
		seat, err := t.loadSeat(u.SeatID)
		if err != nil {
			return err
		}
		if candidate != "" && !seat.Disposition.Writes() {
			return invalid("candidate_not_allowed", "only an Engineer seat hands back a candidate commit")
		}
		state, kind := contract.TurnCompleted, contract.ResultHandback
		switch {
		case failed:
			state, kind = contract.TurnFailed, contract.ResultFailed
		case u.Role == "lead":
			kind = contract.ResultLeadExit
		case candidate != "":
			kind = contract.ResultCandidate
		}
		if err := t.endTurnRows(u, state, kind, summary, candidate, session); err != nil {
			return err
		}
		reason := "handback"
		if u.Role == "lead" {
			reason = "lead_exit"
		}
		if ack.WakeQueued, err = t.tryWakeLead(task.ID, reason); err != nil {
			return err
		}
		ack.State = state
		if _, err := t.event(task.ID, task.Project, "slp.turn_"+string(state), fmt.Sprintf("Turn %s of seat %s %s (%s)", turnID, u.SeatID, state, boundLine(summary)), w, "ok",
			map[string]any{"turnId": turnID, "seatId": u.SeatID, "resultKind": kind, "candidateSha": candidate, "leaseEpoch": epoch, "wakeQueued": ack.WakeQueued}); err != nil {
			return err
		}
		_, err = t.schedule() // the slot just released may let a queued task run
		return err
	})
	return ack, err
}

// ---- verification and delivery of the candidate ----------------------------------

// ClaimHostVerify hands the host the next verification request of a task it is
// home to, or nil. The request names only a task, an epoch and a commit: the
// command the host runs is the host's own.
func (e *Engine) ClaimHostVerify(ctx context.Context, hostID string) (*contract.ClaimedCandidateOp, error) {
	if hostID == "" {
		return nil, invalid("missing_fields", "hostId is required")
	}
	var out *contract.ClaimedCandidateOp
	err := e.run(ctx, func(t *tc) error {
		out = nil
		h, err := t.readLiveHost(hostID)
		if err != nil {
			return err
		}
		if h.Status != "online" {
			return nil
		}
		can, err := t.hostRunsKind(hostID, contract.RunnerSLP)
		if err != nil || !can {
			return err
		}
		var c contract.ClaimedCandidateOp
		err = t.tx.QueryRowContext(t.ctx, `SELECT o.op_id, o.task_id, k.project_id, o.lease_epoch, o.candidate_sha FROM slp_candidate_ops o JOIN tasks k ON k.task_id=o.task_id
			WHERE o.kind='verify' AND o.state='requested' AND o.lease_epoch=k.lease_epoch AND `+squadTaskFilter+` ORDER BY o.created_at, o.rowid LIMIT 1`, hostID).
			Scan(&c.RequestID, &c.TaskID, &c.ProjectID, &c.LeaseEpoch, &c.CandidateSHA)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE slp_candidate_ops SET state='claimed', updated_at=? WHERE op_id=?`, t.now, c.RequestID); err != nil {
			return err
		}
		if _, err := t.event(c.TaskID, c.ProjectID, "slp.verify_claimed", fmt.Sprintf("Host %s claimed verification of candidate %s", hostID, shortSHA(c.CandidateSHA)),
			who{surface: SurfaceHost, channel: hostID}, "ok", map[string]any{"requestId": c.RequestID, "candidateSha": c.CandidateSHA, "leaseEpoch": c.LeaseEpoch}); err != nil {
			return err
		}
		out = &c
		return nil
	})
	return out, err
}

type candidateOp struct {
	id, task, kind, sha, state string
	epoch                      int
}

func (t *tc) loadCandidateOp(id string) (candidateOp, error) {
	var o candidateOp
	err := t.tx.QueryRowContext(t.ctx, `SELECT op_id, task_id, kind, candidate_sha, state, lease_epoch FROM slp_candidate_ops WHERE op_id=?`, id).Scan(&o.id, &o.task, &o.kind, &o.sha, &o.state, &o.epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return o, notFound("unknown_request", "request %q does not exist", id)
	}
	return o, err
}

// RecordHostVerifyResult records the outcome of a verification the host ran. A
// result is accepted only for the exact candidate the request named and only
// while that is still the task's candidate: a candidate that changed after the
// request makes the request stale and the result is refused. A passing result is
// stored as the task's completion fact (the evidence floor applies as ever); a
// failing one counts as a failed cycle. Either way the Lead is woken once.
func (e *Engine) RecordHostVerifyResult(ctx context.Context, hostID, requestID string, req contract.VerifyResultRequest) (contract.VerifyResultResponse, error) {
	resp := contract.VerifyResultResponse{RequestID: requestID}
	if hostID == "" || requestID == "" || req.LeaseEpoch <= 0 {
		return resp, invalid("missing_fields", "hostId, requestId and a positive leaseEpoch are required")
	}
	if err := checkText("summary", req.Summary); err != nil {
		return resp, err
	}
	pass := req.Facts.VerifyExitCode == 0
	if pass {
		if err := validateCompletionFacts(req.Facts); err != nil {
			return resp, err
		}
	} else if strings.TrimSpace(req.Facts.CommitSHA) == "" || len(req.Facts.CommitSHA) > 64 {
		return resp, invalid("missing_commit_sha", "commitSha is required")
	}
	const action = "slp.verify_result"
	err := e.run(ctx, func(t *tc) error {
		op, err := t.loadCandidateOp(requestID)
		if err != nil {
			return err
		}
		if op.kind != "verify" {
			return invalid("not_a_verification", "request %s is a %s request", requestID, op.kind)
		}
		task, err := t.loadTask(op.task)
		if err != nil {
			return err
		}
		w := who{surface: SurfaceHost, channel: hostID}
		if err := t.requireFence(task, hostID, req.LeaseEpoch, action, false); err != nil {
			return err
		}
		if task.RunnerKind != contract.RunnerSLP {
			return t.conflict(task.ID, task.Project, w, action, contract.CodeRunnerKind, "the task does not run as a squad")
		}
		if op.state != "claimed" || op.epoch != req.LeaseEpoch {
			return t.conflict(task.ID, task.Project, w, action, "request_not_claimed", fmt.Sprintf("request %s is %s at lease epoch %d", requestID, op.state, op.epoch))
		}
		cand, err := t.currentCandidate(task.ID)
		if err != nil {
			return err
		}
		if cand != op.sha {
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE slp_candidate_ops SET state='stale', summary='the candidate changed after the request', updated_at=? WHERE op_id=?`, t.now, op.id); err != nil {
				return err
			}
			if _, err := t.tryWakeLead(task.ID, "verify_result"); err != nil {
				return err
			}
			return t.conflict(task.ID, task.Project, w, action, contract.CodeCandidateModified,
				fmt.Sprintf("the candidate is now %s, not the requested %s: the verification is stale", shortSHA(cand), shortSHA(op.sha)))
		}
		if req.Facts.CommitSHA != op.sha {
			return t.deny(task.ID, task.Project, w, action, "fact_commit_mismatch", fmt.Sprintf("the result is for %s, the request for %s", shortSHA(req.Facts.CommitSHA), shortSHA(op.sha)))
		}
		state, summary := "passed", ""
		if pass {
			if _, err := t.recordFacts(task, hostID, req.LeaseEpoch, req.Facts); err != nil {
				return err
			}
		} else {
			state, summary = "failed", boundLine(req.Summary)
			if _, _, err := t.recordCycle(task, "verify", "verify_failed", summary, w); err != nil {
				return err
			}
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE slp_candidate_ops SET state=?, summary=?, updated_at=? WHERE op_id=?`, state, summary, t.now, op.id); err != nil {
			return err
		}
		resp.State = state
		if _, err := t.event(task.ID, task.Project, "slp.verify_"+state, fmt.Sprintf("Verification of candidate %s %s", shortSHA(op.sha), state), w, "ok",
			map[string]any{"requestId": op.id, "candidateSha": op.sha, "leaseEpoch": req.LeaseEpoch}); err != nil {
			return err
		}
		// recordCycle may have escalated and parked the task; the wake then waits for
		// the task to be placed again (tryWakeLead re-checks that the task is active).
		resp.WakeQueued, err = t.tryWakeLead(task.ID, "verify_result")
		return err
	})
	return resp, err
}

// BeginHostDelivery records that the host is delivering the verified candidate.
// It is refused unless the candidate is exactly the task's latest verified
// commit and nothing is changing or verifying it; while the claim is live no
// Engineer turn starts.
func (e *Engine) BeginHostDelivery(ctx context.Context, hostID string, req contract.BeginDeliveryRequest) (contract.BeginDeliveryResponse, error) {
	var out contract.BeginDeliveryResponse
	if hostID == "" || req.TaskID == "" || req.LeaseEpoch <= 0 || !contract.ValidCandidateSHA(req.CandidateSHA) {
		return out, invalid("missing_fields", "hostId, taskId, a positive leaseEpoch and a candidateSha are required")
	}
	const action = "slp.delivery_begin"
	err := e.run(ctx, func(t *tc) error {
		task, err := e.fencedTask(t, hostID, req.TaskID, req.LeaseEpoch, action, false)
		if err != nil {
			return err
		}
		w := who{surface: SurfaceHost, channel: hostID}
		if task.RunnerKind != contract.RunnerSLP {
			return t.conflict(task.ID, task.Project, w, action, contract.CodeRunnerKind, "the task does not run as a squad")
		}
		if err := t.requireCandidateStable(task, req.CandidateSHA, w, action); err != nil {
			return err
		}
		commit, _, ok, err := t.latestFact(task.ID, req.LeaseEpoch)
		if err != nil {
			return err
		}
		if !ok || commit != req.CandidateSHA {
			return t.conflict(task.ID, task.Project, w, action, CodeFactsRequired, "the candidate has no passing verification at this lease epoch")
		}
		if why, err := t.candidateBusy(task.ID); err != nil {
			return err
		} else if why != "" {
			return t.conflict(task.ID, task.Project, w, action, contract.CodeCandidateBusy, "the candidate cannot be delivered now: "+why)
		}
		out.RequestID = newID("dreq_")
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO slp_candidate_ops(op_id, task_id, kind, lease_epoch, candidate_sha, state, created_at, updated_at) VALUES (?,?,'delivery',?,?,'claimed',?,?)`,
			out.RequestID, task.ID, req.LeaseEpoch, req.CandidateSHA, t.now, t.now); err != nil {
			return err
		}
		_, err = t.event(task.ID, task.Project, "slp.delivery_begun", fmt.Sprintf("Delivery of candidate %s begun on host %s", shortSHA(req.CandidateSHA), hostID), w, "ok",
			map[string]any{"requestId": out.RequestID, "candidateSha": req.CandidateSHA, "leaseEpoch": req.LeaseEpoch})
		return err
	})
	return out, err
}

// AbortHostDelivery releases a delivery claim that did not complete.
func (e *Engine) AbortHostDelivery(ctx context.Context, hostID string, req contract.AbortDeliveryRequest) error {
	if hostID == "" || req.TaskID == "" || req.LeaseEpoch <= 0 {
		return invalid("missing_fields", "hostId, taskId and a positive leaseEpoch are required")
	}
	return e.run(ctx, func(t *tc) error {
		task, err := e.fencedTask(t, hostID, req.TaskID, req.LeaseEpoch, "slp.delivery_abort", false)
		if err != nil {
			return err
		}
		res, err := t.tx.ExecContext(t.ctx, `UPDATE slp_candidate_ops SET state='failed', summary='delivery aborted by the host', updated_at=? WHERE task_id=? AND kind='delivery' AND state IN ('requested','claimed')`, t.now, task.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			_, err = t.event(task.ID, task.Project, "slp.delivery_aborted", "Delivery claim released", who{surface: SurfaceHost, channel: hostID}, "ok", map[string]any{"leaseEpoch": req.LeaseEpoch})
		}
		return err
	})
}

// requireDeliverable is the squad gate of CompleteTaskWithDelivery: the commit
// the task would be accepted at must still be the squad's candidate, the delivery
// (when it names a commit) must be of that commit, and nothing may be verifying
// or changing it. A candidate modified after its verification is refused.
func (t *tc) requireDeliverable(task taskRow, verified string, d *contract.Delivery, w who) error {
	const action = "task.complete"
	cand, err := t.currentCandidate(task.ID)
	if err != nil {
		return err
	}
	switch {
	case cand != verified:
		return t.conflict(task.ID, task.Project, w, action, contract.CodeCandidateModified,
			fmt.Sprintf("the candidate is %s but the verified commit is %s: the candidate was modified after verification", shortSHA(cand), shortSHA(verified)))
	case d != nil && d.CommitSHA != "" && d.CommitSHA != verified:
		return t.conflict(task.ID, task.Project, w, action, contract.CodeCandidateModified,
			fmt.Sprintf("delivery names commit %s, not the verified candidate %s", shortSHA(d.CommitSHA), shortSHA(verified)))
	}
	for _, q := range []string{
		`SELECT COUNT(*) FROM slp_candidate_ops WHERE task_id=? AND kind='verify' AND state IN ('requested','claimed')`,
		`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND read_only=0 AND state='active'`,
	} {
		n, err := t.count(q, task.ID)
		if err != nil {
			return err
		}
		if n > 0 {
			return t.conflict(task.ID, task.Project, w, action, contract.CodeCandidateBusy, "the candidate is being verified or changed: it cannot be delivered now")
		}
	}
	return nil
}

// finishSquad closes a squad when its task is done: the delivery claim is
// satisfied, queued turns are dropped (nothing will run them) and the seats are
// archived. Running turns were already interrupted by releaseSlots.
func (t *tc) finishSquad(task taskRow) error {
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE slp_candidate_ops SET state='passed', updated_at=? WHERE task_id=? AND kind='delivery' AND state IN ('requested','claimed')`, t.now, task.ID); err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE seat_turns SET state='interrupted', result_kind='interrupted', handback_summary='task completed', ended_at=? WHERE task_id=? AND state='queued'`, t.now, task.ID); err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE lead_wake_intents SET state='void', resolved_at=? WHERE task_id=? AND state='pending'`, t.now, task.ID); err != nil {
		return err
	}
	if err := t.revokeLeadCapabilities(task.ID, "task_done"); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(t.ctx, `UPDATE task_seats SET status='archived', archived_at=?, updated_at=? WHERE task_id=? AND archived_at IS NULL`, t.now, t.now, task.ID)
	return err
}
