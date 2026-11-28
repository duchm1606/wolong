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
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/duchoang/wolong/internal/contract"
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
	// BaseBranch, when set, is the ref (a branch name) task worktrees fork from
	// and the one a task's changes are measured against. Empty keeps the source
	// repository's current HEAD as that base.
	BaseBranch string
	// VerifyTimeout bounds one verification command (0: 10 minutes).
	VerifyTimeout time.Duration
	// ArtifactExcludes are patterns of paths that are build or tool artifacts of
	// the project (for example "__pycache__" or "*.pyc"), never part of a task's
	// work: the runner neither commits them for a builder nor counts them as
	// uncommitted changes. A pattern matches a whole path or any one component of
	// it (path.Match syntax).
	ArtifactExcludes []string
}

// excluded reports whether p (slash-separated, relative to the worktree) is an
// artifact the project excludes.
func (m *WorktreeManager) excluded(p string) bool {
	if m == nil || len(m.ArtifactExcludes) == 0 {
		return false
	}
	p = strings.TrimSuffix(p, "/")
	parts := strings.Split(p, "/")
	for _, pat := range m.ArtifactExcludes {
		pat = strings.TrimSuffix(strings.TrimSpace(pat), "/")
		if pat == "" {
			continue
		}
		if ok, _ := path.Match(pat, p); ok {
			return true
		}
		for _, c := range parts {
			if ok, _ := path.Match(pat, c); ok {
				return true
			}
		}
	}
	return false
}

// ValidArtifactExclude reports whether pattern is a usable artifact pattern.
func ValidArtifactExclude(pattern string) error {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || strings.HasPrefix(pattern, "/") || strings.Contains(pattern, "..") {
		return fmt.Errorf("artifact exclude %q must be a relative pattern", pattern)
	}
	if _, err := path.Match(pattern, ""); err != nil {
		return fmt.Errorf("artifact exclude %q: %w", pattern, err)
	}
	return nil
}

// repoLocks serializes, inside this process, the git operations that mutate one
// repository's shared metadata (worktree add, prune, commit). It is keyed by
// repository (see repoLockKey), not by manager: two projects that point at the
// same repository share the lock, however each one spells the path to it.
// Another PROCESS on the same repository is kept out by a file lock (flockFile)
// taken on top of it.
var repoLocks sync.Map // repoLockKey -> *sync.Mutex

// repoLockFile is the advisory lock file inside a repository's git common
// directory. Git ignores it; every runner process that shares the repository
// takes it, so two of them never contend on git's own metadata locks.
const repoLockFile = "wolong-worktree.lock"

// deliveryLockFile and deliveryLockSuffix are the lock that serializes the
// delivery of accepted commits into one repository (see lockDelivery). It is a
// lock of its own, taken the same way, so that the minutes a delivery spends
// verifying do not hold up the worktree operations of every other task.
const (
	deliveryLockFile   = "wolong-delivery.lock"
	deliveryLockSuffix = "#delivery"
)

// repoLockKey names the repository a path belongs to: the real path of its git
// common directory, which is the same for the repository's root, any directory
// inside it, and every linked worktree of it. When git cannot say (the path is
// not a repository yet) the real path of the path itself is used and isGit is false.
func repoLockKey(repo string) (key string, isGit bool) {
	canon := func(p string) string {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		return p
	}
	ctx, cancel := context.WithTimeout(context.Background(), ioTimeout)
	defer cancel()
	if common, err := git(ctx, repo, "rev-parse", "--git-common-dir"); err == nil && common != "" {
		if !filepath.IsAbs(common) {
			common = filepath.Join(repo, common)
		}
		return canon(common), true
	}
	return canon(repo), false
}

// lock takes the metadata lock of the manager's repository, in this process and
// across processes, and returns its release. A repository whose common directory
// cannot take the lock file (read-only) is locked in-process only: git's own
// locks then still arbitrate, as they did before the file lock existed.
func (m *WorktreeManager) lock(ctx context.Context) (func(), error) {
	return m.lockAs(ctx, "", repoLockFile)
}

// lockDelivery takes the delivery lock of the manager's repository, in this
// process and across processes: one accepted commit at a time is rebased onto the
// base branch, verified and moved into it.
func (m *WorktreeManager) lockDelivery(ctx context.Context) (func(), error) {
	return m.lockAs(ctx, deliveryLockSuffix, deliveryLockFile)
}

func (m *WorktreeManager) lockAs(ctx context.Context, suffix, file string) (func(), error) {
	key, isGit := repoLockKey(m.Repo)
	v, _ := repoLocks.LoadOrStore(key+suffix, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	if !isGit {
		return mu.Unlock, nil
	}
	unlockFile, err := flockFile(ctx, filepath.Join(key, file))
	switch {
	case err == nil:
		return func() { unlockFile(); mu.Unlock() }, nil
	case ctx.Err() != nil:
		mu.Unlock()
		return nil, ctx.Err()
	case errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.EROFS):
		return mu.Unlock, nil
	}
	mu.Unlock()
	return nil, fmt.Errorf("runner: locking repository %s: %w", key, err)
}

// baseRef is the ref task worktrees fork from: BaseBranch, or HEAD when unset.
func (m *WorktreeManager) baseRef() string {
	if m.BaseBranch != "" {
		return m.BaseBranch
	}
	return "HEAD"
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
	return gitEnvIn(ctx, dir, nil, args...)
}

// gitEnvIn is git with extra environment entries (KEY=value) after gitEnv's.
func gitEnvIn(ctx context.Context, dir string, extra []string, args ...string) (string, error) {
	cmd := gitCmd(ctx, dir, extra, args...)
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

// gitCmd is a git invocation in dir with gitEnv's environment plus extra.
func gitCmd(ctx context.Context, dir string, extra []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv(extra...)
	return cmd
}

// SourceHead is the commit the task worktrees fork from right now: the tip of
// BaseBranch, or the source repository's HEAD when no base branch is set.
func (m *WorktreeManager) SourceHead(ctx context.Context) (string, error) {
	return git(ctx, m.Repo, "rev-parse", "--verify", m.baseRef()+"^{commit}")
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
	unlock, err := m.lock(ctx)
	if err != nil {
		return Worktree{}, err
	}
	defer unlock()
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
// merge base of the worktree and the tip the worktrees fork from (see SourceHead).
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

// Fallback identity of a commit the runner itself makes, used only for the
// GIT_AUTHOR_* / GIT_COMMITTER_* variables the environment leaves unset.
const (
	runnerIdentityName  = "wolong runner"
	runnerIdentityEmail = "wolong@localhost"
)

// CommitPending commits every change in the worktree (modified and untracked) as
// the RUNNER, outside any seat sandbox, and returns the new HEAD. A seat's
// sandbox may keep git read-only for a linked worktree (its index lives under the
// source repository's git dir), so the runner makes the commit the seat could
// not. Hooks and signing are off: the commit is a mechanical snapshot of what the
// seat left, and what it left is verified and reviewed afterwards like any other.
func (w Worktree) CommitPending(ctx context.Context, message string) (string, error) {
	unlock, err := w.m.lock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	var extra []string
	for k, v := range map[string]string{
		"GIT_AUTHOR_NAME": runnerIdentityName, "GIT_AUTHOR_EMAIL": runnerIdentityEmail,
		"GIT_COMMITTER_NAME": runnerIdentityName, "GIT_COMMITTER_EMAIL": runnerIdentityEmail,
	} {
		if os.Getenv(k) == "" {
			extra = append(extra, k+"="+v)
		}
	}
	sort.Strings(extra)
	paths, _, err := w.Pending(ctx)
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", errors.New("nothing to commit (artifact excludes left out)")
	}
	add := gitCmd(ctx, w.Path, append(extra, "GIT_LITERAL_PATHSPECS=1"), "add", "-A", "--pathspec-from-file=-", "--pathspec-file-nul")
	add.Stdin = strings.NewReader(strings.Join(paths, "\x00"))
	var stderr bytes.Buffer
	add.Stderr = &stderr
	if err := add.Run(); err != nil {
		return "", fmt.Errorf("git add: %w: %s", err, clip(stderr.String(), 400))
	}
	if _, err := gitEnvIn(ctx, w.Path, extra, "-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false", "commit", "--no-verify", "-q", "-m", message); err != nil {
		return "", err
	}
	return w.Head(ctx)
}

// maxDiffBytes bounds the diff text scanned for blast-radius markers.
const maxDiffBytes = 8 << 20

// limitedBuffer keeps the first max bytes and counts that more was written.
type limitedBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); room > 0 {
		if len(p) > room {
			l.buf.Write(p[:room])
			l.truncated = true
		} else {
			l.buf.Write(p)
		}
	} else if len(p) > 0 {
		l.truncated = true
	}
	return len(p), nil
}

// DiffText is the unified diff (no context) between base and the worktree's
// HEAD, bounded to maxDiffBytes; truncated says more existed.
func (w Worktree) DiffText(ctx context.Context, base string) (text string, truncated bool, err error) {
	cmd := exec.CommandContext(ctx, "git", "diff", "--no-color", "--no-ext-diff", "--unified=0", base+"..HEAD")
	cmd.Dir = w.Path
	cmd.Env = gitEnv()
	out := &limitedBuffer{max: maxDiffBytes}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = out, &stderr
	if err := cmd.Run(); err != nil {
		return "", false, fmt.Errorf("git diff: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out.buf.String(), out.truncated, nil
}

// ConfiguredMarkers are the distinct, normalised (trimmed, lower-case) markers
// the blast-radius rules ask for.
func ConfiguredMarkers(rules []contract.BlastRadiusRule) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, r := range rules {
		for _, m := range r.Markers {
			if m = strings.ToLower(strings.TrimSpace(m)); m != "" && !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	sort.Strings(out)
	return out
}

// MatchMarkers derives, deterministically, which of the configured markers a
// change carries: a marker matches when it occurs, case-insensitively, in a
// changed path or anywhere in the diff text. When the diff was truncated the
// rest is unknowable, so every configured marker not already found is assumed
// present: a marker rule can only add rigor, never lose it to a large change.
func MatchMarkers(configured, paths []string, diff string, truncated bool) []string {
	lowPaths := make([]string, len(paths))
	for i, p := range paths {
		lowPaths[i] = strings.ToLower(p)
	}
	lowDiff := strings.ToLower(diff)
	out := []string{}
	for _, m := range configured {
		hit := truncated || strings.Contains(lowDiff, m)
		for _, p := range lowPaths {
			if hit {
				break
			}
			hit = strings.Contains(p, m)
		}
		if hit {
			out = append(out, m)
		}
	}
	return out
}

// Dirty reports whether the worktree holds uncommitted changes (artifacts the
// project excludes do not count).
func (w Worktree) Dirty(ctx context.Context) (bool, error) {
	paths, _, err := w.Pending(ctx)
	return len(paths) > 0, err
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

// ---- delivery --------------------------------------------------------------------

// gitExit runs git and reports its exit code: ok is false only when git could not
// run at all. Exit 1 of merge-base --is-ancestor is an answer, not a failure.
func gitExit(ctx context.Context, dir string, extra []string, args ...string) (code int, out string, ok bool) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv(extra...)
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, strings.TrimSpace(buf.String()), true
	case errors.As(err, &ee):
		return ee.ExitCode(), strings.TrimSpace(buf.String()), true
	}
	return -1, err.Error(), false
}

// IsAncestor reports whether the worktree's HEAD is already part of ref's history.
func (w Worktree) IsAncestor(ctx context.Context, ref string) (bool, error) {
	return isAncestor(ctx, w.Path, "HEAD", ref)
}

func isAncestor(ctx context.Context, dir, commit, of string) (bool, error) {
	code, out, ok := gitExit(ctx, dir, nil, "merge-base", "--is-ancestor", commit, of)
	switch {
	case ok && code == 0:
		return true, nil
	case ok && code == 1:
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor %s %s: %s", commit, of, clip(out, 200))
}

// BranchTip is the commit local branch names.
func (m *WorktreeManager) BranchTip(ctx context.Context, branch string) (string, error) {
	return git(ctx, m.Repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
}

// rebaseIdentity gives a rebase a committer when the environment has none; the
// authors of the rebased commits are kept.
func rebaseIdentity() []string {
	var extra []string
	for k, v := range map[string]string{"GIT_COMMITTER_NAME": runnerIdentityName, "GIT_COMMITTER_EMAIL": runnerIdentityEmail} {
		if os.Getenv(k) == "" {
			extra = append(extra, k+"="+v)
		}
	}
	sort.Strings(extra)
	return append(extra, "GIT_EDITOR=true", "GIT_SEQUENCE_EDITOR=true")
}

// AbortRebase ends a rebase left half done in the worktree (a conflict, a stop in
// the middle of one, a runner that died in it). It is a no-op when none runs.
func (w Worktree) AbortRebase(ctx context.Context) error {
	for _, name := range []string{"rebase-merge", "rebase-apply"} {
		p, err := git(ctx, w.Path, "rev-parse", "--git-path", name)
		if err != nil {
			return err
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(w.Path, p)
		}
		if _, err := os.Stat(p); err != nil {
			continue
		}
		_, err = gitEnvIn(ctx, w.Path, rebaseIdentity(), "rebase", "--abort")
		return err
	}
	return nil
}

// RebaseConflict is a rebase that stopped on a conflict; the rebase is aborted,
// so the worktree is exactly where it was.
type RebaseConflict struct {
	Onto  string
	Paths []string
}

func (c *RebaseConflict) Error() string {
	return fmt.Sprintf("rebase onto %s conflicted in %s (rebase aborted, nothing changed)", short(c.Onto), strings.Join(c.Paths, ", "))
}

// RebaseOnto replays the worktree's commits on top of onto, with hooks and
// signing off. On a conflict it aborts the rebase and returns a *RebaseConflict.
// Any other failure (including ctx ending in the middle of the rebase) also
// leaves no rebase behind.
func (w Worktree) RebaseOnto(ctx context.Context, onto string) error {
	_, err := gitEnvIn(ctx, w.Path, rebaseIdentity(), "-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false", "rebase", "--no-autostash", onto)
	if err == nil {
		return nil
	}
	// Whatever stopped it, clean up even when ctx is what ended: the worktree must
	// never be left mid-rebase.
	cctx, cancel := context.WithTimeout(context.Background(), ioTimeout)
	defer cancel()
	var paths []string
	if out, derr := git(cctx, w.Path, "diff", "--name-only", "--diff-filter=U"); derr == nil {
		for _, p := range strings.Split(out, "\n") {
			if p = strings.TrimSpace(p); p != "" {
				paths = append(paths, p)
			}
		}
	}
	if aerr := w.AbortRebase(cctx); aerr != nil {
		return fmt.Errorf("%w; and the rebase could not be aborted: %v", err, aerr)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if len(paths) > 0 {
		return &RebaseConflict{Onto: onto, Paths: paths}
	}
	return err
}

// checkedOutAt is the worktree of the source repository that has branch checked
// out ("" when none has).
func (m *WorktreeManager) checkedOutAt(ctx context.Context, branch string) (string, error) {
	out, err := git(ctx, m.Repo, "worktree", "list", "--porcelain")
	if err != nil {
		return "", err
	}
	var path string
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			path = strings.TrimPrefix(line, "worktree ")
		case line == "branch refs/heads/"+branch:
			return path, nil
		}
	}
	return "", nil
}

// ErrBaseMoved says the base branch is no longer where the delivery started: the
// rebase and the verification describe a stale base, so the delivery starts over.
var ErrBaseMoved = errors.New("runner: the base branch moved during the delivery")

// FastForward moves local branch from oldTip to newTip, which must descend from
// it, without ever rewinding or dirtying anyone's checkout. A branch nobody has
// checked out is moved by compare-and-swap on the ref. A branch checked out in a
// worktree of the source repository is moved by a fast-forward merge there, and
// only when that checkout has no tracked change (untracked files are left alone:
// a merge that would overwrite one refuses by itself). It returns ErrBaseMoved
// when the branch is no longer at oldTip.
func (m *WorktreeManager) FastForward(ctx context.Context, branch, oldTip, newTip string) error {
	if cur, err := m.BranchTip(ctx, branch); err != nil {
		return fmt.Errorf("base branch %s: %w", branch, err)
	} else if cur != oldTip {
		return ErrBaseMoved
	}
	if ok, err := isAncestor(ctx, m.Repo, oldTip, newTip); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("commit %s does not descend from the base branch tip %s: not a fast-forward", short(newTip), short(oldTip))
	}
	at, err := m.checkedOutAt(ctx, branch)
	if err != nil {
		return err
	}
	if at == "" {
		if _, err := git(ctx, m.Repo, "update-ref", "-m", "wolong: deliver "+short(newTip), "refs/heads/"+branch, newTip, oldTip); err != nil {
			if cur, terr := m.BranchTip(ctx, branch); terr == nil && cur != oldTip {
				return ErrBaseMoved
			}
			return err
		}
		return nil
	}
	if out, err := git(ctx, at, "status", "--porcelain", "--untracked-files=no"); err != nil {
		return err
	} else if out != "" {
		return fmt.Errorf("%s has branch %s checked out with uncommitted changes: not touching it", at, branch)
	}
	if _, err := git(ctx, at, "-c", "core.hooksPath=/dev/null", "merge", "--ff-only", "--no-edit", newTip); err != nil {
		if cur, terr := m.BranchTip(ctx, branch); terr == nil && cur != oldTip {
			return ErrBaseMoved
		}
		return err
	}
	return nil
}

// RunHook runs a delivery hook (sh -c) in the worktree with env added to a
// scrubbed environment, in a process group of its own that is torn down with it,
// and reports what the runner saw. track, when set, registers the live process so a
// stop can find and kill it.
func (w Worktree) RunHook(ctx context.Context, cmd string, env []string, track func(harness.Session) (untrack func())) (VerifyResult, error) {
	res := VerifyResult{Cmd: cmd}
	timeout := w.m.VerifyTimeout
	if timeout <= 0 {
		timeout = defaultVerifyTimeout
	}
	s, err := proc.Start(ctx, proc.Config{
		Path: "/bin/sh", Args: []string{"-c", cmd}, Dir: w.Path, Env: gitEnv(env...),
		Timeout: timeout, OutputLimit: verifyOutputLimit,
	})
	if err != nil {
		return res, err
	}
	if track != nil {
		defer track(s)()
	}
	werr := s.Wait(context.Background())
	res.Digest = digest(s.Output())
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	var ee *exec.ExitError
	switch {
	case werr == nil:
	case errors.Is(werr, proc.ErrTimeout):
		res.ExitCode, res.TimedOut = -1, true
	case errors.As(werr, &ee):
		res.ExitCode = ee.ExitCode()
	default:
		res.ExitCode = -1
	}
	return res, nil
}
