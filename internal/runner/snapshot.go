package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// SnapshotDir is the directory under the workspace root that holds the
// read-only checkouts of the seats Core placed on this host. Task worktrees are
// <Root>/<taskID> and a task id cannot start with an underscore, so a snapshot
// can never collide with one.
const SnapshotDir = "_snapshots"

// ErrNoSnapshotRef is returned for a seat that names no commit to read. A seat
// with nothing pinned is never run against whatever HEAD happens to be.
var ErrNoSnapshotRef = errors.New("runner: the seat names no snapshot commit to read")

// commitIDPattern is a full object id: a snapshot is pinned to one immutable
// commit, never to a name that can move (a branch, HEAD) or an abbreviation
// that can become ambiguous.
var commitIDPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// Snapshot is a detached checkout of one commit, made for one placed seat.
type Snapshot struct {
	// Path is the checkout, <Root>/_snapshots/<slotID>.
	Path string
	// Commit is the exact commit checked out (the seat's pinned snapshotRef).
	Commit string
	m      *WorktreeManager
}

// SnapshotPath is where the snapshot of one seat slot lives.
func (m *WorktreeManager) SnapshotPath(slotID string) string {
	return filepath.Join(m.Root, SnapshotDir, slotID)
}

// CheckoutSnapshot checks out exactly ref (a full commit id) detached, at
// <Root>/_snapshots/<slotID>, so a read-only seat reads the commit it was
// pinned to and nothing else. It fails closed: an empty ref, a ref that is not a
// full commit id, and a commit the repository does not have are errors, and
// there is no fallback to HEAD or to any branch. A leftover checkout of the same
// slot (a crashed run) is replaced.
func (m *WorktreeManager) CheckoutSnapshot(ctx context.Context, slotID, ref string) (*Snapshot, error) {
	if err := validTaskID(slotID); err != nil {
		return nil, fmt.Errorf("runner: %q is not a valid slot id for a snapshot directory", slotID)
	}
	ref = strings.TrimSpace(ref)
	switch {
	case ref == "":
		return nil, ErrNoSnapshotRef
	case !commitIDPattern.MatchString(ref):
		return nil, fmt.Errorf("runner: snapshot ref %q is not a full commit id", ref)
	}
	unlock, err := m.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	commit, err := git(ctx, m.Repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil || commit != ref {
		return nil, fmt.Errorf("runner: commit %s is not in repository %s: the seat cannot read what it was pinned to", short(ref), m.Repo)
	}
	snap := &Snapshot{Path: m.SnapshotPath(slotID), Commit: commit, m: m}
	if err := os.MkdirAll(filepath.Dir(snap.Path), 0o700); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(snap.Path); err == nil {
		m.removeSnapshotLocked(ctx, snap.Path)
	}
	_, _ = git(ctx, m.Repo, "worktree", "prune") // a torn-down snapshot leaves a stale registration behind
	// Hooks are off: a checkout made for a read-only seat runs nothing of the repository's.
	if _, err := git(ctx, m.Repo, "-c", "core.hooksPath=/dev/null", "worktree", "add", "--detach", snap.Path, commit); err != nil {
		m.removeSnapshotLocked(ctx, snap.Path)
		return nil, err
	}
	if head, err := git(ctx, snap.Path, "rev-parse", "HEAD"); err != nil || head != commit {
		m.removeSnapshotLocked(ctx, snap.Path)
		return nil, fmt.Errorf("runner: snapshot of %s checked out %q", short(commit), head)
	}
	return snap, nil
}

// Remove deletes the checkout and its registration in the repository.
func (s *Snapshot) Remove(ctx context.Context) {
	unlock, err := s.m.lock(ctx)
	if err != nil {
		_ = os.RemoveAll(s.Path) // the registration is pruned by the next checkout
		return
	}
	defer unlock()
	s.m.removeSnapshotLocked(ctx, s.Path)
}

// removeSnapshotLocked is Remove with the repository lock already held.
func (m *WorktreeManager) removeSnapshotLocked(ctx context.Context, path string) {
	if _, err := git(ctx, m.Repo, "worktree", "remove", "--force", path); err != nil {
		_ = os.RemoveAll(path)
	}
	_, _ = git(ctx, m.Repo, "worktree", "prune")
}
