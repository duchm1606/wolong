//go:build unix

package lifecycle

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// proc is one row of the process table.
type proc struct {
	pid, ppid, pgid int
	zombie          bool
	start           string // lstart: guards against PID reuse
}

// Isolate puts cmd in a process group of its own, so the worker's whole tree
// can be signalled as one. Call it before cmd.Start.
func Isolate(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// processTable is every process (`ps -A`, on macOS and Linux); nil when it cannot be read.
func processTable(ctx context.Context) []proc {
	out, err := exec.CommandContext(ctx, "ps", "-A", "-o", "pid=,ppid=,pgid=,stat=,lstart=").Output()
	if err != nil {
		return nil
	}
	var rows []proc
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 9 {
			continue
		}
		pid, e1 := strconv.Atoi(f[0])
		ppid, e2 := strconv.Atoi(f[1])
		pgid, e3 := strconv.Atoi(f[2])
		if e1 != nil || e2 != nil || e3 != nil {
			continue
		}
		rows = append(rows, proc{pid: pid, ppid: ppid, pgid: pgid, zombie: strings.HasPrefix(f[3], "Z"), start: strings.Join(f[4:], " ")})
	}
	return rows
}

// descendants returns root, every member of root's process group, and
// everything below any of them, following parent links.
//
// root being absent from the table does NOT mean the tree is gone: a worker
// that exited at once (or was killed) leaves its children running in the group
// it led, and the kernel keeps that group id reserved while any member lives.
// So the group is found by pgid == root whether or not the root process is
// still listed. Processes that escaped the group with setsid are still found
// through their parent links while the parent lives, which is why the tree is
// snapshotted before the first signal.
func descendants(table []proc, root int) []proc {
	byPPID := map[int][]proc{}
	var rootProc *proc
	for i, p := range table {
		byPPID[p.ppid] = append(byPPID[p.ppid], p)
		if p.pid == root {
			rootProc = &table[i]
		}
	}
	seen := map[int]bool{}
	var out []proc
	var walk func(p proc)
	walk = func(p proc) {
		if seen[p.pid] {
			return
		}
		seen[p.pid] = true
		out = append(out, p)
		for _, c := range byPPID[p.pid] {
			walk(c)
		}
	}
	// A root that is itself a group member only counts as the group's leader
	// when it leads it (pgid == pid); a root living in someone else's group
	// must not drag that whole group in.
	leader := rootProc == nil || rootProc.pgid == rootProc.pid
	if rootProc != nil {
		walk(*rootProc)
	}
	if leader {
		for _, p := range table {
			if p.pgid == root {
				walk(p)
			}
		}
	}
	return out
}

func checkKillable(pid int) error {
	if pid <= 1 || pid == os.Getpid() || pid == os.Getppid() {
		return fmt.Errorf("lifecycle: refusing to signal pid %d", pid)
	}
	return nil
}

// alive: the process exists and is not a zombie awaiting reaping.
func alive(table []proc, p proc) bool {
	for _, q := range table {
		if q.pid == p.pid && q.start == p.start {
			return !q.zombie
		}
	}
	return false
}

func signalAll(group []int, tree []proc, sig syscall.Signal) {
	own := syscall.Getpgrp()
	for _, g := range group {
		if g > 1 && g != own {
			_ = syscall.Kill(-g, sig)
		}
	}
	for _, p := range tree {
		if p.pid > 1 && p.pid != os.Getpid() {
			_ = syscall.Kill(p.pid, sig)
		}
	}
}

// KillTree terminates root and every descendant: SIGTERM first (to the
// worker's process group and to each member individually, which catches
// children that moved to a session of their own), then SIGKILL for whatever
// is left after grace, then verifies by re-reading the process table that
// nothing of the tree is alive. It returns the PIDs it signalled. A process
// that survives SIGKILL for kill-wait is an error (ErrSurvivors).
func KillTree(ctx context.Context, root int, grace, wait time.Duration) ([]int, error) {
	if err := checkKillable(root); err != nil {
		return nil, err
	}
	if grace <= 0 {
		grace = 2 * time.Second
	}
	if wait <= 0 {
		wait = 5 * time.Second
	}
	table := processTable(ctx)
	if table == nil {
		return nil, fmt.Errorf("lifecycle: cannot read the process table")
	}
	tree := descendants(table, root)
	if len(tree) == 0 {
		return nil, nil // already gone
	}
	var pids []int
	groups := map[int]bool{}
	for _, p := range tree {
		pids = append(pids, p.pid)
		if p.pgid == root {
			groups[p.pgid] = true
		}
	}
	var group []int
	for g := range groups {
		group = append(group, g)
	}
	signalAll(group, tree, syscall.SIGTERM)

	survivors := func() []proc {
		now := processTable(ctx)
		var left []proc
		for _, p := range tree {
			if alive(now, p) {
				left = append(left, p)
			}
		}
		return left
	}
	waitDead := func(d time.Duration) []proc {
		deadline := time.Now().Add(d)
		for {
			left := survivors()
			if len(left) == 0 || time.Now().After(deadline) || ctx.Err() != nil {
				return left
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	left := waitDead(grace)
	if len(left) == 0 {
		return pids, nil
	}
	// Children spawned during the grace period are part of the tree too.
	if more := descendants(processTable(ctx), root); len(more) > 0 {
		known := map[int]bool{}
		for _, p := range tree {
			known[p.pid] = true
		}
		for _, p := range more {
			if !known[p.pid] {
				tree, left = append(tree, p), append(left, p)
				pids = append(pids, p.pid)
			}
		}
	}
	signalAll(group, left, syscall.SIGKILL)
	if left = waitDead(wait); len(left) > 0 {
		return pids, fmt.Errorf("%w: %d of %d still alive", ErrSurvivors, len(left), len(tree))
	}
	return pids, nil
}
