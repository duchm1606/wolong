package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/duchoang/wolong/internal/contract"
)

type decisionRow struct {
	ID, TaskID, ProjectID string
	Escalation            contract.EscalationKind
	Tier                  contract.AuthorityTier
	Purpose, Status       string
	Revision              int
	ExpiresAt             sql.NullInt64
	ClosedChoice          sql.NullString
	ClosedPrincipal       sql.NullString
	ClosedChannel         sql.NullString
	SupersededBy          sql.NullString
}

type revisionRow struct {
	Summary  string
	Evidence []string
	Choices  []contract.Choice
	Default  string
	Cost     string
}

func (t *tc) loadDecision(id string) (decisionRow, error) {
	var d decisionRow
	var esc, tier string
	err := t.tx.QueryRowContext(t.ctx, `SELECT decision_id, task_id, project_id, escalation_kind, authority_tier, purpose, status, revision, expires_at,
		closed_choice_id, closed_principal_id, closed_channel, superseded_by_decision_id FROM decisions WHERE decision_id=?`, id).
		Scan(&d.ID, &d.TaskID, &d.ProjectID, &esc, &tier, &d.Purpose, &d.Status, &d.Revision, &d.ExpiresAt, &d.ClosedChoice, &d.ClosedPrincipal, &d.ClosedChannel, &d.SupersededBy)
	if errors.Is(err, sql.ErrNoRows) {
		return d, notFound("unknown_decision", "decision %q does not exist", id)
	}
	d.Escalation, d.Tier = contract.EscalationKind(esc), contract.AuthorityTier(tier)
	return d, err
}

func (t *tc) loadRevision(id string, rev int) (revisionRow, error) {
	var r revisionRow
	var ev, ch string
	err := t.tx.QueryRowContext(t.ctx, `SELECT summary, evidence, choices, default_choice_id, cost_of_waiting FROM decision_revisions WHERE decision_id=? AND revision=?`, id, rev).
		Scan(&r.Summary, &ev, &ch, &r.Default, &r.Cost)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal([]byte(ev), &r.Evidence); err != nil {
		return r, err
	}
	return r, json.Unmarshal([]byte(ch), &r.Choices)
}

// decisionSpec is everything needed to open a decision (revision 1).
type decisionSpec struct {
	TaskID, ProjectID string
	Escalation        contract.EscalationKind
	Tier              contract.AuthorityTier
	Purpose           string
	Summary           string
	Evidence          []string
	Choices           []contract.Choice
	DefaultChoiceID   string
	CostOfWaiting     string
	Supersedes        string
}

func validatePacket(esc contract.EscalationKind, summary string, evidence []string, choices []contract.Choice, def, cost string) error {
	if strings.TrimSpace(summary) == "" {
		return invalid("missing_summary", "a decision needs one answerable question")
	}
	if len(evidence) == 0 {
		return invalid("missing_evidence", "a decision must cite observed evidence")
	}
	if len(choices) < 2 {
		return invalid("too_few_choices", "a decision needs at least two structured choices")
	}
	if esc == contract.EscalationNeedsDecision {
		if def == "" {
			return invalid("missing_default_choice", "a needs_decision packet must name a defaultChoiceId (it is never auto-applied)")
		}
		if strings.TrimSpace(cost) == "" {
			return invalid("missing_cost_of_waiting", "a needs_decision packet must state costOfWaiting")
		}
	}
	seen := map[string]bool{}
	found := def == ""
	for _, c := range choices {
		if c.ChoiceID == "" || seen[c.ChoiceID] {
			return invalid("bad_choice_id", "choiceId must be non-empty and unique")
		}
		seen[c.ChoiceID] = true
		if c.ChoiceID == def {
			found = true
		}
	}
	if !found {
		return invalid("bad_default_choice", "defaultChoiceId %q is not an offered choice", def)
	}
	return nil
}

// openDecision writes the decision, its first revision, the task parking
// and the outbox deliveries in the caller's transaction.
func (t *tc) openDecision(d decisionSpec, w who) (string, error) {
	if !d.Tier.Valid() {
		return "", invalid("bad_tier", "authorityTier %q is not valid", d.Tier)
	}
	if d.Escalation != contract.EscalationNeedsDecision && d.Escalation != contract.EscalationBlocked {
		return "", invalid("bad_escalation", "escalationKind %q is not valid", d.Escalation)
	}
	if err := validatePacket(d.Escalation, d.Summary, d.Evidence, d.Choices, d.DefaultChoiceID, d.CostOfWaiting); err != nil {
		return "", err
	}
	if d.Purpose == "" {
		d.Purpose = "generic"
	}
	id := newID("dec_")
	expires := t.now + t.e.ttl.Milliseconds()
	var sup any
	if d.Supersedes != "" {
		sup = d.Supersedes
	}
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO decisions(decision_id, task_id, project_id, escalation_kind, authority_tier, purpose, status, revision, created_at, expires_at, supersedes_decision_id)
		VALUES (?,?,?,?,?,?, 'open', 1, ?,?,?)`, id, d.TaskID, d.ProjectID, string(d.Escalation), string(d.Tier), d.Purpose, t.now, expires, sup); err != nil {
		return "", err
	}
	if err := t.insertRevision(id, 1, d.Summary, d.Evidence, d.Choices, d.DefaultChoiceID, d.CostOfWaiting); err != nil {
		return "", err
	}
	status := "parked_needs_decision"
	if d.Escalation == contract.EscalationBlocked {
		status = "parked_blocked"
	}
	if err := t.park(d.TaskID, status, w); err != nil {
		return "", err
	}
	if _, err := t.event(d.TaskID, d.ProjectID, "decision.opened", fmt.Sprintf("Opened %s", id), w, "ok",
		map[string]any{"decisionId": id, "tier": d.Tier, "purpose": d.Purpose}); err != nil {
		return "", err
	}
	if err := t.enqueueDeliveries(id, 1, d.ProjectID, d.TaskID, d.Escalation, d.Tier, expires, false); err != nil {
		return "", err
	}
	if err := t.enqueueStatusCard(d.TaskID); err != nil {
		return "", err
	}
	// The slot this task just yielded may let a queued task run.
	if _, err := t.schedule(); err != nil {
		return "", err
	}
	return id, nil
}

// park moves a task into a decision-parked status. Entering PARKED releases
// every active seat slot at once and takes the task out of the scheduling
// queue; ownership (home host, lease epoch) is retained. A task frozen by a
// partition stays frozen_partition (the park is recorded in frozen_from_status
// so reconnection restores it), and an ARCHIVED task is rehydrated first: a
// new decision means the work is live again.
func (t *tc) park(taskID, status string, w who) error {
	task, err := t.loadTask(taskID)
	if err != nil {
		return err
	}
	switch task.Tier {
	case "PURGED":
		return t.conflict(taskID, task.Project, w, "decision.open", "task_purged", "the task was purged")
	case "ARCHIVED":
		if err := t.rehydrate(task, w, "decision_opened"); err != nil {
			return err
		}
	}
	if _, err := t.releaseSlots(taskID); err != nil {
		return err
	}
	if task.Status == "frozen_partition" {
		_, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET frozen_from_status=?, updated_at=? WHERE task_id=?`, status, t.now, taskID)
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `UPDATE tasks SET status=?, lifecycle_tier='PARKED', waiting_reason='', queued_at=NULL, archive_grace_until=NULL, updated_at=? WHERE task_id=?`, status, t.now, taskID)
	return err
}

func (t *tc) insertRevision(id string, rev int, summary string, evidence []string, choices []contract.Choice, def, cost string) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO decision_revisions(decision_id, revision, summary, evidence, choices, default_choice_id, cost_of_waiting, created_at) VALUES (?,?,?,?,?,?,?,?)`,
		id, rev, summary, mustJSON(evidence), mustJSON(choices), def, cost, t.now)
	return err
}

// enqueueDeliveries writes DecisionDelivery intents for the project's
// primary channel and mirror channels. No primary channel raises an alert.
func (t *tc) enqueueDeliveries(decisionID string, rev int, projectID, taskID string, esc contract.EscalationKind, tier contract.AuthorityTier, expires int64, retry bool) error {
	r, err := t.loadRevision(decisionID, rev)
	if err != nil {
		return err
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT connection_id, external_tenant_id, target_channel_id, target_thread_id, primary_decision_channel FROM connections
		WHERE project_id=? AND enabled=1 AND (primary_decision_channel=1 OR mirror_decision_status=1) ORDER BY connection_id`, projectID)
	if err != nil {
		return err
	}
	var targets []deliveryTarget
	for rows.Next() {
		var tg deliveryTarget
		var p int
		if err := rows.Scan(&tg.conn, &tg.tenant, &tg.channel, &tg.thread, &p); err != nil {
			rows.Close()
			return err
		}
		tg.primary = p == 1
		targets = append(targets, tg)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	m := decisionMeta{ID: decisionID, TaskID: taskID, Rev: rev, Esc: esc, Tier: tier, Expires: expires}
	hasPrimary := false
	for _, tg := range targets {
		role, key := contract.RoleMirror, fmt.Sprintf("del_%s_r%d_mirror_%s", decisionID, rev, tg.conn)
		if tg.primary {
			role, key, hasPrimary = contract.RolePrimary, fmt.Sprintf("del_%s_r%d_primary", decisionID, rev), true
		}
		// The destination is the connection's explicit target channel/thread, or
		// its bound external tenant when none is configured.
		intent := t.deliveryIntent(m, r, role, key, tg, retry)
		if _, err := t.insertOutbox(key, tg.conn, intent.IntentType, role, &decisionID, &rev, taskID, intent, false); err != nil {
			return err
		}
	}
	if !hasPrimary {
		return t.alert(projectID, "warn", "no_primary_channel", decisionID, fmt.Sprintf("%s has no primary decision channel; it cannot be delivered", decisionID))
	}
	return nil
}

// ---- Operator-side authorization --------------------------------------------

// authorizeTier verifies, against the ledger, that the caller may rule on a
// decision tier in a project. allowedActions in any view is only a hint:
// this runs on every write. A failure is recorded as a denial event.
func (t *tc) authorizeTier(c Caller, projectID, taskID string, tier contract.AuthorityTier, action string) (who, error) {
	w := who{principalID: c.PrincipalID, surface: SurfaceOperatorAPI, channel: SurfaceOperatorAPI}
	p, ok, err := t.loadPrincipal(c.PrincipalID)
	if err != nil {
		return w, err
	}
	if !ok {
		return w, t.deny(taskID, projectID, w, action, "unknown_principal", "principal is not known to the ledger")
	}
	w.kind = p.Kind
	granted, err := t.grants(p.ID, projectID, tier)
	if err != nil {
		return w, err
	}
	if !granted {
		return w, t.deny(taskID, projectID, w, action, "no_authority", fmt.Sprintf("principal has no %s authority in project %s", tier, projectID))
	}
	if tier.HumanOnly() && p.Kind != contract.PrincipalHuman {
		return w, t.deny(taskID, projectID, w, action, "human_principal_required", fmt.Sprintf("%s requires a human principal; caller is %s", tier, p.Kind))
	}
	return w, nil
}

// authorizeProject only requires that the principal holds some grant in the project.
func (t *tc) authorizeProject(c Caller, projectID, taskID, action string) (who, error) {
	w := who{principalID: c.PrincipalID, surface: SurfaceOperatorAPI, channel: SurfaceOperatorAPI}
	p, ok, err := t.loadPrincipal(c.PrincipalID)
	if err != nil {
		return w, err
	}
	if !ok {
		return w, t.deny(taskID, projectID, w, action, "unknown_principal", "principal is not known to the ledger")
	}
	w.kind = p.Kind
	var n int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM principal_grants WHERE principal_id=? AND project_id=?`, p.ID, projectID).Scan(&n); err != nil {
		return w, err
	}
	if n == 0 {
		return w, t.deny(taskID, projectID, w, action, "no_authority", fmt.Sprintf("principal has no authority in project %s", projectID))
	}
	return w, nil
}

// deny appends a denial audit event and returns an error that persists it.
func (t *tc) deny(taskID, projectID string, w who, action, code, msg string) error {
	if _, err := t.event(taskID, projectID, action+".denied", msg, w, "denied", map[string]any{"code": code}); err != nil {
		return err
	}
	return recorded(&Error{Kind: KindDenied, Code: code, Message: msg})
}

// conflict appends a conflict audit event and returns an error that persists it.
func (t *tc) conflict(taskID, projectID string, w who, action, code, msg string) error {
	if _, err := t.event(taskID, projectID, action+".conflict", msg, w, "conflict", map[string]any{"code": code}); err != nil {
		return err
	}
	return recorded(&Error{Kind: KindConflict, Code: code, Message: msg})
}

// ---- Open ----------------------------------------------------------------

// OpenDecisionRequest is a Lead-side request for a human ruling.
type OpenDecisionRequest struct {
	TaskID          string
	Escalation      contract.EscalationKind
	Tier            contract.AuthorityTier
	Summary         string
	Evidence        []string
	Choices         []contract.Choice
	DefaultChoiceID string
	CostOfWaiting   string
}

// DecisionRef names a decision revision.
type DecisionRef struct {
	DecisionID string
	Revision   int
	// Status is "open" or "closed". Only OpenHostDecision sets it: a replay of a
	// seat's request can land on a decision a human has already ruled, and the
	// caller must be able to tell that from a decision still waiting.
	Status string
}

// OpenDecision opens a needs_decision/blocked packet and parks the task.
func (e *Engine) OpenDecision(ctx context.Context, c Caller, r OpenDecisionRequest) (DecisionRef, error) {
	var ref DecisionRef
	err := e.run(ctx, func(t *tc) error {
		var project, status string
		err := t.tx.QueryRowContext(t.ctx, `SELECT project_id, status FROM tasks WHERE task_id=?`, r.TaskID).Scan(&project, &status)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound("unknown_task", "task %q does not exist", r.TaskID)
		}
		if err != nil {
			return err
		}
		w, err := t.authorizeProject(c, project, r.TaskID, "decision.open")
		if err != nil {
			return err
		}
		if status == "done" {
			return t.conflict(r.TaskID, project, w, "decision.open", "task_done", "task is done")
		}
		id, err := t.openDecision(decisionSpec{TaskID: r.TaskID, ProjectID: project, Escalation: r.Escalation, Tier: r.Tier, Summary: r.Summary,
			Evidence: r.Evidence, Choices: r.Choices, DefaultChoiceID: r.DefaultChoiceID, CostOfWaiting: r.CostOfWaiting}, w)
		ref = DecisionRef{DecisionID: id, Revision: 1}
		return err
	})
	return ref, err
}

// ---- Resolve --------------------------------------------------------------

// ResolveRequest is the Operator API structured closure.
type ResolveRequest struct {
	DecisionID               string
	ExpectedDecisionRevision int
	ChoiceID                 string
}

// ResolveResult reports a closure attempt.
type ResolveResult struct {
	// Outcome: "closed", "amendment_recorded", or "duplicate".
	Outcome    string
	DecisionID string
	Revision   int
	ChoiceID   string
	ClosedBy   string
	Channel    string
	// Reply is the text to send back to the replying surface when the
	// attempt lost the single-closure race ("Not applied: ...").
	Reply string
	// EventSeq is the ledger commit position of the closure.
	EventSeq int64
}

// ResolveDecision is the Operator API closure path. Everything below runs in
// one transaction, so exactly one concurrent caller can win.
func (e *Engine) ResolveDecision(ctx context.Context, c Caller, r ResolveRequest) (ResolveResult, error) {
	var res ResolveResult
	err := e.run(ctx, func(t *tc) error {
		d, err := t.loadDecision(r.DecisionID)
		if err != nil {
			return err
		}
		w, err := t.authorizeTier(c, d.ProjectID, d.TaskID, d.Tier, "decision.resolve")
		if err != nil {
			return err
		}
		if d.Status != "open" {
			return t.loser(d, w)
		}
		if r.ExpectedDecisionRevision != d.Revision {
			return t.conflict(d.TaskID, d.ProjectID, w, "decision.resolve", "stale_revision",
				fmt.Sprintf("expectedDecisionRevision %d is stale; current revision is %d", r.ExpectedDecisionRevision, d.Revision))
		}
		rev, err := t.loadRevision(d.ID, d.Revision)
		if err != nil {
			return err
		}
		if !hasChoice(rev.Choices, r.ChoiceID) {
			return recordedInvalid(t, d, w, "decision.resolve", "unknown_choice", fmt.Sprintf("choiceId %q is not offered by revision %d", r.ChoiceID, d.Revision))
		}
		res, err = t.closeDecision(d, r.ChoiceID, w)
		return err
	})
	var ee *Error
	if errors.As(err, &ee) && ee.Code == "decision_closed" {
		res.Reply = ee.Message
	}
	return res, err
}

func recordedInvalid(t *tc, d decisionRow, w who, action, code, msg string) error {
	if _, err := t.event(d.TaskID, d.ProjectID, action+".rejected", msg, w, "conflict", map[string]any{"code": code}); err != nil {
		return err
	}
	return recorded(invalid(code, "%s", msg))
}

func hasChoice(cs []contract.Choice, id string) bool {
	for _, c := range cs {
		if c.ChoiceID == id {
			return true
		}
	}
	return false
}

// loser records and returns the single-closure loser reply.
func (t *tc) loser(d decisionRow, w who) error {
	msg := fmt.Sprintf("Not applied: decision already closed as %s by %s via %s", d.ClosedChoice.String, d.ClosedPrincipal.String, d.ClosedChannel.String)
	if _, err := t.event(d.TaskID, d.ProjectID, "decision.reply_not_applied", msg, w, "conflict", map[string]any{"code": "decision_closed", "decisionId": d.ID}); err != nil {
		return err
	}
	return recorded(&Error{Kind: KindConflict, Code: "decision_closed", Message: msg})
}

// closeDecision is the one place a decision closes. The caller has already
// authorized the closer and validated the choice against the current revision.
func (t *tc) closeDecision(d decisionRow, choiceID string, w who) (ResolveResult, error) {
	if task, err := t.loadTask(d.TaskID); err != nil {
		return ResolveResult{}, err
	} else if task.Tier == "PURGED" {
		return ResolveResult{}, t.conflict(d.TaskID, d.ProjectID, w, "decision.resolve", "task_purged", "the task was purged; there is nothing left to resume")
	}
	seq, err := t.event(d.TaskID, d.ProjectID, "decision.closed", fmt.Sprintf("%s closed as %s by %s via %s", d.ID, choiceID, w.principalID, w.channel), w, "ok",
		map[string]any{"decisionId": d.ID, "revision": d.Revision, "choiceId": choiceID})
	if err != nil {
		return ResolveResult{}, err
	}
	r, err := t.tx.ExecContext(t.ctx, `UPDATE decisions SET status='closed', closed_choice_id=?, closed_principal_id=?, closed_channel=?, closed_at=?, closed_event_seq=?
		WHERE decision_id=? AND status='open'`, choiceID, w.principalID, w.channel, t.now, seq, d.ID)
	if err != nil {
		return ResolveResult{}, err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return ResolveResult{}, errors.New("core: decision closed concurrently inside one transaction")
	}
	if err := t.applyClosure(d, choiceID, w); err != nil {
		return ResolveResult{}, err
	}
	return ResolveResult{Outcome: "closed", DecisionID: d.ID, Revision: d.Revision, ChoiceID: choiceID, ClosedBy: w.principalID, Channel: w.channel, EventSeq: seq}, nil
}

// applyClosure applies the ledger effect of a ruling on the task.
func (t *tc) applyClosure(d decisionRow, choiceID string, w who) error {
	if d.Purpose == "start_gate" && choiceID == ChoiceGrantWrite {
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET write_authority=1, lease_epoch=lease_epoch+1, updated_at=? WHERE task_id=?`, t.now, d.TaskID); err != nil {
			return err
		}
		if _, err := t.event(d.TaskID, d.ProjectID, "lease.granted", fmt.Sprintf("Write lease granted by ruling of %s on %s", w.principalID, d.ID), w, "ok", map[string]any{"decisionId": d.ID}); err != nil {
			return err
		}
	}
	task, err := t.loadTask(d.TaskID)
	if err != nil {
		return err
	}
	if task.Tier == "ARCHIVED" {
		// Late reply: a valid ruling on an archived task rehydrates it.
		if err := t.rehydrate(task, w, "late_reply"); err != nil {
			return err
		}
	}
	if choiceID == ChoiceAbortTask {
		// An abort is final: it must never be settled back into the queue like
		// every other ruling.
		if err := t.abortTask(d, w); err != nil {
			return err
		}
		if err := t.enqueueMirrorClosed(d, choiceID, w); err != nil {
			return err
		}
		return t.enqueueStatusCard(d.TaskID)
	}
	var open int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM decisions WHERE task_id=? AND status='open'`, d.TaskID).Scan(&open); err != nil {
		return err
	}
	// An abort is final across every still-open decision: when the last of those
	// decisions later closes, it must neither settle the aborted task back into
	// the queue nor rewrite the frozen status it will be restored to.
	if open == 0 && task.WaitReason != WaitAbortedByHuman {
		switch task.Status {
		case "parked_needs_decision", "parked_blocked":
			if task.ArchiveClaimed.Valid {
				// A lifecycle sweep is checkpointing / tearing this task down right now. The
				// ruling is recorded, but the task is not reactivated underneath it: the
				// sweep re-verifies before it tears anything down, and applies this closure
				// itself (reactivateClosed) when it finishes or aborts.
				if _, err := t.event(d.TaskID, d.ProjectID, "task.reactivation_deferred", "Last open decision closed while an archive is in progress; the task resumes when the archive step finishes", w, "info", map[string]any{"decisionId": d.ID}); err != nil {
					return err
				}
				break
			}
			if _, err := t.settle(d.TaskID); err != nil {
				return err
			}
		case "frozen_partition":
			if task.FrozenFrom == "parked_needs_decision" || task.FrozenFrom == "parked_blocked" {
				if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET frozen_from_status='active', updated_at=? WHERE task_id=?`, t.now, d.TaskID); err != nil {
					return err
				}
			}
		}
	}
	// Same transaction as the closure: mirrors learn the decision is closed and
	// the origin's status card follows the task.
	if err := t.enqueueMirrorClosed(d, choiceID, w); err != nil {
		return err
	}
	return t.enqueueStatusCard(d.TaskID)
}

// WaitAbortedByHuman is the waiting reason of a task a human aborted.
const WaitAbortedByHuman = "aborted_by_human"

// abortTask applies an abort_task ruling: the task's lease ends, its slots are
// released and it is parked as parked_blocked / aborted_by_human, which is not
// runnable and is never settled back into the queue by a closure or an archive
// sweep. A human can still archive it and later unarchive/reopen it.
func (t *tc) abortTask(d decisionRow, w who) error {
	task, err := t.loadTask(d.TaskID)
	if err != nil {
		return err
	}
	if task.Status == "done" || task.Tier == "PURGED" {
		return nil
	}
	if task.Status == "frozen_partition" {
		// The freeze stays (the host may still be running the old Lead); the abort is
		// what the task is restored to when the host reconnects or is declared dead.
		if _, err := t.releaseSlots(task.ID); err != nil {
			return err
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET frozen_from_status='parked_blocked', waiting_reason=?, queued_at=NULL, updated_at=? WHERE task_id=?`, WaitAbortedByHuman, t.now, task.ID); err != nil {
			return err
		}
	} else {
		if err := t.endLease(task, "aborted"); err != nil {
			return err
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET status='parked_blocked', lifecycle_tier='PARKED', waiting_reason=?, queued_at=NULL, wait_deadline_at=NULL, updated_at=? WHERE task_id=?`, WaitAbortedByHuman, t.now, task.ID); err != nil {
			return err
		}
	}
	if _, err := t.event(task.ID, task.Project, "task.aborted", fmt.Sprintf("Task aborted by ruling of %s on %s; lease ended, slots released", w.principalID, d.ID), w, "ok",
		map[string]any{"decisionId": d.ID, "leaseEpoch": task.Epoch}); err != nil {
		return err
	}
	_, err = t.schedule()
	return err
}

// ---- Connector reply ------------------------------------------------------

func validateReply(r contract.DecisionReply) error {
	if r.SchemaVersion != contract.SchemaVersion || r.EnvelopeType != contract.EnvelopeDecisionReply {
		return invalid("bad_envelope", "expected %s schemaVersion %d", contract.EnvelopeDecisionReply, contract.SchemaVersion)
	}
	if r.ConnectionID == "" || r.SourceEventID == "" || r.DecisionID == "" {
		return invalid("missing_ids", "connectionId, sourceEventId and decisionId are required")
	}
	if err := parseTime("occurredAt", r.OccurredAt); err != nil {
		return err
	}
	switch r.ReplyMode {
	case contract.ReplyStructuredChoice:
		if r.ChoiceID == nil || *r.ChoiceID == "" {
			return invalid("missing_choice", "structured_choice requires choiceId")
		}
		if r.DeliveryKey == "" {
			return invalid("missing_delivery_key", "structured_choice requires the prompt's deliveryKey")
		}
	case contract.ReplyFreeText:
		if r.ChoiceID != nil {
			return invalid("free_text_with_choice", "free_text must carry choiceId null: connectors never infer approval from text")
		}
		if r.UntrustedText == nil {
			return invalid("missing_text", "free_text requires untrustedText")
		}
		return checkText("untrustedText", *r.UntrustedText)
	default:
		return invalid("bad_reply_mode", "replyMode %q is not valid", r.ReplyMode)
	}
	return nil
}

// matchBareChoice deterministically maps bare exact text to one offered
// choice: the 1-based ordinal ("2") or the choiceId, nothing more. Any extra
// word, condition or punctuation does not match, and an ambiguous token
// (an ordinal that is also another choice's id) matches nothing.
func matchBareChoice(text string, choices []contract.Choice) (string, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", false
	}
	hits := map[string]bool{}
	for i, c := range choices {
		if text == strconv.Itoa(i+1) || strings.EqualFold(text, c.ChoiceID) {
			hits[c.ChoiceID] = true
		}
	}
	if len(hits) != 1 {
		return "", false
	}
	for id := range hits {
		return id, true
	}
	return "", false
}

// IngestDecisionReply is the connector closure path. A closure here never
// satisfies a human-only tier: those require an Operator API session.
func (e *Engine) IngestDecisionReply(ctx context.Context, r contract.DecisionReply) (ResolveResult, error) {
	var res ResolveResult
	if err := validateReply(r); err != nil {
		return res, err
	}
	err := e.run(ctx, func(t *tc) error {
		conn, err := t.ingressConnection(r.ConnectionID, "decision.reply", r.SourceEventID)
		if err != nil {
			return err
		}
		fresh, err := t.claimIngress(r.ConnectionID, r.SourceEventID, contract.EnvelopeDecisionReply)
		if err != nil {
			return err
		}
		if !fresh {
			res = ResolveResult{Outcome: "duplicate", DecisionID: r.DecisionID}
			return nil
		}
		d, err := t.loadDecision(r.DecisionID)
		if err != nil {
			return err
		}
		w := who{surface: SurfaceConnector, channel: conn.ID}
		if conn.ProjectID != d.ProjectID {
			return t.deny(d.TaskID, d.ProjectID, w, "decision.reply", "cross_project", "connection is bound to a different project than the decision")
		}
		if !r.Actor.VerifiedByPlatform || r.Actor.IsSelfBot {
			return t.deny(d.TaskID, d.ProjectID, w, "decision.reply", "actor_not_verified", "reply actor is not a platform-verified human account")
		}
		// Identity: resolved offline from the connection's opaque binding.
		var pid string
		err = t.tx.QueryRowContext(t.ctx, `SELECT principal_id FROM identity_bindings WHERE connector_type=? AND external_tenant_id=? AND external_actor_id=?`,
			conn.Type, conn.Tenant, r.Actor.ExternalActorID).Scan(&pid)
		linked := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if !linked {
			// An unlinked account may add untrusted context to an open decision; it never closes.
			if r.ReplyMode == contract.ReplyFreeText && d.Status == "open" && !d.Tier.HumanOnly() {
				return t.storeAmendment(d, conn, r, "", &res)
			}
			return t.deny(d.TaskID, d.ProjectID, w, "decision.reply", "unlinked_identity", "external account is not bound to a principal")
		}
		p, _, err := t.loadPrincipal(pid)
		if err != nil {
			return err
		}
		w.principalID, w.kind = p.ID, p.Kind
		granted, err := t.grants(p.ID, d.ProjectID, d.Tier)
		if err != nil {
			return err
		}
		if !granted {
			return t.deny(d.TaskID, d.ProjectID, w, "decision.reply", "no_authority", fmt.Sprintf("principal has no %s authority in project %s", d.Tier, d.ProjectID))
		}
		if d.Tier.HumanOnly() {
			return t.deny(d.TaskID, d.ProjectID, w, "decision.reply", "surface_not_permitted", fmt.Sprintf("%s decisions cannot be closed from a chat surface; use an authenticated Operator API session of a human principal", d.Tier))
		}
		if d.Status != "open" {
			return t.loser(d, w)
		}
		rev, err := t.loadRevision(d.ID, d.Revision)
		if err != nil {
			return err
		}
		if r.ReplyMode == contract.ReplyStructuredChoice {
			if err := t.requireActionableDelivery(d, conn, r, w); err != nil {
				return err
			}
			if !hasChoice(rev.Choices, *r.ChoiceID) {
				return recordedInvalid(t, d, w, "decision.reply", "unknown_choice", fmt.Sprintf("choiceId %q is not offered by revision %d", *r.ChoiceID, d.Revision))
			}
			res, err = t.closeDecision(d, *r.ChoiceID, w)
			return err
		}
		// Free text. A key that is present must still name this decision on this
		// connection, but only a bare exact match can close, and only through the
		// current revision's primary delivery.
		if r.DeliveryKey != "" {
			if err := t.checkDeliveryKey(d, conn, r, w, false); err != nil {
				return err
			}
		}
		if id, ok := matchBareChoice(*r.UntrustedText, rev.Choices); ok {
			if err := t.requireActionableDelivery(d, conn, r, w); err != nil {
				return err
			}
			res, err = t.closeDecision(d, id, w)
			return err
		}
		return t.storeAmendment(d, conn, r, p.ID, &res)
	})
	var ee *Error
	if errors.As(err, &ee) && ee.Code == "decision_closed" {
		res.Reply = ee.Message
	}
	return res, err
}

// requireActionableDelivery is the gate every closing reply passes, structured
// or free text: the reply must carry the deliveryKey of the decision's CURRENT
// revision actionable delivery on the connection that received it: the primary
// prompt on the project's primary decision channel, or a fallback prompt Core
// emitted on a secondary connection when the primary failed. Mirror channels
// are read-only, a key from an older revision is stale, and a closing reply
// without a key proves no delivery at all; each fails closed and is recorded.
func (t *tc) requireActionableDelivery(d decisionRow, conn connection, r contract.DecisionReply, w who) error {
	role, err := t.deliveryRole(r.DeliveryKey, d.ID, conn.ID)
	if err != nil {
		return err
	}
	if !conn.Primary && role != contract.RoleFallback {
		return t.deny(d.TaskID, d.ProjectID, w, "decision.reply", "delivery_not_actionable", "mirror deliveries are read-only; only the primary decision channel (or a fallback prompt) can close")
	}
	if r.DeliveryKey == "" {
		return t.conflict(d.TaskID, d.ProjectID, w, "decision.reply", "missing_delivery_key", "closing requires the deliveryKey of the current primary prompt")
	}
	return t.checkDeliveryKey(d, conn, r, w, true)
}

// deliveryRole returns the role of a decision prompt key on a connection, or ""
// when the key does not name a delivery of this decision on this connection.
func (t *tc) deliveryRole(key, decisionID, connID string) (string, error) {
	if key == "" {
		return "", nil
	}
	var role string
	err := t.tx.QueryRowContext(t.ctx, `SELECT delivery_role FROM outbox WHERE delivery_key=? AND decision_id=? AND connection_id=?`, key, decisionID, connID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return role, err
}

// checkDeliveryKey enforces that a reply targets the decision's current
// revision on the connection that actually prompted. A non-strict check
// (free text that cannot close) only requires the key to belong to this
// decision on this connection. A strict check additionally requires the
// current revision and an actionable role (primary or fallback, never mirror).
func (t *tc) checkDeliveryKey(d decisionRow, conn connection, r contract.DecisionReply, w who, strict bool) error {
	var decID string
	var rev int
	var connID, role string
	err := t.tx.QueryRowContext(t.ctx, `SELECT decision_id, decision_revision, connection_id, delivery_role FROM outbox WHERE delivery_key=?`, r.DeliveryKey).Scan(&decID, &rev, &connID, &role)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (decID != d.ID || connID != conn.ID)) {
		return t.conflict(d.TaskID, d.ProjectID, w, "decision.reply", "unknown_delivery_key", "deliveryKey does not belong to this decision on this connection")
	}
	if err != nil {
		return err
	}
	if !strict {
		return nil
	}
	if rev != d.Revision {
		return t.conflict(d.TaskID, d.ProjectID, w, "decision.reply", "stale_delivery_key",
			fmt.Sprintf("deliveryKey belongs to revision %d; current revision is %d", rev, d.Revision))
	}
	if role != contract.RolePrimary && role != contract.RoleFallback {
		return t.deny(d.TaskID, d.ProjectID, w, "decision.reply", "delivery_not_actionable", "mirror deliveries are read-only")
	}
	return nil
}

func (t *tc) storeAmendment(d decisionRow, conn connection, r contract.DecisionReply, principalID string, res *ResolveResult) error {
	var pid any
	if principalID != "" {
		pid = principalID
	}
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO amendments(amendment_id, decision_id, decision_revision, connection_id, source_event_id, external_actor_id, principal_id, untrusted_text, at)
		VALUES (?,?,?,?,?,?,?,?,?)`, newID("amd_"), d.ID, d.Revision, conn.ID, r.SourceEventID, r.Actor.ExternalActorID, pid, *r.UntrustedText, t.now); err != nil {
		return err
	}
	w := who{principalID: principalID, surface: SurfaceConnector, channel: conn.ID}
	if principalID != "" {
		if p, ok, err := t.loadPrincipal(principalID); err != nil {
			return err
		} else if ok {
			w.kind = p.Kind
		}
	}
	if _, err := t.event(d.TaskID, d.ProjectID, "decision.amendment_recorded", fmt.Sprintf("Untrusted free text recorded on %s; decision stays open", d.ID), w, "info", map[string]any{"decisionId": d.ID, "revision": d.Revision}); err != nil {
		return err
	}
	*res = ResolveResult{Outcome: "amendment_recorded", DecisionID: d.ID, Revision: d.Revision}
	return nil
}

// ---- Amend ----------------------------------------------------------------

// AmendRequest supersedes a decision. For an open decision it proposes a new
// revision (stale deliveryKeys die, new ones are issued); for a closed one it
// opens a new decision record that supersedes it.
type AmendRequest struct {
	DecisionID               string
	ExpectedDecisionRevision int
	Summary                  string
	Evidence                 []string
	Choices                  []contract.Choice
	DefaultChoiceID          string
	CostOfWaiting            string
}

// AmendDecision opens an amendment. The caller must hold authority for the
// decision's tier (human-only tiers require a human principal).
func (e *Engine) AmendDecision(ctx context.Context, c Caller, r AmendRequest) (DecisionRef, error) {
	var ref DecisionRef
	err := e.run(ctx, func(t *tc) error {
		d, err := t.loadDecision(r.DecisionID)
		if err != nil {
			return err
		}
		w, err := t.authorizeTier(c, d.ProjectID, d.TaskID, d.Tier, "decision.amend")
		if err != nil {
			return err
		}
		if r.ExpectedDecisionRevision != d.Revision {
			return t.conflict(d.TaskID, d.ProjectID, w, "decision.amend", "stale_revision",
				fmt.Sprintf("expectedDecisionRevision %d is stale; current revision is %d", r.ExpectedDecisionRevision, d.Revision))
		}
		if err := validatePacket(d.Escalation, r.Summary, r.Evidence, r.Choices, r.DefaultChoiceID, r.CostOfWaiting); err != nil {
			return err
		}
		if d.Status == "open" {
			next := d.Revision + 1
			if err := t.insertRevision(d.ID, next, r.Summary, r.Evidence, r.Choices, r.DefaultChoiceID, r.CostOfWaiting); err != nil {
				return err
			}
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE decisions SET revision=? WHERE decision_id=? AND status='open'`, next, d.ID); err != nil {
				return err
			}
			if _, err := t.event(d.TaskID, d.ProjectID, "decision.revised", fmt.Sprintf("%s revised to revision %d", d.ID, next), w, "ok", map[string]any{"decisionId": d.ID, "revision": next}); err != nil {
				return err
			}
			if err := t.enqueueDeliveries(d.ID, next, d.ProjectID, d.TaskID, d.Escalation, d.Tier, d.ExpiresAt.Int64, false); err != nil {
				return err
			}
			ref = DecisionRef{DecisionID: d.ID, Revision: next}
			return nil
		}
		if d.SupersededBy.Valid {
			return t.conflict(d.TaskID, d.ProjectID, w, "decision.amend", "already_superseded", fmt.Sprintf("%s is already superseded by %s", d.ID, d.SupersededBy.String))
		}
		id, err := t.openDecision(decisionSpec{TaskID: d.TaskID, ProjectID: d.ProjectID, Escalation: d.Escalation, Tier: d.Tier, Purpose: d.Purpose, Summary: r.Summary,
			Evidence: r.Evidence, Choices: r.Choices, DefaultChoiceID: r.DefaultChoiceID, CostOfWaiting: r.CostOfWaiting, Supersedes: d.ID}, w)
		if err != nil {
			return err
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE decisions SET superseded_by_decision_id=? WHERE decision_id=?`, id, d.ID); err != nil {
			return err
		}
		if _, err := t.event(d.TaskID, d.ProjectID, "decision.superseded", fmt.Sprintf("%s superseded by %s", d.ID, id), w, "ok", map[string]any{"decisionId": d.ID, "supersededBy": id}); err != nil {
			return err
		}
		ref = DecisionRef{DecisionID: id, Revision: 1}
		return nil
	})
	return ref, err
}

// ---- Expiry ---------------------------------------------------------------

// ExpireDecisions raises a visible alert for every open decision whose
// expiresAt has passed. It never closes a decision and never applies
// defaultChoiceId. Idempotent: one alert per decision.
func (e *Engine) ExpireDecisions(ctx context.Context) (int, error) {
	n := 0
	err := e.run(ctx, func(t *tc) error {
		rows, err := t.tx.QueryContext(t.ctx, `SELECT decision_id, task_id, project_id FROM decisions d
			WHERE status='open' AND expires_at IS NOT NULL AND expires_at<=?
			AND NOT EXISTS (SELECT 1 FROM alerts a WHERE a.kind='decision_expired' AND a.subject_id=d.decision_id)`, t.now)
		if err != nil {
			return err
		}
		type exp struct{ id, task, project string }
		var list []exp
		for rows.Next() {
			var x exp
			if err := rows.Scan(&x.id, &x.task, &x.project); err != nil {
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
			if err := t.alert(x.project, "warn", "decision_expired", x.id, fmt.Sprintf("%s expired without a human ruling; it remains open and its default was not applied", x.id)); err != nil {
				return err
			}
			if _, err := t.event(x.task, x.project, "decision.expired", fmt.Sprintf("%s expired; still open, default not applied", x.id), who{surface: "core"}, "info", map[string]any{"decisionId": x.id}); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}
