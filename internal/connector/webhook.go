package connector

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/duchoang/wolong/internal/contract"
)

// Defaults of WebhookIngress.
const (
	DefaultWebhookMaxBodyBytes    int64         = 1 << 20
	DefaultWebhookAckBudget       time.Duration = 2 * time.Second
	DefaultWebhookDrainInterval   time.Duration = time.Second
	DefaultWebhookDrainBatchSize  int           = 100
	DefaultWebhookForwardTimeout  time.Duration = 10 * time.Second
	DefaultWebhookForwardAttempts int           = 3
	DefaultWebhookRetryBackoff    time.Duration = 200 * time.Millisecond
	DefaultWebhookMaxRetryBackoff time.Duration = 5 * time.Second
)

// Signature verification outcomes. Verifiers may wrap these sentinels; the
// HTTP handler answers a missing signature with 401 and any other verification
// failure with 403. Neither failure is ever persisted.
var (
	ErrMissingWebhookSignature = errors.New("connector: missing webhook signature")
	ErrInvalidWebhookSignature = errors.New("connector: invalid webhook signature")
)

// WebhookVerifier authenticates one raw webhook request. Implementations must
// verify over the exact body bytes; they must not consume or alter them.
type WebhookVerifier interface {
	Verify(r *http.Request, body []byte) error
}

// WebhookVerifierFunc adapts a function to WebhookVerifier.
type WebhookVerifierFunc func(r *http.Request, body []byte) error

// Verify implements WebhookVerifier.
func (f WebhookVerifierFunc) Verify(r *http.Request, body []byte) error { return f(r, body) }

// WebhookNormalizer translates one verified raw webhook into the canonical
// NormalizedSignal envelope. It must honor ctx: it runs inside the provider's
// acknowledgement budget.
type WebhookNormalizer interface {
	Normalize(ctx context.Context, r *http.Request, body []byte) (contract.NormalizedSignal, error)
}

// WebhookNormalizerFunc adapts a function to WebhookNormalizer.
type WebhookNormalizerFunc func(ctx context.Context, r *http.Request, body []byte) (contract.NormalizedSignal, error)

// Normalize implements WebhookNormalizer.
func (f WebhookNormalizerFunc) Normalize(ctx context.Context, r *http.Request, body []byte) (contract.NormalizedSignal, error) {
	return f(ctx, r, body)
}

// NewHMACSHA256Verifier returns a vendor-neutral verifier for the common
// HMAC-SHA256 webhook scheme. The named header may carry either lowercase or
// uppercase hex, with an optional case-insensitive "sha256=" prefix. The
// comparison itself is constant-time. The secret is copied. Empty secrets or
// header names never validate a request.
func NewHMACSHA256Verifier(secret []byte, header string) WebhookVerifier {
	return hmacSHA256Verifier{secret: append([]byte(nil), secret...), header: header}
}

type hmacSHA256Verifier struct {
	secret []byte
	header string
}

func (v hmacSHA256Verifier) Verify(r *http.Request, body []byte) error {
	if len(v.secret) == 0 || strings.TrimSpace(v.header) == "" {
		return fmt.Errorf("%w: verifier is not configured", ErrInvalidWebhookSignature)
	}
	vals := r.Header.Values(v.header)
	if len(vals) == 0 {
		return ErrMissingWebhookSignature
	}
	if len(vals) != 1 {
		return fmt.Errorf("%w: ambiguous repeated signature headers", ErrInvalidWebhookSignature)
	}
	got := strings.TrimSpace(vals[0])
	if got == "" {
		return ErrMissingWebhookSignature
	}
	if len(got) >= len("sha256=") && strings.EqualFold(got[:len("sha256=")], "sha256=") {
		got = strings.TrimSpace(got[len("sha256="):])
	}
	raw, err := hex.DecodeString(got)
	if err != nil || len(raw) != sha256.Size {
		return fmt.Errorf("%w: malformed HMAC-SHA256 signature", ErrInvalidWebhookSignature)
	}
	mac := hmac.New(sha256.New, v.secret)
	_, _ = mac.Write(body)
	if !hmac.Equal(raw, mac.Sum(nil)) {
		return ErrInvalidWebhookSignature
	}
	return nil
}

// WebhookIngressConfig configures one vendor-agnostic webhook ingress.
type WebhookIngressConfig struct {
	// Verifier, Normalizer, Queue and Client are required. Client is used only
	// by the drainer; ServeHTTP never calls Core.
	Verifier   WebhookVerifier
	Normalizer WebhookNormalizer
	Queue      WebhookIngestQueue
	Client     *Client

	// MaxBodyBytes bounds the raw request body; larger bodies are rejected with 413.
	MaxBodyBytes int64
	// AckBudget bounds verification, normalization and durable queue persistence
	// before the 202 answer. It deliberately does not include any Core call.
	AckBudget time.Duration
	// DrainInterval is the idle wait between drain attempts.
	DrainInterval time.Duration
	// DrainBatchSize bounds how many records one DrainOnce reads.
	DrainBatchSize int
	// ForwardTimeout bounds one PostSignal attempt.
	ForwardTimeout time.Duration
	// MaxForwardAttempts bounds the immediate attempts made for one record in a
	// single DrainOnce. The record stays durable after they are exhausted.
	MaxForwardAttempts int
	// RetryBackoff is the initial delay between forwarding attempts and after a
	// failed drain; it doubles up to MaxRetryBackoff. Retrying never stops
	// permanently because a record may be removed only after Core accepts it.
	RetryBackoff    time.Duration
	MaxRetryBackoff time.Duration
	// Logf receives operational messages; default discards.
	Logf func(format string, args ...any)
}

// WebhookIngress is both the HTTP ingress handler and the background drainer
// of its durable queue. ServeHTTP is fully decoupled from Core: it verifies,
// normalizes, durably persists and only then returns 202. Run/DrainOnce are
// the only parts that talk to Core.
type WebhookIngress struct {
	cfg WebhookIngressConfig
}

// NewWebhookIngress validates cfg and applies safe defaults.
func NewWebhookIngress(cfg WebhookIngressConfig) (*WebhookIngress, error) {
	if cfg.Verifier == nil || cfg.Normalizer == nil || cfg.Queue == nil || cfg.Client == nil {
		return nil, errors.New("connector: webhook ingress needs a verifier, normalizer, queue and Core client")
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = DefaultWebhookMaxBodyBytes
	}
	if cfg.AckBudget <= 0 {
		cfg.AckBudget = DefaultWebhookAckBudget
	}
	if cfg.DrainInterval <= 0 {
		cfg.DrainInterval = DefaultWebhookDrainInterval
	}
	if cfg.DrainBatchSize <= 0 {
		cfg.DrainBatchSize = DefaultWebhookDrainBatchSize
	}
	if cfg.ForwardTimeout <= 0 {
		cfg.ForwardTimeout = DefaultWebhookForwardTimeout
	}
	if cfg.MaxForwardAttempts <= 0 {
		cfg.MaxForwardAttempts = DefaultWebhookForwardAttempts
	}
	if cfg.RetryBackoff <= 0 {
		cfg.RetryBackoff = DefaultWebhookRetryBackoff
	}
	if cfg.MaxRetryBackoff <= 0 {
		cfg.MaxRetryBackoff = DefaultWebhookMaxRetryBackoff
	}
	if cfg.MaxRetryBackoff < cfg.RetryBackoff {
		cfg.MaxRetryBackoff = cfg.RetryBackoff
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	return &WebhookIngress{cfg: cfg}, nil
}

// ServeHTTP implements http.Handler. It is fail-closed at every step: method,
// size, signature, normalization and durable persistence must all succeed
// before 202. Rejected input is never persisted. If cancellation arrives after
// a successful fsync, the handler still answers 503 and the safely persisted
// record is delivered later; a provider retry is then deduplicated by Core.
func (wi *WebhookIngress) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeWebhookError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), wi.cfg.AckBudget)
	defer cancel()
	r = r.WithContext(ctx)

	if r.ContentLength > wi.cfg.MaxBodyBytes {
		writeWebhookError(w, http.StatusRequestEntityTooLarge, "body_too_large")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, wi.cfg.MaxBodyBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			writeWebhookError(w, http.StatusServiceUnavailable, "ack_budget_exceeded")
		} else {
			writeWebhookError(w, http.StatusBadRequest, "body_read_failed")
		}
		return
	}
	if int64(len(body)) > wi.cfg.MaxBodyBytes {
		writeWebhookError(w, http.StatusRequestEntityTooLarge, "body_too_large")
		return
	}
	if ctx.Err() != nil {
		writeWebhookError(w, http.StatusServiceUnavailable, "ack_budget_exceeded")
		return
	}

	if err := verifyWebhook(wi.cfg.Verifier, r, body); err != nil {
		if errors.Is(err, ErrMissingWebhookSignature) {
			writeWebhookError(w, http.StatusUnauthorized, "missing_signature")
		} else {
			wi.cfg.Logf("webhook signature rejected: %v", err)
			writeWebhookError(w, http.StatusForbidden, "invalid_signature")
		}
		return
	}
	if ctx.Err() != nil {
		writeWebhookError(w, http.StatusServiceUnavailable, "ack_budget_exceeded")
		return
	}

	sig, err := normalizeWebhook(wi.cfg.Normalizer, ctx, r, body)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			writeWebhookError(w, http.StatusServiceUnavailable, "ack_budget_exceeded")
		} else {
			wi.cfg.Logf("webhook normalization rejected: %v", err)
			writeWebhookError(w, http.StatusBadRequest, "malformed_payload")
		}
		return
	}
	if err := validateWebhookSignal(sig); err != nil {
		wi.cfg.Logf("webhook normalized to an invalid signal: %v", err)
		writeWebhookError(w, http.StatusBadRequest, "malformed_payload")
		return
	}

	if _, err := wi.cfg.Queue.Enqueue(ctx, sig); err != nil {
		wi.cfg.Logf("webhook durable persistence failed: %v", err)
		writeWebhookError(w, http.StatusServiceUnavailable, "persistence_failed")
		return
	}
	if ctx.Err() != nil {
		writeWebhookError(w, http.StatusServiceUnavailable, "ack_budget_exceeded")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "accepted"})
}

func verifyWebhook(v WebhookVerifier, r *http.Request, body []byte) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%w: verifier panic: %v", ErrInvalidWebhookSignature, p)
		}
	}()
	return v.Verify(r, body)
}

func normalizeWebhook(n WebhookNormalizer, ctx context.Context, r *http.Request, body []byte) (sig contract.NormalizedSignal, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("normalizer panic: %v", p)
		}
	}()
	return n.Normalize(ctx, r, body)
}

func writeWebhookError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{"code": code, "message": http.StatusText(status)},
	})
}

// DrainOnce forwards one oldest-first batch to Core. A record is acknowledged
// only after PostSignal returns successfully (HTTP 2xx). The first forwarding
// or acknowledgement failure stops the batch and leaves that record and every
// record behind it queued, preserving order and at-least-once delivery. It
// returns the number of records acknowledged before any failure.
func (wi *WebhookIngress) DrainOnce(ctx context.Context) (int, error) {
	records, err := wi.cfg.Queue.List(ctx, wi.cfg.DrainBatchSize)
	if err != nil {
		return 0, fmt.Errorf("list webhook ingest queue: %w", err)
	}
	acked := 0
	for _, rec := range records {
		if err := ctx.Err(); err != nil {
			return acked, err
		}
		if err := validateWebhookSignal(rec.Signal); err != nil {
			return acked, fmt.Errorf("queued webhook record %s is invalid: %w", rec.ID, err)
		}
		if err := wi.postWebhookSignal(ctx, rec); err != nil {
			return acked, fmt.Errorf("forward webhook record %s: %w", rec.ID, err)
		}
		if err := wi.cfg.Queue.Ack(ctx, rec.ID); err != nil {
			return acked, fmt.Errorf("acknowledge webhook record %s after Core acceptance: %w", rec.ID, err)
		}
		acked++
	}
	return acked, nil
}

// postWebhookSignal makes a bounded number of immediate forwarding attempts
// for one record, with capped exponential backoff between them. Any error
// leaves the record queued; Run or a later DrainOnce may try again after the
// outer backoff.
func (wi *WebhookIngress) postWebhookSignal(ctx context.Context, rec WebhookIngestRecord) error {
	wait := wi.cfg.RetryBackoff
	var err error
	for attempt := 1; attempt <= wi.cfg.MaxForwardAttempts; attempt++ {
		if attempt > 1 {
			sleep(ctx, wait)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if wait < wi.cfg.MaxRetryBackoff {
				wait *= 2
				if wait > wi.cfg.MaxRetryBackoff {
					wait = wi.cfg.MaxRetryBackoff
				}
			}
		}
		pctx, cancel := context.WithTimeout(ctx, wi.cfg.ForwardTimeout)
		err = wi.cfg.Client.PostSignal(pctx, rec.Signal)
		cancel()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return err
		}
	}
	return err
}

// Run drains until ctx ends. Successful batches are followed immediately so a
// backlog is cleared; idle periods wait DrainInterval. Failures use exponential
// backoff capped at MaxRetryBackoff. There is no permanent retry give-up: the
// durable contract forbids dropping a record before Core accepts it.
func (wi *WebhookIngress) Run(ctx context.Context) {
	errWait := wi.cfg.RetryBackoff
	for ctx.Err() == nil {
		acked, err := wi.DrainOnce(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			wi.cfg.Logf("webhook drain failed after %d acknowledgements: %v (retrying in %s)", acked, err, errWait)
			sleep(ctx, errWait)
			if errWait *= 2; errWait > wi.cfg.MaxRetryBackoff {
				errWait = wi.cfg.MaxRetryBackoff
			}
		case acked > 0:
			errWait = wi.cfg.RetryBackoff
		default:
			errWait = wi.cfg.RetryBackoff
			sleep(ctx, wi.cfg.DrainInterval)
		}
	}
}

const maxWebhookTextBytes = 64 << 10

// validateWebhookSignal mirrors the externally visible validation Core applies
// to NormalizedSignal, so malformed normalizer output is rejected before it is
// ever persisted. It intentionally lives in connector and has no Core import.
func validateWebhookSignal(s contract.NormalizedSignal) error {
	if s.SchemaVersion != contract.SchemaVersion {
		return fmt.Errorf("schemaVersion %d unsupported", s.SchemaVersion)
	}
	if s.EnvelopeType != contract.EnvelopeNormalizedSignal {
		return fmt.Errorf("envelopeType must be %s", contract.EnvelopeNormalizedSignal)
	}
	if s.ConnectionID == "" || s.SourceEventID == "" {
		return errors.New("connectionId and sourceEventId are required")
	}
	if !s.SignalKind.Valid() {
		return fmt.Errorf("signalKind %q is not in the closed set", s.SignalKind)
	}
	if s.ExternalRef.Kind == "" || s.ExternalRef.ID == "" {
		return errors.New("externalRef.kind and externalRef.id are required")
	}
	if _, err := time.Parse(time.RFC3339, s.OccurredAt); err != nil {
		return fmt.Errorf("occurredAt must be RFC3339: %w", err)
	}
	if s.ReceivedAt != "" {
		if _, err := time.Parse(time.RFC3339, s.ReceivedAt); err != nil {
			return fmt.Errorf("receivedAt must be RFC3339: %w", err)
		}
	}
	if len(s.UntrustedPayload.Body) > maxWebhookTextBytes {
		return fmt.Errorf("untrustedPayload.body exceeds %d bytes", maxWebhookTextBytes)
	}
	if len(s.UntrustedPayload.Title) > maxWebhookTextBytes {
		return fmt.Errorf("untrustedPayload.title exceeds %d bytes", maxWebhookTextBytes)
	}
	return nil
}
