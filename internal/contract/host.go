package contract

import "context"

// StopState is the explicit, never-ambiguous state of a stop. A task with no
// stop requested carries no StopState at all (null on the wire). Only
// StopHostConfirmed is a statement about the remote process; StopLeaseRevoked
// is a ledger fact (authority revoked by a human) and never claims the process
// exited. No value is, or may be rendered as, "killed".
type StopState string

const (
	StopRequested     StopState = "stop_requested"
	StopHostConfirmed StopState = "host_confirmed_stopped"
	StopLeaseRevoked  StopState = "lease_revoked_unconfirmed"
)

// Valid reports whether s is one of the three stop states.
func (s StopState) Valid() bool {
	return s == StopRequested || s == StopHostConfirmed || s == StopLeaseRevoked
}

// LeaseEnded reports whether the stop state means the old lease epoch is dead
// and write authority may be reassigned at epoch+1.
func (s StopState) LeaseEnded() bool { return s == StopHostConfirmed || s == StopLeaseRevoked }

// HostStatus is the effective status of a host as displayed.
type HostStatus string

const (
	HostOnline      HostStatus = "online"
	HostDraining    HostStatus = "draining"
	HostPartitioned HostStatus = "partitioned"
	HostDead        HostStatus = "dead"
)

// Valid reports whether s is a known host status.
func (s HostStatus) Valid() bool {
	switch s {
	case HostOnline, HostDraining, HostPartitioned, HostDead:
		return true
	}
	return false
}

// EffectiveHostStatus derives the displayed host status from the stored status
// (online|partitioned|dead) and the drain flag: dead > partitioned > draining > online.
func EffectiveHostStatus(stored string, draining bool) HostStatus {
	switch stored {
	case "dead":
		return HostDead
	case "partitioned":
		return HostPartitioned
	}
	if draining {
		return HostDraining
	}
	return HostOnline
}

// TaskCommand is a human operator command on one task.
type TaskCommand string

const (
	CmdPause     TaskCommand = "pause"
	CmdResume    TaskCommand = "resume"
	CmdStop      TaskCommand = "stop"
	CmdArchive   TaskCommand = "archive"
	CmdUnarchive TaskCommand = "unarchive"
	CmdReopen    TaskCommand = "reopen"
)

// Valid reports whether c is a known task command.
func (c TaskCommand) Valid() bool {
	switch c {
	case CmdPause, CmdResume, CmdStop, CmdArchive, CmdUnarchive, CmdReopen:
		return true
	}
	return false
}

// HostCommand is a human operator command on one host.
type HostCommand string

const (
	HostCmdDrain       HostCommand = "drain"
	HostCmdUndrain     HostCommand = "undrain"
	HostCmdDeclareDead HostCommand = "declare_dead"
)

// Valid reports whether c is a known host command.
func (c HostCommand) Valid() bool {
	return c == HostCmdDrain || c == HostCmdUndrain || c == HostCmdDeclareDead
}

// HeldLease is a lease a host believes it holds.
type HeldLease struct {
	TaskID     string `json:"taskId"`
	LeaseEpoch int    `json:"leaseEpoch"`
}

// HostHeartbeat is what a host reports. It can refresh liveness, its
// harnesses and its capabilities, and nothing else: a heartbeat never carries
// quotas, so a host cannot loosen its own ceiling.
type HostHeartbeat struct {
	// Harnesses are the driver IDs the host can run (opaque).
	Harnesses []string `json:"harnesses"`
	// Capabilities maps a driver ID to the capabilities it can mechanically enforce.
	Capabilities map[string][]string `json:"capabilities"`
	// HeldLeases are the leases the host believes it holds, by task and epoch.
	HeldLeases []HeldLease `json:"heldLeases"`
	// RunnerKinds are the runner kinds the host can execute ("pipeline", "slp").
	// Unlike Harnesses, an omitted or empty list is NOT "unchanged": it records
	// the host as pipeline-only, so a host that stops reporting the field (an
	// older runner) can never be left holding an 'slp' capability it lost.
	RunnerKinds []string `json:"runnerKinds,omitempty"`
}

// FencedLease reports a lease a host holds that Core's ledger has moved past.
// The host must stop all work for that task.
type FencedLease struct {
	TaskID       string `json:"taskId"`
	HeldEpoch    int    `json:"heldEpoch"`
	CurrentEpoch int    `json:"currentEpoch"`
	Reason       string `json:"reason"`
}

// HostHeartbeatAck is Core's answer to a heartbeat.
type HostHeartbeatAck struct {
	HostID string     `json:"hostId"`
	Status HostStatus `json:"status"`
	// Accepted is false when the host was declared dead: its heartbeat is
	// refused and every lease it reports is fenced.
	Accepted   bool  `json:"accepted"`
	ServerTime int64 `json:"serverTime"`
	// Resumed are tasks unfrozen by this heartbeat (the host reconnected with
	// matching epochs).
	Resumed []HeldLease `json:"resumed"`
	// Fenced are held leases Core's ledger has already moved past.
	Fenced []FencedLease `json:"fenced"`
	// StopRequested are tasks homed on this host with a stop pending; the host
	// stops them and answers with a StopConfirmation.
	StopRequested []HeldLease `json:"stopRequested"`
}

// StopConfirmation is a host's statement that it stopped a task's work. Core
// accepts it only from the task's home host at exactly the stop's lease epoch.
type StopConfirmation struct {
	TaskID     string `json:"taskId"`
	LeaseEpoch int    `json:"leaseEpoch"`
}

// CheckpointReport is a lease holder's report of where a task's resumable
// state lives: a WIP branch and the harness's native session ID.
type CheckpointReport struct {
	TaskID          string `json:"taskId"`
	LeaseEpoch      int    `json:"leaseEpoch"`
	WIPBranch       string `json:"wipBranch"`
	NativeSessionID string `json:"nativeSessionId"`
	WorkspacePath   string `json:"workspacePath"`
	Summary         string `json:"summary"`
}

// FencedWrite is a ledger write made on behalf of a task's lease holder.
type FencedWrite struct {
	TaskID     string         `json:"taskId"`
	LeaseEpoch int            `json:"leaseEpoch"`
	Kind       string         `json:"kind"`
	Summary    string         `json:"summary"`
	Detail     map[string]any `json:"detail,omitempty"`
}

// SeatDispatchRequest asks for a read-only seat on any capable host, pinned to
// an explicit snapshot (a commit or tree) so the read is reproducible.
//
// The fields after SnapshotRef are optional dispatch metadata: what the host
// that will run the seat needs to know and cannot derive. A caller that omits
// them (the zero value of each) places exactly the seat it always did. None of
// them is authority: the seat is read-only whatever they say.
type SeatDispatchRequest struct {
	TaskID      string `json:"taskId"`
	SeatID      string `json:"seatId"`
	DriverID    string `json:"driverId"`
	SnapshotRef string `json:"snapshotRef"`

	// Role is the part the seat plays (for example a scout, verifier or reviewer).
	Role string `json:"role,omitempty"`
	// Model and Thinking are the routing choices for the seat, opaque to Core.
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
	// ReviewIndex (1-based) and ReviewTotal place the seat in a review team of
	// ReviewTotal members. Both zero means the seat is not a team member.
	ReviewIndex int `json:"reviewIndex,omitempty"`
	ReviewTotal int `json:"reviewTotal,omitempty"`
	// LeaseEpoch, when positive, is the lease epoch the dispatcher is reviewing at:
	// Core refuses the dispatch (fence_stale_epoch) when the task has moved on, so
	// a reviewer is never placed for a commit of an ended lease. Zero skips the check.
	LeaseEpoch int `json:"leaseEpoch,omitempty"`
	// BaseCommit is the commit the snapshot's diff is measured from, when known.
	BaseCommit string `json:"baseCommit,omitempty"`
	// AvoidHostID is a soft placement preference: a capable host with room that
	// is not AvoidHostID is chosen first (least-used among them), and AvoidHostID
	// itself only when no other host can take the seat. A home host that wants its
	// reviewers read the commit on another machine sets it to itself; without it
	// the least-used host wins, ties by host ID, and a Lead that yielded its slot
	// while its commit awaits review leaves the home host as idle as any other.
	AvoidHostID string `json:"avoidHostId,omitempty"`
	// DeclinedHostIDs are hosts that already gave this seat back without a result
	// in the current cycle (they could not run it: no repository for the project,
	// the commit missing there). Like AvoidHostID it is a soft preference: they
	// are tried only after every other capable host, AvoidHostID included. At most
	// MaxDeclinedHosts entries.
	DeclinedHostIDs []string `json:"declinedHostIds,omitempty"`
	// SeatTimeoutMS is the seat's execution budget in milliseconds (0: none). It is
	// stored with the slot so the host that runs the seat honours it (see
	// PlacedSeat.SeatTimeoutMS). At most MaxSeatTimeoutMS.
	SeatTimeoutMS int64 `json:"seatTimeoutMs,omitempty"`
}

// Bounds of a SeatDispatchRequest.
const (
	MaxDeclinedHosts = 16
	MaxSeatTimeoutMS = int64(7 * 24 * 60 * 60 * 1000)
)

// SeatSlot is one unit of host compute held by a seat.
type SeatSlot struct {
	SlotID      string `json:"slotId"`
	TaskID      string `json:"taskId"`
	HostID      string `json:"hostId"`
	SeatID      string `json:"seatId"`
	DriverID    string `json:"driverId"`
	ReadOnly    bool   `json:"readOnly"`
	LeaseEpoch  int    `json:"leaseEpoch"`
	SnapshotRef string `json:"snapshotRef"`
	State       string `json:"state"`
	StartedAt   int64  `json:"startedAt"`
	ReleasedAt  *int64 `json:"releasedAt"`
}

// CheckpointRequest asks the host-side hook to make a task's work resumable.
type CheckpointRequest struct {
	TaskID        string
	HostID        string
	LeaseEpoch    int
	WorkspacePath string
	WIPBranch     string
}

// CheckpointResult is what a successful checkpoint produced.
type CheckpointResult struct {
	WIPBranch       string
	NativeSessionID string
	WorkspacePath   string
	Summary         string
}

// TeardownRequest asks the host-side hook to reclaim a task's compute and disk.
type TeardownRequest struct {
	TaskID        string
	HostID        string
	LeaseEpoch    int
	WorkspacePath string
}

// TeardownHooks is the synchronous host-side seam of archiving. Core calls
// Checkpoint first; only when it succeeds does it call Teardown. A Checkpoint
// error aborts the archive and the workspace is left exactly as it was. Hooks
// must not call back into Core.
type TeardownHooks interface {
	Checkpoint(ctx context.Context, req CheckpointRequest) (CheckpointResult, error)
	Teardown(ctx context.Context, req TeardownRequest) error
}

// TaskFacts is the slice of a task the command state machine reads.
type TaskFacts struct {
	Status         string
	LifecycleTier  string
	StopState      StopState // "" = none
	HomeHostID     string
	WriteAuthority bool
	// Queued: waiting in the scheduling queue. A parked_waiting task that is
	// not queued is held until a human resumes it.
	Queued bool
	// ArchiveGrace: an archive was requested and its undo window is open.
	ArchiveGrace bool
	// ArchiveClaimed: a lifecycle sweep is tearing the task down right now.
	ArchiveClaimed bool
}

// AllowedTaskCommands is the single source of truth for which commands a task
// accepts. Core validates every TaskCommand against it and the ViewDoc derives
// its advisory allowedActions from it, so the hint can never promise what Core
// refuses. It does not consider who is asking.
func AllowedTaskCommands(f TaskFacts) []TaskCommand {
	switch {
	case f.LifecycleTier == "PURGED", f.ArchiveClaimed:
		return nil
	case f.LifecycleTier == "ARCHIVED":
		return []TaskCommand{CmdUnarchive, CmdReopen}
	case f.StopState == StopRequested:
		return nil
	case f.Status == "frozen_partition":
		// Fail closed: a partitioned lease holder can only be asked to stop (an
		// archive request made earlier can still be undone).
		var out []TaskCommand
		if f.HomeHostID != "" {
			out = append(out, CmdStop)
		}
		if f.ArchiveGrace {
			out = append(out, CmdUnarchive)
		}
		return out
	case f.ArchiveGrace:
		return []TaskCommand{CmdUnarchive}
	case f.Status == "done":
		return []TaskCommand{CmdArchive, CmdReopen}
	case f.StopState.LeaseEnded():
		return []TaskCommand{CmdResume, CmdArchive}
	}
	var out []TaskCommand
	switch f.Status {
	case "active":
		out = append(out, CmdPause)
	case "parked_waiting":
		if f.Queued {
			out = append(out, CmdPause)
		} else {
			out = append(out, CmdResume, CmdArchive)
		}
	case "parked_needs_decision", "parked_blocked":
		out = append(out, CmdArchive)
	}
	if f.HomeHostID != "" {
		out = append(out, CmdStop)
	}
	return out
}
