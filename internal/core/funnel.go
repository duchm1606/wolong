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
	// flooding one task with distinct dedup keys. The caps count what is open
	// now, so closing or ruling frees room.
	maxOpenAssumptions   = 100
	maxOpenHostDecisions = 5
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
//     task is still read-only at epoch 0 and live. Once grant_write advanced the
//     lease the result is stale: it conflicts, and can neither park the Builder
//     that now owns the task nor release its Lead slot.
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
		if err == nil { // replay
			d, err := t.loadDecision(id)
			ref = DecisionRef{DecisionID: id, Revision: d.Revision}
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
		ref = DecisionRef{DecisionID: id, Revision: 1}
		return nil
	})
	if err != nil {
		return DecisionRef{}, err
	}
	return ref, nil
}
