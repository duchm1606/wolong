package contract

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ConfigVersion is the Config API wire version.
const ConfigVersion = 1

// ConfigResource is one configurable resource of the Config API
// (GET/PUT /v1/config/{resource}).
type ConfigResource string

const (
	ResourceRouting          ConfigResource = "routing"
	ResourcePolicy           ConfigResource = "policy"
	ResourceConnections      ConfigResource = "connections"
	ResourceIdentityBindings ConfigResource = "identity-bindings"
)

// ConfigResources lists every resource in a stable order.
var ConfigResources = []ConfigResource{ResourceRouting, ResourcePolicy, ResourceConnections, ResourceIdentityBindings}

// DefaultConfigKey is the resource_key of the resources that have exactly one
// document (everything except connections, which is keyed by connectionId).
const DefaultConfigKey = "default"

// Valid reports whether r is a known resource.
func (r ConfigResource) Valid() bool {
	for _, x := range ConfigResources {
		if r == x {
			return true
		}
	}
	return false
}

// Keyed reports whether the resource has one document per key (connections:
// one per connectionId) rather than a single "default" document.
func (r ConfigResource) Keyed() bool { return r == ResourceConnections }

// ConfigDirection classifies a change by authority (CONCEPT.md): a tighten is
// effective immediately; lateral and loosen take effect at the next boundary.
type ConfigDirection string

const (
	DirectionTighten ConfigDirection = "tighten"
	DirectionLateral ConfigDirection = "lateral"
	DirectionLoosen  ConfigDirection = "loosen"
)

// Valid reports whether d is a known direction.
func (d ConfigDirection) Valid() bool {
	return d == DirectionTighten || d == DirectionLateral || d == DirectionLoosen
}

// ApplyStatus is how Core applied an accepted PUT.
type ApplyStatus string

const (
	// ApplyEffective: in force now (a tighten).
	ApplyEffective ApplyStatus = "effective"
	// ApplyNextBoundary: saved and validated; takes effect at the next
	// task/step/session boundary (a lateral or loosen).
	ApplyNextBoundary ApplyStatus = "accepted_next_boundary"
)

// Valid reports whether s is a known apply status.
func (s ApplyStatus) Valid() bool { return s == ApplyEffective || s == ApplyNextBoundary }

// StatusFor is the application status Core gives a change of direction d.
func StatusFor(d ConfigDirection) ApplyStatus {
	if d == DirectionTighten {
		return ApplyEffective
	}
	return ApplyNextBoundary
}

// ConfigPutRequest is the body of PUT /v1/config/{resource}[/{key}].
// ExpectedConfigRev is the configRev the caller last read for this
// (resource, key): 0 for initial creation. A mismatch is 409 Conflict.
// Config is the resource payload (RoutingConfig, PolicyConfig,
// ConnectionConfigPayload or IdentityBindingsConfig); Core decodes it strictly.
type ConfigPutRequest struct {
	ExpectedConfigRev int64           `json:"expectedConfigRev"`
	Config            json.RawMessage `json:"config"`
	// Reason is an optional audit note stored with the revision.
	Reason string `json:"reason,omitempty"`
}

// DecodeConfigPutRequest strictly decodes a PUT body. Unlike a plain Unmarshal
// it refuses a body that omits expectedConfigRev (an omitted field would
// silently read as 0, "initial creation"), a null expectedConfigRev (read as 0
// too), a missing config, and unknown fields.
func DecodeConfigPutRequest(r io.Reader) (ConfigPutRequest, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return ConfigPutRequest{}, err
	}
	var present map[string]json.RawMessage
	if err := json.Unmarshal(raw, &present); err != nil {
		return ConfigPutRequest{}, fmt.Errorf("contract: config request: %w", err)
	}
	rev, ok := present["expectedConfigRev"]
	if !ok {
		return ConfigPutRequest{}, errors.New("contract: config request requires expectedConfigRev (0 for initial creation)")
	}
	if bytes.Equal(bytes.TrimSpace(rev), []byte("null")) {
		// json.Unmarshal reads null into an int64 as 0 ("initial creation"): the
		// same silent default an omitted field would give.
		return ConfigPutRequest{}, errors.New("contract: expectedConfigRev must be a number, not null (0 for initial creation)")
	}
	var req ConfigPutRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return ConfigPutRequest{}, fmt.Errorf("contract: config request: %w", err)
	}
	if req.ExpectedConfigRev < 0 {
		return ConfigPutRequest{}, errors.New("contract: expectedConfigRev must not be negative")
	}
	if len(bytes.TrimSpace(req.Config)) == 0 || bytes.Equal(bytes.TrimSpace(req.Config), []byte("null")) {
		return ConfigPutRequest{}, errors.New("contract: config request requires config")
	}
	return req, nil
}

// ConfigPutResponse is the answer to an accepted PUT. Status is explicit: a
// portal shows "Effective (rev N)" or "Queued for next boundary (rev N)"
// strictly from it.
type ConfigPutResponse struct {
	Version     int             `json:"version"`
	Resource    ConfigResource  `json:"resource"`
	ResourceKey string          `json:"resourceKey"`
	ConfigRev   int64           `json:"configRev"`
	Direction   ConfigDirection `json:"direction"`
	Status      ApplyStatus     `json:"status"`
}

// PendingConfigChange is an accepted change waiting for the next boundary.
type PendingConfigChange struct {
	ConfigRev  int64           `json:"configRev"`
	Direction  ConfigDirection `json:"direction"`
	Config     json.RawMessage `json:"config"`
	ProposedBy string          `json:"proposedBy"`
	ProposedAt int64           `json:"proposedAt"`
}

// ConfigGetResponse is the answer to GET /v1/config/{resource}[/{key}].
// ConfigRev is the latest accepted revision for the key (what a PUT must
// echo as expectedConfigRev); it equals EffectiveRev unless Pending holds
// later revisions. A key that was never written reads as configRev 0 with a
// null Effective.
type ConfigGetResponse struct {
	Version      int                   `json:"version"`
	Resource     ConfigResource        `json:"resource"`
	ResourceKey  string                `json:"resourceKey"`
	ConfigRev    int64                 `json:"configRev"`
	EffectiveRev int64                 `json:"effectiveRev"`
	Effective    json.RawMessage       `json:"effective"`
	Pending      []PendingConfigChange `json:"pending"`
}

// ---- resource payloads ----------------------------------------------------

// SeatRoute routes one role to a harness driver, model and thinking level.
type SeatRoute struct {
	Role     string `json:"role"`
	DriverID string `json:"driverId"`
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
}

// RoutingConfig is the seat routing table (role <-> harness/model/thinking).
type RoutingConfig struct {
	Routes []SeatRoute `json:"routes"`
}

// Validate checks shape: every route names a role and a driver, roles are unique.
func (c RoutingConfig) Validate() error {
	seen := map[string]bool{}
	for i, r := range c.Routes {
		if r.Role == "" || r.DriverID == "" {
			return fmt.Errorf("routing: routes[%d] needs role and driverId", i)
		}
		if seen[r.Role] {
			return fmt.Errorf("routing: duplicate route for role %q", r.Role)
		}
		seen[r.Role] = true
	}
	return nil
}

// HostQuota caps the concurrent seats of one host.
type HostQuota struct {
	HostID string `json:"hostId"`
	Limit  int    `json:"limit"`
}

// BlastRadiusRule sets an evidence floor for work whose measurable blast
// radius matches: a path glob, a marker, or a file-count threshold.
type BlastRadiusRule struct {
	RuleID        string   `json:"ruleId"`
	PathGlobs     []string `json:"pathGlobs,omitempty"`
	Markers       []string `json:"markers,omitempty"`
	MinFiles      int      `json:"minFiles,omitempty"`
	EvidenceFloor string   `json:"evidenceFloor"`
}

// StartPolicyRule says which kinds of signal may start work on their own in one
// project (and, optionally, one connection of it) without waiting for a human's
// start-gate ruling. It only ever WIDENS what starts by itself: a signal no rule
// covers still goes to the start gate, exactly as before.
//
// A signal is trusted to autostart only when it is VERIFIED (its origin was
// authenticated by the connector that carried it). RequireVerified is therefore
// a pointer so that "not said" is distinguishable from "false": nil means true,
// and a rule can drop the requirement only by saying false in so many words
// (fail-closed).
type StartPolicyRule struct {
	// ProjectID is the project the rule is for. Required.
	ProjectID string `json:"projectId"`
	// ConnectionID narrows the rule to one connection of the project; empty
	// covers every connection of it.
	ConnectionID string `json:"connectionId,omitempty"`
	// AutostartKinds are the signal kinds that may start a task. At least one.
	AutostartKinds []SignalKind `json:"autostartKinds"`
	// RequireVerified: only a signal whose origin was verified may autostart.
	// nil means true.
	RequireVerified *bool `json:"requireVerified,omitempty"`
}

// VerifiedRequired is RequireVerified with its fail-closed default applied.
func (r StartPolicyRule) VerifiedRequired() bool {
	return r.RequireVerified == nil || *r.RequireVerified
}

// Covers reports whether the rule lets a signal of kind autostart in project
// and connection (verification is checked by the caller against
// VerifiedRequired).
func (r StartPolicyRule) Covers(projectID, connectionID string, kind SignalKind) bool {
	if r.ProjectID != projectID || r.ConnectionID != "" && r.ConnectionID != connectionID {
		return false
	}
	for _, k := range r.AutostartKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// PolicyConfig is the project-independent policy: host quotas, blast-radius
// rules and the start policies that let some signals start work unattended.
type PolicyConfig struct {
	HostQuotas       []HostQuota       `json:"hostQuotas"`
	BlastRadiusRules []BlastRadiusRule `json:"blastRadiusRules"`
	StartPolicies    []StartPolicyRule `json:"startPolicies,omitempty"`
}

// Validate checks shape: non-negative quotas on distinct hosts; every rule has a
// unique id, an evidence floor, and at least one matcher.
func (c PolicyConfig) Validate() error {
	hosts := map[string]bool{}
	for i, q := range c.HostQuotas {
		if q.HostID == "" || q.Limit < 0 {
			return fmt.Errorf("policy: hostQuotas[%d] needs hostId and a non-negative limit", i)
		}
		if hosts[q.HostID] {
			return fmt.Errorf("policy: duplicate quota for host %q", q.HostID)
		}
		hosts[q.HostID] = true
	}
	rules := map[string]bool{}
	for i, r := range c.BlastRadiusRules {
		if r.RuleID == "" || strings.TrimSpace(r.EvidenceFloor) == "" {
			return fmt.Errorf("policy: blastRadiusRules[%d] needs ruleId and evidenceFloor", i)
		}
		if len(r.PathGlobs) == 0 && len(r.Markers) == 0 && r.MinFiles <= 0 {
			return fmt.Errorf("policy: blastRadiusRules[%d] (%s) has no matcher (pathGlobs, markers or minFiles)", i, r.RuleID)
		}
		if r.MinFiles < 0 {
			return fmt.Errorf("policy: blastRadiusRules[%d] (%s) minFiles must not be negative", i, r.RuleID)
		}
		if rules[r.RuleID] {
			return fmt.Errorf("policy: duplicate blast-radius rule %q", r.RuleID)
		}
		rules[r.RuleID] = true
	}
	scopes := map[[2]string]bool{}
	for i, r := range c.StartPolicies {
		if strings.TrimSpace(r.ProjectID) == "" {
			return fmt.Errorf("policy: startPolicies[%d] needs a projectId", i)
		}
		if len(r.AutostartKinds) == 0 {
			return fmt.Errorf("policy: startPolicies[%d] (%s) needs at least one autostartKinds entry", i, r.ProjectID)
		}
		kinds := map[SignalKind]bool{}
		for _, k := range r.AutostartKinds {
			if !k.Valid() {
				return fmt.Errorf("policy: startPolicies[%d] (%s) has unknown signal kind %q", i, r.ProjectID, k)
			}
			if kinds[k] {
				return fmt.Errorf("policy: startPolicies[%d] (%s) lists signal kind %q twice", i, r.ProjectID, k)
			}
			kinds[k] = true
		}
		// Two rules for one scope would leave which of them applies to chance.
		scope := [2]string{r.ProjectID, r.ConnectionID}
		if scopes[scope] {
			return fmt.Errorf("policy: startPolicies[%d] repeats the scope project %q connection %q", i, r.ProjectID, r.ConnectionID)
		}
		scopes[scope] = true
	}
	return nil
}

// ConnectionConfigPayload is the mutable settings of one connection (resource
// key = connectionId). connectorType, externalTenantId and projectId are
// immutable for a connectionId and are deliberately not part of it.
type ConnectionConfigPayload struct {
	Enabled                bool                 `json:"enabled"`
	TargetChannelID        string               `json:"targetChannelId"`
	TargetThreadID         string               `json:"targetThreadId"`
	PrimaryDecisionChannel bool                 `json:"primaryDecisionChannel"`
	MirrorDecisionStatus   bool                 `json:"mirrorDecisionStatus"`
	RateLimit              RateLimitConfig      `json:"rateLimit"`
	CircuitBreaker         CircuitBreakerConfig `json:"circuitBreaker"`
}

// Validate checks the rate limit and breaker bounds.
func (c ConnectionConfigPayload) Validate() error {
	if !c.RateLimit.Valid() {
		return errors.New("connections: rateLimit rpm and burst must be positive")
	}
	if !c.CircuitBreaker.Valid() {
		return errors.New("connections: circuitBreaker consecutiveFailures and cooldownSec must be positive")
	}
	return nil
}

// IdentityBinding links an external actor to a Wolong principal.
type IdentityBinding struct {
	ConnectorType    string `json:"connectorType"`
	ExternalTenantID string `json:"externalTenantId"`
	ExternalActorID  string `json:"externalActorId"`
	PrincipalID      string `json:"principalId"`
}

// IdentityBindingsConfig is the full set of identity bindings.
type IdentityBindingsConfig struct {
	Bindings []IdentityBinding `json:"bindings"`
}

// Validate checks shape: complete, and one binding per external actor.
func (c IdentityBindingsConfig) Validate() error {
	seen := map[[3]string]bool{}
	for i, b := range c.Bindings {
		if b.ConnectorType == "" || b.ExternalTenantID == "" || b.ExternalActorID == "" || b.PrincipalID == "" {
			return fmt.Errorf("identity-bindings: bindings[%d] needs connectorType, externalTenantId, externalActorId and principalId", i)
		}
		k := [3]string{b.ConnectorType, b.ExternalTenantID, b.ExternalActorID}
		if seen[k] {
			return fmt.Errorf("identity-bindings: external actor %s/%s/%s is bound twice", k[0], k[1], k[2])
		}
		seen[k] = true
	}
	return nil
}

// ValidateConfigPayload strictly decodes raw as the payload of resource
// (unknown fields are refused) and validates its shape. It returns the decoded
// value (RoutingConfig, PolicyConfig, ConnectionConfigPayload or
// IdentityBindingsConfig). It checks shape only: authority, direction and
// cross-references are Core's.
func ValidateConfigPayload(resource ConfigResource, raw json.RawMessage) (any, error) {
	decode := func(dst any) error {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(dst); err != nil {
			return fmt.Errorf("%s: %w", resource, err)
		}
		if dec.More() {
			return fmt.Errorf("%s: trailing data after config", resource)
		}
		return nil
	}
	switch resource {
	case ResourceRouting:
		var c RoutingConfig
		if err := decode(&c); err != nil {
			return nil, err
		}
		return c, c.Validate()
	case ResourcePolicy:
		var c PolicyConfig
		if err := decode(&c); err != nil {
			return nil, err
		}
		return c, c.Validate()
	case ResourceConnections:
		var c ConnectionConfigPayload
		if err := decode(&c); err != nil {
			return nil, err
		}
		return c, c.Validate()
	case ResourceIdentityBindings:
		var c IdentityBindingsConfig
		if err := decode(&c); err != nil {
			return nil, err
		}
		return c, c.Validate()
	}
	return nil, fmt.Errorf("contract: unknown config resource %q", resource)
}
