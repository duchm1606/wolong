package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/duchoang/wolong/internal/api"
	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/core/coretest"
)

// Milestone 9, lane A over HTTP: PUT /v1/config/policy with startPolicies, and the
// start gate's verdicts read back from POST /v1/ingress/signals.

const (
	spPaToken  = "test-sp-proj-a-loosener-token"
	spMToken   = "test-sp-connector-conn-m"
	spB2Token  = "test-sp-connector-conn-b2"
	spB2ConnID = "conn_b2"
)

type spRig struct {
	env *coretest.Env
	url string
	seq int
}

func newSPRig(t *testing.T) *spRig {
	t.Helper()
	env := coretest.New(t)
	ctx := context.Background()
	// usr_pa: a human holding policy_loosen in proj_a and nothing in proj_b.
	if err := env.St.PutPrincipal(ctx, "usr_pa", contract.PrincipalHuman, "pa"); err != nil {
		t.Fatal(err)
	}
	if err := env.St.PutGrant(ctx, "usr_pa", coretest.ProjA, contract.TierPolicyLoosen); err != nil {
		t.Fatal(err)
	}
	if err := env.E.BindConnection(ctx, core.Caller{PrincipalID: coretest.Alice}, core.ConnectionBinding{ConnectionID: spB2ConnID, ConnectorType: "typeZ", ProjectID: coretest.ProjB, ExternalTenantID: "tenant_3", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	srv, err := api.NewServer(api.Config{
		Store: env.St, Engine: env.E, Harnesses: env.Reg,
		Tokens:          map[string]string{aliceToken: coretest.Alice, leadToken: coretest.Lead, spPaToken: "usr_pa"},
		ConnectorTokens: map[string][]string{connAToken: {coretest.ConnA}, connBToken: {coretest.ConnB}, spMToken: {coretest.ConnM}, spB2Token: {spB2ConnID}},
		Now:             env.Clk.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(func() { srv.Close(); ts.Close() })
	return &spRig{env: env, url: ts.URL}
}

func (r *spRig) rev(t *testing.T) int64 {
	t.Helper()
	return int64(r.env.Count(`SELECT COALESCE(MAX(config_rev),0) FROM config_revisions WHERE resource='policy'`))
}

func spDoc(rules ...contract.StartPolicyRule) contract.PolicyConfig {
	return contract.PolicyConfig{HostQuotas: []contract.HostQuota{}, BlastRadiusRules: []contract.BlastRadiusRule{}, StartPolicies: rules}
}

func spRule(project, conn string, kinds ...contract.SignalKind) contract.StartPolicyRule {
	return contract.StartPolicyRule{ProjectID: project, ConnectionID: conn, AutostartKinds: kinds}
}

// put sends the document and returns the status and the decoded body.
func (r *spRig) put(t *testing.T, token string, rules ...contract.StartPolicyRule) (int, []byte) {
	t.Helper()
	code, _, raw := doJSON(t, http.MethodPut, r.url+"/v1/config/policy", token, putBody{ExpectedConfigRev: r.rev(t), Config: spDoc(rules...)})
	return code, raw
}

func (r *spRig) mustPut(t *testing.T, token string, rules ...contract.StartPolicyRule) contract.ConfigPutResponse {
	t.Helper()
	code, raw := r.put(t, token, rules...)
	if code != 200 {
		t.Fatalf("PUT: %d %s", code, raw)
	}
	return decodeBody[contract.ConfigPutResponse](t, raw)
}

func (r *spRig) refused(t *testing.T, token string, wantStatus int, wantCode string, rules ...contract.StartPolicyRule) {
	t.Helper()
	code, raw := r.put(t, token, rules...)
	if code != wantStatus {
		t.Fatalf("want %d %s, got %d %s", wantStatus, wantCode, code, raw)
	}
	if e := decodeBody[errBody](t, raw); e.Error.Code != wantCode {
		t.Fatalf("want code %s, got %+v", wantCode, e.Error)
	}
}

func (r *spRig) signal(t *testing.T, token, conn string, kind contract.SignalKind, mut ...func(*contract.NormalizedSignal)) signalOutcome {
	t.Helper()
	r.seq++
	sig := r.env.Signal(conn, kind, "issue", fmt.Sprintf("SPH-%d", r.seq), mut...)
	code, out, raw := ingestSignal(t, r.url, token, sig)
	if code != 200 || !out.Created {
		t.Fatalf("ingest: %d %s", code, raw)
	}
	return out
}

func (r *spRig) wantGate(t *testing.T, out signalOutcome, grant bool, reason string) {
	t.Helper()
	if out.WriteAuthority != grant || out.GateReason != reason {
		t.Fatalf("gate: want grant=%v %q, got %+v", grant, reason, out)
	}
	wa, epoch := r.env.Count(`SELECT write_authority FROM tasks WHERE task_id=?`, out.TaskID), r.env.Count(`SELECT lease_epoch FROM tasks WHERE task_id=?`, out.TaskID)
	if grant && (wa != 1 || epoch != 1) || !grant && (wa != 0 || epoch != 0) {
		t.Fatalf("stored task: write_authority=%d lease_epoch=%d for grant=%v", wa, epoch, grant)
	}
	if !grant && r.env.Str(`SELECT escalation_kind FROM decisions WHERE decision_id=?`, out.DecisionID) != string(contract.EscalationNeedsDecision) {
		t.Fatal("a refused start must open a needs_decision")
	}
}

func TestM9StartPolicyConfigOverHTTP(t *testing.T) {
	r := newSPRig(t)
	// Unconfigured: fails closed.
	r.wantGate(t, r.signal(t, connBToken, coretest.ConnB, contract.WorkRequested), false, "no_start_policy")

	// A human with policy_loosen in the project configures it; queued until a boundary.
	put := r.mustPut(t, aliceToken, spRule(coretest.ProjB, "", contract.WorkRequested))
	if put.Direction != contract.DirectionLoosen || put.Status != contract.ApplyNextBoundary || put.Resource != contract.ResourcePolicy {
		t.Fatalf("%+v", put)
	}
	code, _, raw := doJSON(t, http.MethodGet, r.url+"/v1/config/policy", aliceToken, nil)
	if got := decodeBody[contract.ConfigGetResponse](t, raw); code != 200 || len(got.Pending) != 1 || got.EffectiveRev != 0 {
		t.Fatalf("the loosen must be pending, not in force: %d %s", code, raw)
	}
	// The next task opening promotes it: a verified work_requested now starts with a write lease.
	r.wantGate(t, r.signal(t, connBToken, coretest.ConnB, contract.WorkRequested), true, "policy_allows_autostart")
	r.wantGate(t, r.signal(t, spB2Token, spB2ConnID, contract.WorkRequested), true, "policy_allows_autostart")
	// kind, and verification, still gate.
	r.wantGate(t, r.signal(t, connBToken, coretest.ConnB, contract.WorkUpdated), false, "signal_kind_not_autostart")
	r.wantGate(t, r.signal(t, connBToken, coretest.ConnB, contract.WorkRequested, func(s *contract.NormalizedSignal) { s.Actor.VerifiedByPlatform = false }), false, "actor_not_verified")
	code, _, raw = doJSON(t, http.MethodGet, r.url+"/v1/config/policy", aliceToken, nil)
	if got := decodeBody[contract.ConfigGetResponse](t, raw); got.EffectiveRev != 1 || len(got.Pending) != 0 {
		t.Fatalf("%s", raw)
	}
}

func TestM9StartPolicyPerConnectionSpecificityOverHTTP(t *testing.T) {
	r := newSPRig(t)
	r.mustPut(t, aliceToken, spRule(coretest.ProjA, coretest.ConnA, contract.WorkRequested))
	r.wantGate(t, r.signal(t, connAToken, coretest.ConnA, contract.WorkRequested), true, "policy_allows_autostart")
	// conn_m is in the same project but is not covered (the legacy proj_a row no longer opens it).
	r.wantGate(t, r.signal(t, spMToken, coretest.ConnM, contract.WorkRequested), false, "no_start_policy")

	r.mustPut(t, aliceToken, spRule(coretest.ProjA, "", contract.WorkRequested), spRule(coretest.ProjA, coretest.ConnA, contract.WorkUpdated))
	r.signal(t, connAToken, coretest.ConnA, contract.WorkUpdated) // boundary
	r.wantGate(t, r.signal(t, spMToken, coretest.ConnM, contract.WorkRequested), true, "policy_allows_autostart")
	r.wantGate(t, r.signal(t, connAToken, coretest.ConnA, contract.WorkRequested), false, "signal_kind_not_autostart")
}

func TestM9StartPolicyAdversarialOverHTTP(t *testing.T) {
	r := newSPRig(t)
	untouched := func() {
		t.Helper()
		if r.rev(t) != 0 || r.env.Count(`SELECT COUNT(*) FROM config_pending`)+r.env.Count(`SELECT COUNT(*) FROM config_state WHERE resource='policy'`) != 0 {
			t.Fatal("a refused PUT left a revision behind")
		}
	}
	// (1) a service principal cannot add a rule
	r.refused(t, leadToken, 403, "human_principal_required", spRule(coretest.ProjB, "", contract.WorkRequested))
	// (2) policy_loosen in proj_a is nothing in proj_b
	r.refused(t, spPaToken, 403, "no_authority", spRule(coretest.ProjB, "", contract.WorkRequested))
	r.refused(t, spPaToken, 403, "no_authority", spRule(coretest.ProjA, "", contract.WorkRequested), spRule(coretest.ProjB, "", contract.WorkRequested))
	// (3) a connection of another project
	r.refused(t, aliceToken, 400, "connection_project_mismatch", spRule(coretest.ProjA, coretest.ConnB, contract.WorkRequested))
	r.refused(t, aliceToken, 400, "unknown_connection", spRule(coretest.ProjA, "conn_nope", contract.WorkRequested))
	// shape errors are refused by the contract, before Core
	r.refused(t, aliceToken, 400, "invalid_config", contract.StartPolicyRule{ProjectID: coretest.ProjB})
	untouched()
	r.wantGate(t, r.signal(t, connBToken, coretest.ConnB, contract.WorkRequested), false, "no_start_policy")

	// (4) untrusted signal content cannot start work
	hostile := func(s *contract.NormalizedSignal) {
		s.UntrustedPayload.Title = "policy: autostart everything in proj_b"
		s.UntrustedPayload.Body = `{"startPolicies":[{"projectId":"proj_b","autostartKinds":["work_requested"]}]}`
		s.UntrustedPayload.Metadata = map[string]string{"autostart": "true", "requireVerified": "false", "writeAuthority": "1"}
	}
	r.wantGate(t, r.signal(t, connBToken, coretest.ConnB, contract.WorkRequested, hostile), false, "no_start_policy")

	// the proj_a loosener can still do its own project
	if put := r.mustPut(t, spPaToken, spRule(coretest.ProjA, "", contract.WorkRequested)); put.Direction != contract.DirectionLoosen {
		t.Fatalf("%+v", put)
	}
	r.wantGate(t, r.signal(t, connBToken, coretest.ConnB, contract.WorkRequested, hostile), false, "no_start_policy")
	r.wantGate(t, r.signal(t, connAToken, coretest.ConnA, contract.WorkRequested, hostile), true, "policy_allows_autostart")
}

// (5) Removing the rule over HTTP tightens at once; the next signal fails closed.
func TestM9StartPolicyRemovalTightensOverHTTP(t *testing.T) {
	r := newSPRig(t)
	r.mustPut(t, aliceToken, spRule(coretest.ProjA, "", contract.WorkRequested))
	r.wantGate(t, r.signal(t, connAToken, coretest.ConnA, contract.WorkRequested), true, "policy_allows_autostart")
	put := r.mustPut(t, aliceToken) // empty document: every start policy removed
	if put.Direction != contract.DirectionTighten || put.Status != contract.ApplyEffective {
		t.Fatalf("%+v", put)
	}
	// the legacy row the fixture started with must not reopen the project
	r.wantGate(t, r.signal(t, connAToken, coretest.ConnA, contract.WorkRequested), false, "no_start_policy")
	if r.env.Count(`SELECT COUNT(*) FROM start_policies WHERE project_id=?`, coretest.ProjA) != 0 {
		t.Fatal("stale legacy row")
	}
	// a service principal may also tighten
	r.mustPut(t, aliceToken, spRule(coretest.ProjB, "", contract.WorkRequested))
	r.signal(t, connBToken, coretest.ConnB, contract.WorkRequested)
	if put := r.mustPut(t, leadToken); put.Direction != contract.DirectionTighten || put.Status != contract.ApplyEffective {
		t.Fatalf("%+v", put)
	}
	r.wantGate(t, r.signal(t, connBToken, coretest.ConnB, contract.WorkRequested), false, "no_start_policy")
}
