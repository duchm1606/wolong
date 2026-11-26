package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// PreflightPS verifies the process-table command the process-tree teardown
// depends on works here: `ps -A -o pid=,ppid=,pgid=,stat=,lstart=` (procps on
// Linux, BSD ps on macOS). Without it a stop could not prove a seat's tree is
// dead, so a runner must not start. It requires this very process to appear in
// the table in the expected shape.
func PreflightPS(ctx context.Context) error {
	out, err := exec.CommandContext(ctx, "ps", "-A", "-o", "pid=,ppid=,pgid=,stat=,lstart=").Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return fmt.Errorf("runner preflight: `ps -A -o pid=,ppid=,pgid=,stat=,lstart=` failed: %v: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		return fmt.Errorf("runner preflight: a procps-compatible `ps` is required for process-tree teardown: %w", err)
	}
	self := strconv.Itoa(os.Getpid())
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 9 && f[0] == self {
			if _, e1 := strconv.Atoi(f[1]); e1 != nil {
				break
			}
			if _, e2 := strconv.Atoi(f[2]); e2 != nil {
				break
			}
			return nil
		}
	}
	return errors.New("runner preflight: `ps -A -o pid=,ppid=,pgid=,stat=,lstart=` did not list this process in the expected format; a procps-compatible ps is required")
}

// PreflightRepo verifies git is available, repo is a git work tree with at least
// one commit (the base every task worktree forks from), and the workspace root
// lies outside it (workspaces inside the source checkout would dirty it).
func PreflightRepo(ctx context.Context, repo, workspaceRoot string) error {
	if _, err := exec.LookPath("git"); err != nil {
		return fmt.Errorf("runner preflight: git is required: %w", err)
	}
	top, err := git(ctx, repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("runner preflight: --repo %q is not a git work tree: %w", repo, err)
	}
	if _, err := git(ctx, repo, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err != nil {
		return fmt.Errorf("runner preflight: --repo %q has no commit to fork task worktrees from", repo)
	}
	root, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return err
	}
	// Resolve the nearest existing ancestor, so a not-yet-created root is judged by where it will be.
	probe, tail := root, ""
	for {
		if r, err := filepath.EvalSymlinks(probe); err == nil {
			root = filepath.Join(r, tail)
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		tail = filepath.Join(filepath.Base(probe), tail)
		probe = parent
	}
	if real, err := filepath.EvalSymlinks(top); err == nil {
		top = real
	}
	if rel, err := filepath.Rel(top, root); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("runner preflight: --workspace-root %q lies inside the source repository %q; choose a directory outside it", workspaceRoot, repo)
	}
	return nil
}
