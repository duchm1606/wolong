// Package api exposes Wolong's local HTTP Operator API and isolated connector
// ingress API. Authentication maps bearer tokens to ledger principals; the
// principal kind is always loaded by Core from the ledger, never trusted from
// a client.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/store"
	"github.com/duchoang/wolong/internal/view"
)

// Config wires the API to the frozen Stage 1 seams.
type Config struct {
	Store     *store.Store
	Engine    *core.Engine
	Harnesses *harness.Registry
	// Tokens maps a bearer token to the principalId it authenticates. Tokens
	// are local deployment credentials and are never accepted as evidence of
	// principal kind.
	Tokens map[string]string
	// Now is the clock used for health and view generation; defaults to time.Now.
	Now func() time.Time
}

// Server is the HTTP API handler.
type Server struct {
	st        *store.Store
	engine    *core.Engine
	harnesses *harness.Registry
	tokens    map[string]string
	now       func() time.Time
	started   time.Time
	mux       *http.ServeMux
}

// NewServer builds the API surface.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Store == nil {
		return nil, errors.New("api: Store is required")
	}
	if cfg.Engine == nil {
		return nil, errors.New("api: Engine is required")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	tokens := make(map[string]string, len(cfg.Tokens))
	for token, principal := range cfg.Tokens {
		if token != "" && principal != "" {
			tokens[token] = principal
		}
	}
	s := &Server{st: cfg.Store, engine: cfg.Engine, harnesses: cfg.Harnesses, tokens: tokens, now: now, started: now()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", s.handleHealth)
	mux.HandleFunc("GET /v1/view", s.authenticated(s.handleView))
	mux.HandleFunc("POST /v1/decisions/{decisionId}/resolve", s.authenticated(s.handleResolve))
	mux.HandleFunc("POST /v1/decisions/{decisionId}/amend", s.authenticated(s.handleAmend))
	mux.HandleFunc("POST /v1/ingress/signals", s.authenticated(s.handleIngressSignal))
	mux.HandleFunc("POST /v1/ingress/decision-replies", s.authenticated(s.handleIngressDecisionReply))
	s.mux = mux
	return s, nil
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

type principalContextKey struct{}

func principalFrom(ctx context.Context) string {
	v, _ := ctx.Value(principalContextKey{}).(string)
	return v
}

func (s *Server) authenticated(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := strings.TrimSpace(r.Header.Get("Authorization"))
		parts := strings.Fields(h)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="wolong"`)
			writeError(w, http.StatusUnauthorized, "unauthenticated", "missing_token", "missing or malformed bearer token", nil)
			return
		}
		token := parts[1]
		principal := ""
		for candidate, id := range s.tokens {
			if subtle.ConstantTimeCompare([]byte(candidate), []byte(token)) == 1 {
				principal = id
				break
			}
		}
		if principal == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="wolong"`)
			writeError(w, http.StatusUnauthorized, "unauthenticated", "invalid_token", "bearer token is not valid for this daemon", nil)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), principalContextKey{}, principal)))
	}
}

// ---- Responses -------------------------------------------------------------

type apiError struct {
	Kind    string `json:"kind"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type errorResponse struct {
	Error   apiError `json:"error"`
	Outcome any      `json:"outcome,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, kind, code, message string, outcome any) {
	writeJSON(w, status, errorResponse{Error: apiError{Kind: kind, Code: code, Message: message}, Outcome: outcome})
}

func coreStatus(kind core.Kind) int {
	switch kind {
	case core.KindInvalid:
		return http.StatusBadRequest
	case core.KindDenied:
		return http.StatusForbidden
	case core.KindConflict:
		return http.StatusConflict
	case core.KindNotFound:
		return http.StatusNotFound
	}
	return http.StatusInternalServerError
}

func writeCoreError(w http.ResponseWriter, err error, outcome any) {
	var ce *core.Error
	if errors.As(err, &ce) {
		writeError(w, coreStatus(ce.Kind), ce.Kind.String(), ce.Code, ce.Message, outcome)
		return
	}
	writeError(w, http.StatusInternalServerError, "internal", "internal_error", "internal server error", nil)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "invalid", "invalid_json", "request body must be one valid JSON object: "+err.Error(), nil)
		return false
	}
	var extra struct{}
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid", "invalid_json", "request body must contain exactly one JSON object", nil)
		return false
	}
	return true
}

// ---- Health and view -------------------------------------------------------

type healthResponse struct {
	Status        string   `json:"status"`
	Version       int      `json:"version"`
	UptimeMs      int64    `json:"uptimeMs"`
	SchemaVersion int      `json:"schemaVersion"`
	Harnesses     []string `json:"harnesses"`
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ids := []string{}
	if s.harnesses != nil {
		ids = s.harnesses.IDs()
	}
	schema, err := s.st.SchemaVersion(r.Context())
	status, code := "ok", http.StatusOK
	if err != nil {
		status, code = "error", http.StatusServiceUnavailable
	}
	writeJSON(w, code, healthResponse{Status: status, Version: 1, UptimeMs: s.now().Sub(s.started).Milliseconds(), SchemaVersion: schema, Harnesses: ids})
}

func ifNoneMatchMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		p := strings.TrimSpace(part)
		if p == "*" {
			return true
		}
		p = strings.TrimPrefix(p, "W/")
		p = strings.Trim(p, `"`)
		if p == etag {
			return true
		}
	}
	return false
}

func (s *Server) handleView(w http.ResponseWriter, r *http.Request) {
	doc, err := view.Build(r.Context(), s.st, principalFrom(r.Context()), s.now())
	if errors.Is(err, view.ErrUnknownPrincipal) {
		writeError(w, http.StatusForbidden, "denied", "unknown_principal", "authenticated principal is not known to the ledger", nil)
		return
	}
	if err != nil {
		writeCoreError(w, err, nil)
		return
	}
	w.Header().Set("ETag", doc.SnapshotEtag)
	w.Header().Set("Cache-Control", "no-cache")
	if ifNoneMatchMatches(r.Header.Get("If-None-Match"), doc.SnapshotEtag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

// ---- Decisions -------------------------------------------------------------

type resolveRequest struct {
	ExpectedDecisionRevision int    `json:"expectedDecisionRevision"`
	ChoiceID                 string `json:"choiceId"`
}

type resolveResponse struct {
	Outcome    string `json:"outcome"`
	DecisionID string `json:"decisionId"`
	Revision   int    `json:"revision,omitempty"`
	ChoiceID   string `json:"choiceId,omitempty"`
	ClosedBy   string `json:"closedBy,omitempty"`
	Channel    string `json:"channel,omitempty"`
	Reply      string `json:"reply,omitempty"`
	EventSeq   int64  `json:"eventSeq,omitempty"`
}

func resolveOutcome(r core.ResolveResult) resolveResponse {
	return resolveResponse{Outcome: r.Outcome, DecisionID: r.DecisionID, Revision: r.Revision, ChoiceID: r.ChoiceID, ClosedBy: r.ClosedBy, Channel: r.Channel, Reply: r.Reply, EventSeq: r.EventSeq}
}

func (s *Server) handleResolve(w http.ResponseWriter, r *http.Request) {
	var req resolveRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	decisionID := r.PathValue("decisionId")
	res, err := s.engine.ResolveDecision(r.Context(), core.Caller{PrincipalID: principalFrom(r.Context())}, core.ResolveRequest{
		DecisionID: decisionID, ExpectedDecisionRevision: req.ExpectedDecisionRevision, ChoiceID: req.ChoiceID,
	})
	if err != nil {
		outcome := resolveOutcome(res)
		var ce *core.Error
		if errors.As(err, &ce) && ce.Code == "decision_closed" {
			if outcome.DecisionID == "" {
				outcome.DecisionID = decisionID
			}
			outcome.Reply = ce.Message
			writeCoreError(w, err, outcome)
			return
		}
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, resolveOutcome(res))
}

type amendRequest struct {
	ExpectedDecisionRevision int               `json:"expectedDecisionRevision"`
	Summary                  string            `json:"summary"`
	Evidence                 []string          `json:"evidence"`
	Choices                  []contract.Choice `json:"choices"`
	DefaultChoiceID          string            `json:"defaultChoiceId"`
	CostOfWaiting            string            `json:"costOfWaiting"`
}

type decisionRefResponse struct {
	DecisionID string `json:"decisionId"`
	Revision   int    `json:"revision"`
}

func (s *Server) handleAmend(w http.ResponseWriter, r *http.Request) {
	var req amendRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ref, err := s.engine.AmendDecision(r.Context(), core.Caller{PrincipalID: principalFrom(r.Context())}, core.AmendRequest{
		DecisionID: r.PathValue("decisionId"), ExpectedDecisionRevision: req.ExpectedDecisionRevision,
		Summary: req.Summary, Evidence: req.Evidence, Choices: req.Choices, DefaultChoiceID: req.DefaultChoiceID, CostOfWaiting: req.CostOfWaiting,
	})
	if err != nil {
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, decisionRefResponse{DecisionID: ref.DecisionID, Revision: ref.Revision})
}

// ---- Isolated connector ingress --------------------------------------------

type ingestSignalResponse struct {
	Duplicate      bool   `json:"duplicate"`
	Echo           bool   `json:"echo"`
	Observation    bool   `json:"observation"`
	Attached       bool   `json:"attached"`
	Created        bool   `json:"created"`
	TaskID         string `json:"taskId,omitempty"`
	WriteAuthority bool   `json:"writeAuthority"`
	DecisionID     string `json:"decisionId,omitempty"`
	GateReason     string `json:"gateReason,omitempty"`
}

func ingestSignalOutcome(r core.IngestResult) ingestSignalResponse {
	return ingestSignalResponse{Duplicate: r.Duplicate, Echo: r.Echo, Observation: r.Observation, Attached: r.Attached, Created: r.Created,
		TaskID: r.TaskID, WriteAuthority: r.WriteAuthority, DecisionID: r.DecisionID, GateReason: r.GateReason}
}

func (s *Server) handleIngressSignal(w http.ResponseWriter, r *http.Request) {
	var sig contract.NormalizedSignal
	if !decodeJSON(w, r, &sig) {
		return
	}
	res, err := s.engine.IngestSignal(r.Context(), sig)
	if err != nil {
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, ingestSignalOutcome(res))
}

func (s *Server) handleIngressDecisionReply(w http.ResponseWriter, r *http.Request) {
	var reply contract.DecisionReply
	if !decodeJSON(w, r, &reply) {
		return
	}
	res, err := s.engine.IngestDecisionReply(r.Context(), reply)
	if err != nil {
		outcome := resolveOutcome(res)
		var ce *core.Error
		if errors.As(err, &ce) && ce.Code == "decision_closed" {
			if outcome.DecisionID == "" {
				outcome.DecisionID = reply.DecisionID
			}
			outcome.Reply = ce.Message
			writeCoreError(w, err, outcome)
			return
		}
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, resolveOutcome(res))
}
