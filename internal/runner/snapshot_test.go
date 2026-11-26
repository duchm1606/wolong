package runner

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// commitOn makes a commit on a new branch of repo that main does not have and
// returns its id; the checked-out HEAD stays where it was.
func commitOn(t *testing.T, repo, branch, file string) string {
	t.Helper()
	wt := filepath.Join(t.TempDir(), "side")
	runGit(t, repo, "worktree", "add", "-q", "-b", branch, wt)
	if err := os.WriteFile(filepath.Join(wt, file), []byte("side\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wt, "add", "-A")
	runGit(t, wt, "commit", "-q", "-m", "side commit "+file)
	return runGit(t, wt, "rev-parse", "HEAD")
}

// A snapshot is exactly the commit it was pinned to, detached, under
// <root>/_snapshots/<slot>: not the repository's HEAD, not a task's directory.
func TestCheckoutSnapshotChecksOutExactlyTheCommit(t *testing.T) {
	repo := newRepo(t)
	srcHead := runGit(t, repo, "rev-parse", "HEAD")
	side := commitOn(t, repo, "feature", "only-on-feature.txt")
	m := &WorktreeManager{Repo: repo, Root: filepath.Join(t.TempDir(), "workspaces")}

	snap, err := m.CheckoutSnapshot(context.Background(), "slot_abc123", side)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(m.Root, "_snapshots", "slot_abc123"); snap.Path != want {
		t.Fatalf("path %q, want %q", snap.Path, want)
	}
	if got := runGit(t, snap.Path, "rev-parse", "HEAD"); got != side || snap.Commit != side {
		t.Fatalf("snapshot at %s (Commit %s), want %s", got, snap.Commit, side)
	}
	if _, err := os.Stat(filepath.Join(snap.Path, "only-on-feature.txt")); err != nil {
		t.Fatalf("the pinned commit's file is missing: %v", err)
	}
	if branch := runGit(t, snap.Path, "rev-parse", "--abbrev-ref", "HEAD"); branch != "HEAD" {
		t.Fatalf("a snapshot must be detached, it is on %q", branch)
	}
	if got := runGit(t, repo, "rev-parse", "HEAD"); got != srcHead {
		t.Fatalf("the source HEAD moved: %s -> %s", srcHead, got)
	}
	// it never collides with a task's workspace, and a task id cannot even name _snapshots
	if err := validTaskID(SnapshotDir); err == nil {
		t.Fatal("a task id may be named like the snapshot directory")
	}
	// the same slot again (a crashed run left the directory behind) is replaced, not refused
	if _, err := m.CheckoutSnapshot(context.Background(), "slot_abc123", side); err != nil {
		t.Fatalf("re-checkout: %v", err)
	}
	snap.Remove(context.Background())
	if _, err := os.Stat(snap.Path); err == nil {
		t.Fatal("Remove left the checkout behind")
	}
	if out := runGit(t, repo, "worktree", "list", "--porcelain"); strings.Contains(out, "_snapshots") {
		t.Fatalf("the snapshot is still registered:\n%s", out)
	}
}

// Fail closed: nothing but a full commit id that the repository has is checked
// out, and there is no fallback to HEAD (or to anything else).
func TestCheckoutSnapshotFailsClosedAndNeverFallsBackToHead(t *testing.T) {
	repo := newRepo(t)
	head := runGit(t, repo, "rev-parse", "HEAD")
	m := &WorktreeManager{Repo: repo, Root: filepath.Join(t.TempDir(), "workspaces")}
	missing := strings.Repeat("ab", 20)
	for name, ref := range map[string]string{
		"empty":              "",
		"blank":              "   ",
		"HEAD":               "HEAD",
		"a branch":           "main",
		"an abbreviation":    head[:10],
		"a flag":             "--detach",
		"a missing commit":   missing,
		"an upper-case id":   strings.ToUpper(head),
		"a revision suffix":  head + "~1",
		"two ids":            head + " " + head,
		"a missing 64 id":    strings.Repeat("0", 64),
		"a path-ish ref":     "../" + head,
		"a tree-ish":         head + "^{tree}",
		"a trailing newline": head + "\n\n--force",
	} {
		snap, err := m.CheckoutSnapshot(context.Background(), "slot_x", ref)
		if err == nil {
			t.Errorf("%s: %q was checked out at %s", name, ref, snap.Path)
			continue
		}
	}
	if _, err := os.Stat(m.SnapshotPath("slot_x")); err == nil {
		t.Fatal("a refused snapshot left a directory behind")
	}
	if _, err := m.CheckoutSnapshot(context.Background(), "", head); err == nil {
		t.Error("an empty slot id names the snapshot directory itself")
	}
	if _, err := m.CheckoutSnapshot(context.Background(), "../escape", head); err == nil {
		t.Error("a slot id steered the checkout out of the snapshot directory")
	}
	if _, err := m.CheckoutSnapshot(context.Background(), "slot_x", ""); err != ErrNoSnapshotRef {
		t.Errorf("an empty ref: %v, want ErrNoSnapshotRef", err)
	}
}

// What holds the repository lock in another PROCESS excludes this one. The
// helper below is this very test binary re-run to hold the lock for a while.
func TestRepoLockExcludesAnotherProcess(t *testing.T) {
	repo := newRepo(t)
	key, isGit := repoLockKey(repo)
	if !isGit {
		t.Fatal("not a repository")
	}
	lockPath := filepath.Join(key, repoLockFile)
	cmd := exec.Command(os.Args[0], "-test.run=^TestRepoLockHelperProcess$")
	cmd.Env = append(os.Environ(), "WOLONG_TEST_LOCK_HELPER="+lockPath)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || !strings.Contains(line, "locked") {
		t.Fatalf("the helper did not take the lock: %q %v", line, err)
	}

	// While it holds the lock, a manager of the same repository cannot take it ...
	m := &WorktreeManager{Repo: repo, Root: t.TempDir()}
	short, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if unlock, err := m.lock(short); err == nil {
		unlock()
		t.Fatal("the lock was taken while another process held it")
	}
	// ... and does once that process is gone (the kernel drops a dead holder's lock).
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	long, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	unlock, err := m.lock(long)
	if err != nil {
		t.Fatalf("the lock of a dead process was never released: %v", err)
	}
	unlock()
}

func TestRepoLockHelperProcess(t *testing.T) {
	path := os.Getenv("WOLONG_TEST_LOCK_HELPER")
	if path == "" {
		t.Skip("only runs as the helper of TestRepoLockExcludesAnotherProcess")
	}
	unlock, err := flockFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	os.Stdout.WriteString("locked\n")
	time.Sleep(time.Minute)
}
