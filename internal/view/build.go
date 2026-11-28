package view

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/store"
)

// ErrUnknownPrincipal is returned when the principal is not in the ledger.
var ErrUnknownPrincipal = errors.New("view: unknown principal")

const recentEventLimit = 20

// recordedAssumptionLimit bounds one task's assumptions in the view; Core caps
// the OPEN ones at the same number, so only a long-closed backlog is clipped.
const recordedAssumptionLimit = 100

var columns = []Column{
	{Status: "active", Label: "Active"},
	{Status: "parked_needs_decision", Label: "Needs Decision"},
	{Status: "parked_blocked", Label: "Blocked"},
	{Status: "parked_waiting", Label: "Waiting (CI / Quota)"},
	{Status: "frozen_partition", Label: "Partition Frozen"},
	{Status: "done", Label: "Done"},
}

// Build computes the ViewDoc for principalID at now. It never writes.
func Build(ctx context.Context, st *store.Store, principalID string, now time.Time) (Doc, error) {
	conn, err := st.DB().Conn(ctx)
	if err != nil {
		return Doc{}, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA query_only=ON`); err != nil {
		return Doc{}, err
	}
	// Restore even on error paths; the pool has exactly one connection.
	defer conn.ExecContext(context.Background(), `PRAGMA query_only=OFF`)
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return Doc{}, err
	}
	defer tx.Rollback()
	b := &builder{ctx: ctx, tx: tx}
	doc, err := b.build(principalID, now)
	if err != nil {
		return Doc{}, err
	}
	// Etag is a content hash of the doc with the volatile fields blanked, so
	// identical state yields an identical etag and any visible change flips it.
	doc.SnapshotEtag, doc.GeneratedAt = "", 0
	raw, err := json.Marshal(doc)
	if err != nil {
		return Doc{}, err
	}
	sum := sha256.Sum256(raw)
	var seq int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM events`).Scan(&seq); err != nil {
		return Doc{}, err
	}
	doc.SnapshotEtag = fmt.Sprintf("etag_%d_%s_%s", seq, hex.EncodeToString(sum[:6]), principalID)
	doc.GeneratedAt = now.UnixMilli()
	return doc, nil
}

type builder struct {
	ctx context.Context
	tx  *sql.Tx
}

type grantSet map[string]map[contract.AuthorityTier]bool // project -> tiers

func (b *builder) build(principalID string, now time.Time) (Doc, error) {
	doc := Doc{Version: Version, GeneratedAt: now.UnixMilli()}
	var kind string
	err := b.tx.QueryRowContext(b.ctx, `SELECT kind FROM principals WHERE principal_id=?`, principalID).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return doc, ErrUnknownPrincipal
	}
	if err != nil {
		return doc, err
	}
	pk := contract.PrincipalKind(kind)
	grants := grantSet{}
	rows, err := b.tx.QueryContext(b.ctx, `SELECT project_id, tiers FROM principal_grants WHERE principal_id=? ORDER BY project_id`, principalID)
	if err != nil {
		return doc, err
	}
	scopes := []string{}
	loosen := false
	for rows.Next() {
		var p, tiers string
		if err := rows.Scan(&p, &tiers); err != nil {
			rows.Close()
			return doc, err
		}
		scopes = append(scopes, p)
		grants[p] = map[contract.AuthorityTier]bool{}
		for _, s := range strings.Split(tiers, ",") {
			if s != "" {
				grants[p][contract.AuthorityTier(s)] = true
			}
		}
		if pk == contract.PrincipalHuman && grants[p][contract.TierPolicyLoosen] {
			loosen = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return doc, err
	}
	roles := []string{}
	if len(scopes) > 0 {
		roles = append(roles, "decision_owner")
	}
	if loosen {
		roles = append(roles, "operator")
	}
	doc.Principal = Principal{PrincipalID: principalID, PrincipalKind: kind, Roles: roles, ProjectScopes: scopes}

	canRule := func(project string, tier contract.AuthorityTier) bool {
		return grants[project][tier] && (!tier.HumanOnly() || pk == contract.PrincipalHuman)
	}
	inScope := func(project string) bool { _, ok := grants[project]; return ok }

	inbox, err := b.inbox(inScope, canRule)
	if err != nil {
		return doc, err
	}
	doc.DecisionInbox = inbox
	decideTasks := map[string]bool{}
	for _, it := range inbox {
		if len(it.AllowedActions) > 0 {
			decideTasks[it.TaskID] = true
		}
	}

	canOperate := func(project string) bool {
		return pk == contract.PrincipalHuman && grants[project][contract.TierPolicyLoosen]
	}
	boardRows, archived, err := b.rows(inScope, canOperate, decideTasks, inbox)
	if err != nil {
		return doc, err
	}
	doc.Board = Board{Columns: columns, Rows: boardRows}

	doc.Tabs = tabs(scopes, boardRows, archived)
	doc.Summary = summarize(boardRows, archived, inbox)

	if doc.Hosts, err = b.hosts(loosen); err != nil {
		return doc, err
	}
	for _, h := range doc.Hosts {
		switch contract.HostStatus(h.Status) {
		case contract.HostOnline, contract.HostDraining:
			doc.Summary.HostsOnline++
		default:
			doc.Summary.HostsDegraded++
		}
		if contract.HostStatus(h.Status) != contract.HostDead {
			doc.Summary.SlotsUsed += h.QuotaUsed
			doc.Summary.SlotsCapacity += h.QuotaLimit
		}
	}
	if doc.Connections, doc.Summary.DeliveryUncertain, err = b.connections(inScope); err != nil {
		return doc, err
	}
	if doc.Alerts, err = b.alerts(inScope); err != nil {
		return doc, err
	}
	doc.Details = map[string]TaskDetail{}
	for _, r := range boardRows {
		evs, err := b.recentEvents(r.TaskID)
		if err != nil {
			return doc, err
		}
		asm, err := b.recordedAssumptions(r.TaskID)
		if err != nil {
			return doc, err
		}
		seats, err := b.activeSeats(r.TaskID)
		if err != nil {
			return doc, err
		}
		doc.Details[r.TaskID] = TaskDetail{ActiveSeats: seats, RecordedAssumptions: asm, RecentEvents: evs}
	}
	return doc, nil
}

func summarize(rows []Row, archived int, inbox []InboxItem) Summary {
	var s Summary
	for _, r := range rows {
		switch {
		case r.Status == "active":
			s.TasksActive++
		case r.Status != "done":
			s.TasksParked++
		}
	}
	s.TasksArchivedRecent = archived
	s.OpenDecisions = len(inbox)
	for _, it := range inbox {
		if it.EscalationKind == string(contract.EscalationBlocked) {
			s.OpenBlockers++
		}
	}
	return s
}

func tabs(scopes []string, rows []Row, archived int) []Tab {
	live := 0
	per := map[string]int{}
	for _, r := range rows {
		if r.Status != "done" {
			live++
			per[r.ProjectID]++
		}
	}
	out := []Tab{{ID: "all", Label: "All Active", Count: live}}
	for _, p := range scopes {
		out = append(out, Tab{ID: p, Label: p, Count: per[p]})
	}
	return append(out, Tab{ID: "archived", Label: "Archived", Count: archived})
}

// activeSeats are the seat ids of a task that hold an active slot right now (on
// any host), sorted, read in the same snapshot as the rest of the document.
// Never nil.
func (b *builder) activeSeats(taskID string) ([]string, error) {
	rs, err := b.tx.QueryContext(b.ctx, `SELECT DISTINCT seat_id FROM seat_slots WHERE task_id=? AND state='active' ORDER BY seat_id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []string{}
	for rs.Next() {
		var id string
		if err := rs.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rs.Err()
}

// maxWaitingIDs bounds the decision ids a waiting reason names.
const maxWaitingIDs = 5

// waitingOn is the waiting reason of a task parked on open decisions: every one
// of them (bounded), never only the first.
func waitingOn(items []InboxItem) string {
	ids := make([]string, 0, len(items))
	for i, it := range items {
		if i == maxWaitingIDs {
			ids = append(ids, fmt.Sprintf("+%d more", len(items)-maxWaitingIDs))
			break
		}
		ids = append(ids, it.DecisionID)
	}
	reason := "Waiting on " + strings.Join(ids, ", ")
	if len(items) > 1 {
		reason += fmt.Sprintf(" (%d open decisions)", len(items))
	}
	return reason
}

// earliestExpiry is the soonest expiresAt of the decisions (nil when none has one).
func earliestExpiry(items []InboxItem) *int64 {
	var out *int64
	for _, it := range items {
		if it.ExpiresAt != nil && (out == nil || *it.ExpiresAt < *out) {
			v := *it.ExpiresAt
			out = &v
		}
	}
	return out
}

func (b *builder) rows(inScope, canOperate func(string) bool, decideTasks map[string]bool, inbox []InboxItem) ([]Row, int, error) {
	waiting := map[string][]InboxItem{}
	for _, it := range inbox {
		waiting[it.TaskID] = append(waiting[it.TaskID], it)
	}
	rs, err := b.tx.QueryContext(b.ctx, `SELECT task_id, project_id, ref_kind, ref_id, ref_url, title, status, lifecycle_tier, write_authority, lease_epoch, updated_at,
		home_host_id, COALESCE(stop_state,''), wait_deadline_at, waiting_reason, queued_at IS NOT NULL, archive_grace_until IS NOT NULL, archive_claimed_at IS NOT NULL,
		topology_shape, evidence_floor_status, required_reviewers
		FROM tasks ORDER BY created_at, task_id`)
	if err != nil {
		return nil, 0, err
	}
	defer rs.Close()
	out := []Row{}
	archived := 0
	for rs.Next() {
		var r Row
		var wa, queued, grace, claimed, required int
		var stop, reason, floorStatus string
		var deadline sql.NullInt64
		if err := rs.Scan(&r.TaskID, &r.ProjectID, &r.ExternalRef.Kind, &r.ExternalRef.ID, &r.ExternalRef.URL, &r.Title, &r.Status, &r.LifecycleTier, &wa, &r.LeaseEpoch, &r.UpdatedAt,
			&r.HomeHostID, &stop, &deadline, &reason, &queued, &grace, &claimed, &r.TopologyShape, &floorStatus, &required); err != nil {
			return nil, 0, err
		}
		if !inScope(r.ProjectID) {
			continue
		}
		if r.LifecycleTier == "ARCHIVED" || r.LifecycleTier == "PURGED" {
			archived++
			continue
		}
		r.WriteAuthority = wa == 1
		r.AllowedActions = []string{}
		// The floor is only stated once facts were evaluated (a status exists).
		if floorStatus != "" {
			r.EvidenceFloorStatus = floorStatus
			r.EvidenceFloor = string(contract.TopologyForReviewers(required))
		}
		if stop != "" {
			s := stop
			r.StopState = &s
		}
		switch {
		case r.Status == "frozen_partition":
			r.WaitingReason = "host_partitioned"
			if deadline.Valid {
				v := deadline.Int64
				r.WaitDeadlineAt = &v
			}
		case r.Status == "parked_waiting":
			r.WaitingReason = reason
		}
		// A frozen task waits on its host first: the partition reason and deadline
		// stand, whatever decisions are also open.
		if items := waiting[r.TaskID]; len(items) > 0 && r.Status != "frozen_partition" {
			r.WaitingReason = waitingOn(items)
			r.WaitDeadlineAt = earliestExpiry(items)
		}
		if decideTasks[r.TaskID] {
			r.AllowedActions = append(r.AllowedActions, "decide")
		}
		if canOperate(r.ProjectID) {
			// The same function Core validates TaskCommand with: the hint cannot promise what Core refuses.
			for _, c := range contract.AllowedTaskCommands(contract.TaskFacts{Status: r.Status, LifecycleTier: r.LifecycleTier, StopState: contract.StopState(stop), HomeHostID: r.HomeHostID,
				WriteAuthority: r.WriteAuthority, Queued: queued == 1, ArchiveGrace: grace == 1, ArchiveClaimed: claimed == 1}) {
				r.AllowedActions = append(r.AllowedActions, string(c))
			}
		}
		out = append(out, r)
	}
	return out, archived, rs.Err()
}

func (b *builder) inbox(inScope func(string) bool, canRule func(string, contract.AuthorityTier) bool) ([]InboxItem, error) {
	rs, err := b.tx.QueryContext(b.ctx, `SELECT d.decision_id, d.revision, d.task_id, d.project_id, d.escalation_kind, d.authority_tier, d.status, d.created_at, d.expires_at,
		r.summary, r.evidence, r.choices, r.default_choice_id, r.cost_of_waiting
		FROM decisions d JOIN decision_revisions r ON r.decision_id=d.decision_id AND r.revision=d.revision
		WHERE d.status='open' ORDER BY d.created_at, d.decision_id`)
	if err != nil {
		return nil, err
	}
	type raw struct {
		it       InboxItem
		ev, ch   string
		tier     contract.AuthorityTier
		expiresN sql.NullInt64
	}
	var list []raw
	for rs.Next() {
		var x raw
		var tier string
		if err := rs.Scan(&x.it.DecisionID, &x.it.DecisionRevision, &x.it.TaskID, &x.it.ProjectID, &x.it.EscalationKind, &tier, &x.it.Status, &x.it.CreatedAt, &x.expiresN,
			&x.it.Summary, &x.ev, &x.ch, &x.it.DefaultChoiceID, &x.it.CostOfWaiting); err != nil {
			rs.Close()
			return nil, err
		}
		x.tier = contract.AuthorityTier(tier)
		x.it.AuthorityTier = tier
		list = append(list, x)
	}
	rs.Close()
	if err := rs.Err(); err != nil {
		return nil, err
	}
	out := []InboxItem{}
	for _, x := range list {
		if !inScope(x.it.ProjectID) {
			continue
		}
		it := x.it
		if x.expiresN.Valid {
			v := x.expiresN.Int64
			it.ExpiresAt = &v
		}
		if err := json.Unmarshal([]byte(x.ev), &it.Evidence); err != nil {
			return nil, err
		}
		var cs []contract.Choice
		if err := json.Unmarshal([]byte(x.ch), &cs); err != nil {
			return nil, err
		}
		it.Choices = make([]Choice, len(cs))
		for i, c := range cs {
			it.Choices[i] = Choice{ChoiceID: c.ChoiceID, Label: c.Label}
		}
		it.AllowedActions = []string{}
		if canRule(it.ProjectID, x.tier) {
			it.AllowedActions = append(it.AllowedActions, "resolve_decision")
		}
		if err := b.decorateDelivery(&it); err != nil {
			return nil, err
		}
		if it.PendingAmendments, err = b.amendments(it.DecisionID, it.DecisionRevision); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, nil
}

// decorateDelivery derives primaryChannel and deliveryStatus from the
// current revision's primary outbox row and its receipts:
//
//   - delivered is monotonic: once any delivered receipt exists the status is
//     "delivered", whatever late receipts followed.
//   - Otherwise a latest uncertain/permanent receipt reads "delivery_uncertain"
//     so a human sees it before expiry, and anything else reads "pending".
//   - A primary that is not delivered while Core has an active fallback
//     delivery for this revision (queued, or delivered, and not itself
//     permanently failed) reads "failed_fallback_active".
func (b *builder) decorateDelivery(it *InboxItem) error {
	var key, conn string
	err := b.tx.QueryRowContext(b.ctx, `SELECT delivery_key, connection_id FROM outbox WHERE decision_id=? AND decision_revision=? AND delivery_role='primary'`, it.DecisionID, it.DecisionRevision).Scan(&key, &conn)
	if errors.Is(err, sql.ErrNoRows) {
		it.DeliveryStatus = "pending"
		return nil
	}
	if err != nil {
		return err
	}
	it.PrimaryChannel = conn
	st, err := b.keyStatus(key)
	if err != nil {
		return err
	}
	switch st {
	case string(contract.DeliveryDelivered):
		it.DeliveryStatus = "delivered"
		return nil
	case string(contract.DeliveryUncertain), string(contract.DeliveryPermanentError):
		it.DeliveryStatus = "delivery_uncertain"
	default:
		it.DeliveryStatus = "pending"
	}
	rows, err := b.tx.QueryContext(b.ctx, `SELECT delivery_key FROM outbox WHERE decision_id=? AND decision_revision=? AND delivery_role='fallback'`, it.DecisionID, it.DecisionRevision)
	if err != nil {
		return err
	}
	var fallbacks []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			rows.Close()
			return err
		}
		fallbacks = append(fallbacks, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range fallbacks {
		fst, err := b.keyStatus(k)
		if err != nil {
			return err
		}
		if fst != string(contract.DeliveryPermanentError) {
			it.DeliveryStatus = "failed_fallback_active"
			break
		}
	}
	return nil
}

// keyStatus is the effective receipt status of a delivery key: "delivered"
// when any delivered receipt exists (terminal, monotonic), else the latest
// receipt's status, else "" when nothing was recorded.
func (b *builder) keyStatus(key string) (string, error) {
	var n int
	if err := b.tx.QueryRowContext(b.ctx, `SELECT EXISTS(SELECT 1 FROM delivery_receipts WHERE delivery_key=? AND status='delivered')`, key).Scan(&n); err != nil {
		return "", err
	}
	if n == 1 {
		return string(contract.DeliveryDelivered), nil
	}
	var st string
	err := b.tx.QueryRowContext(b.ctx, `SELECT status FROM delivery_receipts WHERE delivery_key=? ORDER BY receipt_id DESC LIMIT 1`, key).Scan(&st)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return st, err
}

func (b *builder) amendments(decisionID string, rev int) ([]PendingAmendment, error) {
	rs, err := b.tx.QueryContext(b.ctx, `SELECT amendment_id, COALESCE(principal_id,''), untrusted_text, at FROM amendments WHERE decision_id=? AND decision_revision=? ORDER BY at, amendment_id`, decisionID, rev)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []PendingAmendment{}
	for rs.Next() {
		var a PendingAmendment
		if err := rs.Scan(&a.AmendmentID, &a.PrincipalID, &a.UntrustedText, &a.At); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rs.Err()
}

// hosts lists the registered hosts with live, SQL-derived usage: quotaUsed is
// the COUNT of active seat slots and openTasksCount the live tasks homed there,
// never a stored counter. operator is a human holding policy_loosen somewhere;
// only such a principal is shown host commands (Core re-checks on every write).
func (b *builder) hosts(operator bool) ([]Host, error) {
	rs, err := b.tx.QueryContext(b.ctx, `SELECT h.host_id, h.label, h.status, h.draining, h.last_heartbeat_at, h.harnesses, h.quota_limit, h.open_tasks_limit,
		(SELECT COUNT(*) FROM seat_slots s WHERE s.host_id=h.host_id AND s.state='active'),
		(SELECT COUNT(*) FROM tasks k WHERE k.home_host_id=h.host_id AND k.status<>'done' AND k.lifecycle_tier IN ('ACTIVE','PARKED'))
		FROM hosts h ORDER BY h.host_id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Host{}
	for rs.Next() {
		var h Host
		var hs, stored string
		var draining int
		if err := rs.Scan(&h.HostID, &h.Label, &stored, &draining, &h.LastHeartbeatAt, &hs, &h.QuotaLimit, &h.OpenTasksLimit, &h.QuotaUsed, &h.OpenTasksCount); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(hs), &h.Harnesses); err != nil {
			return nil, err
		}
		if h.Harnesses == nil {
			h.Harnesses = []string{}
		}
		status := contract.EffectiveHostStatus(stored, draining == 1)
		h.Status = string(status)
		h.AllowedActions = []string{}
		if operator {
			switch status {
			case contract.HostOnline:
				h.AllowedActions = []string{"drain", "update_quota"}
			case contract.HostDraining:
				h.AllowedActions = []string{"undrain", "update_quota"}
			case contract.HostPartitioned:
				h.AllowedActions = []string{"declare_dead", "update_quota"}
			}
		}
		out = append(out, h)
	}
	return out, rs.Err()
}

// liveOutbox restricts an outbox alias to deliveries that still matter.
//
//   - A DecisionDelivery is live while its decision is open AND still at the
//     revision the delivery was written for, exactly the set
//     engine.PendingDeliveries serves. Closing or amending a decision therefore
//     clears its backlog, any delivery_uncertain degradation and any lastError
//     that came from it.
//   - An ExternalWriteback is live unless it is an upsert_status_card that a
//     newer card of the same task on the same connection replaced (latest wins,
//     as in Core's claim). A writeback that failed or was parked stays live
//     until it is delivered: nothing else resolves it, so it must stay visible.
const liveOutbox = `((o.intent_type='DecisionDelivery' AND EXISTS (SELECT 1 FROM decisions d WHERE d.decision_id=o.decision_id AND d.status='open' AND d.revision=o.decision_revision))
	OR (o.intent_type='ExternalWriteback' AND NOT (json_extract(o.payload,'$.action')='upsert_status_card' AND o.rowid < COALESCE((SELECT MAX(n.rowid) FROM outbox n
		WHERE n.connection_id=o.connection_id AND n.task_id=o.task_id AND n.intent_type='ExternalWriteback' AND json_extract(n.payload,'$.action')='upsert_status_card'),0))))`

// undelivered is true for an outbox alias whose key has no delivered receipt.
// delivered is terminal, so such a key never counts as uncertain or errored.
const undelivered = `NOT EXISTS (SELECT 1 FROM delivery_receipts d WHERE d.delivery_key=o.delivery_key AND d.connection_id=o.connection_id AND d.status='delivered')`

// pending is a live, undelivered outbox row that is still queued: not terminal,
// so a worker may yet claim it. A parked or permanently failed row is not queued.
const pending = `(o.intent_type='DecisionDelivery' OR o.terminal=0)`

func (b *builder) connections(inScope func(string) bool) ([]Connection, int, error) {
	rs, err := b.tx.QueryContext(b.ctx, `SELECT c.connection_id, c.connector_type, c.project_id, c.enabled, c.circuit_state,
		(SELECT COUNT(*) FROM outbox o WHERE o.connection_id=c.connection_id AND `+liveOutbox+` AND `+undelivered+` AND `+pending+`),
		(SELECT COUNT(*) FROM outbox o WHERE o.connection_id=c.connection_id AND `+liveOutbox+` AND `+undelivered+` AND (SELECT r.status FROM delivery_receipts r WHERE r.delivery_key=o.delivery_key AND r.connection_id=o.connection_id ORDER BY r.receipt_id DESC LIMIT 1) IN ('delivery_uncertain','permanent_error')),
		COALESCE((SELECT r.error FROM delivery_receipts r JOIN outbox o ON o.delivery_key=r.delivery_key AND o.connection_id=r.connection_id
			WHERE r.connection_id=c.connection_id AND r.error IS NOT NULL AND `+liveOutbox+` AND `+undelivered+` ORDER BY r.receipt_id DESC LIMIT 1),'')
		FROM connections c ORDER BY c.connection_id`)
	if err != nil {
		return nil, 0, err
	}
	defer rs.Close()
	out := []Connection{}
	total := 0
	for rs.Next() {
		var c Connection
		var en int
		if err := rs.Scan(&c.ConnectionID, &c.ConnectorType, &c.ProjectID, &en, &c.CircuitState, &c.QueueDepth, &c.DeliveryUncertain, &c.LastError); err != nil {
			return nil, 0, err
		}
		if !inScope(c.ProjectID) {
			continue
		}
		c.Status = "healthy"
		if en == 0 {
			c.Status = "disabled"
		} else if c.DeliveryUncertain > 0 || c.CircuitState == string(contract.CircuitOpen) || c.CircuitState == string(contract.CircuitHalfOpen) {
			c.Status = "degraded"
		}
		c.AllowedActions = []string{}
		total += c.DeliveryUncertain
		out = append(out, c)
	}
	return out, total, rs.Err()
}

// alerts lists the alerts that are still true. delivery_uncertain,
// circuit_open and no_fallback_channel are raised once, when the trouble starts;
// they stop being shown once the condition they describe has resolved, so a
// recovered system never prints a stale alert next to a healthy connection.
func (b *builder) alerts(inScope func(string) bool) ([]Alert, error) {
	rs, err := b.tx.QueryContext(b.ctx, `SELECT alert_id, COALESCE(project_id,''), severity, kind, subject_id, message, created_at FROM alerts ORDER BY created_at DESC, alert_id LIMIT 200`)
	if err != nil {
		return nil, err
	}
	var list []Alert
	var projects []string
	for rs.Next() {
		var a Alert
		var project string
		if err := rs.Scan(&a.AlertID, &project, &a.Severity, &a.Kind, &a.SubjectID, &a.Message, &a.CreatedAt); err != nil {
			rs.Close()
			return nil, err
		}
		list = append(list, a)
		projects = append(projects, project)
	}
	rs.Close()
	if err := rs.Err(); err != nil {
		return nil, err
	}
	out := []Alert{}
	for i, a := range list {
		if projects[i] != "" && !inScope(projects[i]) {
			continue
		}
		live, err := b.alertLive(a)
		if err != nil {
			return nil, err
		}
		if live {
			out = append(out, a)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out, nil
}

// alertLive reports whether the condition an alert describes still holds.
// Kinds without a recovery notion (and subjects that no longer resolve) stay.
//
//   - delivery_uncertain (subject: the delivery key): resolved once the key has
//     a delivered receipt, once its DecisionDelivery's decision closed or moved
//     to a newer revision, or once a status card was replaced by a newer one.
//   - circuit_open (subject: <connectionId>@<unix ms>): resolved once the
//     connection's circuit is closed again.
//   - no_fallback_channel (subject: the primary delivery key): resolved once the
//     decision closed or moved on, or a fallback delivery exists for the revision.
func (b *builder) alertLive(a Alert) (bool, error) {
	switch a.Kind {
	case "delivery_uncertain":
		var rows, live int
		err := b.tx.QueryRowContext(b.ctx, `SELECT COUNT(*), COALESCE(SUM(`+liveOutbox+` AND `+undelivered+`),0) FROM outbox o WHERE o.delivery_key=?`, a.SubjectID).Scan(&rows, &live)
		return rows == 0 || live > 0, err
	case "circuit_open":
		conn := a.SubjectID
		if i := strings.LastIndexByte(conn, '@'); i >= 0 {
			conn = conn[:i]
		}
		var state string
		err := b.tx.QueryRowContext(b.ctx, `SELECT circuit_state FROM connections WHERE connection_id=?`, conn).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		if err != nil || state == string(contract.CircuitClosed) {
			return false, err
		}
		// One alert per open episode: when the circuit re-opened, only the newest
		// alert of the connection describes the current trouble.
		var newest int64
		err = b.tx.QueryRowContext(b.ctx, `SELECT COALESCE(MAX(created_at),0) FROM alerts WHERE kind='circuit_open' AND substr(subject_id,1,length(?)+1)=?||'@'`, conn, conn).Scan(&newest)
		return a.CreatedAt >= newest, err
	case "host_partition":
		// subject: <hostId>@<partitionedAt>. Live while that very partition lasts.
		host, at, ok := splitSubject(a.SubjectID)
		if !ok {
			return true, nil
		}
		var status string
		var partitionedAt sql.NullInt64
		err := b.tx.QueryRowContext(b.ctx, `SELECT status, partitioned_at FROM hosts WHERE host_id=?`, host).Scan(&status, &partitionedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil && status == "partitioned" && partitionedAt.Valid && partitionedAt.Int64 == at, err
	case "partition_ttl_expired":
		// subject: <taskId>@<waitDeadlineAt>. Live while the task is still frozen on that deadline.
		task, at, ok := splitSubject(a.SubjectID)
		if !ok {
			return true, nil
		}
		var n int
		err := b.tx.QueryRowContext(b.ctx, `SELECT COUNT(*) FROM tasks WHERE task_id=? AND status='frozen_partition' AND wait_deadline_at=?`, task, at).Scan(&n)
		return n > 0, err
	case "archive_checkpoint_failed", "archive_teardown_failed":
		// subject: <taskId>@<unix ms>. Live until the task is archived by a later
		// attempt, or a new archive is requested (which clears the failed one).
		task, _, ok := splitSubject(a.SubjectID)
		if !ok {
			return true, nil
		}
		var n int
		err := b.tx.QueryRowContext(b.ctx, `SELECT COUNT(*) FROM tasks WHERE task_id=? AND lifecycle_tier IN ('ACTIVE','PARKED') AND archive_grace_until IS NULL AND archive_claimed_at IS NULL`, task).Scan(&n)
		return n > 0, err
	case "no_fallback_channel":
		var rows, live int
		err := b.tx.QueryRowContext(b.ctx, `SELECT COUNT(*), COALESCE(SUM(`+liveOutbox+` AND NOT EXISTS (SELECT 1 FROM outbox f WHERE f.decision_id=o.decision_id AND f.decision_revision=o.decision_revision AND f.delivery_role='fallback')),0)
			FROM outbox o WHERE o.delivery_key=?`, a.SubjectID).Scan(&rows, &live)
		return rows == 0 || live > 0, err
	}
	return true, nil
}

// splitSubject splits "<id>@<unix ms>".
func splitSubject(s string) (string, int64, bool) {
	i := strings.LastIndexByte(s, '@')
	if i < 0 {
		return "", 0, false
	}
	n, err := strconv.ParseInt(s[i+1:], 10, 64)
	return s[:i], n, err == nil
}

// recordedAssumptions are the task's assumptions oldest first (the newest
// recordedAssumptionLimit of them), never nil so the JSON is [] when none.
func (b *builder) recordedAssumptions(taskID string) ([]contract.Assumption, error) {
	rs, err := b.tx.QueryContext(b.ctx, `SELECT assumption_id, text, status FROM task_assumptions WHERE task_id=? ORDER BY rowid DESC LIMIT ?`, taskID, recordedAssumptionLimit)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []contract.Assumption{}
	for rs.Next() {
		var a contract.Assumption
		if err := rs.Scan(&a.ID, &a.Text, &a.Status); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := rs.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

func (b *builder) recentEvents(taskID string) ([]Event, error) {
	// A seat's streamed output lines are the tail's business (TailView): here they
	// would crowd the lifecycle and decision events out of the bounded window.
	rs, err := b.tx.QueryContext(b.ctx, `SELECT seq, at, kind, summary FROM events WHERE task_id=? AND kind<>'seat.activity.output' ORDER BY seq DESC LIMIT ?`, taskID, recentEventLimit)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var evs []Event
	for rs.Next() {
		var e Event
		if err := rs.Scan(&e.Seq, &e.At, &e.Kind, &e.Summary); err != nil {
			return nil, err
		}
		evs = append(evs, e)
	}
	if err := rs.Err(); err != nil {
		return nil, err
	}
	// ascending, as in the spec example
	for i, j := 0, len(evs)-1; i < j; i, j = i+1, j-1 {
		evs[i], evs[j] = evs[j], evs[i]
	}
	if evs == nil {
		evs = []Event{}
	}
	return evs, nil
}
