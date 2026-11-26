package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/proc"
)

// BranchPrefix is the namespace of every task branch the runner creates.
const BranchPrefix = "wolong/"

// Defaults of the verification run.
const (
	defaultVerifyTimeout = 10 * time.Minute
	verifyOutputLimit    = 256 << 10
	digestTailBytes      = 240
)

var taskIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// WorktreeManager provisions one isolated git worktree per task under
// <Root>/<taskID>, on branch wolong/<taskID>, from the Repo source repository.
// The source checkout's own working tree, index and HEAD are never touched: a
// worktree add only registers metadata under the source repository's git dir.
type WorktreeManager struct {
	// Repo is the source repository (any path inside it).
	Repo string
	// Root is the directory every task worktree is created under.
	Root string
	// VerifyTimeout bounds one verification command (0: 10 minutes).
	VerifyTimeout time.Duration

	mu sync.Mutex // serializes git operations that mutate the shared repository metadata
}

// Worktree is one provisioned task workspace.
type Worktree struct {
	TaskID string
	Path   string
	Branch string
	m      *WorktreeManager
}

// Path is the workspace directory of a task: <Root>/<taskID>. It matches the
// directory the daemon's teardown is confined to.
func (m *WorktreeManager) Path(taskID string) string { return filepath.Join(m.Root, taskID) }

// gitEnv is the environment of every git invocation: the caller's, minus the
// variables that would redirect git at another repository, with prompts off.
func gitEnv(extra ...string) []string {
	env := os.Environ()
	out := make([]string, 0, len(env)+len(extra)+2)
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_COMMON_DIR", "GIT_NAMESPACE", "GIT_PREFIX":
			continue
		}
		if strings.HasPrefix(k, "WOLONG_") {
			continue // control-plane credentials never reach a child
		}
		out = append(out, kv)
	}
	return append(out, append([]string{"GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0"}, extra...)...)
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

// SourceHead is the commit the source repository is at right now.
func (m *WorktreeManager) SourceHead(ctx context.Context) (string, error) {
	return git(ctx, m.Repo, "rev-parse", "HEAD")
}

// validTaskID rejects ids that could steer a path or a branch name.
func validTaskID(taskID string) error {
	if !taskIDPattern.MatchString(taskID) || strings.Contains(taskID, "..") || strings.HasSuffix(taskID, ".lock") {
		return fmt.Errorf("runner: %q is not a valid task id for a workspace directory", taskID)
	}
	return nil
}

// Provision creates (or reuses) the task's worktree. It is idempotent: a
// worktree that already exists on the task's branch is returned as is, so a
// restarted runner resumes the work in place.
func (m *WorktreeManager) Provision(ctx context.Context, taskID string) (Worktree, error) {
	if err := validTaskID(taskID); err != nil {
		return Worktree{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	wt := Worktree{TaskID: taskID, Path: m.Path(taskID), Branch: BranchPrefix + taskID, m: m}
	if err := os.MkdirAll(m.Root, 0o700); err != nil {
		return wt, err
	}
	if _, err := os.Lstat(wt.Path); err == nil {
		top, terr := git(ctx, wt.Path, "rev-parse", "--show-toplevel")
		branch, berr := git(ctx, wt.Path, "rev-parse", "--abbrev-ref", "HEAD")
		if terr != nil || berr != nil || !samePath(top, wt.Path) || branch != wt.Branch {
			return wt, fmt.Errorf("runner: %s exists but is not the worktree of branch %s", wt.Path, wt.Branch)
		}
		return wt, nil
	}
	_, _ = git(ctx, m.Repo, "worktree", "prune") // a torn-down workspace leaves a stale registration behind
	if _, err := git(ctx, m.Repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+wt.Branch); err == nil {
		if _, err := git(ctx, m.Repo, "worktree", "add", wt.Path, wt.Branch); err != nil {
			return wt, err
		}
		return wt, nil
	}
	head, err := m.SourceHead(ctx)
	if err != nil {
		return wt, err
	}
	if _, err := git(ctx, m.Repo, "worktree", "add", "-b", wt.Branch, wt.Path, head); err != nil {
		return wt, err
	}
	return wt, nil
}

func samePath(a, b string) bool {
	ra, e1 := filepath.EvalSymlinks(a)
	rb, e2 := filepath.EvalSymlinks(b)
	return e1 == nil && e2 == nil && ra == rb
}

// Head is the commit the worktree is at.
func (w Worktree) Head(ctx context.Context) (string, error) {
	return git(ctx, w.Path, "rev-parse", "HEAD")
}

// Base is the commit the task's branch forked from the source repository: the
// merge base of the worktree and the source's current HEAD.
func (w Worktree) Base(ctx context.Context) (string, error) {
	src, err := w.m.SourceHead(ctx)
	if err != nil {
		return "", err
	}
	return git(ctx, w.Path, "merge-base", "HEAD", src)
}

// ChangedPaths lists the paths that differ between base and the worktree's HEAD.
func (w Worktree) ChangedPaths(ctx context.Context, base string) ([]string, error) {
	out, err := git(ctx, w.Path, "diff", "--name-only", "-z", base+"..HEAD")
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

// Dirty reports whether the worktree holds uncommitted changes.
func (w Worktree) Dirty(ctx context.Context) (bool, error) {
	out, err := git(ctx, w.Path, "status", "--porcelain")
	return out != "", err
}

// VerifyResult is what the runner itself observed running the verification command.
type VerifyResult struct {
	Cmd      string
	ExitCode int
	// Digest is a bounded description of the output: its size, its sha256 and its tail.
	Digest   string
	TimedOut bool
}

// Verify runs cmd (through sh -c) in the worktree, in a process group of its
// own that is torn down with it, and reports the exit code the runner saw. The
// seat's own claim of success plays no part. track, when set, registers the live
// process so a stop can find and kill it.
func (w Worktree) Verify(ctx context.Context, cmd string, track func(harness.Session) (untrack func())) (VerifyResult, error) {
	res := VerifyResult{Cmd: cmd}
	timeout := w.m.VerifyTimeout
	if timeout <= 0 {
		timeout = defaultVerifyTimeout
	}
	s, err := proc.Start(ctx, proc.Config{
		Path: "/bin/sh", Args: []string{"-c", cmd}, Dir: w.Path, Env: gitEnv(),
		Timeout: timeout, OutputLimit: verifyOutputLimit,
	})
	if err != nil {
		return res, err
	}
	if track != nil {
		defer track(s)()
	}
	werr := s.Wait(context.Background())
	out := s.Output()
	res.Digest = digest(out)
	if ctx.Err() != nil {
		return res, ctx.Err() // cancelled (stop, pause, lease lost): not a verdict on the work
	}
	switch {
	case werr == nil:
		return res, nil
	case errors.Is(werr, proc.ErrTimeout):
		res.ExitCode, res.TimedOut = -1, true
		return res, nil
	}
	var ee *exec.ExitError
	if errors.As(werr, &ee) {
		res.ExitCode = ee.ExitCode()
		return res, nil
	}
	res.ExitCode = -1
	return res, nil
}

// digest bounds command output to a fixed-size description.
func digest(out string) string {
	sum := sha256.Sum256([]byte(out))
	tail := strings.Join(strings.Fields(out), " ")
	if len(tail) > digestTailBytes {
		tail = "…" + strings.ToValidUTF8(tail[len(tail)-digestTailBytes:], "")
	}
	return fmt.Sprintf("bytes=%d sha256=%s tail=%q", len(out), hex.EncodeToString(sum[:]), tail)
}
