// Package connector is the decoupled connector worker pool: one worker per
// connectionId that claims outbound intents from Core over HTTP, delivers them
// through a platform Adapter and reports a DeliveryReceipt for every attempt.
//
// It is a separate process boundary by construction. This package and every
// package below it import only internal/contract and the Go standard library;
// never internal/core or internal/store (enforced by TestBoundaryImports).
// The only way it reaches Core is the /v1/outbound/* HTTP API with a
// connection-bound connector token.
package connector

import (
	"context"
	"time"

	"github.com/duchoang/wolong/internal/contract"
)

// Manifest is what an Adapter declares about itself: the canonical
// CapabilityManifest plus the two retry-safety lists of CONNECTOR-CONTRACT.md
// section 2.1. The lists are not part of contract.CapabilityManifest (that
// package is frozen for this stage), so they live beside it here.
type Manifest struct {
	contract.CapabilityManifest
	// IdempotentActions are safe for automatic blind retry after a timeout or
	// crash: a repeated deliveryKey is an upsert upstream.
	IdempotentActions []contract.WritebackAction
	// ReconcilableActions can be checked upstream (Adapter.Reconcile) to learn
	// whether a prior attempt landed before it is retried.
	ReconcilableActions []contract.WritebackAction
}

func hasAction(list []contract.WritebackAction, a contract.WritebackAction) bool {
	for _, x := range list {
		if x == a {
			return true
		}
	}
	return false
}

// Idempotent reports whether a is listed in IdempotentActions.
func (m Manifest) Idempotent(a contract.WritebackAction) bool {
	return hasAction(m.IdempotentActions, a)
}

// Reconcilable reports whether a is listed in ReconcilableActions.
func (m Manifest) Reconcilable(a contract.WritebackAction) bool {
	return hasAction(m.ReconcilableActions, a)
}

// DeliveryOutcome is the result of one delivery attempt.
type DeliveryOutcome struct {
	// Status is one of the four DeliveryReceipt statuses.
	Status            contract.DeliveryStatus
	ExternalMessageID string
	ExternalThreadID  string
	// Error describes a non-delivered outcome.
	Error string
	// RetryAfter, set with retryable_error, is the upstream's requested pause
	// (HTTP 429 Retry-After). The worker stops claiming for that long, for this
	// connection only.
	RetryAfter time.Duration
}

// ReconcileResult is the answer to "did the earlier attempt land?".
type ReconcileResult struct {
	Landed            bool
	ExternalMessageID string
	ExternalThreadID  string
}

// Adapter is one platform's delivery side. An Adapter talks to the platform
// only; it never sees Core. A non-nil error from DeliverDecision or Writeback
// means the outcome is unknown (it may have landed) and is reported as
// delivery_uncertain. Return a DeliveryOutcome with a definite status whenever
// the platform gave a definite answer.
type Adapter interface {
	Manifest() Manifest
	DeliverDecision(ctx context.Context, d contract.DecisionDelivery) (DeliveryOutcome, error)
	Writeback(ctx context.Context, w contract.ExternalWriteback) (DeliveryOutcome, error)
	// Reconcile asks the platform whether the attempt identified by deliveryKey
	// landed. An error means that could not be established.
	Reconcile(ctx context.Context, deliveryKey string) (ReconcileResult, error)
}

// Poller is an optional Adapter capability: an adapter whose platform has no
// push (webhook) path implements it, and the Worker polls it for inbound
// signals on every RunOnce. Adapter itself is unchanged; an adapter that does
// not implement Poller is never polled.
//
// Poll returns the signals that appeared after cursor and the cursor to pass
// next time. The first call passes "". The cursor is opaque to the worker and
// held in memory only: a restarted worker polls from "" again, so an adapter
// must treat "" as "from the platform's current backlog" and rely on Core's
// (connectionId, sourceEventId) dedup for redelivery. The worker advances to
// the returned cursor only after every returned signal was accepted (or
// definitively refused) by Core, so delivery is at-least-once. Poll must
// honor ctx: it runs under the worker's attempt timeout.
type Poller interface {
	Poll(ctx context.Context, cursor string) ([]contract.NormalizedSignal, string, error)
}
