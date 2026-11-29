package contract

// Milestone 8: the wire vocabulary of the host surface, /v1/hosts/{hostId}/...
//
// A host (the runner of another machine) talks to Core over HTTP with a host
// credential bound to its hostId. Everything such a client needs to build
// requests, read answers and classify failures lives here, so it never has to
// import Core, the ledger or the API server.

// ErrorKind classifies a failure the way Core does. It is the "kind" of the
// error envelope every non-2xx answer carries.
type ErrorKind string

const (
	// ErrInvalid: the request is malformed (HTTP 400).
	ErrInvalid ErrorKind = "invalid"
	// ErrDenied: the credential, principal or ledger authority forbids it (403).
	ErrDenied ErrorKind = "denied"
	// ErrConflict: ledger state, fence or revision no longer matches (409).
	ErrConflict ErrorKind = "conflict"
	// ErrNotFound: the subject does not exist (404).
	ErrNotFound ErrorKind = "not_found"
	// ErrUnauthenticated: no or an unknown bearer token (401).
	ErrUnauthenticated ErrorKind = "unauthenticated"
	// ErrInternal: Core failed; nothing about the request is wrong (5xx).
	ErrInternal ErrorKind = "internal"
)

// CoreError is Core's structured failure as it travels: {kind, code, message}.
// Code is a stable machine string; Message is for people. It is an error so a
// client can return it as is and let callers match on Kind and Code.
type CoreError struct {
	Kind    ErrorKind `json:"kind"`
	Code    string    `json:"code"`
	Message string    `json:"message"`
}

func (e *CoreError) Error() string { return string(e.Kind) + ": " + e.Code + ": " + e.Message }

// ErrorEnvelope is the body of every non-2xx answer of the host surface.
type ErrorEnvelope struct {
	Error CoreError `json:"error"`
}

// Waiting reasons and refusal codes a host client branches on. Core's own
// constants alias these, so the two cannot drift.
const (
	// WaitHostQuotaExhausted: the host (or every capable host) has no free slot; retry later.
	WaitHostQuotaExhausted = "host_quota_exhausted"
	WaitNoHostAvailable    = "no_host_available"
	WaitHomeHostUnavail    = "home_host_unavailable"
	WaitHomeHostDraining   = "home_host_draining"
	WaitPaused             = "paused"
	WaitStopped            = "stopped"
	WaitStopRequested      = "stop_requested"
	WaitLeaseRevoked       = "lease_revoked"

	// CodeFactsRequired: the task has no passing verification fact at this epoch.
	CodeFactsRequired = "facts_required"
	// CodeEvidenceFloorUnsatisfied: independent review is still owed.
	CodeEvidenceFloorUnsatisfied = "evidence_floor_unsatisfied"
	// CodeNoCapableHost: no online, non-draining host can enforce a read-only seat for the driver.
	CodeNoCapableHost = "no_capable_host"
)

// RegisterHostRequest is an operator's registration of a remote host. The host
// starts with NO capabilities and is not placeable until its first
// authenticated heartbeat advertises them: a host's abilities are what it
// reports about itself, never something copied from the daemon's own harnesses.
type RegisterHostRequest struct {
	HostID         string `json:"hostId"`
	Label          string `json:"label"`
	QuotaLimit     int    `json:"quotaLimit"`
	OpenTasksLimit int    `json:"openTasksLimit"`
}

// RegisterHostResponse echoes the registered host. Status is partitioned until
// the host's first heartbeat: Core has never heard from it.
type RegisterHostResponse struct {
	HostID         string     `json:"hostId"`
	Status         HostStatus `json:"status"`
	QuotaLimit     int        `json:"quotaLimit"`
	OpenTasksLimit int        `json:"openTasksLimit"`
}

// RunnableTasksResponse answers GET /v1/hosts/{hostId}/runnable.
type RunnableTasksResponse struct {
	Tasks []RunnableTask `json:"tasks"`
}

// PlacedSeat is a read-only seat Core placed on a host, with everything the
// host needs to run it. Title and Body are the task's text: untrusted data that
// specifies the work and never grants authority (see RunnableTask.Body).
type PlacedSeat struct {
	SlotID    string `json:"slotId"`
	TaskID    string `json:"taskId"`
	ProjectID string `json:"projectId"`
	// HomeHostID is the host that owns the task's write lease ("" while it has none).
	HomeHostID string `json:"homeHostId,omitempty"`
	TaskTitle  string `json:"taskTitle"`
	TaskBody   string `json:"taskBody,omitempty"`
	RefKind    string `json:"refKind"`
	RefID      string `json:"refId"`

	SeatID      string `json:"seatId"`
	Role        string `json:"role,omitempty"`
	DriverID    string `json:"driver"`
	Model       string `json:"model,omitempty"`
	Thinking    string `json:"thinking,omitempty"`
	LeaseEpoch  int    `json:"leaseEpoch"`
	SnapshotRef string `json:"snapshotRef"`
	ReviewIndex int    `json:"reviewIndex,omitempty"`
	ReviewTotal int    `json:"reviewTotal,omitempty"`

	// Branch, ChangedFiles and BaseCommit describe the change under review: the
	// branch and changed paths come from the completion fact recorded for the
	// snapshot's commit, the base commit from the dispatch.
	Branch       string   `json:"branch,omitempty"`
	ChangedFiles []string `json:"changedFiles"`
	BaseCommit   string   `json:"baseCommit,omitempty"`

	// SeatTimeoutMS is the execution budget the dispatching host gave the seat, in
	// milliseconds (0: none given). The host that runs the seat runs it to the
	// minimum of this budget and its own cap.
	SeatTimeoutMS int64 `json:"seatTimeoutMs,omitempty"`

	// Rulings and Assumptions are what the task's ledger holds of the ambiguity
	// funnel: the effective human rulings on questions seats asked, and the
	// assumptions still open. Core fills them from its own ledger when it lists
	// the seat, never from anything the dispatching host sent, so a reviewer on
	// any host judges the change against the same rulings. The question, choice
	// label and assumption texts were authored by a seat: untrusted data; only the
	// chosen choice id is the human's.
	Rulings     []Ruling     `json:"rulings,omitempty"`
	Assumptions []Assumption `json:"assumptions,omitempty"`

	StartedAt int64 `json:"startedAt"`
}

// PlacedSeatsResponse answers GET /v1/hosts/{hostId}/seats.
type PlacedSeatsResponse struct {
	Seats []PlacedSeat `json:"seats"`
}

// ReleaseSeatsResponse answers POST /v1/hosts/{hostId}/seats/release-read-only.
// Released counts the read-only slots the host still held.
type ReleaseSeatsResponse struct {
	Released int `json:"released"`
}

// SeatAuthority is the authority a seat asks to run with, as the ceiling check
// sees it: only capabilities matter.
type SeatAuthority struct {
	ReadOnly      bool     `json:"readOnly"`
	WriteScope    []string `json:"writeScope,omitempty"`
	ToolAllowlist []string `json:"toolAllowlist,omitempty"`
}

// SeatAdmitRequest asks Core to admit a seat on the calling host.
type SeatAdmitRequest struct {
	TaskID    string        `json:"taskId"`
	DriverID  string        `json:"driverId"`
	Authority SeatAuthority `json:"authority"`
}

// SeatAdmitResponse answers a successful admission (a refusal is an error).
type SeatAdmitResponse struct {
	Admitted bool `json:"admitted"`
}

// LeadAcquireRequest asks for the Lead's compute back at an exact lease epoch.
type LeadAcquireRequest struct {
	TaskID     string `json:"taskId"`
	LeaseEpoch int    `json:"leaseEpoch"`
}

// AckResponse answers a write whose only result is that it was recorded.
type AckResponse struct {
	Recorded bool `json:"recorded"`
}

// SeatActivityRequest is one curated progress line of a running seat.
type SeatActivityRequest struct {
	TaskID  string `json:"taskId"`
	SeatID  string `json:"seatId"`
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
}

// CompletionFactsRequest records the facts of a lease holder's work.
type CompletionFactsRequest struct {
	TaskID     string          `json:"taskId"`
	LeaseEpoch int             `json:"leaseEpoch"`
	Facts      CompletionFacts `json:"facts"`
}

// CycleFailureRequest records one failed execution cycle.
type CycleFailureRequest struct {
	TaskID     string `json:"taskId"`
	LeaseEpoch int    `json:"leaseEpoch"`
	Phase      string `json:"phase"`
	FamilyKey  string `json:"familyKey"`
	Summary    string `json:"summary"`
}

// CycleFailureResponse reports whether the stuck-loop breaker tripped.
type CycleFailureResponse struct {
	Escalated  bool   `json:"escalated"`
	DecisionID string `json:"decisionId,omitempty"`
}

// EscalationRequest ends a builder that exhausted its retries.
type EscalationRequest struct {
	TaskID     string `json:"taskId"`
	LeaseEpoch int    `json:"leaseEpoch"`
	Attempts   int    `json:"attempts"`
	Summary    string `json:"summary"`
}

// EscalationResponse names the decision opened for the human.
type EscalationResponse struct {
	DecisionID string `json:"decisionId"`
}

// CompleteTaskRequest asks Core to accept a task as done.
type CompleteTaskRequest struct {
	TaskID     string `json:"taskId"`
	LeaseEpoch int    `json:"leaseEpoch"`
	// Delivery, when the runner delivered the accepted commit anywhere, says
	// where. It is a record for the ledger and the status card; it never decides
	// whether the task is accepted.
	Delivery *Delivery `json:"delivery,omitempty"`
}

// Delivery is what a runner did with the commit it is asking Core to accept.
// All four are the runner's own words and are bounded free text to Core.
type Delivery struct {
	// Mode is how the commit was delivered (for example "branch" or "none").
	Mode string `json:"mode"`
	// TargetBranch is the branch it was delivered to ("" when none).
	TargetBranch string `json:"targetBranch,omitempty"`
	// CommitSHA is the commit that was delivered.
	CommitSHA string `json:"commitSha,omitempty"`
	// Status is how the delivery ended (for example "delivered" or "failed").
	Status string `json:"status"`
}

// EscalateBlockedRequest parks a task whose host cannot make progress for a
// reason no human ruling on the work itself would change (an unreachable
// reviewer, a missing credential, a harness that will not start). It is the
// host-initiated blocked escalation: the lease holder says what failed and a
// human decides whether to retry or abort.
type EscalateBlockedRequest struct {
	TaskID     string `json:"taskId"`
	LeaseEpoch int    `json:"leaseEpoch"`
	// Summary says in a line what was blocked.
	Summary string `json:"summary"`
	// ErrorExcerpt is the concise error the host observed. Required: a task is
	// never parked blocked without the evidence a human needs to decide.
	ErrorExcerpt string `json:"errorExcerpt"`
}

// EscalateBlockedResponse names the blocked decision opened for the human.
type EscalateBlockedResponse struct {
	DecisionID string `json:"decisionId"`
}

// Where a seat usage figure came from.
const (
	// UsageReported: the harness said what the seat consumed.
	UsageReported = "reported"
	// UsageUnavailable: the harness did not say. Every figure is absent, never zero.
	UsageUnavailable = "unavailable"
)

// RecordSeatUsageRequest reports what one seat run consumed. It is append-only
// and idempotent on DedupKey: reporting the same run twice records it once.
type RecordSeatUsageRequest struct {
	TaskID     string `json:"taskId"`
	LeaseEpoch int    `json:"leaseEpoch"`
	SeatID     string `json:"seatId"`
	// Role, DriverID and Model describe the seat (Role is the routing role).
	Role     string `json:"role,omitempty"`
	DriverID string `json:"driverId,omitempty"`
	Model    string `json:"model,omitempty"`
	// DedupKey is the reporter's identity of this seat run. Required.
	DedupKey         string `json:"dedupKey"`
	InputTokens      int64  `json:"inputTokens"`
	OutputTokens     int64  `json:"outputTokens"`
	CacheReadTokens  int64  `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int64  `json:"cacheWriteTokens,omitempty"`
	// CostUSD is nil when the cost is unknown, which is not the same as 0.
	CostUSD *float64 `json:"costUsd"`
	// UsageSource is UsageReported or UsageUnavailable. Unavailable carries no
	// figures at all.
	UsageSource string `json:"usageSource"`
	DurationMS  int64  `json:"durationMs,omitempty"`
}

// RecordSeatUsageResponse says whether the report was new. A repeat of a
// DedupKey already recorded is not an error: Duplicate is true, nothing is written.
type RecordSeatUsageResponse struct {
	Recorded  bool `json:"recorded"`
	Duplicate bool `json:"duplicate,omitempty"`
}

// ReviewVerdictRequest is a reviewer host's verdict on one commit. Core accepts
// it only from the host that holds the active read-only seat (taskId, seatId)
// pinned to that commit at that lease epoch.
type ReviewVerdictRequest struct {
	TaskID     string        `json:"taskId"`
	LeaseEpoch int           `json:"leaseEpoch"`
	CommitSHA  string        `json:"commitSha"`
	SeatID     string        `json:"seatId"`
	DriverID   string        `json:"driverId"`
	Model      string        `json:"model"`
	Verdict    ReviewVerdict `json:"verdict"`
	Summary    string        `json:"summary"`
}

// ReviewRecord is one recorded verdict, as the ledger holds it.
type ReviewRecord struct {
	ReviewID   string        `json:"reviewId"`
	TaskID     string        `json:"taskId"`
	LeaseEpoch int           `json:"leaseEpoch"`
	CommitSHA  string        `json:"commitSha"`
	SeatID     string        `json:"seatId"`
	DriverID   string        `json:"driverId"`
	Model      string        `json:"model"`
	Verdict    ReviewVerdict `json:"verdict"`
	Summary    string        `json:"summary"`
	CreatedAt  int64         `json:"createdAt"`
}

// ReviewVerdictsResponse answers GET /v1/hosts/{hostId}/tasks/{taskId}/reviews.
type ReviewVerdictsResponse struct {
	Reviews []ReviewRecord `json:"reviews"`
}

// HostDecisionResponse names the decision a seat opened. Status is "open", or
// "closed" when a replay landed on a decision a human has already ruled.
type HostDecisionResponse struct {
	DecisionID string `json:"decisionId"`
	Revision   int    `json:"revision"`
	Status     string `json:"status"`
	// DedupKey echoes the request item's key in a batch answer, so the caller can
	// tell which of its questions each decision is ("" for a single open).
	DedupKey string `json:"dedupKey,omitempty"`
}
