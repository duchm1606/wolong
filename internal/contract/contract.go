// Package contract holds the canonical seam types of Wolong v1: the three
// inbound envelopes, the outbound intents, and the shared enums. Field names
// follow docs/CONNECTOR-CONTRACT.md exactly. The package has no behavior
// beyond validation of closed sets; Core never branches on connectorType.
package contract

import (
	"encoding/json"
	"fmt"
)

// SchemaVersion is the envelope schema version accepted by Core.
const SchemaVersion = 1

// Envelope types (closed set of three inbound envelopes).
const (
	EnvelopeNormalizedSignal = "NormalizedSignal"
	EnvelopeDecisionReply    = "DecisionReply"
	EnvelopeHumanChatTurn    = "HumanChatTurn"
)

// SignalKind is the closed set of signal kinds.
type SignalKind string

const (
	WorkRequested SignalKind = "work_requested"
	WorkUpdated   SignalKind = "work_updated"
	CheckFailed   SignalKind = "check_failed"
	CheckPassed   SignalKind = "check_passed"
	WorkClosed    SignalKind = "work_closed"
)

// Valid reports whether k belongs to the closed signalKind set.
func (k SignalKind) Valid() bool {
	switch k {
	case WorkRequested, WorkUpdated, CheckFailed, CheckPassed, WorkClosed:
		return true
	}
	return false
}

// PrincipalKind distinguishes humans from service accounts.
type PrincipalKind string

const (
	PrincipalHuman   PrincipalKind = "human"
	PrincipalService PrincipalKind = "service"
)

// Valid reports whether k is a known principal kind.
func (k PrincipalKind) Valid() bool { return k == PrincipalHuman || k == PrincipalService }

// AuthorityTier classifies a decision.
type AuthorityTier string

const (
	TierRoutine      AuthorityTier = "routine"
	TierIrreversible AuthorityTier = "irreversible"
	TierPolicyLoosen AuthorityTier = "policy_loosen"
)

// Valid reports whether t is a known tier.
func (t AuthorityTier) Valid() bool {
	return t == TierRoutine || t == TierIrreversible || t == TierPolicyLoosen
}

// HumanOnly reports whether the tier may be closed only by an authenticated
// Operator API session of a human principal (never chat, never service).
func (t AuthorityTier) HumanOnly() bool { return t == TierIrreversible || t == TierPolicyLoosen }

// EscalationKind is the class of a decision packet.
type EscalationKind string

const (
	EscalationNeedsDecision EscalationKind = "needs_decision"
	EscalationBlocked       EscalationKind = "blocked"
)

// ReplyMode of a DecisionReply.
type ReplyMode string

const (
	ReplyStructuredChoice ReplyMode = "structured_choice"
	ReplyFreeText         ReplyMode = "free_text"
)

// DeliveryStatus is the DeliveryReceipt status set.
type DeliveryStatus string

const (
	DeliveryDelivered      DeliveryStatus = "delivered"
	DeliveryRetryableError DeliveryStatus = "retryable_error"
	DeliveryPermanentError DeliveryStatus = "permanent_error"
	DeliveryUncertain      DeliveryStatus = "delivery_uncertain"
)

// Valid reports whether s is a known receipt status.
func (s DeliveryStatus) Valid() bool {
	switch s {
	case DeliveryDelivered, DeliveryRetryableError, DeliveryPermanentError, DeliveryUncertain:
		return true
	}
	return false
}

// Actor identifies who produced an external event.
type Actor struct {
	ExternalActorID    string `json:"externalActorId"`
	DisplayName        string `json:"displayName,omitempty"`
	VerifiedByPlatform bool   `json:"verifiedByPlatform"`
	IsSelfBot          bool   `json:"isSelfBot"`
}

// ParentRef points at the parent external object.
type ParentRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// ExternalRef identifies the external work object.
type ExternalRef struct {
	Kind      string     `json:"kind"`
	ID        string     `json:"id"`
	URL       string     `json:"url,omitempty"`
	ParentRef *ParentRef `json:"parentRef,omitempty"`
}

// UntrustedPayload is free text from outside; it never grants authority.
type UntrustedPayload struct {
	Title    string            `json:"title,omitempty"`
	Body     string            `json:"body,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// NormalizedSignal is an external work or lifecycle event.
type NormalizedSignal struct {
	SchemaVersion     int              `json:"schemaVersion"`
	EnvelopeType      string           `json:"envelopeType"`
	ConnectionID      string           `json:"connectionId"`
	SourceEventID     string           `json:"sourceEventId"`
	ExternalMessageID string           `json:"externalMessageId,omitempty"`
	OriginDeliveryKey string           `json:"originDeliveryKey,omitempty"`
	OccurredAt        string           `json:"occurredAt"`
	ReceivedAt        string           `json:"receivedAt"`
	ExternalRef       ExternalRef      `json:"externalRef"`
	SignalKind        SignalKind       `json:"signalKind"`
	Actor             Actor            `json:"actor"`
	UntrustedPayload  UntrustedPayload `json:"untrustedPayload"`
	// RunnerKind names the runner strategy for a task this signal opens; empty
	// means the fixed pipeline. It is read only when a signal creates a task,
	// and a task's runner kind never changes afterwards.
	RunnerKind RunnerKind `json:"runnerKind,omitempty"`
}

// ChannelContext locates a reply inside a chat surface.
type ChannelContext struct {
	ChannelID string `json:"channelId"`
	ThreadID  string `json:"threadId,omitempty"`
}

// DecisionReply is a human response to an open decision delivered via a connector.
type DecisionReply struct {
	SchemaVersion     int             `json:"schemaVersion"`
	EnvelopeType      string          `json:"envelopeType"`
	ConnectionID      string          `json:"connectionId"`
	SourceEventID     string          `json:"sourceEventId"`
	ExternalMessageID string          `json:"externalMessageId,omitempty"`
	DeliveryKey       string          `json:"deliveryKey"`
	OccurredAt        string          `json:"occurredAt"`
	ReceivedAt        string          `json:"receivedAt"`
	DecisionID        string          `json:"decisionId"`
	ReplyMode         ReplyMode       `json:"replyMode"`
	ChoiceID          *string         `json:"choiceId"`
	UntrustedText     *string         `json:"untrustedText"`
	Actor             Actor           `json:"actor"`
	ChannelContext    *ChannelContext `json:"channelContext,omitempty"`
}

// HumanChatTurn is a conversational message to the Main Bot (pull surface).
type HumanChatTurn struct {
	SchemaVersion     int    `json:"schemaVersion"`
	EnvelopeType      string `json:"envelopeType"`
	ConnectionID      string `json:"connectionId"`
	SourceEventID     string `json:"sourceEventId"`
	ExternalMessageID string `json:"externalMessageId,omitempty"`
	OccurredAt        string `json:"occurredAt"`
	Actor             Actor  `json:"actor"`
	ConversationKey   string `json:"conversationKey"`
	UntrustedText     string `json:"untrustedText"`
}

// Choice is one structured option of a decision revision.
type Choice struct {
	ChoiceID string `json:"choiceId"`
	Label    string `json:"label"`
}

// Target locates the delivery destination inside a connection.
type Target struct {
	ChannelID string `json:"channelId"`
	ThreadID  string `json:"threadId,omitempty"`
}

// DecisionDelivery is the outbound intent that delivers a decision packet.
type DecisionDelivery struct {
	SchemaVersion    int            `json:"schemaVersion"`
	IntentType       string         `json:"intentType"`
	DeliveryKey      string         `json:"deliveryKey"`
	ConnectionID     string         `json:"connectionId"`
	DeliveryRole     string         `json:"deliveryRole"`
	DecisionID       string         `json:"decisionId"`
	DecisionRevision int            `json:"decisionRevision"`
	TaskID           string         `json:"taskId"`
	EscalationKind   EscalationKind `json:"escalationKind"`
	AuthorityTier    AuthorityTier  `json:"authorityTier"`
	Summary          string         `json:"summary"`
	Evidence         []string       `json:"evidence"`
	Choices          []Choice       `json:"choices"`
	DefaultChoiceID  string         `json:"defaultChoiceId,omitempty"`
	CostOfWaiting    string         `json:"costOfWaiting,omitempty"`
	PortalURL        string         `json:"portalUrl,omitempty"`
	Target           *Target        `json:"target,omitempty"`
	ExpiresAt        string         `json:"expiresAt,omitempty"`
	IsRetry          bool           `json:"isRetry"`
}

// Delivery roles.
const (
	// RolePrimary is the actionable prompt on the project's primary decision channel.
	RolePrimary = "primary"
	// RoleMirror is a read-only status copy; it never closes a decision.
	RoleMirror = "mirror"
	// RoleFallback is an actionable prompt Core emits on a secondary connection
	// when the primary delivery failed; it closes a decision like a primary one.
	RoleFallback = "fallback"
	// RoleWriteback is the outbox role of an ExternalWriteback (not a decision prompt).
	RoleWriteback = "writeback"
)

// DeliveryReceipt is the connector's record of an outbound attempt.
type DeliveryReceipt struct {
	SchemaVersion     int            `json:"schemaVersion"`
	DeliveryKey       string         `json:"deliveryKey"`
	ConnectionID      string         `json:"connectionId"`
	Status            DeliveryStatus `json:"status"`
	ExternalMessageID string         `json:"externalMessageId,omitempty"`
	ExternalThreadID  string         `json:"externalThreadId,omitempty"`
	AttemptedAt       string         `json:"attemptedAt"`
	Error             *string        `json:"error"`
	// RetriesStopped is an additive, optional extension of the section 4.3
	// receipt (omitted when false, so receipts of other connectors are
	// unchanged). A connector sets it on a delivery_uncertain receipt for an
	// ExternalWriteback when it refused to retry blindly (section 5.2.2: the
	// action is neither idempotent nor reconcilable). Core then parks the
	// intent instead of re-leasing it; the delivery_uncertain receipt and alert
	// stay visible for reconciliation. Core ignores it on any other status and
	// on a DecisionDelivery, which is always retried (at-least-once).
	RetriesStopped bool `json:"retriesStopped,omitempty"`
}

// Decode strictly decodes one inbound envelope of a known type. Unknown
// envelope types are rejected: only the three canonical envelopes exist.
func DecodeEnvelope(raw []byte) (any, error) {
	var head struct {
		EnvelopeType  string `json:"envelopeType"`
		SchemaVersion int    `json:"schemaVersion"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, fmt.Errorf("contract: decode envelope: %w", err)
	}
	if head.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("contract: unsupported schemaVersion %d", head.SchemaVersion)
	}
	switch head.EnvelopeType {
	case EnvelopeNormalizedSignal:
		var v NormalizedSignal
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, err
		}
		return v, nil
	case EnvelopeDecisionReply:
		var v DecisionReply
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, err
		}
		return v, nil
	case EnvelopeHumanChatTurn:
		var v HumanChatTurn
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, err
		}
		return v, nil
	}
	return nil, fmt.Errorf("contract: unknown envelopeType %q", head.EnvelopeType)
}
