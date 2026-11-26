// Package view computes the versioned, principal-scoped ViewDoc projection
// (docs/VIEW-PROJECTION.md). It is read-only: Build runs on a connection
// pinned to PRAGMA query_only=ON, so any write fails mechanically.
// allowedActions on every row is a UI hint at generatedAt, never a permit;
// Core re-validates on every write.
package view

import "github.com/duchoang/wolong/internal/contract"

// Version is the ViewDoc schema version (ViewVersion).
const Version = 1

// Doc is ViewDoc v1.
type Doc struct {
	Version       int                   `json:"version"`
	GeneratedAt   int64                 `json:"generatedAt"`
	SnapshotEtag  string                `json:"snapshotEtag"`
	Principal     Principal             `json:"principal"`
	Summary       Summary               `json:"summary"`
	Tabs          []Tab                 `json:"tabs"`
	Board         Board                 `json:"board"`
	DecisionInbox []InboxItem           `json:"decisionInbox"`
	Hosts         []Host                `json:"hosts"`
	Connections   []Connection          `json:"connections"`
	Alerts        []Alert               `json:"alerts"`
	Details       map[string]TaskDetail `json:"details"`
}

// Principal is the authenticated caller the view is scoped to.
type Principal struct {
	PrincipalID   string   `json:"principalId"`
	PrincipalKind string   `json:"principalKind"`
	Roles         []string `json:"roles"`
	ProjectScopes []string `json:"projectScopes"`
}

// Summary holds headline counts.
type Summary struct {
	TasksActive         int `json:"tasksActive"`
	TasksParked         int `json:"tasksParked"`
	TasksArchivedRecent int `json:"tasksArchivedRecent"`
	OpenDecisions       int `json:"openDecisions"`
	OpenBlockers        int `json:"openBlockers"`
	DeliveryUncertain   int `json:"deliveryUncertainCount"`
	HostsOnline         int `json:"hostsOnline"`
	HostsDegraded       int `json:"hostsDegraded"`
	SlotsUsed           int `json:"slotsUsed"`
	SlotsCapacity       int `json:"slotsCapacity"`
}

// Tab is one filter tab.
type Tab struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

// Board is the status board.
type Board struct {
	Columns []Column `json:"columns"`
	Rows    []Row    `json:"rows"`
}

// Column is one board column.
type Column struct {
	Status string `json:"status"`
	Label  string `json:"label"`
}

// ExternalRef is the external object of a row.
type ExternalRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	URL  string `json:"url,omitempty"`
}

// Row is one task. TopologyShape is the shape the task's blast-radius
// evaluation requires and EvidenceFloor the shape its floor demands; both, and
// EvidenceFloorStatus, stay empty until completion facts were evaluated.
type Row struct {
	TaskID              string      `json:"taskId"`
	ProjectID           string      `json:"projectId"`
	ExternalRef         ExternalRef `json:"externalRef"`
	Title               string      `json:"title"`
	Status              string      `json:"status"`
	LifecycleTier       string      `json:"lifecycleTier"`
	TopologyShape       string      `json:"topologyShape,omitempty"`
	EvidenceFloor       string      `json:"evidenceFloor,omitempty"`
	EvidenceFloorStatus string      `json:"evidenceFloorStatus,omitempty"`
	HomeHostID          string      `json:"homeHostId,omitempty"`
	WriteAuthority      bool        `json:"writeAuthority"`
	LeaseEpoch          int         `json:"leaseEpoch"`
	StopState           *string     `json:"stopState"`
	WaitingReason       string      `json:"waitingReason,omitempty"`
	WaitDeadlineAt      *int64      `json:"waitDeadlineAt"`
	UpdatedAt           int64       `json:"updatedAt"`
	AllowedActions      []string    `json:"allowedActions"`
}

// Choice is one structured option.
type Choice struct {
	ChoiceID string `json:"choiceId"`
	Label    string `json:"label"`
}

// PendingAmendment is untrusted free text recorded against the current revision.
type PendingAmendment struct {
	AmendmentID   string `json:"amendmentId"`
	PrincipalID   string `json:"principalId,omitempty"`
	UntrustedText string `json:"untrustedText"`
	At            int64  `json:"at"`
}

// InboxItem is one open decision.
type InboxItem struct {
	DecisionID        string             `json:"decisionId"`
	DecisionRevision  int                `json:"decisionRevision"`
	TaskID            string             `json:"taskId"`
	ProjectID         string             `json:"projectId"`
	EscalationKind    string             `json:"escalationKind"`
	AuthorityTier     string             `json:"authorityTier"`
	Status            string             `json:"status"`
	PrimaryChannel    string             `json:"primaryChannel"`
	DeliveryStatus    string             `json:"deliveryStatus"`
	Summary           string             `json:"summary"`
	Evidence          []string           `json:"evidence"`
	Choices           []Choice           `json:"choices"`
	DefaultChoiceID   string             `json:"defaultChoiceId,omitempty"`
	CostOfWaiting     string             `json:"costOfWaiting,omitempty"`
	PendingAmendments []PendingAmendment `json:"pendingAmendments"`
	CreatedAt         int64              `json:"createdAt"`
	ExpiresAt         *int64             `json:"expiresAt"`
	AllowedActions    []string           `json:"allowedActions"`
}

// Host is a registered execution host.
type Host struct {
	HostID          string   `json:"hostId"`
	Label           string   `json:"label"`
	Status          string   `json:"status"`
	LastHeartbeatAt int64    `json:"lastHeartbeatAt"`
	Harnesses       []string `json:"harnesses"`
	QuotaUsed       int      `json:"quotaUsed"`
	QuotaLimit      int      `json:"quotaLimit"`
	OpenTasksCount  int      `json:"openTasksCount"`
	OpenTasksLimit  int      `json:"openTasksLimit"`
	AllowedActions  []string `json:"allowedActions"`
}

// Connection is one connection binding's health.
type Connection struct {
	ConnectionID  string `json:"connectionId"`
	ConnectorType string `json:"connectorType"`
	ProjectID     string `json:"projectId"`
	Status        string `json:"status"`
	// CircuitState is the breaker state the connection's worker last reported:
	// closed, open or half_open. Open and half_open make Status "degraded".
	CircuitState      string   `json:"circuitState"`
	QueueDepth        int      `json:"queueDepth"`
	DeliveryUncertain int      `json:"deliveryUncertainCount"`
	LastError         string   `json:"lastError,omitempty"`
	AllowedActions    []string `json:"allowedActions"`
}

// Alert is a visible alert.
type Alert struct {
	AlertID   string `json:"alertId"`
	Severity  string `json:"severity"`
	Kind      string `json:"kind"`
	SubjectID string `json:"subjectId"`
	Message   string `json:"message"`
	CreatedAt int64  `json:"createdAt"`
}

// Event is a ledger event.
type Event struct {
	Seq     int64  `json:"seq"`
	At      int64  `json:"at"`
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
}

// TaskDetail is the per-task drill-down. RecordedAssumptions is
// [{"id","text","status"}] per docs/VIEW-PROJECTION.md, oldest first; text is
// untrusted seat output.
type TaskDetail struct {
	ActiveSeats         []string              `json:"activeSeats"`
	RecordedAssumptions []contract.Assumption `json:"recordedAssumptions"`
	RecentEvents        []Event               `json:"recentEvents"`
}
