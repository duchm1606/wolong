package contract

// Milestone 12: the Operator Seat Roster. A read of the seat ledger (seat_slots
// and what hangs off it) answering "which seats ran, where, on what, for how
// long, and what did each consume", plus each host's live capacity. It is a
// separate document from ViewDoc v1 so the view stays small and its ETag stable.

const (
	// SeatsStateActive, SeatsStateReleased and SeatsStateAll are the values of
	// SeatsQuery.State; the zero value means SeatsStateAll.
	SeatsStateActive   = "active"
	SeatsStateReleased = "released"
	SeatsStateAll      = "all"

	// SeatsDefaultLimit is the page size when SeatsQuery.Limit is zero and
	// SeatsMaxLimit the largest page a caller may ask for.
	SeatsDefaultLimit = 100
	SeatsMaxLimit     = 500
)

// SeatsQuery narrows the roster. Zero values mean no bound. Since is Unix
// milliseconds, inclusive, on a seat's start time. Cursor is the opaque
// NextCursor of the previous page.
type SeatsQuery struct {
	ProjectID string `json:"projectId,omitempty"`
	HostID    string `json:"hostId,omitempty"`
	TaskID    string `json:"taskId,omitempty"`
	State     string `json:"state,omitempty"`
	Since     int64  `json:"since,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	Cursor    string `json:"cursor,omitempty"`
}

// SeatUsage is what one seat consumed, as hosts reported it. A seat nobody
// reported on has no SeatUsage at all. Source "unavailable" carries no figures:
// they are absent, never zero. Source "reported" always carries the four token
// counts and their total (the sum of the four; 0 is a real zero); CostUSD is absent when any report
// behind the seat has no price, because an unknown price is not free.
type SeatUsage struct {
	Source           string   `json:"source"`
	InputTokens      *int64   `json:"inputTokens,omitempty"`
	OutputTokens     *int64   `json:"outputTokens,omitempty"`
	CacheReadTokens  *int64   `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens *int64   `json:"cacheWriteTokens,omitempty"`
	TotalTokens      *int64   `json:"totalTokens,omitempty"`
	CostUSD          *float64 `json:"costUsd,omitempty"`
}

// SeatRecord is one seat slot: a seat holding (or having held) compute on a host.
type SeatRecord struct {
	SlotID    string `json:"slotId"`
	TaskID    string `json:"taskId"`
	ProjectID string `json:"projectId"`
	HostID    string `json:"hostId"`
	SeatID    string `json:"seatId"`
	// Role is what the seat was for (lead, scout, verifier, reviewer, ...) where
	// the ledger knows it; empty when it does not.
	Role     string `json:"role"`
	DriverID string `json:"driverId"`
	Model    string `json:"model,omitempty"`
	ReadOnly bool   `json:"readOnly"`
	// State is "active" or "released".
	State      string `json:"state"`
	StartedAt  int64  `json:"startedAt"`
	ReleasedAt *int64 `json:"releasedAt,omitempty"`
	// DurationMS is how long the seat held its slot: to ReleasedAt when released,
	// to AsOf while it is active.
	DurationMS int64      `json:"durationMs"`
	Usage      *SeatUsage `json:"usage,omitempty"`
}

// SeatHost is one host's live capacity.
type SeatHost struct {
	HostID string `json:"hostId"`
	Label  string `json:"label"`
	// Status is the effective status: online, draining, partitioned or dead.
	Status   string `json:"status"`
	Draining bool   `json:"draining"`
	// QuotaUsed counts the host's active slots across every project.
	QuotaUsed  int `json:"quotaUsed"`
	QuotaLimit int `json:"quotaLimit"`
	// QuotaIdle is the room left for new seats: 0 unless the host is online and
	// not draining.
	QuotaIdle int `json:"quotaIdle"`
}

// SeatsResponse is the answer of Seats: seats newest first, then the hosts.
type SeatsResponse struct {
	AsOf  int64        `json:"asOf"`
	Seats []SeatRecord `json:"seats"`
	Hosts []SeatHost   `json:"hosts"`
	// NextCursor, when present, is passed back as the cursor to read the next page.
	NextCursor string `json:"nextCursor,omitempty"`
}
