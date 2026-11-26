package connector

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/duchoang/wolong/internal/contract"
)

// Defaults of a Worker.
const (
	DefaultPollInterval   = time.Second
	DefaultClaimTTL       = time.Minute
	DefaultAttemptTimeout = 20 * time.Second
	maxErrorBackoff       = 30 * time.Second
)

// WorkerConfig configures the worker of one connection.
type WorkerConfig struct {
	ConnectionID string
	Client       *Client
	Adapter      Adapter
	// ClaimOwner names this worker on the claims it holds; default "worker:<connectionId>".
	ClaimOwner string
	// ClaimTTL is how long a claimed intent stays leased to this worker. A
	// worker that never reports a receipt (it crashed) is surfaced by Core as
	// delivery_uncertain once the lease runs out. Must exceed AttemptTimeout.
	ClaimTTL time.Duration
	// AttemptTimeout bounds one adapter call; exceeding it is delivery_uncertain.
	AttemptTimeout time.Duration
	// PollInterval is the idle wait between claim polls.
	PollInterval time.Duration
	// Now is the clock for rate limiting and the breaker; default time.Now.
	Now func() time.Time
	// Logf receives operational messages; default discards.
	Logf func(format string, args ...any)
}

// Worker delivers the outbound intents of exactly one connection. All of its
// state (token bucket, circuit breaker, pause) is its own, so a connection that
// is rate limited or failing slows only itself. A Worker is driven by one
// goroutine (Run) or by sequential RunOnce calls.
type Worker struct {
	cfg WorkerConfig

	conn          ConnectionConfig
	bucket        *bucket
	breaker       *breaker
	pausedUntil   time.Time
	reported      contract.ConnectionHealth
	haveReported  bool
	configuredYet bool
	// cursor is the inbound poll position of a Poller adapter; in memory only.
	cursor string
}

// NewWorker validates cfg and builds a Worker.
func NewWorker(cfg WorkerConfig) (*Worker, error) {
	if cfg.ConnectionID == "" || cfg.Client == nil || cfg.Adapter == nil {
		return nil, errors.New("connector: a worker needs a connectionId, a Client and an Adapter")
	}
	if cfg.ClaimOwner == "" {
		cfg.ClaimOwner = "worker:" + cfg.ConnectionID
	}
	if cfg.ClaimTTL <= 0 {
		cfg.ClaimTTL = DefaultClaimTTL
	}
	if cfg.AttemptTimeout <= 0 {
		// Unset: the default, kept safely inside a short lease so the attempt
		// always times out (and reports) before Core's lease expiry would.
		cfg.AttemptTimeout = min(DefaultAttemptTimeout, cfg.ClaimTTL/10*9)
	}
	if cfg.AttemptTimeout <= 0 || cfg.ClaimTTL <= cfg.AttemptTimeout {
		// A claim that outlives its attempt is the invariant that lets a live
		// worker's own timeout, not Core's lease expiry, end a stuck attempt.
		return nil, fmt.Errorf("connector: ClaimTTL (%s) must exceed AttemptTimeout (%s)", cfg.ClaimTTL, cfg.AttemptTimeout)
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = DefaultPollInterval
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	return &Worker{cfg: cfg}, nil
}

// ConnectionID is the connection this worker serves.
func (w *Worker) ConnectionID() string { return w.cfg.ConnectionID }

// Health is the circuit state this worker currently holds.
func (w *Worker) Health() contract.ConnectionHealth {
	if w.breaker == nil {
		return contract.ConnectionHealth{CircuitState: contract.CircuitClosed}
	}
	return w.breaker.health()
}

// Run polls until ctx ends. A cancelled ctx abandons any in-flight attempt
// without a receipt, exactly like a crash: Core's lease expiry turns it into
// delivery_uncertain and the intent is retried.
func (w *Worker) Run(ctx context.Context) {
	errWait := w.cfg.PollInterval
	for ctx.Err() == nil {
		worked, err := w.RunOnce(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			w.cfg.Logf("connection %s: %v (retrying in %s)", w.cfg.ConnectionID, err, errWait)
			sleep(ctx, errWait)
			if errWait *= 2; errWait > maxErrorBackoff {
				errWait = maxErrorBackoff
			}
		case worked:
			errWait = w.cfg.PollInterval
		default:
			errWait = w.cfg.PollInterval
			sleep(ctx, w.cfg.PollInterval)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// applyConfig adopts the connection settings Core reports. Breaker and bucket
// state survive a config refresh; only their bounds change.
func (w *Worker) applyConfig(cfg ConnectionConfig) {
	w.conn = cfg
	now := w.cfg.Now()
	if !w.configuredYet {
		// Resume the breaker Core last heard of: a restarted worker must honor an
		// open circuit's cooldown rather than reset to closed and hammer the
		// platform (and report a closed state it has not earned).
		w.bucket, w.breaker = newBucket(cfg.RateLimit, now), newBreaker(cfg.CircuitBreaker)
		w.breaker.restore(cfg.Health, cfg.CircuitChangedAt)
		w.reported, w.haveReported, w.configuredYet = w.breaker.health(), true, true
		return
	}
	w.bucket.configure(cfg.RateLimit)
	w.breaker.cfg = cfg.CircuitBreaker
}

// syncHealth reports the local breaker state to Core when it differs from what
// Core last heard. A failed report is retried on the next call.
func (w *Worker) syncHealth(ctx context.Context) {
	h := w.breaker.health()
	if w.haveReported && h == w.reported {
		return
	}
	if err := w.cfg.Client.ReportHealth(ctx, w.cfg.ConnectionID, h); err != nil {
		if ctx.Err() == nil {
			w.cfg.Logf("connection %s: report health: %v", w.cfg.ConnectionID, err)
		}
		return
	}
	w.reported, w.haveReported = h, true
}

// RunOnce does at most one unit of work: refresh the connection settings,
// poll an inbound Poller adapter (when the connection is enabled), then, if the
// connection is enabled, not paused, its breaker admits an attempt and its rate
// limit has a token, claim one intent and deliver it. It reports whether
// anything was handled: an intent, or at least one inbound signal. Claims are
// taken one at a time so a lease is never held for an intent the worker is not
// about to attempt. The inbound step never returns an error and is bounded by
// the attempt timeout, so a failing or slow platform poll cannot starve
// outbound delivery.
func (w *Worker) RunOnce(ctx context.Context) (bool, error) {
	cfg, err := w.cfg.Client.Config(ctx, w.cfg.ConnectionID)
	if err != nil {
		return false, fmt.Errorf("fetch connection config: %w", err)
	}
	w.applyConfig(cfg)
	now := w.cfg.Now()
	admitted := cfg.Enabled && !now.Before(w.pausedUntil) && w.breaker.allow(now)
	w.syncHealth(ctx) // reports open -> half_open as soon as the cooldown ends
	forwarded := 0
	if cfg.Enabled {
		forwarded = w.pollInbound(ctx)
	}
	if !admitted || !w.bucket.available(now) {
		return forwarded > 0, nil
	}
	intents, err := w.cfg.Client.Claim(ctx, w.cfg.ConnectionID, w.cfg.ClaimOwner, 1, w.cfg.ClaimTTL)
	if err != nil {
		return forwarded > 0, fmt.Errorf("claim: %w", err)
	}
	if len(intents) == 0 {
		return forwarded > 0, nil
	}
	w.bucket.take(now)
	w.handle(ctx, intents[0])
	w.syncHealth(ctx)
	return true, nil
}

// pollInbound polls a Poller adapter once and forwards what it returned to
// Core. It returns how many signals of a fully forwarded batch Core took
// (accepted or definitively refused); 0 after any failure. Any failure is logged and leaves the cursor where it was, so the
// next RunOnce polls the same range again (Core dedups the replay). A
// non-Poller adapter is skipped.
func (w *Worker) pollInbound(ctx context.Context) (forwarded int) {
	p, ok := w.cfg.Adapter.(Poller)
	if !ok {
		return 0
	}
	defer func() {
		if r := recover(); r != nil {
			w.cfg.Logf("connection %s: inbound poll panic: %v", w.cfg.ConnectionID, r)
			forwarded = 0
		}
	}()
	pctx, cancel := context.WithTimeout(ctx, w.cfg.AttemptTimeout)
	defer cancel()
	sigs, next, err := p.Poll(pctx, w.cursor)
	if err != nil {
		if ctx.Err() == nil {
			w.cfg.Logf("connection %s: inbound poll: %v", w.cfg.ConnectionID, err)
		}
		return 0
	}
	for _, sig := range sigs {
		if err := w.cfg.Client.PostSignal(ctx, sig); err != nil {
			if ctx.Err() != nil {
				return 0
			}
			if retryableIngress(err) {
				w.cfg.Logf("connection %s: forward signal %s: %v (will poll again from the same cursor)", w.cfg.ConnectionID, sig.SourceEventID, err)
				// The cursor stays, so the batch is re-polled and Core dedups the
				// replay. Report no progress: a replay of signals Core already holds
				// must not make Run skip its idle wait and hammer a failing Core.
				return 0
			}
			// Core understood and refused this signal; repeating cannot help and
			// it must not wedge every signal behind it.
			w.cfg.Logf("connection %s: signal %s refused by Core, skipping: %v", w.cfg.ConnectionID, sig.SourceEventID, err)
		}
		forwarded++
	}
	w.cursor = next
	return forwarded
}

// retryableIngress reports whether a failed PostSignal may succeed later:
// transport failures, 5xx, and the 4xx statuses that describe the caller's
// standing (401, 403) or load (408, 429) rather than the signal itself.
func retryableIngress(err error) bool {
	var he *HTTPError
	if !errors.As(err, &he) {
		return true
	}
	switch he.Status {
	case 401, 403, 408, 429:
		return true
	}
	return he.Status >= 500
}

// attemptResult is what one intent's delivery produced.
type attemptResult struct {
	DeliveryOutcome
	// touched is false when no call reached the platform, so the breaker learns nothing.
	touched bool
	// retriesStopped marks a delivery_uncertain the worker will not retry blindly
	// (CONNECTOR-CONTRACT.md section 5.2.2); it is reported so Core parks the intent.
	retriesStopped bool
}

func (w *Worker) handle(ctx context.Context, intent contract.OutboundIntent) {
	key := intent.DeliveryKey()
	started := w.cfg.Now().UTC()
	var res attemptResult
	switch intent.IntentType() {
	case contract.IntentDecisionDelivery:
		res = w.deliverDecision(ctx, *intent.DecisionDelivery)
	case contract.IntentExternalWriteback:
		res = w.deliverWriteback(ctx, *intent.ExternalWriteback)
	default:
		res = attemptResult{DeliveryOutcome: DeliveryOutcome{Status: contract.DeliveryPermanentError, Error: "unknown outbound intent"}}
	}
	if ctx.Err() != nil {
		return // shutting down mid-attempt: no receipt, as after a crash
	}
	switch res.Status {
	case contract.DeliveryDelivered:
		if res.touched {
			w.breaker.success()
		}
	case contract.DeliveryRetryableError, contract.DeliveryUncertain:
		if res.touched {
			w.breaker.failure(w.cfg.Now(), res.Error)
		}
	}
	if res.RetryAfter > 0 {
		w.pausedUntil = w.cfg.Now().Add(res.RetryAfter)
	}
	w.postReceipt(ctx, key, started, res)
}

func (w *Worker) deliverDecision(ctx context.Context, d contract.DecisionDelivery) attemptResult {
	if !hasString(w.cfg.Adapter.Manifest().Outbound, contract.IntentDecisionDelivery) {
		return unsupported("decision delivery")
	}
	// At-least-once: a retry (isRetry, same deliveryKey) is simply sent again.
	// Core closes a decision once, so a duplicate prompt is safe and a drop is not.
	return w.call(ctx, func(c context.Context) (DeliveryOutcome, error) { return w.cfg.Adapter.DeliverDecision(c, d) })
}

// deliverWriteback applies CONNECTOR-CONTRACT.md section 5.2.2 to an
// ExternalWriteback. A first attempt is just sent. A retry follows a failed or
// unknown earlier attempt, so it is sent again only when the action is
// idempotent, or when a reconcile query confirms the earlier attempt did not
// land; a reconcile that finds it landed completes the delivery without
// re-sending. Anything else stops blind retries and reports delivery_uncertain.
func (w *Worker) deliverWriteback(ctx context.Context, wb contract.ExternalWriteback) attemptResult {
	m := w.cfg.Adapter.Manifest()
	if !hasString(m.Outbound, contract.IntentExternalWriteback) || !hasAction(m.WritebackActions, wb.Action) {
		return unsupported("writeback action " + string(wb.Action))
	}
	if wb.IsRetry && !m.Idempotent(wb.Action) {
		if !m.Reconcilable(wb.Action) {
			return attemptResult{retriesStopped: true, DeliveryOutcome: DeliveryOutcome{Status: contract.DeliveryUncertain,
				Error: fmt.Sprintf("retry of %s refused: the action is neither idempotent nor reconcilable, so the earlier attempt may have landed; inspect and reconcile upstream", wb.Action)}}
		}
		var rr ReconcileResult
		r := w.call(ctx, func(c context.Context) (DeliveryOutcome, error) {
			var err error
			rr, err = w.cfg.Adapter.Reconcile(c, wb.DeliveryKey)
			return DeliveryOutcome{Status: contract.DeliveryDelivered}, err
		})
		if r.Status != contract.DeliveryDelivered {
			r.Error = "reconcile before retry failed: " + r.Error
			return r
		}
		if rr.Landed {
			return attemptResult{touched: true, DeliveryOutcome: DeliveryOutcome{Status: contract.DeliveryDelivered,
				ExternalMessageID: rr.ExternalMessageID, ExternalThreadID: rr.ExternalThreadID}}
		}
	}
	return w.call(ctx, func(c context.Context) (DeliveryOutcome, error) { return w.cfg.Adapter.Writeback(c, wb) })
}

func unsupported(what string) attemptResult {
	return attemptResult{DeliveryOutcome: DeliveryOutcome{Status: contract.DeliveryPermanentError, Error: "connector does not support " + what}}
}

func hasString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// call runs one adapter call under the attempt timeout and a panic guard, so a
// misbehaving adapter degrades its own connection and never the process. An
// error, a panic, a timeout or an invalid status is delivery_uncertain: the
// platform may have acted.
func (w *Worker) call(ctx context.Context, fn func(context.Context) (DeliveryOutcome, error)) (res attemptResult) {
	res.touched = true
	defer func() {
		if p := recover(); p != nil {
			res.DeliveryOutcome = DeliveryOutcome{Status: contract.DeliveryUncertain, Error: fmt.Sprintf("adapter panic: %v", p)}
		}
	}()
	actx, cancel := context.WithTimeout(ctx, w.cfg.AttemptTimeout)
	defer cancel()
	out, err := fn(actx)
	switch {
	case err != nil && errors.Is(actx.Err(), context.DeadlineExceeded) && ctx.Err() == nil:
		out = DeliveryOutcome{Status: contract.DeliveryUncertain, Error: fmt.Sprintf("attempt timed out after %s: %v", w.cfg.AttemptTimeout, err)}
	case err != nil:
		out = DeliveryOutcome{Status: contract.DeliveryUncertain, Error: err.Error()}
	case !out.Status.Valid():
		out = DeliveryOutcome{Status: contract.DeliveryUncertain, Error: fmt.Sprintf("adapter returned invalid status %q", out.Status)}
	}
	if out.Status != contract.DeliveryDelivered && out.Error == "" {
		out.Error = string(out.Status)
	}
	res.DeliveryOutcome = out
	return res
}

// postReceipt records the attempt with Core, retrying transport failures and
// 5xx answers a few times. A receipt that cannot be delivered is left to Core's
// lease expiry (delivery_uncertain), which is the safe direction.
func (w *Worker) postReceipt(ctx context.Context, key string, attempted time.Time, res attemptResult) {
	out := res.DeliveryOutcome
	rec := contract.DeliveryReceipt{
		SchemaVersion: contract.SchemaVersion, DeliveryKey: key, ConnectionID: w.cfg.ConnectionID, Status: out.Status,
		ExternalMessageID: out.ExternalMessageID, ExternalThreadID: out.ExternalThreadID,
		AttemptedAt: attempted.Format(time.RFC3339Nano), RetriesStopped: res.retriesStopped,
	}
	if out.Status != contract.DeliveryDelivered {
		msg := out.Error
		rec.Error = &msg
	}
	var err error
	for try := 0; try < 3; try++ {
		if try > 0 {
			sleep(ctx, time.Duration(try)*100*time.Millisecond)
		}
		if ctx.Err() != nil {
			return
		}
		if err = w.cfg.Client.PostReceipt(ctx, rec); err == nil {
			return
		}
		var he *HTTPError
		if errors.As(err, &he) && he.Status < 500 {
			break // Core understood and refused; repeating cannot help
		}
	}
	w.cfg.Logf("connection %s: receipt for %s (%s) not recorded: %v", w.cfg.ConnectionID, key, out.Status, err)
}
