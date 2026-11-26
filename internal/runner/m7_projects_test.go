package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/runner/inproc"
)

// releaseRepo is a repository whose checked-out HEAD (main) is NOT the branch the
// project builds on: "release" carries a commit main does not have.
func releaseRepo(t *testing.T) (repo, releaseTip string) {
	t.Helper()
	repo = newRepo(t)
	runGit(t, repo, "checkout", "-q", "-b", "release")
	if err := os.WriteFile(filepath.Join(repo, "RELEASE.md"), []byte("release notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-q", "-m", "release only")
	releaseTip = runGit(t, repo, "rev-parse", "HEAD")
	runGit(t, repo, "checkout", "-q", "main")
	return repo, releaseTip
}

// taskIn opens a write-authority task of another project's connection.
func (g *rig) taskIn(conn, ref, title string) string {
	g.t.Helper()
	r, err := g.env.E.IngestSignal(context.Background(), g.env.Signal(conn, contract.WorkRequested, "issue", ref, func(s *contract.NormalizedSignal) {
		s.UntrustedPayload.Title = title
	}))
	if err != nil || !r.Created || !r.WriteAuthority {
		g.t.Fatalf("task %s: %+v %v", ref, r, err)
	}
	return r.TaskID
}

func (g *rig) autostart(project string) {
	g.t.Helper()
	if err := g.env.E.SetStartPolicy(context.Background(), g.alice(), project, []contract.SignalKind{contract.WorkRequested}, true); err != nil {
		g.t.Fatal(err)
	}
}

// One runner, two independent projects: separate repositories, separate base
// branches, separate verification commands, built concurrently in isolated
// worktrees under one workspace root.
func TestOneRunnerBuildsTwoProjectsConcurrentlyInTheirOwnRepos(t *testing.T) {
	repoA := newRepo(t)
	repoB, releaseTip := releaseRepo(t)
	mainTipB := runGit(t, repoB, "rev-parse", "main")
	g := newRig(t, func(c *Config) {
		c.Projects = map[string]ProjectConfig{
			coretest.ProjA: {RepoPath: repoA, BaseBranch: "main", VerifyCmd: "test -f plain.txt && echo project-a"},
			coretest.ProjB: {RepoPath: repoB, BaseBranch: "release", VerifyCmd: "test -f RELEASE.md && test -f plain.txt && echo project-b"},
		}
	})
	g.autostart(coretest.ProjB)
	g.builder.set("FIXTURE_BUILD", "slowcommit")
	g.builder.set("FIXTURE_SLEEP", "1500ms")
	ta := g.taskIn(coretest.ConnA, "MP-A", "plain change")
	tb := g.taskIn(coretest.ConnB, "MP-B", "plain change")

	// both builders are running at the same time: neither task is done when the second launched
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for len(g.builder.launched()) < 2 {
		if err := g.r.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("two builders never ran at once: %d launches\nlog:\n%s", len(g.builder.launched()), g.log.String())
		case <-time.After(20 * time.Millisecond):
		}
	}
	if g.status(ta) == "done" || g.status(tb) == "done" {
		t.Fatal("a task finished before the other started: the projects did not run concurrently")
	}
	g.step(func() bool { return g.status(ta) == "done" && g.status(tb) == "done" })

	// each worktree lives under the one workspace root, forked from ITS project's base
	for task, want := range map[string]struct{ repo, verify, base string }{
		ta: {repoA, "test -f plain.txt && echo project-a", runGit(t, repoA, "rev-parse", "main")},
		tb: {repoB, "test -f RELEASE.md && test -f plain.txt && echo project-b", releaseTip},
	} {
		wt := filepath.Join(g.root, task)
		if got := runGit(t, wt, "rev-parse", "--abbrev-ref", "HEAD"); got != "wolong/"+task {
			t.Fatalf("%s: worktree branch %q", task, got)
		}
		if got := runGit(t, want.repo, "rev-parse", "--verify", "wolong/"+task+"^{commit}"); got == "" {
			t.Fatalf("%s: the branch is not in its project's repository", task)
		}
		if got := runGit(t, wt, "merge-base", "HEAD", want.base); got != want.base {
			t.Fatalf("%s: forked from %s, want %s", task, got, want.base)
		}
		if got := g.str(`SELECT verify_cmd FROM task_facts WHERE task_id=? AND verify_exit_code=0`, task); got != want.verify {
			t.Fatalf("%s: verified with %q, want %q", task, got, want.verify)
		}
		// the change is measured against the project's base branch, not its checked-out HEAD
		if got := g.str(`SELECT changed_paths_json FROM task_facts WHERE task_id=?`, task); got != `["plain.txt"]` {
			t.Fatalf("%s: changed paths %s", task, got)
		}
	}
	if _, err := os.Stat(filepath.Join(g.root, tb, "RELEASE.md")); err != nil {
		t.Fatalf("project B's worktree is not on its release branch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(g.root, ta, "RELEASE.md")); err == nil {
		t.Fatal("project A's worktree carries project B's files")
	}
	// neither source checkout was touched, and the default repository was never used
	for _, repo := range []string{repoA, repoB, g.repo} {
		if st := runGit(t, repo, "status", "--porcelain"); st != "" {
			t.Fatalf("%s is dirty:\n%s", repo, st)
		}
	}
	if got := runGit(t, repoB, "rev-parse", "main"); got != mainTipB {
		t.Fatal("project B's main moved")
	}
	if got := runGit(t, g.repo, "branch", "--list", "wolong/*"); got != "" {
		t.Fatalf("the default repository got task branches: %q", got)
	}
	for _, spec := range g.builder.launched() {
		if filepath.Dir(spec.Workdir) != g.root {
			t.Fatalf("builder workdir %q is not <workspaceRoot>/<taskID>", spec.Workdir)
		}
	}
}

// Projects alone, with no default repository: a task of a project nobody
// configured is left alone (said once in the log) and never run in another
// project's repository, while the configured project is served.
func TestProjectsWithoutADefaultSkipUnconfiguredProjects(t *testing.T) {
	repoA := newRepo(t)
	g := newRig(t, func(c *Config) {
		c.Repo, c.VerifyCmd = "", ""
		c.Projects = map[string]ProjectConfig{coretest.ProjA: {RepoPath: repoA, VerifyCmd: "test -f plain.txt"}}
	})
	g.autostart(coretest.ProjB)
	ta := g.task("UC-A", "plain change")
	tb := g.taskIn(coretest.ConnB, "UC-B", "plain change")

	g.step(func() bool { return g.status(ta) == "done" })
	g.step(func() bool { return true })
	if g.status(tb) == "done" || g.count(`SELECT COUNT(*) FROM task_facts WHERE task_id=?`, tb) != 0 {
		t.Fatal("an unconfigured project's task was run")
	}
	for _, d := range []*fixtureDriver{g.builder, g.checker} {
		for _, s := range d.launched() {
			if s.TaskID == tb {
				t.Fatalf("a seat was launched for the unconfigured project: %+v", s)
			}
		}
	}
	if n := strings.Count(g.log.String(), "has no configured repository"); n != 1 {
		t.Fatalf("the skip was logged %d times, want once:\n%s", n, g.log.String())
	}
}

// A project's scout is pinned to ITS repository's base branch, reads in its
// repository, and is told where to read when the checkout is on another branch.
func TestScoutOfAProjectUsesItsRepoAndBaseBranch(t *testing.T) {
	repoB, releaseTip := releaseRepo(t)
	g := newRig(t, func(c *Config) {
		c.Projects = map[string]ProjectConfig{coretest.ProjB: {RepoPath: repoB, BaseBranch: "release", VerifyCmd: "true"}}
	})
	task, _ := g.gatedTask("MPS-1")
	g.step(g.scouted(task))
	if got := g.str(`SELECT snapshot_ref FROM seat_slots WHERE task_id=? AND seat_id='scout'`, task); got != releaseTip {
		t.Fatalf("scout pinned to %q, want the release tip %s", got, releaseTip)
	}
	ls := g.checker.launched()
	// the scout reads a detached checkout of the pinned commit of ITS project's repository, not the repository itself
	if slot := g.str(`SELECT slot_id FROM seat_slots WHERE task_id=? AND seat_id='scout'`, task); len(ls) != 1 || ls[0].Workdir != filepath.Join(g.root, "_snapshots", slot) || !ls[0].Authority.ReadOnly {
		t.Fatalf("scout launch: %+v", ls)
	}
	if !strings.Contains(ls[0].Prompt, "built on branch release") {
		t.Fatalf("the scout is not told its base branch:\n%s", ls[0].Prompt)
	}
}

func TestNewResolvesProjectsAndRejectsUnusableOnes(t *testing.T) {
	g := newRig(t)
	base := Config{Core: inproc.New(g.env.E, "h"), Registry: harness.NewRegistry(), HostID: "h", WorkspaceRoot: "/w"}
	with := func(mut func(*Config)) Config { c := base; mut(&c); return c }
	for name, c := range map[string]Config{
		"projects alone":                with(func(c *Config) { c.Projects = map[string]ProjectConfig{"p": {RepoPath: "/r", VerifyCmd: "true"}} }),
		"a project borrows the default": with(func(c *Config) { c.VerifyCmd = "true"; c.Projects = map[string]ProjectConfig{"p": {RepoPath: "/r"}} }),
		"projects and a default": with(func(c *Config) {
			c.Repo, c.VerifyCmd = "/d", "true"
			c.Projects = map[string]ProjectConfig{"p": {RepoPath: "/r"}}
		}),
	} {
		if _, err := New(c); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, c := range map[string]Config{
		"nothing to run in":        with(func(c *Config) {}),
		"no repo path":             with(func(c *Config) { c.Projects = map[string]ProjectConfig{"p": {VerifyCmd: "true"}} }),
		"no verification anywhere": with(func(c *Config) { c.Projects = map[string]ProjectConfig{"p": {RepoPath: "/r"}} }),
		"blank verification":       with(func(c *Config) { c.Projects = map[string]ProjectConfig{"p": {RepoPath: "/r", VerifyCmd: "  "}} }),
		"an empty project id":      with(func(c *Config) { c.Projects = map[string]ProjectConfig{"": {RepoPath: "/r", VerifyCmd: "true"}} }),
		"a base branch that is a flag": with(func(c *Config) {
			c.Projects = map[string]ProjectConfig{"p": {RepoPath: "/r", VerifyCmd: "true", BaseBranch: "--force"}}
		}),
		"a default base without a repo": with(func(c *Config) {
			c.BaseBranch = "main"
			c.Projects = map[string]ProjectConfig{"p": {RepoPath: "/r", VerifyCmd: "true"}}
		}),
		"a default repo with no command": with(func(c *Config) { c.Repo = "/d" }),
	} {
		if _, err := New(c); err == nil {
			t.Errorf("%s: New accepted the config", name)
		}
	}
}

func TestPreflightProjectsNamesTheBadProject(t *testing.T) {
	ctx := context.Background()
	good, _ := releaseRepo(t)
	root := filepath.Join(t.TempDir(), "ws")
	ok := map[string]ProjectConfig{"proj_ok": {RepoPath: good, BaseBranch: "release"}, "proj_main": {RepoPath: good}}
	if err := PreflightProjects(ctx, ok, root); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		pc   ProjectConfig
		want string
	}{
		"not a repository":    {ProjectConfig{RepoPath: t.TempDir()}, "not a git work tree"},
		"no such base branch": {ProjectConfig{RepoPath: good, BaseBranch: "nope"}, `no base branch "nope"`},
		"flag as a branch":    {ProjectConfig{RepoPath: good, BaseBranch: "--all"}, "invalid base branch"},
		"workspaces inside":   {ProjectConfig{RepoPath: good}, "inside the source repository"},
	} {
		wsRoot := root
		if name == "workspaces inside" {
			wsRoot = filepath.Join(good, "ws")
		}
		err := PreflightProjects(ctx, map[string]ProjectConfig{"proj_bad": tc.pc}, wsRoot)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), `"proj_bad"`) {
			t.Errorf("%s: err = %v, want it to name proj_bad and contain %q", name, err, tc.want)
		}
	}
	// the default repository's own preflight keeps its wording and gains the base-branch check
	if err := PreflightBase(ctx, good, "release", root); err != nil {
		t.Fatal(err)
	}
	if err := PreflightBase(ctx, good, "nope", root); err == nil || !strings.Contains(err.Error(), `--repo`) {
		t.Fatalf("err = %v", err)
	}
}

// Two projects pointing at the SAME repository share one lock, however each
// spells the path: its root, a trailing slash, a symlink to it, a directory
// inside it, or a linked worktree of it. A different repository never shares it.
func TestManagersOfOneRepositoryShareALock(t *testing.T) {
	repo := newRepo(t)
	sub := filepath.Join(repo, "pkg", "inner")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(t.TempDir(), "linked-worktree")
	runGit(t, repo, "worktree", "add", "-q", "-b", "side", linked)
	keyOf := func(p string) string {
		k, isGit := repoLockKey(p)
		if !isGit {
			t.Fatalf("%s is not a git repository", p)
		}
		return k
	}
	want := keyOf(repo)
	for name, spelled := range map[string]string{"trailing slash": repo + "/", "subdirectory": sub, "symlink": link, "linked worktree": linked} {
		if got := keyOf(spelled); got != want {
			t.Errorf("%s: key %q, want %q", name, got, want)
		}
	}
	otherRepo := newRepo(t)
	if keyOf(otherRepo) == want {
		t.Fatal("a different repository shares the key")
	}
	// the manager's own lock: held through the root, blocks a manager rooted in a subdirectory
	a := &WorktreeManager{Repo: repo, Root: t.TempDir()}
	b := &WorktreeManager{Repo: sub, Root: t.TempDir(), BaseBranch: "main"}
	other := &WorktreeManager{Repo: otherRepo, Root: t.TempDir()}
	done := make(chan struct{})
	mustLock := func(m *WorktreeManager) func() {
		t.Helper()
		unlock, err := m.lock(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return unlock
	}
	release := mustLock(a)
	go func() { defer close(done); defer mustLock(b)() }()
	select {
	case <-done:
		t.Fatal("a manager rooted in a subdirectory took the lock while the root's was held")
	case <-time.After(300 * time.Millisecond):
	}
	mustLock(other)() // a different repository is never blocked
	release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the lock was never released")
	}
	// a path that is not a repository yet falls back to its own real path
	notRepo := t.TempDir()
	if got, isGit := repoLockKey(notRepo); isGit || got == want || got == "" {
		t.Fatalf("fallback key %q (isGit %v)", got, isGit)
	}
}
