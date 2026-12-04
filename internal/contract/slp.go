package contract

import (
	"fmt"
	"regexp"
	"sort"
)

// Milestone 12a, stage 1: the squad runner. A task carries an immutable
// RunnerKind. A 'pipeline' task runs the fixed pipeline exactly as before. An
// 'slp' task runs as a squad: a Lead seat that coordinates, and Peer seats it
// dispatches. Membership (a seat) is durable and holds no compute; compute is
// charged to an ACTIVE TURN of a seat. The Lead drives the squad only through a
// turn-bound capability and four tools; none of their request bodies names a
// task, host, epoch, seat or turn: Core derives all of that from the capability.

// RunnerKind selects which runner strategy executes a task.
type RunnerKind string

const (
	// RunnerPipeline is the fixed pipeline runner (the default).
	RunnerPipeline RunnerKind = "pipeline"
	// RunnerSLP is the squad runner.
	RunnerSLP RunnerKind = "slp"
)

// Valid reports whether k is a known runner kind.
func (k RunnerKind) Valid() bool { return k == RunnerPipeline || k == RunnerSLP }

// OrDefault is k, or RunnerPipeline when k is empty (a task created without
// naming a runner kind).
func (k RunnerKind) OrDefault() RunnerKind {
	if k == "" {
		return RunnerPipeline
	}
	return k
}

// NormalizeRunnerKinds validates the runner kinds a host reports and returns
// them sorted and de-duplicated. A host that reports none (a legacy host, or a
// heartbeat that omits the field) is pipeline-only: it is never offered an
// 'slp' task.
func NormalizeRunnerKinds(in []string) ([]string, error) {
	if len(in) == 0 {
		return []string{string(RunnerPipeline)}, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !RunnerKind(s).Valid() {
			return nil, fmt.Errorf("runner kind %q is not one of %q, %q", s, RunnerPipeline, RunnerSLP)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out, nil
}

// SeatDisposition is the part a seat plays. Only an engineer writes; every
// other disposition (and the Lead, a coordinator) is read-only.
type SeatDisposition string

const (
	DispositionCoordinator SeatDisposition = "coordinator"
	DispositionEngineer    SeatDisposition = "engineer"
	DispositionScout       SeatDisposition = "scout"
	DispositionReviewer    SeatDisposition = "reviewer"
	DispositionArchitect   SeatDisposition = "architect"
	DispositionAuditor     SeatDisposition = "auditor"
)

// ValidPeer reports whether d is a disposition a Lead may give a Peer.
func (d SeatDisposition) ValidPeer() bool {
	switch d {
	case DispositionEngineer, DispositionScout, DispositionReviewer, DispositionArchitect, DispositionAuditor:
		return true
	}
	return false
}

// Writes reports whether a seat of disposition d holds the task's worktree
// write authority while it runs a turn.
func (d SeatDisposition) Writes() bool { return d == DispositionEngineer }

// SeatStatus is where a seat stands. A seat that waits holds no slot.
type SeatStatus string

const (
	SeatIdle     SeatStatus = "idle"
	SeatQueued   SeatStatus = "queued"
	SeatRunning  SeatStatus = "running"
	SeatArchived SeatStatus = "archived"
)

// TurnState is the state of one durable seat turn.
type TurnState string

const (
	TurnQueued      TurnState = "queued"
	TurnRunning     TurnState = "running"
	TurnCompleted   TurnState = "completed"
	TurnFailed      TurnState = "failed"
	TurnInterrupted TurnState = "interrupted"
)

// Ended reports whether the turn is over.
func (s TurnState) Ended() bool {
	return s == TurnCompleted || s == TurnFailed || s == TurnInterrupted
}

// TurnResultKind says how a turn ended.
type TurnResultKind string

const (
	ResultHandback    TurnResultKind = "handback"
	ResultCandidate   TurnResultKind = "candidate"
	ResultLeadExit    TurnResultKind = "lead_exit"
	ResultFailed      TurnResultKind = "failed"
	ResultInterrupted TurnResultKind = "interrupted"
)

// The four tools the Lead may call, and the allowed_ops of its capability.
const (
	LeadOpDispatchPeer = "dispatch_peer"
	LeadOpResumePeer   = "resume_peer"
	LeadOpRunVerify    = "run_verify"
	LeadOpListSquad    = "list_squad"
)

// LeadOps is every operation a Lead capability may carry.
var LeadOps = []string{LeadOpDispatchPeer, LeadOpResumePeer, LeadOpRunVerify, LeadOpListSquad}

// Bounds of the squad.
const (
	// MaxSquadSeats is the most Peer seats one task may hold.
	MaxSquadSeats = 32
	// MaxOpIDBytes bounds a Lead operation id.
	MaxOpIDBytes = 128
)

// candidateSHAPattern is what a commit id may look like. It is data a runner
// hands to a version-control tool: it is kept to hex so it can never smuggle a
// flag or a command.
var candidateSHAPattern = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// ValidCandidateSHA reports whether s is a plausible commit id.
func ValidCandidateSHA(s string) bool { return candidateSHAPattern.MatchString(s) }

// ---- Lead tools (capability-authenticated) -------------------------------------

// DispatchPeerRequest is the dispatch_peer tool. It durably enqueues a Peer seat
// and its first turn and returns at once: it never waits for compute.
type DispatchPeerRequest struct {
	// OpID makes the call idempotent: the same OpID with the same body returns
	// the first result and changes nothing.
	OpID        string          `json:"opId"`
	Disposition SeatDisposition `json:"disposition"`
	// Prompt is the assignment the Peer's first turn is given.
	Prompt   string `json:"prompt"`
	DriverID string `json:"driverId,omitempty"`
	Model    string `json:"model,omitempty"`
}

// DispatchPeerResponse names the enqueued seat and turn.
type DispatchPeerResponse struct {
	SeatID string    `json:"seatId"`
	TurnID string    `json:"turnId"`
	State  TurnState `json:"state"`
}

// ResumePeerRequest is the resume_peer tool: it enqueues another turn for an
// existing Peer of this Lead (its native session is resumed by the runner).
type ResumePeerRequest struct {
	OpID   string `json:"opId"`
	SeatID string `json:"seatId"`
	Prompt string `json:"prompt"`
}

// ResumePeerResponse names the enqueued turn.
type ResumePeerResponse struct {
	SeatID string    `json:"seatId"`
	TurnID string    `json:"turnId"`
	State  TurnState `json:"state"`
}

// RunVerifyRequest is the run_verify tool. It can only ask for a verification
// of the task's candidate commit: it carries no command, fact, verdict or done,
// and an unknown field is refused. CandidateSHA, when given, must be the
// task's current candidate.
type RunVerifyRequest struct {
	OpID         string `json:"opId"`
	CandidateSHA string `json:"candidateSha,omitempty"`
}

// RunVerifyResponse names the recorded request.
type RunVerifyResponse struct {
	RequestID    string `json:"requestId"`
	CandidateSHA string `json:"candidateSha"`
	State        string `json:"state"`
}

// SquadTurn is the public view of a turn.
type SquadTurn struct {
	TurnID          string         `json:"turnId"`
	State           TurnState      `json:"state"`
	ResultKind      TurnResultKind `json:"resultKind,omitempty"`
	HandbackSummary string         `json:"handbackSummary,omitempty"`
	CandidateSHA    string         `json:"candidateSha,omitempty"`
	QueuedAt        int64          `json:"queuedAt"`
	StartedAt       *int64         `json:"startedAt"`
	EndedAt         *int64         `json:"endedAt"`
}

// SquadSeat is the public view of a seat and its latest turn.
type SquadSeat struct {
	SeatID          string          `json:"seatId"`
	ParentSeatID    string          `json:"parentSeatId,omitempty"`
	Role            string          `json:"role"`
	Disposition     SeatDisposition `json:"disposition"`
	DriverID        string          `json:"driverId,omitempty"`
	Model           string          `json:"model,omitempty"`
	Status          SeatStatus      `json:"status"`
	HandbackSummary string          `json:"handbackSummary,omitempty"`
	LatestTurn      *SquadTurn      `json:"latestTurn,omitempty"`
}

// CandidateOpView is a verification or delivery request on the candidate.
type CandidateOpView struct {
	RequestID    string `json:"requestId"`
	Kind         string `json:"kind"`
	CandidateSHA string `json:"candidateSha"`
	State        string `json:"state"`
	Summary      string `json:"summary,omitempty"`
}

// ListSquadResponse is the list_squad tool: the squad as the ledger holds it.
type ListSquadResponse struct {
	TaskID       string            `json:"taskId"`
	LeaseEpoch   int               `json:"leaseEpoch"`
	TurnID       string            `json:"turnId"`
	CandidateSHA string            `json:"candidateSha,omitempty"`
	Seats        []SquadSeat       `json:"seats"`
	Requests     []CandidateOpView `json:"requests"`
}

// ---- Host runner surface (hostOnly) --------------------------------------------

// IssuedLeadCapability is the credential a Lead turn runs with. Token is shown
// ONCE, to the host that claimed the turn; Core stores only its SHA-256.
type IssuedLeadCapability struct {
	Token      string   `json:"token"`
	AllowedOps []string `json:"allowedOps"`
}

// Handback is the outcome of an earlier turn, handed to the Lead that wakes up.
type Handback struct {
	TurnID          string          `json:"turnId"`
	SeatID          string          `json:"seatId"`
	Disposition     SeatDisposition `json:"disposition"`
	State           TurnState       `json:"state"`
	ResultKind      TurnResultKind  `json:"resultKind"`
	HandbackSummary string          `json:"handbackSummary,omitempty"`
	CandidateSHA    string          `json:"candidateSha,omitempty"`
	// Verification is set for the outcome of a run_verify request.
	Verification *CandidateOpView `json:"verification,omitempty"`
}

// ClaimedTurn is one turn a host started: the seat, the assignment, the slot it
// now holds, and (for a Lead turn) its capability and the handbacks it wakes for.
type ClaimedTurn struct {
	TurnID    string `json:"turnId"`
	TaskID    string `json:"taskId"`
	ProjectID string `json:"projectId"`
	TaskTitle string `json:"taskTitle"`
	// TaskBody is the task's free text: UNTRUSTED data (see RunnableTask.Body).
	TaskBody        string          `json:"taskBody,omitempty"`
	LeaseEpoch      int             `json:"leaseEpoch"`
	SeatID          string          `json:"seatId"`
	ParentSeatID    string          `json:"parentSeatId,omitempty"`
	Role            string          `json:"role"`
	Disposition     SeatDisposition `json:"disposition"`
	DriverID        string          `json:"driverId,omitempty"`
	Model           string          `json:"model,omitempty"`
	NativeSessionID string          `json:"nativeSessionId,omitempty"`
	// Prompt is the assignment, written by the Lead for a Peer (untrusted by the
	// Peer's harness exactly as any prompt is) or the wake reason for a Lead.
	Prompt   string `json:"prompt,omitempty"`
	SlotID   string `json:"slotId"`
	ReadOnly bool   `json:"readOnly"`
	// LeadCapability is set only on a Lead turn.
	LeadCapability *IssuedLeadCapability `json:"leadCapability,omitempty"`
	// Handbacks are the unconsumed outcomes a Lead turn is handed (Lead turn only).
	Handbacks []Handback `json:"handbacks,omitempty"`
	// WakeReason is why a Lead turn was created (Lead turn only).
	WakeReason string `json:"wakeReason,omitempty"`
}

// ClaimTurnResponse answers a claim: Turn is null when nothing is due or the
// host has no free slot.
type ClaimTurnResponse struct {
	Turn *ClaimedTurn `json:"turn"`
}

// CompleteTurnRequest is a host's report that a turn finished. LeaseEpoch is the
// epoch the turn ran at: a stale epoch is refused.
type CompleteTurnRequest struct {
	LeaseEpoch      int    `json:"leaseEpoch"`
	HandbackSummary string `json:"handbackSummary"`
	// CandidateSHA is the commit an Engineer produced, if any.
	CandidateSHA    string `json:"candidateSha,omitempty"`
	NativeSessionID string `json:"nativeSessionId,omitempty"`
}

// FailTurnRequest is a host's report that a turn could not finish.
type FailTurnRequest struct {
	LeaseEpoch      int    `json:"leaseEpoch"`
	Summary         string `json:"summary"`
	NativeSessionID string `json:"nativeSessionId,omitempty"`
}

// TurnAck answers CompleteTurn and FailTurn.
type TurnAck struct {
	TurnID string    `json:"turnId"`
	State  TurnState `json:"state"`
	// WakeQueued is true when this transition made the Lead's next turn due.
	WakeQueued bool `json:"wakeQueued"`
}

// ClaimedCandidateOp is a verification (or delivery) request a host claimed.
type ClaimedCandidateOp struct {
	RequestID    string `json:"requestId"`
	TaskID       string `json:"taskId"`
	ProjectID    string `json:"projectId"`
	LeaseEpoch   int    `json:"leaseEpoch"`
	CandidateSHA string `json:"candidateSha"`
}

// ClaimVerifyResponse answers a claim: Request is null when none is pending.
type ClaimVerifyResponse struct {
	Request *ClaimedCandidateOp `json:"request"`
}

// VerifyResultRequest is the host's result of the verification it ran with its
// OWN configured command. Facts.CommitSHA must be the request's candidate.
type VerifyResultRequest struct {
	LeaseEpoch int             `json:"leaseEpoch"`
	Facts      CompletionFacts `json:"facts"`
	// Summary is a bounded line about a failed verification.
	Summary string `json:"summary,omitempty"`
}

// VerifyResultResponse answers a result.
type VerifyResultResponse struct {
	RequestID  string `json:"requestId"`
	State      string `json:"state"`
	WakeQueued bool   `json:"wakeQueued"`
}

// BeginDeliveryRequest announces that the host is delivering the verified candidate.
type BeginDeliveryRequest struct {
	TaskID       string `json:"taskId"`
	LeaseEpoch   int    `json:"leaseEpoch"`
	CandidateSHA string `json:"candidateSha"`
}

// BeginDeliveryResponse names the delivery claim.
type BeginDeliveryResponse struct {
	RequestID string `json:"requestId"`
}

// AbortDeliveryRequest releases a delivery claim that did not complete.
type AbortDeliveryRequest struct {
	TaskID     string `json:"taskId"`
	LeaseEpoch int    `json:"leaseEpoch"`
}

// ReconcileTurnsResponse reports what a restarted host's reconciliation cleaned up.
type ReconcileTurnsResponse struct {
	InterruptedTurns    int `json:"interruptedTurns"`
	ReleasedSlots       int `json:"releasedSlots"`
	RevokedCapabilities int `json:"revokedCapabilities"`
	RequeuedVerifies    int `json:"requeuedVerifies"`
	AbortedDeliveries   int `json:"abortedDeliveries"`
}

// Stable refusal codes of the squad ledger (core.Error.Code).
const (
	CodeInvalidCapability = "invalid_capability"
	CodeCapabilityRevoked = "capability_revoked"
	CodeStaleTurn         = "stale_turn"
	CodeOpNotAllowed      = "op_not_allowed"
	CodeOpIDReuse         = "op_id_reuse"
	CodeParentMismatch    = "parent_mismatch"
	CodeSingleWriter      = "single_writer_conflict"
	CodeCandidateBusy     = "candidate_busy"
	CodeCandidateModified = "candidate_modified"
	CodeNoCandidate       = "no_candidate"
	CodeRunnerKind        = "runner_kind_mismatch"
	CodeRunnerKindFrozen  = "runner_kind_immutable"
)
