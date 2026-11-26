// Package core is Wolong's deterministic control plane: one writer, one
// ledger, one transaction per transition. It never branches on connector
// vendor or harness names: connectorType and driver IDs are opaque strings
// that are stored and echoed, and harness authority is reasoned about only
// through capabilities.
package core

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/store"
)

// Surfaces a closure can arrive through.
const (
	SurfaceOperatorAPI = "operator_api"
	SurfaceConnector   = "connector"
)

// Options configures an Engine.
type Options struct {
	// Now is the clock; defaults to time.Now.
	Now func() time.Time
	// Harnesses resolves seat admission by capability; may be nil until seats are used.
	Harnesses *harness.Registry
	// DecisionTTL is how long a decision stays open before an expiry alert.
	// Expiry never closes it. Defaults to 24h.
	DecisionTTL time.Duration
	// PortalBaseURL is the Operator API base URL placed in DecisionDelivery
	// portalUrl (as <base>/v1/decisions/<decisionId>). Defaults to
	// DefaultPortalBaseURL.
	PortalBaseURL string
	// FallbackBefore is how long before a decision's expiresAt a still-failed
	// primary delivery triggers a fallback delivery on a secondary connection.
	// A permanent_error triggers it immediately regardless. Defaults to 1h.
	FallbackBefore time.Duration
	// RetryBackoff is the delay before attempt n+1 after attempt n (n>=1)
	// failed. Defaults to 5s doubling per attempt, capped at 5m.
	RetryBackoff func(attempt int) time.Duration
	// HeartbeatTimeout is how long a host may stay silent before SweepHosts
	// marks it partitioned, and the window within which declare_dead treats a
	// host as still reachable. Defaults to 30s.
	HeartbeatTimeout time.Duration
	// PartitionTTL is the visible wait deadline given to tasks frozen by a
	// partition. Expiry raises an alert; it never transfers authority.
	// Defaults to 15m.
	PartitionTTL time.Duration
	// ArchiveGrace is the undo window between an archive request and the
	// checkpoint/teardown. Defaults to 2m.
	ArchiveGrace time.Duration
	// PurgeRetention is how long an ARCHIVED task is kept before PURGED.
	// Defaults to 7 days.
	PurgeRetention time.Duration
	// LifecycleClaimTTL is how long a lifecycle sweep's claim on a task holds
	// before another sweep may take it over (a crashed sweep). Defaults to 5m.
	LifecycleClaimTTL time.Duration
}

// DefaultPortalBaseURL is the local daemon's default listen address.
const DefaultPortalBaseURL = "http://127.0.0.1:7420"

// Engine is the single-writer Core.
type Engine struct {
	st  *store.Store
	now func() time.Time
	hr  *harness.Registry
	ttl time.Duration
	// portal is the normalized portal base URL (no trailing slash).
	portal         string
	fallbackBefore time.Duration
	backoff        func(attempt int) time.Duration

	heartbeatTimeout, partitionTTL, archiveGrace, purgeRetention, lifecycleClaimTTL time.Duration

	subMu sync.Mutex
	subs  map[chan struct{}]struct{}
}

// DefaultFallbackBefore is the default pre-expiry fallback threshold.
const DefaultFallbackBefore = time.Hour

// defaultBackoff doubles from 5s per failed attempt, capped at 5 minutes.
func defaultBackoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := 5 * time.Second
	for i := 1; i < attempt && d < 5*time.Minute; i++ {
		d *= 2
	}
	if d > 5*time.Minute {
		d = 5 * time.Minute
	}
	return d
}

// New builds an Engine over an open store.
func New(st *store.Store, o Options) *Engine {
	e := &Engine{st: st, now: o.Now, hr: o.Harnesses, ttl: o.DecisionTTL, portal: strings.TrimRight(o.PortalBaseURL, "/")}
	if e.now == nil {
		e.now = time.Now
	}
	if e.ttl == 0 {
		e.ttl = 24 * time.Hour
	}
	if e.portal == "" {
		e.portal = DefaultPortalBaseURL
	}
	e.fallbackBefore, e.backoff = o.FallbackBefore, o.RetryBackoff
	if e.fallbackBefore <= 0 {
		e.fallbackBefore = DefaultFallbackBefore
	}
	if e.backoff == nil {
		e.backoff = defaultBackoff
	}
	dflt := func(v *time.Duration, given, def time.Duration) {
		if *v = given; *v <= 0 {
			*v = def
		}
	}
	dflt(&e.heartbeatTimeout, o.HeartbeatTimeout, 30*time.Second)
	dflt(&e.partitionTTL, o.PartitionTTL, 15*time.Minute)
	dflt(&e.archiveGrace, o.ArchiveGrace, 2*time.Minute)
	dflt(&e.purgeRetention, o.PurgeRetention, 7*24*time.Hour)
	dflt(&e.lifecycleClaimTTL, o.LifecycleClaimTTL, 5*time.Minute)
	return e
}

// Caller is an authenticated Operator API principal. Core loads the
// principalKind from the ledger; it is never taken from the caller.
type Caller struct {
	PrincipalID string
}

// who attributes a ledger event.
type who struct {
	principalID string
	kind        contract.PrincipalKind
	surface     string
	channel     string
}

// tc is one open ledger transaction.
type tc struct {
	e   *Engine
	ctx context.Context
	tx  *sql.Tx
	now int64 // unix ms
}

// run executes fn as one transaction. A nil error commits. A persisted
// *Error (a recorded denial or conflict) commits its audit rows and is then
// returned. Anything else rolls back.
func (e *Engine) run(ctx context.Context, fn func(*tc) error) error {
	tx, err := e.st.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	t := &tc{e: e, ctx: ctx, tx: tx, now: e.now().UnixMilli()}
	err = fn(t)
	if err == nil {
		if err := tx.Commit(); err != nil {
			return err
		}
		e.notify()
		return nil
	}
	var ee *Error
	if errors.As(err, &ee) && ee.persist {
		if cerr := tx.Commit(); cerr != nil {
			return cerr
		}
		e.notify() // the recorded denial's audit rows are committed state
		return ee
	}
	tx.Rollback()
	return err
}

// Subscribe registers for change notifications and returns the channel and an
// idempotent unsubscribe. A value is sent only AFTER a ledger transaction has
// committed, so a subscriber that reacts by reading never observes uncommitted
// state. The channel has capacity 1 and sends coalesce: a subscriber that is
// slow sees at most one pending signal covering every commit since it last
// looked, and a slow subscriber can never block a writer. The signal carries no
// data; the subscriber re-reads. Unsubscribe does not close the channel.
func (e *Engine) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	e.subMu.Lock()
	if e.subs == nil {
		e.subs = map[chan struct{}]struct{}{}
	}
	e.subs[ch] = struct{}{}
	e.subMu.Unlock()
	return ch, func() {
		e.subMu.Lock()
		delete(e.subs, ch)
		e.subMu.Unlock()
	}
}

// notify wakes every subscriber without ever blocking. It is called only after
// tx.Commit() succeeded.
func (e *Engine) notify() {
	e.subMu.Lock()
	defer e.subMu.Unlock()
	for ch := range e.subs {
		select {
		case ch <- struct{}{}:
		default: // a signal is already pending: coalesce
		}
	}
}

// recorded turns a failure into one whose audit rows survive.
func recorded(e *Error) *Error { e.persist = true; return e }

func newID(prefix string) string {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand failure is unrecoverable
	}
	return prefix + hex.EncodeToString(b[:])
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// event appends one immutable ledger/audit record and returns its seq.
func (t *tc) event(taskID, projectID, kind, summary string, w who, outcome string, detail any) (int64, error) {
	var task, proj any
	if taskID != "" {
		task = taskID
	}
	if projectID != "" {
		proj = projectID
	}
	if detail == nil {
		detail = map[string]any{}
	}
	res, err := t.tx.ExecContext(t.ctx, `INSERT INTO events(at, task_id, project_id, kind, summary, principal_id, principal_kind, surface, channel, outcome, detail)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`, t.now, task, proj, kind, summary, w.principalID, string(w.kind), w.surface, w.channel, outcome, mustJSON(detail))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// alert raises a visible alert once per (kind, subject).
func (t *tc) alert(projectID, severity, kind, subjectID, message string) error {
	var proj any
	if projectID != "" {
		proj = projectID
	}
	_, err := t.tx.ExecContext(t.ctx, `INSERT OR IGNORE INTO alerts(alert_id, project_id, severity, kind, subject_id, message, created_at)
		VALUES (?,?,?,?,?,?,?)`, newID("alrt_"), proj, severity, kind, subjectID, message, t.now)
	return err
}

// claimIngress records (connectionId, sourceEventId); false means duplicate.
func (t *tc) claimIngress(connID, sourceEventID, envelopeType string) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx, `INSERT OR IGNORE INTO ingress(connection_id, source_event_id, envelope_type, received_at) VALUES (?,?,?,?)`,
		connID, sourceEventID, envelopeType, t.now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// connection is a ConnectionBinding row. connectorType is opaque metadata.
type connection struct {
	ID, Type, ProjectID, Tenant string
	Enabled, Primary, Mirror    bool
}

// loadConnection loads a connection whether or not it is enabled.
func (t *tc) loadConnection(id string) (connection, error) {
	var c connection
	var en, pr, mi int
	err := t.tx.QueryRowContext(t.ctx, `SELECT connection_id, connector_type, project_id, external_tenant_id, enabled, primary_decision_channel, mirror_decision_status
		FROM connections WHERE connection_id=?`, id).Scan(&c.ID, &c.Type, &c.ProjectID, &c.Tenant, &en, &pr, &mi)
	if errors.Is(err, sql.ErrNoRows) {
		return c, notFound("unknown_connection", "connection %q is not bound", id)
	}
	if err != nil {
		return c, err
	}
	c.Enabled, c.Primary, c.Mirror = en == 1, pr == 1, mi == 1
	return c, nil
}

// ingressConnection loads the enabled connection an inbound envelope arrived
// on. A disabled connection is a recorded denial attributed to the connector
// (action names the attempted operation), written ONCE per (connectionId,
// sourceEventId): a connector retrying the same event gets the same denial
// without appending another audit row. The event is deliberately not claimed
// in the ingress ledger, so it is processed normally once the connection is
// re-enabled.
func (t *tc) ingressConnection(id, action, sourceEventID string) (connection, error) {
	c, err := t.loadConnection(id)
	if err != nil || c.Enabled {
		return c, err
	}
	msg := fmt.Sprintf("connection %q is disabled", id)
	res, err := t.tx.ExecContext(t.ctx, `INSERT OR IGNORE INTO ingress_denials(connection_id, source_event_id, denied_at) VALUES (?,?,?)`, id, sourceEventID, t.now)
	if err != nil {
		return c, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return c, &Error{Kind: KindDenied, Code: "connection_disabled", Message: msg} // already audited: not persisted again
	}
	return c, t.deny("", c.ProjectID, who{surface: SurfaceConnector, channel: id}, action, "connection_disabled", msg)
}

// operatorConnection loads a connection for an Operator API caller. The caller
// is authorized for tier in the connection's project BEFORE the disabled check,
// so a denial on a disabled connection is attributed to the operator, not to
// the connector.
func (t *tc) operatorConnection(id string, c Caller, tier contract.AuthorityTier, action string) (connection, who, error) {
	conn, err := t.loadConnection(id)
	if err != nil {
		return conn, who{}, err
	}
	w, err := t.authorizeTier(c, conn.ProjectID, "", tier, action)
	if err != nil {
		return conn, w, err
	}
	if !conn.Enabled {
		return conn, w, t.deny("", conn.ProjectID, w, action, "connection_disabled", fmt.Sprintf("connection %q is disabled", id))
	}
	return conn, w, nil
}

// principal is a ledger principal; kind is authoritative.
type principal struct {
	ID    string
	Kind  contract.PrincipalKind
	Tiers map[contract.AuthorityTier]bool // for a project; filled by grant()
}

func (t *tc) loadPrincipal(id string) (principal, bool, error) {
	var p principal
	var kind string
	err := t.tx.QueryRowContext(t.ctx, `SELECT principal_id, kind FROM principals WHERE principal_id=?`, id).Scan(&p.ID, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return p, false, nil
	}
	p.Kind = contract.PrincipalKind(kind)
	return p, err == nil, err
}

// grants reports whether principalID may rule on tier within projectID.
func (t *tc) grants(principalID, projectID string, tier contract.AuthorityTier) (bool, error) {
	var tiers string
	err := t.tx.QueryRowContext(t.ctx, `SELECT tiers FROM principal_grants WHERE principal_id=? AND project_id=?`, principalID, projectID).Scan(&tiers)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, s := range splitComma(tiers) {
		if contract.AuthorityTier(s) == tier {
			return true, nil
		}
	}
	return false, nil
}

func splitComma(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == ',' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func parseTime(field, s string) error {
	if _, err := time.Parse(time.RFC3339, s); err != nil {
		return invalid("bad_timestamp", "%s must be RFC3339: %v", field, err)
	}
	return nil
}

const maxText = 64 << 10

func checkText(field, s string) error {
	if len(s) > maxText {
		return invalid("text_too_large", "%s exceeds %d bytes", field, maxText)
	}
	return nil
}
