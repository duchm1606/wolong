package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/harness"
)

// ConnectionBinding is the runtime unit binding one external tenant to a
// project. connectorType is opaque metadata.
type ConnectionBinding struct {
	ConnectionID           string
	ConnectorType          string
	ProjectID              string
	ExternalTenantID       string
	Enabled                bool
	PrimaryDecisionChannel bool
	MirrorDecisionStatus   bool
	// Optional outbound settings; nil leaves the stored value unchanged on
	// update and uses the default on create. TargetChannelID "" (non-nil)
	// clears the explicit target so routing falls back to ExternalTenantID.
	TargetChannelID *string
	TargetThreadID  *string
	RateLimit       *contract.RateLimitConfig
	CircuitBreaker  *contract.CircuitBreakerConfig
}

// Defaults for a connection created without explicit outbound settings
// (they mirror the 0002_outbound.sql column defaults).
var (
	DefaultRateLimit      = contract.RateLimitConfig{RPM: 60, Burst: 10}
	DefaultCircuitBreaker = contract.CircuitBreakerConfig{ConsecutiveFailures: 5, CooldownSec: 120}
)

// BindConnection creates or updates a binding. Creating, enabling or
// designating a primary decision channel is a Loosen: a human principal
// holding policy_loosen authority on the project, via the Operator API.
// (connectorType, externalTenantId, projectId) never change for a connectionId.
func (e *Engine) BindConnection(ctx context.Context, c Caller, b ConnectionBinding) error {
	if b.ConnectionID == "" || b.ConnectorType == "" || b.ProjectID == "" || b.ExternalTenantID == "" {
		return invalid("missing_fields", "connectionId, connectorType, projectId and externalTenantId are required")
	}
	if b.RateLimit != nil && !b.RateLimit.Valid() {
		return invalid("bad_rate_limit", "rateLimit.rpm and rateLimit.burst must be positive")
	}
	if b.CircuitBreaker != nil && !b.CircuitBreaker.Valid() {
		return invalid("bad_circuit_breaker", "circuitBreaker.consecutiveFailures and circuitBreaker.cooldownSec must be positive")
	}
	return e.run(ctx, func(t *tc) error {
		w, err := t.authorizeTier(c, b.ProjectID, "", contract.TierPolicyLoosen, "connection.bind")
		if err != nil {
			return err
		}
		var ct, tenant, project string
		err = t.tx.QueryRowContext(t.ctx, `SELECT connector_type, external_tenant_id, project_id FROM connections WHERE connection_id=?`, b.ConnectionID).Scan(&ct, &tenant, &project)
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if exists && (ct != b.ConnectorType || tenant != b.ExternalTenantID || project != b.ProjectID) {
			return t.conflict("", b.ProjectID, w, "connection.bind", "connection_identity_immutable",
				"(connectorType, externalTenantId, projectId) are immutable for a connectionId; create a new connectionId")
		}
		if b.Enabled && b.PrimaryDecisionChannel {
			var other string
			err := t.tx.QueryRowContext(t.ctx, `SELECT connection_id FROM connections WHERE project_id=? AND enabled=1 AND primary_decision_channel=1 AND connection_id<>?`, b.ProjectID, b.ConnectionID).Scan(&other)
			if err == nil {
				return t.conflict("", b.ProjectID, w, "connection.bind", "primary_channel_taken", fmt.Sprintf("project already has primary decision channel %s", other))
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if exists {
			_, err = t.tx.ExecContext(t.ctx, `UPDATE connections SET enabled=?, primary_decision_channel=?, mirror_decision_status=? WHERE connection_id=?`,
				b2i(b.Enabled), b2i(b.PrimaryDecisionChannel), b2i(b.MirrorDecisionStatus), b.ConnectionID)
		} else {
			_, err = t.tx.ExecContext(t.ctx, `INSERT INTO connections(connection_id, connector_type, project_id, external_tenant_id, enabled, primary_decision_channel, mirror_decision_status, created_at) VALUES (?,?,?,?,?,?,?,?)`,
				b.ConnectionID, b.ConnectorType, b.ProjectID, b.ExternalTenantID, b2i(b.Enabled), b2i(b.PrimaryDecisionChannel), b2i(b.MirrorDecisionStatus), t.now)
		}
		if err != nil {
			return err
		}
		if err := t.applyOutboundSettings(b); err != nil {
			return err
		}
		// A stale queued connection document must not revert this change at the next boundary.
		if err := t.supersedePending(contract.ResourceConnections, b.ConnectionID, b.ProjectID, w, "connection.bind"); err != nil {
			return err
		}
		_, err = t.event("", b.ProjectID, "connection.bound", fmt.Sprintf("Connection %s bound (enabled=%v primary=%v)", b.ConnectionID, b.Enabled, b.PrimaryDecisionChannel), w, "ok", map[string]any{"connectionId": b.ConnectionID})
		return err
	})
}

// applyOutboundSettings writes the optional routing, rate-limit and breaker
// settings of a binding; nil fields are left untouched.
func (t *tc) applyOutboundSettings(b ConnectionBinding) error {
	set := func(col string, v any) error {
		_, err := t.tx.ExecContext(t.ctx, `UPDATE connections SET `+col+`=? WHERE connection_id=?`, v, b.ConnectionID)
		return err
	}
	if b.TargetChannelID != nil {
		if err := set("target_channel_id", *b.TargetChannelID); err != nil {
			return err
		}
	}
	if b.TargetThreadID != nil {
		if err := set("target_thread_id", *b.TargetThreadID); err != nil {
			return err
		}
	}
	if b.RateLimit != nil {
		if err := set("rate_limit_rpm", b.RateLimit.RPM); err != nil {
			return err
		}
		if err := set("rate_burst", b.RateLimit.Burst); err != nil {
			return err
		}
	}
	if b.CircuitBreaker != nil {
		if err := set("cb_consecutive_failures", b.CircuitBreaker.ConsecutiveFailures); err != nil {
			return err
		}
		if err := set("cb_cooldown_sec", b.CircuitBreaker.CooldownSec); err != nil {
			return err
		}
	}
	return nil
}

// BindIdentity links an external account on a connection to a principal. It
// is a Loosen (human, policy_loosen authority, Operator API only; never chat,
// never auto-linked by display name). Only human principals can be bound to
// a chat identity. The caller needs policy_loosen in the connection's project
// and in every project where the target principal holds grants; an existing
// binding to a different principal is a conflict and is never overwritten.
func (e *Engine) BindIdentity(ctx context.Context, c Caller, connectionID, externalActorID, principalID string) error {
	if connectionID == "" || externalActorID == "" || principalID == "" {
		return invalid("missing_fields", "connectionId, externalActorId and principalId are required")
	}
	return e.run(ctx, func(t *tc) error {
		conn, w, err := t.operatorConnection(connectionID, c, contract.TierPolicyLoosen, "identity.bind")
		if err != nil {
			return err
		}
		target, ok, err := t.loadPrincipal(principalID)
		if err != nil {
			return err
		}
		if !ok {
			return notFound("unknown_principal", "principal %q does not exist", principalID)
		}
		if target.Kind != contract.PrincipalHuman {
			return t.deny("", conn.ProjectID, w, "identity.bind", "binding_requires_human_principal", "only human principals may be bound to a chat identity")
		}
		// The binding is keyed by (connectorType, tenant, actor), not by project, so it
		// lends the account everything the principal can do in every project. The
		// binder must therefore be able to loosen every project the principal holds.
		projects, err := t.grantedProjects(principalID)
		if err != nil {
			return err
		}
		for _, p := range projects {
			ok, err := t.grants(c.PrincipalID, p, contract.TierPolicyLoosen)
			if err != nil {
				return err
			}
			if !ok {
				return t.deny("", conn.ProjectID, w, "identity.bind", "cross_project_authority",
					fmt.Sprintf("principal %s holds grants in project %s where the caller has no policy_loosen authority", principalID, p))
			}
		}
		var existing string
		err = t.tx.QueryRowContext(t.ctx, `SELECT principal_id FROM identity_bindings WHERE connector_type=? AND external_tenant_id=? AND external_actor_id=?`,
			conn.Type, conn.Tenant, externalActorID).Scan(&existing)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && existing != principalID {
			return t.conflict("", conn.ProjectID, w, "identity.bind", "binding_conflict",
				fmt.Sprintf("external actor %s on %s is already bound to a different principal; bindings are never silently overwritten", externalActorID, conn.ID))
		}
		if errors.Is(err, sql.ErrNoRows) {
			if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO identity_bindings(connector_type, external_tenant_id, external_actor_id, principal_id, bound_by, created_at) VALUES (?,?,?,?,?,?)`,
				conn.Type, conn.Tenant, externalActorID, principalID, c.PrincipalID, t.now); err != nil {
				return err
			}
			// A stale queued bindings document must not overwrite the binding just made.
			if err := t.supersedePending(contract.ResourceIdentityBindings, contract.DefaultConfigKey, conn.ProjectID, w, "identity.bind"); err != nil {
				return err
			}
		}
		// Re-binding the same principal is idempotent: the original binding row stands.
		_, err = t.event("", conn.ProjectID, "identity.bound", fmt.Sprintf("Bound external actor %s on %s to %s", externalActorID, conn.ID, principalID), w, "ok", map[string]any{"connectionId": conn.ID, "externalActorId": externalActorID})
		return err
	})
}

// UnbindIdentity removes the binding of an external account on a connection,
// so a binding_conflict can be cleared and the account re-bound cleanly. It is
// a Loosen like BindIdentity: a human principal holding policy_loosen in the
// connection's project AND in every project where the currently bound
// principal holds grants (the binding lends the account all of them). An
// absent binding is a no-op. Unbinding a disabled connection is allowed:
// revoking authority never needs the connection to be live.
func (e *Engine) UnbindIdentity(ctx context.Context, c Caller, connectionID, externalActorID string) error {
	if connectionID == "" || externalActorID == "" {
		return invalid("missing_fields", "connectionId and externalActorId are required")
	}
	return e.run(ctx, func(t *tc) error {
		conn, err := t.loadConnection(connectionID)
		if err != nil {
			return err
		}
		w, err := t.authorizeTier(c, conn.ProjectID, "", contract.TierPolicyLoosen, "identity.unbind")
		if err != nil {
			return err
		}
		var bound string
		err = t.tx.QueryRowContext(t.ctx, `SELECT principal_id FROM identity_bindings WHERE connector_type=? AND external_tenant_id=? AND external_actor_id=?`,
			conn.Type, conn.Tenant, externalActorID).Scan(&bound)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		projects, err := t.grantedProjects(bound)
		if err != nil {
			return err
		}
		for _, p := range projects {
			ok, err := t.grants(c.PrincipalID, p, contract.TierPolicyLoosen)
			if err != nil {
				return err
			}
			if !ok {
				return t.deny("", conn.ProjectID, w, "identity.unbind", "cross_project_authority",
					fmt.Sprintf("principal %s holds grants in project %s where the caller has no policy_loosen authority", bound, p))
			}
		}
		if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM identity_bindings WHERE connector_type=? AND external_tenant_id=? AND external_actor_id=?`,
			conn.Type, conn.Tenant, externalActorID); err != nil {
			return err
		}
		// A stale queued bindings document must never re-create the binding just revoked.
		if err := t.supersedePending(contract.ResourceIdentityBindings, contract.DefaultConfigKey, conn.ProjectID, w, "identity.unbind"); err != nil {
			return err
		}
		_, err = t.event("", conn.ProjectID, "identity.unbound", fmt.Sprintf("Unbound external actor %s on %s from %s", externalActorID, conn.ID, bound), w, "ok",
			map[string]any{"connectionId": conn.ID, "externalActorId": externalActorID, "principalId": bound})
		return err
	})
}

// grantedProjects lists every project in which principalID holds any grant.
func (t *tc) grantedProjects(principalID string) ([]string, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT project_id FROM principal_grants WHERE principal_id=? ORDER BY project_id`, principalID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetStartPolicy sets which signalKinds may start work with a write lease
// without a ruling. Loosening or tightening, it is human-only: the governed
// never edits what governs it.
//
// It is the per-project fallback for a project the policy document (Config API
// resource "policy", startPolicies) names no rule for. Once the document governs
// a project this command is refused rather than silently ignored: the document
// is then the one place its start policy is set.
func (e *Engine) SetStartPolicy(ctx context.Context, c Caller, projectID string, autostart []contract.SignalKind, requireVerified bool) error {
	ks := make([]string, 0, len(autostart))
	for _, k := range autostart {
		if !k.Valid() {
			return invalid("bad_signal_kind", "signalKind %q is not in the closed set", k)
		}
		ks = append(ks, string(k))
	}
	return e.run(ctx, func(t *tc) error {
		w, err := t.authorizeTier(c, projectID, "", contract.TierPolicyLoosen, "policy.start_gate")
		if err != nil {
			return err
		}
		rules, err := t.effectiveStartRules()
		if err != nil {
			return err
		}
		if startManaged(rules, projectID) {
			return &Error{Kind: KindConflict, Code: "start_policy_config_managed", Message: fmt.Sprintf("project %s start policy is set by the policy config document; change it there", projectID)}
		}
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO start_policies(project_id, autostart_kinds, require_verified, updated_by, updated_at) VALUES (?,?,?,?,?)
			ON CONFLICT(project_id) DO UPDATE SET autostart_kinds=excluded.autostart_kinds, require_verified=excluded.require_verified, updated_by=excluded.updated_by, updated_at=excluded.updated_at`,
			projectID, strings.Join(ks, ","), b2i(requireVerified), c.PrincipalID, t.now); err != nil {
			return err
		}
		_, err = t.event("", projectID, "policy.start_gate_set", fmt.Sprintf("Start gate autostart kinds set to [%s]", strings.Join(ks, ",")), w, "ok", map[string]any{"requireVerified": requireVerified})
		return err
	})
}

// RegisterHost records a host and the harness drivers it can run, taken from
// the registry (opaque IDs) together with the capabilities each can enforce.
// It is the local bootstrap path: the quotas given are used only when the host
// row is first created. Re-registering never changes configured quotas (not
// even downwards): only UpdateHostQuota, a human-only audited command, does,
// so a restart can neither loosen nor silently revert an operator's setting.
// Re-registering refreshes the label, harnesses, capabilities and heartbeat of
// a live host; a partitioned host stays partitioned until it heartbeats with
// its held leases (HostHeartbeat) and a dead host stays dead.
func (e *Engine) RegisterHost(ctx context.Context, hostID, label string, quotaLimit, openTasksLimit int) error {
	if hostID == "" {
		return invalid("missing_fields", "hostId is required")
	}
	if quotaLimit < 0 || openTasksLimit < 0 {
		return invalid("bad_quota", "quotaLimit and openTasksLimit must not be negative")
	}
	var ids []string
	caps := map[string][]string{}
	if e.hr != nil {
		ids = e.hr.IDs()
		for _, id := range ids {
			cs, err := e.hr.Capabilities(id)
			if err != nil {
				return err
			}
			list := []string{}
			for _, c := range cs.List() {
				list = append(list, string(c))
			}
			caps[id] = list
		}
	}
	return e.run(ctx, func(t *tc) error {
		var status string
		err := t.tx.QueryRowContext(t.ctx, `SELECT status FROM hosts WHERE host_id=?`, hostID).Scan(&status)
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if !exists {
			if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO hosts(host_id, label, status, last_heartbeat_at, harnesses, capabilities, quota_limit, open_tasks_limit) VALUES (?,?,?,?,?,?,?,?)`,
				hostID, label, "online", t.now, mustJSON(ids), mustJSON(caps), quotaLimit, openTasksLimit); err != nil {
				return err
			}
		} else if status == "online" {
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE hosts SET label=?, last_heartbeat_at=?, harnesses=?, capabilities=? WHERE host_id=?`, label, t.now, mustJSON(ids), mustJSON(caps), hostID); err != nil {
				return err
			}
		} else if _, err := t.tx.ExecContext(t.ctx, `UPDATE hosts SET label=?, harnesses=?, capabilities=? WHERE host_id=?`, label, mustJSON(ids), mustJSON(caps), hostID); err != nil {
			return err
		}
		if _, err := t.event("", "", "host.registered", fmt.Sprintf("Host %s registered with harnesses %v", hostID, ids), who{surface: "core"}, "ok", map[string]any{"hostId": hostID, "existing": exists, "status": status}); err != nil {
			return err
		}
		if !exists {
			_, err = t.schedule()
		}
		return err
	})
}

// AdmitSeat applies the Harness Enforcement Ceiling and the write gate to a
// seat request. It reads only capabilities and the task's ledger authority;
// the driver ID is an opaque key. A refusal is recorded.
func (e *Engine) AdmitSeat(ctx context.Context, taskID, driverID string, a harness.Authority) error {
	if e.hr == nil {
		return invalid("no_harness_registry", "engine has no harness registry")
	}
	return e.run(ctx, func(t *tc) error {
		// A seat admission is a natural boundary: queued lateral and loosen config changes take effect now.
		if err := t.promoteConfig(); err != nil {
			return err
		}
		var project string
		var writeAuth int
		err := t.tx.QueryRowContext(t.ctx, `SELECT project_id, write_authority FROM tasks WHERE task_id=? AND status<>'done'`, taskID).Scan(&project, &writeAuth)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound("unknown_task", "no live task %q", taskID)
		}
		if err != nil {
			return err
		}
		w := who{surface: "core", channel: "seat_admission"}
		if !a.ReadOnly && writeAuth == 0 {
			return t.deny(taskID, project, w, "seat.admit", "no_write_authority", "task holds no write lease; only a read-only seat may be admitted")
		}
		if err := e.hr.CheckCeiling(driverID, a); err != nil {
			var ce *harness.CeilingError
			if errors.As(err, &ce) {
				return t.deny(taskID, project, w, "seat.admit", "harness_ceiling", ce.Error())
			}
			return invalid("unknown_driver", "%v", err)
		}
		_, err = t.event(taskID, project, "seat.admitted", fmt.Sprintf("Seat admitted on driver %s (readOnly=%v)", driverID, a.ReadOnly), w, "ok", map[string]any{"driver": driverID})
		return err
	})
}

// RecordReceipt stores a connector's DeliveryReceipt. Receipts are what echo
// filtering later matches against, and they drive the outbox:
//
//   - Idempotent: a receipt for the same (connection, deliveryKey, status,
//     attemptedAt) is a no-op, so a connector may safely re-post it.
//   - delivered is terminal and monotonic: once a key has a delivered receipt
//     the outbox row is closed, and a late retryable_error, permanent_error or
//     delivery_uncertain receipt is stored for audit but never reopens the
//     delivery, raises an alert, or downgrades the status.
//   - permanent_error closes the row (no more attempts; fallback may follow);
//     retryable_error and delivery_uncertain release the claim and schedule
//     the next attempt after the backoff.
//   - A delivery_uncertain receipt flagged RetriesStopped on an ExternalWriteback
//     parks the row (terminal): the connector refused a blind retry, so Core
//     must not lease it again. The receipt and the alert remain.
func (e *Engine) RecordReceipt(ctx context.Context, r contract.DeliveryReceipt) error {
	if r.SchemaVersion != contract.SchemaVersion || r.DeliveryKey == "" || r.ConnectionID == "" || !r.Status.Valid() {
		return invalid("bad_receipt", "schemaVersion, deliveryKey, connectionId and a valid status are required")
	}
	if err := parseTime("attemptedAt", r.AttemptedAt); err != nil {
		return err
	}
	attemptedAt, _ := time.Parse(time.RFC3339, r.AttemptedAt) // validated above
	return e.run(ctx, func(t *tc) error {
		attempted := t.now
		if !attemptedAt.IsZero() {
			attempted = attemptedAt.UnixMilli()
		}
		var project, intentType string
		var attempts int
		err := t.tx.QueryRowContext(t.ctx, `SELECT c.project_id, o.attempt_count, o.intent_type FROM outbox o JOIN connections c ON c.connection_id=o.connection_id WHERE o.delivery_key=? AND o.connection_id=?`, r.DeliveryKey, r.ConnectionID).Scan(&project, &attempts, &intentType)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound("unknown_delivery", "no outbox delivery %q on connection %q", r.DeliveryKey, r.ConnectionID)
		}
		if err != nil {
			return err
		}
		already, err := t.hasDelivered(r.DeliveryKey, r.ConnectionID)
		if err != nil {
			return err
		}
		var errText any
		if r.Error != nil {
			errText = *r.Error
		}
		res, err := t.tx.ExecContext(t.ctx, `INSERT OR IGNORE INTO delivery_receipts(delivery_key, connection_id, status, external_message_id, external_thread_id, attempted_at, error, recorded_at) VALUES (?,?,?,?,?,?,?,?)`,
			r.DeliveryKey, r.ConnectionID, string(r.Status), r.ExternalMessageID, r.ExternalThreadID, attempted, errText, t.now)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil // the same attempt was already recorded
		}
		sys := who{surface: SurfaceConnector, channel: r.ConnectionID}
		if already && r.Status != contract.DeliveryDelivered {
			_, err := t.event("", project, "delivery.receipt_late", fmt.Sprintf("%s %s after delivered; ignored for status", r.DeliveryKey, r.Status), sys, "info", map[string]any{"status": r.Status})
			return err
		}
		outcome := "ok"
		if r.Status != contract.DeliveryDelivered {
			outcome = "info"
		}
		if _, err := t.event("", project, "delivery.receipt", fmt.Sprintf("%s %s", r.DeliveryKey, r.Status), sys, outcome, map[string]any{"status": r.Status}); err != nil {
			return err
		}
		switch r.Status {
		case contract.DeliveryDelivered, contract.DeliveryPermanentError:
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE outbox SET terminal=1, claimed_at=NULL, claim_owner='', claim_expires_at=NULL WHERE delivery_key=?`, r.DeliveryKey); err != nil {
				return err
			}
			if err := t.enqueueLateClosed(r.ConnectionID, r.DeliveryKey, r); err != nil {
				return err
			}
		default:
			if r.Status == contract.DeliveryUncertain && r.RetriesStopped && intentType == contract.IntentExternalWriteback {
				// The connector refused a blind retry (neither idempotent nor
				// reconcilable): park the intent. It is never claimed again, so
				// receipts, events and attempts stop growing; the receipt and the
				// alert below stay visible for reconciliation.
				if _, err := t.tx.ExecContext(t.ctx, `UPDATE outbox SET terminal=1, claimed_at=NULL, claim_owner='', claim_expires_at=NULL WHERE delivery_key=?`, r.DeliveryKey); err != nil {
					return err
				}
				if _, err := t.event("", project, "delivery.parked", fmt.Sprintf("%s parked after attempt %d: blind retries stopped, reconciliation needed", r.DeliveryKey, attempts), sys, "info", map[string]any{"deliveryKey": r.DeliveryKey, "attempts": attempts}); err != nil {
					return err
				}
				break
			}
			next := t.now + t.e.backoff(attempts).Milliseconds()
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE outbox SET claimed_at=NULL, claim_owner='', claim_expires_at=NULL, next_attempt_at=MAX(next_attempt_at, ?) WHERE delivery_key=? AND terminal=0`, next, r.DeliveryKey); err != nil {
				return err
			}
		}
		if r.Status == contract.DeliveryUncertain || r.Status == contract.DeliveryPermanentError {
			return t.alert(project, "warn", "delivery_uncertain", r.DeliveryKey, fmt.Sprintf("Delivery %s is %s; reconciliation needed.", r.DeliveryKey, r.Status))
		}
		return nil
	})
}

// hasDelivered reports whether a delivered receipt exists for the key.
func (t *tc) hasDelivered(deliveryKey, connID string) (bool, error) {
	var n int
	err := t.tx.QueryRowContext(t.ctx, `SELECT EXISTS(SELECT 1 FROM delivery_receipts WHERE delivery_key=? AND connection_id=? AND status='delivered')`, deliveryKey, connID).Scan(&n)
	return n == 1, err
}

// ConnectionSettings is what a connector worker needs to run one connection:
// where to deliver and how hard it may push, plus the breaker state last reported.
type ConnectionSettings struct {
	ConnectionID  string
	ConnectorType string
	ProjectID     string
	Enabled       bool
	// TargetChannelID is the effective target channel (the bound external
	// tenant when no explicit target is set); TargetThreadID may be empty.
	TargetChannelID string
	TargetThreadID  string
	RateLimit       contract.RateLimitConfig
	CircuitBreaker  contract.CircuitBreakerConfig
	Health          contract.ConnectionHealth
	// CircuitChangedAt is the unix-ms time CircuitState last changed (0 = never).
	CircuitChangedAt int64
}

// ConnectionConfig returns the worker-facing settings of a connection,
// including a disabled one (the worker needs to know it is disabled).
func (e *Engine) ConnectionConfig(ctx context.Context, connID string) (ConnectionSettings, error) {
	var c ConnectionSettings
	var en int
	var tenant, state string
	err := e.st.DB().QueryRowContext(ctx, `SELECT connection_id, connector_type, project_id, enabled, external_tenant_id, target_channel_id, target_thread_id,
		rate_limit_rpm, rate_burst, cb_consecutive_failures, cb_cooldown_sec, circuit_state, consecutive_failures, circuit_changed_at
		FROM connections WHERE connection_id=?`, connID).Scan(&c.ConnectionID, &c.ConnectorType, &c.ProjectID, &en, &tenant, &c.TargetChannelID, &c.TargetThreadID,
		&c.RateLimit.RPM, &c.RateLimit.Burst, &c.CircuitBreaker.ConsecutiveFailures, &c.CircuitBreaker.CooldownSec, &state, &c.Health.ConsecutiveFailures, &c.CircuitChangedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return c, notFound("unknown_connection", "connection %q is not bound", connID)
	}
	if err != nil {
		return c, err
	}
	c.Enabled, c.Health.CircuitState = en == 1, contract.CircuitState(state)
	if c.TargetChannelID == "" {
		c.TargetChannelID = tenant
	}
	return c, nil
}

// ReportConnectionHealth persists the circuit-breaker state a connector worker
// observed. A transition is recorded in the ledger; opening the circuit raises
// a visible alert. A repeat of the stored state only refreshes the failure count.
func (e *Engine) ReportConnectionHealth(ctx context.Context, connID string, h contract.ConnectionHealth) error {
	if !h.CircuitState.Valid() {
		return invalid("bad_circuit_state", "circuitState %q must be closed, open or half_open", h.CircuitState)
	}
	if h.ConsecutiveFailures < 0 {
		return invalid("bad_failure_count", "consecutiveFailures must not be negative")
	}
	return e.run(ctx, func(t *tc) error {
		conn, err := t.loadConnection(connID)
		if err != nil {
			return err
		}
		var prev string
		if err := t.tx.QueryRowContext(t.ctx, `SELECT circuit_state FROM connections WHERE connection_id=?`, connID).Scan(&prev); err != nil {
			return err
		}
		if prev == string(h.CircuitState) {
			_, err := t.tx.ExecContext(t.ctx, `UPDATE connections SET consecutive_failures=? WHERE connection_id=?`, h.ConsecutiveFailures, connID)
			return err
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE connections SET circuit_state=?, consecutive_failures=?, circuit_changed_at=? WHERE connection_id=?`,
			string(h.CircuitState), h.ConsecutiveFailures, t.now, connID); err != nil {
			return err
		}
		if _, err := t.event("", conn.ProjectID, "connection.circuit_changed", fmt.Sprintf("Connection %s circuit %s -> %s", connID, prev, h.CircuitState), who{surface: SurfaceConnector, channel: connID}, "info",
			map[string]any{"from": prev, "to": h.CircuitState, "consecutiveFailures": h.ConsecutiveFailures, "lastError": h.LastError}); err != nil {
			return err
		}
		if h.CircuitState == contract.CircuitOpen {
			return t.alert(conn.ProjectID, "warn", "circuit_open", fmt.Sprintf("%s@%d", connID, t.now), fmt.Sprintf("Connection %s circuit opened after %d consecutive failures.", connID, h.ConsecutiveFailures))
		}
		return nil
	})
}

// PendingDeliveries is a read-only peek at the outbox DecisionDelivery intents
// for a connection that still need delivering (it claims nothing and ignores
// backoff, leases and ExternalWriteback). Connector workers use ClaimOutbound.
// A row is listed while its decision is open at that revision and no delivered
// receipt exists; IsRetry is set when an attempt already happened.
func (e *Engine) PendingDeliveries(ctx context.Context, connectionID string, limit int) ([]contract.DecisionDelivery, error) {
	rows, err := e.st.DB().QueryContext(ctx, `SELECT o.payload, EXISTS(SELECT 1 FROM delivery_receipts r WHERE r.delivery_key=o.delivery_key) FROM outbox o
		JOIN decisions d ON d.decision_id=o.decision_id AND d.revision=o.decision_revision AND d.status='open'
		WHERE o.connection_id=? AND o.intent_type='DecisionDelivery'
		AND NOT EXISTS (SELECT 1 FROM delivery_receipts r WHERE r.delivery_key=o.delivery_key AND r.status='delivered')
		ORDER BY o.rowid LIMIT ?`, connectionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []contract.DecisionDelivery
	for rows.Next() {
		var payload string
		var tried int
		if err := rows.Scan(&payload, &tried); err != nil {
			return nil, err
		}
		var d contract.DecisionDelivery
		if err := json.Unmarshal([]byte(payload), &d); err != nil {
			return nil, err
		}
		d.IsRetry = tried == 1
		out = append(out, d)
	}
	return out, rows.Err()
}
