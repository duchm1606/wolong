// Package lifecycle is the host-side half of archiving: it checkpoints,
// then terminates a workspace's whole process tree and reclaims its worktree.
// It is stdlib-only and knows nothing of Core's ledger: Core drives it through
// the contract.TeardownHooks seam.
//
// The order is a safety property. Teardown runs the Checkpointer first and
// synchronously; if it fails nothing is signalled and nothing is deleted. The
// worktree is removed only after every process of the tree is verified gone.
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// CheckpointInfo is what a successful checkpoint produced.
type CheckpointInfo struct {
	WIPBranch       string
	NativeSessionID string
	Summary         string
}

// Checkpointer makes a workspace's work resumable (a WIP commit/push, a saved
// artifact) before anything is destroyed.
type Checkpointer interface {
	Checkpoint(ctx context.Context) (CheckpointInfo, error)
}

// CheckpointFunc adapts a function to a Checkpointer.
type CheckpointFunc func(ctx context.Context) (CheckpointInfo, error)

// Checkpoint implements Checkpointer.
func (f CheckpointFunc) Checkpoint(ctx context.Context) (CheckpointInfo, error) { return f(ctx) }

// Spec describes one teardown.
type Spec struct {
	// Workdir is the absolute worktree directory to reclaim.
	Workdir string
	// AllowedRoot, when set, confines Workdir: it must lie strictly inside it.
	AllowedRoot string
	// RootPIDs are the roots of the process trees to terminate (the workers
	// started in their own process group, see Isolate).
	RootPIDs []int
	// Checkpointer is mandatory: there is no teardown without a checkpoint gate.
	Checkpointer Checkpointer
	// TermGrace is how long SIGTERM gets before SIGKILL (default 2s).
	TermGrace time.Duration
	// KillWait is how long to wait for the tree to be verified dead after
	// SIGKILL (default 5s).
	KillWait time.Duration
}

// Report is what Teardown did.
type Report struct {
	Checkpoint CheckpointInfo
	// Signalled are the PIDs of the tree that were sent a signal.
	Signalled []int
	// Removed reports whether the worktree directory was deleted.
	Removed bool
}

// Errors.
var (
	ErrNoCheckpointer = errors.New("lifecycle: a Checkpointer is required")
	ErrUnsafePath     = errors.New("lifecycle: refusing to remove an unsafe path")
	ErrSurvivors      = errors.New("lifecycle: processes survived SIGKILL")
	ErrUnsupported    = errors.New("lifecycle: process-tree teardown is not supported on this platform")
)

// CheckpointError wraps a failed checkpoint: the teardown was aborted before
// it touched anything.
type CheckpointError struct{ Err error }

func (e *CheckpointError) Error() string {
	return "lifecycle: checkpoint failed, teardown aborted: " + e.Err.Error()
}
func (e *CheckpointError) Unwrap() error { return e.Err }

// killTree is the process-tree kill; a variable only so a test can make it
// report survivors, which a real SIGKILL never leaves.
var killTree = KillTree

// Teardown checkpoints, kills the process trees, verifies they are dead, and
// removes the worktree, in that order. Every precondition (checkpointer, path
// safety) is validated before the checkpoint runs, so a malformed request does
// no work at all.
func Teardown(ctx context.Context, s Spec) (Report, error) {
	var rep Report
	if s.Checkpointer == nil {
		return rep, ErrNoCheckpointer
	}
	if err := CheckRemovable(s.Workdir, s.AllowedRoot); err != nil {
		return rep, err
	}
	for _, pid := range s.RootPIDs {
		if err := checkKillable(pid); err != nil {
			return rep, err
		}
	}
	info, err := s.Checkpointer.Checkpoint(ctx)
	if err != nil {
		return rep, &CheckpointError{Err: err}
	}
	rep.Checkpoint = info
	for _, pid := range s.RootPIDs {
		sig, err := killTree(ctx, pid, s.TermGrace, s.KillWait)
		rep.Signalled = append(rep.Signalled, sig...)
		if err != nil {
			return rep, err // never delete a worktree under a live process
		}
	}
	// The tree is dead; re-validate the path right before deleting it, so a
	// link planted while the checkpoint and the kill ran is not followed.
	if err := CheckRemovable(s.Workdir, s.AllowedRoot); err != nil {
		return rep, err
	}
	if err := os.RemoveAll(s.Workdir); err != nil {
		return rep, fmt.Errorf("lifecycle: remove worktree: %w", err)
	}
	rep.Removed = true
	return rep, nil
}

// CheckRemovable reports whether dir is a path Teardown may delete: absolute,
// clean, not a filesystem root or the user's home directory, not a symlink or
// file, and (when root is set) strictly inside root with NO symlink anywhere
// between root and dir. root itself is the operator's configured anchor and may
// be reached through links (a /tmp -> /private/tmp style alias); everything
// beneath it may not, because a link in a parent would redirect the removal of
// a "workspace" onto a directory outside root.
func CheckRemovable(dir, root string) error {
	if dir == "" || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return fmt.Errorf("%w: %q must be a clean absolute path", ErrUnsafePath, dir)
	}
	if filepath.Dir(dir) == dir || filepath.Dir(filepath.Dir(dir)) == filepath.Dir(dir) {
		return fmt.Errorf("%w: %q is too close to the filesystem root", ErrUnsafePath, dir)
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.Clean(home) == dir {
		return fmt.Errorf("%w: %q is the home directory", ErrUnsafePath, dir)
	}
	if root != "" {
		rel, err := filepath.Rel(filepath.Clean(root), dir)
		if err != nil || rel == "." || rel == ".." || len(rel) >= 3 && rel[:3] == ".."+string(filepath.Separator) {
			return fmt.Errorf("%w: %q is not inside %q", ErrUnsafePath, dir, root)
		}
		cur := filepath.Clean(root)
		parts := strings.Split(rel, string(filepath.Separator))
		for i, part := range parts {
			cur = filepath.Join(cur, part)
			fi, err := os.Lstat(cur)
			if err != nil {
				if os.IsNotExist(err) {
					return nil // nothing below this point exists: already reclaimed
				}
				return err
			}
			// Lstat does not follow links, so a link in ANY component is seen as one.
			if fi.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: %q traverses a symlink at %q", ErrUnsafePath, dir, cur)
			}
			if i < len(parts)-1 && !fi.IsDir() {
				return fmt.Errorf("%w: %q has a non-directory parent %q", ErrUnsafePath, dir, cur)
			}
		}
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // already reclaimed: removal is a no-op
		}
		return err
	}
	// Lstat does not follow links: a symlink (even to a directory) is not IsDir,
	// so a link can never redirect the removal somewhere else.
	if !fi.IsDir() {
		return fmt.Errorf("%w: %q is not a plain directory (a symlink or a file)", ErrUnsafePath, dir)
	}
	return nil
}
