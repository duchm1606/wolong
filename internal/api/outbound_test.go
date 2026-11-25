package api_test

import (
	"net/http"
	"testing"

	"github.com/duchoang/wolong/internal/connector"
	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/core/coretest"
)

// ---- 1. credential separation -------------------------------------------------

func TestOutboundAndIngressAuthSeparation(t *testing.T) {
	r := newRig(t)
	env := r.env
	_, dec := env.Decision("AUTH-1", contract.TierRoutine)
	key := coretest.PrimaryKey(dec, 1)

	claimBody := func(conn string) map[string]any {
		return map[string]any{"connectionId": conn, "claimOwner": "w", "limit": 1, "claimTtlMs": 60000}
	}
	receiptBody := func(conn string) contract.DeliveryReceipt {
		return contract.DeliveryReceipt{SchemaVersion: 1, DeliveryKey: key, ConnectionID: conn, Status: contract.DeliveryDelivered,
			ExternalMessageID: "m1", AttemptedAt: env.Ts()}
	}
	healthBody := func(conn string) map[string]any {
		return map[string]any{"connectionId": conn, "circuitState": "open", "consecutiveFailures": 9, "lastError": "x"}
	}
	chatBody := func(conn string) contract.HumanChatTurn {
		return contract.HumanChatTurn{SchemaVersion: 1, EnvelopeType: contract.EnvelopeHumanChatTurn, ConnectionID: conn,
			SourceEventID: "chat_" + conn, OccurredAt: env.Ts(), Actor: contract.Actor{ExternalActorID: "U_ALICE", VerifiedByPlatform: true},
			ConversationKey: "c1", UntrustedText: "hello"}
	}
	type ep struct {
		name, method, path string
		body               func(conn string) any
		conn               string // the connection the request acts on
	}
	eps := []ep{
		{"claim", "POST", "/v1/outbound/claim", func(c string) any { return claimBody(c) }, coretest.ConnB},
		{"receipts", "POST", "/v1/outbound/receipts", func(c string) any { return receiptBody(c) }, coretest.ConnB},
		{"health", "POST", "/v1/outbound/health", func(c string) any { return healthBody(c) }, coretest.ConnB},
		{"config", "GET", "/v1/outbound/connections/" + coretest.ConnB + "/config", nil, coretest.ConnB},
		{"chat-turns", "POST", "/v1/ingress/chat-turns", func(c string) any { return chatBody(c) }, coretest.ConnB},
	}
	for _, e := range eps {
		t.Run(e.name, func(t *testing.T) {
			var body any
			if e.body != nil {
				body = e.body(e.conn)
			}
			status, _, raw := doJSON(t, e.method, r.base+e.path, "", body)
			if status != http.StatusUnauthorized {
				t.Fatalf("no token: %d %s", status, raw)
			}
			status, _, raw = doJSON(t, e.method, r.base+e.path, "not-a-token", body)
			if status != http.StatusUnauthorized {
				t.Fatalf("garbage token: %d %s", status, raw)
			}
			// Operator tokens (human and service) never act on the connector surface.
			for _, op := range []string{aliceToken, leadToken} {
				status, _, raw = doJSON(t, e.method, r.base+e.path, op, body)
				if status != http.StatusForbidden || decodeBody[errBody](t, raw).Error.Code != "wrong_credential_type" {
					t.Fatalf("operator token on %s: %d %s", e.path, status, raw)
				}
			}
			// A token bound to conn_a must not act on conn_b.
			status, _, raw = doJSON(t, e.method, r.base+e.path, connAToken, body)
			if status != http.StatusForbidden || decodeBody[errBody](t, raw).Error.Code != "connection_not_bound" {
				t.Fatalf("conn_a token on conn_b via %s: %d %s", e.path, status, raw)
			}
		})
	}

	// Core was never touched by any of the refused calls above.
	if n := env.Count(`SELECT COUNT(*) FROM delivery_receipts`); n != 0 {
		t.Fatalf("%d receipts were recorded by refused requests", n)
	}
	if n := env.Count(`SELECT COUNT(*) FROM outbox WHERE claimed_at IS NOT NULL`); n != 0 {
		t.Fatalf("%d intents were claimed by refused requests", n)
	}
	if c := r.connection(coretest.ConnA); c.CircuitState != "closed" {
		t.Fatalf("health report from a refused request changed state: %+v", c)
	}
	if n := env.Count(`SELECT COUNT(*) FROM chat_turns`); n != 0 {
		t.Fatalf("%d chat turns stored by refused requests", n)
	}

	// The bound token works on exactly its own connection.
	status, _, raw := doJSON(t, "POST", r.base+"/v1/outbound/claim", connAToken, claimBody(coretest.ConnA))
	if status != http.StatusOK {
		t.Fatalf("bound claim: %d %s", status, raw)
	}
	status, _, raw = doJSON(t, "POST", r.base+"/v1/outbound/receipts", connAToken, receiptBody(coretest.ConnA))
	if status != http.StatusOK {
		t.Fatalf("bound receipt: %d %s", status, raw)
	}
	status, _, raw = doJSON(t, "POST", r.base+"/v1/outbound/health", connAToken, healthBody(coretest.ConnA))
	if status != http.StatusOK {
		t.Fatalf("bound health: %d %s", status, raw)
	}
	if c := r.connection(coretest.ConnA); c.CircuitState != "open" || c.Status != "degraded" {
		t.Fatalf("health not applied: %+v", c)
	}
	status, _, raw = doJSON(t, "GET", r.base+"/v1/outbound/connections/"+coretest.ConnA+"/config", connAToken, nil)
	if status != http.StatusOK {
		t.Fatalf("bound config: %d %s", status, raw)
	}
	cfg := decodeBody[connector.ConnectionConfig](t, raw)
	if cfg.ConnectionID != coretest.ConnA || !cfg.Enabled || cfg.RateLimit != core.DefaultRateLimit || cfg.CircuitBreaker != core.DefaultCircuitBreaker ||
		cfg.TargetChannelID != coretest.Tenant || cfg.Health.CircuitState != contract.CircuitOpen {
		t.Fatalf("config wire form not decodable by the connector package: %+v", cfg)
	}
	status, _, raw = doJSON(t, "POST", r.base+"/v1/ingress/chat-turns", connAToken, chatBody(coretest.ConnA))
	if status != http.StatusOK || env.Count(`SELECT COUNT(*) FROM chat_turns WHERE connection_id=?`, coretest.ConnA) != 1 {
		t.Fatalf("bound chat turn: %d %s", status, raw)
	}

	// Bad claims are the caller's fault, not a 500.
	for name, body := range map[string]map[string]any{
		"no owner":   {"connectionId": coretest.ConnA, "limit": 1, "claimTtlMs": 1000},
		"zero limit": {"connectionId": coretest.ConnA, "claimOwner": "w", "limit": 0, "claimTtlMs": 1000},
		"huge ttl":   {"connectionId": coretest.ConnA, "claimOwner": "w", "limit": 1, "claimTtlMs": int64(1) << 60},
		"huge limit": {"connectionId": coretest.ConnA, "claimOwner": "w", "limit": 100000, "claimTtlMs": 1000},
	} {
		if status, _, raw := doJSON(t, "POST", r.base+"/v1/outbound/claim", connAToken, body); status != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", name, status, raw)
		}
	}
	// Unknown fields are rejected (strict decoding, like every other endpoint).
	if status, _, _ := doJSON(t, "POST", r.base+"/v1/outbound/health", connAToken, map[string]any{"connectionId": coretest.ConnA, "circuitState": "closed", "extra": 1}); status != http.StatusBadRequest {
		t.Fatalf("unknown field accepted: %d", status)
	}
}

func TestIdentityUnbindIsOperatorOnlyAndLoosenGated(t *testing.T) {
	r := newRig(t)
	env := r.env
	body := map[string]any{"connectionId": coretest.ConnA, "externalActorId": "U_BOB"}
	bound := func() int {
		return env.Count(`SELECT COUNT(*) FROM identity_bindings WHERE external_actor_id='U_BOB' AND external_tenant_id=? AND connector_type='typeX'`, coretest.Tenant)
	}
	if bound() != 1 {
		t.Fatal("fixture: U_BOB should be bound")
	}
	path := r.base + "/v1/config/identity-bindings/unbind"

	if status, _, _ := doJSON(t, "POST", path, "", body); status != http.StatusUnauthorized {
		t.Fatalf("no token: %d", status)
	}
	// Connector credentials never reach the Operator surface.
	status, _, raw := doJSON(t, "POST", path, connAToken, body)
	if status != http.StatusForbidden || decodeBody[errBody](t, raw).Error.Code != "wrong_credential_type" {
		t.Fatalf("connector token: %d %s", status, raw)
	}
	// A service principal is refused by Core even though it holds every grant.
	status, _, raw = doJSON(t, "POST", path, leadToken, body)
	if status != http.StatusForbidden {
		t.Fatalf("service principal unbound an identity: %d %s", status, raw)
	}
	if bound() != 1 {
		t.Fatal("refused unbind changed state")
	}
	// Unknown connection: 404, unknown fields / missing fields: 400.
	if status, _, _ := doJSON(t, "POST", path, aliceToken, map[string]any{"connectionId": "nope", "externalActorId": "U"}); status != http.StatusNotFound {
		t.Fatalf("unknown connection: %d", status)
	}
	if status, _, _ := doJSON(t, "POST", path, aliceToken, map[string]any{"connectionId": coretest.ConnA}); status != http.StatusBadRequest {
		t.Fatalf("missing actor: %d", status)
	}
	// The human holding policy_loosen unbinds it; a second unbind is a no-op.
	for i := 0; i < 2; i++ {
		if status, _, raw := doJSON(t, "POST", path, aliceToken, body); status != http.StatusOK {
			t.Fatalf("alice unbind #%d: %d %s", i, status, raw)
		}
	}
	if bound() != 0 {
		t.Fatal("binding still present")
	}
	if env.Count(`SELECT COUNT(*) FROM events WHERE kind='identity.unbound'`) != 1 {
		t.Fatal("unbind must be audited exactly once")
	}
}
