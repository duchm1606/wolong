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
}

// BindConnection creates or updates a binding. Creating, enabling or
// designating a primary decision channel is a Loosen: a human principal
// holding policy_loosen authority on the project, via the Operator API.
// (connectorType, externalTenantId, projectId) never change for a connectionId.
func (e *Engine) BindConnection(ctx context.Context, c Caller, b ConnectionBinding) error {
	if b.ConnectionID == "" || b.ConnectorType == "" || b.ProjectID == "" || b.ExternalTenantID == "" {
		return invalid("missing_fields", "connectionId, connectorType, projectId and externalTenantId are required")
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
		_, err = t.event("", b.ProjectID, "connection.bound", fmt.Sprintf("Connection %s bound (enabled=%v primary=%v)", b.ConnectionID, b.Enabled, b.PrimaryDecisionChannel), w, "ok", map[string]any{"connectionId": b.ConnectionID})
		return err
	})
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
		conn, err := t.connection(connectionID, "identity.bind")
		if err != nil {
			return err
		}
		w, err := t.authorizeTier(c, conn.ProjectID, "", contract.TierPolicyLoosen, "identity.bind")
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
		}
		// Re-binding the same principal is idempotent: the original binding row stands.
		_, err = t.event("", conn.ProjectID, "identity.bound", fmt.Sprintf("Bound external actor %s on %s to %s", externalActorID, conn.ID, principalID), w, "ok", map[string]any{"connectionId": conn.ID, "externalActorId": externalActorID})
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
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO start_policies(project_id, autostart_kinds, require_verified, updated_by, updated_at) VALUES (?,?,?,?,?)
			ON CONFLICT(project_id) DO UPDATE SET autostart_kinds=excluded.autostart_kinds, require_verified=excluded.require_verified, updated_by=excluded.updated_by, updated_at=excluded.updated_at`,
			projectID, strings.Join(ks, ","), b2i(requireVerified), c.PrincipalID, t.now); err != nil {
			return err
		}
		_, err = t.event("", projectID, "policy.start_gate_set", fmt.Sprintf("Start gate autostart kinds set to [%s]", strings.Join(ks, ",")), w, "ok", map[string]any{"requireVerified": requireVerified})
		return err
	})
}

// RegisterHost records this process's host and the harness drivers it can
// run, taken from the registry (opaque IDs).
func (e *Engine) RegisterHost(ctx context.Context, hostID, label string, quotaLimit, openTasksLimit int) error {
	if hostID == "" {
		return invalid("missing_fields", "hostId is required")
	}
	var ids []string
	if e.hr != nil {
		ids = e.hr.IDs()
	}
	return e.run(ctx, func(t *tc) error {
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO hosts(host_id, label, status, last_heartbeat_at, harnesses, quota_limit, open_tasks_limit) VALUES (?,?,?,?,?,?,?)
			ON CONFLICT(host_id) DO UPDATE SET label=excluded.label, status='online', last_heartbeat_at=excluded.last_heartbeat_at, harnesses=excluded.harnesses, quota_limit=excluded.quota_limit, open_tasks_limit=excluded.open_tasks_limit`,
			hostID, label, "online", t.now, mustJSON(ids), quotaLimit, openTasksLimit); err != nil {
			return err
		}
		_, err := t.event("", "", "host.registered", fmt.Sprintf("Host %s registered with harnesses %v", hostID, ids), who{surface: "core"}, "ok", map[string]any{"hostId": hostID})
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
// filtering later matches against.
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
		var project string
		err := t.tx.QueryRowContext(t.ctx, `SELECT c.project_id FROM outbox o JOIN connections c ON c.connection_id=o.connection_id WHERE o.delivery_key=? AND o.connection_id=?`, r.DeliveryKey, r.ConnectionID).Scan(&project)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound("unknown_delivery", "no outbox delivery %q on connection %q", r.DeliveryKey, r.ConnectionID)
		}
		if err != nil {
			return err
		}
		var errText any
		if r.Error != nil {
			errText = *r.Error
		}
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO delivery_receipts(delivery_key, connection_id, status, external_message_id, external_thread_id, attempted_at, error, recorded_at) VALUES (?,?,?,?,?,?,?,?)`,
			r.DeliveryKey, r.ConnectionID, string(r.Status), r.ExternalMessageID, r.ExternalThreadID, attempted, errText, t.now); err != nil {
			return err
		}
		outcome := "ok"
		if r.Status != contract.DeliveryDelivered {
			outcome = "info"
		}
		if _, err := t.event("", project, "delivery.receipt", fmt.Sprintf("%s %s", r.DeliveryKey, r.Status), who{surface: SurfaceConnector, channel: r.ConnectionID}, outcome, map[string]any{"status": r.Status}); err != nil {
			return err
		}
		if r.Status == contract.DeliveryUncertain || r.Status == contract.DeliveryPermanentError {
			return t.alert(project, "warn", "delivery_uncertain", r.DeliveryKey, fmt.Sprintf("Delivery %s is %s; reconciliation needed.", r.DeliveryKey, r.Status))
		}
		return nil
	})
}

// PendingDeliveries returns outbox DecisionDelivery intents for a connection
// that still need delivering: the decision is open at that revision and no
// delivered receipt exists. IsRetry is set when an attempt already happened.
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
