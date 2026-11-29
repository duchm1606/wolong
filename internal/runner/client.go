package runner

import (
	"context"
	"errors"
	"strings"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/harness"
)

// CoreClient is everything a host's runner asks of Core, as the host sees it:
// bound to ONE host (the one the runner provides compute for), speaking only the
// contract's wire vocabulary. The runner never learns whether the other end is
// the in-process engine of a single-host daemon (internal/runner/inproc) or Core
// across a network (HTTPClient): both fence every call on what this host owns or
// runs, and both fail with a *contract.CoreError a caller can match on Kind and
// Code. internal/runner imports neither Core, the ledger nor the API server
// (enforced by TestBoundaryImports).
type CoreClient interface {
	// Heartbeat is the host's liveness: it advertises the harnesses and
	// capabilities the host can enforce and the write leases it believes it holds.
	Heartbeat(ctx context.Context, hb contract.HostHeartbeat) (contract.HostHeartbeatAck, error)
	// ConfirmHostStopped tells Core this host stopped every process of a task at a lease epoch.
	ConfirmHostStopped(ctx context.Context, sc contract.StopConfirmation) error
	// ReportCheckpoint records where a task's resumable state lives.
	ReportCheckpoint(ctx context.Context, rep contract.CheckpointReport) (checkpointID string, err error)

	// ListRunnableTasks is the work this host may start or continue.
	ListRunnableTasks(ctx context.Context) ([]contract.RunnableTask, error)
	// ListPlacedSeats are the active read-only seats Core placed on this host.
	ListPlacedSeats(ctx context.Context) ([]contract.PlacedSeat, error)
	// DispatchReadOnlySeat asks Core for a read-only seat on any capable host.
	DispatchReadOnlySeat(ctx context.Context, req contract.SeatDispatchRequest) (contract.SeatSlot, error)
	// ReleaseSeat frees a seat's slot (a no-op when it is already free).
	ReleaseSeat(ctx context.Context, slotID string) error
	// ReleaseTaskSeat frees the active read-only seat (task, seat) wherever it was
	// placed, for a home host that does not know its slot id (a no-op when free).
	ReleaseTaskSeat(ctx context.Context, taskID, seatID string) error
	// ReleaseReadOnlySlots frees every read-only slot this host still holds and counts them.
	ReleaseReadOnlySlots(ctx context.Context) (int, error)
	// AdmitSeat applies the Harness Enforcement Ceiling and the write gate to a seat.
	AdmitSeat(ctx context.Context, taskID, driverID string, a harness.Authority) error
	// AcquireLeadSlot gives a task's Lead its compute back at an exact lease epoch.
	AcquireLeadSlot(ctx context.Context, leaseEpoch int, taskID string) error
	// RecordSeatActivity writes one curated progress line of a seat.
	RecordSeatActivity(ctx context.Context, taskID, seatID, kind, summary string) error

	// RecordCompletionFacts records what the runner observed of a builder's work.
	RecordCompletionFacts(ctx context.Context, leaseEpoch int, taskID string, f contract.CompletionFacts) (contract.BlastRadiusEvaluation, error)
	// RecordCycleFailure records one failed builder cycle.
	RecordCycleFailure(ctx context.Context, req contract.CycleFailureRequest) (contract.CycleFailureResponse, error)
	// EscalateExhaustedRetries parks a task whose builder exhausted its retries.
	EscalateExhaustedRetries(ctx context.Context, req contract.EscalationRequest) (decisionID string, err error)
	// CompleteTask asks Core to accept the task.
	CompleteTask(ctx context.Context, leaseEpoch int, taskID string) error
	// CompleteTaskDelivered is CompleteTask that also tells Core where the accepted
	// commit was delivered (req.Delivery); the delivery never decides acceptance.
	CompleteTaskDelivered(ctx context.Context, req contract.CompleteTaskRequest) error
	// EscalateBlocked parks a task its host cannot move forward for a reason that
	// is not a defect in the work (an unreachable reviewer, a harness that will
	// not start) as a blocked escalation, with the concise error excerpt a human
	// decides on. It never opens a needs_decision.
	EscalateBlocked(ctx context.Context, req contract.EscalateBlockedRequest) (decisionID string, err error)
	// RecordSeatUsage reports what one seat run of this host consumed. It is
	// idempotent on req.DedupKey: a repeat is recorded as a Duplicate, not an error.
	RecordSeatUsage(ctx context.Context, req contract.RecordSeatUsageRequest) (contract.RecordSeatUsageResponse, error)

	// RecordReviewVerdict records the verdict of the read-only seat this host holds.
	RecordReviewVerdict(ctx context.Context, req contract.ReviewVerdictRequest) error
	// ListReviewVerdicts is what the ledger holds for one commit at one lease epoch
	// (readable by the task's home host only).
	ListReviewVerdicts(ctx context.Context, taskID string, leaseEpoch int, commitSHA string) ([]contract.ReviewRecord, error)

	// RecordAssumption records an assumption a seat made instead of asking a human.
	RecordAssumption(ctx context.Context, in contract.AssumptionInput) (contract.Assumption, error)
	// OpenHostDecision opens one structured question a seat asks a human.
	OpenHostDecision(ctx context.Context, in contract.HostDecisionInput) (contract.HostDecisionResponse, error)
	// OpenHostDecisions opens the independent questions of one seat run together,
	// atomically and in one park episode, up to the task's cap of open seat
	// decisions; the rest is reported as Overflow (and alerted on by Core).
	OpenHostDecisions(ctx context.Context, in contract.HostDecisionBatch) (contract.HostDecisionBatchResponse, error)

	// EffectiveRouting and EffectivePolicy are the configuration in force.
	EffectiveRouting(ctx context.Context) (contract.RoutingConfig, error)
	EffectivePolicy(ctx context.Context) (contract.PolicyConfig, error)
}

// coreErr is the structured Core failure inside err, if any.
func coreErr(err error) *contract.CoreError {
	var ce *contract.CoreError
	if errors.As(err, &ce) {
		return ce
	}
	return nil
}

// fenced reports whether Core refused a write because this runner no longer
// holds the task: the lease fence (stale epoch, wrong host, stop, freeze, pause,
// archive: every fence_* code), no write authority, or a finished task. Other
// conflicts (a seat that is already placed, an unmet floor, no capacity, a
// superseded commit) are retryable and go through the cool-down instead, so they
// can never be written to the ledger on every tick.
func fenced(err error) bool {
	ce := coreErr(err)
	if ce == nil || ce.Kind != contract.ErrConflict && ce.Kind != contract.ErrDenied {
		return false
	}
	switch ce.Code {
	case "task_done", "no_write_authority", "task_not_live", "task_purged":
		return true
	}
	return strings.HasPrefix(ce.Code, "fence_")
}

func noCapacity(err error) bool {
	ce := coreErr(err)
	return ce != nil && ce.Kind == contract.ErrConflict && (ce.Code == contract.WaitHostQuotaExhausted || ce.Code == contract.CodeNoCapableHost)
}

// seatAlreadyPlaced is Core's answer to a dispatch of a seat that still holds a
// slot: the seat is running (or placed) somewhere already.
func seatAlreadyPlaced(err error) bool {
	ce := coreErr(err)
	return ce != nil && ce.Kind == contract.ErrConflict && ce.Code == "seat_already_placed"
}
