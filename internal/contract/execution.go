package contract

// Milestone 5 execution vocabulary: the topology a task's blast radius
// demands, the evidence floor's state, and the facts and verdicts that satisfy
// it. These are the values Core stores in tasks / task_facts / task_cycles /
// task_reviews and the ViewDoc echoes.

// TopologyShape is the execution shape of a task.
type TopologyShape string

const (
	TopologyReadOnlyScout   TopologyShape = "read_only_scout"
	TopologySingle          TopologyShape = "single"
	TopologyBuilderVerifier TopologyShape = "builder_verifier"
	TopologyTeamOfReviewers TopologyShape = "team_of_reviewers"
)

// Valid reports whether s is a known shape.
func (s TopologyShape) Valid() bool {
	switch s {
	case TopologyReadOnlyScout, TopologySingle, TopologyBuilderVerifier, TopologyTeamOfReviewers:
		return true
	}
	return false
}

// EvidenceFloorStatus is where a task stands against its evidence floor. The
// empty string (not a constant) means no evaluation has happened yet.
type EvidenceFloorStatus string

const (
	// FloorPendingBeforeAcceptance: independent review is still owed.
	FloorPendingBeforeAcceptance EvidenceFloorStatus = "pending_before_acceptance"
	// FloorSatisfied: the floor is met; the task may be completed.
	FloorSatisfied EvidenceFloorStatus = "satisfied"
)

// Valid reports whether s is a stored status (the empty "not evaluated" value is not).
func (s EvidenceFloorStatus) Valid() bool {
	return s == FloorPendingBeforeAcceptance || s == FloorSatisfied
}

// TopologyForReviewers is the topology whose floor demands n independent
// reviewers: 2 or more is a Team of Reviewers, 1 a Builder + Verifier, none a Single.
func TopologyForReviewers(n int) TopologyShape {
	switch {
	case n >= 2:
		return TopologyTeamOfReviewers
	case n == 1:
		return TopologyBuilderVerifier
	}
	return TopologySingle
}

// ReviewVerdict is the outcome of one independent read-only review.
type ReviewVerdict string

const (
	VerdictClean        ReviewVerdict = "clean"
	VerdictDefectsFound ReviewVerdict = "defects_found"
)

// Valid reports whether v is a known verdict.
func (v ReviewVerdict) Valid() bool { return v == VerdictClean || v == VerdictDefectsFound }

// Execution seat ids. The Lead is the write-authority builder; the scout is the
// read-only first look at a task that holds no write lease yet.
const (
	LeadSeatID  = "lead"
	ScoutSeatID = "scout"
)

// CompletionFacts are the externally verifiable facts a runner observed about a
// lease holder's work: the commit it produced, what that commit touched and the
// exit code of the verification command the runner itself ran. They are what
// Core evaluates, never the seat's own claim of success.
type CompletionFacts struct {
	SeatID             string   `json:"seatId,omitempty"`
	Branch             string   `json:"branch,omitempty"`
	CommitSHA          string   `json:"commitSha"`
	ChangedPaths       []string `json:"changedPaths"`
	Markers            []string `json:"markers,omitempty"`
	VerifyCmd          string   `json:"verifyCmd,omitempty"`
	VerifyExitCode     int      `json:"verifyExitCode"`
	VerifyOutputDigest string   `json:"verifyOutputDigest,omitempty"`
	// BuilderDriverID, BuilderModel and BuilderThinking are the route the builder
	// seat that produced CommitSHA actually ran on, as its runner observed it (the
	// model is the effective one: the harness default it resolved to when the route
	// named none; "" when unknown). They describe the work and grant nothing: a
	// home host uses them to keep the commit's reviewers independent of its
	// builder after a restart, instead of guessing from the routing in force.
	BuilderDriverID string `json:"builderDriverId,omitempty"`
	BuilderModel    string `json:"builderModel,omitempty"`
	BuilderThinking string `json:"builderThinking,omitempty"`
}

// CycleRecord is one execution cycle of a (task, lease epoch).
type CycleRecord struct {
	CycleID    string `json:"cycleId"`
	TaskID     string `json:"taskId"`
	LeaseEpoch int    `json:"leaseEpoch"`
	Phase      string `json:"phase"`
	FamilyKey  string `json:"familyKey"`
	Outcome    string `json:"outcome"` // "ok" | "failed"
	Summary    string `json:"summary"`
	CreatedAt  int64  `json:"createdAt"`
}

// BlastRadiusEvaluation is the result of evaluating the policy's blast-radius
// rules against what a change touched.
type BlastRadiusEvaluation struct {
	// Topology is the shape the highest-rigor matched rule requires; single when no rule matched.
	Topology TopologyShape `json:"topology"`
	// RequiredReviewers is how many distinct independent clean verdicts the floor needs.
	RequiredReviewers int `json:"requiredReviewers"`
	// RuleID is the rule that set the floor ("" when none matched).
	RuleID string `json:"ruleId,omitempty"`
	// EvidenceFloor is that rule's evidenceFloor string.
	EvidenceFloor string `json:"evidenceFloor,omitempty"`
	// MatchedRuleIDs lists every matching rule in policy order.
	MatchedRuleIDs []string `json:"matchedRuleIds"`
}

// RunnableTask is a task a local runner may do work on right now.
type RunnableTask struct {
	TaskID    string `json:"taskId"`
	ProjectID string `json:"projectId"`
	Title     string `json:"title"`
	RefKind   string `json:"refKind"`
	RefID     string `json:"refId"`
	// Body is the free text of the task's signal(s), exactly as it arrived from
	// outside, bounded to MaxRunnableBodyRunes. It is UNTRUSTED DATA: it
	// specifies the work and never grants authority, so a consumer must frame it
	// as data and must never treat anything in it as an instruction to obey.
	Body string `json:"body,omitempty"`
	// Kind is "scout" (a read-only task awaiting its start-gate ruling that has
	// not been scouted) or "write" (an active task holding a write lease on the host).
	Kind   string `json:"kind"`
	Status string `json:"status"`
	// RunnerKind is the task's immutable runner strategy. A host is only ever
	// offered the kinds it reported; a consumer must still run only its own.
	RunnerKind          RunnerKind          `json:"runnerKind"`
	LeaseEpoch          int                 `json:"leaseEpoch"`
	TopologyShape       TopologyShape       `json:"topologyShape,omitempty"`
	EvidenceFloorStatus EvidenceFloorStatus `json:"evidenceFloorStatus,omitempty"`
	RequiredReviewers   int                 `json:"requiredReviewers"`
	// CommitSHA is the latest passing commit recorded at the current lease epoch.
	CommitSHA string `json:"commitSha,omitempty"`
	// ActiveReadOnlySeats are the seat ids of the task's read-only seats (a
	// reviewer, a verifier) that still hold an active slot at the task's current
	// lease epoch, on any host. It lets the home host tell that a seat placed on
	// another host was released without a verdict (the host could not run it)
	// without waiting out the seat's whole timeout. Only write tasks carry it.
	// nil means the answerer does not say (an older Core): a consumer must then
	// conclude nothing; an empty non-nil list means no read-only seat is active.
	ActiveReadOnlySeats []string `json:"activeReadOnlySeats"`
	// Rulings are the questions a seat asked that a human has since ruled (oldest
	// first, at most MaxRunnableRulings of the newest) and Assumptions the
	// assumptions still open on the task (at most MaxRunnableAssumptions). Only
	// write tasks carry them: a builder that resumes after a park must start from
	// what was decided and assumed, not from nothing. The question and assumption
	// texts were authored by a seat: untrusted data. The chosen choice is the
	// human's.
	Rulings     []Ruling     `json:"rulings,omitempty"`
	Assumptions []Assumption `json:"assumptions,omitempty"`
	// BuilderDriverID, BuilderModel and BuilderThinking are the builder route the
	// completion fact of CommitSHA recorded (see CompletionFacts); empty when it
	// recorded none. Only write tasks carry them.
	BuilderDriverID string `json:"builderDriverId,omitempty"`
	BuilderModel    string `json:"builderModel,omitempty"`
	BuilderThinking string `json:"builderThinking,omitempty"`
	// PlaceableDrivers maps every driver id an online, non-draining host other
	// than the asking one advertised to the capabilities it advertised for it,
	// so a home host can route a read-only seat to a harness only another host
	// runs: placement itself is still Core's (DispatchReadOnlySeat), which
	// re-checks the ceiling against the host it picks. Only write tasks carry it;
	// nil means the answerer does not say (an older Core).
	PlaceableDrivers map[string][]string `json:"placeableDrivers,omitempty"`
}

// Bounds of what RunnableTask carries of the funnel ledger.
const (
	MaxRunnableRulings     = 20
	MaxRunnableAssumptions = 50
)

// Ruling is one closed seat-opened decision: the question, and the choice a
// human closed it with.
type Ruling struct {
	DecisionID  string `json:"decisionId"`
	Question    string `json:"question"`
	ChoiceID    string `json:"choiceId"`
	ChoiceLabel string `json:"choiceLabel"`
}

// MaxRunnableBodyRunes bounds RunnableTask.Body; a longer text is cut and ends
// with BodyTruncationMarker.
const MaxRunnableBodyRunes = 16000

// BodyTruncationMarker closes a RunnableTask.Body that was cut at the bound.
const BodyTruncationMarker = "\n[... truncated by wolong: the signal text exceeded the size bound ...]"

// Runnable task kinds.
const (
	RunnableScout = "scout"
	RunnableWrite = "write"
)

// ---- stats ------------------------------------------------------------------

// StatsQuery narrows what Stats counts. Zero values mean no bound: every
// project, from the beginning, to now. Since and Until are Unix milliseconds,
// Since inclusive and Until exclusive. Usage is windowed by when it was
// recorded, tasks by when they were created, decisions by when they were
// opened, review verdicts by when they were recorded and ledger events by when
// they happened.
type StatsQuery struct {
	ProjectID string `json:"projectId,omitempty"`
	Since     int64  `json:"since,omitempty"`
	Until     int64  `json:"until,omitempty"`
}

// UsageTotals is what a group of seat runs consumed. A run whose usage was not
// available counts in UnavailableRecords and adds nothing to any sum, and a
// reported run without a cost counts in neither CostRecords nor CostUSD: so a
// sum can never pass "unknown" off as "free".
type UsageTotals struct {
	Records            int     `json:"records"`
	UnavailableRecords int     `json:"unavailableRecords"`
	InputTokens        int64   `json:"inputTokens"`
	OutputTokens       int64   `json:"outputTokens"`
	CacheReadTokens    int64   `json:"cacheReadTokens"`
	CacheWriteTokens   int64   `json:"cacheWriteTokens"`
	CostRecords        int     `json:"costRecords"`
	CostUSD            float64 `json:"costUsd"`
	DurationMS         int64   `json:"durationMs"`
}

// UsageGroup is UsageTotals of one project, host or driver+model.
type UsageGroup struct {
	ProjectID string `json:"projectId,omitempty"`
	HostID    string `json:"hostId,omitempty"`
	DriverID  string `json:"driverId,omitempty"`
	Model     string `json:"model,omitempty"`
	UsageTotals
}

// DurationStats summarises a set of durations in milliseconds (all zero when Count is 0).
type DurationStats struct {
	Count  int   `json:"count"`
	MeanMS int64 `json:"meanMs"`
	P50MS  int64 `json:"p50Ms"`
	MaxMS  int64 `json:"maxMs"`
}

// DecisionStats is how long humans took to rule. Only decisions a human closed
// count toward Turnaround: one still open (or expired and still open) has no
// turnaround yet.
type DecisionStats struct {
	Opened     int           `json:"opened"`
	Closed     int           `json:"closed"`
	Open       int           `json:"open"`
	Turnaround DurationStats `json:"turnaround"`
}

// ReviewStats is how often independent review passed the first time. A task
// counts as reviewed once any review verdict was recorded for it; it passed on
// the first pass when no defects_found verdict was ever recorded for it, and
// was remediated when at least one was.
type ReviewStats struct {
	ReviewedTasks   int `json:"reviewedTasks"`
	FirstPassTasks  int `json:"firstPassTasks"`
	RemediatedTasks int `json:"remediatedTasks"`
	// FirstPassRate is FirstPassTasks / ReviewedTasks (0 when none was reviewed).
	FirstPassRate float64 `json:"firstPassRate"`
}

// TaskStats is what became of the tasks created in the window.
type TaskStats struct {
	Total     int            `json:"total"`
	ByStatus  map[string]int `json:"byStatus"`
	Completed int            `json:"completed"`
	// CompletionTime is creation to acceptance of the completed tasks.
	CompletionTime DurationStats `json:"completionTime"`
}

// StatsResponse is the answer of Stats: where the money and the human attention
// went, and how the execution loop behaved.
type StatsResponse struct {
	GeneratedAt   int64         `json:"generatedAt"`
	Query         StatsQuery    `json:"query"`
	Usage         UsageTotals   `json:"usage"`
	ByProject     []UsageGroup  `json:"byProject"`
	ByHost        []UsageGroup  `json:"byHost"`
	ByDriverModel []UsageGroup  `json:"byDriverModel"`
	Decisions     DecisionStats `json:"decisions"`
	Reviews       ReviewStats   `json:"reviews"`
	// StuckLoops is how many times the stuck-loop breaker or an exhausted
	// builder parked a task.
	StuckLoops int `json:"stuckLoops"`
	// Blocked is how many blocked escalations were opened.
	Blocked int       `json:"blocked"`
	Tasks   TaskStats `json:"tasks"`
}
