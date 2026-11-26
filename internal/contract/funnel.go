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
