package contract_test

import (
	"encoding/json"
	"testing"

	"github.com/duchoang/wolong/internal/contract"
)

// The examples below are the JSON from docs/CONNECTOR-CONTRACT.md, verbatim
// apart from elisions in free text. A field-name drift fails here.
const signalJSON = `{
  "schemaVersion": 1, "envelopeType": "NormalizedSignal", "connectionId": "conn_github_core_app",
  "sourceEventId": "gh_delivery_9f2a4c", "externalMessageId": "comment_9812734", "originDeliveryKey": null,
  "occurredAt": "2026-11-24T10:12:00Z", "receivedAt": "2026-11-24T10:12:01Z",
  "externalRef": { "kind": "pull_request", "id": "acme/core-app#412", "url": "https://github.com/acme/core-app/pull/412", "parentRef": { "kind": "issue", "id": "CORE-184" } },
  "signalKind": "check_failed",
  "actor": { "externalActorId": "github-actions[bot]", "displayName": "GitHub Actions", "verifiedByPlatform": true, "isSelfBot": false },
  "untrustedPayload": { "title": "CI / unit-tests failed", "body": "AssertionError in billing.spec.ts...", "metadata": { "branch": "wolong/CORE-184", "headSha": "a1b2c3d4" } }
}`

const replyJSON = `{
  "schemaVersion": 1, "envelopeType": "DecisionReply", "connectionId": "conn_slack_eng", "sourceEventId": "slack_evt_01J...",
  "externalMessageId": "1732443650.004900", "deliveryKey": "del_dec_01J9X_r1_primary",
  "occurredAt": "2026-11-24T10:20:05Z", "receivedAt": "2026-11-24T10:20:05Z", "decisionId": "dec_01J9X...",
  "replyMode": "structured_choice", "choiceId": "opt_keep_compat", "untrustedText": null,
  "actor": { "externalActorId": "U04ABC123", "displayName": "Alice", "verifiedByPlatform": true, "isSelfBot": false },
  "channelContext": { "channelId": "C01ENG", "threadId": "1732443600.001200" }
}`

const chatJSON = `{
  "schemaVersion": 1, "envelopeType": "HumanChatTurn", "connectionId": "conn_slack_eng", "sourceEventId": "slack_msg_01J...",
  "externalMessageId": "1732443900.000100", "occurredAt": "2026-11-24T10:25:00Z",
  "actor": { "externalActorId": "U04ABC123", "verifiedByPlatform": true, "isSelfBot": false },
  "conversationKey": "C01ENG:1732443900.000100", "untrustedText": "What is currently blocking CORE-184?"
}`

const deliveryJSON = `{
  "schemaVersion": 1, "intentType": "DecisionDelivery", "deliveryKey": "del_dec_01J9X_r1_primary", "connectionId": "conn_slack_eng", "deliveryRole": "primary",
  "decisionId": "dec_01J9X...", "decisionRevision": 1, "taskId": "task_CORE-184", "escalationKind": "needs_decision", "authorityTier": "routine",
  "summary": "Keep legacy v1 webhook payload compatibility?", "evidence": ["tests/webhook.spec.ts:84 asserts legacy v1 fields"],
  "choices": [ { "choiceId": "opt_keep_compat", "label": "1. Keep v1 compat (recommended)" }, { "choiceId": "opt_drop_v1", "label": "2. Drop v1, update failing tests" } ],
  "defaultChoiceId": "opt_keep_compat", "costOfWaiting": "Blocks PR merge; independent migration cleanup continues.",
  "portalUrl": "https://portal.example.com/decisions/dec_01J9X...", "target": { "channelId": "C01ENG", "threadId": "1732443600.001200" },
  "expiresAt": "2026-11-25T10:15:00Z", "isRetry": false
}`

const receiptJSON = `{
  "schemaVersion": 1, "deliveryKey": "del_dec_01J9X_r1_primary", "connectionId": "conn_slack_eng", "status": "delivered",
  "externalMessageId": "1732443612.004400", "externalThreadId": "1732443600.001200", "attemptedAt": "2026-11-24T10:15:02Z", "error": null
}`

func TestSpecExamplesDecode(t *testing.T) {
	v, err := contract.DecodeEnvelope([]byte(signalJSON))
	if err != nil {
		t.Fatal(err)
	}
	s := v.(contract.NormalizedSignal)
	if s.ConnectionID != "conn_github_core_app" || s.SourceEventID != "gh_delivery_9f2a4c" || s.ExternalMessageID != "comment_9812734" || s.OriginDeliveryKey != "" ||
		s.ExternalRef.ParentRef == nil || s.ExternalRef.ParentRef.ID != "CORE-184" || s.SignalKind != contract.CheckFailed || !s.SignalKind.Valid() ||
		!s.Actor.VerifiedByPlatform || s.Actor.IsSelfBot || s.UntrustedPayload.Metadata["headSha"] != "a1b2c3d4" {
		t.Fatalf("%+v", s)
	}
	v, err = contract.DecodeEnvelope([]byte(replyJSON))
	if err != nil {
		t.Fatal(err)
	}
	r := v.(contract.DecisionReply)
	if r.ReplyMode != contract.ReplyStructuredChoice || r.ChoiceID == nil || *r.ChoiceID != "opt_keep_compat" || r.UntrustedText != nil ||
		r.DeliveryKey != "del_dec_01J9X_r1_primary" || r.ChannelContext == nil || r.ChannelContext.ThreadID != "1732443600.001200" {
		t.Fatalf("%+v", r)
	}
	v, err = contract.DecodeEnvelope([]byte(chatJSON))
	if err != nil {
		t.Fatal(err)
	}
	if c := v.(contract.HumanChatTurn); c.ConversationKey != "C01ENG:1732443900.000100" || c.UntrustedText == "" {
		t.Fatalf("%+v", c)
	}
	var d contract.DecisionDelivery
	if err := json.Unmarshal([]byte(deliveryJSON), &d); err != nil {
		t.Fatal(err)
	}
	if d.DecisionRevision != 1 || d.DeliveryRole != contract.RolePrimary || d.AuthorityTier != contract.TierRoutine || len(d.Choices) != 2 || d.Target == nil || d.PortalURL == "" || d.IsRetry {
		t.Fatalf("%+v", d)
	}
	var rc contract.DeliveryReceipt
	if err := json.Unmarshal([]byte(receiptJSON), &rc); err != nil {
		t.Fatal(err)
	}
	if rc.Status != contract.DeliveryDelivered || !rc.Status.Valid() || rc.Error != nil || rc.ExternalThreadID == "" {
		t.Fatalf("%+v", rc)
	}
}

// Re-encoding keeps the spec's field names (no silent rename on the way out).
func TestOutboundFieldNames(t *testing.T) {
	var d contract.DecisionDelivery
	_ = json.Unmarshal([]byte(deliveryJSON), &d)
	out, _ := json.Marshal(d)
	var got, want map[string]any
	_ = json.Unmarshal(out, &got)
	_ = json.Unmarshal([]byte(deliveryJSON), &want)
	for k := range want {
		if _, ok := got[k]; !ok {
			t.Errorf("DecisionDelivery lost field %q", k)
		}
	}
}

func TestClosedSetsAndRejections(t *testing.T) {
	for _, k := range []contract.SignalKind{"work_requested", "work_updated", "check_failed", "check_passed", "work_closed"} {
		if !k.Valid() {
			t.Errorf("%s should be valid", k)
		}
	}
	for _, k := range []contract.SignalKind{"", "work_deleted", "WORK_REQUESTED", "approve"} {
		if k.Valid() {
			t.Errorf("%q must be outside the closed set", k)
		}
	}
	for _, bad := range []string{`{"schemaVersion":2,"envelopeType":"NormalizedSignal"}`, `{"schemaVersion":1,"envelopeType":"ExternalWriteback"}`, `not json`, `{"schemaVersion":1}`} {
		if _, err := contract.DecodeEnvelope([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if !contract.TierIrreversible.HumanOnly() || !contract.TierPolicyLoosen.HumanOnly() || contract.TierRoutine.HumanOnly() {
		t.Fatal("human-only tiers")
	}
	if contract.PrincipalKind("robot").Valid() || !contract.PrincipalHuman.Valid() || !contract.PrincipalService.Valid() {
		t.Fatal("principal kinds")
	}
}
