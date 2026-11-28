package runner

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/runner/inproc"
)

func TestNewRequiresWhatAcceptanceNeeds(t *testing.T) {
	g := newRig(t)
	ok := Config{Core: inproc.New(g.env.E, "h"), Registry: harness.NewRegistry(), HostID: "h", Repo: "/r", WorkspaceRoot: "/w", VerifyCmd: "true"}
	if _, err := New(ok); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*Config){
		"no core":     func(c *Config) { c.Core = nil },
		"no registry": func(c *Config) { c.Registry = nil },
		"no host":     func(c *Config) { c.HostID = "" },
		"no repo":     func(c *Config) { c.Repo = "" },
		"no root":     func(c *Config) { c.WorkspaceRoot = "" },
		"no verify":   func(c *Config) { c.VerifyCmd = "  " }, // acceptance must never be only the seat's own claim
	} {
		c := ok
		mut(&c)
		if _, err := New(c); err == nil {
			t.Errorf("%s: New accepted the config", name)
		}
	}
}

// The plain builder loop: a worktree under <root>/<task> on wolong/<task>, a
// writable seat bound to that scope, a commit the runner verifies by running
// the verification command itself, and acceptance through Core. The source
// checkout is never touched.
func TestBuilderLoopCompletesInAnIsolatedWorktree(t *testing.T) {
	g := newRig(t)
	task := g.task("PAY-1", "plain change")
	srcHead := runGit(t, g.repo, "rev-parse", "HEAD")

	g.step(func() bool { return g.status(task) == "done" })

	wtPath := filepath.Join(g.root, task)
	if got := runGit(t, wtPath, "rev-parse", "--abbrev-ref", "HEAD"); got != "wolong/"+task {
		t.Fatalf("worktree branch = %q", got)
	}
	if _, err := os.Stat(filepath.Join(wtPath, "plain.txt")); err != nil {
		t.Fatalf("the builder's file is not in the worktree: %v", err)
	}
	// the source checkout: same HEAD, clean, and none of the builder's output
	if got := runGit(t, g.repo, "rev-parse", "HEAD"); got != srcHead {
		t.Fatalf("source HEAD moved %s -> %s", srcHead, got)
	}
	if st := runGit(t, g.repo, "status", "--porcelain"); st != "" {
		t.Fatalf("source checkout is dirty:\n%s", st)
	}
	if _, err := os.Stat(filepath.Join(g.repo, "plain.txt")); err == nil {
		t.Fatal("the builder's file reached the source checkout")
	}
	// the builder seat was launched writable, scoped to exactly the worktree, with a distinct harness identity
	ls := g.builder.launched()
	if len(ls) != 1 || ls[0].SeatID != "lead" || ls[0].Role != RoleBuilder || ls[0].Workdir != wtPath ||
		len(ls[0].Authority.WriteScope) != 1 || ls[0].Authority.WriteScope[0] != wtPath || ls[0].Authority.ReadOnly {
		t.Fatalf("builder launch: %+v", ls)
	}
	// the ledger holds a passing fact for the commit the runner observed, a checkpoint for the worktree and a completion
	head := runGit(t, wtPath, "rev-parse", "HEAD")
	if got := g.str(`SELECT commit_sha FROM task_facts WHERE task_id=? AND verify_exit_code=0`, task); got != head {
		t.Fatalf("fact commit %s, worktree HEAD %s", got, head)
	}
	if got := g.str(`SELECT changed_paths_json FROM task_facts WHERE task_id=?`, task); got != `["plain.txt"]` {
		t.Fatalf("changed paths = %s", got)
	}
	if got := g.str(`SELECT wip_branch FROM tasks WHERE task_id=?`, task); got != "wolong/"+task {
		t.Fatalf("checkpoint wip branch = %q", got)
	}
	if got := g.str(`SELECT workspace_path FROM task_checkpoints WHERE task_id=? ORDER BY rowid LIMIT 1`, task); got != wtPath {
		t.Fatalf("checkpoint workspace = %q", got)
	}
	if n := len(g.events(task, "seat.activity.")); n < 3 {
		t.Fatalf("expected curated seat activity in the tail, got %v", g.events(task, "seat.activity."))
	}
	if n := g.count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind='task.completed'`, task); n != 1 {
		t.Fatalf("task.completed events = %d", n)
	}
	// a done task is never run again
	g.step(func() bool { return true })
	if n := len(g.builder.launched()); n != 1 {
		t.Fatalf("a finished task was launched again: %d builder launches", n)
	}
}

// Blast radius: a change that matches a rule needs an independent read-only
// verifier, on a distinct harness from the builder, pinned to the builder's
// exact commit, before the task can be accepted.
func TestBlastRadiusRuleRunsAnIndependentVerifierOnADistinctHarness(t *testing.T) {
	g := newRig(t)
	g.rule("risky", "danger*", "builder_verifier")
	task := g.task("PAY-2", "danger zone change")

	g.step(func() bool { return g.status(task) == "done" })

	head := runGit(t, filepath.Join(g.root, task), "rev-parse", "HEAD")
	if got := g.str(`SELECT topology_shape FROM tasks WHERE task_id=?`, task); got != "builder_verifier" {
		t.Fatalf("topology = %q", got)
	}
	cs := g.checker.launched()
	if len(cs) != 1 {
		t.Fatalf("verifier launches = %d", len(cs))
	}
	if cs[0].Role != RoleVerifier || !cs[0].Authority.ReadOnly || len(cs[0].Authority.WriteScope) != 0 {
		t.Fatalf("verifier must be a read-only seat: %+v", cs[0])
	}
	if got := g.str(`SELECT driver_id FROM task_reviews WHERE task_id=?`, task); got != "claude-code" {
		t.Fatalf("the verifier ran on %q; the builder is on codex so a distinct harness was available", got)
	}
	if got := g.str(`SELECT commit_sha FROM task_reviews WHERE task_id=?`, task); got != head {
		t.Fatalf("review pinned to %s, builder commit %s", got, head)
	}
	if got := g.str(`SELECT snapshot_ref FROM seat_slots WHERE task_id=? AND seat_id='verifier-1'`, task); got != head {
		t.Fatalf("verifier seat pinned to %q, want the builder's commit %s", got, head)
	}
	if got := g.count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND state='active'`, task); got != 0 {
		t.Fatalf("%d slots still held after completion", got)
	}
	if got := g.str(`SELECT evidence_floor_status FROM tasks WHERE task_id=?`, task); got != "satisfied" {
		t.Fatalf("floor = %q", got)
	}
}

// A change that matches no rule needs no reviewer at all.
func TestNoRuleMatchNeedsNoReviewer(t *testing.T) {
	g := newRig(t)
	g.rule("risky", "danger*", "team_of_reviewers")
	task := g.task("PAY-3", "plain change")
	g.step(func() bool { return g.status(task) == "done" })
	if n := len(g.checker.launched()); n != 0 {
		t.Fatalf("%d reviewers launched for a change no rule matches", n)
	}
}

// Defects found by a reviewer keep the floor pending: the builder is run again
// to fix them in a NEW commit, and the new commit is reviewed afresh.
func TestReviewDefectsSendTheBuilderBackToFixThem(t *testing.T) {
	g := newRig(t)
	g.rule("risky", "*danger*", "builder_verifier")
	g.checker.set("FIXTURE_REVIEW", "defects_once")
	g.checker.set("FIXTURE_STATE", t.TempDir())
	task := g.task("PAY-4", "danger zone change")

	g.step(func() bool { return g.status(task) == "done" })

	if n := len(g.builder.launched()); n != 2 {
		t.Fatalf("builder launches = %d, want 2 (build, fix)", n)
	}
	fixPrompt := g.builder.launched()[1].Prompt
	if !strings.Contains(fixPrompt, "found defects") || !strings.Contains(fixPrompt, "misses an error path") {
		t.Fatalf("the fix cycle was not told what the review found:\n%s", fixPrompt)
	}
	if got := g.count(`SELECT COUNT(DISTINCT commit_sha) FROM task_facts WHERE task_id=?`, task); got != 2 {
		t.Fatalf("distinct verified commits = %d, want 2", got)
	}
	if got := g.str(`SELECT verdict FROM task_reviews WHERE task_id=? ORDER BY rowid`, task); got != "defects_found" {
		t.Fatalf("first verdict = %q", got)
	}
	// the verdict that counted is on the LATEST commit
	latest := g.str(`SELECT commit_sha FROM task_facts WHERE task_id=? ORDER BY rowid DESC LIMIT 1`, task)
	if got := g.str(`SELECT verdict FROM task_reviews WHERE task_id=? AND commit_sha=?`, task, latest); got != "clean" {
		t.Fatalf("latest commit's verdict = %q", got)
	}
}

// A reviewer that crashes, or says nothing parseable, is never read as approval.
func TestReviewFailsClosed(t *testing.T) {
	cases := []struct {
		name, out string
		err       error
		want      contract.ReviewVerdict
	}{
		{"clean", "looked\nVERDICT: CLEAN\n", nil, contract.VerdictClean},
		{"clean with a note", "VERDICT: CLEAN nothing to add", nil, contract.VerdictClean},
		{"defects", "x\nVERDICT: DEFECTS: off by one\n", nil, contract.VerdictDefectsFound},
		{"defects wins over clean", "VERDICT: CLEAN\nVERDICT: DEFECTS: wait\n", nil, contract.VerdictDefectsFound},
		{"no verdict", "looks fine to me\n", nil, contract.VerdictDefectsFound},
		{"empty", "", nil, contract.VerdictDefectsFound},
		{"clean but a non-zero exit", "VERDICT: CLEAN\n", errTest, contract.VerdictDefectsFound},
		{"verdict only mentioned in prose", "I would say VERDICT: CLEAN is right\n", nil, contract.VerdictDefectsFound},
	}
	for _, c := range cases {
		if got, _ := parseVerdict(c.out, "", c.err); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

var errTest = os.ErrDeadlineExceeded

// A reviewer that crashes gave no answer about the commit: no verdict is
// recorded (a defects_found would send the builder back to fix nothing), it is
// retried, and a seat that keeps crashing parks the task as blocked. The
// evidence floor is never met by it.
func TestACrashedReviewerRecordsNoVerdict(t *testing.T) {
	g := newRig(t, func(c *Config) { c.SeatRetryMax = 1; c.SeatRetryBase = 10 * time.Millisecond })
	g.rule("risky", "*danger*", "builder_verifier")
	g.checker.set("FIXTURE_REVIEW", "fail")
	task := g.task("PAY-5", "danger zone change")
	g.step(func() bool { return g.status(task) == "parked_blocked" })
	if got := g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=?`, task); got != 0 {
		t.Fatalf("%d verdict(s) recorded for a reviewer that crashed", got)
	}
	if n := len(g.checker.launched()); n != 2 {
		t.Fatalf("reviewer launches = %d, want 2 (the first and its one retry)", n)
	}
}

// Adversarial: per-host quota ceiling. A Team of Reviewers needs two
// independent clean verdicts; with room for only one reviewer at a time the
// second waits for a slot - the floor is never thinned to fit. (The idle Lead
// yields its slot while its commit awaits review, so quota 1 seats one reviewer.)
func TestQuotaCeilingQueuesReviewersWithoutThinningTheFloor(t *testing.T) {
	g := newRig(t)
	if err := g.env.E.UpdateHostQuota(context.Background(), g.alice(), "host_local", 1, 8); err != nil {
		t.Fatal(err)
	}
	g.rule("risky", "*danger*", "team_of_reviewers")
	task := g.task("PAY-6", "danger zone change")

	// the Lead yielded its slot: reviewer-1 takes the only slot, reviewer-2 cannot be placed yet.
	g.step(func() bool { return g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=?`, task) >= 1 })
	if g.status(task) == "done" {
		t.Fatal("task accepted with one of two required reviews")
	}
	if got := g.str(`SELECT evidence_floor_status FROM tasks WHERE task_id=?`, task); got != "pending_before_acceptance" {
		t.Fatalf("floor = %q with one clean review of two required", got)
	}
	waits := 0
	for _, e := range g.events(task, "seat.activity.review_waiting") {
		if strings.Contains(e, "not lowered") {
			waits++
		}
	}
	if waits == 0 {
		t.Fatalf("the tail never said a reviewer was waiting for a slot: %v", g.events(task, "seat.activity."))
	}

	g.step(func() bool { return g.status(task) == "done" })
	if got := g.count(`SELECT COUNT(DISTINCT seat_id) FROM task_reviews WHERE task_id=? AND verdict='clean'`, task); got != 2 {
		t.Fatalf("accepted with %d distinct clean reviewers, want 2", got)
	}
	// the ceiling held at every point we looked, and the slots are all given back
	if got := g.count(`SELECT COUNT(*) FROM seat_slots WHERE state='active'`); got != 0 {
		t.Fatalf("%d slots still held", got)
	}
}

// Adversarial: a task beyond the host's capacity queues (parked_waiting,
// host_quota_exhausted) instead of running, and runs once capacity returns; a
// task that needs reviewers is never accepted with fewer than the floor demands.
func TestQuotaCeilingQueuesExtraTasks(t *testing.T) {
	g := newRig(t)
	if err := g.env.E.UpdateHostQuota(context.Background(), g.alice(), "host_local", 3, 8); err != nil {
		t.Fatal(err)
	}
	g.rule("risky", "*danger*", "team_of_reviewers")
	a := g.task("Q-A", "danger zone change")
	b := g.task("Q-B", "plain change")
	c := g.task("Q-C", "plain change")
	d := g.task("Q-D", "plain change")
	if got := g.status(d); got != "parked_waiting" {
		t.Fatalf("the task beyond the quota is %q, want parked_waiting", got)
	}
	if got := g.str(`SELECT waiting_reason FROM tasks WHERE task_id=?`, d); got != core.WaitHostQuotaExhausted {
		t.Fatalf("waiting reason = %q", got)
	}
	g.step(func() bool {
		if n := g.count(`SELECT COUNT(*) FROM seat_slots WHERE state='active'`); n > 3 {
			t.Fatalf("%d active slots on a host with quota 3", n)
		}
		if g.status(a) == "done" && g.count(`SELECT COUNT(DISTINCT seat_id) FROM task_reviews WHERE task_id=? AND verdict='clean'`, a) < 2 {
			t.Fatal("task A accepted below its evidence floor")
		}
		return g.status(a) == "done" && g.status(b) == "done" && g.status(c) == "done" && g.status(d) == "done"
	})
}

// Adversarial: two consecutive failures of one family trip the stuck-loop
// breaker: the task is parked with a needs_decision and the runner stops
// launching builders for it.
func TestTwoSameFamilyFailuresTripTheStuckLoopBreaker(t *testing.T) {
	g := newRig(t)
	g.builder.set("FIXTURE_BUILD", "nochange")
	task := g.task("PAY-7", "plain change")

	g.step(func() bool { return g.status(task) == "parked_needs_decision" })

	if n := len(g.builder.launched()); n != 2 {
		t.Fatalf("builder launches = %d, want exactly 2 before the breaker trips", n)
	}
	if got := g.count(`SELECT COUNT(*) FROM task_cycles WHERE task_id=? AND outcome='failed' AND family_key=?`, task, FamilyNoCommit); got != 2 {
		t.Fatalf("recorded %s failures = %d", FamilyNoCommit, got)
	}
	if n := g.count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind='task.cycle_escalated'`, task); n != 1 {
		t.Fatalf("cycle_escalated events = %d", n)
	}
	if got := g.count(`SELECT COUNT(*) FROM decisions WHERE task_id=? AND status='open' AND escalation_kind='needs_decision'`, task); got != 1 {
		t.Fatalf("open needs_decision decisions = %d", got)
	}
	if got := g.count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND state='active'`, task); got != 0 {
		t.Fatalf("a parked task still holds %d slots", got)
	}
	// a parked task is not run again, however long the runner keeps polling
	for i := 0; i < 5; i++ {
		g.step(func() bool { return true })
		time.Sleep(20 * time.Millisecond)
	}
	if n := len(g.builder.launched()); n != 2 {
		t.Fatalf("builder launches after the breaker = %d", n)
	}
	if !strings.Contains(strings.Join(g.events(task, "seat.activity.escalated"), "\n"), "needs a ruling") {
		t.Fatalf("the tail does not say why the task stopped: %v", g.events(task, "seat.activity."))
	}
}

// Failures of different families do not trip the breaker.
func TestDifferentFamiliesDoNotTripTheBreaker(t *testing.T) {
	g := newRig(t, func(c *Config) { c.VerifyCmd = "test -f never-exists" })
	g.builder.set("FIXTURE_BUILD", "nochange")
	task := g.task("PAY-8", "plain change")
	g.step(func() bool { return len(g.builder.launched()) >= 1 })
	g.builder.set("FIXTURE_BUILD", "commit") // now it commits, and verification (which can never pass) fails
	g.step(func() bool { return len(g.builder.launched()) >= 2 })
	if got := g.status(task); got != "active" {
		t.Fatalf("task = %q after one no_commit and one verify_failed", got)
	}
	fams := g.str(`SELECT group_concat(family_key) FROM (SELECT family_key FROM task_cycles WHERE task_id=? ORDER BY rowid)`, task)
	if fams != FamilyNoCommit+","+FamilyVerifyFailed {
		t.Fatalf("families = %q", fams)
	}
}

// A builder that leaves uncommitted changes is not verified: the verification
// must describe the commit.
func TestUncommittedChangesAreAFailedCycle(t *testing.T) {
	g := newRig(t)
	g.builder.set("FIXTURE_BUILD", "dirty")
	task := g.task("PAY-9", "plain change")
	g.step(func() bool { return g.count(`SELECT COUNT(*) FROM task_cycles WHERE task_id=?`, task) >= 1 })
	if got := g.str(`SELECT family_key FROM task_cycles WHERE task_id=?`, task); got != FamilyDirty {
		t.Fatalf("family = %q", got)
	}
	if n := g.count(`SELECT COUNT(*) FROM task_facts WHERE task_id=?`, task); n != 0 {
		t.Fatalf("a dirty tree produced %d facts", n)
	}
}

// Adversarial: a lease epoch that moved on while the builder worked aborts the
// writeback: no completion fact is recorded and the task is not completed.
func TestStaleLeaseEpochAbortsCompletionFacts(t *testing.T) {
	g := newRig(t)
	g.builder.set("FIXTURE_BUILD", "slowcommit")
	g.builder.set("FIXTURE_SLEEP", "1500ms")
	ctx := context.Background()
	task := g.task("PAY-10", "plain change")
	stale := contract.RunnableTask{TaskID: task, LeaseEpoch: 1, Kind: contract.RunnableWrite, Title: "plain change", RefKind: "issue", RefID: "PAY-10"}
	if got := g.str(`SELECT lease_epoch FROM tasks WHERE task_id=?`, task); got != "1" {
		t.Fatalf("starting epoch = %s", got)
	}

	// the builder runs under epoch 1 (no Tick: the reconciler would cancel it first, and this test is about the fence at write time)
	done := make(chan struct{})
	go func() { defer close(done); g.r.build(ctx, stale, nil) }()
	deadline := time.Now().Add(20 * time.Second)
	for len(g.builder.launched()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("builder never started")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// meanwhile the lease moves on: stop, confirmed, resumed -> epoch 2
	if _, err := g.env.E.TaskCommand(ctx, g.alice(), task, contract.CmdStop); err != nil {
		t.Fatal(err)
	}
	if err := g.env.E.ConfirmHostStopped(ctx, "host_local", contract.StopConfirmation{TaskID: task, LeaseEpoch: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.env.E.TaskCommand(ctx, g.alice(), task, contract.CmdResume); err != nil {
		t.Fatal(err)
	}
	if got := g.str(`SELECT lease_epoch FROM tasks WHERE task_id=?`, task); got != "2" {
		t.Fatalf("epoch after stop/resume = %s, want 2", got)
	}
	<-done

	// the builder really did commit and verification really would pass: only the fence kept it out of the ledger
	if n := runGit(t, filepath.Join(g.root, task), "rev-list", "--count", "HEAD", "^"+runGit(t, g.repo, "rev-parse", "HEAD")); n != "1" {
		t.Fatalf("the stale builder made %s commits, want 1", n)
	}
	if n := g.count(`SELECT COUNT(*) FROM task_facts WHERE task_id=?`, task); n != 0 {
		t.Fatalf("a stale lease holder recorded %d completion facts", n)
	}
	if got := g.status(task); got == "done" {
		t.Fatal("a stale lease holder completed the task")
	}
	if !strings.Contains(g.log.String(), "fence_stale_epoch") && !strings.Contains(g.log.String(), "stale") {
		t.Fatalf("the refusal was not reported:\n%s", g.log.String())
	}
	// completion under the stale epoch is refused by Core as well
	g.r.complete(ctx, stale)
	if got := g.status(task); got == "done" {
		t.Fatal("complete() under a stale epoch finished the task")
	}
}

// Adversarial: a stop kills the live seat's whole process tree (grandchild
// included) and only then confirms host_confirmed_stopped.
func TestStopKillsTheSeatProcessTreeThenConfirms(t *testing.T) {
	g := newRig(t)
	pidFile := filepath.Join(t.TempDir(), "pids")
	g.builder.set("FIXTURE_BUILD", "hang")
	g.builder.set("FIXTURE_PIDFILE", pidFile)
	ctx := context.Background()
	task := g.task("PAY-11", "plain change")
	if err := g.r.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	var seatPID, childPID int
	deadline := time.Now().Add(20 * time.Second)
	for {
		if b, err := os.ReadFile(pidFile); err == nil {
			f := strings.Fields(string(b))
			if len(f) == 2 {
				seatPID, _ = strconv.Atoi(f[0])
				childPID, _ = strconv.Atoi(f[1])
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the seat never started\n%s", g.log.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pids := g.r.ActivePIDs(task); len(pids) == 0 || !alive(seatPID) || !alive(childPID) {
		t.Fatalf("live seat not tracked: ActivePIDs=%v seat=%d child=%d", pids, seatPID, childPID)
	}
	if got := g.r.ActivePIDs("some_other_task"); len(got) != 0 {
		t.Fatalf("another task's pids: %v", got)
	}

	if _, err := g.env.E.TaskCommand(ctx, g.alice(), task, contract.CmdStop); err != nil {
		t.Fatal(err)
	}
	if err := g.r.StopTask(ctx, task, 1); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	for _, pid := range []int{seatPID, childPID} {
		if alive(pid) {
			t.Fatalf("pid %d survived the stop", pid)
		}
	}
	if pids := g.r.ActivePIDs(task); len(pids) != 0 {
		t.Fatalf("pids still tracked: %v", pids)
	}
	if got := g.str(`SELECT stop_state FROM tasks WHERE task_id=?`, task); got != "host_confirmed_stopped" {
		t.Fatalf("stop_state = %q", got)
	}
	if err := g.r.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	// the killed seat is a stop, not a failed cycle
	if n := g.count(`SELECT COUNT(*) FROM task_cycles WHERE task_id=?`, task); n != 0 {
		t.Fatalf("a stop was recorded as %d failed cycles", n)
	}
	if n := g.count(`SELECT COUNT(*) FROM task_facts WHERE task_id=?`, task); n != 0 {
		t.Fatalf("a stopped seat produced %d facts", n)
	}
}

// A pause (the task leaves the runnable list) cancels the live seat at the next
// poll; nothing is confirmed, since no stop was requested.
func TestPauseCancelsTheLiveSeat(t *testing.T) {
	g := newRig(t)
	pidFile := filepath.Join(t.TempDir(), "pids")
	g.builder.set("FIXTURE_BUILD", "hang")
	g.builder.set("FIXTURE_PIDFILE", pidFile)
	ctx := context.Background()
	task := g.task("PAY-12", "plain change")
	if err := g.r.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	var seatPID int
	for deadline := time.Now().Add(20 * time.Second); seatPID == 0; time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(pidFile); err == nil {
			if f := strings.Fields(string(b)); len(f) == 2 {
				seatPID, _ = strconv.Atoi(f[0])
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the seat never started")
		}
	}
	if _, err := g.env.E.TaskCommand(ctx, g.alice(), task, contract.CmdPause); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := g.r.WaitIdle(wctx); err != nil {
		t.Fatalf("the paused task's seat did not end: %v", err)
	}
	if alive(seatPID) {
		t.Fatal("the paused task's seat is still running")
	}
	if n := g.count(`SELECT COUNT(*) FROM task_cycles WHERE task_id=?`, task); n != 0 {
		t.Fatalf("a pause was recorded as %d failed cycles", n)
	}
}

// The scout: a read-only seat for a task still waiting on its start-gate
// ruling, pinned to the repository's HEAD, streaming curated activity into the
// tail and giving its slot back.
func TestReadOnlyScoutRunsForATaskAwaitingItsStartGate(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	// proj_b has no start policy: the task is read-only until a human grants write.
	res, err := g.env.E.IngestSignal(ctx, g.env.Signal(coretest.ConnB, contract.WorkRequested, "issue", "SC-1"))
	if err != nil || !res.Created || res.WriteAuthority {
		t.Fatalf("setup: %+v %v", res, err)
	}
	task := res.TaskID
	head := runGit(t, g.repo, "rev-parse", "HEAD")

	g.step(func() bool {
		return g.count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND seat_id='scout'`, task) == 1 && g.count(`SELECT COUNT(*) FROM seat_slots WHERE state='active'`) == 0
	})

	if got := g.str(`SELECT snapshot_ref FROM seat_slots WHERE task_id=? AND seat_id='scout'`, task); got != head {
		t.Fatalf("scout pinned to %q, want repo HEAD %s", got, head)
	}
	if got := g.str(`SELECT read_only FROM seat_slots WHERE task_id=? AND seat_id='scout'`, task); got != "1" {
		t.Fatalf("scout read_only = %q", got)
	}
	ls := g.checker.launched()
	// pinned: it reads a detached checkout of that commit, not the source repository itself
	if slot := g.str(`SELECT slot_id FROM seat_slots WHERE task_id=? AND seat_id='scout'`, task); len(ls) != 1 || !ls[0].Authority.ReadOnly || ls[0].SeatID != "scout" || ls[0].Workdir != filepath.Join(g.root, "_snapshots", slot) {
		t.Fatalf("scout launch: %+v", ls)
	}
	var lines []string
	for _, e := range g.events(task, "seat.activity.output") {
		lines = append(lines, e)
	}
	if len(lines) != 3 || !strings.Contains(lines[0], "looked at the repository") {
		t.Fatalf("scout tail lines = %v", lines)
	}
	if got := g.count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind LIKE 'seat.activity.%' AND detail LIKE '%"seatId":"scout"%'`, task); got < 4 {
		t.Fatalf("scout activity events = %d", got)
	}
	// it is not scouted again, and the source checkout is untouched
	g.step(func() bool { return true })
	if n := len(g.checker.launched()); n != 1 {
		t.Fatalf("scout launches = %d", n)
	}
	if st := runGit(t, g.repo, "status", "--porcelain"); st != "" {
		t.Fatalf("source checkout dirty:\n%s", st)
	}
}

// Activity is a curated tail, never a raw transcript: bounded line count, clipped lines.
func TestSeatActivityIsBounded(t *testing.T) {
	var got []string
	st := &streamer{emit: func(_, line string) { got = append(got, line) }}
	var b strings.Builder
	for i := 0; i < 500; i++ {
		b.WriteString(strings.Repeat("x", 1000) + "\n\n")
	}
	st.feed(b.String(), true)
	if len(got) != maxActivityLines+1 { // the cap plus one "not shown" marker
		t.Fatalf("emitted %d lines", len(got))
	}
	for _, l := range got[:maxActivityLines] {
		if len([]rune(l)) > activityLineRunes {
			t.Fatalf("an unclipped %d-rune line", len([]rune(l)))
		}
	}
	// incremental feeding emits each complete line once
	got = nil
	st = &streamer{emit: func(_, line string) { got = append(got, line) }}
	st.feed("one\ntw", false)
	st.feed("one\ntwo\nthree", false)
	st.feed("one\ntwo\nthree", true)
	if strings.Join(got, ",") != "one,two,three" {
		t.Fatalf("lines = %v", got)
	}
}

func TestHarnessAgnosticRoutingObeysTheCeiling(t *testing.T) {
	g := newRig(t)
	reg := g.r.cfg.Registry
	ro := harness.Authority{ReadOnly: true}
	ws := harness.Authority{WriteScope: []string{"/w"}}

	// builder: only the driver that can enforce a write scope qualifies, however the table is written
	route, _, err := resolveRoute(reg, contract.RoutingConfig{Routes: []contract.SeatRoute{{Role: RoleBuilder, DriverID: "claude-code", Model: "m1"}}}, RoleBuilder, ws, nil)
	if err != nil || route.DriverID != "codex" || route.Configured {
		t.Fatalf("a configured route above the driver's ceiling must fall back: %+v %v", route, err)
	}
	// a configured route that fits is used, with its model
	route, _, err = resolveRoute(reg, contract.RoutingConfig{Routes: []contract.SeatRoute{{Role: RoleScout, DriverID: "codex", Model: "m2", Thinking: "high"}}}, RoleScout, ro, nil)
	if err != nil || route != (Route{DriverID: "codex", Model: "m2", Thinking: "high", Configured: true, Effective: "m2"}) {
		t.Fatalf("configured scout route: %+v %v", route, err)
	}
	// an unregistered configured driver falls back to a registered one
	route, _, err = resolveRoute(reg, contract.RoutingConfig{Routes: []contract.SeatRoute{{Role: RoleScout, DriverID: "nope"}}}, RoleScout, ro, nil)
	if err != nil || route.DriverID != "claude-code" {
		t.Fatalf("fallback: %+v %v", route, err)
	}
	// independence: avoid the builder's driver
	b := Route{DriverID: "codex"}
	route, indep, err := resolveRoute(reg, contract.RoutingConfig{Routes: []contract.SeatRoute{{Role: RoleVerifier, DriverID: "codex"}}}, RoleVerifier, ro, &b)
	if err != nil || route.DriverID != "claude-code" || !indep {
		t.Fatalf("verifier must prefer a distinct harness over its own route: %+v indep=%v %v", route, indep, err)
	}
	// only one capable driver: the same driver on a different model, then the same family (flagged)
	one := harness.NewRegistry()
	_ = one.Register(g.builder)
	route, indep, err = resolveRoute(one, contract.RoutingConfig{Routes: []contract.SeatRoute{{Role: RoleReviewer, DriverID: "codex", Model: "other"}}}, RoleReviewer, ro, &Route{DriverID: "codex", Model: "mine"})
	if err != nil || route.Model != "other" || !indep {
		t.Fatalf("different model: %+v indep=%v %v", route, indep, err)
	}
	route, indep, err = resolveRoute(one, contract.RoutingConfig{}, RoleReviewer, ro, &Route{DriverID: "codex"})
	if err != nil || route.DriverID != "codex" || indep {
		t.Fatalf("same family must be reported as not independent: %+v indep=%v %v", route, indep, err)
	}
	// nothing capable at all
	empty := harness.NewRegistry()
	if _, _, err := resolveRoute(empty, contract.RoutingConfig{}, RoleBuilder, ws, nil); err == nil {
		t.Fatal("an empty registry must not resolve a route")
	}
}
