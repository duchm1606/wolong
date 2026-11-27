package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/harness"
)

// deliveryRig is a rig whose project opted in to delivery. Verification appends a
// line to a log and then checks what a plain or a danger task builds, so a test can
// count how often it ran.
type deliveryRig struct {
	*rig
	verifyLog string
}

func newDeliveryRig(t *testing.T, mode, hook string, verifyExtra string, mut ...func(*Config)) *deliveryRig {
	t.Helper()
	log := filepath.Join(t.TempDir(), "verify.log")
	verify := "echo ran >> " + log + "; test -f plain.txt -o -f danger.txt -o -f fix-danger.txt"
	if verifyExtra != "" {
		verify += " && " + verifyExtra
	}
	cfgs := append([]func(*Config){func(c *Config) {
		c.DeliveryMode, c.DeliveryHook, c.BaseBranch, c.VerifyCmd = mode, hook, "main", verify
	}}, mut...)
	return &deliveryRig{rig: newRig(t, cfgs...), verifyLog: log}
}

func (d *deliveryRig) verifyRuns() int {
	raw, _ := os.ReadFile(d.verifyLog)
	return strings.Count(string(raw), "ran")
}

// advanceBaseOnce makes the source repository's main move ahead, exactly once, at
// the moment the reviewer of the task's commit starts: the task was built on the
// old main, so accepting it afterwards means rebasing it. It returns the new tip.
func (d *deliveryRig) advanceBaseOnce(file, content string) *string {
	var tip string
	var once bool
	d.wrapDrivers(&m9Driver{}, &m9Driver{before: func(harness.SeatSpec) {
		if once {
			return
		}
		once = true
		if err := os.WriteFile(filepath.Join(d.repo, file), []byte(content), 0o644); err != nil {
			d.t.Error(err)
			return
		}
		runGit(d.t, d.repo, "add", "-A")
		runGit(d.t, d.repo, "commit", "-q", "-m", "base moves on: "+file)
		tip = runGit(d.t, d.repo, "rev-parse", "HEAD")
	}})
	return &tip
}

func (d *deliveryRig) reviewedCommit(task string) string {
	return d.str(`SELECT commit_sha FROM task_facts WHERE task_id=? ORDER BY rowid DESC LIMIT 1`, task)
}

func (d *deliveryRig) completedSummary(task string) string {
	return strings.Join(d.events(task, "task.completed"), "\n")
}

// ---- disabled by default -----------------------------------------------------------

func TestDeliveryIsOffByDefault(t *testing.T) {
	g := newRig(t, func(c *Config) { c.BaseBranch = "main" })
	before := runGit(t, g.repo, "rev-parse", "main")
	task := g.task("M9-V1", "plain change")

	g.step(func() bool { return g.status(task) == "done" })

	if got := runGit(t, g.repo, "rev-parse", "main"); got != before {
		t.Fatalf("main moved from %s to %s without delivery being asked for", before, got)
	}
	if got := strings.Join(g.events(task, "task.completed"), "\n"); strings.Contains(got, "delivery") {
		t.Fatalf("a task without delivery carries a delivery record: %q", got)
	}
	if !strings.Contains(strings.Join(g.events(task, "seat.activity.completed"), "\n"), "task accepted at commit") {
		t.Fatal("the tail does not say the task was accepted")
	}
}

// ---- rebase-merge ----------------------------------------------------------------------

// The base moved on while the task was reviewed: the commit is rebased onto it,
// verified again, main is fast-forwarded to it, and only then is the task done.
func TestRebaseMergeRebasesVerifiesAndFastForwardsTheBase(t *testing.T) {
	d := newDeliveryRig(t, DeliveryRebaseMerge, "", "")
	d.rule("risky", "danger*", "builder_verifier")
	moved := d.advanceBaseOnce("base.txt", "someone else's work\n")
	task := d.task("M9-V2", "danger zone change")

	d.step(func() bool { return d.status(task) == "done" })

	reviewed := d.reviewedCommit(task)
	tip := runGit(t, d.repo, "rev-parse", "main")
	if tip == reviewed || tip == *moved {
		t.Fatalf("main = %s: want the rebased task commit (reviewed %s, base moved to %s)", tip, reviewed, *moved)
	}
	if parent := runGit(t, d.repo, "rev-parse", "main^"); parent != *moved {
		t.Fatalf("the task commit sits on %s, want the moved base %s", parent, *moved)
	}
	if got := runGit(t, d.repo, "show", "main:base.txt"); got != "someone else's work" {
		t.Fatalf("the base's own work was lost: %q", got)
	}
	if got := runGit(t, d.repo, "show", "main:danger.txt"); !strings.Contains(got, "built by the fixture builder") {
		t.Fatalf("the task's work is not in main: %q", got)
	}
	if n := d.verifyRuns(); n != 2 {
		t.Fatalf("verification ran %d times, want 2 (the build, then after the rebase)", n)
	}
	if got := d.completedSummary(task); !strings.Contains(got, "delivery rebase-merge: delivered") {
		t.Fatalf("the ledger has no delivery record: %q", got)
	}
	if got := d.str(`SELECT detail FROM events WHERE task_id=? AND kind='task.completed'`, task); !strings.Contains(got, `"targetBranch":"main"`) || !strings.Contains(got, `"commitSha":"`+tip+`"`) {
		t.Fatalf("the delivery record does not name the branch and the delivered commit: %s", got)
	}
	// the source checkout stayed clean and on main, which now holds the commit
	if st := runGit(t, d.repo, "status", "--porcelain"); st != "" {
		t.Fatalf("source checkout dirty:\n%s", st)
	}
	if got := runGit(t, d.repo, "rev-parse", "--abbrev-ref", "HEAD"); got != "main" {
		t.Fatalf("source HEAD = %s", got)
	}
	// the task worktree is the delivered commit
	if got := runGit(t, filepath.Join(d.root, task), "rev-parse", "HEAD"); got != tip {
		t.Fatalf("task worktree at %s, delivered %s", got, tip)
	}
}

// With nothing new on the base the commit is delivered as it is: it is already the
// one the runner verified, so it is not verified a second time.
func TestRebaseMergeWithAnUnmovedBaseDeliversTheVerifiedCommit(t *testing.T) {
	d := newDeliveryRig(t, DeliveryRebaseMerge, "", "")
	task := d.task("M9-V3", "plain change")

	d.step(func() bool { return d.status(task) == "done" })

	if tip, reviewed := runGit(t, d.repo, "rev-parse", "main"), d.reviewedCommit(task); tip != reviewed {
		t.Fatalf("main = %s, want the verified commit %s", tip, reviewed)
	}
	if n := d.verifyRuns(); n != 1 {
		t.Fatalf("verification ran %d times, want 1", n)
	}
}

// A base branch nobody has checked out is moved by compare-and-swap on the ref,
// and the source checkout (on another branch) is not touched at all.
func TestRebaseMergeMovesABaseBranchThatIsNotCheckedOut(t *testing.T) {
	d := newDeliveryRig(t, DeliveryRebaseMerge, "", "")
	runGit(t, d.repo, "checkout", "-q", "-b", "elsewhere")
	d.rule("risky", "danger*", "builder_verifier")
	task := d.task("M9-V4", "danger zone change")

	d.step(func() bool { return d.status(task) == "done" })

	if tip, reviewed := runGit(t, d.repo, "rev-parse", "main"), d.reviewedCommit(task); tip != reviewed {
		t.Fatalf("main = %s, want %s", tip, reviewed)
	}
	if got := runGit(t, d.repo, "rev-parse", "--abbrev-ref", "HEAD"); got != "elsewhere" {
		t.Fatalf("source checkout moved to %s", got)
	}
	if st := runGit(t, d.repo, "status", "--porcelain"); st != "" {
		t.Fatalf("source checkout dirty:\n%s", st)
	}
	if _, err := os.Stat(filepath.Join(d.repo, "danger.txt")); err == nil {
		t.Fatal("the delivered file appeared in a checkout of another branch")
	}
}

// A rebase that conflicts fails closed: aborted, the task parked as blocked with
// the conflicting paths, never completed, the base untouched.
func TestRebaseMergeConflictFailsClosed(t *testing.T) {
	d := newDeliveryRig(t, DeliveryRebaseMerge, "", "")
	d.rule("risky", "danger*", "builder_verifier")
	// the same file the task adds, with other content: add/add
	moved := d.advanceBaseOnce("danger.txt", "the base's own danger\n")
	task := d.task("M9-V5", "danger zone change")

	d.step(func() bool { return d.status(task) == "parked_blocked" })

	if got := runGit(t, d.repo, "rev-parse", "main"); got != *moved {
		t.Fatalf("main = %s: a conflicting delivery touched the base (it was %s)", got, *moved)
	}
	if n := d.count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind='task.completed'`, task); n != 0 {
		t.Fatal("a task whose delivery conflicted was completed")
	}
	if n := d.count(`SELECT COUNT(*) FROM decisions WHERE task_id=? AND escalation_kind='blocked'`, task); n != 1 {
		t.Fatalf("blocked decisions = %d", n)
	}
	if n := d.count(`SELECT COUNT(*) FROM decisions WHERE task_id=? AND escalation_kind='needs_decision'`, task); n != 0 {
		t.Fatalf("needs_decision decisions = %d", n)
	}
	if ev := d.blockedEvidence(task); !strings.Contains(ev, "conflicted in danger.txt") || !strings.Contains(ev, "rebase aborted") {
		t.Fatalf("evidence = %s", ev)
	}
	if sum := d.blockedSummary(task); !strings.Contains(sum, "does not rebase cleanly") {
		t.Fatalf("summary = %s", sum)
	}
	wt := filepath.Join(d.root, task)
	if got := runGit(t, wt, "rev-parse", "HEAD"); got != d.reviewedCommit(task) {
		t.Fatalf("the task worktree is at %s, want the reviewed commit back", got)
	}
	if st := runGit(t, wt, "status", "--porcelain"); st != "" {
		t.Fatalf("the aborted rebase left the worktree dirty:\n%s", st)
	}
	for _, dir := range []string{"rebase-merge", "rebase-apply"} {
		p := runGit(t, wt, "rev-parse", "--git-path", dir)
		if !filepath.IsAbs(p) {
			p = filepath.Join(wt, p)
		}
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("a rebase is still in progress (%s)", p)
		}
	}
	// a parked task is never delivered later
	for i := 0; i < 5; i++ {
		d.step(func() bool { return true })
		time.Sleep(20 * time.Millisecond)
	}
	if got := runGit(t, d.repo, "rev-parse", "main"); got != *moved {
		t.Fatal("main moved after the task was parked")
	}
}

// A commit that rebases cleanly but no longer passes verification is not delivered.
func TestRebaseMergeFailsClosedWhenTheRebasedCommitNoLongerVerifies(t *testing.T) {
	d := newDeliveryRig(t, DeliveryRebaseMerge, "", "! test -f base-marker.txt")
	d.rule("risky", "danger*", "builder_verifier")
	moved := d.advanceBaseOnce("base-marker.txt", "the base now forbids the task\n")
	task := d.task("M9-V6", "danger zone change")

	d.step(func() bool { return d.status(task) == "parked_blocked" })

	if got := runGit(t, d.repo, "rev-parse", "main"); got != *moved {
		t.Fatalf("main = %s: an unverified commit was delivered (base was %s)", got, *moved)
	}
	if n := d.count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind='task.completed'`, task); n != 0 {
		t.Fatal("a task whose rebased commit failed verification was completed")
	}
	if sum := d.blockedSummary(task); !strings.Contains(sum, "verification failed after rebasing") {
		t.Fatalf("summary = %s", sum)
	}
	if ev := d.blockedEvidence(task); !strings.Contains(ev, "exited 1") {
		t.Fatalf("evidence = %s", ev)
	}
	if n := d.verifyRuns(); n != 2 {
		t.Fatalf("verification ran %d times, want 2", n)
	}
}

// The base branch is checked out in the source repository with uncommitted work
// of someone's: it is not touched, the task is parked.
func TestRebaseMergeNeverDirtiesACheckedOutBase(t *testing.T) {
	d := newDeliveryRig(t, DeliveryRebaseMerge, "", "")
	d.rule("risky", "danger*", "builder_verifier")
	d.wrapDrivers(&m9Driver{}, &m9Driver{before: func(harness.SeatSpec) {
		_ = os.WriteFile(filepath.Join(d.repo, "README.md"), []byte("# half-edited by a person\n"), 0o644)
	}})
	base := runGit(t, d.repo, "rev-parse", "main")
	task := d.task("M9-V7", "danger zone change")

	d.step(func() bool { return d.status(task) == "parked_blocked" })

	if got := runGit(t, d.repo, "rev-parse", "main"); got != base {
		t.Fatalf("main moved to %s over uncommitted work", got)
	}
	if got, _ := os.ReadFile(filepath.Join(d.repo, "README.md")); string(got) != "# half-edited by a person\n" {
		t.Fatalf("the person's edit was changed: %q", got)
	}
	if ev := d.blockedEvidence(task); !strings.Contains(ev, "uncommitted changes") {
		t.Fatalf("evidence = %s", ev)
	}
	if sum := d.blockedSummary(task); !strings.Contains(sum, "fast-forwarded") {
		t.Fatalf("summary = %s", sum)
	}
}

// Restart safety: the base branch moved but Core was not told (it was unreachable,
// or the runner died). The next attempt sees the commit already in the base and only
// completes: it never delivers twice, never verifies again, never moves the base.
func TestRebaseMergeAlreadyDeliveredCompletesWithoutDeliveringAgain(t *testing.T) {
	d := newDeliveryRig(t, DeliveryRebaseMerge, "", "")
	core := &completeOnceFailingCore{CoreClient: d.r.cfg.Core}
	d.r.cfg.Core = core
	task := d.task("M9-V8", "plain change")

	d.step(func() bool { return d.status(task) == "done" })

	if core.failed != 1 || core.delivered != 2 {
		t.Fatalf("completion attempts: %d failed, %d in all", core.failed, core.delivered)
	}
	if tip, reviewed := runGit(t, d.repo, "rev-parse", "main"), d.reviewedCommit(task); tip != reviewed {
		t.Fatalf("main = %s, want %s", tip, reviewed)
	}
	if n := d.verifyRuns(); n != 1 {
		t.Fatalf("verification ran %d times", n)
	}
	if core.last == nil || core.last.Status != "delivered" || core.last.TargetBranch != "main" || core.last.CommitSHA != runGit(t, d.repo, "rev-parse", "main") {
		t.Fatalf("the retried completion carried delivery %+v", core.last)
	}
}

// completeOnceFailingCore loses the answer of the first completion, the way a
// dropped connection would: the delivery is done, Core was never told.
type completeOnceFailingCore struct {
	CoreClient
	delivered, failed int
	last              *contract.Delivery
}

func (c *completeOnceFailingCore) CompleteTaskDelivered(ctx context.Context, req contract.CompleteTaskRequest) error {
	c.delivered++
	if c.failed == 0 {
		c.failed++
		return errors.New("connection reset")
	}
	c.last = req.Delivery
	return c.CoreClient.CompleteTaskDelivered(ctx, req)
}

// ---- hook ------------------------------------------------------------------------------------

func TestHookDeliveryRunsTheHookWithTheTaskEnvironment(t *testing.T) {
	out := filepath.Join(t.TempDir(), "hook.out")
	d := newDeliveryRig(t, DeliveryHook, `printf '%s|%s|%s|%s|%s|%s|%s' "$WOLONG_TASK_ID" "$WOLONG_PROJECT_ID" "$WOLONG_BRANCH" "$WOLONG_BASE_BRANCH" "$WOLONG_COMMIT" "$WOLONG_LEASE_EPOCH" "$(pwd -P)" > `+out, "")
	task := d.task("M9-V9", "plain change")

	d.step(func() bool { return d.status(task) == "done" })

	wt, _ := filepath.EvalSymlinks(filepath.Join(d.root, task))
	head := runGit(t, filepath.Join(d.root, task), "rev-parse", "HEAD")
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("the hook did not run: %v", err)
	}
	want := strings.Join([]string{task, d.str(`SELECT project_id FROM tasks WHERE task_id=?`, task), "wolong/" + task, "main", head, "1", wt}, "|")
	if string(raw) != want {
		t.Fatalf("hook saw %q, want %q", raw, want)
	}
	if got := d.completedSummary(task); !strings.Contains(got, "delivery hook: delivered") {
		t.Fatalf("the ledger has no delivery record: %q", got)
	}
	// hook mode hands the commit to the hook: it never moves the base branch itself
	if got := runGit(t, d.repo, "rev-parse", "main"); got == head {
		t.Fatal("hook mode moved the base branch")
	}
}

func TestHookDeliveryFailureFailsClosed(t *testing.T) {
	d := newDeliveryRig(t, DeliveryHook, "echo cannot reach the remote >&2; exit 7", "")
	task := d.task("M9-V10", "plain change")

	d.step(func() bool { return d.status(task) == "parked_blocked" })

	if n := d.count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind='task.completed'`, task); n != 0 {
		t.Fatal("a task whose delivery hook failed was completed")
	}
	if sum := d.blockedSummary(task); !strings.Contains(sum, "the delivery hook failed") {
		t.Fatalf("summary = %s", sum)
	}
	if ev := d.blockedEvidence(task); !strings.Contains(ev, "exited 7") || !strings.Contains(ev, "cannot reach the remote") {
		t.Fatalf("evidence = %s", ev)
	}
	if n := d.count(`SELECT COUNT(*) FROM decisions WHERE task_id=? AND escalation_kind='needs_decision'`, task); n != 0 {
		t.Fatalf("needs_decision decisions = %d", n)
	}
}

// A hook also gets what will be on the base: the commit is rebased onto it and
// verified again before the hook sees it.
func TestHookDeliveryRebasesAndVerifiesFirst(t *testing.T) {
	out := filepath.Join(t.TempDir(), "hook.out")
	d := newDeliveryRig(t, DeliveryHook, `git rev-parse HEAD^ > `+out, "")
	d.rule("risky", "danger*", "builder_verifier")
	moved := d.advanceBaseOnce("base.txt", "moved\n")
	task := d.task("M9-V11", "danger zone change")

	d.step(func() bool { return d.status(task) == "done" })

	raw, _ := os.ReadFile(out)
	if strings.TrimSpace(string(raw)) != *moved {
		t.Fatalf("the hook saw a commit on %q, want the moved base %s", raw, *moved)
	}
	if n := d.verifyRuns(); n != 2 {
		t.Fatalf("verification ran %d times, want 2", n)
	}
}

// ---- configuration and the git primitives ------------------------------------------------

func TestDeliveryConfigIsValidatedAtStart(t *testing.T) {
	g := newRig(t)
	base := Config{Core: g.r.cfg.Core, Registry: g.r.cfg.Registry, HostID: "host_local", Repo: g.repo, WorkspaceRoot: g.root, VerifyCmd: "true"}
	for name, mut := range map[string]func(*Config){
		"unknown mode":                func(c *Config) { c.DeliveryMode = "push" },
		"rebase-merge without a base": func(c *Config) { c.DeliveryMode = DeliveryRebaseMerge },
		"hook without a command":      func(c *Config) { c.DeliveryMode = DeliveryHook },
		"a command without hook mode": func(c *Config) { c.DeliveryMode, c.BaseBranch, c.DeliveryHook = DeliveryRebaseMerge, "main", "true" },
		"a hook with no mode":         func(c *Config) { c.DeliveryHook = "true" },
		"project: unknown mode": func(c *Config) {
			c.Projects = map[string]ProjectConfig{"p": {RepoPath: g.repo, DeliveryMode: "x"}}
		},
		"project: rebase-merge without a base": func(c *Config) {
			c.Projects = map[string]ProjectConfig{"p": {RepoPath: g.repo, DeliveryMode: DeliveryRebaseMerge}}
		},
	} {
		cfg := base
		mut(&cfg)
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: New accepted it", name)
		}
	}
	for name, mut := range map[string]func(*Config){
		"off":          func(*Config) {},
		"rebase-merge": func(c *Config) { c.DeliveryMode, c.BaseBranch = DeliveryRebaseMerge, "main" },
		"hook":         func(c *Config) { c.DeliveryMode, c.DeliveryHook = DeliveryHook, "true" },
		"project": func(c *Config) {
			c.Projects = map[string]ProjectConfig{"p": {RepoPath: g.repo, BaseBranch: "main", DeliveryMode: DeliveryRebaseMerge}}
		},
	} {
		cfg := base
		mut(&cfg)
		if r, err := New(cfg); err != nil {
			t.Errorf("%s: %v", name, err)
		} else {
			r.Close()
		}
	}
}

// A project's delivery is its own: the default repository's mode is never inherited.
func TestDeliveryIsNotInheritedByOtherProjects(t *testing.T) {
	g := newRig(t, func(c *Config) {
		c.DeliveryMode, c.BaseBranch = DeliveryRebaseMerge, "main"
		c.Projects = map[string]ProjectConfig{"proj_other": {RepoPath: c.Repo}}
	})
	if p, _ := g.r.projectOf("proj_other"); p.deliveryMode != "" {
		t.Fatalf("a listed project inherited delivery mode %q", p.deliveryMode)
	}
	if p, _ := g.r.projectOf("unlisted"); p.deliveryMode != DeliveryRebaseMerge {
		t.Fatalf("the default repository's delivery = %q", p.deliveryMode)
	}
}

// A fast-forward that finds the base moved since the rebase refuses with ErrBaseMoved
// instead of overwriting the newer work.
func TestFastForwardRefusesAMovedBase(t *testing.T) {
	repo := newRepo(t)
	m := &WorktreeManager{Repo: repo, Root: t.TempDir()}
	old := runGit(t, repo, "rev-parse", "main")
	runGit(t, repo, "checkout", "-q", "-b", "side")
	_ = os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644)
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-q", "-m", "a")
	next := runGit(t, repo, "rev-parse", "HEAD")
	runGit(t, repo, "checkout", "-q", "main")
	_ = os.WriteFile(filepath.Join(repo, "b.txt"), []byte("b\n"), 0o644)
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-q", "-m", "b")
	newer := runGit(t, repo, "rev-parse", "main")

	if err := m.FastForward(context.Background(), "main", old, next); !errors.Is(err, ErrBaseMoved) {
		t.Fatalf("err = %v, want ErrBaseMoved", err)
	}
	if got := runGit(t, repo, "rev-parse", "main"); got != newer {
		t.Fatalf("main = %s: newer work was overwritten", got)
	}
	// a commit that is not a descendant is not a fast-forward, whatever the tip is
	if err := m.FastForward(context.Background(), "main", newer, next); err == nil || errors.Is(err, ErrBaseMoved) {
		t.Fatalf("a non-descendant was accepted as a fast-forward: %v", err)
	}
}
