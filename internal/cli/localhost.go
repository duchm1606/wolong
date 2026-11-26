package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/lifecycle"
	"github.com/duchoang/wolong/internal/store"
)

// localHeartbeat is the liveness of the one local host, sent by the daemon
// itself on behalf of host_local. There is no separate host-agent process in
// this stage, so the daemon vouches for exactly what the ledger already says:
// it reports every lease host_local is recorded as holding.
//
// It confirms a pending stop only where the ledger itself proves nothing is
// running: a stop_requested task homed here that holds no active compute slot
// (parked, paused, or waiting). There is no process of that task to wait for,
// and without this nothing would ever answer "wolong stop" for such a task: it
// would stay stop_requested for good. A task that still holds a slot may have a
// live process the daemon cannot see exit, so its stop is left for a host to
// confirm over the host API.
//
// Reporting the held leases is what lets a host that was partitioned (for
// example the daemon itself was suspended) reconnect and have its frozen tasks
// restored; a bare heartbeat would leave them frozen with no way out.
func localHeartbeat(ctx context.Context, st *store.Store, engine *core.Engine) error {
	return localHeartbeatWith(ctx, st, engine, nil)
}

// stopFunc stops every process of a task on this host and confirms the stop to
// Core once none is left alive (runner.Runner.StopTask).
type stopFunc func(ctx context.Context, taskID string, leaseEpoch int) error

// localHeartbeatWith is localHeartbeat for a daemon that runs seats itself
// (--repo). A stop is then answered by killing the task's live seat process
// trees and confirming only once they are verified dead, instead of waiting for
// a slot-free ledger. With stop nil it is exactly localHeartbeat.
func localHeartbeatWith(ctx context.Context, st *store.Store, engine *core.Engine, stop stopFunc) error {
	rows, err := st.DB().QueryContext(ctx, `SELECT task_id, lease_epoch FROM tasks
		WHERE home_host_id=? AND write_authority=1 AND status<>'done' AND lifecycle_tier IN ('ACTIVE','PARKED')
		AND (stop_state IS NULL OR stop_state='stop_requested') ORDER BY task_id`, localHostID)
	if err != nil {
		return err
	}
	var held []contract.HeldLease
	for rows.Next() {
		var l contract.HeldLease
		if err := rows.Scan(&l.TaskID, &l.LeaseEpoch); err != nil {
			rows.Close()
			return err
		}
		held = append(held, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	ack, err := engine.HostHeartbeat(ctx, localHostID, contract.HostHeartbeat{HeldLeases: held})
	if err != nil {
		return err
	}
	if !ack.Accepted {
		return fmt.Errorf("host %s was declared dead: its heartbeat is refused until it is replaced", localHostID)
	}
	var stopErrs []error
	for _, l := range ack.StopRequested {
		if stop != nil {
			err := stop(ctx, l.TaskID, l.LeaseEpoch)
			var ce *core.Error
			if errors.As(err, &ce) && ce.Kind == core.KindConflict {
				continue // the task moved on since the heartbeat; the next beat sees the new state
			}
			if err != nil {
				stopErrs = append(stopErrs, err) // one stuck task must not keep the others from being stopped
			}
			continue
		}
		var slots int
		if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND state='active'`, l.TaskID).Scan(&slots); err != nil {
			return err
		}
		if slots > 0 {
			continue
		}
		err := engine.ConfirmHostStopped(ctx, localHostID, contract.StopConfirmation{TaskID: l.TaskID, LeaseEpoch: l.LeaseEpoch})
		var ce *core.Error
		if errors.As(err, &ce) && ce.Kind == core.KindConflict {
			continue // the task moved on since the heartbeat; the next beat sees the new state
		}
		if err != nil {
			return err
		}
	}
	return errors.Join(stopErrs...)
}

// localTeardownHooks is Core's archive seam for the local host, backed by
// internal/lifecycle. Core calls Checkpoint first and Teardown only after it
// succeeded; a Checkpoint error aborts the archive with the workspace
// untouched and raises archive_checkpoint_failed.
//
// A workspace is only ever removed under root, and only when the host has
// already recorded a checkpoint for it (a WIP branch reported over the host
// API). The daemon cannot snapshot a workspace itself, so it refuses to destroy
// work nobody has saved: that refusal is what the alert surfaces to a human.
//
// Two further bindings keep a stored path from steering a deletion. The request
// must be for THIS host (a task homed on another host has its workspace on
// that host's disk; nothing here touches it), and the path must lie in the
// task's own directory, <root>/<taskID>: a checkpoint cannot point teardown at
// another task's workspace. No component beneath root may be a symlink.
type localTeardownHooks struct {
	root string
	// pids, when set, lists the live process ids of a task's seats (the runner's
	// own); their process trees are killed before the workspace is removed.
	pids func(taskID string) []int
}

// confine reports why the workspace is not this task's own directory under root.
func (h localTeardownHooks) confine(taskID, path string) error {
	if taskID == "" || taskID == "." || taskID == ".." || filepath.Base(taskID) != taskID {
		return fmt.Errorf("%w: %q is not a valid task id for a workspace directory", lifecycle.ErrUnsafePath, taskID)
	}
	if err := lifecycle.CheckRemovable(path, h.root); err != nil {
		return err
	}
	own := filepath.Join(h.root, taskID)
	rel, err := filepath.Rel(own, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: %q is not inside task %s's own workspace directory %q", lifecycle.ErrUnsafePath, path, taskID, own)
	}
	return nil
}

func (h localTeardownHooks) Checkpoint(_ context.Context, req contract.CheckpointRequest) (contract.CheckpointResult, error) {
	res := contract.CheckpointResult{WIPBranch: req.WIPBranch, WorkspacePath: req.WorkspacePath, Summary: "local host: workspace checkpoint on record"}
	if req.HostID != localHostID {
		res.Summary = "host " + req.HostID + " is not the local host: its workspace is not managed here"
		return res, nil
	}
	if req.WorkspacePath == "" {
		res.Summary = "local host: no workspace to preserve"
		return res, nil
	}
	if err := h.confine(req.TaskID, req.WorkspacePath); err != nil {
		return res, err
	}
	if _, err := os.Lstat(req.WorkspacePath); errors.Is(err, os.ErrNotExist) {
		res.Summary = "local host: workspace already reclaimed"
		return res, nil
	}
	if strings.TrimSpace(req.WIPBranch) == "" {
		return res, fmt.Errorf("workspace %q has no checkpoint on record (no WIP branch was reported); refusing to tear down unsaved work", req.WorkspacePath)
	}
	return res, nil
}

func (h localTeardownHooks) Teardown(ctx context.Context, req contract.TeardownRequest) error {
	if req.HostID != localHostID || req.WorkspacePath == "" {
		return nil // not this host's workspace (or none): never touched from here
	}
	if err := h.confine(req.TaskID, req.WorkspacePath); err != nil {
		return err
	}
	var roots []int
	if h.pids != nil {
		roots = h.pids(req.TaskID)
	}
	_, err := lifecycle.Teardown(ctx, lifecycle.Spec{
		Workdir:     req.WorkspacePath,
		AllowedRoot: h.root,
		RootPIDs:    roots,
		// The checkpoint gate already ran in Checkpoint (Core's order); this one
		// re-asserts it so internal/lifecycle's own precondition is met.
		Checkpointer: lifecycle.CheckpointFunc(func(context.Context) (lifecycle.CheckpointInfo, error) {
			return lifecycle.CheckpointInfo{}, nil
		}),
	})
	return err
}
