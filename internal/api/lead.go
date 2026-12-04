package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
)

// ---- Lead surface: /v1/lead/... ------------------------------------------------
//
// The four tools of a squad's Lead (dispatch_peer, resume_peer, run_verify,
// list_squad). The credential is a Lead capability: a revocable bearer token
// bound to one turn of one Lead seat of one task at one lease epoch. leadOnly
// admits ONLY such a token; an Operator, connector or host credential is a 403
// here, and a Lead token is not honored on any other surface (it is no host,
// connector or Operator token, so every other route answers 401).
//
// The middleware does not validate the capability. It only extracts the token
// and hands it to Core, which validates it inside the mutation's own transaction
// together with the turn's live state and the task's lease fence, and derives
// the task, host, epoch, Lead seat and turn from the capability row alone. No
// request body names any of them (an unknown JSON field is a 400), so a Lead
// cannot act on another task, host or turn by saying so.

type leadTokenContextKey struct{}

func leadTokenFrom(ctx context.Context) string {
	v, _ := ctx.Value(leadTokenContextKey{}).(string)
	return v
}

// leadOnly admits Lead capability bearers. A token that belongs to another
// credential class is valid but not for this surface.
func (s *Server) leadOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(w, r)
		if !ok {
			return
		}
		if have := s.otherClass(token, "lead"); have != "" {
			wrongCredential(w, have, "Lead")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), leadTokenContextKey{}, token)))
	}
}

// writeLeadError answers a failed Lead call. An unknown or malformed capability
// is a 401 like any other invalid bearer token; every other refusal is the usual
// error envelope.
func writeLeadError(w http.ResponseWriter, err error) {
	var ce *core.Error
	if errors.As(err, &ce) && ce.Code == contract.CodeInvalidCapability {
		invalidToken(w)
		return
	}
	writeCoreError(w, err, nil)
}

// leadCall runs one Lead POST: decode the tool's body, call Core with the token.
func leadCall[Req any, Resp any](call func(r *http.Request, token string, req Req) (Resp, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req Req
		if !decodeJSON(w, r, &req) {
			return
		}
		resp, err := call(r, leadTokenFrom(r.Context()), req)
		if err != nil {
			writeLeadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

func (s *Server) registerLeadRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/lead/dispatch-peer", s.leadOnly(leadCall(func(r *http.Request, token string, req contract.DispatchPeerRequest) (contract.DispatchPeerResponse, error) {
		return s.engine.LeadDispatchPeer(r.Context(), token, req)
	})))
	mux.HandleFunc("POST /v1/lead/resume-peer", s.leadOnly(leadCall(func(r *http.Request, token string, req contract.ResumePeerRequest) (contract.ResumePeerResponse, error) {
		return s.engine.LeadResumePeer(r.Context(), token, req)
	})))
	mux.HandleFunc("POST /v1/lead/run-verify", s.leadOnly(leadCall(func(r *http.Request, token string, req contract.RunVerifyRequest) (contract.RunVerifyResponse, error) {
		return s.engine.LeadRunVerify(r.Context(), token, req)
	})))
	mux.HandleFunc("GET /v1/lead/squad", s.leadOnly(func(w http.ResponseWriter, r *http.Request) {
		resp, err := s.engine.LeadListSquad(r.Context(), leadTokenFrom(r.Context()))
		if err != nil {
			writeLeadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	}))
}

// ---- Host runner surface for the squad: /v1/hosts/{hostId}/slp/... ---------------

func (s *Server) registerSquadHostRoutes(mux *http.ServeMux) {
	h := s.hostOnly
	mux.HandleFunc("POST /v1/hosts/{hostId}/slp/turns/claim", h(hostRead(s, func(r *http.Request, host string) (contract.ClaimTurnResponse, error) {
		t, err := s.engine.ClaimHostTurn(r.Context(), host)
		return contract.ClaimTurnResponse{Turn: t}, err
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/slp/turns/{turnId}/complete", h(hostCall(s, func(r *http.Request, host string, req contract.CompleteTurnRequest) (contract.TurnAck, error) {
		return s.engine.CompleteHostTurn(r.Context(), host, r.PathValue("turnId"), req)
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/slp/turns/{turnId}/fail", h(hostCall(s, func(r *http.Request, host string, req contract.FailTurnRequest) (contract.TurnAck, error) {
		return s.engine.FailHostTurn(r.Context(), host, r.PathValue("turnId"), req)
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/slp/verify/claim", h(hostRead(s, func(r *http.Request, host string) (contract.ClaimVerifyResponse, error) {
		op, err := s.engine.ClaimHostVerify(r.Context(), host)
		return contract.ClaimVerifyResponse{Request: op}, err
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/slp/verify/{requestId}/result", h(hostCall(s, func(r *http.Request, host string, req contract.VerifyResultRequest) (contract.VerifyResultResponse, error) {
		return s.engine.RecordHostVerifyResult(r.Context(), host, r.PathValue("requestId"), req)
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/slp/delivery/begin", h(hostCall(s, func(r *http.Request, host string, req contract.BeginDeliveryRequest) (contract.BeginDeliveryResponse, error) {
		return s.engine.BeginHostDelivery(r.Context(), host, req)
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/slp/delivery/abort", h(hostCall(s, func(r *http.Request, host string, req contract.AbortDeliveryRequest) (contract.AckResponse, error) {
		err := s.engine.AbortHostDelivery(r.Context(), host, req)
		return contract.AckResponse{Recorded: err == nil}, err
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/slp/reconcile", h(hostRead(s, func(r *http.Request, host string) (contract.ReconcileTurnsResponse, error) {
		return s.engine.ReconcileHostTurns(r.Context(), host)
	})))
}
