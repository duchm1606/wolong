package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"reflect"
	"sort"

	"github.com/duchoang/wolong/internal/contract"
)

// The Config API (docs/VIEW-PROJECTION.md section 6, CONCEPT.md Principle 7).
//
// Each (resource, key) is a versioned document: routing, policy and
// identity-bindings have one ("default"); connections has one per connectionId.
// A PUT carries the configRev the caller last read (expectedConfigRev):
//
//   - A mismatch is a recorded conflict (409) and mutates nothing but the audit.
//   - Core, not the caller, classifies the change by diffing it against what is
//     in force: tighten, lateral or loosen (mixed changes take the most
//     permissive direction). The caller cannot declare a direction.
//   - A tighten is effective in the same transaction, for a human or a service
//     principal. A lateral or loosen is saved and validated, queued in
//     config_pending, and applied at the next natural boundary (a task opening,
//     a seat admission or a placement); both are human-only in Milestone 4 and a
//     service principal is refused with a recorded denial.
//   - Every accepted update, promotion, denial and conflict is an immutable
//     ledger event (config.updated, config.promoted, config.denied,
//     config.conflict) naming (resource, resourceKey, configRev, direction,
//     status, actor).
//
// What is "in force" for the diff is the live truth the runtime reads, not the
// last stored document: a connection's settings, a host's quota and the
// identity_bindings table are changed by other commands too, so diffing against
// a stored copy could let a stale document classify a loosen as a tighten.

// Event kinds of the Config API.
const (
	EventConfigUpdated  = "config.updated"
	EventConfigPromoted = "config.promoted"
	EventConfigDenied   = "config.denied"
	EventConfigConflict = "config.conflict"
	// EventConfigSuperseded records queued changes discarded because another
	// command mutated the same live state out of band (BindIdentity,
	// UnbindIdentity, UpdateHostQuota, BindConnection): a stale queued document
	// must never resurrect what that command revoked or tightened.
	EventConfigSuperseded = "config.superseded"
)

// MaxHostQuota bounds a configured host quota; larger values are a typo, not a policy.
const MaxHostQuota = 10000

// ConfigPut is a validated-by-the-caller PUT: the resource, its key, the
// optimistic-concurrency token and the raw payload. Core decodes and validates
// the payload itself; it never trusts that the API layer did.
type ConfigPut struct {
	Resource contract.ConfigResource
	// Key is the connectionId for connections; "" or "default" for the rest.
	Key string
	// ExpectedRev is the configRev the caller last read for (Resource, Key).
	ExpectedRev int64
	Config      json.RawMessage
	Reason      string
}

var dirRank = map[contract.ConfigDirection]int{contract.DirectionTighten: 0, contract.DirectionLateral: 1, contract.DirectionLoosen: 2}

// diff accumulates the classification of one change. The direction starts at
// tighten: a change that alters nothing is harmless and applies at once.
type diff struct {
	dir   contract.ConfigDirection
	notes []string
	// bindPrincipals are the principals a loosening identity-binding change
	// newly lends an external account to.
	bindPrincipals []string
	// unbindPrincipals are the principals an identity-binding change removes an
	// account from (a removal, or the displaced side of a re-point).
	unbindPrincipals []string
	// bindTenants are the (connectorType, externalTenantId) pairs whose bindings
	// change; the caller must hold policy_loosen in a project of a connection on each.
	bindTenants [][2]string
	// startDirs is the direction of the change to each project's start policies,
	// computed by Core from the effective behaviour of the old and new rules.
	// Every project named here needs authority of its own (startPolicyAuthority).
	startDirs map[string]contract.ConfigDirection
	// floor is the direction a queued change was accepted at, document-wide. At
	// promotion it is only the fallback for a project whose own queued direction
	// is unknown (startFloor): one project's loosening must not raise what a
	// different project of the same document needs.
	floor contract.ConfigDirection
	// startFloor is, per project, the direction its start policies were accepted
	// at when the change was queued (the startDirs of the PUT, read back from its
	// config.updated event). At promotion it bars the live state moving from
	// lowering the authority that project needs, without letting a loosened
	// project A raise the bar for a tightened project B in the same document.
	startFloor map[string]contract.ConfigDirection
}

// touchesBindings reports whether the change creates, re-points or removes an
// identity binding. Every such change, removals included, is authorized like
// BindIdentity / UnbindIdentity.
func (d *diff) touchesBindings() bool { return len(d.bindTenants) > 0 }

func newDiff() *diff { return &diff{dir: contract.DirectionTighten} }

func (d *diff) raise(dir contract.ConfigDirection, format string, a ...any) {
	if dirRank[dir] > dirRank[d.dir] {
		d.dir = dir
	}
	d.notes = append(d.notes, fmt.Sprintf("%s: %s", dir, fmt.Sprintf(format, a...)))
}

// configKey normalizes a (resource, key) pair.
func configKey(res contract.ConfigResource, key string) (string, error) {
	if !res.Valid() {
		return "", invalid("unknown_config_resource", "unknown config resource %q", res)
	}
	if res.Keyed() {
		if key == "" {
			return "", invalid("missing_config_key", "%s needs a connectionId", res)
		}
		return key, nil
	}
	if key != "" && key != contract.DefaultConfigKey {
		return "", invalid("bad_config_key", "%s has a single document; it takes no key", res)
	}
	return contract.DefaultConfigKey, nil
}

// ---- read -------------------------------------------------------------------

// readTx runs fn on a read-only transaction. It writes nothing, raises no
// notification and records no audit row.
func (e *Engine) readTx(ctx context.Context, fn func(*tc) error) error {
	tx, err := e.st.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(&tc{e: e, ctx: ctx, tx: tx, now: e.now().UnixMilli()})
}

// authorizeConfigRead requires a principal known to the ledger that holds some
// grant in project (project "" means any project, for the documents that are
// not project-scoped). A refusal is not recorded: a read changes nothing.
func (t *tc) authorizeConfigRead(c Caller, project string) error {
	p, ok, err := t.loadPrincipal(c.PrincipalID)
	if err != nil {
		return err
	}
	if !ok {
		return &Error{Kind: KindDenied, Code: "unknown_principal", Message: "principal is not known to the ledger"}
	}
	n, err := t.countGrants(p.ID, project)
	if err != nil {
		return err
	}
	if n == 0 {
		return &Error{Kind: KindDenied, Code: "no_authority", Message: "principal has no authority over this configuration"}
	}
	return nil
}

func (t *tc) countGrants(principalID, project string) (int, error) {
	var n int
	var err error
	if project == "" {
		err = t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM principal_grants WHERE principal_id=?`, principalID).Scan(&n)
	} else {
		err = t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM principal_grants WHERE principal_id=? AND project_id=?`, principalID, project).Scan(&n)
	}
	return n, err
}

// GetConfig returns the current configRev, the effective document and every
// change still queued for the next boundary. A key that was never written reads
// as configRev 0 with a null Effective. Reading connections needs a grant in the
// connection's project; the other resources need a grant in any project.
func (e *Engine) GetConfig(ctx context.Context, c Caller, res contract.ConfigResource, key string) (contract.ConfigGetResponse, error) {
	var out contract.ConfigGetResponse
	key, err := configKey(res, key)
	if err != nil {
		return out, err
	}
	err = e.readTx(ctx, func(t *tc) error {
		project := ""
		if res.Keyed() {
			conn, err := t.loadConnection(key)
			if err != nil {
				// Do not reveal which connection ids exist to a caller with no grants.
				if p, ok, perr := t.loadPrincipal(c.PrincipalID); perr == nil && ok {
					if n, _ := t.countGrants(p.ID, ""); n == 0 {
						return &Error{Kind: KindDenied, Code: "no_authority", Message: "principal has no authority over this configuration"}
					}
				}
				return err
			}
			project = conn.ProjectID
		}
		if err := t.authorizeConfigRead(c, project); err != nil {
			return err
		}
		out, err = t.configDoc(res, key)
		return err
	})
	return out, err
}

// ListConnectionConfigs returns the config document of every connection in a
// project the caller holds a grant in, ordered by connectionId.
func (e *Engine) ListConnectionConfigs(ctx context.Context, c Caller) ([]contract.ConfigGetResponse, error) {
	out := []contract.ConfigGetResponse{}
	err := e.readTx(ctx, func(t *tc) error {
		if err := t.authorizeConfigRead(c, ""); err != nil {
			return err
		}
		rows, err := t.tx.QueryContext(t.ctx, `SELECT connection_id FROM connections WHERE project_id IN (SELECT project_id FROM principal_grants WHERE principal_id=?) ORDER BY connection_id`, c.PrincipalID)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range ids {
			d, err := t.configDoc(contract.ResourceConnections, id)
			if err != nil {
				return err
			}
			out = append(out, d)
		}
		return nil
	})
	return out, err
}

// configDoc assembles the GET answer for one key.
func (t *tc) configDoc(res contract.ConfigResource, key string) (contract.ConfigGetResponse, error) {
	d := contract.ConfigGetResponse{Version: contract.ConfigVersion, Resource: res, ResourceKey: key, Pending: []contract.PendingConfigChange{}}
	rev, body, err := t.configState(res, key)
	if err != nil {
		return d, err
	}
	d.EffectiveRev = rev
	if rev > 0 {
		d.Effective = json.RawMessage(body)
	}
	if d.ConfigRev, err = t.latestConfigRev(res, key); err != nil {
		return d, err
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT config_rev, direction, body, principal_id, created_at FROM config_pending WHERE resource=? AND resource_key=? ORDER BY config_rev`, string(res), key)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var p contract.PendingConfigChange
		var dir, body string
		if err := rows.Scan(&p.ConfigRev, &dir, &body, &p.ProposedBy, &p.ProposedAt); err != nil {
			return d, err
		}
		p.Direction, p.Config = contract.ConfigDirection(dir), json.RawMessage(body)
		d.Pending = append(d.Pending, p)
	}
	return d, rows.Err()
}

// configState is the effective revision and body (rev 0: never written).
func (t *tc) configState(res contract.ConfigResource, key string) (int64, string, error) {
	var rev int64
	var body string
	err := t.tx.QueryRowContext(t.ctx, `SELECT config_rev, body FROM config_state WHERE resource=? AND resource_key=?`, string(res), key).Scan(&rev, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", nil
	}
	return rev, body, err
}

// latestConfigRev is the latest accepted revision: the maximum across the
// effective state and the revision history, 0 when there is none.
func (t *tc) latestConfigRev(res contract.ConfigResource, key string) (int64, error) {
	var rev int64
	err := t.tx.QueryRowContext(t.ctx, `SELECT COALESCE(MAX(r),0) FROM (
		SELECT config_rev AS r FROM config_state WHERE resource=? AND resource_key=?
		UNION ALL SELECT config_rev FROM config_revisions WHERE resource=? AND resource_key=?)`, string(res), key, string(res), key).Scan(&rev)
	return rev, err
}

// ---- write ------------------------------------------------------------------

func cfgDetail(res contract.ConfigResource, key string, rev int64, dir contract.ConfigDirection, status, actor string) map[string]any {
	d := map[string]any{"resource": res, "resourceKey": key, "configRev": rev, "status": status, "actor": actor}
	if dir != "" {
		d["direction"] = dir
	}
	return d
}

// configDeny records a refused config write and returns the persisted denial.
func (t *tc) configDeny(project string, w who, res contract.ConfigResource, key string, rev int64, dir contract.ConfigDirection, code, msg string) error {
	detail := cfgDetail(res, key, rev, dir, "denied", w.principalID)
	detail["code"] = code
	if _, err := t.event("", project, EventConfigDenied, msg, w, "denied", detail); err != nil {
		return err
	}
	return recorded(&Error{Kind: KindDenied, Code: code, Message: msg})
}

// configConflict records a refused config write whose revision or state moved.
func (t *tc) configConflict(project string, w who, res contract.ConfigResource, key string, rev int64, dir contract.ConfigDirection, code, msg string) error {
	detail := cfgDetail(res, key, rev, dir, "conflict", w.principalID)
	detail["code"] = code
	if _, err := t.event("", project, EventConfigConflict, msg, w, "conflict", detail); err != nil {
		return err
	}
	return recorded(&Error{Kind: KindConflict, Code: code, Message: msg})
}

// PutConfig validates, classifies and applies (or queues) one config change.
// See the package comment above for the rules.
func (e *Engine) PutConfig(ctx context.Context, c Caller, req ConfigPut) (contract.ConfigPutResponse, error) {
	var out contract.ConfigPutResponse
	key, err := configKey(req.Resource, req.Key)
	if err != nil {
		return out, err
	}
	if req.ExpectedRev < 0 {
		return out, invalid("bad_expected_rev", "expectedConfigRev must not be negative")
	}
	decoded, err := contract.ValidateConfigPayload(req.Resource, req.Config)
	if err != nil {
		return out, invalid("invalid_config", "%v", err)
	}
	err = e.run(ctx, func(t *tc) error {
		w := who{principalID: c.PrincipalID, surface: SurfaceOperatorAPI, channel: SurfaceOperatorAPI}
		project := ""
		if req.Resource.Keyed() {
			conn, err := t.loadConnection(key)
			if err != nil {
				return err
			}
			project = conn.ProjectID
		}
		// 1. The caller must be a known principal with some grant over this document.
		p, ok, err := t.loadPrincipal(c.PrincipalID)
		if err != nil {
			return err
		}
		if !ok {
			return t.configDeny(project, w, req.Resource, key, 0, "", "unknown_principal", "principal is not known to the ledger")
		}
		w.kind = p.Kind
		n, err := t.countGrants(p.ID, project)
		if err != nil {
			return err
		}
		if n == 0 {
			return t.configDeny(project, w, req.Resource, key, 0, "", "no_authority", "principal has no authority over this configuration")
		}
		// 2. Semantic validation: nothing is written for a payload that cannot work.
		if err := t.validateConfig(req.Resource, key, decoded); err != nil {
			return err
		}
		// 3. Optimistic concurrency against the latest accepted revision.
		latest, err := t.latestConfigRev(req.Resource, key)
		if err != nil {
			return err
		}
		rev := latest + 1
		if req.ExpectedRev != latest {
			return t.configConflict(project, w, req.Resource, key, rev, "", "stale_config_rev",
				fmt.Sprintf("expectedConfigRev %d is not the latest accepted revision %d of %s/%s", req.ExpectedRev, latest, req.Resource, key))
		}
		// 4. Core, not the caller, decides the direction.
		d, err := t.classifyConfig(req.Resource, key, decoded)
		if err != nil {
			return err
		}
		// 5. Directional authority.
		if code, msg, err := t.configAuthority(c.PrincipalID, project, d); err != nil {
			return err
		} else if code != "" {
			return t.configDeny(project, w, req.Resource, key, rev, d.dir, code, msg)
		}
		if req.Resource.Keyed() {
			if err := t.checkPrimaryFree(key, project, decoded.(contract.ConnectionConfigPayload), w, req.Resource, rev, d.dir); err != nil {
				return err
			}
		}
		// 6. Persist.
		body := mustJSON(decoded)
		status := contract.StatusFor(d.dir)
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO config_revisions(resource, resource_key, config_rev, body, direction, status, principal_id, reason, created_at) VALUES (?,?,?,?,?,?,?,?,?)`,
			string(req.Resource), key, rev, body, string(d.dir), string(status), c.PrincipalID, req.Reason, t.now); err != nil {
			return err
		}
		var superseded []int64
		if status == contract.ApplyEffective {
			if err := t.applyConfig(req.Resource, key, decoded, c.PrincipalID); err != nil {
				return err
			}
			if err := t.setConfigState(req.Resource, key, rev, body, c.PrincipalID); err != nil {
				return err
			}
			// An older queued change must never be promoted over a newer effective revision.
			if superseded, err = t.dropPending(req.Resource, key, rev); err != nil {
				return err
			}
		} else if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO config_pending(resource, resource_key, config_rev, body, direction, principal_id, created_at) VALUES (?,?,?,?,?,?,?)`,
			string(req.Resource), key, rev, body, string(d.dir), c.PrincipalID, t.now); err != nil {
			return err
		}
		detail := cfgDetail(req.Resource, key, rev, d.dir, string(status), c.PrincipalID)
		detail["changes"] = d.notes
		if req.Reason != "" {
			detail["reason"] = req.Reason
		}
		if len(superseded) > 0 {
			detail["supersededRevs"] = superseded
		}
		if len(d.startDirs) > 0 {
			// The per-project direction is what a later promotion floors each project at.
			detail["startDirs"] = d.startDirs
		}
		if _, err := t.event("", project, EventConfigUpdated, fmt.Sprintf("Config %s/%s rev %d %s (%s) by %s", req.Resource, key, rev, d.dir, status, c.PrincipalID), w, "ok", detail); err != nil {
			return err
		}
		out = contract.ConfigPutResponse{Version: contract.ConfigVersion, Resource: req.Resource, ResourceKey: key, ConfigRev: rev, Direction: d.dir, Status: status}
		return nil
	})
	return out, err
}

func (t *tc) setConfigState(res contract.ConfigResource, key string, rev int64, body, by string) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO config_state(resource, resource_key, config_rev, body, updated_by, updated_at) VALUES (?,?,?,?,?,?)
		ON CONFLICT(resource, resource_key) DO UPDATE SET config_rev=excluded.config_rev, body=excluded.body, updated_by=excluded.updated_by, updated_at=excluded.updated_at`,
		string(res), key, rev, body, by, t.now)
	return err
}

// dropPending removes every queued revision up to and including rev and
// returns the revisions it dropped.
func (t *tc) dropPending(res contract.ConfigResource, key string, rev int64) ([]int64, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT config_rev FROM config_pending WHERE resource=? AND resource_key=? AND config_rev<=? ORDER BY config_rev`, string(res), key, rev)
	if err != nil {
		return nil, err
	}
	var gone []int64
	for rows.Next() {
		var r int64
		if err := rows.Scan(&r); err != nil {
			rows.Close()
			return nil, err
		}
		gone = append(gone, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_, err = t.tx.ExecContext(t.ctx, `DELETE FROM config_pending WHERE resource=? AND resource_key=? AND config_rev<=?`, string(res), key, rev)
	return gone, err
}

// configAuthority decides whether principalID may put the classified change in
// force; it returns a refusal (code, message) or "" when allowed, and an error
// only for a ledger failure. It writes nothing, so PutConfig records the denial
// itself while a boundary promotion (which runs inside another command's
// transaction) can drop the queued change and record its own audit row.
//
// A tighten needs nothing beyond the grant already checked (a service principal
// may tighten), except an identity-binding change: creating, re-pointing or
// REMOVING a binding is authorized exactly like BindIdentity / UnbindIdentity
// (human, policy_loosen in a project of a connection on the tenant and in every
// project of every principal bound or unbound). A lateral or loosen is
// human-only and needs policy_loosen (in the connection's project, or in any
// project for a document that is not project-scoped).
func (t *tc) configAuthority(principalID, project string, d *diff) (code, msg string, err error) {
	p, ok, err := t.loadPrincipal(principalID)
	if err != nil {
		return "", "", err
	}
	if !ok {
		return "unknown_principal", "principal is not known to the ledger", nil
	}
	if d.touchesBindings() {
		return t.bindingsAuthority(p, d)
	}
	if len(d.startDirs) > 0 {
		if code, msg, err := t.startPolicyAuthority(p, d); err != nil || code != "" {
			return code, msg, err
		}
	}
	if d.dir == contract.DirectionTighten {
		return "", "", nil
	}
	if p.Kind != contract.PrincipalHuman {
		return "human_principal_required", fmt.Sprintf("a %s config change requires a human principal; caller is %s", d.dir, p.Kind), nil
	}
	if project != "" {
		ok, err := t.grants(principalID, project, contract.TierPolicyLoosen)
		if err != nil {
			return "", "", err
		}
		if !ok {
			return "no_authority", fmt.Sprintf("principal has no policy_loosen authority in project %s", project), nil
		}
		return "", "", nil
	}
	var n int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM principal_grants WHERE principal_id=? AND (','||tiers||',') LIKE '%,policy_loosen,%'`, principalID).Scan(&n); err != nil {
		return "", "", err
	}
	if n == 0 {
		return "no_authority", "principal holds no policy_loosen authority in any project", nil
	}
	return "", "", nil
}

// bindingsAuthority mirrors BindIdentity and UnbindIdentity for a whole-document
// identity-bindings change. A binding is keyed by (connectorType, tenant,
// actor), not by project, so it lends the account everything its principal can
// do in every project: the caller must be able to loosen every project of every
// principal bound or unbound, and a project of some connection on each tenant
// (what naming that connection would require of the per-binding commands).
func (t *tc) bindingsAuthority(p principal, d *diff) (code, msg string, err error) {
	if p.Kind != contract.PrincipalHuman {
		return "human_principal_required", fmt.Sprintf("an identity-binding change requires a human principal; caller is %s", p.Kind), nil
	}
	affected := map[string]bool{}
	for _, list := range [][]string{d.bindPrincipals, d.unbindPrincipals} {
		for _, pid := range list {
			affected[pid] = true
		}
	}
	pids := make([]string, 0, len(affected))
	for pid := range affected {
		pids = append(pids, pid)
	}
	sort.Strings(pids)
	for _, pid := range pids {
		projects, err := t.grantedProjects(pid)
		if err != nil {
			return "", "", err
		}
		for _, pr := range projects {
			ok, err := t.grants(p.ID, pr, contract.TierPolicyLoosen)
			if err != nil {
				return "", "", err
			}
			if !ok {
				return "cross_project_authority", fmt.Sprintf("principal %s holds grants in project %s where the caller has no policy_loosen authority", pid, pr), nil
			}
		}
	}
	for _, tn := range d.bindTenants {
		rows, err := t.tx.QueryContext(t.ctx, `SELECT DISTINCT project_id FROM connections WHERE connector_type=? AND external_tenant_id=? ORDER BY project_id`, tn[0], tn[1])
		if err != nil {
			return "", "", err
		}
		var projects []string
		for rows.Next() {
			var pr string
			if err := rows.Scan(&pr); err != nil {
				rows.Close()
				return "", "", err
			}
			projects = append(projects, pr)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return "", "", err
		}
		held := false
		for _, pr := range projects {
			if held, err = t.grants(p.ID, pr, contract.TierPolicyLoosen); err != nil {
				return "", "", err
			} else if held {
				break
			}
		}
		if !held {
			return "no_authority", fmt.Sprintf("principal has no policy_loosen authority in the project of any connection on %s/%s", tn[0], tn[1]), nil
		}
	}
	return "", "", nil
}

// startPolicyAuthority checks every project whose start policies the change
// touches, one by one, so authority in one project never carries to another. A
// change that loosens or moves a project's rules is human-only and needs
// policy_loosen in that project; one that only tightens needs some grant in it
// (a service principal may tighten). The caller never names the direction: it
// is the one Core computed, raised to that project's own queued floor at a
// promotion.
func (t *tc) startPolicyAuthority(p principal, d *diff) (code, msg string, err error) {
	projects := make([]string, 0, len(d.startDirs))
	for pr := range d.startDirs {
		projects = append(projects, pr)
	}
	sort.Strings(projects)
	for _, pr := range projects {
		dir := d.startDirs[pr]
		floor := d.floor
		if d.startFloor != nil {
			floor = d.startFloor[pr] // a project the queued change did not touch has no floor
		}
		if dirRank[floor] > dirRank[dir] {
			dir = floor
		}
		if dir == contract.DirectionTighten {
			n, err := t.countGrants(p.ID, pr)
			if err != nil {
				return "", "", err
			}
			if n == 0 {
				return "no_authority", fmt.Sprintf("principal has no authority in project %s", pr), nil
			}
			continue
		}
		if p.Kind != contract.PrincipalHuman {
			return "human_principal_required", fmt.Sprintf("a %s start-policy change requires a human principal; caller is %s", dir, p.Kind), nil
		}
		ok, err := t.grants(p.ID, pr, contract.TierPolicyLoosen)
		if err != nil {
			return "", "", err
		}
		if !ok {
			return "no_authority", fmt.Sprintf("principal has no policy_loosen authority in project %s", pr), nil
		}
	}
	return "", "", nil
}

// supersedePending discards every queued change of (res, key) because another
// command has just mutated the same live state out of band, and records one
// immutable config.superseded event naming the dropped revisions. Without this
// a stale queued loosen would be promoted at the next boundary and silently
// undo the mutation (re-bind a revoked identity, re-raise a tightened quota,
// re-enable a disabled connection). It is a no-op when nothing is queued.
func (t *tc) supersedePending(res contract.ConfigResource, key, project string, w who, cause string) error {
	gone, err := t.dropPending(res, key, math.MaxInt64)
	if err != nil || len(gone) == 0 {
		return err
	}
	detail := cfgDetail(res, key, gone[len(gone)-1], "", "superseded", w.principalID)
	detail["supersededRevs"] = gone
	detail["cause"] = cause
	_, err = t.event("", project, EventConfigSuperseded, fmt.Sprintf("Queued config %s/%s revs %v discarded: superseded by %s", res, key, gone, cause), w, "ok", detail)
	return err
}

// ---- semantic validation ----------------------------------------------------

// validateConfig checks what the contract's shape check cannot: references to
// things that must exist. Routing is validated by capability lookup in the
// harness registry, never by driver name.
func (t *tc) validateConfig(res contract.ConfigResource, key string, decoded any) error {
	switch v := decoded.(type) {
	case contract.RoutingConfig:
		if len(v.Routes) > 0 && t.e.hr == nil {
			return invalid("no_harness_registry", "engine has no harness registry to validate routing against")
		}
		for _, r := range v.Routes {
			if _, err := t.e.hr.Capabilities(r.DriverID); err != nil {
				return invalid("unknown_driver", "route for role %q: %v", r.Role, err)
			}
		}
	case contract.PolicyConfig:
		for _, q := range v.HostQuotas {
			if q.Limit > MaxHostQuota {
				return invalid("bad_quota", "host %s quota %d exceeds the maximum %d", q.HostID, q.Limit, MaxHostQuota)
			}
			var n int
			if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM hosts WHERE host_id=?`, q.HostID).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return invalid("unknown_host", "host %q is not registered", q.HostID)
			}
		}
		for _, r := range v.StartPolicies {
			if r.ConnectionID == "" {
				continue
			}
			var project string
			err := t.tx.QueryRowContext(t.ctx, `SELECT project_id FROM connections WHERE connection_id=?`, r.ConnectionID).Scan(&project)
			if errors.Is(err, sql.ErrNoRows) {
				return invalid("unknown_connection", "start policy for project %s names connection %q, which is not bound", r.ProjectID, r.ConnectionID)
			}
			if err != nil {
				return err
			}
			if project != r.ProjectID {
				return invalid("connection_project_mismatch", "start policy for project %s names connection %q, which belongs to project %s", r.ProjectID, r.ConnectionID, project)
			}
		}
		for _, r := range v.BlastRadiusRules {
			for _, g := range r.PathGlobs {
				if _, err := path.Match(g, ""); err != nil {
					return invalid("bad_glob", "blast-radius rule %s: path glob %q is malformed", r.RuleID, g)
				}
			}
		}
	case contract.ConnectionConfigPayload:
		// shape was validated by the contract; the connection's existence by the caller.
	case contract.IdentityBindingsConfig:
		for _, b := range v.Bindings {
			p, ok, err := t.loadPrincipal(b.PrincipalID)
			if err != nil {
				return err
			}
			if !ok {
				return invalid("unknown_principal", "principal %q does not exist", b.PrincipalID)
			}
			if p.Kind != contract.PrincipalHuman {
				return invalid("binding_requires_human_principal", "only human principals may be bound to a chat identity (%s is %s)", b.PrincipalID, p.Kind)
			}
			var n int
			if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM connections WHERE connector_type=? AND external_tenant_id=?`, b.ConnectorType, b.ExternalTenantID).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return invalid("unknown_tenant", "no connection is bound to %s/%s", b.ConnectorType, b.ExternalTenantID)
			}
		}
	default:
		return invalid("unknown_config_resource", "unknown config resource %q", res)
	}
	return nil
}

// checkPrimaryFree refuses a connection document that would make a second
// enabled primary decision channel in the project (as BindConnection does).
func (t *tc) checkPrimaryFree(id, project string, p contract.ConnectionConfigPayload, w who, res contract.ConfigResource, rev int64, dir contract.ConfigDirection) error {
	if other, err := t.primaryTaken(id, project, p); err != nil {
		return err
	} else if other != "" {
		return t.configConflict(project, w, res, id, rev, dir, "primary_channel_taken", fmt.Sprintf("project already has primary decision channel %s", other))
	}
	return nil
}

func (t *tc) primaryTaken(id, project string, p contract.ConnectionConfigPayload) (string, error) {
	if !p.Enabled || !p.PrimaryDecisionChannel {
		return "", nil
	}
	var other string
	err := t.tx.QueryRowContext(t.ctx, `SELECT connection_id FROM connections WHERE project_id=? AND enabled=1 AND primary_decision_channel=1 AND connection_id<>?`, project, id).Scan(&other)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return other, err
}

// ---- classification ---------------------------------------------------------

// classifyConfig diffs the proposed document against what is in force and
// returns the direction. A change that alters nothing classifies as tighten.
func (t *tc) classifyConfig(res contract.ConfigResource, key string, decoded any) (*diff, error) {
	_, prevBody, err := t.configState(res, key)
	if err != nil {
		return nil, err
	}
	d := newDiff()
	switch v := decoded.(type) {
	case contract.RoutingConfig:
		var prev contract.RoutingConfig
		if prevBody != "" {
			if err := json.Unmarshal([]byte(prevBody), &prev); err != nil {
				return nil, err
			}
		}
		classifyRouting(d, prev, v)
	case contract.PolicyConfig:
		var prev contract.PolicyConfig
		if prevBody != "" {
			if err := json.Unmarshal([]byte(prevBody), &prev); err != nil {
				return nil, err
			}
		}
		if err := t.classifyPolicy(d, prev, v); err != nil {
			return nil, err
		}
	case contract.ConnectionConfigPayload:
		live, err := t.liveConnectionConfig(key)
		if err != nil {
			return nil, err
		}
		classifyConnection(d, live, v)
	case contract.IdentityBindingsConfig:
		live, err := t.liveBindings()
		if err != nil {
			return nil, err
		}
		classifyBindings(d, live, v)
	}
	return d, nil
}

// classifyRouting: dropping a route narrows what can be staffed (tighten);
// adding a route or swapping a role's driver, model or thinking level is a
// lateral move (CONCEPT.md: "swap model/harness/host route").
func classifyRouting(d *diff, prev, next contract.RoutingConfig) {
	old := map[string]contract.SeatRoute{}
	for _, r := range prev.Routes {
		old[r.Role] = r
	}
	seen := map[string]bool{}
	for _, r := range next.Routes {
		seen[r.Role] = true
		o, had := old[r.Role]
		switch {
		case !had:
			d.raise(contract.DirectionLateral, "route added for role %s", r.Role)
		case o != r:
			d.raise(contract.DirectionLateral, "route changed for role %s", r.Role)
		}
	}
	for _, r := range prev.Routes {
		if !seen[r.Role] {
			d.raise(contract.DirectionTighten, "route removed for role %s", r.Role)
		}
	}
}

// classifyPolicy: a quota is compared with the host's live quota (lower is a
// tighten, higher a loosen); dropping a managed quota entry changes no live
// value and is lateral. A new blast-radius rule only adds a requirement
// (tighten); removing one or editing it lowers or may lower the evidence
// floor, which cannot be ranked from a free-text floor, so it fails closed as a
// loosen.
func (t *tc) classifyPolicy(d *diff, prev, next contract.PolicyConfig) error {
	listed := map[string]bool{}
	for _, q := range next.HostQuotas {
		listed[q.HostID] = true
		var live int
		if err := t.tx.QueryRowContext(t.ctx, `SELECT quota_limit FROM hosts WHERE host_id=?`, q.HostID).Scan(&live); err != nil {
			return err
		}
		switch {
		case q.Limit < live:
			d.raise(contract.DirectionTighten, "host %s quota %d -> %d", q.HostID, live, q.Limit)
		case q.Limit > live:
			d.raise(contract.DirectionLoosen, "host %s quota %d -> %d", q.HostID, live, q.Limit)
		}
	}
	for _, q := range prev.HostQuotas {
		if !listed[q.HostID] {
			d.raise(contract.DirectionLateral, "host %s quota is no longer managed", q.HostID)
		}
	}
	old := map[string]contract.BlastRadiusRule{}
	for _, r := range prev.BlastRadiusRules {
		old[r.RuleID] = r
	}
	seen := map[string]bool{}
	for _, r := range next.BlastRadiusRules {
		seen[r.RuleID] = true
		o, had := old[r.RuleID]
		switch {
		case !had:
			d.raise(contract.DirectionTighten, "blast-radius rule %s added", r.RuleID)
		case !reflect.DeepEqual(o, r):
			d.raise(contract.DirectionLoosen, "blast-radius rule %s edited", r.RuleID)
		}
	}
	for _, r := range prev.BlastRadiusRules {
		if !seen[r.RuleID] {
			d.raise(contract.DirectionLoosen, "blast-radius rule %s removed", r.RuleID)
		}
	}
	classifyStartPolicies(d, prev.StartPolicies, next.StartPolicies)
	return nil
}

// startLevel ranks what a rule set lets a signal of kind do on one connection of
// a project: 0 nothing, 1 autostart when verified, 2 autostart even unverified.
func startLevel(rules []contract.StartPolicyRule, project, conn string, kind contract.SignalKind) int {
	r, ok := effectiveStartRule(rules, project, conn)
	if !ok || !r.Covers(project, conn, kind) {
		return 0
	}
	if r.VerifiedRequired() {
		return 1
	}
	return 2
}

// startSignature is a rule reduced to what it grants, so two spellings of the
// same rule compare equal.
func startSignature(r contract.StartPolicyRule) string {
	ks := make([]string, len(r.AutostartKinds))
	for i, k := range r.AutostartKinds {
		ks[i] = string(k)
	}
	sort.Strings(ks)
	return fmt.Sprintf("%v/%v", ks, r.VerifiedRequired())
}

// classifyStartPolicies classifies a start-policy change by what it does to
// behaviour, never by what the caller says. For each project whose rules differ
// it compares, for every connection either document names (and one it does not)
// and every kind either lists, what may autostart. More allowed, or verification
// dropped, is a loosen; less allowed, or verification added, is a tighten; a mix
// is a loosen. A rule added (or a connection widened) that changes no behaviour
// is still a loosen, and anything the comparison cannot rank fails closed as one.
// Removing a narrower rule that overrode a project-wide one therefore loosens.
func classifyStartPolicies(d *diff, prev, next []contract.StartPolicyRule) {
	scopes := func(rules []contract.StartPolicyRule) map[string]map[string]string {
		out := map[string]map[string]string{}
		for _, r := range rules {
			if out[r.ProjectID] == nil {
				out[r.ProjectID] = map[string]string{}
			}
			out[r.ProjectID][r.ConnectionID] = startSignature(r)
		}
		return out
	}
	po, pn := scopes(prev), scopes(next)
	projects := map[string]bool{}
	for pr := range po {
		projects[pr] = true
	}
	for pr := range pn {
		projects[pr] = true
	}
	names := make([]string, 0, len(projects))
	for pr := range projects {
		names = append(names, pr)
	}
	sort.Strings(names)
	for _, pr := range names {
		if reflect.DeepEqual(po[pr], pn[pr]) {
			continue
		}
		conns := map[string]bool{"": true}
		kinds := map[contract.SignalKind]bool{}
		added := false
		for _, rules := range [][]contract.StartPolicyRule{prev, next} {
			for _, r := range rules {
				if r.ProjectID != pr {
					continue
				}
				conns[r.ConnectionID] = true
				for _, k := range r.AutostartKinds {
					kinds[k] = true
				}
			}
		}
		for sc := range pn[pr] {
			if _, had := po[pr][sc]; !had {
				added = true
			}
		}
		more, less := false, false
		for c := range conns {
			for k := range kinds {
				o, n := startLevel(prev, pr, c, k), startLevel(next, pr, c, k)
				more, less = more || n > o, less || n < o
			}
		}
		dir := contract.DirectionLoosen
		note := "start policy loosened"
		switch {
		case more:
		case less:
			dir, note = contract.DirectionTighten, "start policy tightened"
		case !added:
			dir, note = contract.DirectionTighten, "start policy rule removed"
		}
		if d.startDirs == nil {
			d.startDirs = map[string]contract.ConfigDirection{}
		}
		d.startDirs[pr] = dir
		d.raise(dir, "%s for project %s", note, pr)
	}
}

// liveConnectionConfig reads the settings the connection is running with.
func (t *tc) liveConnectionConfig(id string) (contract.ConnectionConfigPayload, error) {
	var p contract.ConnectionConfigPayload
	var en, pr, mi int
	err := t.tx.QueryRowContext(t.ctx, `SELECT enabled, target_channel_id, target_thread_id, primary_decision_channel, mirror_decision_status,
		rate_limit_rpm, rate_burst, cb_consecutive_failures, cb_cooldown_sec FROM connections WHERE connection_id=?`, id).
		Scan(&en, &p.TargetChannelID, &p.TargetThreadID, &pr, &mi, &p.RateLimit.RPM, &p.RateLimit.Burst, &p.CircuitBreaker.ConsecutiveFailures, &p.CircuitBreaker.CooldownSec)
	if errors.Is(err, sql.ErrNoRows) {
		return p, notFound("unknown_connection", "connection %q is not bound", id)
	}
	p.Enabled, p.PrimaryDecisionChannel, p.MirrorDecisionStatus = en == 1, pr == 1, mi == 1
	return p, err
}

// classifyConnection follows CONCEPT.md Principle 7: disabling and lowering
// the rate or the failure threshold tighten; enabling, widening and designating
// a primary decision channel loosen; retargeting is lateral.
func classifyConnection(d *diff, live, next contract.ConnectionConfigPayload) {
	switch {
	case live.Enabled && !next.Enabled:
		d.raise(contract.DirectionTighten, "connection disabled")
	case !live.Enabled && next.Enabled:
		d.raise(contract.DirectionLoosen, "connection enabled")
	}
	switch {
	case live.PrimaryDecisionChannel && !next.PrimaryDecisionChannel:
		d.raise(contract.DirectionTighten, "primary decision channel released")
	case !live.PrimaryDecisionChannel && next.PrimaryDecisionChannel:
		d.raise(contract.DirectionLoosen, "primary decision channel designated")
	}
	switch {
	case live.MirrorDecisionStatus && !next.MirrorDecisionStatus:
		d.raise(contract.DirectionTighten, "decision mirroring stopped")
	case !live.MirrorDecisionStatus && next.MirrorDecisionStatus:
		d.raise(contract.DirectionLateral, "decision mirroring started")
	}
	if live.TargetChannelID != next.TargetChannelID || live.TargetThreadID != next.TargetThreadID {
		d.raise(contract.DirectionLateral, "delivery target changed")
	}
	rl, nl := live.RateLimit, next.RateLimit
	switch {
	case nl.RPM > rl.RPM || nl.Burst > rl.Burst:
		d.raise(contract.DirectionLoosen, "rate limit raised")
	case nl.RPM < rl.RPM || nl.Burst < rl.Burst:
		d.raise(contract.DirectionTighten, "rate limit lowered")
	}
	cb, nc := live.CircuitBreaker, next.CircuitBreaker
	// A breaker that trips sooner and stays open longer is the tighter one.
	if nc.ConsecutiveFailures > cb.ConsecutiveFailures || nc.CooldownSec < cb.CooldownSec {
		d.raise(contract.DirectionLoosen, "circuit breaker relaxed")
	} else if nc.ConsecutiveFailures < cb.ConsecutiveFailures || nc.CooldownSec > cb.CooldownSec {
		d.raise(contract.DirectionTighten, "circuit breaker tightened")
	}
}

// liveBindings reads the identity_bindings table as actor -> principal.
func (t *tc) liveBindings() (map[[3]string]string, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT connector_type, external_tenant_id, external_actor_id, principal_id FROM identity_bindings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[[3]string]string{}
	for rows.Next() {
		var k [3]string
		var p string
		if err := rows.Scan(&k[0], &k[1], &k[2], &p); err != nil {
			return nil, err
		}
		out[k] = p
	}
	return out, rows.Err()
}

// classifyBindings: the document is the full set. Creating a binding, or
// re-pointing one at another principal, lends an account that principal's
// authority (loosen); removing one revokes it (tighten).
func classifyBindings(d *diff, live map[[3]string]string, next contract.IdentityBindingsConfig) {
	seen := map[[3]string]bool{}
	touch := func(k [3]string) {
		tn := [2]string{k[0], k[1]}
		for _, have := range d.bindTenants {
			if have == tn {
				return
			}
		}
		d.bindTenants = append(d.bindTenants, tn)
	}
	for _, b := range next.Bindings {
		k := [3]string{b.ConnectorType, b.ExternalTenantID, b.ExternalActorID}
		seen[k] = true
		cur, had := live[k]
		switch {
		case !had:
			d.raise(contract.DirectionLoosen, "binding created for %s/%s/%s", k[0], k[1], k[2])
			d.bindPrincipals = append(d.bindPrincipals, b.PrincipalID)
			touch(k)
		case cur != b.PrincipalID:
			d.raise(contract.DirectionLoosen, "binding %s/%s/%s re-pointed", k[0], k[1], k[2])
			d.bindPrincipals = append(d.bindPrincipals, b.PrincipalID)
			d.unbindPrincipals = append(d.unbindPrincipals, cur)
			touch(k)
		}
	}
	keys := make([][3]string, 0, len(live))
	for k := range live {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return fmt.Sprint(keys[i]) < fmt.Sprint(keys[j]) })
	for _, k := range keys {
		d.raise(contract.DirectionTighten, "binding removed for %s/%s/%s", k[0], k[1], k[2])
		d.unbindPrincipals = append(d.unbindPrincipals, live[k])
		touch(k)
	}
}

// ---- applying ---------------------------------------------------------------

// applyConfig puts an accepted document into force in the live tables the
// runtime reads. Routing has no live table: its effective document is
// config_state.
func (t *tc) applyConfig(res contract.ConfigResource, key string, decoded any, by string) error {
	switch v := decoded.(type) {
	case contract.RoutingConfig:
		return nil
	case contract.PolicyConfig:
		// Lowering a quota below current usage evicts nothing: running seats
		// finish and new placements wait (as UpdateHostQuota).
		for _, q := range v.HostQuotas {
			if _, err := t.tx.ExecContext(t.ctx, `UPDATE hosts SET quota_limit=? WHERE host_id=?`, q.Limit, q.HostID); err != nil {
				return err
			}
		}
		return t.retireLegacyStartPolicies(v)
	case contract.ConnectionConfigPayload:
		_, err := t.tx.ExecContext(t.ctx, `UPDATE connections SET enabled=?, primary_decision_channel=?, mirror_decision_status=?, target_channel_id=?, target_thread_id=?,
			rate_limit_rpm=?, rate_burst=?, cb_consecutive_failures=?, cb_cooldown_sec=? WHERE connection_id=?`,
			b2i(v.Enabled), b2i(v.PrimaryDecisionChannel), b2i(v.MirrorDecisionStatus), v.TargetChannelID, v.TargetThreadID,
			v.RateLimit.RPM, v.RateLimit.Burst, v.CircuitBreaker.ConsecutiveFailures, v.CircuitBreaker.CooldownSec, key)
		return err
	case contract.IdentityBindingsConfig:
		live, err := t.liveBindings()
		if err != nil {
			return err
		}
		want := map[[3]string]string{}
		for _, b := range v.Bindings {
			k := [3]string{b.ConnectorType, b.ExternalTenantID, b.ExternalActorID}
			want[k] = b.PrincipalID
			cur, had := live[k]
			switch {
			case !had:
				_, err = t.tx.ExecContext(t.ctx, `INSERT INTO identity_bindings(connector_type, external_tenant_id, external_actor_id, principal_id, bound_by, created_at) VALUES (?,?,?,?,?,?)`,
					k[0], k[1], k[2], b.PrincipalID, by, t.now)
			case cur != b.PrincipalID:
				_, err = t.tx.ExecContext(t.ctx, `UPDATE identity_bindings SET principal_id=?, bound_by=? WHERE connector_type=? AND external_tenant_id=? AND external_actor_id=?`,
					b.PrincipalID, by, k[0], k[1], k[2])
			}
			if err != nil {
				return err
			}
		}
		for k := range live {
			if _, kept := want[k]; kept {
				continue
			}
			if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM identity_bindings WHERE connector_type=? AND external_tenant_id=? AND external_actor_id=?`, k[0], k[1], k[2]); err != nil {
				return err
			}
		}
		return nil
	}
	return invalid("unknown_config_resource", "unknown config resource %q", res)
}

// retireLegacyStartPolicies makes the policy document the only source of start
// policy for every project it names now or named in the document it replaces: the
// legacy per-project row of such a project is deleted, so dropping the last rule
// of a project leaves it closed rather than reopening on a stale row. It runs
// before the new document is stored, so the one in force is still the old one.
func (t *tc) retireLegacyStartPolicies(next contract.PolicyConfig) error {
	old, err := t.effectiveStartRules()
	if err != nil {
		return err
	}
	projects := map[string]bool{}
	for _, rules := range [][]contract.StartPolicyRule{old, next.StartPolicies} {
		for _, r := range rules {
			projects[r.ProjectID] = true
		}
	}
	for pr := range projects {
		if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM start_policies WHERE project_id=?`, pr); err != nil {
			return err
		}
	}
	return nil
}

// ---- boundary promotion -----------------------------------------------------

type pendingRow struct {
	res        contract.ConfigResource
	key, body  string
	rev        int64
	dir, owner string
}

// promoteConfig applies, inside the caller's transaction, the latest queued
// change of every key. It runs at the natural boundaries: opening a task,
// admitting a seat and placing a task. Earlier queued revisions of the same key
// are superseded by the latest (applying them in turn would end in the same
// state). A queued change that no longer validates (a driver was unregistered,
// another connection took the primary channel) is dropped with a recorded
// config.denied and the effective document is left alone.
func (t *tc) promoteConfig() error {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT p.resource, p.resource_key, p.config_rev, p.body, p.direction, p.principal_id FROM config_pending p
		WHERE p.config_rev = (SELECT MAX(q.config_rev) FROM config_pending q WHERE q.resource=p.resource AND q.resource_key=p.resource_key)
		ORDER BY p.resource, p.resource_key`)
	if err != nil {
		return err
	}
	var queue []pendingRow
	for rows.Next() {
		var p pendingRow
		var res string
		if err := rows.Scan(&res, &p.key, &p.rev, &p.body, &p.dir, &p.owner); err != nil {
			rows.Close()
			return err
		}
		p.res = contract.ConfigResource(res)
		queue = append(queue, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range queue {
		if err := t.promoteOne(p); err != nil {
			return err
		}
	}
	return nil
}

func (t *tc) promoteOne(p pendingRow) error {
	sys := who{principalID: p.owner, surface: "core", channel: "config_boundary"}
	project := ""
	if p.res.Keyed() {
		if conn, err := t.loadConnection(p.key); err == nil {
			project = conn.ProjectID
		}
	}
	stateRev, _, err := t.configState(p.res, p.key)
	if err != nil {
		return err
	}
	if p.rev <= stateRev { // already overtaken by a newer effective revision
		_, err := t.dropPending(p.res, p.key, p.rev)
		return err
	}
	decoded, verr := contract.ValidateConfigPayload(p.res, json.RawMessage(p.body))
	if verr == nil {
		if err := t.validateForPromotion(p, project, decoded); err != nil {
			var ee *Error
			if !errors.As(err, &ee) {
				return err // a ledger failure is not a verdict on the queued document
			}
			verr = err
		}
	}
	if verr != nil {
		return t.discardPromotion(p, project, sys, "promotion_invalid", "", fmt.Sprintf("could not be applied at the boundary: %v", verr))
	}
	// The grants that authorized the proposal may have been revoked while it was
	// queued: authority is re-checked now, against the live ledger, not trusted
	// from the PUT.
	d, err := t.classifyConfig(p.res, p.key, decoded)
	if err != nil {
		return err
	}
	if q := contract.ConfigDirection(p.dir); dirRank[q] > dirRank[d.dir] {
		d.dir = q // the queued direction is a floor: the live state moving cannot lower the bar
	}
	d.floor = contract.ConfigDirection(p.dir)
	if d.startFloor, err = t.queuedStartDirs(p); err != nil {
		return err
	}
	code, msg, err := t.configAuthority(p.owner, project, d)
	if err != nil {
		return err
	}
	if code != "" {
		return t.discardPromotion(p, project, sys, "promotion_unauthorized", code, "proposer no longer holds the authority: "+msg)
	}
	if err := t.applyConfig(p.res, p.key, decoded, p.owner); err != nil {
		return err
	}
	if err := t.setConfigState(p.res, p.key, p.rev, p.body, p.owner); err != nil {
		return err
	}
	superseded, err := t.dropPending(p.res, p.key, p.rev)
	if err != nil {
		return err
	}
	detail := cfgDetail(p.res, p.key, p.rev, contract.ConfigDirection(p.dir), string(contract.ApplyEffective), p.owner)
	if len(superseded) > 1 {
		detail["supersededRevs"] = superseded[:len(superseded)-1]
	}
	_, err = t.event("", project, EventConfigPromoted, fmt.Sprintf("Config %s/%s rev %d (%s, proposed by %s) took effect at the next boundary", p.res, p.key, p.rev, p.dir, p.owner), sys, "ok", detail)
	return err
}

// queuedStartDirs returns the per-project start-policy directions the queued
// revision was accepted at, as recorded on its config.updated event. nil means
// the record has none (a revision queued before it was kept, or a document that
// touched no project's start policies): the caller then falls back to the
// document-wide floor, which fails closed.
func (t *tc) queuedStartDirs(p pendingRow) (map[string]contract.ConfigDirection, error) {
	var raw sql.NullString
	err := t.tx.QueryRowContext(t.ctx, `SELECT json_extract(detail,'$.startDirs') FROM events WHERE kind=? AND json_extract(detail,'$.resource')=? AND json_extract(detail,'$.resourceKey')=? AND json_extract(detail,'$.configRev')=? ORDER BY seq DESC LIMIT 1`,
		EventConfigUpdated, string(p.res), p.key, p.rev).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !raw.Valid {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var dirs map[string]contract.ConfigDirection
	if err := json.Unmarshal([]byte(raw.String), &dirs); err != nil || len(dirs) == 0 {
		return nil, nil // unreadable record: fall back to the document-wide floor
	}
	return dirs, nil
}

// discardPromotion drops a queued change that cannot be applied at the boundary
// and records why as a config.denied event; the effective document is left alone.
func (t *tc) discardPromotion(p pendingRow, project string, sys who, code, reason, why string) error {
	if _, err := t.dropPending(p.res, p.key, p.rev); err != nil {
		return err
	}
	detail := cfgDetail(p.res, p.key, p.rev, contract.ConfigDirection(p.dir), "denied", p.owner)
	detail["code"] = code
	if reason != "" {
		detail["reason"] = reason
	}
	_, err := t.event("", project, EventConfigDenied, fmt.Sprintf("Queued config %s/%s rev %d %s", p.res, p.key, p.rev, why), sys, "denied", detail)
	return err
}

// validateForPromotion re-checks a queued document against the state at the boundary.
func (t *tc) validateForPromotion(p pendingRow, project string, decoded any) error {
	if err := t.validateConfig(p.res, p.key, decoded); err != nil {
		return err
	}
	if c, ok := decoded.(contract.ConnectionConfigPayload); ok {
		if _, err := t.loadConnection(p.key); err != nil {
			return err
		}
		if other, err := t.primaryTaken(p.key, project, c); err != nil {
			return err
		} else if other != "" {
			return invalid("primary_channel_taken", "project already has primary decision channel %s", other)
		}
	}
	return nil
}
