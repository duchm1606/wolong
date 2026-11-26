package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPreflightPSWorksOnThisHost(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := PreflightPS(ctx); err != nil {
		t.Fatal(err)
	}
	// a ps that is not procps-compatible (here: one that lists nothing) fails fast
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte("#!/bin/sh\necho 'not a process table'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := PreflightPS(ctx); err == nil || !strings.Contains(err.Error(), "procps-compatible") {
		t.Fatalf("an unusable ps was accepted: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := PreflightPS(ctx); err == nil {
		t.Fatal("a failing ps was accepted")
	}
	if err := os.Remove(filepath.Join(dir, "ps")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir) // no ps at all
	if err := PreflightPS(ctx); err == nil {
		t.Fatal("a missing ps was accepted")
	}
}

func TestPreflightRepo(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	out := filepath.Join(t.TempDir(), "ws")
	if err := PreflightRepo(ctx, repo, out); err != nil {
		t.Fatal(err)
	}
	if err := PreflightRepo(ctx, t.TempDir(), out); err == nil || !strings.Contains(err.Error(), "not a git work tree") {
		t.Fatalf("a plain directory: %v", err)
	}
	empty := t.TempDir()
	runGit(t, empty, "init", "-q", "-b", "main")
	if err := PreflightRepo(ctx, empty, out); err == nil || !strings.Contains(err.Error(), "no commit") {
		t.Fatalf("a repo with no commit: %v", err)
	}
	if err := PreflightRepo(ctx, repo, filepath.Join(repo, "deep", "ws")); err == nil || !strings.Contains(err.Error(), "inside the source repository") {
		t.Fatalf("a workspace root inside the repo: %v", err)
	}
	// a link out of the repo does not hide that the root is inside it
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	if err := PreflightRepo(ctx, repo, filepath.Join(link, "ws")); err == nil {
		t.Fatal("a workspace root reached through a symlink into the repo was accepted")
	}
}
