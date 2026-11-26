package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newManager(t *testing.T) (*WorktreeManager, string) {
	t.Helper()
	repo := newRepo(t)
	return &WorktreeManager{Repo: repo, Root: filepath.Join(t.TempDir(), "ws"), VerifyTimeout: 20 * time.Second}, repo
}

func TestProvisionIsIsolatedIdempotentAndLeavesTheSourceAlone(t *testing.T) {
	m, repo := newManager(t)
	ctx := context.Background()
	head := runGit(t, repo, "rev-parse", "HEAD")
	wt, err := m.Provision(ctx, "task_abc")
	if err != nil {
		t.Fatal(err)
	}
	if wt.Path != filepath.Join(m.Root, "task_abc") || wt.Branch != "wolong/task_abc" {
		t.Fatalf("worktree: %+v", wt)
	}
	if got, _ := wt.Head(ctx); got != head {
		t.Fatalf("worktree starts at %s, source HEAD is %s", got, head)
	}
	if base, err := wt.Base(ctx); err != nil || base != head {
		t.Fatalf("base = %s %v", base, err)
	}
	// work in the worktree: neither the source's tree, index nor HEAD moves
	if err := os.WriteFile(filepath.Join(wt.Path, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if dirty, err := wt.Dirty(ctx); err != nil || !dirty {
		t.Fatalf("dirty = %v %v", dirty, err)
	}
	runGit(t, wt.Path, "add", "-A")
	runGit(t, wt.Path, "commit", "-q", "-m", "work")
	if dirty, _ := wt.Dirty(ctx); dirty {
		t.Fatal("still dirty after commit")
	}
	paths, err := wt.ChangedPaths(ctx, head)
	if err != nil || len(paths) != 1 || paths[0] != "a.txt" {
		t.Fatalf("changed = %v %v", paths, err)
	}
	if got := runGit(t, repo, "rev-parse", "HEAD"); got != head {
		t.Fatalf("source HEAD moved to %s", got)
	}
	if st := runGit(t, repo, "status", "--porcelain"); st != "" {
		t.Fatalf("source dirty: %s", st)
	}
	// the base survives the source moving on
	if err := os.WriteFile(filepath.Join(repo, "later.txt"), []byte("l\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-q", "-m", "source moves on")
	if base, err := wt.Base(ctx); err != nil || base != head {
		t.Fatalf("base after the source advanced = %s %v, want %s", base, err, head)
	}
	// provisioning again resumes in place
	again, err := m.Provision(ctx, "task_abc")
	if err != nil {
		t.Fatal(err)
	}
	if h1, _ := again.Head(ctx); h1 == head {
		t.Fatal("a second Provision reset the worktree")
	}
	// a torn-down workspace (its directory removed) is recreated from the surviving branch
	if err := os.RemoveAll(wt.Path); err != nil {
		t.Fatal(err)
	}
	re, err := m.Provision(ctx, "task_abc")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(re.Path, "a.txt")); err != nil {
		t.Fatalf("the committed work did not survive the re-provision: %v", err)
	}
}

func TestProvisionRejectsUnsafeTaskIDsAndForeignDirectories(t *testing.T) {
	m, _ := newManager(t)
	ctx := context.Background()
	for _, bad := range []string{"", ".", "..", "../x", "a/b", "a b", "-rf", "x..y", "x.lock", strings.Repeat("a", 200)} {
		if _, err := m.Provision(ctx, bad); err == nil {
			t.Errorf("Provision(%q) succeeded", bad)
		}
	}
	// a directory that is not the task's worktree is never adopted
	if err := os.MkdirAll(filepath.Join(m.Root, "task_x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Provision(ctx, "task_x"); err == nil {
		t.Fatal("adopted a plain directory as a worktree")
	}
}

func TestVerifyReportsTheExitCodeTheRunnerObserved(t *testing.T) {
	m, _ := newManager(t)
	ctx := context.Background()
	wt, err := m.Provision(ctx, "task_v")
	if err != nil {
		t.Fatal(err)
	}
	r, err := wt.Verify(ctx, "echo hello; exit 0", nil)
	if err != nil || r.ExitCode != 0 || !strings.Contains(r.Digest, "hello") || !strings.Contains(r.Digest, "sha256=") {
		t.Fatalf("pass: %+v %v", r, err)
	}
	r, err = wt.Verify(ctx, "echo boom >&2; exit 7", nil)
	if err != nil || r.ExitCode != 7 || !strings.Contains(r.Digest, "boom") {
		t.Fatalf("fail: %+v %v", r, err)
	}
	// it runs inside the worktree
	r, err = wt.Verify(ctx, "test -f README.md", nil)
	if err != nil || r.ExitCode != 0 {
		t.Fatalf("cwd: %+v %v", r, err)
	}
	// output is bounded to a fixed-size digest
	r, err = wt.Verify(ctx, "yes x | head -c 2000000; exit 0", nil)
	if err != nil || r.ExitCode != 0 || len(r.Digest) > 600 {
		t.Fatalf("digest of a flood: %d bytes, %+v %v", len(r.Digest), r.ExitCode, err)
	}
	// a hung verification is a failure, not a hang
	m.VerifyTimeout = 300 * time.Millisecond
	r, err = wt.Verify(ctx, "sleep 30", nil)
	if err != nil || !r.TimedOut || r.ExitCode == 0 {
		t.Fatalf("timeout: %+v %v", r, err)
	}
	// a cancelled run is an error, never a verdict on the work
	cctx, cancel := context.WithCancel(ctx)
	m.VerifyTimeout = time.Minute
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	if _, err := wt.Verify(cctx, "sleep 30", nil); err == nil {
		t.Fatal("a cancelled verification returned a result")
	}
}
