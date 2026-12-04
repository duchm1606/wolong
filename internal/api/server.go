// Package api exposes Wolong's local HTTP Operator API, isolated connector
// ingress API and host API. The three surfaces use pairwise-disjoint
// credentials. Operator tokens map to ledger principals (the principal kind is
// always loaded by Core from the ledger, never trusted from a client) and are
// accepted only on /v1/view (and /v1/view/events), /v1/stats, /v1/seats, /v1/decisions/*,
// /v1/tasks/*, /v1/hosts/{id}/commands and /v1/config/*. Connector tokens are bound to the connectionIds they may
// speak for and are accepted only on /v1/ingress/* and /v1/outbound/*. Host
// tokens are bound to the hostIds they may speak for and are accepted only on
// /v1/hosts/{id}/{heartbeat,stop-confirmations,checkpoints} and the host runner
// routes. Lead capability tokens (revocable, bound to one turn of one Lead seat)
// are accepted only on /v1/lead/*. No kind of token is honored on another
// surface.
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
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
	// ConnectorTokens maps a connector credential to the connectionId(s) it may
	// submit envelopes for. They authenticate /v1/ingress/* only, never carry a
	// principal, and may not also appear in Tokens.
	ConnectorTokens map[string][]string
	// HostTokens maps a host credential to the hostId(s) it may speak for. They
	// authenticate the host-facing routes only (heartbeat, stop confirmation,
	// checkpoint), never carry a principal, and may appear in neither Tokens nor
	// ConnectorTokens.
	HostTokens map[string][]string
	// Now is the clock used for health and view generation; defaults to time.Now.
	Now func() time.Time
	// SSEKeepAlive is the idle interval of GET /v1/view/events keepalive
	// comments; defaults to DefaultSSEKeepAlive.
	SSEKeepAlive time.Duration
	// SSEDebounce is how long the event hub waits after a commit before it
	// rebuilds the subscribers' views; defaults to view.DefaultDebounce.
	SSEDebounce time.Duration
}

// Server is the HTTP API handler.
type Server struct {
	st        *store.Store
	engine    *core.Engine
	harnesses *harness.Registry
	tokens    map[string]string
	connTok   map[string]map[string]bool // connector token -> allowed connectionIds
	hostTok   map[string]map[string]bool // host token -> allowed hostIds
	now       func() time.Time
	started   time.Time
	mux       *http.ServeMux

	hub          *view.Hub
	sseKeepAlive time.Duration
	done         chan struct{} // closed by Close: ends open event streams
	closeOnce    sync.Once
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
	connTok := make(map[string]map[string]bool, len(cfg.ConnectorTokens))
	for token, conns := range cfg.ConnectorTokens {
		if token == "" {
			continue
		}
		if _, dup := tokens[token]; dup {
			return nil, errors.New("api: a token cannot be both an Operator API token and a connector token")
		}
		allowed := map[string]bool{}
		for _, c := range conns {
			if c != "" {
				allowed[c] = true
			}
		}
		if len(allowed) == 0 {
			return nil, errors.New("api: a connector token must be bound to at least one connectionId")
		}
		connTok[token] = allowed
	}
	hostTok := make(map[string]map[string]bool, len(cfg.HostTokens))
	for token, hosts := range cfg.HostTokens {
		if token == "" {
			continue
		}
		if _, dup := tokens[token]; dup {
			return nil, errors.New("api: a token cannot be both an Operator API token and a host token")
		}
		if _, dup := connTok[token]; dup {
			return nil, errors.New("api: a token cannot be both a connector token and a host token")
		}
		allowed := map[string]bool{}
		for _, h := range hosts {
			if h != "" {
				allowed[h] = true
			}
		}
		if len(allowed) == 0 {
			return nil, errors.New("api: a host token must be bound to at least one hostId")
		}
		hostTok[token] = allowed
	}
	keepAlive := cfg.SSEKeepAlive
	if keepAlive <= 0 {
		keepAlive = DefaultSSEKeepAlive
	}
	s := &Server{st: cfg.Store, engine: cfg.Engine, harnesses: cfg.Harnesses, tokens: tokens, connTok: connTok, hostTok: hostTok, now: now, started: now(),
		hub: view.NewHub(cfg.Store, cfg.Engine, view.HubOptions{Now: now, Debounce: cfg.SSEDebounce}), sseKeepAlive: keepAlive, done: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", s.handleHealth)
	mux.HandleFunc("GET /v1/view", s.operatorOnly(s.handleView))
	mux.HandleFunc("GET /v1/view/events", s.operatorOnly(s.handleViewEvents))
	mux.HandleFunc("GET /v1/stats", s.operatorOnly(s.handleStats))
	mux.HandleFunc("GET /v1/seats", s.operatorOnly(s.handleSeats))
	mux.HandleFunc("POST /v1/decisions/{decisionId}/resolve", s.operatorOnly(s.handleResolve))
	mux.HandleFunc("POST /v1/decisions/{decisionId}/amend", s.operatorOnly(s.handleAmend))
	mux.HandleFunc("POST /v1/ingress/signals", s.connectorOnly(s.handleIngressSignal))
	mux.HandleFunc("POST /v1/ingress/decision-replies", s.connectorOnly(s.handleIngressDecisionReply))
	mux.HandleFunc("POST /v1/ingress/chat-turns", s.connectorOnly(s.handleIngressChatTurn))
	mux.HandleFunc("POST /v1/outbound/claim", s.connectorOnly(s.handleOutboundClaim))
	mux.HandleFunc("POST /v1/outbound/receipts", s.connectorOnly(s.handleOutboundReceipt))
	mux.HandleFunc("POST /v1/outbound/health", s.connectorOnly(s.handleOutboundHealth))
	mux.HandleFunc("GET /v1/outbound/connections/{connectionId}/config", s.connectorOnly(s.handleOutboundConfig))
	mux.HandleFunc("POST /v1/config/identity-bindings/unbind", s.operatorOnly(s.handleUnbindIdentity))
	mux.HandleFunc("GET /v1/config/{resource}", s.operatorOnly(s.handleConfigGet))
	mux.HandleFunc("GET /v1/config/connections/{connectionId}", s.operatorOnly(s.handleConfigGetConnection))
	mux.HandleFunc("PUT /v1/config/{resource}", s.operatorOnly(s.handleConfigPut))
	mux.HandleFunc("PUT /v1/config/connections/{connectionId}", s.operatorOnly(s.handleConfigPutConnection))
	mux.HandleFunc("GET /v1/tasks/{taskId}/tail", s.operatorOnly(s.handleTail))
	mux.HandleFunc("POST /v1/tasks/{taskId}/commands", s.operatorOnly(s.handleTaskCommand))
	mux.HandleFunc("POST /v1/hosts/{hostId}/commands", s.operatorOnly(s.handleHostCommand))
	mux.HandleFunc("POST /v1/hosts/{hostId}/heartbeat", s.hostOnly(s.handleHostHeartbeat))
	mux.HandleFunc("POST /v1/hosts/{hostId}/stop-confirmations", s.hostOnly(s.handleHostStopConfirmation))
	mux.HandleFunc("POST /v1/hosts/{hostId}/checkpoints", s.hostOnly(s.handleHostCheckpoint))
	mux.HandleFunc("POST /v1/hosts", s.operatorOnly(s.handleRegisterHost))
	s.registerHostRoutes(mux)
	s.registerSquadHostRoutes(mux)
	s.registerLeadRoutes(mux)
	s.mux = mux
	return s, nil
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

type principalContextKey struct{}
type connectionsContextKey struct{}
type hostsContextKey struct{}

func principalFrom(ctx context.Context) string {
	v, _ := ctx.Value(principalContextKey{}).(string)
	return v
}

func allowedConnectionsFrom(ctx context.Context) map[string]bool {
	v, _ := ctx.Value(connectionsContextKey{}).(map[string]bool)
	return v
}

func allowedHostsFrom(ctx context.Context) map[string]bool {
	v, _ := ctx.Value(hostsContextKey{}).(map[string]bool)
	return v
}

// bearerToken extracts the bearer token, writing the 401 itself when absent.
func bearerToken(w http.ResponseWriter, r *http.Request) (string, bool) {
	parts := strings.Fields(strings.TrimSpace(r.Header.Get("Authorization")))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="wolong"`)
		writeError(w, http.StatusUnauthorized, "unauthenticated", "missing_token", "missing or malformed bearer token", nil)
		return "", false
	}
	return parts[1], true
}

// lookup compares token against every key in constant time per key.
func lookup[V any](m map[string]V, token string) (V, bool) {
	var found V
	ok := false
	for candidate, v := range m {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(token)) == 1 {
			found, ok = v, true
		}
	}
	return found, ok
}

func invalidToken(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="wolong"`)
	writeError(w, http.StatusUnauthorized, "unauthenticated", "invalid_token", "bearer token is not valid for this daemon", nil)
}

// wrongCredential answers a token that is valid, but for another surface: 403,
// never a silent upgrade. have is the class the token belongs to.
func wrongCredential(w http.ResponseWriter, have, want string) {
	writeError(w, http.StatusForbidden, "denied", "wrong_credential_type", have+" credentials cannot call the "+want+" API", nil)
}

// otherClass reports which credential class token belongs to among those not
// listed as accepted ("" when it is none of them).
func (s *Server) otherClass(token string, skip string) string {
	if skip != "operator" {
		if _, ok := lookup(s.tokens, token); ok {
			return "operator"
		}
	}
	if skip != "connector" {
		if _, ok := lookup(s.connTok, token); ok {
			return "connector"
		}
	}
	if skip != "host" {
		if _, ok := lookup(s.hostTok, token); ok {
			return "host"
		}
	}
	return ""
}

// operatorOnly admits Operator API tokens. A connector or host credential is
// valid but not for this surface.
func (s *Server) operatorOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(w, r)
		if !ok {
			return
		}
		if principal, ok := lookup(s.tokens, token); ok {
			next(w, r.WithContext(context.WithValue(r.Context(), principalContextKey{}, principal)))
			return
		}
		if have := s.otherClass(token, "operator"); have != "" {
			wrongCredential(w, have, "Operator")
			return
		}
		invalidToken(w)
	}
}

// connectorOnly admits connector tokens and remembers which connectionIds they
// are bound to. An Operator or host credential is valid but not for ingress.
func (s *Server) connectorOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(w, r)
		if !ok {
			return
		}
		if allowed, ok := lookup(s.connTok, token); ok {
			next(w, r.WithContext(context.WithValue(r.Context(), connectionsContextKey{}, allowed)))
			return
		}
		if have := s.otherClass(token, "connector"); have != "" {
			wrongCredential(w, have, "connector")
			return
		}
		invalidToken(w)
	}
}

// hostOnly admits host tokens and remembers which hostIds they are bound to.
// An Operator or connector credential is valid but not for the host surface.
func (s *Server) hostOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(w, r)
		if !ok {
			return
		}
		if allowed, ok := lookup(s.hostTok, token); ok {
			next(w, r.WithContext(context.WithValue(r.Context(), hostsContextKey{}, allowed)))
			return
		}
		if have := s.otherClass(token, "host"); have != "" {
			wrongCredential(w, have, "host")
			return
		}
		invalidToken(w)
	}
}

// requireBoundHost rejects a request for a host the calling credential is not
// bound to.
func requireBoundHost(w http.ResponseWriter, r *http.Request, hostID string) bool {
	if allowedHostsFrom(r.Context())[hostID] {
		return true
	}
	writeError(w, http.StatusForbidden, "denied", "host_not_bound", "host credential is not bound to this hostId", nil)
	return false
}

// requireBoundConnection rejects an envelope for a connection the calling
// credential is not bound to.
func requireBoundConnection(w http.ResponseWriter, r *http.Request, connectionID string) bool {
	if allowedConnectionsFrom(r.Context())[connectionID] {
		return true
	}
	writeError(w, http.StatusForbidden, "denied", "connection_not_bound", "connector credential is not bound to the envelope's connectionId", nil)
	return false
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

// ---- Stats -----------------------------------------------------------------

func parseStatsQuery(r *http.Request) (contract.StatsQuery, string) {
	values := r.URL.Query()
	q := contract.StatsQuery{ProjectID: values.Get("project")}
	for name, dst := range map[string]*int64{"since": &q.Since, "until": &q.Until} {
		raw, present := values[name]
		if !present {
			continue
		}
		if len(raw) != 1 {
			return q, "query parameter " + name + " must be given at most once"
		}
		n, err := strconv.ParseInt(raw[0], 10, 64)
		if err != nil || n < 0 {
			return q, "query parameter " + name + " must be a non-negative integer Unix millisecond value"
		}
		*dst = n
	}
	if q.Since > 0 && q.Until > 0 && q.Until <= q.Since {
		return q, "query parameter until must be after since when both are set"
	}
	return q, ""
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	q, invalid := parseStatsQuery(r)
	if invalid != "" {
		writeError(w, http.StatusBadRequest, "invalid", "bad_stats_query", invalid, nil)
		return
	}
	stats, err := s.engine.Stats(r.Context(), core.Caller{PrincipalID: principalFrom(r.Context())}, q)
	if err != nil {
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

// ---- Seats -----------------------------------------------------------------

// parseSeatsQuery maps the query string to a SeatsQuery. Each parameter may be
// given at most once; project, host and task read as absent when empty (as
// project does on /v1/stats), every other parameter must carry a value. What
// the values may be (state, ranges, cursor) is Core's to judge.
func parseSeatsQuery(r *http.Request) (contract.SeatsQuery, string) {
	var q contract.SeatsQuery
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return q, "query string is malformed"
	}
	for name, vals := range values {
		if len(vals) > 1 {
			return q, "query parameter " + name + " must be given at most once"
		}
	}
	q.ProjectID, q.HostID, q.TaskID = values.Get("project"), values.Get("host"), values.Get("task")
	for name, dst := range map[string]*string{"state": &q.State, "cursor": &q.Cursor} {
		if raw, present := values[name]; present {
			if raw[0] == "" {
				return q, "query parameter " + name + " must not be empty"
			}
			*dst = raw[0]
		}
	}
	if raw, present := values["since"]; present {
		n, err := strconv.ParseInt(raw[0], 10, 64)
		if err != nil || n < 0 {
			return q, "query parameter since must be a non-negative integer Unix millisecond value"
		}
		q.Since = n
	}
	if raw, present := values["limit"]; present {
		n, err := strconv.Atoi(raw[0])
		if err != nil || n <= 0 || n > contract.SeatsMaxLimit {
			return q, "query parameter limit must be an integer between 1 and " + strconv.Itoa(contract.SeatsMaxLimit)
		}
		q.Limit = n
	}
	return q, ""
}

func (s *Server) handleSeats(w http.ResponseWriter, r *http.Request) {
	q, invalid := parseSeatsQuery(r)
	if invalid != "" {
		writeError(w, http.StatusBadRequest, "invalid", "bad_seats_query", invalid, nil)
		return
	}
	seats, err := s.engine.Seats(r.Context(), core.Caller{PrincipalID: principalFrom(r.Context())}, q)
	if err != nil {
		writeCoreError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, seats)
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
	if !decodeJSON(w, r, &sig) || !requireBoundConnection(w, r, sig.ConnectionID) {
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
	if !decodeJSON(w, r, &reply) || !requireBoundConnection(w, r, reply.ConnectionID) {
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
