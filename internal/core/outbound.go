package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/duchoang/wolong/internal/contract"
)

// ---- Delivery intent construction ------------------------------------------

// deliveryTarget is a connection a DecisionDelivery is routed to.
type deliveryTarget struct {
	conn, tenant, channel, thread string
	primary                       bool
}

// destination is the explicit target channel, or the bound external tenant
// when none is configured (the Milestone 1 behavior).
func (tg deliveryTarget) destination() *contract.Target {
	ch := tg.channel
	if ch == "" {
		ch = tg.tenant
	}
	return &contract.Target{ChannelID: ch, ThreadID: tg.thread}
}

// decisionMeta is the decision-level data every delivery of a revision shares.
type decisionMeta struct {
	ID, TaskID string
	Rev        int
	Esc        contract.EscalationKind
	Tier       contract.AuthorityTier
	Expires    int64 // unix ms; 0 = none
}

func (t *tc) deliveryIntent(m decisionMeta, r revisionRow, role, key string, tg deliveryTarget, retry bool) contract.DecisionDelivery {
	d := contract.DecisionDelivery{
		SchemaVersion: contract.SchemaVersion, IntentType: contract.IntentDecisionDelivery, DeliveryKey: key, ConnectionID: tg.conn, DeliveryRole: role,
		DecisionID: m.ID, DecisionRevision: m.Rev, TaskID: m.TaskID, EscalationKind: m.Esc, AuthorityTier: m.Tier,
		Summary: r.Summary, Evidence: r.Evidence, Choices: r.Choices, DefaultChoiceID: r.Default, CostOfWaiting: r.Cost,
		IsRetry:   retry,
		PortalURL: t.e.portal + "/v1/decisions/" + m.ID, Target: tg.destination(),
	}
	if m.Expires > 0 {
		d.ExpiresAt = time.UnixMilli(m.Expires).UTC().Format(time.RFC3339)
	}
	return d
}

// insertOutbox writes one outbox row. With ignoreDup a repeated key is a
// no-op and inserted=false (idempotent enqueue).
func (t *tc) insertOutbox(key, connID, intentType, role string, decisionID *string, rev *int, taskID string, payload any, ignoreDup bool) (bool, error) {
	var dec, r any
	if decisionID != nil {
		dec = *decisionID
	}
	if rev != nil {
		r = *rev
	}
	verb := "INSERT"
	if ignoreDup {
		verb = "INSERT OR IGNORE"
	}
	res, err := t.tx.ExecContext(t.ctx, verb+` INTO outbox(delivery_key, connection_id, intent_type, delivery_role, decision_id, decision_revision, task_id, payload, created_at) VALUES (?,?,?,?,?,?,?,?,?)`,
		key, connID, intentType, role, dec, r, taskID, mustJSON(payload), t.now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ---- Claim ------------------------------------------------------------------

type claimRow struct {
	rowid      int64
	key        string
	intentType string
	decisionID sql.NullString
	decRev     sql.NullInt64
	payload    string
	attempts   int
	claimedAt  sql.NullInt64
	nextAt     int64
	taskID     string
	leaseEpoch int
}

// ClaimOutbound leases up to limit due outbound intents of an enabled
// connection to one worker. For each claimed intent the attempt counter is
// incremented (IsRetry = attempt > 1) and the claim expires after claimTTL;
// a worker that never reports a receipt is surfaced by SweepOutbound as
// delivery_uncertain. A disabled connection returns nothing and records
// nothing. An intent is due when it is not terminal, not under a live claim,
// past its backoff, and still worth sending: a DecisionDelivery only while its
// decision is open at the delivery's revision, and an upsert_status_card only
// while it is the newest card of its task (latest wins). Intents that stopped
// being worth sending are closed here.
func (e *Engine) ClaimOutbound(ctx context.Context, connID, claimOwner string, limit int, claimTTL time.Duration) ([]contract.OutboundIntent, error) {
	if connID == "" || claimOwner == "" || limit <= 0 || claimTTL <= 0 {
		return nil, invalid("bad_claim", "connectionId, claimOwner, a positive limit and a positive claimTTL are required")
	}
	var out []contract.OutboundIntent
	err := e.run(ctx, func(t *tc) error {
		out = nil
		conn, err := t.loadConnection(connID)
		if err != nil {
			return err
		}
		if !conn.Enabled {
			return nil
		}
		// An expired claim is a crashed attempt: surface it before handing out new work.
		if _, err := t.sweepExpired(connID); err != nil {
			return err
		}
		rows, err := t.tx.QueryContext(t.ctx, `SELECT rowid, delivery_key, intent_type, decision_id, decision_revision, payload, attempt_count, claimed_at, next_attempt_at, task_id, lease_epoch
			FROM outbox WHERE connection_id=? AND terminal=0 ORDER BY rowid`, connID)
		if err != nil {
			return err
		}
		var cands []claimRow
		for rows.Next() {
			var c claimRow
			if err := rows.Scan(&c.rowid, &c.key, &c.intentType, &c.decisionID, &c.decRev, &c.payload, &c.attempts, &c.claimedAt, &c.nextAt, &c.taskID, &c.leaseEpoch); err != nil {
				rows.Close()
				return err
			}
			cands = append(cands, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		newest, err := t.newestStatusCards(connID)
		if err != nil {
			return err
		}
		for _, c := range cands {
			if len(out) >= limit {
				break
			}
			if c.claimedAt.Valid || c.nextAt > t.now {
				continue
			}
			if c.leaseEpoch > 0 {
				// A lease-fenced external effect leaves only while its lease is still the
				// task's current one. Re-checked here, at delivery time, not just when queued.
				closed, hold, reason, err := t.fenceVerdict(c.taskID, c.leaseEpoch)
				if err != nil {
					return err
				}
				if closed {
					if _, err := t.tx.ExecContext(t.ctx, `UPDATE outbox SET terminal=1, claimed_at=NULL, claim_owner='', claim_expires_at=NULL WHERE delivery_key=?`, c.key); err != nil {
						return err
					}
					if _, err := t.event(c.taskID, "", "delivery.fenced_rejected", fmt.Sprintf("%s closed, never delivered: %s", c.key, reason), who{surface: "core", channel: "outbound_claim"}, "denied",
						map[string]any{"deliveryKey": c.key, "outboxLeaseEpoch": c.leaseEpoch, "reason": reason}); err != nil {
						return err
					}
					continue
				}
				if hold {
					continue
				}
			}
			obsolete, err := t.obsolete(c, newest)
			if err != nil {
				return err
			}
			if obsolete {
				if _, err := t.tx.ExecContext(t.ctx, `UPDATE outbox SET terminal=1 WHERE delivery_key=?`, c.key); err != nil {
					return err
				}
				continue
			}
			intent, err := contract.DecodeOutbound([]byte(c.payload))
			if err != nil {
				return fmt.Errorf("core: outbox %s holds an undecodable intent: %w", c.key, err)
			}
			attempt := c.attempts + 1
			switch intent.IntentType() {
			case contract.IntentDecisionDelivery:
				intent.DecisionDelivery.IsRetry = attempt > 1
			case contract.IntentExternalWriteback:
				intent.ExternalWriteback.IsRetry = attempt > 1
			}
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE outbox SET attempt_count=?, claimed_at=?, claim_owner=?, claim_expires_at=? WHERE delivery_key=?`,
				attempt, t.now, claimOwner, t.now+claimTTL.Milliseconds(), c.key); err != nil {
				return err
			}
			out = append(out, intent)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// newestStatusCards maps task -> rowid of the newest upsert_status_card of a connection.
func (t *tc) newestStatusCards(connID string) (map[string]int64, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT task_id, MAX(rowid) FROM outbox
		WHERE connection_id=? AND intent_type=? AND json_extract(payload,'$.action')=? GROUP BY task_id`, connID, contract.IntentExternalWriteback, string(contract.ActionUpsertStatusCard))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]int64{}
	for rows.Next() {
		var task string
		var id int64
		if err := rows.Scan(&task, &id); err != nil {
			return nil, err
		}
		m[task] = id
	}
	return m, rows.Err()
}

// obsolete reports whether an outbox row is no longer worth sending.
func (t *tc) obsolete(c claimRow, newestCard map[string]int64) (bool, error) {
	switch c.intentType {
	case contract.IntentDecisionDelivery:
		var status string
		var rev int
		err := t.tx.QueryRowContext(t.ctx, `SELECT status, revision FROM decisions WHERE decision_id=?`, c.decisionID.String).Scan(&status, &rev)
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		return status != "open" || int64(rev) != c.decRev.Int64, nil
	case contract.IntentExternalWriteback:
		var action string
		if err := t.tx.QueryRowContext(t.ctx, `SELECT COALESCE(json_extract(payload,'$.action'),'') FROM outbox WHERE delivery_key=?`, c.key).Scan(&action); err != nil {
			return false, err
		}
		if action == string(contract.ActionUpsertStatusCard) {
			return newestCard[c.taskID] != c.rowid, nil
		}
	}
	return false, nil
}

// ---- Sweep ------------------------------------------------------------------

// SweepResult reports what one SweepOutbound pass did.
type SweepResult struct {
	// ExpiredClaims is the number of in-flight claims that timed out without a
	// receipt and were recorded as delivery_uncertain.
	ExpiredClaims int
	// FallbacksEnqueued is the number of RoleFallback deliveries emitted.
	FallbacksEnqueued int
}

// SweepOutbound is Core's periodic outbound housekeeping, idempotent:
//
//  1. A claim whose lease ran out with no receipt for that attempt is a crashed
//     worker. Core authors a delivery_uncertain receipt (and alert) for it and
//     releases the claim, so the intent is retried (isRetry) after backoff.
//  2. For every open decision whose current-revision primary delivery failed
//     permanently, or has failed/uncertain receipts and no delivered one within
//     Options.FallbackBefore of expiry, Core emits a RoleFallback delivery on
//     each enabled secondary (mirror) connection of the project, at most once
//     per revision per connection. Without a secondary it raises an alert.
func (e *Engine) SweepOutbound(ctx context.Context) (SweepResult, error) {
	var res SweepResult
	err := e.run(ctx, func(t *tc) error {
		var err error
		if res.ExpiredClaims, err = t.sweepExpired(""); err != nil {
			return err
		}
		res.FallbacksEnqueued, err = t.enqueueFallbacks()
		return err
	})
	return res, err
}

// sweepExpired records delivery_uncertain for expired claims of connID ("" = all).
func (t *tc) sweepExpired(connID string) (int, error) {
	q := `SELECT o.delivery_key, o.connection_id, o.attempt_count, o.claimed_at, o.claim_owner, c.project_id
		FROM outbox o JOIN connections c ON c.connection_id=o.connection_id
		WHERE o.terminal=0 AND o.claimed_at IS NOT NULL AND o.claim_expires_at IS NOT NULL AND o.claim_expires_at < ?`
	args := []any{t.now}
	if connID != "" {
		q += ` AND o.connection_id=?`
		args = append(args, connID)
	}
	rows, err := t.tx.QueryContext(t.ctx, q+` ORDER BY o.rowid`, args...)
	if err != nil {
		return 0, err
	}
	type exp struct {
		key, conn, owner, project string
		attempts                  int
		claimedAt                 int64
	}
	var list []exp
	for rows.Next() {
		var x exp
		if err := rows.Scan(&x.key, &x.conn, &x.attempts, &x.claimedAt, &x.owner, &x.project); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, x := range list {
		msg := fmt.Sprintf("claim by %q expired without a receipt (worker presumed crashed mid-attempt)", x.owner)
		if _, err := t.tx.ExecContext(t.ctx, `INSERT OR IGNORE INTO delivery_receipts(delivery_key, connection_id, status, external_message_id, external_thread_id, attempted_at, error, recorded_at) VALUES (?,?,?,?,?,?,?,?)`,
			x.key, x.conn, string(contract.DeliveryUncertain), "", "", x.claimedAt, msg, t.now); err != nil {
			return 0, err
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE outbox SET claimed_at=NULL, claim_owner='', claim_expires_at=NULL, next_attempt_at=MAX(next_attempt_at, ?) WHERE delivery_key=?`,
			t.now+t.e.backoff(x.attempts).Milliseconds(), x.key); err != nil {
			return 0, err
		}
		if _, err := t.event("", x.project, "delivery.claim_expired", fmt.Sprintf("%s: %s", x.key, msg), who{surface: "core", channel: "outbound_sweep"}, "info", map[string]any{"deliveryKey": x.key, "attempt": x.attempts}); err != nil {
			return 0, err
		}
		if err := t.alert(x.project, "warn", "delivery_uncertain", x.key, fmt.Sprintf("Delivery %s is %s; reconciliation needed.", x.key, contract.DeliveryUncertain)); err != nil {
			return 0, err
		}
	}
	return len(list), nil
}

// enqueueFallbacks emits RoleFallback deliveries for failed primary prompts.
func (t *tc) enqueueFallbacks() (int, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT d.decision_id, d.task_id, d.project_id, d.revision, d.escalation_kind, d.authority_tier, COALESCE(d.expires_at,0), o.delivery_key, o.connection_id
		FROM decisions d JOIN outbox o ON o.decision_id=d.decision_id AND o.decision_revision=d.revision AND o.delivery_role=? AND o.intent_type=?
		WHERE d.status='open' ORDER BY d.created_at, d.decision_id`, contract.RolePrimary, contract.IntentDecisionDelivery)
	if err != nil {
		return 0, err
	}
	type cand struct {
		m                      decisionMeta
		project, key, primConn string
	}
	var cands []cand
	for rows.Next() {
		var c cand
		var esc, tier string
		if err := rows.Scan(&c.m.ID, &c.m.TaskID, &c.project, &c.m.Rev, &esc, &tier, &c.m.Expires, &c.key, &c.primConn); err != nil {
			rows.Close()
			return 0, err
		}
		c.m.Esc, c.m.Tier = contract.EscalationKind(esc), contract.AuthorityTier(tier)
		cands = append(cands, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	for _, c := range cands {
		delivered, err := t.hasDelivered(c.key, c.primConn)
		if err != nil {
			return n, err
		}
		if delivered {
			continue
		}
		var failures, permanent int
		if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*), COALESCE(SUM(status='permanent_error'),0) FROM delivery_receipts WHERE delivery_key=? AND connection_id=?`, c.key, c.primConn).Scan(&failures, &permanent); err != nil {
			return n, err
		}
		if failures == 0 {
			continue // never attempted: not failed, just not yet sent
		}
		due := c.m.Expires > 0 && t.now >= c.m.Expires-t.e.fallbackBefore.Milliseconds()
		if permanent == 0 && !due {
			continue
		}
		k, err := t.emitFallbacks(c.m, c.project, c.primConn, c.key)
		if err != nil {
			return n, err
		}
		n += k
	}
	return n, nil
}

// emitFallbacks writes the fallback deliveries of one decision revision.
func (t *tc) emitFallbacks(m decisionMeta, project, primaryConn, primaryKey string) (int, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT connection_id, external_tenant_id, target_channel_id, target_thread_id FROM connections
		WHERE project_id=? AND enabled=1 AND mirror_decision_status=1 AND primary_decision_channel=0 AND connection_id<>? ORDER BY connection_id`, project, primaryConn)
	if err != nil {
		return 0, err
	}
	var targets []deliveryTarget
	for rows.Next() {
		var tg deliveryTarget
		if err := rows.Scan(&tg.conn, &tg.tenant, &tg.channel, &tg.thread); err != nil {
			rows.Close()
			return 0, err
		}
		targets = append(targets, tg)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(targets) == 0 {
		return 0, t.alert(project, "warn", "no_fallback_channel", primaryKey,
			fmt.Sprintf("Primary delivery %s failed and project %s has no enabled secondary connection to fall back to", primaryKey, project))
	}
	rev, err := t.loadRevision(m.ID, m.Rev)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, tg := range targets {
		key := fmt.Sprintf("del_%s_r%d_fallback_%s", m.ID, m.Rev, tg.conn)
		intent := t.deliveryIntent(m, rev, contract.RoleFallback, key, tg, false)
		id, r := m.ID, m.Rev
		ins, err := t.insertOutbox(key, tg.conn, contract.IntentDecisionDelivery, contract.RoleFallback, &id, &r, m.TaskID, intent, true)
		if err != nil {
			return n, err
		}
		if !ins {
			continue
		}
		n++
		if _, err := t.event(m.TaskID, project, "decision.fallback_enqueued", fmt.Sprintf("%s revision %d: primary delivery %s failed; fallback prompt queued on %s", m.ID, m.Rev, primaryKey, tg.conn),
			who{surface: "core", channel: "outbound_sweep"}, "info", map[string]any{"decisionId": m.ID, "revision": m.Rev, "fallbackKey": key}); err != nil {
			return n, err
		}
	}
	return n, nil
}

// ---- Canonical writebacks ---------------------------------------------------

// stateOf maps a task status to the connector-neutral canonical state.
func stateOf(status string) (state, label string) {
	switch status {
	case "active":
		return "active", "In progress"
	case "parked_needs_decision":
		return "needs_decision", "Needs a decision"
	case "parked_blocked":
		return "blocked", "Blocked"
	case "parked_waiting":
		return "waiting", "Waiting"
	case "frozen_partition":
		return "frozen", "Frozen"
	case "done":
		return "done", "Done"
	}
	return status, status
}

// enqueueStatusCard queues the task's current canonical state as an
// upsert_status_card ExternalWriteback to the task's origin connection. Keys
// are wb_<task>_status_<n> with n strictly increasing per task; delivery is
// latest-wins (ClaimOutbound drops a card once a newer one exists).
func (t *tc) enqueueStatusCard(taskID string) error {
	var project, origin, refKind, refID, refURL, status string
	err := t.tx.QueryRowContext(t.ctx, `SELECT project_id, origin_connection_id, ref_kind, ref_id, ref_url, status FROM tasks WHERE task_id=?`, taskID).
		Scan(&project, &origin, &refKind, &refID, &refURL, &status)
	if err != nil {
		return err
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT d.decision_id, r.summary FROM decisions d JOIN decision_revisions r ON r.decision_id=d.decision_id AND r.revision=d.revision
		WHERE d.task_id=? AND d.status='open' ORDER BY d.created_at, d.decision_id`, taskID)
	if err != nil {
		return err
	}
	var body []string
	for rows.Next() {
		var id, summary string
		if err := rows.Scan(&id, &summary); err != nil {
			rows.Close()
			return err
		}
		body = append(body, fmt.Sprintf("- Waiting on decision `%s`: %s", id, summary))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET writeback_seq=writeback_seq+1 WHERE task_id=?`, taskID); err != nil {
		return err
	}
	var seq int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT writeback_seq FROM tasks WHERE task_id=?`, taskID).Scan(&seq); err != nil {
		return err
	}
	state, label := stateOf(status)
	wb := contract.ExternalWriteback{
		SchemaVersion: contract.SchemaVersion, IntentType: contract.IntentExternalWriteback,
		DeliveryKey: fmt.Sprintf("wb_%s_status_%d", taskID, seq), ConnectionID: origin, Action: contract.ActionUpsertStatusCard,
		ExternalRef: contract.ExternalRef{Kind: refKind, ID: refID, URL: refURL},
		Payload: contract.WritebackPayload{
			CanonicalState: state, Headline: fmt.Sprintf("%s %s: %s", refKind, refID, label),
			BodyMarkdown: strings.Join(append([]string{"**Status:** " + label}, body...), "\n"), Artifacts: []contract.Artifact{},
		},
	}
	_, err = t.insertOutbox(wb.DeliveryKey, origin, contract.IntentExternalWriteback, contract.RoleWriteback, nil, nil, taskID, wb, false)
	return err
}

// enqueueMirrorClosed queues, for every delivered prompt of a decision that was
// sent to a read-only mirror (or to a fallback channel), an update_message
// ExternalWriteback marking that message closed. Never-delivered prompts have
// no message to update and are skipped.
func (t *tc) enqueueMirrorClosed(d decisionRow, choiceID string, w who) error {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT o.connection_id, o.delivery_key,
		COALESCE((SELECT r.external_message_id FROM delivery_receipts r WHERE r.delivery_key=o.delivery_key AND r.connection_id=o.connection_id AND r.status='delivered' AND r.external_message_id<>'' ORDER BY r.receipt_id LIMIT 1),'')
		FROM outbox o WHERE o.decision_id=? AND o.intent_type=? AND o.delivery_role IN (?,?) ORDER BY o.rowid`, d.ID, contract.IntentDecisionDelivery, contract.RoleMirror, contract.RoleFallback)
	if err != nil {
		return err
	}
	type msg struct{ conn, key, id string }
	var msgs []msg
	for rows.Next() {
		var m msg
		if err := rows.Scan(&m.conn, &m.key, &m.id); err != nil {
			rows.Close()
			return err
		}
		if m.id != "" {
			msgs = append(msgs, m)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(msgs) == 0 {
		return nil
	}
	label := t.choiceLabel(d, choiceID)
	for _, m := range msgs {
		if err := t.insertClosedWriteback(d, label, w.principalID, w.channel, m.conn, m.key, m.id); err != nil {
			return err
		}
	}
	return nil
}

// choiceLabel is the display label of choiceID in the decision's current revision.
func (t *tc) choiceLabel(d decisionRow, choiceID string) string {
	if rev, err := t.loadRevision(d.ID, d.Revision); err == nil {
		for _, c := range rev.Choices {
			if c.ChoiceID == choiceID {
				return c.Label
			}
		}
	}
	return choiceID
}

// insertClosedWriteback idempotently queues the update_message writeback
// (wb_closed_<promptKey>) that marks one delivered mirror/fallback prompt message closed.
func (t *tc) insertClosedWriteback(d decisionRow, label, principal, channel, conn, promptKey, messageID string) error {
	wb := contract.ExternalWriteback{
		SchemaVersion: contract.SchemaVersion, IntentType: contract.IntentExternalWriteback,
		DeliveryKey: "wb_closed_" + promptKey, ConnectionID: conn, Action: contract.ActionUpdateMessage,
		ExternalRef: contract.ExternalRef{Kind: "message", ID: messageID},
		Payload: contract.WritebackPayload{
			CanonicalState: "closed", Headline: "Closed",
			BodyMarkdown: fmt.Sprintf("Decision `%s` is **closed**: %s (by %s via %s).", d.ID, label, principal, channel), Artifacts: []contract.Artifact{},
		},
	}
	_, err := t.insertOutbox(wb.DeliveryKey, conn, contract.IntentExternalWriteback, contract.RoleWriteback, nil, nil, d.TaskID, wb, true)
	return err
}

// enqueueLateClosed handles a mirror/fallback prompt whose delivered receipt
// (with a message id) arrives after its decision already closed: the closure
// found no message to update then, so the Closed update is queued now.
func (t *tc) enqueueLateClosed(conn, key string, r contract.DeliveryReceipt) error {
	if r.Status != contract.DeliveryDelivered || r.ExternalMessageID == "" {
		return nil
	}
	var intent, role string
	var decisionID sql.NullString
	if err := t.tx.QueryRowContext(t.ctx, `SELECT intent_type, delivery_role, decision_id FROM outbox WHERE delivery_key=? AND connection_id=?`, key, conn).Scan(&intent, &role, &decisionID); err != nil {
		return err
	}
	if intent != contract.IntentDecisionDelivery || !decisionID.Valid || (role != contract.RoleMirror && role != contract.RoleFallback) {
		return nil
	}
	d, err := t.loadDecision(decisionID.String)
	if err != nil {
		return err
	}
	if d.Status != "closed" {
		return nil
	}
	return t.insertClosedWriteback(d, t.choiceLabel(d, d.ClosedChoice.String), d.ClosedPrincipal.String, d.ClosedChannel.String, conn, key, r.ExternalMessageID)
}
