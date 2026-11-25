package api

import (
	"net/http"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
)

// Limits on a single claim call. A worker that needs more asks again.
const (
	maxClaimLimit = 100
	maxClaimTTL   = time.Hour
)

// ---- Ingress: chat turns -----------------------------------------------------

func (s *Server) handleIngressChatTurn(w http.ResponseWriter, r *http.Request) {
	var turn contract.HumanChatTurn
	if !decodeJSON(w, r, &turn) || !requireBoundConnection(w, r, turn.ConnectionID) {
		return
	}
	res, err := s.engine.IngestChatTurn(r.Context(), turn)
	if err != nil {
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, ingestSignalOutcome(res))
}

// ---- Outbound: the connector worker's door -----------------------------------
//
// Every handler here is connectorOnly (an Operator token is a 403) and checks
// the connectionId it acts on against the credential's binding before Core is
// touched, so a token bound to conn_a can neither claim, report nor read the
// settings of conn_b.

type claimRequest struct {
	ConnectionID string `json:"connectionId"`
	ClaimOwner   string `json:"claimOwner"`
	Limit        int    `json:"limit"`
	ClaimTTLMs   int64  `json:"claimTtlMs"`
}

func (s *Server) handleOutboundClaim(w http.ResponseWriter, r *http.Request) {
	var req claimRequest
	if !decodeJSON(w, r, &req) || !requireBoundConnection(w, r, req.ConnectionID) {
		return
	}
	if req.Limit > maxClaimLimit || req.ClaimTTLMs > maxClaimTTL.Milliseconds() {
		writeError(w, http.StatusBadRequest, "invalid", "claim_out_of_range",
			"limit must be at most 100 and claimTtlMs at most one hour", nil)
		return
	}
	intents, err := s.engine.ClaimOutbound(r.Context(), req.ConnectionID, req.ClaimOwner, req.Limit, time.Duration(req.ClaimTTLMs)*time.Millisecond)
	if err != nil {
		writeCoreError(w, err, nil)
		return
	}
	if intents == nil {
		intents = []contract.OutboundIntent{}
	}
	writeJSON(w, http.StatusOK, intents)
}

type receiptResponse struct {
	Recorded bool `json:"recorded"`
}

func (s *Server) handleOutboundReceipt(w http.ResponseWriter, r *http.Request) {
	var rec contract.DeliveryReceipt
	if !decodeJSON(w, r, &rec) || !requireBoundConnection(w, r, rec.ConnectionID) {
		return
	}
	if err := s.engine.RecordReceipt(r.Context(), rec); err != nil {
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, receiptResponse{Recorded: true})
}

type healthReport struct {
	ConnectionID        string                `json:"connectionId"`
	CircuitState        contract.CircuitState `json:"circuitState"`
	ConsecutiveFailures int                   `json:"consecutiveFailures"`
	LastError           string                `json:"lastError"`
}

type healthAck struct {
	Accepted bool `json:"accepted"`
}

func (s *Server) handleOutboundHealth(w http.ResponseWriter, r *http.Request) {
	var rep healthReport
	if !decodeJSON(w, r, &rep) || !requireBoundConnection(w, r, rep.ConnectionID) {
		return
	}
	err := s.engine.ReportConnectionHealth(r.Context(), rep.ConnectionID, contract.ConnectionHealth{
		CircuitState: rep.CircuitState, ConsecutiveFailures: rep.ConsecutiveFailures, LastError: rep.LastError,
	})
	if err != nil {
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, healthAck{Accepted: true})
}

// connectionConfigResponse is the wire form of core.ConnectionSettings. The
// connector package decodes the same field names into its own type; it cannot
// import this one.
type connectionConfigResponse struct {
	ConnectionID     string                        `json:"connectionId"`
	ConnectorType    string                        `json:"connectorType"`
	ProjectID        string                        `json:"projectId"`
	Enabled          bool                          `json:"enabled"`
	TargetChannelID  string                        `json:"targetChannelId"`
	TargetThreadID   string                        `json:"targetThreadId,omitempty"`
	RateLimit        contract.RateLimitConfig      `json:"rateLimit"`
	CircuitBreaker   contract.CircuitBreakerConfig `json:"circuitBreaker"`
	Health           contract.ConnectionHealth     `json:"health"`
	CircuitChangedAt int64                         `json:"circuitChangedAt"`
}

func (s *Server) handleOutboundConfig(w http.ResponseWriter, r *http.Request) {
	connID := r.PathValue("connectionId")
	if !requireBoundConnection(w, r, connID) {
		return
	}
	c, err := s.engine.ConnectionConfig(r.Context(), connID)
	if err != nil {
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, connectionConfigResponse{
		ConnectionID: c.ConnectionID, ConnectorType: c.ConnectorType, ProjectID: c.ProjectID, Enabled: c.Enabled,
		TargetChannelID: c.TargetChannelID, TargetThreadID: c.TargetThreadID, RateLimit: c.RateLimit,
		CircuitBreaker: c.CircuitBreaker, Health: c.Health, CircuitChangedAt: c.CircuitChangedAt,
	})
}

// ---- Operator: identity unbind -----------------------------------------------

type unbindRequest struct {
	ConnectionID    string `json:"connectionId"`
	ExternalActorID string `json:"externalActorId"`
}

type unbindResponse struct {
	Unbound bool `json:"unbound"`
}

// handleUnbindIdentity is a Loosen: Core authorizes it against the Operator
// principal's grants and kind; the credential only says who is asking.
func (s *Server) handleUnbindIdentity(w http.ResponseWriter, r *http.Request) {
	var req unbindRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.engine.UnbindIdentity(r.Context(), core.Caller{PrincipalID: principalFrom(r.Context())}, req.ConnectionID, req.ExternalActorID); err != nil {
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, unbindResponse{Unbound: true})
}
