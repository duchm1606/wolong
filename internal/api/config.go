package api

import (
	"net/http"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
)

// ---- Operator: Config API ----------------------------------------------------
//
// Every route here is operatorOnly (Bearer header only). The credential only
// says who is asking: Core loads the principal's kind and grants from the
// ledger, classifies the change's direction itself and decides the authority it
// needs. A client cannot state a direction.

// maxConfigBody bounds a PUT body.
const maxConfigBody = 1 << 20

// configListResponse is the answer to GET /v1/config/connections: one
// ConfigGetResponse per connection the caller may see, ordered by connectionId.
type configListResponse struct {
	Version     int                          `json:"version"`
	Resource    contract.ConfigResource      `json:"resource"`
	Connections []contract.ConfigGetResponse `json:"connections"`
}

func (s *Server) handleConfigGet(w http.ResponseWriter, r *http.Request) {
	res := contract.ConfigResource(r.PathValue("resource"))
	if !res.Valid() {
		writeError(w, http.StatusNotFound, "not_found", "unknown_config_resource", "unknown config resource", nil)
		return
	}
	caller := core.Caller{PrincipalID: principalFrom(r.Context())}
	if res.Keyed() {
		list, err := s.engine.ListConnectionConfigs(r.Context(), caller)
		if err != nil {
			writeCoreError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, configListResponse{Version: contract.ConfigVersion, Resource: res, Connections: list})
		return
	}
	s.writeConfigDoc(w, r, caller, res, "")
}

func (s *Server) handleConfigGetConnection(w http.ResponseWriter, r *http.Request) {
	s.writeConfigDoc(w, r, core.Caller{PrincipalID: principalFrom(r.Context())}, contract.ResourceConnections, r.PathValue("connectionId"))
}

func (s *Server) writeConfigDoc(w http.ResponseWriter, r *http.Request, caller core.Caller, res contract.ConfigResource, key string) {
	doc, err := s.engine.GetConfig(r.Context(), caller, res, key)
	if err != nil {
		writeCoreError(w, err, nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, doc)
}

func (s *Server) handleConfigPut(w http.ResponseWriter, r *http.Request) {
	res := contract.ConfigResource(r.PathValue("resource"))
	if !res.Valid() {
		writeError(w, http.StatusNotFound, "not_found", "unknown_config_resource", "unknown config resource", nil)
		return
	}
	if res.Keyed() {
		writeError(w, http.StatusBadRequest, "invalid", "missing_config_key", "connections are configured per connection: PUT /v1/config/connections/{connectionId}", nil)
		return
	}
	s.putConfig(w, r, res, "")
}

func (s *Server) handleConfigPutConnection(w http.ResponseWriter, r *http.Request) {
	s.putConfig(w, r, contract.ResourceConnections, r.PathValue("connectionId"))
}

// putConfig decodes and shape-validates the body (400, nothing mutated) before
// Core sees it; Core validates again and owns concurrency, direction and authority.
func (s *Server) putConfig(w http.ResponseWriter, r *http.Request, res contract.ConfigResource, key string) {
	req, err := contract.DecodeConfigPutRequest(http.MaxBytesReader(w, r.Body, maxConfigBody))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "invalid_config_request", err.Error(), nil)
		return
	}
	if _, err := contract.ValidateConfigPayload(res, req.Config); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "invalid_config", err.Error(), nil)
		return
	}
	out, err := s.engine.PutConfig(r.Context(), core.Caller{PrincipalID: principalFrom(r.Context())}, core.ConfigPut{
		Resource: res, Key: key, ExpectedRev: req.ExpectedConfigRev, Config: req.Config, Reason: req.Reason,
	})
	if err != nil {
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
