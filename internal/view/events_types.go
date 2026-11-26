package view

// EventViewChanged is the SSE event name of GET /v1/view/events.
const EventViewChanged = "view_changed"

// ViewChangedEvent is the lightweight invalidation signal pushed on
// GET /v1/view/events. It carries no view data: a client that sees a
// SnapshotEtag it does not hold refreshes with GET /v1/view.
type ViewChangedEvent struct {
	Version int `json:"version"`
	// SnapshotEtag is the etag a fresh GET /v1/view would return for the
	// subscriber's principal at Seq.
	SnapshotEtag string `json:"snapshotEtag"`
	// Seq is a monotonically increasing change counter (the ledger sequence the
	// notification was raised at); a client may use it as the SSE event id.
	Seq int64 `json:"seq"`
}
