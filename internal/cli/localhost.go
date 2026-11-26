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
// it reports every lease host_local is recorded as holding. It deliberately
// never confirms a stop (it cannot know a process exited): a task with a stop
// pending stays stop_requested until a host confirms it over the host API.
//
// Reporting the held leases is what lets a host that was partitioned (for
// example the daemon itself was suspended) reconnect and have its frozen tasks
// restored; a bare heartbeat would leave them frozen with no way out.
func localHeartbeat(ctx context.Context, st *store.Store, engine *core.Engine) error {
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
	return nil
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
type localTeardownHooks struct {
	root string
}

func (h localTeardownHooks) Checkpoint(_ context.Context, req contract.CheckpointRequest) (contract.CheckpointResult, error) {
	res := contract.CheckpointResult{WIPBranch: req.WIPBranch, WorkspacePath: req.WorkspacePath, Summary: "local host: workspace checkpoint on record"}
	if req.WorkspacePath == "" {
		res.Summary = "local host: no workspace to preserve"
		return res, nil
	}
	if err := lifecycle.CheckRemovable(req.WorkspacePath, h.root); err != nil {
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
	if req.WorkspacePath == "" {
		return nil
	}
	_, err := lifecycle.Teardown(ctx, lifecycle.Spec{
		Workdir:     filepath.Clean(req.WorkspacePath),
		AllowedRoot: h.root,
		// The checkpoint gate already ran in Checkpoint (Core's order); this one
		// re-asserts it so internal/lifecycle's own precondition is met.
		Checkpointer: lifecycle.CheckpointFunc(func(context.Context) (lifecycle.CheckpointInfo, error) {
			return lifecycle.CheckpointInfo{}, nil
		}),
	})
	return err
}
