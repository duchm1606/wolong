package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Outbound intent types (closed set of two). They are NOT inbound envelopes:
// DecodeEnvelope rejects ExternalWriteback, and DecodeOutbound rejects the
// three inbound envelope types.
const (
	IntentDecisionDelivery  = "DecisionDelivery"
	IntentExternalWriteback = "ExternalWriteback"
)

// WritebackAction is the closed set of canonical outbound writeback actions.
type WritebackAction string

const (
	ActionPostComment      WritebackAction = "post_comment"
	ActionUpsertStatusCard WritebackAction = "upsert_status_card"
	ActionTransitionState  WritebackAction = "transition_state"
	ActionAttachArtifact   WritebackAction = "attach_artifact"
	ActionUpdateMessage    WritebackAction = "update_message"
)

// WritebackActions lists the closed action set in a stable order.
var WritebackActions = []WritebackAction{ActionPostComment, ActionUpsertStatusCard, ActionTransitionState, ActionAttachArtifact, ActionUpdateMessage}

// Valid reports whether a belongs to the closed action set.
func (a WritebackAction) Valid() bool {
	for _, k := range WritebackActions {
		if a == k {
			return true
		}
	}
	return false
}

// Artifact is a labelled link attached to a writeback (CONNECTOR-CONTRACT.md §4.2).
type Artifact struct {
	Label     string `json:"label"`
	URL       string `json:"url"`
	MediaType string `json:"mediaType,omitempty"`
}

// WritebackPayload is the canonical, connector-neutral content of a writeback.
// A connector renders it into its own vocabulary.
type WritebackPayload struct {
	CanonicalState string     `json:"canonicalState"`
	Headline       string     `json:"headline"`
	BodyMarkdown   string     `json:"bodyMarkdown"`
	Artifacts      []Artifact `json:"artifacts"`
}

// ExternalWriteback is the outbound intent that writes canonical state back
// to an external system (status card, comment, state transition, message update).
// Delivery is at-least-once keyed by DeliveryKey: connectors must treat a
// repeated key as an idempotent upsert.
type ExternalWriteback struct {
	SchemaVersion int              `json:"schemaVersion"`
	IntentType    string           `json:"intentType"`
	DeliveryKey   string           `json:"deliveryKey"`
	ConnectionID  string           `json:"connectionId"`
	Action        WritebackAction  `json:"action"`
	ExternalRef   ExternalRef      `json:"externalRef"`
	Payload       WritebackPayload `json:"payload"`
	IsRetry       bool             `json:"isRetry"`
}

// Validate checks the closed sets and required fields of a writeback.
func (w ExternalWriteback) Validate() error {
	if w.SchemaVersion != SchemaVersion {
		return fmt.Errorf("contract: unsupported schemaVersion %d", w.SchemaVersion)
	}
	if w.IntentType != IntentExternalWriteback {
		return fmt.Errorf("contract: intentType must be %s, got %q", IntentExternalWriteback, w.IntentType)
	}
	if w.DeliveryKey == "" || w.ConnectionID == "" {
		return fmt.Errorf("contract: ExternalWriteback requires deliveryKey and connectionId")
	}
	if !w.Action.Valid() {
		return fmt.Errorf("contract: action %q is not in the closed set", w.Action)
	}
	if w.ExternalRef.Kind == "" || w.ExternalRef.ID == "" {
		return fmt.Errorf("contract: ExternalWriteback requires externalRef.kind and externalRef.id")
	}
	return nil
}

// OutboundIntent is the union of everything Core hands a connector worker.
// Exactly one member is set. On the wire it is just the member (it carries
// its own intentType), never an inbound envelope.
type OutboundIntent struct {
	DecisionDelivery  *DecisionDelivery
	ExternalWriteback *ExternalWriteback
}

// IntentType names the member that is set ("" when none is).
func (o OutboundIntent) IntentType() string {
	switch {
	case o.DecisionDelivery != nil && o.ExternalWriteback == nil:
		return IntentDecisionDelivery
	case o.ExternalWriteback != nil && o.DecisionDelivery == nil:
		return IntentExternalWriteback
	}
	return ""
}

// DeliveryKey is the idempotency key of the set member.
func (o OutboundIntent) DeliveryKey() string {
	switch o.IntentType() {
	case IntentDecisionDelivery:
		return o.DecisionDelivery.DeliveryKey
	case IntentExternalWriteback:
		return o.ExternalWriteback.DeliveryKey
	}
	return ""
}

// ConnectionID is the connection the set member is routed to.
func (o OutboundIntent) ConnectionID() string {
	switch o.IntentType() {
	case IntentDecisionDelivery:
		return o.DecisionDelivery.ConnectionID
	case IntentExternalWriteback:
		return o.ExternalWriteback.ConnectionID
	}
	return ""
}

// IsRetry reports whether the set member is a retry of an earlier attempt.
func (o OutboundIntent) IsRetry() bool {
	switch o.IntentType() {
	case IntentDecisionDelivery:
		return o.DecisionDelivery.IsRetry
	case IntentExternalWriteback:
		return o.ExternalWriteback.IsRetry
	}
	return false
}

// MarshalJSON emits the set member itself.
func (o OutboundIntent) MarshalJSON() ([]byte, error) {
	switch o.IntentType() {
	case IntentDecisionDelivery:
		return json.Marshal(o.DecisionDelivery)
	case IntentExternalWriteback:
		return json.Marshal(o.ExternalWriteback)
	}
	return nil, fmt.Errorf("contract: OutboundIntent must have exactly one member set")
}

// UnmarshalJSON decodes by intentType via DecodeOutbound.
func (o *OutboundIntent) UnmarshalJSON(raw []byte) error {
	v, err := DecodeOutbound(raw)
	if err != nil {
		return err
	}
	*o = v
	return nil
}

// DecodeOutbound strictly decodes one outbound intent. It is deliberately
// separate from DecodeEnvelope: the inbound door never accepts an outbound
// type and this one never accepts an inbound envelope. Unknown fields are rejected.
func DecodeOutbound(raw []byte) (OutboundIntent, error) {
	var head struct {
		IntentType    string `json:"intentType"`
		SchemaVersion int    `json:"schemaVersion"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return OutboundIntent{}, fmt.Errorf("contract: decode outbound intent: %w", err)
	}
	if head.SchemaVersion != SchemaVersion {
		return OutboundIntent{}, fmt.Errorf("contract: unsupported schemaVersion %d", head.SchemaVersion)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	switch head.IntentType {
	case IntentDecisionDelivery:
		var v DecisionDelivery
		if err := dec.Decode(&v); err != nil {
			return OutboundIntent{}, fmt.Errorf("contract: decode DecisionDelivery: %w", err)
		}
		return OutboundIntent{DecisionDelivery: &v}, nil
	case IntentExternalWriteback:
		var v ExternalWriteback
		if err := dec.Decode(&v); err != nil {
			return OutboundIntent{}, fmt.Errorf("contract: decode ExternalWriteback: %w", err)
		}
		if err := v.Validate(); err != nil {
			return OutboundIntent{}, err
		}
		return OutboundIntent{ExternalWriteback: &v}, nil
	}
	return OutboundIntent{}, fmt.Errorf("contract: unknown intentType %q", head.IntentType)
}

// CircuitState is a connection's circuit-breaker state, reported by its worker.
type CircuitState string

const (
	CircuitClosed   CircuitState = "closed"
	CircuitOpen     CircuitState = "open"
	CircuitHalfOpen CircuitState = "half_open"
)

// Valid reports whether s is a known circuit state.
func (s CircuitState) Valid() bool {
	return s == CircuitClosed || s == CircuitOpen || s == CircuitHalfOpen
}

// RateLimitConfig is a connection's outbound token-bucket configuration.
type RateLimitConfig struct {
	RPM   int `json:"rpm"`
	Burst int `json:"burst"`
}

// Valid reports whether both bounds are positive.
func (c RateLimitConfig) Valid() bool { return c.RPM > 0 && c.Burst > 0 }

// CircuitBreakerConfig is a connection's breaker trip and recovery configuration.
type CircuitBreakerConfig struct {
	ConsecutiveFailures int `json:"consecutiveFailures"`
	CooldownSec         int `json:"cooldownSec"`
}

// Valid reports whether both bounds are positive.
func (c CircuitBreakerConfig) Valid() bool { return c.ConsecutiveFailures > 0 && c.CooldownSec > 0 }

// ConnectionHealth is what a connector worker reports about one connection.
type ConnectionHealth struct {
	CircuitState        CircuitState `json:"circuitState"`
	ConsecutiveFailures int          `json:"consecutiveFailures"`
	LastError           string       `json:"lastError,omitempty"`
}

// CapabilityManifest is what a connector declares it can do. Core never
// branches on ConnectorType (opaque); the manifest is checked structurally.
type CapabilityManifest struct {
	SchemaVersion    int               `json:"schemaVersion"`
	ConnectorType    string            `json:"connectorType"`
	Inbound          []string          `json:"inbound"`
	Outbound         []string          `json:"outbound"`
	WritebackActions []WritebackAction `json:"writebackActions"`
}

// Validate checks that every declared member belongs to its closed set.
func (m CapabilityManifest) Validate() error {
	if m.SchemaVersion != SchemaVersion {
		return fmt.Errorf("contract: unsupported schemaVersion %d", m.SchemaVersion)
	}
	if m.ConnectorType == "" {
		return fmt.Errorf("contract: manifest requires connectorType")
	}
	for _, e := range m.Inbound {
		if e != EnvelopeNormalizedSignal && e != EnvelopeDecisionReply && e != EnvelopeHumanChatTurn {
			return fmt.Errorf("contract: manifest inbound %q is not an inbound envelope", e)
		}
	}
	for _, o := range m.Outbound {
		if o != IntentDecisionDelivery && o != IntentExternalWriteback {
			return fmt.Errorf("contract: manifest outbound %q is not an outbound intent", o)
		}
	}
	for _, a := range m.WritebackActions {
		if !a.Valid() {
			return fmt.Errorf("contract: manifest action %q is not in the closed set", a)
		}
	}
	return nil
}
