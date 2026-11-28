package view

// TailVersion is the TailView schema version (docs/VIEW-PROJECTION.md section 5).
const TailVersion = 1

// TailAvailability says whether a seat's curated activity can be shown.
type TailAvailability string

const (
	TailAvailable           TailAvailability = "available"
	TailHostOffline         TailAvailability = "host_offline"
	TailArchivedSummaryOnly TailAvailability = "archived_summary_only"
	TailPurged              TailAvailability = "purged"
)

// Valid reports whether a is one of the four availabilities.
func (a TailAvailability) Valid() bool {
	switch a {
	case TailAvailable, TailHostOffline, TailArchivedSummaryOnly, TailPurged:
		return true
	}
	return false
}

// Kinds of TailLine the curated view documents. Kind is an open string: a
// consumer must render an unknown kind rather than drop the line.
const (
	TailKindFact           = "fact"
	TailKindDecisionOpened = "decision_opened"
	TailKindLifecycle      = "lifecycle"
	// TailKindOutput is a curated line of what a seat printed while it ran.
	TailKindOutput = "output"
)

// TailLine is one curated activity line.
type TailLine struct {
	// At is unix milliseconds.
	At   int64  `json:"at"`
	Kind string `json:"kind"`
	Text string `json:"text"`
	// Seq is the ledger event sequence the line was derived from, when it has
	// one. Optional and additive: a follower uses it to resume without
	// repeating lines. Absent (0) for lines with no ledger event.
	Seq int64 `json:"seq,omitempty"`
}

// TailView is the read-only, project-scoped curated seat activity
// (GET /v1/tasks/{taskId}/tail). It is never a raw transcript.
type TailView struct {
	Version       int              `json:"version"`
	TaskID        string           `json:"taskId"`
	SeatID        string           `json:"seatId"`
	HostID        string           `json:"hostId"`
	LifecycleTier string           `json:"lifecycleTier"`
	Availability  TailAvailability `json:"availability"`
	Lines         []TailLine       `json:"lines"`
}
