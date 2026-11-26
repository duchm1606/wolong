package core_test

import (
	"encoding/json"
	"testing"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/harness"
)

// ---- helpers ----------------------------------------------------------------

func rawJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func putCfg(v *Env, c core.Caller, res contract.ConfigResource, key string, expected int64, cfg any) (contract.ConfigPutResponse, error) {
	b, err := json.Marshal(cfg)
	if err != nil {
		v.T.Fatal(err)
	}
	return v.E.PutConfig(bg, c, core.ConfigPut{Resource: res, Key: key, ExpectedRev: expected, Config: b})
}

// connCfg is a connection payload equal to the fixture's live defaults; mutate it.
func connCfg(mut ...func(*contract.ConnectionConfigPayload)) contract.ConnectionConfigPayload {
	p := contract.ConnectionConfigPayload{Enabled: true, RateLimit: core.DefaultRateLimit, CircuitBreaker: core.DefaultCircuitBreaker}
	for _, m := range mut {
		m(&p)
	}
	return p
}

// connMirror is the fixture's mirror connection ConnM as it is live.
func connMirror(mut ...func(*contract.ConnectionConfigPayload)) contract.ConnectionConfigPayload {
	return connCfg(append([]func(*contract.ConnectionConfigPayload){func(p *contract.ConnectionConfigPayload) { p.MirrorDecisionStatus = true }}, mut...)...)
}

// connPrimary is the fixture's primary connection ConnA as it is live.
func connPrimary(mut ...func(*contract.ConnectionConfigPayload)) contract.ConnectionConfigPayload {
	return connCfg(append([]func(*contract.ConnectionConfigPayload){func(p *contract.ConnectionConfigPayload) { p.PrimaryDecisionChannel = true }}, mut...)...)
}

func getCfg(t *testing.T, v *Env, c core.Caller, res contract.ConfigResource, key string) contract.ConfigGetResponse {
	t.Helper()
	d, err := v.E.GetConfig(bg, c, res, key)
	must(t, err)
	return d
}

func cfgEvents(v *Env, kind, resource, key string) int {
	return v.Count(`SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(detail,'$.resource')=? AND json_extract(detail,'$.resourceKey')=?`, kind, resource, key)
}

func liveRate(v *Env, conn string) int {
	return v.Count(`SELECT rate_limit_rpm FROM connections WHERE connection_id=?`, conn)
}

func liveEnabled(v *Env, conn string) bool {
	return v.Count(`SELECT enabled FROM connections WHERE connection_id=?`, conn) == 1
}

func cfgRows(v *Env) (revs, pending, state int) {
	return v.Count(`SELECT COUNT(*) FROM config_revisions`), v.Count(`SELECT COUNT(*) FROM config_pending`), v.Count(`SELECT COUNT(*) FROM config_state`)
}

const (
	resConn     = contract.ResourceConnections
	resPolicy   = contract.ResourcePolicy
	resRouting  = contract.ResourceRouting
	resBindings = contract.ResourceIdentityBindings
	dflt        = contract.DefaultConfigKey
)

// ---- tests ------------------------------------------------------------------

func TestConfigGetNeverWrittenIsRevZeroWithNullEffective(t *testing.T) {
	v := New(t)
	d := getCfg(t, v, alice, resRouting, "")
	if d.ConfigRev != 0 || d.EffectiveRev != 0 || d.Effective != nil || d.Pending == nil || len(d.Pending) != 0 || d.ResourceKey != dflt || d.Version != 1 {
		t.Fatalf("%+v", d)
	}
	raw, _ := json.Marshal(d)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if m["effective"] != nil || m["pending"] == nil {
		t.Fatalf("wire: %s", raw)
	}
	c := getCfg(t, v, alice, resConn, ConnA)
	if c.ResourceKey != ConnA || c.ConfigRev != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestConfigGetRequiresGrantAndHidesOtherProjects(t *testing.T) {
	v := New(t)
	_, err := v.E.GetConfig(bg, core.Caller{PrincipalID: Carol}, resRouting, "")
	wantCode(t, err, "no_authority")
	_, err = v.E.GetConfig(bg, core.Caller{PrincipalID: "usr_nobody"}, resRouting, "")
	wantCode(t, err, "unknown_principal")
	// Carol holds no grant: she learns nothing about which connection ids exist.
	_, err = v.E.GetConfig(bg, core.Caller{PrincipalID: Carol}, resConn, "conn_does_not_exist")
	wantCode(t, err, "no_authority")
	_, err = v.E.GetConfig(bg, alice, resConn, "conn_does_not_exist")
	wantCode(t, err, "unknown_connection")
	// A principal scoped to proj_a cannot read a proj_b connection.
	ctx := bg
	must(t, v.St.PutPrincipal(ctx, "usr_scoped", contract.PrincipalHuman, "S"))
	must(t, v.St.PutGrant(ctx, "usr_scoped", ProjA, contract.TierRoutine))
	scoped := core.Caller{PrincipalID: "usr_scoped"}
	if _, err := v.E.GetConfig(bg, scoped, resConn, ConnA); err != nil {
		t.Fatal(err)
	}
	_, err = v.E.GetConfig(bg, scoped, resConn, ConnB)
	wantCode(t, err, "no_authority")
	list, err := v.E.ListConnectionConfigs(bg, scoped)
	must(t, err)
	if len(list) != 2 || list[0].ResourceKey != ConnA || list[1].ResourceKey != ConnM {
		t.Fatalf("scoped list: %+v", list)
	}
	all, err := v.E.ListConnectionConfigs(bg, alice)
	must(t, err)
	if len(all) != 3 {
		t.Fatalf("alice list: %d", len(all))
	}
}

func TestConfigOptimisticConcurrencyConflictIsAudited(t *testing.T) {
	v := New(t)
	r, err := putCfg(v, alice, resConn, ConnA, 0, connPrimary(func(p *contract.ConnectionConfigPayload) { p.RateLimit.RPM = 30 }))
	must(t, err)
	if r.ConfigRev != 1 || r.Direction != contract.DirectionTighten || r.Status != contract.ApplyEffective {
		t.Fatalf("%+v", r)
	}
	revs, pend, st := cfgRows(v)
	// a second writer still holding rev 0
	_, err = putCfg(v, alice, resConn, ConnA, 0, connPrimary(func(p *contract.ConnectionConfigPayload) { p.RateLimit.RPM = 20 }))
	ee := wantCode(t, err, "stale_config_rev")
	if ee.Kind != core.KindConflict {
		t.Fatalf("kind %v", ee.Kind)
	}
	if r2, p2, s2 := cfgRows(v); r2 != revs || p2 != pend || s2 != st {
		t.Fatal("a conflict must not mutate config tables")
	}
	if liveRate(v, ConnA) != 30 {
		t.Fatalf("live rate changed by a rejected write: %d", liveRate(v, ConnA))
	}
	if cfgEvents(v, core.EventConfigConflict, "connections", ConnA) != 1 {
		t.Fatal("the conflict is an immutable audit event")
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='config.conflict' AND outcome='conflict' AND principal_id=? AND json_extract(detail,'$.configRev')=2`, Alice) != 1 {
		t.Fatal("conflict audit must name the actor and the attempted revision")
	}
	// a client that is ahead of the ledger conflicts too
	_, err = putCfg(v, alice, resConn, ConnA, 5, connPrimary())
	wantCode(t, err, "stale_config_rev")
	// the right token still works
	r3, err := putCfg(v, alice, resConn, ConnA, 1, connPrimary(func(p *contract.ConnectionConfigPayload) { p.RateLimit.RPM = 20 }))
	must(t, err)
	if r3.ConfigRev != 2 || liveRate(v, ConnA) != 20 {
		t.Fatalf("%+v rate %d", r3, liveRate(v, ConnA))
	}
}

func TestConfigTightenIsEffectiveForHumanAndService(t *testing.T) {
	v := New(t)
	for _, tc := range []struct {
		who  core.Caller
		conn string
		mut  func(*contract.ConnectionConfigPayload)
		live func() bool
	}{
		{alice, ConnA, func(p *contract.ConnectionConfigPayload) { p.RateLimit.RPM = 10 }, func() bool { return liveRate(v, ConnA) == 10 }},
		{lead, ConnB, func(p *contract.ConnectionConfigPayload) { p.Enabled = false }, func() bool { return !liveEnabled(v, ConnB) }},
	} {
		base := connPrimary()
		tc.mut(&base)
		r, err := putCfg(v, tc.who, resConn, tc.conn, 0, base)
		must(t, err)
		if r.Status != contract.ApplyEffective || r.Direction != contract.DirectionTighten || r.ConfigRev != 1 {
			t.Fatalf("%s: %+v", tc.who.PrincipalID, r)
		}
		if !tc.live() {
			t.Fatalf("%s: tighten is not in force in the live table", tc.who.PrincipalID)
		}
		d := getCfg(t, v, tc.who, resConn, tc.conn)
		if d.ConfigRev != 1 || d.EffectiveRev != 1 || d.Effective == nil || len(d.Pending) != 0 {
			t.Fatalf("%+v", d)
		}
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='config.updated' AND json_extract(detail,'$.status')='effective' AND json_extract(detail,'$.direction')='tighten'`) != 2 {
		t.Fatal("each accepted update is audited")
	}
	if _, p, _ := cfgRows(v); p != 0 {
		t.Fatal("a tighten queues nothing")
	}
}

func TestConfigLoosenAndLateralAreHumanOnlyAndQueueUntilBoundary(t *testing.T) {
	v := New(t)
	// disable ConnM first so enabling it is a loosen
	_, err := putCfg(v, alice, resConn, ConnM, 0, connMirror(func(p *contract.ConnectionConfigPayload) { p.Enabled = false }))
	must(t, err)
	if liveEnabled(v, ConnM) {
		t.Fatal("tighten must disable at once")
	}
	enable := connMirror()

	// service principal: refused, audited, nothing changes
	revs, pend, st := cfgRows(v)
	_, err = putCfg(v, lead, resConn, ConnM, 1, enable)
	ee := wantCode(t, err, "human_principal_required")
	if ee.Kind != core.KindDenied {
		t.Fatalf("kind %v", ee.Kind)
	}
	if r2, p2, s2 := cfgRows(v); r2 != revs || p2 != pend || s2 != st || liveEnabled(v, ConnM) {
		t.Fatal("a denied loosen must not mutate")
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='config.denied' AND outcome='denied' AND principal_id=? AND json_extract(detail,'$.direction')='loosen' AND json_extract(detail,'$.resourceKey')=?`, Lead, ConnM) != 1 {
		t.Fatal("the denial is an immutable audit event naming actor and direction")
	}

	// a human without policy_loosen is refused too
	must(t, v.St.PutGrant(bg, Bob, ProjA, contract.TierRoutine))
	_, err = putCfg(v, bob, resConn, ConnM, 1, enable)
	wantCode(t, err, "no_authority")

	// a human with policy_loosen: accepted for the next boundary, not applied
	r, err := putCfg(v, alice, resConn, ConnM, 1, enable)
	must(t, err)
	if r.Status != contract.ApplyNextBoundary || r.Direction != contract.DirectionLoosen || r.ConfigRev != 2 {
		t.Fatalf("%+v", r)
	}
	if liveEnabled(v, ConnM) {
		t.Fatal("a loosen must not be in force before the boundary")
	}
	d := getCfg(t, v, alice, resConn, ConnM)
	if d.ConfigRev != 2 || d.EffectiveRev != 1 || len(d.Pending) != 1 || d.Pending[0].ConfigRev != 2 || d.Pending[0].Direction != contract.DirectionLoosen || d.Pending[0].ProposedBy != Alice {
		t.Fatalf("%+v", d)
	}
	// the next write must echo the LATEST accepted revision, not the effective one
	_, err = putCfg(v, alice, resConn, ConnM, 1, enable)
	wantCode(t, err, "stale_config_rev")

	// boundary: a new task opens. A work_updated signal opens a read-only task that is
	// never placed, so this is openTask's own boundary, not the scheduler's.
	if r, err := v.E.IngestSignal(bg, v.Signal(ConnA, contract.WorkUpdated, "issue", "REF-boundary")); err != nil || !r.Created || r.WriteAuthority {
		t.Fatalf("%+v %v", r, err)
	}
	if !liveEnabled(v, ConnM) {
		t.Fatal("the loosen takes effect at the next task")
	}
	d = getCfg(t, v, alice, resConn, ConnM)
	if d.EffectiveRev != 2 || d.ConfigRev != 2 || len(d.Pending) != 0 {
		t.Fatalf("%+v", d)
	}
	if cfgEvents(v, core.EventConfigPromoted, "connections", ConnM) != 1 {
		t.Fatal("promotion is audited")
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='config.promoted' AND json_extract(detail,'$.configRev')=2 AND json_extract(detail,'$.status')='effective'`) != 1 {
		t.Fatal("promotion event names the revision and status")
	}
	// promotion happens once
	v.Task("REF-boundary-2")
	if cfgEvents(v, core.EventConfigPromoted, "connections", ConnM) != 1 {
		t.Fatal("promoted twice")
	}
}

func TestConfigLateralIsAcceptedNextBoundaryAndHumanOnly(t *testing.T) {
	v := New(t)
	retarget := connPrimary(func(p *contract.ConnectionConfigPayload) { p.TargetChannelID = "chan_other" })
	_, err := putCfg(v, lead, resConn, ConnA, 0, retarget)
	wantCode(t, err, "human_principal_required")
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='config.denied' AND principal_id=? AND json_extract(detail,'$.direction')='lateral'`, Lead) != 1 {
		t.Fatal("lateral denial not audited with its direction")
	}
	r, err := putCfg(v, alice, resConn, ConnA, 0, retarget)
	must(t, err)
	if r.Direction != contract.DirectionLateral || r.Status != contract.ApplyNextBoundary {
		t.Fatalf("%+v", r)
	}
	if got := v.Str(`SELECT target_channel_id FROM connections WHERE connection_id=?`, ConnA); got != "" {
		t.Fatalf("lateral applied early: %q", got)
	}
	v.Task("REF-lat")
	if got := v.Str(`SELECT target_channel_id FROM connections WHERE connection_id=?`, ConnA); got != "chan_other" {
		t.Fatalf("lateral not applied at the boundary: %q", got)
	}
}

func TestConfigMixedDirectionIsMostPermissive(t *testing.T) {
	v := New(t)
	// tighten (rate lowered) + lateral (retarget) = lateral
	r, err := putCfg(v, alice, resConn, ConnA, 0, connPrimary(func(p *contract.ConnectionConfigPayload) {
		p.RateLimit.RPM = 5
		p.TargetThreadID = "thr"
	}))
	must(t, err)
	if r.Direction != contract.DirectionLateral || r.Status != contract.ApplyNextBoundary {
		t.Fatalf("tighten+lateral: %+v", r)
	}
	if liveRate(v, ConnA) != 60 {
		t.Fatal("the tighten half must not apply early when the change as a whole is lateral")
	}
	// lateral + loosen (rate raised, breaker relaxed) = loosen; a service principal is refused
	mixed := connMirror(func(p *contract.ConnectionConfigPayload) {
		p.RateLimit.RPM = 120
		p.CircuitBreaker.ConsecutiveFailures = 1 // tighter
		p.TargetChannelID = "x"                  // lateral
	})
	_, err = putCfg(v, lead, resConn, ConnM, 0, mixed)
	wantCode(t, err, "human_principal_required")
	r, err = putCfg(v, alice, resConn, ConnM, 0, mixed)
	must(t, err)
	if r.Direction != contract.DirectionLoosen {
		t.Fatalf("tighten+lateral+loosen: %+v", r)
	}
	// disable + raise rate = loosen, even though disabling alone is a tighten
	r, err = putCfg(v, alice, resConn, ConnB, 0, connPrimary(func(p *contract.ConnectionConfigPayload) {
		p.Enabled = false
		p.RateLimit.Burst = 99
	}))
	must(t, err)
	if r.Direction != contract.DirectionLoosen || r.Status != contract.ApplyNextBoundary || !liveEnabled(v, ConnB) {
		t.Fatalf("%+v enabled=%v", r, liveEnabled(v, ConnB))
	}
}

func TestConfigNoOpApplies(t *testing.T) {
	v := New(t)
	r, err := putCfg(v, lead, resConn, ConnA, 0, connPrimary())
	must(t, err)
	if r.Direction != contract.DirectionTighten || r.Status != contract.ApplyEffective {
		t.Fatalf("a change that alters nothing is harmless and immediate: %+v", r)
	}
}

func TestConfigInvalidPayloadsMutateNothing(t *testing.T) {
	v := New(t)
	revs, pend, st := cfgRows(v)
	ev := v.Count(`SELECT COUNT(*) FROM events`)
	check := func(name string, res contract.ConfigResource, key string, raw string, code string) {
		t.Helper()
		_, err := v.E.PutConfig(bg, alice, core.ConfigPut{Resource: res, Key: key, ExpectedRev: 0, Config: json.RawMessage(raw)})
		ee := wantCode(t, err, code)
		if ee.Kind != core.KindInvalid && ee.Kind != core.KindNotFound {
			t.Fatalf("%s: kind %v", name, ee.Kind)
		}
	}
	check("unknown driver", resRouting, "", `{"routes":[{"role":"builder","driverId":"no_such_driver"}]}`, "unknown_driver")
	check("unknown field", resRouting, "", `{"routes":[],"extra":1}`, "invalid_config")
	check("empty role", resRouting, "", `{"routes":[{"role":"","driverId":"x"}]}`, "invalid_config")
	check("not json", resPolicy, "", `nope`, "invalid_config")
	check("unknown host", resPolicy, "", `{"hostQuotas":[{"hostId":"host_nope","limit":1}],"blastRadiusRules":[]}`, "unknown_host")
	check("negative quota", resPolicy, "", `{"hostQuotas":[{"hostId":"host_local","limit":-1}],"blastRadiusRules":[]}`, "invalid_config")
	check("huge quota", resPolicy, "", `{"hostQuotas":[{"hostId":"host_local","limit":99999999}],"blastRadiusRules":[]}`, "bad_quota")
	check("bad glob", resPolicy, "", `{"hostQuotas":[],"blastRadiusRules":[{"ruleId":"r","pathGlobs":["[x"],"evidenceFloor":"review"}]}`, "bad_glob")
	check("rule without matcher", resPolicy, "", `{"hostQuotas":[],"blastRadiusRules":[{"ruleId":"r","evidenceFloor":"review"}]}`, "invalid_config")
	check("bad rate", resConn, ConnA, `{"enabled":true,"targetChannelId":"","targetThreadId":"","primaryDecisionChannel":false,"mirrorDecisionStatus":false,"rateLimit":{"rpm":0,"burst":1},"circuitBreaker":{"consecutiveFailures":1,"cooldownSec":1}}`, "invalid_config")
	check("unknown connection", resConn, "conn_nope", `{"enabled":true,"targetChannelId":"","targetThreadId":"","primaryDecisionChannel":false,"mirrorDecisionStatus":false,"rateLimit":{"rpm":1,"burst":1},"circuitBreaker":{"consecutiveFailures":1,"cooldownSec":1}}`, "unknown_connection")
	check("connection without id", resConn, "", `{}`, "missing_config_key")
	check("key on a single document", resPolicy, "k", `{"hostQuotas":[],"blastRadiusRules":[]}`, "bad_config_key")
	check("unknown resource", "nonsense", "", `{}`, "unknown_config_resource")
	check("unknown principal", resBindings, "", `{"bindings":[{"connectorType":"typeX","externalTenantId":"tenant_1","externalActorId":"U_NEW","principalId":"usr_ghost"}]}`, "unknown_principal")
	check("service principal bound", resBindings, "", `{"bindings":[{"connectorType":"typeX","externalTenantId":"tenant_1","externalActorId":"U_NEW","principalId":"`+Lead+`"}]}`, "binding_requires_human_principal")
	check("dangling tenant", resBindings, "", `{"bindings":[{"connectorType":"typeX","externalTenantId":"tenant_zzz","externalActorId":"U_NEW","principalId":"`+Alice+`"}]}`, "unknown_tenant")
	if _, err := v.E.PutConfig(bg, alice, core.ConfigPut{Resource: resPolicy, ExpectedRev: -1, Config: json.RawMessage(`{"hostQuotas":[],"blastRadiusRules":[]}`)}); err == nil {
		t.Fatal("negative expectedConfigRev accepted")
	}
	if r2, p2, s2 := cfgRows(v); r2 != revs || p2 != pend || s2 != st {
		t.Fatal("invalid payloads mutated config tables")
	}
	if v.Count(`SELECT COUNT(*) FROM events`) != ev {
		t.Fatal("an invalid payload is a 400, not a ledger fact")
	}
}

func TestConfigRoutingValidatedByCapabilityRegistry(t *testing.T) {
	v := New(t)
	ids := v.Reg.IDs()
	if len(ids) < 2 {
		t.Fatalf("fixture drivers: %v", ids)
	}
	route := func(role, drv string) contract.SeatRoute {
		return contract.SeatRoute{Role: role, DriverID: drv, Model: "m", Thinking: "high"}
	}
	cfg := contract.RoutingConfig{Routes: []contract.SeatRoute{route("builder", ids[0]), route("reviewer", ids[1])}}
	routeTask := v.Task("REF-route")
	// adding routes is a lateral move: human-only, next boundary
	_, err := putCfg(v, lead, resRouting, "", 0, cfg)
	wantCode(t, err, "human_principal_required")
	r, err := putCfg(v, alice, resRouting, "", 0, cfg)
	must(t, err)
	if r.Direction != contract.DirectionLateral || r.Status != contract.ApplyNextBoundary || r.ResourceKey != dflt {
		t.Fatalf("%+v", r)
	}
	if d := getCfg(t, v, alice, resRouting, ""); d.Effective != nil || len(d.Pending) != 1 {
		t.Fatalf("%+v", d)
	}
	// the boundary: seat admission (the task already exists, so neither opening nor placing is involved)
	must(t, v.E.AdmitSeat(bg, routeTask, ids[0], harness.Authority{ReadOnly: true}))
	d := getCfg(t, v, alice, resRouting, "")
	if d.EffectiveRev != 1 || len(d.Pending) != 0 {
		t.Fatalf("seat admission is a boundary: %+v", d)
	}
	var eff contract.RoutingConfig
	must(t, json.Unmarshal(d.Effective, &eff))
	if len(eff.Routes) != 2 || eff.Routes[0].Model != "m" {
		t.Fatalf("%+v", eff)
	}
	// dropping a route is a tighten: service may do it, effective at once
	r, err = putCfg(v, lead, resRouting, "", 1, contract.RoutingConfig{Routes: cfg.Routes[:1]})
	must(t, err)
	if r.Direction != contract.DirectionTighten || r.Status != contract.ApplyEffective || r.ConfigRev != 2 {
		t.Fatalf("%+v", r)
	}
	// swapping a driver is lateral
	r, err = putCfg(v, alice, resRouting, "", 2, contract.RoutingConfig{Routes: []contract.SeatRoute{route("builder", ids[1])}})
	must(t, err)
	if r.Direction != contract.DirectionLateral {
		t.Fatalf("%+v", r)
	}
}

func TestConfigPolicyQuotaDirectionAndPlacementBoundary(t *testing.T) {
	v := New(t)
	quota := func(limit int) contract.PolicyConfig {
		return contract.PolicyConfig{HostQuotas: []contract.HostQuota{{HostID: hostLocal, Limit: limit}}, BlastRadiusRules: []contract.BlastRadiusRule{}}
	}
	// live quota is 4: lowering is a tighten, effective at once, for a service principal
	r, err := putCfg(v, lead, resPolicy, "", 0, quota(1))
	must(t, err)
	if r.Direction != contract.DirectionTighten || r.Status != contract.ApplyEffective {
		t.Fatalf("%+v", r)
	}
	if v.Count(`SELECT quota_limit FROM hosts WHERE host_id=?`, hostLocal) != 1 {
		t.Fatal("tightened quota not in force")
	}
	// a task takes the single slot, a second one waits
	t1 := v.Task("REF-q1")
	t2 := v.Task("REF-q2")
	if task(t, v, t1).Status != "active" || task(t, v, t2).Status != "parked_waiting" {
		t.Fatalf("quota 1: %s %s", task(t, v, t1).Status, task(t, v, t2).Status)
	}
	// raising it is a loosen: queued, the waiting task stays waiting
	_, err = putCfg(v, lead, resPolicy, "", 1, quota(3))
	wantCode(t, err, "human_principal_required")
	r, err = putCfg(v, alice, resPolicy, "", 1, quota(3))
	must(t, err)
	if r.Direction != contract.DirectionLoosen || r.Status != contract.ApplyNextBoundary {
		t.Fatalf("%+v", r)
	}
	if v.Count(`SELECT quota_limit FROM hosts WHERE host_id=?`, hostLocal) != 1 || task(t, v, t2).Status != "parked_waiting" {
		t.Fatal("a loosened quota must not apply before the boundary")
	}
	// the next placement is the boundary: the scheduler promotes it, then places by the new quota
	if _, err := v.E.ScheduleWaitingTasks(bg); err != nil {
		t.Fatal(err)
	}
	if v.Count(`SELECT quota_limit FROM hosts WHERE host_id=?`, hostLocal) != 3 {
		t.Fatal("placement is a boundary: quota not promoted")
	}
	if task(t, v, t2).Status != "active" {
		t.Fatalf("placement must use the promoted quota: %s", task(t, v, t2).Status)
	}
	if cfgEvents(v, core.EventConfigPromoted, "policy", dflt) != 1 {
		t.Fatal("promotion not audited")
	}
}

func TestConfigPolicyBlastRadiusDirections(t *testing.T) {
	v := New(t)
	rule := contract.BlastRadiusRule{RuleID: "auth", PathGlobs: []string{"internal/auth/*"}, EvidenceFloor: "team_of_reviewers"}
	pol := func(rules ...contract.BlastRadiusRule) contract.PolicyConfig {
		return contract.PolicyConfig{HostQuotas: []contract.HostQuota{}, BlastRadiusRules: rules}
	}
	// adding a rule only adds a requirement
	r, err := putCfg(v, lead, resPolicy, "", 0, pol(rule))
	must(t, err)
	if r.Direction != contract.DirectionTighten || r.Status != contract.ApplyEffective {
		t.Fatalf("%+v", r)
	}
	// editing the floor may lower it: fail closed as a loosen
	weaker := rule
	weaker.EvidenceFloor = "single_reviewer"
	_, err = putCfg(v, lead, resPolicy, "", 1, pol(weaker))
	wantCode(t, err, "human_principal_required")
	// removing a rule lowers the floor: loosen
	r, err = putCfg(v, alice, resPolicy, "", 1, pol())
	must(t, err)
	if r.Direction != contract.DirectionLoosen || r.Status != contract.ApplyNextBoundary {
		t.Fatalf("%+v", r)
	}
	if d := getCfg(t, v, alice, resPolicy, ""); d.EffectiveRev != 1 {
		t.Fatalf("floor lowered before the boundary: %+v", d)
	}
}

func TestConfigTightenSupersedesQueuedChange(t *testing.T) {
	v := New(t)
	// queue a loosen (enable a disabled connection)...
	_, err := putCfg(v, alice, resConn, ConnM, 0, connMirror(func(p *contract.ConnectionConfigPayload) { p.Enabled = false }))
	must(t, err)
	_, err = putCfg(v, alice, resConn, ConnM, 1, connMirror())
	must(t, err)
	if d := getCfg(t, v, alice, resConn, ConnM); len(d.Pending) != 1 {
		t.Fatalf("%+v", d)
	}
	// ...then a newer tighten (keep it disabled, lower the rate) lands effective and cancels it
	r, err := putCfg(v, lead, resConn, ConnM, 2, connMirror(func(p *contract.ConnectionConfigPayload) {
		p.Enabled = false
		p.RateLimit.RPM = 7
	}))
	must(t, err)
	if r.Direction != contract.DirectionTighten || r.ConfigRev != 3 {
		t.Fatalf("%+v", r)
	}
	d := getCfg(t, v, alice, resConn, ConnM)
	if len(d.Pending) != 0 || d.EffectiveRev != 3 || d.ConfigRev != 3 {
		t.Fatalf("%+v", d)
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='config.updated' AND json_extract(detail,'$.configRev')=3 AND json_extract(detail,'$.supersededRevs[0]')=2`) != 1 {
		t.Fatal("supersession must be recorded in the audit event")
	}
	v.Task("REF-supersede")
	if liveEnabled(v, ConnM) || liveRate(v, ConnM) != 7 {
		t.Fatal("a superseded queued loosen was promoted over the newer tighten")
	}
	if cfgEvents(v, core.EventConfigPromoted, "connections", ConnM) != 0 {
		t.Fatal("nothing was left to promote")
	}
	// the revision history keeps every accepted revision
	if v.Count(`SELECT COUNT(*) FROM config_revisions WHERE resource='connections' AND resource_key=?`, ConnM) != 3 {
		t.Fatal("history must keep superseded revisions")
	}
}

func TestConfigOnlyLatestQueuedChangeIsPromoted(t *testing.T) {
	v := New(t)
	_, err := putCfg(v, alice, resConn, ConnA, 0, connPrimary(func(p *contract.ConnectionConfigPayload) { p.TargetChannelID = "first" }))
	must(t, err)
	_, err = putCfg(v, alice, resConn, ConnA, 1, connPrimary(func(p *contract.ConnectionConfigPayload) { p.TargetChannelID = "second" }))
	must(t, err)
	v.Task("REF-latest")
	if got := v.Str(`SELECT target_channel_id FROM connections WHERE connection_id=?`, ConnA); got != "second" {
		t.Fatalf("%q", got)
	}
	d := getCfg(t, v, alice, resConn, ConnA)
	if d.EffectiveRev != 2 || len(d.Pending) != 0 {
		t.Fatalf("%+v", d)
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='config.promoted' AND json_extract(detail,'$.configRev')=2 AND json_extract(detail,'$.supersededRevs[0]')=1`) != 1 {
		t.Fatal("promotion must record the revision it superseded")
	}
}

func TestConfigPrimaryChannelUniquenessAtPutAndPromotion(t *testing.T) {
	v := New(t)
	// ConnA is the live primary of proj_a: a second primary is a recorded conflict at PUT
	_, err := putCfg(v, alice, resConn, ConnM, 0, connMirror(func(p *contract.ConnectionConfigPayload) { p.PrimaryDecisionChannel = true }))
	wantCode(t, err, "primary_channel_taken")
	if cfgEvents(v, core.EventConfigConflict, "connections", ConnM) != 1 {
		t.Fatal("not audited")
	}
	// release ConnA's primary (tighten, effective), queue ConnM as primary (loosen)...
	_, err = putCfg(v, alice, resConn, ConnA, 0, connCfg())
	must(t, err)
	_, err = putCfg(v, alice, resConn, ConnM, 0, connMirror(func(p *contract.ConnectionConfigPayload) { p.PrimaryDecisionChannel = true }))
	must(t, err)
	// ...and ConnA takes the channel back through the other command before the boundary
	must(t, v.E.BindConnection(bg, alice, core.ConnectionBinding{ConnectionID: ConnA, ConnectorType: "typeX", ProjectID: ProjA, ExternalTenantID: Tenant, Enabled: true, PrimaryDecisionChannel: true}))
	v.Task("REF-primary")
	if v.Count(`SELECT primary_decision_channel FROM connections WHERE connection_id=?`, ConnM) != 0 {
		t.Fatal("two primaries after promotion")
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='config.denied' AND json_extract(detail,'$.code')='promotion_invalid' AND json_extract(detail,'$.resourceKey')=?`, ConnM) != 1 {
		t.Fatal("a queued change that cannot be applied is dropped with an audit event")
	}
	if d := getCfg(t, v, alice, resConn, ConnM); len(d.Pending) != 0 || d.EffectiveRev != 0 {
		t.Fatalf("%+v", d)
	}
}

func TestConfigIdentityBindings(t *testing.T) {
	v := New(t)
	live := func(actor string) string {
		return v.Str(`SELECT principal_id FROM identity_bindings WHERE connector_type='typeX' AND external_tenant_id=? AND external_actor_id=?`, Tenant, actor)
	}
	b := func(actor, principal string) contract.IdentityBinding {
		return contract.IdentityBinding{ConnectorType: "typeX", ExternalTenantID: Tenant, ExternalActorID: actor, PrincipalID: principal}
	}
	full := contract.IdentityBindingsConfig{Bindings: []contract.IdentityBinding{b("U_ALICE", Alice), b("U_BOB", Bob)}}
	// the fixture already binds both: restating them changes nothing
	r, err := putCfg(v, lead, resBindings, "", 0, full)
	must(t, err)
	if r.Direction != contract.DirectionTighten {
		t.Fatalf("%+v", r)
	}
	// a new binding is a loosen: service refused, human queued
	plus := contract.IdentityBindingsConfig{Bindings: append(append([]contract.IdentityBinding{}, full.Bindings...), b("U_CAROL", Carol))}
	_, err = putCfg(v, lead, resBindings, "", 1, plus)
	wantCode(t, err, "human_principal_required")
	r, err = putCfg(v, alice, resBindings, "", 1, plus)
	must(t, err)
	if r.Direction != contract.DirectionLoosen || r.Status != contract.ApplyNextBoundary || live("U_CAROL") != "" {
		t.Fatalf("%+v carol=%q", r, live("U_CAROL"))
	}
	v.Task("REF-bind")
	if live("U_CAROL") != Carol {
		t.Fatal("binding not created at the boundary")
	}
	// re-pointing an account at another principal is a loosen
	_, err = putCfg(v, lead, resBindings, "", 2, contract.IdentityBindingsConfig{Bindings: []contract.IdentityBinding{b("U_ALICE", Bob), b("U_BOB", Bob), b("U_CAROL", Carol)}})
	wantCode(t, err, "human_principal_required")
	// removing bindings revokes authority: a tighten, effective at once, but like
	// UnbindIdentity it is human-only: a service principal is refused and nothing moves
	_, err = putCfg(v, lead, resBindings, "", 2, contract.IdentityBindingsConfig{Bindings: []contract.IdentityBinding{b("U_BOB", Bob)}})
	wantCode(t, err, "human_principal_required")
	if live("U_ALICE") != Alice || live("U_CAROL") != Carol {
		t.Fatal("a refused removal must not mutate")
	}
	r, err = putCfg(v, alice, resBindings, "", 2, contract.IdentityBindingsConfig{Bindings: []contract.IdentityBinding{b("U_BOB", Bob)}})
	must(t, err)
	if r.Direction != contract.DirectionTighten || r.Status != contract.ApplyEffective {
		t.Fatalf("%+v", r)
	}
	if live("U_ALICE") != "" || live("U_CAROL") != "" || live("U_BOB") != Bob {
		t.Fatalf("revocation not in force: alice=%q carol=%q bob=%q", live("U_ALICE"), live("U_CAROL"), live("U_BOB"))
	}
}

func TestConfigBindingNeedsAuthorityOverEveryProjectOfThePrincipal(t *testing.T) {
	v := New(t)
	// dana is human with a grant in proj_b only; the caller below may loosen proj_a only
	must(t, v.St.PutPrincipal(bg, "usr_dana", contract.PrincipalHuman, "D"))
	must(t, v.St.PutGrant(bg, "usr_dana", ProjB, contract.TierRoutine))
	must(t, v.St.PutPrincipal(bg, "usr_ops_a", contract.PrincipalHuman, "O"))
	must(t, v.St.PutGrant(bg, "usr_ops_a", ProjA, contract.TierPolicyLoosen))
	cfg := contract.IdentityBindingsConfig{Bindings: []contract.IdentityBinding{{ConnectorType: "typeX", ExternalTenantID: Tenant, ExternalActorID: "U_DANA", PrincipalID: "usr_dana"}}}
	_, err := putCfg(v, core.Caller{PrincipalID: "usr_ops_a"}, resBindings, "", 0, cfg)
	wantCode(t, err, "cross_project_authority")
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='config.denied' AND json_extract(detail,'$.code')='cross_project_authority'`) != 1 {
		t.Fatal("not audited")
	}
	if _, err := putCfg(v, alice, resBindings, "", 0, cfg); err != nil {
		t.Fatal(err)
	}
}

func TestConfigPutRequiresGrantAndIsAuditedWhenRefused(t *testing.T) {
	v := New(t)
	_, err := putCfg(v, core.Caller{PrincipalID: Carol}, resPolicy, "", 0, contract.PolicyConfig{HostQuotas: []contract.HostQuota{}, BlastRadiusRules: []contract.BlastRadiusRule{}})
	wantCode(t, err, "no_authority")
	_, err = putCfg(v, core.Caller{PrincipalID: "usr_ghost"}, resPolicy, "", 0, contract.PolicyConfig{HostQuotas: []contract.HostQuota{}, BlastRadiusRules: []contract.BlastRadiusRule{}})
	wantCode(t, err, "unknown_principal")
	if deniedBy(v, core.EventConfigDenied, Carol) != 1 {
		t.Fatal("Carol's refusal must be recorded")
	}
	if revs, _, _ := cfgRows(v); revs != 0 {
		t.Fatal("mutated")
	}
	// a proj_b-only principal cannot configure a proj_a connection
	must(t, v.St.PutPrincipal(bg, "usr_b", contract.PrincipalHuman, "B"))
	must(t, v.St.PutGrant(bg, "usr_b", ProjB, contract.TierPolicyLoosen))
	_, err = putCfg(v, core.Caller{PrincipalID: "usr_b"}, resConn, ConnA, 0, connPrimary(func(p *contract.ConnectionConfigPayload) { p.RateLimit.RPM = 1 }))
	wantCode(t, err, "no_authority")
	if liveRate(v, ConnA) != 60 {
		t.Fatal("cross-project write took effect")
	}
}

func TestConfigAuditEventsAreImmutable(t *testing.T) {
	v := New(t)
	_, err := putCfg(v, alice, resConn, ConnA, 0, connPrimary(func(p *contract.ConnectionConfigPayload) { p.RateLimit.RPM = 9 }))
	must(t, err)
	if _, err := v.St.DB().Exec(`UPDATE events SET summary='x' WHERE kind='config.updated'`); err == nil {
		t.Fatal("config events must be immutable")
	}
	if _, err := v.St.DB().Exec(`DELETE FROM events WHERE kind='config.updated'`); err == nil {
		t.Fatal("config events must be immutable")
	}
}

func TestConfigPutNotifiesSubscribers(t *testing.T) {
	v := New(t)
	ch, cancel := v.E.Subscribe()
	defer cancel()
	_, err := putCfg(v, alice, resConn, ConnA, 0, connPrimary(func(p *contract.ConnectionConfigPayload) { p.RateLimit.RPM = 9 }))
	must(t, err)
	select {
	case <-ch:
	default:
		t.Fatal("a committed config write must notify")
	}
	// a recorded denial is committed state too
	_, err = putCfg(v, lead, resConn, ConnA, 1, connPrimary(func(p *contract.ConnectionConfigPayload) { p.RateLimit.RPM = 900 }))
	wantCode(t, err, "human_principal_required")
	select {
	case <-ch:
	default:
		t.Fatal("a recorded denial must notify")
	}
}

// ---- remediation: out-of-band mutations supersede queued config (F1) ---------

func supersededEvents(v *Env, resource, key string) int {
	return cfgEvents(v, core.EventConfigSuperseded, resource, key)
}

func TestConfigQueuedBindingsLoosenCannotResurrectUnboundIdentity(t *testing.T) {
	v := New(t)
	live := func(actor string) string {
		return v.Str(`SELECT principal_id FROM identity_bindings WHERE connector_type='typeX' AND external_tenant_id=? AND external_actor_id=?`, Tenant, actor)
	}
	b := func(actor, principal string) contract.IdentityBinding {
		return contract.IdentityBinding{ConnectorType: "typeX", ExternalTenantID: Tenant, ExternalActorID: actor, PrincipalID: principal}
	}
	// queue a loosen that restates U_ALICE and U_BOB and adds U_CAROL
	_, err := putCfg(v, alice, resBindings, "", 0, contract.IdentityBindingsConfig{Bindings: []contract.IdentityBinding{b("U_ALICE", Alice), b("U_BOB", Bob), b("U_CAROL", Carol)}})
	must(t, err)
	// out of band, the operator revokes U_BOB
	must(t, v.E.UnbindIdentity(bg, alice, ConnA, "U_BOB"))
	if d := getCfg(t, v, alice, resBindings, ""); len(d.Pending) != 0 {
		t.Fatalf("the stale queued document must be dropped: %+v", d.Pending)
	}
	if supersededEvents(v, "identity-bindings", dflt) != 1 {
		t.Fatal("the supersession must be an immutable audit event")
	}
	v.Task("REF-unbind-boundary")
	if live("U_BOB") != "" {
		t.Fatalf("a stale queued loosen resurrected a revoked identity binding: %q", live("U_BOB"))
	}
	if live("U_CAROL") != "" || cfgEvents(v, core.EventConfigPromoted, "identity-bindings", dflt) != 0 {
		t.Fatal("nothing queued may be promoted")
	}

	// the other direction: an out-of-band BindIdentity must not be wiped by a stale document
	_, err = putCfg(v, alice, resBindings, "", 1, contract.IdentityBindingsConfig{Bindings: []contract.IdentityBinding{b("U_ALICE", Alice), b("U_CAROL", Carol)}})
	must(t, err)
	must(t, v.E.BindIdentity(bg, alice, ConnA, "U_BOB", Bob))
	if supersededEvents(v, "identity-bindings", dflt) != 2 {
		t.Fatal("BindIdentity must supersede the queued document too")
	}
	v.Task("REF-bind-boundary")
	if live("U_BOB") != Bob || live("U_CAROL") != "" {
		t.Fatalf("a stale queued document overwrote the out-of-band bind: bob=%q carol=%q", live("U_BOB"), live("U_CAROL"))
	}
}

func TestConfigQueuedQuotaLoosenCannotReRaiseTightenedQuota(t *testing.T) {
	v := New(t)
	quota := func(limit int) contract.PolicyConfig {
		return contract.PolicyConfig{HostQuotas: []contract.HostQuota{{HostID: hostLocal, Limit: limit}}, BlastRadiusRules: []contract.BlastRadiusRule{}}
	}
	_, err := putCfg(v, alice, resPolicy, "", 0, quota(2)) // live 4 -> 2: tighten
	must(t, err)
	r, err := putCfg(v, alice, resPolicy, "", 1, quota(3)) // 2 -> 3: queued loosen
	must(t, err)
	if r.Status != contract.ApplyNextBoundary {
		t.Fatalf("%+v", r)
	}
	// out of band, the operator tightens the quota further
	must(t, v.E.UpdateHostQuota(bg, alice, hostLocal, 1, 8))
	if supersededEvents(v, "policy", dflt) != 1 {
		t.Fatal("UpdateHostQuota must supersede the queued policy with an audit event")
	}
	if _, err := v.E.ScheduleWaitingTasks(bg); err != nil {
		t.Fatal(err)
	}
	v.Task("REF-quota-boundary")
	if got := v.Count(`SELECT quota_limit FROM hosts WHERE host_id=?`, hostLocal); got != 1 {
		t.Fatalf("a stale queued loosen re-raised a tightened quota to %d", got)
	}
	if cfgEvents(v, core.EventConfigPromoted, "policy", dflt) != 0 {
		t.Fatal("nothing queued may be promoted")
	}
}

func TestConfigQueuedConnectionEnableCannotReEnableDisabledConnection(t *testing.T) {
	v := New(t)
	_, err := putCfg(v, alice, resConn, ConnM, 0, connMirror(func(p *contract.ConnectionConfigPayload) { p.Enabled = false }))
	must(t, err)
	r, err := putCfg(v, alice, resConn, ConnM, 1, connMirror()) // queued enable
	must(t, err)
	if r.Status != contract.ApplyNextBoundary {
		t.Fatalf("%+v", r)
	}
	// out of band, the operator disables the connection through the binding command
	must(t, v.E.BindConnection(bg, alice, core.ConnectionBinding{ConnectionID: ConnM, ConnectorType: "typeY", ProjectID: ProjA, ExternalTenantID: "tenant_2", Enabled: false, MirrorDecisionStatus: true}))
	if supersededEvents(v, "connections", ConnM) != 1 {
		t.Fatal("BindConnection must supersede the queued document with an audit event")
	}
	v.Task("REF-conn-boundary")
	if liveEnabled(v, ConnM) {
		t.Fatal("a stale queued loosen re-enabled a disabled connection")
	}
	if cfgEvents(v, core.EventConfigPromoted, "connections", ConnM) != 0 {
		t.Fatal("nothing queued may be promoted")
	}
}

// ---- remediation: identity-bindings authorization parity (F2) -----------------

func TestConfigBindingsPutCannotRemoveOrRepointWithoutBindIdentityAuthority(t *testing.T) {
	v := New(t)
	b := func(actor, principal string) contract.IdentityBinding {
		return contract.IdentityBinding{ConnectorType: "typeX", ExternalTenantID: Tenant, ExternalActorID: actor, PrincipalID: principal}
	}
	live := func(actor string) string {
		return v.Str(`SELECT principal_id FROM identity_bindings WHERE connector_type='typeX' AND external_tenant_id=? AND external_actor_id=?`, Tenant, actor)
	}
	// svc_a: a service principal with every tier in proj_a only; usr_ops_a: a human who may loosen proj_a only.
	must(t, v.St.PutPrincipal(bg, "svc_a", contract.PrincipalService, "S"))
	must(t, v.St.PutGrant(bg, "svc_a", ProjA, contract.TierRoutine, contract.TierPolicyLoosen))
	must(t, v.St.PutPrincipal(bg, "usr_ops_a", contract.PrincipalHuman, "O"))
	must(t, v.St.PutGrant(bg, "usr_ops_a", ProjA, contract.TierPolicyLoosen))
	must(t, v.St.PutPrincipal(bg, "usr_routine", contract.PrincipalHuman, "R"))
	must(t, v.St.PutGrant(bg, "usr_routine", ProjA, contract.TierRoutine))
	svcA, opsA, routine := core.Caller{PrincipalID: "svc_a"}, core.Caller{PrincipalID: "usr_ops_a"}, core.Caller{PrincipalID: "usr_routine"}

	remove := contract.IdentityBindingsConfig{Bindings: []contract.IdentityBinding{b("U_BOB", Bob)}}                         // drops U_ALICE
	repoint := contract.IdentityBindingsConfig{Bindings: []contract.IdentityBinding{b("U_ALICE", Alice), b("U_BOB", Carol)}} // U_BOB: Bob -> Carol (no grants)
	for _, tc := range []struct {
		name string
		c    core.Caller
		cfg  contract.IdentityBindingsConfig
		code string
	}{
		{"service removes", svcA, remove, "human_principal_required"},
		{"service re-points", svcA, repoint, "human_principal_required"},
		{"routine-only human removes", routine, remove, "cross_project_authority"},
		{"single-project human removes a two-project principal", opsA, remove, "cross_project_authority"},
		// Carol holds no grants, so only the displaced principal (Bob: proj_a, proj_b) gates the re-point.
		{"single-project human re-points away from a two-project principal", opsA, repoint, "cross_project_authority"},
	} {
		before := v.Count(`SELECT COUNT(*) FROM events WHERE kind='config.denied'`)
		_, err := putCfg(v, tc.c, resBindings, "", 0, tc.cfg)
		ee := wantCode(t, err, tc.code)
		if ee.Kind != core.KindDenied {
			t.Fatalf("%s: kind %v", tc.name, ee.Kind)
		}
		if v.Count(`SELECT COUNT(*) FROM events WHERE kind='config.denied'`) != before+1 {
			t.Fatalf("%s: the refusal must be an audit event", tc.name)
		}
		if live("U_ALICE") != Alice || live("U_BOB") != Bob {
			t.Fatalf("%s: a refused change mutated the live bindings", tc.name)
		}
	}
	if revs, pend, _ := cfgRows(v); revs != 0 || pend != 0 {
		t.Fatalf("refusals must persist no revision: revs=%d pending=%d", revs, pend)
	}
	// a human holding policy_loosen in every involved project may do it, as UnbindIdentity would allow
	if r, err := putCfg(v, alice, resBindings, "", 0, remove); err != nil || r.Status != contract.ApplyEffective {
		t.Fatalf("%+v %v", r, err)
	}
	if live("U_ALICE") != "" {
		t.Fatal("authorized removal not applied")
	}
}

// ---- remediation: the proposer is re-authorized at the boundary (F7) ----------

func TestConfigPromotionDiscardsChangeWhoseProposerLostAuthority(t *testing.T) {
	for _, tc := range []struct {
		name   string
		revoke func(v *Env)
	}{
		{"grant revoked", func(v *Env) { must(t, v.St.PutGrant(bg, "usr_prop", ProjA, contract.TierRoutine)) }},
		{"principal demoted to service", func(v *Env) {
			must(t, v.St.PutPrincipal(bg, "usr_prop", contract.PrincipalService, "P"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := New(t)
			must(t, v.St.PutPrincipal(bg, "usr_prop", contract.PrincipalHuman, "P"))
			must(t, v.St.PutGrant(bg, "usr_prop", ProjA, contract.TierRoutine, contract.TierPolicyLoosen))
			prop := core.Caller{PrincipalID: "usr_prop"}
			_, err := putCfg(v, prop, resConn, ConnM, 0, connMirror(func(p *contract.ConnectionConfigPayload) { p.Enabled = false }))
			must(t, err)
			r, err := putCfg(v, prop, resConn, ConnM, 1, connMirror()) // queued enable
			must(t, err)
			if r.Status != contract.ApplyNextBoundary {
				t.Fatalf("%+v", r)
			}
			tc.revoke(v)
			v.Task("REF-reauth")
			if liveEnabled(v, ConnM) {
				t.Fatal("a queued loosen was applied after its proposer lost the authority")
			}
			if d := getCfg(t, v, alice, resConn, ConnM); len(d.Pending) != 0 || d.EffectiveRev != 1 {
				t.Fatalf("the queued change must be discarded, the effective document untouched: %+v", d)
			}
			if cfgEvents(v, core.EventConfigPromoted, "connections", ConnM) != 0 {
				t.Fatal("must not be promoted")
			}
			if v.Count(`SELECT COUNT(*) FROM events WHERE kind='config.denied' AND outcome='denied' AND json_extract(detail,'$.code')='promotion_unauthorized' AND json_extract(detail,'$.resourceKey')=? AND json_extract(detail,'$.configRev')=2`, ConnM) != 1 {
				t.Fatal("the discard must be a recorded config.denied event")
			}
		})
	}
}
