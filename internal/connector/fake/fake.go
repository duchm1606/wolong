// Package fake is a local, in-memory connector Adapter for tests and isolated
// runs. It makes no network call and needs no credential. Every delivery
// outcome a real platform can produce is scriptable: delivered, 429 with
// Retry-After, retryable and permanent errors, an unknown outcome (timeout), an
// attempt that never answers (a worker killed mid-attempt), a panic, and
// reconcile answers.
package fake

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/duchoang/wolong/internal/connector"
	"github.com/duchoang/wolong/internal/contract"
)

// Behavior is what one delivery attempt does.
type Behavior struct {
	kind       string
	message    string
	retryAfter time.Duration
	landed     bool
}

// Delivered answers delivered. id "" lets the adapter mint "fake_msg_<n>".
func Delivered(id string) Behavior { return Behavior{kind: "delivered", message: id} }

// Retryable answers retryable_error (a definite "did not land").
func Retryable(msg string) Behavior { return Behavior{kind: "retryable_error", message: msg} }

// RateLimited answers retryable_error carrying an upstream Retry-After (HTTP 429).
func RateLimited(retryAfter time.Duration) Behavior {
	return Behavior{kind: "retryable_error", message: "429 Too Many Requests", retryAfter: retryAfter}
}

// Permanent answers permanent_error.
func Permanent(msg string) Behavior { return Behavior{kind: "permanent_error", message: msg} }

// Uncertain answers delivery_uncertain outright.
func Uncertain(msg string) Behavior { return Behavior{kind: "delivery_uncertain", message: msg} }

// Timeout fails the call with an error, so the outcome is unknown. The
// platform did NOT act.
func Timeout() Behavior { return Behavior{kind: "timeout", message: "upstream timeout"} }

// TimeoutAfterLanding fails the call with an error although the platform DID
// act: the response was lost. Reconcile then reports it landed.
func TimeoutAfterLanding() Behavior {
	return Behavior{kind: "timeout", message: "upstream timeout (response lost)", landed: true}
}

// Hang never answers: the call blocks until its context ends, as an attempt
// does when the worker is killed. Pair it with cancelling the worker context.
func Hang() Behavior { return Behavior{kind: "hang"} }

// Panic makes the adapter panic.
func Panic() Behavior { return Behavior{kind: "panic"} }

// Call is one recorded call into the adapter.
type Call struct {
	Kind        string // "decision", "writeback" or "reconcile"
	DeliveryKey string
	Action      contract.WritebackAction // writebacks only
	IsRetry     bool
	Behavior    string
	// Headline and ExternalRefID are what a writeback asked the platform to render and target.
	Headline      string
	ExternalRefID string
}

type reconcileAnswer struct {
	res connector.ReconcileResult
	err error
}

// Adapter is the programmable adapter. It is safe for concurrent use.
type Adapter struct {
	mu        sync.Mutex
	manifest  connector.Manifest
	def       Behavior
	seq       []Behavior            // global script: consumed in order, the last one repeats
	byKey     map[string][]Behavior // per-deliveryKey scripts, consumed first
	calls     []Call
	landed    map[string]connector.ReconcileResult // what the "platform" holds, by deliveryKey
	answers   map[string]reconcileAnswer
	nextMsgID int
	hung      chan string
}

// New builds an adapter that delivers everything and declares every action,
// with upsert_status_card and update_message idempotent and post_comment
// reconcilable.
func New() *Adapter {
	return &Adapter{
		manifest: connector.Manifest{
			CapabilityManifest: contract.CapabilityManifest{
				SchemaVersion: contract.SchemaVersion, ConnectorType: "fake",
				Inbound:          []string{contract.EnvelopeNormalizedSignal, contract.EnvelopeDecisionReply, contract.EnvelopeHumanChatTurn},
				Outbound:         []string{contract.IntentDecisionDelivery, contract.IntentExternalWriteback},
				WritebackActions: append([]contract.WritebackAction(nil), contract.WritebackActions...),
			},
			IdempotentActions:   []contract.WritebackAction{contract.ActionUpsertStatusCard, contract.ActionUpdateMessage},
			ReconcilableActions: []contract.WritebackAction{contract.ActionPostComment},
		},
		def:     Delivered(""),
		byKey:   map[string][]Behavior{},
		landed:  map[string]connector.ReconcileResult{},
		answers: map[string]reconcileAnswer{},
		hung:    make(chan string, 64),
	}
}

// FromScript builds an adapter whose attempts follow a comma-separated list of
// outcomes in order, the last one repeating: delivered, retryable_error,
// rate_limited, permanent_error, delivery_uncertain, timeout, hang, panic.
func FromScript(spec string) (*Adapter, error) {
	a := New()
	for _, name := range strings.Split(spec, ",") {
		b, err := parseBehavior(strings.TrimSpace(name))
		if err != nil {
			return nil, err
		}
		a.seq = append(a.seq, b)
	}
	return a, nil
}

func parseBehavior(name string) (Behavior, error) {
	switch name {
	case "delivered":
		return Delivered(""), nil
	case "retryable_error":
		return Retryable("scripted retryable error"), nil
	case "rate_limited":
		return RateLimited(2 * time.Second), nil
	case "permanent_error":
		return Permanent("scripted permanent error"), nil
	case "delivery_uncertain":
		return Uncertain("scripted uncertain outcome"), nil
	case "timeout":
		return Timeout(), nil
	case "hang":
		return Hang(), nil
	case "panic":
		return Panic(), nil
	}
	return Behavior{}, fmt.Errorf("fake: unknown scripted outcome %q (want delivered, retryable_error, rate_limited, permanent_error, delivery_uncertain, timeout, hang or panic)", name)
}

// SetManifest replaces the declared manifest.
func (a *Adapter) SetManifest(m connector.Manifest) { a.mu.Lock(); a.manifest = m; a.mu.Unlock() }

// SetDefault sets the behavior used when no script applies.
func (a *Adapter) SetDefault(b Behavior) { a.mu.Lock(); a.def = b; a.mu.Unlock() }

// Script queues behaviors for the attempts of one deliveryKey, consumed one per
// attempt before any global script or the default applies.
func (a *Adapter) Script(deliveryKey string, bs ...Behavior) {
	a.mu.Lock()
	a.byKey[deliveryKey] = append(a.byKey[deliveryKey], bs...)
	a.mu.Unlock()
}

// SetReconcile fixes the answer Reconcile gives for a deliveryKey.
func (a *Adapter) SetReconcile(deliveryKey string, res connector.ReconcileResult, err error) {
	a.mu.Lock()
	a.answers[deliveryKey] = reconcileAnswer{res, err}
	a.mu.Unlock()
}

// Hung announces the deliveryKey of every attempt that starts hanging.
func (a *Adapter) Hung() <-chan string { return a.hung }

// Calls returns a copy of the recorded calls.
func (a *Adapter) Calls() []Call {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]Call(nil), a.calls...)
}

// CallsFor returns the recorded calls of one kind for one deliveryKey.
func (a *Adapter) CallsFor(kind, deliveryKey string) []Call {
	var out []Call
	for _, c := range a.Calls() {
		if c.Kind == kind && c.DeliveryKey == deliveryKey {
			out = append(out, c)
		}
	}
	return out
}

// Landed returns what the fake platform holds for a deliveryKey.
func (a *Adapter) Landed(deliveryKey string) (connector.ReconcileResult, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, ok := a.landed[deliveryKey]
	return r, ok
}

// Manifest implements connector.Adapter.
func (a *Adapter) Manifest() connector.Manifest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.manifest
}

func (a *Adapter) pick(key string) Behavior {
	if q := a.byKey[key]; len(q) > 0 {
		a.byKey[key] = q[1:]
		return q[0]
	}
	if len(a.seq) > 0 {
		b := a.seq[0]
		if len(a.seq) > 1 {
			a.seq = a.seq[1:]
		}
		return b
	}
	return a.def
}

// attempt records the call, picks its behavior and plays it.
func (a *Adapter) attempt(ctx context.Context, c Call) (connector.DeliveryOutcome, error) {
	a.mu.Lock()
	b := a.pick(c.DeliveryKey)
	c.Behavior = b.kind
	a.calls = append(a.calls, c)
	id := b.message
	if b.kind == "delivered" && id == "" {
		a.nextMsgID++
		id = fmt.Sprintf("fake_msg_%d", a.nextMsgID)
	}
	if b.kind == "delivered" || b.landed {
		if b.landed {
			a.nextMsgID++
			id = fmt.Sprintf("fake_msg_%d", a.nextMsgID)
		}
		a.landed[c.DeliveryKey] = connector.ReconcileResult{Landed: true, ExternalMessageID: id}
	}
	a.mu.Unlock()

	switch b.kind {
	case "delivered":
		return connector.DeliveryOutcome{Status: contract.DeliveryDelivered, ExternalMessageID: id, ExternalThreadID: "fake_thread"}, nil
	case "retryable_error", "permanent_error", "delivery_uncertain":
		return connector.DeliveryOutcome{Status: contract.DeliveryStatus(b.kind), Error: b.message, RetryAfter: b.retryAfter}, nil
	case "timeout":
		return connector.DeliveryOutcome{}, errors.New(b.message)
	case "hang":
		select {
		case a.hung <- c.DeliveryKey:
		default:
		}
		<-ctx.Done()
		return connector.DeliveryOutcome{}, ctx.Err()
	case "panic":
		panic("fake adapter panic")
	}
	return connector.DeliveryOutcome{}, fmt.Errorf("fake: unhandled behavior %q", b.kind)
}

// DeliverDecision implements connector.Adapter.
func (a *Adapter) DeliverDecision(ctx context.Context, d contract.DecisionDelivery) (connector.DeliveryOutcome, error) {
	return a.attempt(ctx, Call{Kind: "decision", DeliveryKey: d.DeliveryKey, IsRetry: d.IsRetry})
}

// Writeback implements connector.Adapter.
func (a *Adapter) Writeback(ctx context.Context, w contract.ExternalWriteback) (connector.DeliveryOutcome, error) {
	return a.attempt(ctx, Call{Kind: "writeback", DeliveryKey: w.DeliveryKey, Action: w.Action, IsRetry: w.IsRetry,
		Headline: w.Payload.Headline, ExternalRefID: w.ExternalRef.ID})
}

// Reconcile implements connector.Adapter. Unless SetReconcile fixed the answer,
// it reports whether a previous attempt on this adapter actually landed.
func (a *Adapter) Reconcile(_ context.Context, deliveryKey string) (connector.ReconcileResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, Call{Kind: "reconcile", DeliveryKey: deliveryKey})
	if ans, ok := a.answers[deliveryKey]; ok {
		return ans.res, ans.err
	}
	return a.landed[deliveryKey], nil
}

// PollingAdapter is the fake Adapter that also implements connector.Poller. It
// is a separate type so every existing fake Adapter stays push-only.
type PollingAdapter struct {
	*Adapter
	pmu      sync.Mutex
	pending  []contract.NormalizedSignal // signals the "platform" holds, oldest first
	batch    int                         // max signals per Poll; 0 = all
	pollErrs []error                     // consumed one per Poll before it answers
	cursors  []string                    // the cursor each Poll was called with
}

// NewPolling builds a polling fake adapter over New().
func NewPolling() *PollingAdapter { return &PollingAdapter{Adapter: New()} }

// Enqueue adds signals to what the fake platform holds.
func (p *PollingAdapter) Enqueue(sigs ...contract.NormalizedSignal) {
	p.pmu.Lock()
	p.pending = append(p.pending, sigs...)
	p.pmu.Unlock()
}

// SetBatchSize caps how many signals one Poll returns (0 = all).
func (p *PollingAdapter) SetBatchSize(n int) { p.pmu.Lock(); p.batch = n; p.pmu.Unlock() }

// FailPolls makes the next len(errs) Polls fail with errs, in order.
func (p *PollingAdapter) FailPolls(errs ...error) {
	p.pmu.Lock()
	p.pollErrs = append(p.pollErrs, errs...)
	p.pmu.Unlock()
}

// PollCursors returns the cursor each Poll was called with.
func (p *PollingAdapter) PollCursors() []string {
	p.pmu.Lock()
	defer p.pmu.Unlock()
	return append([]string(nil), p.cursors...)
}

// Poll implements connector.Poller. The cursor is the count of signals already
// returned ("" = 0), so a Poll that repeats an old cursor sees the same signals.
func (p *PollingAdapter) Poll(_ context.Context, cursor string) ([]contract.NormalizedSignal, string, error) {
	p.pmu.Lock()
	defer p.pmu.Unlock()
	p.cursors = append(p.cursors, cursor)
	if len(p.pollErrs) > 0 {
		err := p.pollErrs[0]
		p.pollErrs = p.pollErrs[1:]
		return nil, cursor, err
	}
	from := 0
	if cursor != "" {
		if _, err := fmt.Sscanf(cursor, "%d", &from); err != nil || from < 0 || from > len(p.pending) {
			return nil, cursor, fmt.Errorf("fake: bad cursor %q", cursor)
		}
	}
	to := len(p.pending)
	if p.batch > 0 && from+p.batch < to {
		to = from + p.batch
	}
	return append([]contract.NormalizedSignal(nil), p.pending[from:to]...), fmt.Sprintf("%d", to), nil
}

var _ connector.Poller = (*PollingAdapter)(nil)
