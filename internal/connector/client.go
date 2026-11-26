package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/duchoang/wolong/internal/contract"
)

// ConnectionConfig is the worker-facing settings of one connection, decoded
// from GET /v1/outbound/connections/{id}/config.
type ConnectionConfig struct {
	ConnectionID     string                        `json:"connectionId"`
	ConnectorType    string                        `json:"connectorType"`
	ProjectID        string                        `json:"projectId"`
	Enabled          bool                          `json:"enabled"`
	TargetChannelID  string                        `json:"targetChannelId"`
	TargetThreadID   string                        `json:"targetThreadId"`
	RateLimit        contract.RateLimitConfig      `json:"rateLimit"`
	CircuitBreaker   contract.CircuitBreakerConfig `json:"circuitBreaker"`
	Health           contract.ConnectionHealth     `json:"health"`
	CircuitChangedAt int64                         `json:"circuitChangedAt"`
}

// HTTPError is a non-2xx answer from Core.
type HTTPError struct {
	Status  int
	Code    string
	Message string
}

func (e *HTTPError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("core returned HTTP %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("core returned HTTP %d: %s", e.Status, e.Message)
}

// Client is the worker's HTTP client for Core's /v1/outbound/* API.
type Client struct {
	base  string
	token string
	hc    *http.Client
}

// NewClient builds a Client for the Core at baseURL, authenticating with a
// connection-bound connector token.
func NewClient(baseURL, token string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	return &Client{base: strings.TrimRight(baseURL, "/"), token: token, hc: hc}
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		he := &HTTPError{Status: resp.StatusCode, Message: strings.TrimSpace(string(raw))}
		var eb struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		if json.Unmarshal(raw, &eb) == nil && eb.Error.Message != "" {
			he.Code, he.Message = eb.Error.Code, eb.Error.Message
		}
		if len(he.Message) > 240 {
			he.Message = he.Message[:240] + "..."
		}
		return he
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode %s response: %w", path, err)
		}
	}
	return nil
}

// Config fetches the connection's settings.
func (c *Client) Config(ctx context.Context, connectionID string) (ConnectionConfig, error) {
	var cfg ConnectionConfig
	err := c.do(ctx, http.MethodGet, "/v1/outbound/connections/"+url.PathEscape(connectionID)+"/config", nil, &cfg)
	return cfg, err
}

// Claim leases up to limit due intents of connectionID to claimOwner.
func (c *Client) Claim(ctx context.Context, connectionID, claimOwner string, limit int, ttl time.Duration) ([]contract.OutboundIntent, error) {
	var out []contract.OutboundIntent
	err := c.do(ctx, http.MethodPost, "/v1/outbound/claim", map[string]any{
		"connectionId": connectionID, "claimOwner": claimOwner, "limit": limit, "claimTtlMs": ttl.Milliseconds(),
	}, &out)
	return out, err
}

// PostReceipt records one delivery attempt.
func (c *Client) PostReceipt(ctx context.Context, r contract.DeliveryReceipt) error {
	return c.do(ctx, http.MethodPost, "/v1/outbound/receipts", r, nil)
}

// PostSignal forwards one inbound NormalizedSignal to Core's ingress
// (POST /v1/ingress/signals). A duplicate (connectionId, sourceEventId) is
// accepted by Core without effect, so a repeated call is safe. A non-2xx
// answer is an *HTTPError.
func (c *Client) PostSignal(ctx context.Context, sig contract.NormalizedSignal) error {
	return c.do(ctx, http.MethodPost, "/v1/ingress/signals", sig, nil)
}

// ReportHealth reports the connection's circuit-breaker state.
func (c *Client) ReportHealth(ctx context.Context, connectionID string, h contract.ConnectionHealth) error {
	return c.do(ctx, http.MethodPost, "/v1/outbound/health", map[string]any{
		"connectionId": connectionID, "circuitState": h.CircuitState, "consecutiveFailures": h.ConsecutiveFailures, "lastError": h.LastError,
	}, nil)
}

// Base is the Core base URL the client talks to.
func (c *Client) Base() string { return c.base }
