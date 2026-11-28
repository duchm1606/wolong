package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/duchoang/wolong/internal/harness"
)

// Runner-owned state that must survive a restart lives under the workspace root,
// in directories a task id can never name (a task id cannot start with an
// underscore). A confined builder's write scope is its own <Root>/<taskID>, so
// none of this is anything a seat can forge.
const (
	// deliveryStateDir holds one delivery record per task (see deliveryRecord).
	deliveryStateDir = "_delivery"
	// attemptStateDir holds one builder attempt record per task (see attemptRecord).
	attemptStateDir = "_attempts"
)

// scratchName is the snapshot directory name of one runner-owned scratch
// checkout of a task (kind "verify" or "deliver"): short, fixed-shape and a
// valid slot id however long the task id is.
func scratchName(kind, taskID string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + taskID))
	return kind[:1] + "-" + hex.EncodeToString(sum[:10])
}

// at is a Worktree view of a snapshot checkout, so the worktree primitives
// (Verify, RebaseOnto, Head) run in it.
func (s *Snapshot) at() Worktree { return Worktree{Path: s.Path, m: s.m} }

// VerifyCommit runs the verification command against a detached checkout of
// exactly commit, made for this run and removed after it. What the command
// leaves behind (build output, __pycache__, a test database) never reaches the
// task's worktree, and what the task's worktree holds besides the commit (an
// untracked file, an edit nobody committed) never reaches the verification: the
// result is a fact about the commit and nothing else.
func (m *WorktreeManager) VerifyCommit(ctx context.Context, taskID, commit, cmd string, track func(harness.Session) (untrack func())) (VerifyResult, error) {
	snap, err := m.CheckoutSnapshot(ctx, scratchName("verify", taskID), commit)
	if err != nil {
		return VerifyResult{Cmd: cmd}, err
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), ioTimeout)
		defer cancel()
		snap.Remove(c)
	}()
	return snap.at().Verify(ctx, cmd, track)
}

// ---- delivery evidence ----------------------------------------------------------

// deliveryRecord is the runner's own durable evidence of a delivery in
// progress: the accepted (reviewed) commit, the base tip it was rebased onto,
// the commit that rebase produced and whether that commit passed verification.
// A restarted runner recognises a prior rebase or delivery only through it, and
// only for the very same lease epoch and accepted commit: never from where the
// task branch happens to point or from ancestry alone.
type deliveryRecord struct {
	LeaseEpoch int    `json:"leaseEpoch"`
	Accepted   string `json:"accepted"`
	Onto       string `json:"onto"`
	Rebased    string `json:"rebased"`
	Verified   bool   `json:"verified"`
}

func (d deliveryRecord) matches(epoch int, accepted string) bool {
	return d.LeaseEpoch == epoch && d.Accepted == accepted && commitIDPattern.MatchString(d.Rebased) && commitIDPattern.MatchString(d.Onto)
}

func (m *WorktreeManager) statePath(dir, taskID string) string {
	return filepath.Join(m.Root, dir, taskID+".json")
}

// readState decodes the runner-owned state file of a task into v. A missing,
// unreadable or malformed file is "no state" (false): every caller then takes the
// conservative path.
func (m *WorktreeManager) readState(dir, taskID string, v any) bool {
	if validTaskID(taskID) != nil {
		return false
	}
	raw, err := os.ReadFile(m.statePath(dir, taskID))
	if err != nil {
		return false
	}
	return json.Unmarshal(raw, v) == nil
}

// writeState replaces the state file of a task atomically (write, fsync, rename).
func (m *WorktreeManager) writeState(dir, taskID string, v any) error {
	if err := validTaskID(taskID); err != nil {
		return err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	d := filepath.Join(m.Root, dir)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(d, "."+taskID+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(raw); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, m.statePath(dir, taskID))
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// clearState removes every runner-owned state file of a task (best effort).
func (m *WorktreeManager) clearState(taskID string) {
	if validTaskID(taskID) != nil {
		return
	}
	for _, dir := range []string{deliveryStateDir, attemptStateDir} {
		_ = os.Remove(m.statePath(dir, taskID))
	}
}

func (m *WorktreeManager) readDelivery(taskID string) (deliveryRecord, bool) {
	var d deliveryRecord
	ok := m.readState(deliveryStateDir, taskID, &d)
	return d, ok
}

func (m *WorktreeManager) writeDelivery(taskID string, d deliveryRecord) error {
	return m.writeState(deliveryStateDir, taskID, d)
}

// commitExists reports whether the repository has commit (a full id).
func (m *WorktreeManager) commitExists(ctx context.Context, commit string) bool {
	if !commitIDPattern.MatchString(commit) {
		return false
	}
	got, err := git(ctx, m.Repo, "rev-parse", "--verify", "--quiet", commit+"^{commit}")
	return err == nil && got == commit
}

// RebaseCommit replays accepted (and only what accepted carries beyond onto) on
// top of onto in a detached scratch checkout of the task, and returns the commit
// that produced. It never reads or moves the task's branch or worktree. On a
// conflict the rebase is aborted and a *RebaseConflict is returned. The checkout
// is handed back for the caller to verify in and to Remove.
func (m *WorktreeManager) RebaseCommit(ctx context.Context, taskID, accepted, onto string) (string, *Snapshot, error) {
	snap, err := m.CheckoutSnapshot(ctx, scratchName("deliver", taskID), accepted)
	if err != nil {
		return "", nil, err
	}
	w := snap.at()
	if err := w.RebaseOnto(ctx, onto); err != nil {
		c, cancel := context.WithTimeout(context.Background(), ioTimeout)
		snap.Remove(c)
		cancel()
		return "", nil, err
	}
	head, err := w.Head(ctx)
	if err != nil {
		c, cancel := context.WithTimeout(context.Background(), ioTimeout)
		snap.Remove(c)
		cancel()
		return "", nil, err
	}
	snap.Commit = head
	return head, snap, nil
}

// MoveBranchTo points the task's (clean) worktree and branch at commit, but only
// while it is still at from: the branch then names what is being delivered.
func (w Worktree) MoveBranchTo(ctx context.Context, from, commit string) error {
	unlock, err := w.m.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if head, err := w.Head(ctx); err != nil {
		return err
	} else if head != from {
		return fmt.Errorf("the task branch moved to %s during the delivery", short(head))
	}
	_, err = git(ctx, w.Path, "reset", "-q", "--hard", commit)
	return err
}

// ---- builder attempts ------------------------------------------------------------

// How a builder attempt ended, as the runner recorded it.
const (
	// attemptRunning: the attempt started and its end was never recorded (the seat
	// crashed or timed out, the runner died, the job was cancelled) or it ended
	// with its work unfinished (a question the ledger did not take). Whatever it
	// left in the worktree is unfinished.
	attemptRunning = "running"
	// attemptParked: the seat asked a human a question and stopped; its edits are
	// deliberately left for the cycle that resumes once the question is ruled.
	attemptParked = "parked"
	// attemptFinished: the seat ended cleanly and the runner took over its result.
	attemptFinished = "finished"
)

// attemptRecord is the runner's durable record of the last builder attempt of a
// task: how it ended and, for a park, the exact state of the worktree it left.
type attemptRecord struct {
	LeaseEpoch  int    `json:"leaseEpoch"`
	State       string `json:"state"`
	Head        string `json:"head"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

func (m *WorktreeManager) readAttempt(taskID string) (attemptRecord, bool) {
	var a attemptRecord
	ok := m.readState(attemptStateDir, taskID, &a)
	return a, ok
}

func (m *WorktreeManager) writeAttempt(taskID string, a attemptRecord) error {
	return m.writeState(attemptStateDir, taskID, a)
}

// Pending is what the worktree holds beyond its HEAD commit: the paths with an
// uncommitted change (tracked or untracked, ignored files left out), and a
// fingerprint of their exact content, so two observations of a worktree can be
// told apart even when the same paths changed.
func (w Worktree) Pending(ctx context.Context) (paths []string, fingerprint string, err error) {
	out, err := gitRaw(ctx, w.Path, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames")
	if err != nil {
		return nil, "", err
	}
	for _, rec := range strings.Split(out, "\x00") {
		if len(rec) < 4 {
			continue
		}
		p := rec[3:]
		if w.m.excluded(p) {
			continue
		}
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		return nil, "", nil
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, p := range paths {
		fmt.Fprintf(h, "%s\x00", p)
		f, err := os.Open(filepath.Join(w.Path, p))
		switch {
		case err == nil:
			_, _ = io.Copy(h, f)
			f.Close()
		case errors.Is(err, os.ErrNotExist):
			h.Write([]byte("\x00deleted"))
		default:
			fmt.Fprintf(h, "\x00unreadable:%v", err)
		}
		h.Write([]byte{0})
	}
	return paths, hex.EncodeToString(h.Sum(nil)), nil
}

// PreserveWIP moves every uncommitted change of the worktree (tracked and
// untracked; ignored files stay where they are) into a commit on top of HEAD
// that no branch points at, names it with ref, and resets the worktree clean at
// HEAD. Nothing is lost: the edits are one `git diff HEAD <commit>` away. It is
// how the unfinished edits of a crashed attempt are kept away from the commit
// the next attempt is judged on.
func (w Worktree) PreserveWIP(ctx context.Context, ref, message string) (string, error) {
	unlock, err := w.m.lock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	idx, err := os.CreateTemp("", "wolong-wip-index-")
	if err != nil {
		return "", err
	}
	idxPath := idx.Name()
	idx.Close()
	os.Remove(idxPath) // git creates it; an empty file is not an index
	defer os.Remove(idxPath)
	env := append(rebaseIdentity(), "GIT_INDEX_FILE="+idxPath)
	if _, err := gitEnvIn(ctx, w.Path, env, "read-tree", "HEAD"); err != nil {
		return "", err
	}
	if _, err := gitEnvIn(ctx, w.Path, env, "add", "-A"); err != nil {
		return "", err
	}
	tree, err := gitEnvIn(ctx, w.Path, env, "write-tree")
	if err != nil {
		return "", err
	}
	head, err := w.Head(ctx)
	if err != nil {
		return "", err
	}
	authorEnv := append(env, "GIT_AUTHOR_NAME="+runnerIdentityName, "GIT_AUTHOR_EMAIL="+runnerIdentityEmail)
	sha, err := gitEnvIn(ctx, w.Path, authorEnv, "commit-tree", tree, "-p", head, "-m", message)
	if err != nil {
		return "", err
	}
	if _, err := git(ctx, w.Path, "update-ref", "-m", "wolong: preserve unfinished edits", ref, sha); err != nil {
		return "", err
	}
	if _, err := git(ctx, w.Path, "reset", "-q", "--hard", head); err != nil {
		return "", err
	}
	if _, err := git(ctx, w.Path, "clean", "-fdq"); err != nil {
		return "", err
	}
	return sha, nil
}

// gitRaw is git with its standard output returned untrimmed (NUL-separated
// output keeps its exact bytes).
func gitRaw(ctx context.Context, dir string, args ...string) (string, error) {
	out, _, err := gitCapture(ctx, dir, args...)
	return out, err
}

func gitCapture(ctx context.Context, dir string, args ...string) (string, string, error) {
	cmd := gitCmd(ctx, dir, nil, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", stderr.String(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, clip(stderr.String(), 400))
	}
	return stdout.String(), stderr.String(), nil
}

// BaseOf is the commit a change ending at commit is measured from: where it
// forked from the tip the task worktrees fork from (see SourceHead).
func (m *WorktreeManager) BaseOf(ctx context.Context, commit string) (string, error) {
	src, err := m.SourceHead(ctx)
	if err != nil {
		return "", err
	}
	return git(ctx, m.Repo, "merge-base", commit, src)
}

// ChangedBetween lists the paths that differ between base and commit.
func (m *WorktreeManager) ChangedBetween(ctx context.Context, base, commit string) ([]string, error) {
	out, err := gitRaw(ctx, m.Repo, "diff", "--name-only", "-z", base, commit)
	if err != nil {
		return nil, err
	}
	paths := []string{}
	for _, p := range strings.Split(out, "\x00") {
		if p = strings.TrimSpace(p); p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}
