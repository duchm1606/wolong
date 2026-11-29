package contract

// Milestone 7: the Scout Ambiguity Funnel. A Scout (read-only, lease epoch 0)
// or a Builder (write-scoped, lease epoch >= 1) that meets an ambiguity either
// records an internal technical assumption and carries on, or asks a human one
// structured question. Both vocabularies are shared by Core, the runner and the
// Operator API, so they live here and depend on nothing.

// Assumption statuses.
const (
	AssumptionOpen   = "open"
	AssumptionClosed = "closed"
)

// Assumption is a recorded internal technical assumption. JSON field names are
// the normative ViewDoc v1 shape of details.<taskId>.recordedAssumptions:
// [{"id":"asm_...","text":"...","status":"open"}].
type Assumption struct {
	ID     string `json:"id"`
	Text   string `json:"text"`
	Status string `json:"status"`
}

// AssumptionInput is a seat's request to record one assumption. LeaseEpoch is
// 0 for a read-only Scout result and the task's exact lease epoch for a
// Builder. DedupKey is the caller's idempotency key, unique per (task, epoch):
// replaying a call with the same key returns the first record.
type AssumptionInput struct {
	TaskID     string `json:"taskId"`
	LeaseEpoch int    `json:"leaseEpoch"`
	DedupKey   string `json:"dedupKey"`
	Text       string `json:"text"`
}

// HostDecisionInput is a seat's request to open one structured needs_decision
// packet. The authority tier and purpose are never taken from the caller: Core
// forces them to routine and generic. LeaseEpoch and DedupKey mean what they
// mean on AssumptionInput.
type HostDecisionInput struct {
	TaskID          string   `json:"taskId"`
	LeaseEpoch      int      `json:"leaseEpoch"`
	DedupKey        string   `json:"dedupKey"`
	Summary         string   `json:"summary"`
	Evidence        []string `json:"evidence"`
	Choices         []Choice `json:"choices"`
	DefaultChoiceID string   `json:"defaultChoiceId"`
	CostOfWaiting   string   `json:"costOfWaiting"`
}

// MaxHostDecisionBatch bounds how many questions one HostDecisionBatch may
// carry. It is a bound on the request, not the cap on open decisions: Core opens
// at most as many as the task's cap of open seat decisions leaves room for and
// reports (and raises an alert for) the rest as Overflow.
const MaxHostDecisionBatch = 10

// HostDecisionBatch is one seat run's independent value gaps, opened together:
// one structured decision per gap, in ONE park episode. Core opens every new one
// in a single transaction (all of them, up to the cap, or none), so a second
// question is never refused because the first one already parked the task. Each
// item keeps its own DedupKey (a replay of the batch opens nothing twice); an
// item's TaskID and LeaseEpoch, when set, must match the batch's.
type HostDecisionBatch struct {
	TaskID     string              `json:"taskId"`
	LeaseEpoch int                 `json:"leaseEpoch"`
	Decisions  []HostDecisionInput `json:"decisions"`
	// Dropped counts the questions the seat asked beyond MaxHostDecisionBatch that
	// the request could not carry. It only adds to the overflow Core reports.
	Dropped int `json:"dropped,omitempty"`
}

// HostDecisionBatchResponse answers a HostDecisionBatch. Decisions has one entry
// per item that was opened (Status "open") or replayed (its current status), in
// request order; Overflow counts the questions that were NOT opened because the
// task's cap of open seat decisions was reached (plus the batch's Dropped). An
// overflow is never silent: Core raises a decision_overflow alert for it.
type HostDecisionBatchResponse struct {
	Decisions []HostDecisionResponse `json:"decisions"`
	Overflow  int                    `json:"overflow,omitempty"`
	// Cap is the most seat decisions a task may hold open at once.
	Cap int `json:"cap"`
}
