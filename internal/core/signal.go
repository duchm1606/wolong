package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/duchoang/wolong/internal/contract"
)

// IngestResult reports what Core did with an inbound envelope.
type IngestResult struct {
	// Duplicate: (connectionId, sourceEventId) was already ingested; nothing changed.
	Duplicate bool
	// Echo: matched a stored DeliveryReceipt; stored as non-triggering observation.
	Echo bool
	// Observation: stored as non-triggering evidence (echo, or self-bot before its receipt landed).
	Observation bool
	// Attached: attached to an existing live task as evidence.
	Attached bool
	// Created: a new task was opened.
	Created bool
	// TaskID is the correlated or created task, if any.
	TaskID string
	// WriteAuthority: the start gate granted a write lease for the new task.
	WriteAuthority bool
	// DecisionID is the needs_decision opened by a failed start gate.
	DecisionID string
	// GateReason explains the start gate outcome for a new task.
	GateReason string
}

func validateSignal(s contract.NormalizedSignal) error {
	if s.SchemaVersion != contract.SchemaVersion {
		return invalid("bad_schema_version", "schemaVersion %d unsupported", s.SchemaVersion)
	}
	if s.EnvelopeType != contract.EnvelopeNormalizedSignal {
		return invalid("bad_envelope", "envelopeType must be %s", contract.EnvelopeNormalizedSignal)
	}
	if s.ConnectionID == "" || s.SourceEventID == "" {
		return invalid("missing_ids", "connectionId and sourceEventId are required")
	}
	if !s.SignalKind.Valid() {
		return invalid("bad_signal_kind", "signalKind %q is not in the closed set", s.SignalKind)
	}
	if s.ExternalRef.Kind == "" || s.ExternalRef.ID == "" {
		return invalid("missing_external_ref", "externalRef.kind and externalRef.id are required")
	}
	if err := parseTime("occurredAt", s.OccurredAt); err != nil {
		return err
	}
	if s.RunnerKind != "" && !s.RunnerKind.Valid() {
		return invalid("bad_runner_kind", "runnerKind %q is not pipeline or slp", s.RunnerKind)
	}
	if s.ReceivedAt != "" {
		if err := parseTime("receivedAt", s.ReceivedAt); err != nil {
			return err
		}
	}
	if err := checkText("untrustedPayload.body", s.UntrustedPayload.Body); err != nil {
		return err
	}
	return checkText("untrustedPayload.title", s.UntrustedPayload.Title)
}

// IngestSignal is the only door for external work events. Order inside the
// single transaction: validate, dedup on (connectionId, sourceEventId),
// echo/self-bot filter, correlate, then start gate for a brand-new task.
func (e *Engine) IngestSignal(ctx context.Context, s contract.NormalizedSignal) (IngestResult, error) {
	var res IngestResult
	if err := validateSignal(s); err != nil {
		return res, err
	}
	err := e.run(ctx, func(t *tc) error {
		conn, err := t.ingressConnection(s.ConnectionID, "signal.ingest", s.SourceEventID)
		if err != nil {
			return err
		}
		fresh, err := t.claimIngress(s.ConnectionID, s.SourceEventID, contract.EnvelopeNormalizedSignal)
		if err != nil {
			return err
		}
		if !fresh {
			res = IngestResult{Duplicate: true}
			return nil
		}
		sys := who{surface: SurfaceConnector, channel: conn.ID}

		echo, err := t.matchesReceipt(conn.ID, s.ExternalMessageID, s.OriginDeliveryKey)
		if err != nil {
			return err
		}
		taskID, err := t.correlate(conn.ProjectID, s.ExternalRef)
		if err != nil {
			return err
		}

		// Echo and self-bot (receipt race) events never start or wake work.
		if echo || s.Actor.IsSelfBot {
			res.Observation, res.Echo, res.TaskID = true, echo, taskID
			kind, why := "signal.observation", "self-bot event before its receipt landed"
			if echo {
				kind, why = "signal.echo_filtered", "matched a stored DeliveryReceipt"
			}
			if taskID != "" {
				if err := t.attachEvidence(taskID, s, "observation"); err != nil {
					return err
				}
			}
			_, err := t.event(taskID, conn.ProjectID, kind, fmt.Sprintf("%s %s on %s (%s)", s.SignalKind, s.ExternalRef.ID, conn.ID, why), sys, "info", map[string]any{"sourceEventId": s.SourceEventID})
			return err
		}

		if taskID != "" {
			// A task's runner kind is fixed at creation: a signal that names a
			// different one is a recorded refusal, never a silent re-read.
			if s.RunnerKind != "" {
				var have string
				if err := t.tx.QueryRowContext(t.ctx, `SELECT runner_kind FROM tasks WHERE task_id=?`, taskID).Scan(&have); err != nil {
					return err
				}
				if contract.RunnerKind(have) != s.RunnerKind {
					return t.conflict(taskID, conn.ProjectID, sys, "signal.ingest", contract.CodeRunnerKindFrozen,
						fmt.Sprintf("task %s runs as %q and its runner kind cannot change to %q", taskID, have, s.RunnerKind))
				}
			}
			if err := t.attachEvidence(taskID, s, "signal"); err != nil {
				return err
			}
			if err := t.aliasRefs(conn.ProjectID, taskID, s.ExternalRef); err != nil {
				return err
			}
			res.Attached, res.TaskID = true, taskID
			_, err := t.event(taskID, conn.ProjectID, "evidence.attached", fmt.Sprintf("%s on %s attached as evidence", s.SignalKind, s.ExternalRef.ID), sys, "ok", map[string]any{"sourceEventId": s.SourceEventID})
			return err
		}

		// No live task. Recovery and closure of unknown work open nothing.
		if s.SignalKind == contract.CheckPassed || s.SignalKind == contract.WorkClosed {
			_, err := t.event("", conn.ProjectID, "signal.no_live_task", fmt.Sprintf("%s on %s has no live task; nothing opened", s.SignalKind, s.ExternalRef.ID), sys, "info", map[string]any{"sourceEventId": s.SourceEventID})
			return err
		}
		return t.openTask(conn, s, sys, &res)
	})
	return res, err
}

// matchesReceipt reports whether an inbound event is the echo of one of our
// own outbound deliveries, by externalMessageId or originDeliveryKey.
func (t *tc) matchesReceipt(connID, externalMessageID, originDeliveryKey string) (bool, error) {
	if externalMessageID != "" {
		var n int
		if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM delivery_receipts WHERE connection_id=? AND external_message_id=?`, connID, externalMessageID).Scan(&n); err != nil {
			return false, err
		}
		if n > 0 {
			return true, nil
		}
	}
	if originDeliveryKey != "" {
		var n int
		if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM delivery_receipts WHERE connection_id=? AND delivery_key=?`, connID, originDeliveryKey).Scan(&n); err != nil {
			return false, err
		}
		if n > 0 {
			return true, nil
		}
	}
	return false, nil
}

// correlate finds the live task for an external ref, trying the ref itself
// before its parent. Returns "" when none.
func (t *tc) correlate(projectID string, ref contract.ExternalRef) (string, error) {
	cands := []contract.ParentRef{{Kind: ref.Kind, ID: ref.ID}}
	if ref.ParentRef != nil && ref.ParentRef.Kind != "" && ref.ParentRef.ID != "" {
		cands = append(cands, *ref.ParentRef)
	}
	for _, c := range cands {
		var id string
		err := t.tx.QueryRowContext(t.ctx, `SELECT r.task_id FROM task_refs r JOIN tasks k ON k.task_id=r.task_id
			WHERE r.project_id=? AND r.ref_kind=? AND r.ref_id=? AND k.status<>'done'`, projectID, c.Kind, c.ID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", err
		}
		return id, nil
	}
	return "", nil
}

// aliasRefs lets later signals on the same object (or its child) correlate
// to the task without ever stealing a ref that already belongs to a live task.
func (t *tc) aliasRefs(projectID, taskID string, ref contract.ExternalRef) error {
	cands := []contract.ParentRef{{Kind: ref.Kind, ID: ref.ID}}
	if ref.ParentRef != nil && ref.ParentRef.Kind != "" && ref.ParentRef.ID != "" {
		cands = append(cands, *ref.ParentRef)
	}
	for _, c := range cands {
		if _, err := t.tx.ExecContext(t.ctx, `INSERT OR IGNORE INTO task_refs(project_id, ref_kind, ref_id, task_id) VALUES (?,?,?,?)`, projectID, c.Kind, c.ID, taskID); err != nil {
			return err
		}
	}
	return nil
}

func (t *tc) attachEvidence(taskID string, s contract.NormalizedSignal, kind string) error {
	payload := map[string]any{
		"title": s.UntrustedPayload.Title, "body": s.UntrustedPayload.Body, "metadata": s.UntrustedPayload.Metadata,
		"externalMessageId": s.ExternalMessageID, "actor": s.Actor,
	}
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO task_evidence(task_id, connection_id, source_event_id, kind, signal_kind, payload, at) VALUES (?,?,?,?,?,?,?)`,
		taskID, s.ConnectionID, s.SourceEventID, kind, string(s.SignalKind), mustJSON(payload), t.now)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `UPDATE tasks SET updated_at=? WHERE task_id=?`, t.now, taskID)
	return err
}

// startGate is the deterministic write-lease gate. It reads only the
// connection the signal arrived on (never the signal's own claim of where it
// came from), the signalKind, and whether the connector verified the actor. It
// never reads untrustedPayload, so signal text cannot grant authority.
//
// The effective start policies of the policy document decide first. A project
// that has any rule there is governed by the document alone: the rule for the
// exact connection wins, else the project-wide rule, and a connection no rule
// covers starts nothing. Only a project with no rule in the document falls back
// to the legacy per-project row. No rule and no row means nothing starts with
// write authority.
func (t *tc) startGate(conn connection, s contract.NormalizedSignal) (bool, string, error) {
	rules, err := t.effectiveStartRules()
	if err != nil {
		return false, "", err
	}
	if startManaged(rules, conn.ProjectID) {
		r, ok := effectiveStartRule(rules, conn.ProjectID, conn.ID)
		if !ok {
			return false, "no_start_policy", nil
		}
		return startVerdict(r.AutostartKinds, r.VerifiedRequired(), s)
	}
	var kinds string
	var requireVerified int
	err = t.tx.QueryRowContext(t.ctx, `SELECT autostart_kinds, require_verified FROM start_policies WHERE project_id=?`, conn.ProjectID).Scan(&kinds, &requireVerified)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "no_start_policy", nil
	}
	if err != nil {
		return false, "", err
	}
	var ks []contract.SignalKind
	for _, k := range splitComma(kinds) {
		ks = append(ks, contract.SignalKind(k))
	}
	return startVerdict(ks, requireVerified == 1, s)
}

// startVerdict applies one policy to a signal: the kind must be listed and, when
// verification is required, the connector must have verified the actor.
func startVerdict(kinds []contract.SignalKind, requireVerified bool, s contract.NormalizedSignal) (bool, string, error) {
	allowed := false
	for _, k := range kinds {
		if k == s.SignalKind {
			allowed = true
		}
	}
	if !allowed {
		return false, "signal_kind_not_autostart", nil
	}
	if requireVerified && !s.Actor.VerifiedByPlatform {
		return false, "actor_not_verified", nil
	}
	return true, "policy_allows_autostart", nil
}

// effectiveStartRules reads the start policies of the policy document in force
// (a queued change is not in force until its boundary).
func (t *tc) effectiveStartRules() ([]contract.StartPolicyRule, error) {
	_, body, err := t.configState(contract.ResourcePolicy, contract.DefaultConfigKey)
	if err != nil || body == "" {
		return nil, err
	}
	var doc contract.PolicyConfig
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return nil, err
	}
	return doc.StartPolicies, nil
}

// startManaged reports whether the policy document has any rule for the project.
func startManaged(rules []contract.StartPolicyRule, projectID string) bool {
	for _, r := range rules {
		if r.ProjectID == projectID {
			return true
		}
	}
	return false
}

// effectiveStartRule picks the rule that governs a connection of a project: the
// rule naming that connection, else the project-wide one. A more specific rule
// overrides the project-wide one even when it is narrower.
func effectiveStartRule(rules []contract.StartPolicyRule, projectID, connectionID string) (contract.StartPolicyRule, bool) {
	var wild contract.StartPolicyRule
	haveWild := false
	for _, r := range rules {
		if r.ProjectID != projectID {
			continue
		}
		if r.ConnectionID == "" {
			wild, haveWild = r, true
		} else if r.ConnectionID == connectionID {
			return r, true
		}
	}
	return wild, haveWild
}

func (t *tc) openTask(conn connection, s contract.NormalizedSignal, sys who, res *IngestResult) error {
	// A new task is a natural boundary: queued lateral and loosen config changes take effect now.
	if err := t.promoteConfig(); err != nil {
		return err
	}
	grant, reason, err := t.startGate(conn, s)
	if err != nil {
		return err
	}
	taskID := newID("task_")
	// A granted task joins the scheduling queue and is placed below, once its
	// events are written; a task that fails the gate starts parked.
	status, tier, epoch := "parked_needs_decision", "PARKED", 0
	var queued any
	if grant {
		status, tier, epoch, queued = "parked_waiting", "PARKED", 1, t.now
	}
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO tasks(task_id, project_id, origin_connection_id, ref_kind, ref_id, ref_url, title, status, lifecycle_tier, write_authority, lease_epoch, queued_at, runner_kind, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, taskID, conn.ProjectID, conn.ID, s.ExternalRef.Kind, s.ExternalRef.ID, s.ExternalRef.URL, s.UntrustedPayload.Title,
		status, tier, b2i(grant), epoch, queued, string(s.RunnerKind.OrDefault()), t.now, t.now); err != nil {
		return err
	}
	// A fresh task owns its refs even if a done task held them before.
	cands := []contract.ParentRef{{Kind: s.ExternalRef.Kind, ID: s.ExternalRef.ID}}
	if p := s.ExternalRef.ParentRef; p != nil && p.Kind != "" && p.ID != "" {
		cands = append(cands, *p)
	}
	for _, c := range cands {
		if _, err := t.tx.ExecContext(t.ctx, `INSERT OR REPLACE INTO task_refs(project_id, ref_kind, ref_id, task_id) VALUES (?,?,?,?)`, conn.ProjectID, c.Kind, c.ID, taskID); err != nil {
			return err
		}
	}
	if err := t.attachEvidence(taskID, s, "signal"); err != nil {
		return err
	}
	if _, err := t.event(taskID, conn.ProjectID, "task.opened", fmt.Sprintf("Opened task for %s %s from %s", s.ExternalRef.Kind, s.ExternalRef.ID, s.SignalKind), sys, "ok",
		map[string]any{"sourceEventId": s.SourceEventID, "gate": reason, "writeAuthority": grant}); err != nil {
		return err
	}
	res.Created, res.TaskID, res.WriteAuthority, res.GateReason = true, taskID, grant, reason
	if grant {
		if _, err := t.event(taskID, conn.ProjectID, "lease.granted", "Write lease granted by start gate (epoch 1)", sys, "ok", map[string]any{"reason": reason}); err != nil {
			return err
		}
		if _, err := t.settle(taskID); err != nil {
			return err
		}
		return t.enqueueStatusCard(taskID)
	}
	// Fail closed: read-only task, one needs_decision, delivered via the outbox.
	d := decisionSpec{
		TaskID: taskID, ProjectID: conn.ProjectID, Escalation: contract.EscalationNeedsDecision, Tier: contract.TierPolicyLoosen, Purpose: "start_gate",
		Summary: fmt.Sprintf("Grant write authority for %s %s?", s.ExternalRef.Kind, s.ExternalRef.ID),
		Evidence: []string{
			fmt.Sprintf("start gate did not grant write authority: %s", reason),
			fmt.Sprintf("signalKind=%s on connection %s (source event %s)", s.SignalKind, conn.ID, s.SourceEventID),
		},
		Choices: []contract.Choice{
			{ChoiceID: ChoiceGrantWrite, Label: "1. Grant write authority to this task"},
			{ChoiceID: ChoiceKeepReadOnly, Label: "2. Keep read-only investigation (recommended)"},
		},
		DefaultChoiceID: ChoiceKeepReadOnly,
		CostOfWaiting:   "Task stays read-only; no code is changed until ruled.",
	}
	id, err := t.openDecision(d, sys)
	if err != nil {
		return err
	}
	res.DecisionID = id
	return nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Start-gate decision choices.
const (
	ChoiceGrantWrite   = "grant_write"
	ChoiceKeepReadOnly = "keep_read_only"
)

// IngestChatTurn stores a conversational turn on the pull surface. It never
// opens tasks and never touches decisions. Echoes of our own outbound messages
// and self-bot turns are filtered exactly as IngestSignal filters them: they
// are audited but never stored as human turns.
func (e *Engine) IngestChatTurn(ctx context.Context, c contract.HumanChatTurn) (IngestResult, error) {
	var res IngestResult
	if c.SchemaVersion != contract.SchemaVersion || c.EnvelopeType != contract.EnvelopeHumanChatTurn {
		return res, invalid("bad_envelope", "expected %s schemaVersion %d", contract.EnvelopeHumanChatTurn, contract.SchemaVersion)
	}
	if c.ConnectionID == "" || c.SourceEventID == "" || c.ConversationKey == "" {
		return res, invalid("missing_ids", "connectionId, sourceEventId and conversationKey are required")
	}
	if err := parseTime("occurredAt", c.OccurredAt); err != nil {
		return res, err
	}
	if err := checkText("untrustedText", c.UntrustedText); err != nil {
		return res, err
	}
	err := e.run(ctx, func(t *tc) error {
		conn, err := t.ingressConnection(c.ConnectionID, "chat.ingest", c.SourceEventID)
		if err != nil {
			return err
		}
		fresh, err := t.claimIngress(c.ConnectionID, c.SourceEventID, contract.EnvelopeHumanChatTurn)
		if err != nil {
			return err
		}
		if !fresh {
			res.Duplicate = true
			return nil
		}
		// A turn that is our own outbound message echoed back (a stored receipt's
		// externalMessageId) or comes from the bot itself is never a human turn.
		echo, err := t.matchesReceipt(conn.ID, c.ExternalMessageID, "")
		if err != nil {
			return err
		}
		if echo || c.Actor.IsSelfBot {
			res.Observation, res.Echo = true, echo
			kind, why := "chat.self_bot_filtered", "self-bot chat turn"
			if echo {
				kind, why = "chat.echo_filtered", "matched a stored DeliveryReceipt"
			}
			_, err := t.event("", conn.ProjectID, kind, fmt.Sprintf("Chat turn on %s not stored as a human turn (%s)", conn.ID, why), who{surface: SurfaceConnector, channel: conn.ID}, "info", map[string]any{"conversationKey": c.ConversationKey, "sourceEventId": c.SourceEventID})
			return err
		}
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO chat_turns(connection_id, source_event_id, conversation_key, external_actor_id, untrusted_text, at) VALUES (?,?,?,?,?,?)`,
			c.ConnectionID, c.SourceEventID, c.ConversationKey, c.Actor.ExternalActorID, c.UntrustedText, t.now); err != nil {
			return err
		}
		_, err = t.event("", conn.ProjectID, "chat.turn", "Chat turn stored for the Main Bot", who{surface: SurfaceConnector, channel: conn.ID}, "info", map[string]any{"conversationKey": c.ConversationKey})
		return err
	})
	return res, err
}
