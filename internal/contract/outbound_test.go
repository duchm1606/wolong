package contract_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/duchoang/wolong/internal/contract"
)

const writebackJSON = `{
  "schemaVersion": 1, "intentType": "ExternalWriteback", "deliveryKey": "wb_task_1_status_2", "connectionId": "conn_x",
  "action": "upsert_status_card", "externalRef": {"kind": "issue", "id": "ENG-1", "url": "https://example.invalid/ENG-1"},
  "payload": {"canonicalState": "needs_decision", "headline": "issue ENG-1: Needs a decision", "bodyMarkdown": "**Status:** x",
              "artifacts": [{"label": "log", "url": "https://example.invalid/log"}]},
  "isRetry": false
}`

func TestExternalWritebackRoundTripAndClosedActions(t *testing.T) {
	o, err := contract.DecodeOutbound([]byte(writebackJSON))
	if err != nil || o.IntentType() != contract.IntentExternalWriteback || o.ExternalWriteback == nil || o.DecisionDelivery != nil {
		t.Fatal(o, err)
	}
	w := o.ExternalWriteback
	if w.Action != contract.ActionUpsertStatusCard || w.ExternalRef.ID != "ENG-1" || w.Payload.CanonicalState != "needs_decision" || len(w.Payload.Artifacts) != 1 || o.DeliveryKey() != "wb_task_1_status_2" || o.ConnectionID() != "conn_x" {
		t.Fatalf("%+v", w)
	}
	// Round trip: the union marshals as the member itself, field names stable.
	raw, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	var generic, want map[string]any
	_ = json.Unmarshal(raw, &generic)
	_ = json.Unmarshal([]byte(writebackJSON), &want)
	if len(generic) != len(want) {
		t.Fatalf("fields drifted: %s", raw)
	}
	for k := range want {
		if _, ok := generic[k]; !ok {
			t.Errorf("ExternalWriteback lost field %q", k)
		}
	}
	// Closed action set.
	want5 := []string{"post_comment", "upsert_status_card", "transition_state", "attach_artifact", "update_message"}
	if len(contract.WritebackActions) != len(want5) {
		t.Fatal(contract.WritebackActions)
	}
	for i, a := range want5 {
		if string(contract.WritebackActions[i]) != a || !contract.WritebackAction(a).Valid() {
			t.Fatalf("action %s", a)
		}
	}
	for _, bad := range []string{"delete_issue", "", "POST_COMMENT"} {
		if contract.WritebackAction(bad).Valid() {
			t.Fatalf("%q must not be a valid action", bad)
		}
		if _, err := contract.DecodeOutbound([]byte(strings.Replace(writebackJSON, `"upsert_status_card"`, `"`+bad+`"`, 1))); err == nil {
			t.Fatalf("action %q accepted", bad)
		}
	}
	// Strictness: unknown fields and missing ref are rejected.
	if _, err := contract.DecodeOutbound([]byte(strings.Replace(writebackJSON, `"isRetry": false`, `"isRetry": false, "sneaky": 1`, 1))); err == nil {
		t.Fatal("unknown field accepted")
	}
	if _, err := contract.DecodeOutbound([]byte(strings.Replace(writebackJSON, `"id": "ENG-1", `, ``, 1))); err == nil {
		t.Fatal("writeback without externalRef.id accepted")
	}
	if _, err := contract.DecodeOutbound([]byte(strings.Replace(writebackJSON, `"schemaVersion": 1`, `"schemaVersion": 2`, 1))); err == nil {
		t.Fatal("future schema accepted")
	}
}

// The seam is one-directional: ExternalWriteback is an outbound intent, never an inbound envelope.
func TestExternalWritebackIsNeverAnInboundEnvelope(t *testing.T) {
	if _, err := contract.DecodeEnvelope([]byte(writebackJSON)); err == nil {
		t.Fatal("DecodeEnvelope accepted an ExternalWriteback (intentType)")
	}
	asEnvelope := strings.Replace(writebackJSON, `"intentType": "ExternalWriteback"`, `"envelopeType": "ExternalWriteback"`, 1)
	if _, err := contract.DecodeEnvelope([]byte(asEnvelope)); err == nil || !strings.Contains(err.Error(), "unknown envelopeType") {
		t.Fatalf("DecodeEnvelope must reject envelopeType ExternalWriteback: %v", err)
	}
	for _, in := range []string{
		`{"schemaVersion":1,"envelopeType":"NormalizedSignal"}`,
		`{"schemaVersion":1,"envelopeType":"DecisionReply"}`,
		`{"schemaVersion":1,"envelopeType":"HumanChatTurn"}`,
		`{"schemaVersion":1,"intentType":"NormalizedSignal"}`,
	} {
		if _, err := contract.DecodeOutbound([]byte(in)); err == nil {
			t.Fatalf("DecodeOutbound accepted inbound %s", in)
		}
	}
}

func TestOutboundIntentUnion(t *testing.T) {
	var none contract.OutboundIntent
	if none.IntentType() != "" || none.DeliveryKey() != "" {
		t.Fatal("empty union")
	}
	if _, err := json.Marshal(none); err == nil {
		t.Fatal("an empty union must not marshal")
	}
	both := contract.OutboundIntent{DecisionDelivery: &contract.DecisionDelivery{}, ExternalWriteback: &contract.ExternalWriteback{}}
	if both.IntentType() != "" {
		t.Fatal("a union with two members is invalid")
	}
	dd := contract.OutboundIntent{DecisionDelivery: &contract.DecisionDelivery{SchemaVersion: 1, IntentType: contract.IntentDecisionDelivery, DeliveryKey: "del_1", ConnectionID: "c", DeliveryRole: contract.RoleFallback, IsRetry: true,
		DecisionID: "d", DecisionRevision: 1, TaskID: "t", EscalationKind: contract.EscalationNeedsDecision, AuthorityTier: contract.TierRoutine, Summary: "s", Evidence: []string{"e"}, Choices: []contract.Choice{{ChoiceID: "a", Label: "A"}}}}
	raw, err := json.Marshal(dd)
	if err != nil {
		t.Fatal(err)
	}
	var back contract.OutboundIntent
	if err := json.Unmarshal(raw, &back); err != nil || back.DecisionDelivery == nil || back.DecisionDelivery.DeliveryRole != "fallback" || !back.IsRetry() || back.DeliveryKey() != "del_1" || back.ConnectionID() != "c" {
		t.Fatal(back, err)
	}
	if contract.RoleFallback != "fallback" || contract.RolePrimary != "primary" || contract.RoleMirror != "mirror" {
		t.Fatal("role constants")
	}
}

func TestCircuitAndLimitTypes(t *testing.T) {
	for _, s := range []contract.CircuitState{"closed", "open", "half_open"} {
		if !s.Valid() {
			t.Fatal(s)
		}
	}
	for _, s := range []contract.CircuitState{"", "ajar", "HALF_OPEN", "half-open"} {
		if s.Valid() {
			t.Fatalf("%q valid", s)
		}
	}
	if !(contract.RateLimitConfig{RPM: 1, Burst: 1}).Valid() || (contract.RateLimitConfig{RPM: 0, Burst: 1}).Valid() || (contract.RateLimitConfig{RPM: 1, Burst: 0}).Valid() {
		t.Fatal("rate limit validity")
	}
	if !(contract.CircuitBreakerConfig{ConsecutiveFailures: 1, CooldownSec: 1}).Valid() || (contract.CircuitBreakerConfig{ConsecutiveFailures: 1}).Valid() {
		t.Fatal("breaker validity")
	}
	raw, _ := json.Marshal(contract.ConnectionHealth{CircuitState: contract.CircuitHalfOpen, ConsecutiveFailures: 2})
	if string(raw) != `{"circuitState":"half_open","consecutiveFailures":2}` {
		t.Fatal(string(raw))
	}
}

func TestCapabilityManifestValidate(t *testing.T) {
	ok := contract.CapabilityManifest{SchemaVersion: 1, ConnectorType: "typeX", Inbound: []string{contract.EnvelopeNormalizedSignal, contract.EnvelopeDecisionReply},
		Outbound: []string{contract.IntentDecisionDelivery, contract.IntentExternalWriteback}, WritebackActions: []contract.WritebackAction{contract.ActionPostComment}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*contract.CapabilityManifest){
		"version":          func(m *contract.CapabilityManifest) { m.SchemaVersion = 9 },
		"no type":          func(m *contract.CapabilityManifest) { m.ConnectorType = "" },
		"outbound inbound": func(m *contract.CapabilityManifest) { m.Inbound = []string{contract.IntentExternalWriteback} },
		"inbound outbound": func(m *contract.CapabilityManifest) { m.Outbound = []string{contract.EnvelopeHumanChatTurn} },
		"bad action":       func(m *contract.CapabilityManifest) { m.WritebackActions = []contract.WritebackAction{"rm_rf"} },
	} {
		m := ok
		mut(&m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: invalid manifest accepted", name)
		}
	}
}

// CONNECTOR-CONTRACT.md §4.2 names the artifact's display text "label".
func TestArtifactWireKeyIsLabel(t *testing.T) {
	raw, err := json.Marshal(contract.Artifact{Label: "Draft PR #412", URL: "https://example.invalid/pr/412", MediaType: "text/html"})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m["label"] != "Draft PR #412" {
		t.Fatalf("artifact must marshal its text under \"label\": %s", raw)
	}
	if _, ok := m["name"]; ok {
		t.Fatalf("artifact must not marshal a \"name\" key: %s", raw)
	}
	o, err := contract.DecodeOutbound([]byte(writebackJSON))
	if err != nil || o.ExternalWriteback.Payload.Artifacts[0].Label != "log" {
		t.Fatalf("label not decoded: %+v %v", o, err)
	}
	// The pre-fix key is no longer part of the contract; strict decoding rejects it.
	if _, err := contract.DecodeOutbound([]byte(strings.Replace(writebackJSON, `"label": "log"`, `"name": "log"`, 1))); err == nil {
		t.Fatal(`artifact with the non-normative "name" key accepted`)
	}
}
