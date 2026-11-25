package connector_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/connector"
	"github.com/duchoang/wolong/internal/contract"
)

const testToken = "connector-test-token"

// stubCore is a hand-written stand-in for the /v1/outbound/* HTTP API. The
// connector package must not import Core, so its unit tests talk to this.
type stubCore struct {
	t  *testing.T
	mu sync.Mutex

	config   connector.ConnectionConfig
	queue    []contract.OutboundIntent
	claims   int
	receipts []contract.DeliveryReceipt
	health   []contract.ConnectionHealth
	tokens   []string
}

func newStubCore(t *testing.T, connID string) (*stubCore, *connector.Client) {
	t.Helper()
	s := &stubCore{t: t, config: connector.ConnectionConfig{
		ConnectionID: connID, Enabled: true,
		RateLimit:      contract.RateLimitConfig{RPM: 6000, Burst: 100},
		CircuitBreaker: contract.CircuitBreakerConfig{ConsecutiveFailures: 3, CooldownSec: 30},
		Health:         contract.ConnectionHealth{CircuitState: contract.CircuitClosed},
	}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/outbound/connections/{id}/config", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.tokens = append(s.tokens, r.Header.Get("Authorization"))
		json.NewEncoder(w).Encode(s.config)
	})
	mux.HandleFunc("POST /v1/outbound/claim", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.claims++
		var req struct {
			ConnectionID string `json:"connectionId"`
			Limit        int    `json:"limit"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		out := []contract.OutboundIntent{}
		for len(out) < req.Limit && len(s.queue) > 0 {
			out = append(out, s.queue[0])
			s.queue = s.queue[1:]
		}
		json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("POST /v1/outbound/receipts", func(w http.ResponseWriter, r *http.Request) {
		var rec contract.DeliveryReceipt
		if err := json.NewDecoder(r.Body).Decode(&rec); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		s.mu.Lock()
		s.receipts = append(s.receipts, rec)
		s.mu.Unlock()
		w.Write([]byte(`{"recorded":true}`))
	})
	mux.HandleFunc("POST /v1/outbound/health", func(w http.ResponseWriter, r *http.Request) {
		var h struct {
			ConnectionID        string                `json:"connectionId"`
			CircuitState        contract.CircuitState `json:"circuitState"`
			ConsecutiveFailures int                   `json:"consecutiveFailures"`
			LastError           string                `json:"lastError"`
		}
		json.NewDecoder(r.Body).Decode(&h)
		s.mu.Lock()
		s.health = append(s.health, contract.ConnectionHealth{CircuitState: h.CircuitState, ConsecutiveFailures: h.ConsecutiveFailures, LastError: h.LastError})
		s.mu.Unlock()
		w.Write([]byte(`{"accepted":true}`))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return s, connector.NewClient(ts.URL, testToken, nil)
}

func (s *stubCore) push(i ...contract.OutboundIntent) {
	s.mu.Lock()
	s.queue = append(s.queue, i...)
	s.mu.Unlock()
}

func (s *stubCore) receiptList() []contract.DeliveryReceipt {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]contract.DeliveryReceipt(nil), s.receipts...)
}

func (s *stubCore) healthList() []contract.ConnectionHealth {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]contract.ConnectionHealth(nil), s.health...)
}

func (s *stubCore) claimCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.claims
}

func (s *stubCore) setConfig(f func(*connector.ConnectionConfig)) {
	s.mu.Lock()
	f(&s.config)
	s.mu.Unlock()
}

// clock is a settable worker clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)} }
func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *clock) Advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func writeback(conn, key string, action contract.WritebackAction, retry bool) contract.OutboundIntent {
	return contract.OutboundIntent{ExternalWriteback: &contract.ExternalWriteback{
		SchemaVersion: contract.SchemaVersion, IntentType: contract.IntentExternalWriteback, DeliveryKey: key, ConnectionID: conn,
		Action: action, ExternalRef: contract.ExternalRef{Kind: "issue", ID: "I-1"}, IsRetry: retry,
		Payload: contract.WritebackPayload{CanonicalState: "active", Headline: "h", Artifacts: []contract.Artifact{}},
	}}
}

func decision(conn, key string, retry bool) contract.OutboundIntent {
	return contract.OutboundIntent{DecisionDelivery: &contract.DecisionDelivery{
		SchemaVersion: contract.SchemaVersion, IntentType: contract.IntentDecisionDelivery, DeliveryKey: key, ConnectionID: conn,
		DeliveryRole: contract.RolePrimary, DecisionID: "dec_1", DecisionRevision: 1, TaskID: "task_1",
		EscalationKind: contract.EscalationNeedsDecision, AuthorityTier: contract.TierRoutine, Summary: "s",
		Evidence: []string{}, Choices: []contract.Choice{{ChoiceID: "a", Label: "A"}}, IsRetry: retry,
	}}
}
