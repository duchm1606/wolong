package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/duchoang/wolong/internal/contract"
)

// The Scout Ambiguity Funnel: a seat that meets an ambiguity either records an
// internal technical assumption and carries on (RecordAssumption) or asks one
// structured question (OpenHostDecision). The seat's words are untrusted data,
// so both entry points bound every field, fence the writer, and are idempotent
// on the caller's dedupKey.

// Bounds on what an untrusted seat may put in the ledger and, through a
// decision, onto a chat surface. Counts are bytes unless noted.
const (
	maxDedupKey      = 128
	maxAssumption    = 2000
	maxFunnelSummary = 1000
	maxFunnelItem    = 1000 // one evidence citation
	maxFunnelCost    = 500
	maxFunnelLabel   = 200
	maxChoiceID      = 64
	maxFunnelItems   = 20 // evidence citations
	maxFunnelChoices = 10

	// maxOpenAssumptions and maxOpenHostDecisions stop a runaway seat from
	// flooding one task with distinct dedup keys. maxOpenHostDecisions counts the
	// decisions open now, so ruling one frees room. maxOpenAssumptions counts
	// assumptions with status open; nothing closes an assumption yet (there is
	// no close API), so today it is a lifetime cap of one task.
	maxOpenAssumptions   = 100
	maxOpenHostDecisions = 5
)

// The bounds Core enforces on what a seat reports, exported so the runner that
// parses a seat's answer applies the same numbers instead of a copy that drifts.
const (
	MaxAssumptionBytes    = maxAssumption
	MaxSummaryBytes       = maxFunnelSummary
	MaxEvidenceBytes      = maxFunnelItem
	MaxCostOfWaitingBytes = maxFunnelCost
	MaxChoiceLabelBytes   = maxFunnelLabel
	MaxChoiceIDBytes      = maxChoiceID
	MaxEvidenceItems      = maxFunnelItems
	MaxChoices            = maxFunnelChoices
)

// funnelBounded checks one required, bounded, valid-UTF-8 text field. code is
// the stable suffix of the refusal code for a blank value ("missing_"+code).
func funnelBounded(field, code, s string, max int) error {
	switch {
	case strings.TrimSpace(s) == "":
		return invalid("missing_"+code, "%s is required", field)
	case len(s) > max:
		return invalid("text_too_large", "%s exceeds %d bytes", field, max)
	case !utf8.ValidString(s) || strings.ContainsRune(s, 0):
		return invalid("bad_text", "%s must be valid text", field)
	}
	return nil
}

func validateFunnelKey(taskID string, epoch int, key string) error {
	if strings.TrimSpace(taskID) == "" {
		return invalid("missing_fields", "taskId is required")
	}
	if epoch < 0 {
		return invalid("bad_lease_epoch", "leaseEpoch must be >= 0 (0 is a read-only result)")
	}
	if strings.TrimSpace(key) == "" {
		return invalid("missing_dedup_key", "dedupKey is required: a retry must not duplicate the record")
	}
	if len(key) > maxDedupKey || !utf8.ValidString(key) || strings.ContainsRune(key, 0) {
		return invalid("bad_dedup_key", "dedupKey must be valid text of at most %d bytes", maxDedupKey)
	}
	return nil
}

// seatTask admits the task a seat's result is about, or refuses it with a
// recorded conflict/denial.
//
//   - leaseEpoch >= 1 is a write-scoped Builder result: fenced exactly like every
//     lease-holder write (home host, exact epoch, not frozen, not stopped). A
//     PARKED task is admitted here so a replay of an already-recorded result can
//     be recognised; callers refuse a NEW record on one with requireActive.
//   - leaseEpoch == 0 is a read-only Scout result. It is accepted only while the
//     task is still read-only at epoch 0 and live, and only from a host that holds
//     (or held) the task's scout seat: a registered host that never scouted the
//     task cannot park it. Once grant_write advanced the lease the result is
//     stale: it conflicts, and can neither park the Builder that now owns the
//     task nor release its Lead slot.
func (e *Engine) seatTask(t *tc, hostID, taskID string, epoch int, action string) (taskRow, error) {
	if epoch >= 1 {
		return e.fencedTask(t, hostID, taskID, epoch, action, true)
	}
	if hostID == "" || taskID == "" {
		return taskRow{}, invalid("missing_fields", "hostId and taskId are required")
	}
	task, err := t.loadTask(taskID)
	if err != nil {
		return task, err
	}
	w := who{surface: SurfaceHost, channel: hostID}
	h, err := t.loadHost(hostID)
	if err != nil {
		var ee *Error
		if errors.As(err, &ee) && ee.Kind == KindNotFound {
			return task, t.deny(task.ID, task.Project, w, action, "unknown_host", fmt.Sprintf("host %q is not registered", hostID))
		}
		return task, err
	}
	switch {
	case h.Status == string(contract.HostDead):
		return task, t.deny(task.ID, task.Project, w, action, "host_dead", fmt.Sprintf("host %s was declared dead; its results are not accepted", hostID))
	case task.Status == "done":
		return task, t.conflict(task.ID, task.Project, w, action, "task_done", "task is done")
	case task.Tier == "ARCHIVED" || task.Tier == "PURGED":
		return task, t.conflict(task.ID, task.Project, w, action, "task_not_live", fmt.Sprintf("task is %s: a seat result cannot revive it", task.Tier))
	case task.WaitReason == WaitAbortedByHuman:
		return task, t.conflict(task.ID, task.Project, w, action, "task_aborted", "a human aborted this task")
	case task.WriteAuth || task.Epoch != 0:
		return task, t.conflict(task.ID, task.Project, w, action, "fence_stale_epoch",
			fmt.Sprintf("read-only result is stale: the task advanced to lease epoch %d", task.Epoch))
	}
	var scouts int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND host_id=? AND seat_id=?`, task.ID, hostID, contract.ScoutSeatID).Scan(&scouts); err != nil {
		return task, err
	}
	if scouts == 0 {
		return task, t.deny(task.ID, task.Project, w, action, "no_scout_seat", fmt.Sprintf("host %s holds no scout seat of this task: a read-only result is accepted only from the host that scouted it", hostID))
	}
	return task, nil
}

// requireActive refuses a NEW record from a Builder whose task is parked: a
// parked lease has yielded its compute and writes nothing. Read-only results
// (epoch 0) are not leases and are unaffected.
func (t *tc) requireActive(task taskRow, hostID string, epoch int, action string) error {
	if epoch < 1 {
		return nil
	}
	return t.requireFence(task, hostID, epoch, action, false)
}

// ---- assumptions ---------------------------------------------------------

// RecordAssumption records an internal technical assumption a seat made instead
// of asking a human, and appends an assumption.recorded event. It never parks
// the task. Idempotent on (task, leaseEpoch, dedupKey): a replay returns the
// first record and writes nothing.
func (e *Engine) RecordAssumption(ctx context.Context, hostID string, in contract.AssumptionInput) (contract.Assumption, error) {
	var out contract.Assumption
	if err := validateFunnelKey(in.TaskID, in.LeaseEpoch, in.DedupKey); err != nil {
		return out, err
	}
	if err := funnelBounded("text", "text", in.Text, maxAssumption); err != nil {
		return out, err
	}
	err := e.run(ctx, func(t *tc) error {
		const action = "assumption.record"
		task, err := e.seatTask(t, hostID, in.TaskID, in.LeaseEpoch, action)
		if err != nil {
			return err
		}
		err = t.tx.QueryRowContext(t.ctx, `SELECT assumption_id, text, status FROM task_assumptions WHERE task_id=? AND lease_epoch=? AND dedup_key=?`,
			task.ID, in.LeaseEpoch, in.DedupKey).Scan(&out.ID, &out.Text, &out.Status)
		if err == nil {
			return nil // replay
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := t.requireActive(task, hostID, in.LeaseEpoch, action); err != nil {
			return err
		}
		w := who{surface: SurfaceHost, channel: hostID}
		var open int
		if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM task_assumptions WHERE task_id=? AND status='open'`, task.ID).Scan(&open); err != nil {
			return err
		}
		if open >= maxOpenAssumptions {
			return t.conflict(task.ID, task.Project, w, action, "too_many_open_assumptions", fmt.Sprintf("task already holds %d open assumptions", open))
		}
		out = contract.Assumption{ID: newID("asm_"), Text: in.Text, Status: contract.AssumptionOpen}
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO task_assumptions(assumption_id, task_id, project_id, lease_epoch, dedup_key, text, status, opened_at, opened_by)
			VALUES (?,?,?,?,?,?, 'open', ?,?)`, out.ID, task.ID, task.Project, in.LeaseEpoch, in.DedupKey, in.Text, t.now, hostID); err != nil {
			return err
		}
		_, err = t.event(task.ID, task.Project, "assumption.recorded", fmt.Sprintf("Assumed (%s): %s", out.ID, boundLine(in.Text)), w, "ok",
			map[string]any{"assumptionId": out.ID, "leaseEpoch": in.LeaseEpoch, "hostId": hostID})
		return err
	})
	if err != nil {
		return contract.Assumption{}, err
	}
	return out, nil
}

// ---- host-opened decisions -----------------------------------------------

// validateHostDecision bounds a seat-authored decision packet, then applies the
// shared packet rules (summary, evidence, >= 2 choices, default, cost of waiting).
func validateHostDecision(in contract.HostDecisionInput) error {
	if err := validateFunnelKey(in.TaskID, in.LeaseEpoch, in.DedupKey); err != nil {
		return err
	}
	if err := funnelBounded("summary", "summary", in.Summary, maxFunnelSummary); err != nil {
		return err
	}
	if len(in.Evidence) > maxFunnelItems || len(in.Choices) > maxFunnelChoices {
		return invalid("packet_too_large", "a decision packet carries at most %d evidence citations and %d choices", maxFunnelItems, maxFunnelChoices)
	}
	for _, ev := range in.Evidence {
		if err := funnelBounded("evidence", "evidence", ev, maxFunnelItem); err != nil {
			return err
		}
	}
	for _, c := range in.Choices {
		if err := funnelBounded("choiceId", "choice_id", c.ChoiceID, maxChoiceID); err != nil {
			return err
		}
		if err := funnelBounded("choice label", "choice_label", c.Label, maxFunnelLabel); err != nil {
			return err
		}
		// A choice that a ledger ruling treats specially must not be minted by an
		// untrusted seat under a label of its own choosing.
		if c.ChoiceID == ChoiceAbortTask || c.ChoiceID == ChoiceGrantWrite {
			return invalid("reserved_choice_id", "choiceId %q is reserved for Core-authored decisions", c.ChoiceID)
		}
	}
	if err := funnelBounded("costOfWaiting", "cost_of_waiting", in.CostOfWaiting, maxFunnelCost); err != nil {
		return err
	}
	return validatePacket(contract.EscalationNeedsDecision, in.Summary, in.Evidence, in.Choices, in.DefaultChoiceID, in.CostOfWaiting)
}

// OpenHostDecision opens one structured needs_decision on behalf of a seat that
// cannot resolve an ambiguity itself, and parks the task (releasing its seat
// slots) until a human rules. The tier is forced to routine and the purpose to
// generic: untrusted seat output can never ask for, or masquerade as, a decision
// that grants authority. Idempotent on (task, leaseEpoch, dedupKey): a replay
// returns the first decision and changes nothing.
//
// A task that also holds an open start_gate stays parked until BOTH decisions
// are ruled: closing a decision only reactivates the task once none is open.
func (e *Engine) OpenHostDecision(ctx context.Context, hostID string, in contract.HostDecisionInput) (DecisionRef, error) {
	var ref DecisionRef
	if err := validateHostDecision(in); err != nil {
		return ref, err
	}
	err := e.run(ctx, func(t *tc) error {
		const action = "decision.open_host"
		task, err := e.seatTask(t, hostID, in.TaskID, in.LeaseEpoch, action)
		if err != nil {
			return err
		}
		var id string
		err = t.tx.QueryRowContext(t.ctx, `SELECT decision_id FROM task_host_decisions WHERE task_id=? AND lease_epoch=? AND dedup_key=?`,
			task.ID, in.LeaseEpoch, in.DedupKey).Scan(&id)
		if err == nil { // replay: answered with the decision in force on that question
			d, err := t.effectiveDecision(id)
			ref = DecisionRef{DecisionID: d.ID, Revision: d.Revision, Status: d.Status}
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := t.requireActive(task, hostID, in.LeaseEpoch, action); err != nil {
			return err
		}
		w := who{surface: SurfaceHost, channel: hostID}
		var open int
		if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM decisions WHERE task_id=? AND status='open'`, task.ID).Scan(&open); err != nil {
			return err
		}
		if open >= maxOpenHostDecisions {
			return t.conflict(task.ID, task.Project, w, action, "too_many_open_decisions", fmt.Sprintf("task already has %d open decisions", open))
		}
		id, err = t.openDecision(decisionSpec{
			TaskID: task.ID, ProjectID: task.Project, Escalation: contract.EscalationNeedsDecision, Tier: contract.TierRoutine, Purpose: "generic",
			Summary: in.Summary, Evidence: in.Evidence, Choices: in.Choices, DefaultChoiceID: in.DefaultChoiceID, CostOfWaiting: in.CostOfWaiting,
		}, w)
		if err != nil {
			return err
		}
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO task_host_decisions(task_id, lease_epoch, dedup_key, decision_id, created_at) VALUES (?,?,?,?,?)`,
			task.ID, in.LeaseEpoch, in.DedupKey, id, t.now); err != nil {
			return err
		}
		ref = DecisionRef{DecisionID: id, Revision: 1, Status: "open"}
		return nil
	})
	if err != nil {
		return DecisionRef{}, err
	}
	return ref, nil
}

// MaxOpenHostDecisions is the most seat-opened decisions one task may hold open
// at once: the cap a seat's independent questions are bounded by.
const MaxOpenHostDecisions = maxOpenHostDecisions

// OpenHostDecisions opens the independent questions of one seat run together:
// one structured needs_decision per value gap, in ONE park episode. Every new
// question is opened in a single transaction, before the task's slots are
// released by the park, so the second question of a run is never refused because
// the first one already parked the task, and a refusal leaves no question opened.
//
// Items already opened under their dedup key are replayed (nothing is opened
// twice). New items are opened while the task's cap of open seat decisions
// (MaxOpenHostDecisions) leaves room; the rest, and the batch's Dropped, are the
// Overflow, which is never silent: a decision_overflow alert and a
// decision.overflow event name it. When nothing at all could be opened or
// replayed the batch is refused (too_many_open_decisions), like OpenHostDecision.
// The task resumes only once every open decision is closed (see closeDecision).
func (e *Engine) OpenHostDecisions(ctx context.Context, hostID string, in contract.HostDecisionBatch) (contract.HostDecisionBatchResponse, error) {
	out := contract.HostDecisionBatchResponse{Decisions: []contract.HostDecisionResponse{}, Cap: maxOpenHostDecisions}
	switch {
	case len(in.Decisions) == 0:
		return out, invalid("missing_fields", "decisions is required: a batch opens at least one question")
	case len(in.Decisions) > contract.MaxHostDecisionBatch:
		return out, invalid("packet_too_large", "a batch carries at most %d questions", contract.MaxHostDecisionBatch)
	case in.Dropped < 0 || in.Dropped > 1000:
		return out, invalid("bad_dropped", "dropped must be between 0 and 1000")
	}
	items := make([]contract.HostDecisionInput, 0, len(in.Decisions))
	keys := map[string]bool{}
	for _, d := range in.Decisions {
		if (d.TaskID != "" && d.TaskID != in.TaskID) || (d.LeaseEpoch != 0 && d.LeaseEpoch != in.LeaseEpoch) {
			return out, invalid("batch_mismatch", "every question of a batch is about the batch's task and lease epoch")
		}
		d.TaskID, d.LeaseEpoch = in.TaskID, in.LeaseEpoch
		if err := validateHostDecision(d); err != nil {
			return out, err
		}
		if keys[d.DedupKey] {
			continue // the same question twice in one run is asked once
		}
		keys[d.DedupKey] = true
		items = append(items, d)
	}
	err := e.run(ctx, func(t *tc) error {
		const action = "decision.open_host"
		out.Decisions, out.Overflow = []contract.HostDecisionResponse{}, 0
		task, err := e.seatTask(t, hostID, in.TaskID, in.LeaseEpoch, action)
		if err != nil {
			return err
		}
		var fresh []contract.HostDecisionInput
		replayed := map[string]contract.HostDecisionResponse{}
		for _, d := range items {
			var id string
			err := t.tx.QueryRowContext(t.ctx, `SELECT decision_id FROM task_host_decisions WHERE task_id=? AND lease_epoch=? AND dedup_key=?`,
				task.ID, in.LeaseEpoch, d.DedupKey).Scan(&id)
			switch {
			case err == nil:
				dr, err := t.loadDecision(id)
				if err != nil {
					return err
				}
				replayed[d.DedupKey] = contract.HostDecisionResponse{DecisionID: id, Revision: dr.Revision, Status: dr.Status, DedupKey: d.DedupKey}
			case errors.Is(err, sql.ErrNoRows):
				fresh = append(fresh, d)
			default:
				return err
			}
		}
		w := who{surface: SurfaceHost, channel: hostID}
		room := 0
		if len(fresh) > 0 {
			if err := t.requireActive(task, hostID, in.LeaseEpoch, action); err != nil {
				return err
			}
			var open int
			if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM decisions WHERE task_id=? AND status='open'`, task.ID).Scan(&open); err != nil {
				return err
			}
			room = max(maxOpenHostDecisions-open, 0)
		}
		opened := map[string]contract.HostDecisionResponse{}
		for i, d := range fresh {
			if i >= room {
				break
			}
			id, err := t.openDecision(decisionSpec{
				TaskID: task.ID, ProjectID: task.Project, Escalation: contract.EscalationNeedsDecision, Tier: contract.TierRoutine, Purpose: "generic",
				Summary: d.Summary, Evidence: d.Evidence, Choices: d.Choices, DefaultChoiceID: d.DefaultChoiceID, CostOfWaiting: d.CostOfWaiting,
			}, w)
			if err != nil {
				return err
			}
			if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO task_host_decisions(task_id, lease_epoch, dedup_key, decision_id, created_at) VALUES (?,?,?,?,?)`,
				task.ID, in.LeaseEpoch, d.DedupKey, id, t.now); err != nil {
				return err
			}
			opened[d.DedupKey] = contract.HostDecisionResponse{DecisionID: id, Revision: 1, Status: "open", DedupKey: d.DedupKey}
		}
		for _, d := range items {
			if r, ok := replayed[d.DedupKey]; ok {
				out.Decisions = append(out.Decisions, r)
			} else if r, ok := opened[d.DedupKey]; ok {
				out.Decisions = append(out.Decisions, r)
			}
		}
		out.Overflow = max(len(fresh)-room, 0) + in.Dropped
		if out.Overflow > 0 {
			msg := fmt.Sprintf("a seat asked %d more independent question(s) than task %s may hold open (cap %d): they were NOT opened and must be asked again once the open ones are ruled",
				out.Overflow, task.ID, maxOpenHostDecisions)
			if err := t.alert(task.Project, "warn", "decision_overflow", fmt.Sprintf("%s@%d", task.ID, in.LeaseEpoch), msg); err != nil {
				return err
			}
			if _, err := t.event(task.ID, task.Project, "decision.overflow", msg, w, "info",
				map[string]any{"overflow": out.Overflow, "cap": maxOpenHostDecisions, "leaseEpoch": in.LeaseEpoch, "hostId": hostID}); err != nil {
				return err
			}
		}
		if len(out.Decisions) == 0 {
			return t.conflict(task.ID, task.Project, w, action, "too_many_open_decisions", fmt.Sprintf("task already has %d open decisions (cap %d): no question was opened", maxOpenHostDecisions-room, maxOpenHostDecisions))
		}
		return nil
	})
	if err != nil {
		return contract.HostDecisionBatchResponse{Decisions: []contract.HostDecisionResponse{}, Cap: maxOpenHostDecisions}, err
	}
	return out, nil
}

// maxSupersessionHops bounds how far a supersession chain is followed.
const maxSupersessionHops = 64

// effectiveDecision follows the supersession chain from decision id to the
// decision that is in force now: an amendment of a closed decision opens a new
// decision that supersedes it, and only the newest one of the chain counts.
func (t *tc) effectiveDecision(id string) (decisionRow, error) {
	d, err := t.loadDecision(id)
	for hops := 0; err == nil && d.SupersededBy.Valid && d.SupersededBy.String != "" && hops < maxSupersessionHops; hops++ {
		d, err = t.loadDecision(d.SupersededBy.String)
	}
	return d, err
}

// hostRulings are the rulings in force on the questions seats asked about a
// task: for every seat-opened decision, the newest decision of its supersession
// chain, when a human has closed it with a choice. A decision that was
// superseded never counts (its ruling is obsolete), an amendment that is still
// open has no ruling yet, and a decision closed without a choice (it has none to
// carry) is left out. Oldest ruling first, bounded to the newest
// contract.MaxRunnableRulings.
func (t *tc) hostRulings(taskID string) ([]contract.Ruling, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT decision_id FROM task_host_decisions WHERE task_id=? ORDER BY rowid`, taskID)
	if err != nil {
		return nil, err
	}
	var roots []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		roots = append(roots, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	type ruled struct {
		r        contract.Ruling
		closedAt int64
		order    int
	}
	var list []ruled
	seen := map[string]bool{}
	for i, root := range roots {
		d, err := t.effectiveDecision(root)
		if err != nil {
			return nil, err
		}
		if seen[d.ID] || d.Status != "closed" || d.SupersededBy.Valid && d.SupersededBy.String != "" || !d.ClosedChoice.Valid || d.ClosedChoice.String == "" {
			continue
		}
		seen[d.ID] = true
		rev, err := t.loadRevision(d.ID, d.Revision)
		if err != nil {
			return nil, err
		}
		var closedAt sql.NullInt64
		if err := t.tx.QueryRowContext(t.ctx, `SELECT closed_at FROM decisions WHERE decision_id=?`, d.ID).Scan(&closedAt); err != nil {
			return nil, err
		}
		list = append(list, ruled{r: contract.Ruling{DecisionID: d.ID, Question: rev.Summary, ChoiceID: d.ClosedChoice.String, ChoiceLabel: t.choiceLabel(d, d.ClosedChoice.String)}, closedAt: closedAt.Int64, order: i})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].closedAt != list[j].closedAt {
			return list[i].closedAt < list[j].closedAt
		}
		return list[i].order < list[j].order
	})
	if len(list) > contract.MaxRunnableRulings {
		list = list[len(list)-contract.MaxRunnableRulings:]
	}
	var out []contract.Ruling
	for _, x := range list {
		out = append(out, x.r)
	}
	return out, nil
}

// openAssumptions are a task's assumptions still open, oldest first, bounded to
// the first contract.MaxRunnableAssumptions.
func (t *tc) openAssumptions(taskID string) ([]contract.Assumption, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT assumption_id, text, status FROM task_assumptions WHERE task_id=? AND status='open' ORDER BY rowid LIMIT ?`, taskID, contract.MaxRunnableAssumptions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []contract.Assumption
	for rows.Next() {
		var a contract.Assumption
		if err := rows.Scan(&a.ID, &a.Text, &a.Status); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
