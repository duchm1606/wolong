package contract

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestConfigEnumsAreClosed(t *testing.T) {
	for _, r := range []ConfigResource{"routing", "policy", "connections", "identity-bindings"} {
		if !r.Valid() {
			t.Fatalf("%q must be valid", r)
		}
	}
	for _, r := range []ConfigResource{"", "identity_bindings", "Routing", "secrets"} {
		if r.Valid() {
			t.Fatalf("%q must not be valid", r)
		}
	}
	for _, d := range []ConfigDirection{"tighten", "lateral", "loosen"} {
		if !d.Valid() {
			t.Fatalf("%q must be valid", d)
		}
	}
	if ConfigDirection("sideways").Valid() || ConfigDirection("").Valid() {
		t.Fatal("unknown direction accepted")
	}
	if !ApplyEffective.Valid() || !ApplyNextBoundary.Valid() || ApplyStatus("applied").Valid() {
		t.Fatal("apply status set is {effective, accepted_next_boundary}")
	}
	if string(ApplyEffective) != "effective" || string(ApplyNextBoundary) != "accepted_next_boundary" {
		t.Fatal("apply status wire values changed")
	}
	if !ResourceConnections.Keyed() || ResourceRouting.Keyed() || ResourcePolicy.Keyed() || ResourceIdentityBindings.Keyed() {
		t.Fatal("only connections is keyed")
	}
}

// Only a tighten is effective immediately (docs/VIEW-PROJECTION.md section 6).
func TestStatusForDirection(t *testing.T) {
	if StatusFor(DirectionTighten) != ApplyEffective {
		t.Fatal("tighten is effective")
	}
	if StatusFor(DirectionLateral) != ApplyNextBoundary || StatusFor(DirectionLoosen) != ApplyNextBoundary {
		t.Fatal("lateral and loosen wait for the next boundary")
	}
}

func TestDecodeConfigPutRequest(t *testing.T) {
	ok, err := DecodeConfigPutRequest(strings.NewReader(`{"expectedConfigRev":0,"config":{"routes":[]},"reason":"init"}`))
	if err != nil || ok.ExpectedConfigRev != 0 || ok.Reason != "init" || string(ok.Config) != `{"routes":[]}` {
		t.Fatalf("%+v %v", ok, err)
	}
	for name, body := range map[string]string{
		"missing expectedConfigRev": `{"config":{}}`,
		"null expectedConfigRev":    `{"expectedConfigRev":null,"config":{}}`,
		"negative rev":              `{"expectedConfigRev":-1,"config":{}}`,
		"missing config":            `{"expectedConfigRev":1}`,
		"null config":               `{"expectedConfigRev":1,"config":null}`,
		"unknown field":             `{"expectedConfigRev":1,"config":{},"force":true}`,
		"not json":                  `nope`,
	} {
		if _, err := DecodeConfigPutRequest(strings.NewReader(body)); err == nil {
			t.Fatalf("%s: must be refused", name)
		}
	}
}

// expectedConfigRev 0 is meaningful and must survive encoding.
func TestConfigPutRequestEncodesZeroRev(t *testing.T) {
	b, err := json.Marshal(ConfigPutRequest{Config: json.RawMessage(`{}`)})
	if err != nil || !strings.Contains(string(b), `"expectedConfigRev":0`) {
		t.Fatalf("%s %v", b, err)
	}
}

func TestConfigResponsesWireShape(t *testing.T) {
	b, _ := json.Marshal(ConfigPutResponse{Version: ConfigVersion, Resource: ResourcePolicy, ResourceKey: DefaultConfigKey, ConfigRev: 3, Direction: DirectionLoosen, Status: ApplyNextBoundary})
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	for k, want := range map[string]any{"version": 1.0, "resource": "policy", "resourceKey": "default", "configRev": 3.0, "direction": "loosen", "status": "accepted_next_boundary"} {
		if m[k] != want {
			t.Fatalf("%s = %v, want %v (%s)", k, m[k], want, b)
		}
	}
	g, _ := json.Marshal(ConfigGetResponse{Version: ConfigVersion, Resource: ResourceRouting, ResourceKey: DefaultConfigKey, Pending: []PendingConfigChange{}})
	for _, want := range []string{`"configRev":0`, `"effectiveRev":0`, `"effective":null`, `"pending":[]`} {
		if !strings.Contains(string(g), want) {
			t.Fatalf("never-written key must encode %s: %s", want, g)
		}
	}
}

func TestValidateConfigPayload(t *testing.T) {
	good := map[ConfigResource]string{
		ResourceRouting:          `{"routes":[{"role":"lead","driverId":"d1","model":"m","thinking":"high"}]}`,
		ResourcePolicy:           `{"hostQuotas":[{"hostId":"h1","limit":4}],"blastRadiusRules":[{"ruleId":"auth","pathGlobs":["auth/**"],"evidenceFloor":"team_of_reviewers"}]}`,
		ResourceConnections:      `{"enabled":true,"targetChannelId":"c","targetThreadId":"","primaryDecisionChannel":true,"mirrorDecisionStatus":false,"rateLimit":{"rpm":60,"burst":10},"circuitBreaker":{"consecutiveFailures":5,"cooldownSec":120}}`,
		ResourceIdentityBindings: `{"bindings":[{"connectorType":"t","externalTenantId":"x","externalActorId":"u","principalId":"p"}]}`,
	}
	for r, body := range good {
		if _, err := ValidateConfigPayload(r, json.RawMessage(body)); err != nil {
			t.Fatalf("%s: %v", r, err)
		}
	}
	bad := []struct {
		r    ConfigResource
		body string
	}{
		{ResourceRouting, `{"routes":[{"role":"lead"}]}`},
		{ResourceRouting, `{"routes":[{"role":"a","driverId":"d"},{"role":"a","driverId":"e"}]}`},
		{ResourceRouting, `{"routes":[],"extra":1}`},
		{ResourcePolicy, `{"hostQuotas":[{"hostId":"h","limit":-1}]}`},
		{ResourcePolicy, `{"hostQuotas":[{"hostId":"h","limit":1},{"hostId":"h","limit":2}]}`},
		{ResourcePolicy, `{"blastRadiusRules":[{"ruleId":"r","evidenceFloor":"f"}]}`},
		{ResourcePolicy, `{"blastRadiusRules":[{"ruleId":"r","minFiles":3}]}`},
		{ResourceConnections, `{"enabled":true,"rateLimit":{"rpm":0,"burst":1},"circuitBreaker":{"consecutiveFailures":1,"cooldownSec":1}}`},
		{ResourceConnections, `{"enabled":true,"projectId":"p","rateLimit":{"rpm":1,"burst":1},"circuitBreaker":{"consecutiveFailures":1,"cooldownSec":1}}`},
		{ResourceIdentityBindings, `{"bindings":[{"connectorType":"t","externalTenantId":"x","externalActorId":"u"}]}`},
		{ResourceIdentityBindings, `{"bindings":[{"connectorType":"t","externalTenantId":"x","externalActorId":"u","principalId":"p"},{"connectorType":"t","externalTenantId":"x","externalActorId":"u","principalId":"q"}]}`},
		{"bogus", `{}`},
		{ResourceRouting, `{"routes":[]} {}`},
	}
	for i, c := range bad {
		if _, err := ValidateConfigPayload(c.r, json.RawMessage(c.body)); err == nil {
			t.Fatalf("case %d (%s %s) must be refused", i, c.r, c.body)
		}
	}
}

// StartPolicies live inside the policy payload, are decoded strictly, and fail closed.
func TestPolicyStartPolicies(t *testing.T) {
	decode := func(body string) (PolicyConfig, error) {
		v, err := ValidateConfigPayload(ResourcePolicy, json.RawMessage(body))
		if err != nil {
			return PolicyConfig{}, err
		}
		return v.(PolicyConfig), nil
	}
	p, err := decode(`{"hostQuotas":[],"blastRadiusRules":[],"startPolicies":[
		{"projectId":"p1","autostartKinds":["work_requested","check_failed"]},
		{"projectId":"p1","connectionId":"c1","autostartKinds":["work_updated"],"requireVerified":false},
		{"projectId":"p2","autostartKinds":["work_requested"],"requireVerified":true}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.StartPolicies) != 3 {
		t.Fatalf("%+v", p.StartPolicies)
	}
	// Fail closed: only an explicit false drops the verification requirement.
	if r := p.StartPolicies[0]; r.RequireVerified != nil || !r.VerifiedRequired() {
		t.Fatalf("an absent requireVerified must mean true: %+v", r)
	}
	if r := p.StartPolicies[1]; r.RequireVerified == nil || r.VerifiedRequired() {
		t.Fatalf("an explicit false must stay false: %+v", r)
	}
	if r := p.StartPolicies[2]; !r.VerifiedRequired() {
		t.Fatalf("%+v", r)
	}
	if !(StartPolicyRule{}).VerifiedRequired() {
		t.Fatal("the zero rule must require verification")
	}
	// A policy without start policies is the policy of before, and encodes without the key.
	old, err := decode(`{"hostQuotas":[],"blastRadiusRules":[]}`)
	if err != nil || old.StartPolicies != nil {
		t.Fatalf("%+v %v", old, err)
	}
	if raw, _ := json.Marshal(old); strings.Contains(string(raw), "startPolicies") {
		t.Fatalf("%s", raw)
	}
	// A rule that left requireVerified out round-trips without growing one.
	if raw, _ := json.Marshal(p.StartPolicies[0]); strings.Contains(string(raw), "requireVerified") {
		t.Fatalf("%s", raw)
	}

	for name, body := range map[string]string{
		"empty projectId":        `{"startPolicies":[{"projectId":"","autostartKinds":["work_requested"]}]}`,
		"blank projectId":        `{"startPolicies":[{"projectId":"  ","autostartKinds":["work_requested"]}]}`,
		"missing projectId":      `{"startPolicies":[{"autostartKinds":["work_requested"]}]}`,
		"empty autostartKinds":   `{"startPolicies":[{"projectId":"p","autostartKinds":[]}]}`,
		"missing autostartKinds": `{"startPolicies":[{"projectId":"p"}]}`,
		"null autostartKinds":    `{"startPolicies":[{"projectId":"p","autostartKinds":null}]}`,
		"unknown kind":           `{"startPolicies":[{"projectId":"p","autostartKinds":["work_deleted"]}]}`,
		"wrong-case kind":        `{"startPolicies":[{"projectId":"p","autostartKinds":["WORK_REQUESTED"]}]}`,
		"empty kind":             `{"startPolicies":[{"projectId":"p","autostartKinds":[""]}]}`,
		"one bad kind of two":    `{"startPolicies":[{"projectId":"p","autostartKinds":["work_requested","approve"]}]}`,
		"repeated kind":          `{"startPolicies":[{"projectId":"p","autostartKinds":["work_requested","work_requested"]}]}`,
		"repeated scope":         `{"startPolicies":[{"projectId":"p","autostartKinds":["work_requested"]},{"projectId":"p","autostartKinds":["check_failed"]}]}`,
		"unknown field":          `{"startPolicies":[{"projectId":"p","autostartKinds":["work_requested"],"autostart":true}]}`,
		"requireVerified string": `{"startPolicies":[{"projectId":"p","autostartKinds":["work_requested"],"requireVerified":"no"}]}`,
		"requireVerified null+x": `{"startPolicies":[{"projectId":"p","autostartKinds":["work_requested"],"requireVerified":false,"requireSigned":true}]}`,
	} {
		if _, err := decode(body); err == nil {
			t.Errorf("%s must be refused: %s", name, body)
		}
	}
	// Two scopes of one project are fine: one rule per (project, connection).
	if _, err := decode(`{"startPolicies":[{"projectId":"p","autostartKinds":["work_requested"]},{"projectId":"p","connectionId":"c","autostartKinds":["check_failed"]},{"projectId":"p","connectionId":"d","autostartKinds":["check_failed"]}]}`); err != nil {
		t.Fatal(err)
	}
}

func TestStartPolicyRuleCovers(t *testing.T) {
	r := StartPolicyRule{ProjectID: "p", ConnectionID: "c", AutostartKinds: []SignalKind{WorkRequested, CheckFailed}}
	wide := StartPolicyRule{ProjectID: "p", AutostartKinds: []SignalKind{WorkRequested}}
	for _, tc := range []struct {
		name         string
		rule         StartPolicyRule
		project, con string
		kind         SignalKind
		want         bool
	}{
		{"exact", r, "p", "c", CheckFailed, true},
		{"other connection of the project", r, "p", "d", CheckFailed, false},
		{"other project", r, "q", "c", CheckFailed, false},
		{"kind not listed", r, "p", "c", WorkClosed, false},
		{"project-wide rule covers any connection", wide, "p", "anything", WorkRequested, true},
		{"project-wide rule still scopes the project", wide, "q", "c", WorkRequested, false},
		{"project-wide rule still scopes the kind", wide, "p", "c", CheckPassed, false},
		{"empty rule covers nothing", StartPolicyRule{}, "p", "c", WorkRequested, false},
	} {
		if got := tc.rule.Covers(tc.project, tc.con, tc.kind); got != tc.want {
			t.Errorf("%s: got %v", tc.name, got)
		}
	}
}
