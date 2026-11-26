package api

import (
	"net/http"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
)

// ---- Operator: task and host commands ----------------------------------------
//
// Both routes are operatorOnly (connector and host tokens are a 403). The
// credential only says who is asking: Core loads the principal's kind from the
// ledger and refuses a service principal with human_principal_required, an
// audited denial, whatever grants it holds.

type taskCommandRequest struct {
	Command contract.TaskCommand `json:"command"`
}

// taskCommandResponse is the wire form of core.TaskCommandResult. StopState is
// the ledger's stop state verbatim (stop_requested, host_confirmed_stopped,
// lease_revoked_unconfirmed) or null; no value is ever "killed".
type taskCommandResponse struct {
	TaskID        string              `json:"taskId"`
	Command       string              `json:"command"`
	Status        string              `json:"status"`
	LifecycleTier string              `json:"lifecycleTier"`
	StopState     *contract.StopState `json:"stopState"`
	LeaseEpoch    int                 `json:"leaseEpoch"`
	HomeHostID    string              `json:"homeHostId,omitempty"`
}

func (s *Server) handleTaskCommand(w http.ResponseWriter, r *http.Request) {
	var req taskCommandRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	res, err := s.engine.TaskCommand(r.Context(), core.Caller{PrincipalID: principalFrom(r.Context())}, r.PathValue("taskId"), req.Command)
	if err != nil {
		writeCoreError(w, err, nil)
		return
	}
	out := taskCommandResponse{TaskID: res.TaskID, Command: string(req.Command), Status: res.Status, LifecycleTier: res.LifecycleTier, LeaseEpoch: res.LeaseEpoch, HomeHostID: res.HomeHostID}
	if res.StopState != "" {
		out.StopState = &res.StopState
	}
	writeJSON(w, http.StatusOK, out)
}

type hostCommandRequest struct {
	Command contract.HostCommand `json:"command"`
	Reason  string               `json:"reason"`
}

type hostCommandResponse struct {
	HostID  string `json:"hostId"`
	Command string `json:"command"`
	Applied bool   `json:"applied"`
}

func (s *Server) handleHostCommand(w http.ResponseWriter, r *http.Request) {
	var req hostCommandRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	hostID := r.PathValue("hostId")
	if err := s.engine.HostCommand(r.Context(), core.Caller{PrincipalID: principalFrom(r.Context())}, hostID, req.Command, req.Reason); err != nil {
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, hostCommandResponse{HostID: hostID, Command: string(req.Command), Applied: true})
}

// ---- Host: heartbeat, stop confirmation, checkpoint --------------------------
//
// Every handler here is hostOnly and checks the hostId in the path against the
// credential's binding before Core is touched, so a token bound to host_a can
// neither heartbeat for, confirm a stop on behalf of, nor checkpoint for host_b.
// Core then fences on the task's home host and exact lease epoch.

func (s *Server) handleHostHeartbeat(w http.ResponseWriter, r *http.Request) {
	hostID := r.PathValue("hostId")
	if !requireBoundHost(w, r, hostID) {
		return
	}
	var hb contract.HostHeartbeat
	if !decodeJSON(w, r, &hb) {
		return
	}
	ack, err := s.engine.HostHeartbeat(r.Context(), hostID, hb)
	if err != nil {
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, ack)
}

type stopConfirmationResponse struct {
	Recorded bool   `json:"recorded"`
	TaskID   string `json:"taskId"`
	// StopState is host_confirmed_stopped: the one state that is a statement
	// about the remote process, made by the host that owned the lease.
	StopState contract.StopState `json:"stopState"`
}

func (s *Server) handleHostStopConfirmation(w http.ResponseWriter, r *http.Request) {
	hostID := r.PathValue("hostId")
	if !requireBoundHost(w, r, hostID) {
		return
	}
	var sc contract.StopConfirmation
	if !decodeJSON(w, r, &sc) {
		return
	}
	if err := s.engine.ConfirmHostStopped(r.Context(), hostID, sc); err != nil {
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, stopConfirmationResponse{Recorded: true, TaskID: sc.TaskID, StopState: contract.StopHostConfirmed})
}

type checkpointResponse struct {
	CheckpointID string `json:"checkpointId"`
}

func (s *Server) handleHostCheckpoint(w http.ResponseWriter, r *http.Request) {
	hostID := r.PathValue("hostId")
	if !requireBoundHost(w, r, hostID) {
		return
	}
	var rep contract.CheckpointReport
	if !decodeJSON(w, r, &rep) {
		return
	}
	id, err := s.engine.ReportCheckpoint(r.Context(), hostID, rep)
	if err != nil {
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, checkpointResponse{CheckpointID: id})
}
