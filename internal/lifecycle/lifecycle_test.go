//go:build unix

package lifecycle

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The helper process pattern: the test binary re-executes itself as a real
// worker. mode=worker starts a plain child in its own group and a grandchild
// that escapes the group with setsid AND ignores SIGTERM (only SIGKILL ends it).
func TestMain(m *testing.M) {
	switch os.Getenv("WOLONG_LIFECYCLE_HELPER") {
	case "worker":
		child := exec.Command("sleep", "300")
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		esc := exec.Command(os.Args[0])
		esc.Env = append(os.Environ(), "WOLONG_LIFECYCLE_HELPER=escapee")
		esc.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := esc.Start(); err != nil {
			os.Exit(2)
		}
		// An orphan: its parent exits at once, so it is re-parented to init but stays in the group.
		o, err := exec.Command("sh", "-c", "sleep 302 </dev/null >/dev/null 2>&1 & echo $!").Output()
		if err != nil {
			os.Exit(2)
		}
		fmt.Printf("%d %d %s\n", child.Process.Pid, esc.Process.Pid, strings.TrimSpace(string(o)))
		time.Sleep(300 * time.Second)
		os.Exit(0)
	case "escapee":
		signal.Ignore(syscall.SIGTERM)
		time.Sleep(300 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type worker struct {
	root, child, escapee, orphan int
	cmd                          *exec.Cmd
}

func startWorker(t *testing.T) worker {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "WOLONG_LIFECYCLE_HELPER=worker")
	Isolate(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w := worker{root: cmd.Process.Pid, cmd: cmd}
	go cmd.Wait() // reap the root so it never lingers as a zombie
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("worker did not report its children: %v", err)
	}
	f := strings.Fields(line)
	w.child, _ = strconv.Atoi(f[0])
	w.escapee, _ = strconv.Atoi(f[1])
	w.orphan, _ = strconv.Atoi(f[2])
	t.Cleanup(func() { // belt and braces: only processes this test started
		for _, p := range w.all() {
			_ = syscall.Kill(p, syscall.SIGKILL)
		}
	})
	return w
}

func isAlive(pid int) bool {
	for _, p := range processTable(context.Background()) {
		if p.pid == pid {
			return !p.zombie
		}
	}
	return false
}

func (w worker) all() []int { return []int{w.root, w.child, w.escapee, w.orphan} }

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func worktree(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "wt")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "wip.txt"), []byte("work"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Real isolated child and grandchild processes (one escaped the group with
// setsid and ignores SIGTERM) are all dead, verified, before the worktree goes;
// and the checkpoint ran first, while every process was still alive.
func TestTeardownCheckpointsThenKillsWholeTreeThenRemovesWorktree(t *testing.T) {
	w := startWorker(t)
	for _, p := range w.all() {
		if !isAlive(p) {
			t.Fatalf("fixture pid %d is not alive", p)
		}
	}
	dir := worktree(t)
	var aliveAtCheckpoint, dirAtCheckpoint bool
	ck := CheckpointFunc(func(ctx context.Context) (CheckpointInfo, error) {
		aliveAtCheckpoint = isAlive(w.root) && isAlive(w.child) && isAlive(w.escapee) && isAlive(w.orphan)
		_, err := os.Stat(filepath.Join(dir, "sub", "wip.txt"))
		dirAtCheckpoint = err == nil
		return CheckpointInfo{WIPBranch: "wip/x", NativeSessionID: "sess_1", Summary: "saved"}, nil
	})
	rep, err := Teardown(context.Background(), Spec{Workdir: dir, RootPIDs: []int{w.root}, Checkpointer: ck, TermGrace: 300 * time.Millisecond, KillWait: 5 * time.Second})
	if err != nil {
		t.Fatalf("teardown: %v", err)
	}
	if !aliveAtCheckpoint || !dirAtCheckpoint {
		t.Fatalf("the checkpoint must run BEFORE anything is killed or deleted (alive=%v dir=%v)", aliveAtCheckpoint, dirAtCheckpoint)
	}
	if rep.Checkpoint.WIPBranch != "wip/x" || !rep.Removed {
		t.Fatalf("report %+v", rep)
	}
	for _, p := range w.all() {
		if isAlive(p) {
			t.Fatalf("pid %d survived teardown", p)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("worktree still present: %v", err)
	}
	if len(rep.Signalled) < 4 {
		t.Fatalf("signalled %v, want root, child, the setsid escapee and the orphan in the group", rep.Signalled)
	}
}

// A failed checkpoint aborts the teardown: nothing is signalled, nothing deleted.
func TestCheckpointFailureLeavesProcessesAndWorktreeUntouched(t *testing.T) {
	w := startWorker(t)
	dir := worktree(t)
	boom := errors.New("push rejected")
	_, err := Teardown(context.Background(), Spec{Workdir: dir, RootPIDs: []int{w.root},
		Checkpointer: CheckpointFunc(func(context.Context) (CheckpointInfo, error) { return CheckpointInfo{}, boom })})
	var ce *CheckpointError
	if !errors.As(err, &ce) || !errors.Is(err, boom) {
		t.Fatalf("want a CheckpointError wrapping the cause, got %v", err)
	}
	for _, p := range w.all() {
		if !isAlive(p) {
			t.Fatalf("pid %d was killed although the checkpoint failed", p)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "sub", "wip.txt")); err != nil {
		t.Fatalf("worktree was touched: %v", err)
	}
}

func TestTeardownValidatesBeforeDoingAnyWork(t *testing.T) {
	called := false
	ck := CheckpointFunc(func(context.Context) (CheckpointInfo, error) { called = true; return CheckpointInfo{}, nil })
	if _, err := Teardown(context.Background(), Spec{Workdir: worktree(t)}); !errors.Is(err, ErrNoCheckpointer) {
		t.Fatalf("no checkpointer: %v", err)
	}
	for _, bad := range []string{"", "relative/dir", "/", "/tmp", "/tmp/../etc"} {
		if _, err := Teardown(context.Background(), Spec{Workdir: bad, Checkpointer: ck}); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("workdir %q: want ErrUnsafePath, got %v", bad, err)
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		if _, err := Teardown(context.Background(), Spec{Workdir: home, Checkpointer: ck}); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("home directory: %v", err)
		}
	}
	for _, pid := range []int{0, 1, os.Getpid(), os.Getppid()} {
		if _, err := Teardown(context.Background(), Spec{Workdir: worktree(t), RootPIDs: []int{pid}, Checkpointer: ck}); err == nil {
			t.Fatalf("pid %d must be refused", pid)
		}
	}
	if called {
		t.Fatal("the checkpointer ran for a request that failed validation")
	}
}

func TestCheckRemovableConfinementAndSymlinks(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "a", "wt")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CheckRemovable(inside, root); err != nil {
		t.Fatalf("inside the root: %v", err)
	}
	if err := CheckRemovable(root, root); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("the root itself must be refused: %v", err)
	}
	outside := worktree(t)
	if err := CheckRemovable(outside, root); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("outside the root: %v", err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := CheckRemovable(link, root); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("a symlink must be refused: %v", err)
	}
	// Already reclaimed is fine (idempotent archive retry).
	if err := CheckRemovable(filepath.Join(root, "gone"), root); err != nil {
		t.Fatalf("missing dir: %v", err)
	}
}

// KillTree on an already-dead tree is a clean no-op, and a child that
// ignores SIGTERM is ended by SIGKILL.
func TestKillTreeEscalatesAndIsIdempotent(t *testing.T) {
	w := startWorker(t)
	if _, err := KillTree(context.Background(), w.root, 200*time.Millisecond, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	for _, p := range w.all() {
		if isAlive(p) {
			t.Fatalf("pid %d alive", p)
		}
	}
	waitUntil(t, "root reaped", func() bool { return !isAlive(w.root) })
	if pids, err := KillTree(context.Background(), w.root, 100*time.Millisecond, time.Second); err != nil || len(pids) != 0 {
		t.Fatalf("second kill: %v %v", pids, err)
	}
}

// A worktree is never deleted out from under a process that could not be killed.
func TestSurvivingProcessKeepsTheWorktree(t *testing.T) {
	orig := killTree
	killTree = func(context.Context, int, time.Duration, time.Duration) ([]int, error) {
		return []int{4242}, ErrSurvivors
	}
	defer func() { killTree = orig }()
	dir := worktree(t)
	rep, err := Teardown(context.Background(), Spec{Workdir: dir, RootPIDs: []int{os.Getpid() + 100000},
		Checkpointer: CheckpointFunc(func(context.Context) (CheckpointInfo, error) { return CheckpointInfo{}, nil })})
	if !errors.Is(err, ErrSurvivors) || rep.Removed {
		t.Fatalf("err=%v report=%+v", err, rep)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub", "wip.txt")); err != nil {
		t.Fatalf("worktree deleted under a live process: %v", err)
	}
}
