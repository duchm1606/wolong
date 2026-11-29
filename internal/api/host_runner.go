package api

import (
	"net/http"
	"strconv"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/harness"
)

// ---- Host runner surface: /v1/hosts/{hostId}/... -----------------------------
//
// A remote runner drives Core entirely through these routes. Every one is
// hostOnly (an Operator or connector credential is a 403 wrong_credential_type)
// and checks the hostId in the path against the credential's binding before
// Core is touched (a token bound to host_a is a 403 host_not_bound on host_b's
// path), and the hostId Core acts for is always that bound path value, never a
// field of a body. Core then fences each call on what that host owns or runs:
// the task's home host and exact lease epoch for lease-holder writes, the held
// slot for seat writes. Request and response bodies are the contract types; a
// failure is the {error:{kind,code,message}} envelope of every other route.

// bindHost is the first line of every host handler: it rejects a path hostId
// the credential is not bound to and returns the bound hostId.
func bindHost(w http.ResponseWriter, r *http.Request) (string, bool) {
	hostID := r.PathValue("hostId")
	return hostID, requireBoundHost(w, r, hostID)
}

// hostCall runs one host POST: bind, decode the body into Req, call Core with
// the bound hostId, and write the result as JSON.
func hostCall[Req any, Resp any](s *Server, call func(r *http.Request, hostID string, req Req) (Resp, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hostID, ok := bindHost(w, r)
		if !ok {
			return
		}
		var req Req
		if !decodeJSON(w, r, &req) {
			return
		}
		resp, err := call(r, hostID, req)
		if err != nil {
			writeCoreError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

// hostRead runs one host GET: bind, call Core with the bound hostId, write the result.
func hostRead[Resp any](s *Server, call func(r *http.Request, hostID string) (Resp, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hostID, ok := bindHost(w, r)
		if !ok {
			return
		}
		resp, err := call(r, hostID)
		if err != nil {
			writeCoreError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

func (s *Server) registerHostRoutes(mux *http.ServeMux) {
	h := s.hostOnly
	mux.HandleFunc("GET /v1/hosts/{hostId}/runnable", h(hostRead(s, func(r *http.Request, host string) (contract.RunnableTasksResponse, error) {
		tasks, err := s.engine.ListRunnableTasks(r.Context(), host)
		return contract.RunnableTasksResponse{Tasks: tasks}, err
	})))
	mux.HandleFunc("GET /v1/hosts/{hostId}/seats", h(hostRead(s, func(r *http.Request, host string) (contract.PlacedSeatsResponse, error) {
		seats, err := s.engine.ListPlacedSeats(r.Context(), host)
		return contract.PlacedSeatsResponse{Seats: seats}, err
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/seats/dispatch", h(hostCall(s, func(r *http.Request, host string, req contract.SeatDispatchRequest) (contract.SeatSlot, error) {
		return s.engine.DispatchReadOnlySeatFrom(r.Context(), host, req)
	})))
	// The two release routes take no body: what is released is named by the path
	// and the bound host.
	mux.HandleFunc("POST /v1/hosts/{hostId}/seats/release-read-only", h(hostRead(s, func(r *http.Request, host string) (contract.ReleaseSeatsResponse, error) {
		n, err := s.engine.ReleaseHostReadOnlySlots(r.Context(), host)
		return contract.ReleaseSeatsResponse{Released: n}, err
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/seats/{slotId}/release", h(hostRead(s, func(r *http.Request, host string) (contract.AckResponse, error) {
		err := s.engine.ReleaseHostSeat(r.Context(), host, r.PathValue("slotId"))
		return contract.AckResponse{Recorded: err == nil}, err
	})))
	// The home host of a task frees one of its seats by name when it no longer knows the slot id.
	mux.HandleFunc("POST /v1/hosts/{hostId}/tasks/{taskId}/seats/{seatId}/release", h(hostRead(s, func(r *http.Request, host string) (contract.AckResponse, error) {
		err := s.engine.ReleaseHostTaskSeat(r.Context(), host, r.PathValue("taskId"), r.PathValue("seatId"))
		return contract.AckResponse{Recorded: err == nil}, err
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/seats/admit", h(hostCall(s, func(r *http.Request, host string, req contract.SeatAdmitRequest) (contract.SeatAdmitResponse, error) {
		err := s.engine.AdmitHostSeat(r.Context(), host, req.TaskID, req.DriverID, harness.Authority{
			ReadOnly: req.Authority.ReadOnly, WriteScope: req.Authority.WriteScope, ToolAllowlist: req.Authority.ToolAllowlist})
		return contract.SeatAdmitResponse{Admitted: err == nil}, err
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/lead/acquire", h(hostCall(s, func(r *http.Request, host string, req contract.LeadAcquireRequest) (contract.AckResponse, error) {
		err := s.engine.AcquireLeadSlot(r.Context(), host, req.LeaseEpoch, req.TaskID)
		return contract.AckResponse{Recorded: err == nil}, err
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/activity", h(hostCall(s, func(r *http.Request, host string, req contract.SeatActivityRequest) (contract.AckResponse, error) {
		err := s.engine.RecordHostSeatActivity(r.Context(), host, req.TaskID, req.SeatID, req.Kind, req.Summary)
		return contract.AckResponse{Recorded: err == nil}, err
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/facts", h(hostCall(s, func(r *http.Request, host string, req contract.CompletionFactsRequest) (contract.BlastRadiusEvaluation, error) {
		return s.engine.RecordCompletionFacts(r.Context(), host, req.LeaseEpoch, req.TaskID, req.Facts)
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/failures", h(hostCall(s, func(r *http.Request, host string, req contract.CycleFailureRequest) (contract.CycleFailureResponse, error) {
		esc, id, err := s.engine.RecordCycleFailure(r.Context(), host, req.LeaseEpoch, req.TaskID, req.Phase, req.FamilyKey, req.Summary)
		return contract.CycleFailureResponse{Escalated: esc, DecisionID: id}, err
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/escalations", h(hostCall(s, func(r *http.Request, host string, req contract.EscalationRequest) (contract.EscalationResponse, error) {
		id, err := s.engine.EscalateExhaustedRetries(r.Context(), host, req.LeaseEpoch, req.TaskID, req.Attempts, req.Summary)
		return contract.EscalationResponse{DecisionID: id}, err
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/complete", h(hostCall(s, func(r *http.Request, host string, req contract.CompleteTaskRequest) (contract.AckResponse, error) {
		err := s.engine.CompleteTaskWithDelivery(r.Context(), host, req.LeaseEpoch, req.TaskID, req.Delivery)
		return contract.AckResponse{Recorded: err == nil}, err
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/blocked", h(hostCall(s, func(r *http.Request, host string, req contract.EscalateBlockedRequest) (contract.EscalateBlockedResponse, error) {
		id, err := s.engine.EscalateBlocked(r.Context(), host, req)
		return contract.EscalateBlockedResponse{DecisionID: id}, err
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/usage", h(hostCall(s, func(r *http.Request, host string, req contract.RecordSeatUsageRequest) (contract.RecordSeatUsageResponse, error) {
		return s.engine.RecordSeatUsage(r.Context(), host, req)
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/reviews", h(hostCall(s, func(r *http.Request, host string, req contract.ReviewVerdictRequest) (contract.AckResponse, error) {
		err := s.engine.RecordHostReviewVerdict(r.Context(), host, req)
		return contract.AckResponse{Recorded: err == nil}, err
	})))
	mux.HandleFunc("GET /v1/hosts/{hostId}/tasks/{taskId}/reviews", h(hostRead(s, func(r *http.Request, host string) (contract.ReviewVerdictsResponse, error) {
		epoch, err := strconv.Atoi(r.URL.Query().Get("epoch"))
		if err != nil {
			return contract.ReviewVerdictsResponse{}, &core.Error{Kind: core.KindInvalid, Code: "bad_epoch", Message: "query parameter epoch must be an integer lease epoch"}
		}
		reviews, err := s.engine.ListReviewVerdicts(r.Context(), host, r.PathValue("taskId"), epoch, r.URL.Query().Get("commit"))
		return contract.ReviewVerdictsResponse{Reviews: reviews}, err
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/assumptions", h(hostCall(s, func(r *http.Request, host string, req contract.AssumptionInput) (contract.Assumption, error) {
		return s.engine.RecordAssumption(r.Context(), host, req)
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/decisions", h(hostCall(s, func(r *http.Request, host string, req contract.HostDecisionInput) (contract.HostDecisionResponse, error) {
		ref, err := s.engine.OpenHostDecision(r.Context(), host, req)
		return contract.HostDecisionResponse{DecisionID: ref.DecisionID, Revision: ref.Revision, Status: ref.Status}, err
	})))
	mux.HandleFunc("POST /v1/hosts/{hostId}/decisions/batch", h(hostCall(s, func(r *http.Request, host string, req contract.HostDecisionBatch) (contract.HostDecisionBatchResponse, error) {
		return s.engine.OpenHostDecisions(r.Context(), host, req)
	})))
	mux.HandleFunc("GET /v1/hosts/{hostId}/routing", h(hostRead(s, func(r *http.Request, _ string) (contract.RoutingConfig, error) {
		return s.engine.EffectiveRouting(r.Context())
	})))
	mux.HandleFunc("GET /v1/hosts/{hostId}/policy", h(hostRead(s, func(r *http.Request, _ string) (contract.PolicyConfig, error) {
		return s.engine.EffectivePolicy(r.Context())
	})))
}

// ---- Operator: register a remote host -----------------------------------------

// handleRegisterHost is POST /v1/hosts. Operator-only: a host credential (which
// speaks for hosts that already exist) can neither register itself nor set its
// own quota. Core loads the principal's kind from the ledger and refuses a
// service principal (human_principal_required), an audited denial.
func (s *Server) handleRegisterHost(w http.ResponseWriter, r *http.Request) {
	var req contract.RegisterHostRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.engine.RegisterRemoteHost(r.Context(), core.Caller{PrincipalID: principalFrom(r.Context())}, req); err != nil {
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, contract.RegisterHostResponse{HostID: req.HostID, Status: contract.HostPartitioned, QuotaLimit: req.QuotaLimit, OpenTasksLimit: req.OpenTasksLimit})
}
