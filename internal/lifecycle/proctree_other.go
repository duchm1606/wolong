//go:build !unix

package lifecycle

import (
	"context"
	"os/exec"
	"time"
)

// Isolate is a no-op where process groups are unavailable.
func Isolate(cmd *exec.Cmd) {}

func checkKillable(pid int) error { return nil }

// KillTree is unsupported on this platform: Teardown fails closed rather than
// deleting a worktree it could not clear of processes.
func KillTree(ctx context.Context, root int, grace, wait time.Duration) ([]int, error) {
	return nil, ErrUnsupported
}
