package runner

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/harness"
)

// ---- P0: the runner commits what a sandboxed builder could not --------------------

// A live sandbox may keep git read-only for a linked worktree: the builder can
// edit files but not commit. The runner commits them, outside the sandbox,
// before it verifies, and the task is accepted.
func TestRunnerCommitsWhatASandboxedBuilderCouldNotCommit(t *testing.T) {
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "") // the runner's own environment names nobody: it must supply its fallback identity
	}
	g := newRig(t)
	g.builder.set("FIXTURE_BUILD", "nocommit") // edits files, never runs git
	task := g.task("RM-P0", "plain change")
	srcHead := runGit(t, g.repo, "rev-parse", "HEAD")

	g.step(func() bool { return g.status(task) == "done" })

	wt := g.r.Worktrees().Path(task)
	head := runGit(t, wt, "rev-parse", "HEAD")
	if head == srcHead {
		t.Fatal("nothing was committed")
	}
	if got := runGit(t, wt, "log", "-1", "--format=%an <%ae>|%cn", "HEAD"); got != "wolong runner <wolong@localhost>|wolong runner" {
		t.Fatalf("the runner's commit identity = %q", got)
	}
	if got := runGit(t, wt, "show", "--name-only", "--format=", "HEAD"); got != "plain.txt" {
		t.Fatalf("the commit holds %q", got)
	}
	if got := runGit(t, wt, "status", "--porcelain"); got != "" {
		t.Fatalf("worktree still dirty:\n%s", got)
	}
	if got := g.str(`SELECT commit_sha FROM task_facts WHERE task_id=? AND verify_exit_code=0`, task); got != head {
		t.Fatalf("the verified fact is for %s, the commit is %s", got, head)
	}
	if n := len(g.builder.launched()); n != 1 {
		t.Fatalf("builder launches = %d", n)
	}
	if !strings.Contains(strings.Join(g.events(task, "seat.activity.committed"), "\n"), "runner committed") {
		t.Fatalf("the tail does not say the runner committed: %v", g.events(task, "seat.activity."))
	}
	if n := g.count(`SELECT COUNT(*) FROM task_cycles WHERE task_id=?`, task); n != 0 {
		t.Fatalf("an uncommitted-but-complete edit is not a failed cycle: %d", n)
	}
	// the builder was told committing is the runner's job when git is read-only
	if p := g.builder.launched()[0].Prompt; !strings.Contains(p, "read-only") || !strings.Contains(p, "runner will commit") {
		t.Fatalf("the builder prompt does not explain the read-only git fallback:\n%s", p)
	}
}

// A builder that committed and then left more files behind is still a failed
// cycle: the runner only commits for a builder that made no commit of its own.
func TestRunnerDoesNotCommitOnTopOfABuildersOwnCommit(t *testing.T) {
	g := newRig(t)
	g.builder.set("FIXTURE_BUILD", "dirty")
	task := g.task("RM-P0b", "plain change")
	g.step(func() bool { return g.count(`SELECT COUNT(*) FROM task_cycles WHERE task_id=?`, task) >= 1 })
	if got := g.str(`SELECT family_key FROM task_cycles WHERE task_id=?`, task); got != FamilyDirty {
		t.Fatalf("family = %q", got)
	}
}

// ---- P1: reviewers never deadlock on the host quota ---------------------------------

// quota 1, one task needing a verifier: the idle Lead yields the only slot.
func TestQuotaOneWithOneTaskNeedingAVerifierCompletes(t *testing.T) {
	g := newRig(t)
	if err := g.env.E.UpdateHostQuota(context.Background(), g.alice(), "host_local", 1, 8); err != nil {
		t.Fatal(err)
	}
	g.rule("risky", "*danger*", "builder_verifier")
	task := g.task("RM-Q1", "danger zone change")

	g.step(func() bool {
		if n := g.count(`SELECT COUNT(*) FROM seat_slots WHERE state='active'`); n > 1 {
			t.Fatalf("%d active slots on a host with quota 1", n)
		}
		return g.status(task) == "done"
	})
	if n := len(g.events(task, "seat.activity.review_waiting")); n != 0 {
		t.Fatalf("a verifier that fits must not announce waiting: %v", g.events(task, "seat.activity.review_waiting"))
	}
	if g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=? AND verdict='clean'`, task) != 1 {
		t.Fatal("no clean verdict")
	}
}

// quota 2, two tasks both needing a verifier: both Leads are idle, so both reviewers fit.
func TestQuotaTwoWithTwoTasksNeedingVerifiersCompletes(t *testing.T) {
	g := newRig(t)
	if err := g.env.E.UpdateHostQuota(context.Background(), g.alice(), "host_local", 2, 8); err != nil {
		t.Fatal(err)
	}
	g.rule("risky", "*danger*", "builder_verifier")
	a := g.task("RM-Q2A", "danger zone change")
	b := g.task("RM-Q2B", "danger zone change")

	g.step(func() bool {
		if n := g.count(`SELECT COUNT(*) FROM seat_slots WHERE state='active'`); n > 2 {
			t.Fatalf("%d active slots on a host with quota 2", n)
		}
		return g.status(a) == "done" && g.status(b) == "done"
	})
	for _, task := range []string{a, b} {
		if n := len(g.events(task, "seat.activity.review_waiting")); n != 0 {
			t.Fatalf("task %s announced waiting %d time(s): %v", task, n, g.events(task, "seat.activity.review_waiting"))
		}
	}
	if g.count(`SELECT COUNT(*) FROM seat_slots WHERE state='active'`) != 0 {
		t.Fatal("slots leaked")
	}
}

// A reviewer that has to wait for a slot says so ONCE (a state transition), not
// on every poll, however long the wait. Quota 1: the idle Lead's slot goes to a
// queued task whose slow build keeps the reviewer waiting across many polls.
func TestReviewWaitingIsAStateTransitionNotATickLog(t *testing.T) {
	g := newRig(t)
	if err := g.env.E.UpdateHostQuota(context.Background(), g.alice(), "host_local", 1, 8); err != nil {
		t.Fatal(err)
	}
	g.builder.set("FIXTURE_BUILD", "slowcommit")
	g.builder.set("FIXTURE_SLEEP", "500ms")
	g.rule("risky", "*danger*", "builder_verifier")
	a := g.task("RM-W-A", "danger zone change")
	b := g.task("RM-W-B", "plain change")
	if g.status(b) != "parked_waiting" {
		t.Fatalf("fixture: %s", g.status(b))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { g.r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(50 * time.Second)
	for g.status(a) != "done" || g.status(b) != "done" {
		if time.Now().After(deadline) {
			t.Fatalf("never finished: a=%s b=%s\n%s", g.status(a), g.status(b), g.log.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := len(g.events(a, "seat.activity.review_waiting")); n != 1 {
		t.Fatalf("review_waiting lines = %d, want exactly 1: %v", n, g.events(a, "seat.activity.review_waiting"))
	}
}

// ---- P1: a stub driver is never a runner route -------------------------------------

func TestUnregisteredConfiguredRoutesAreNeverPicked(t *testing.T) {
	g := newRig(t)
	routing := contract.RoutingConfig{Routes: []contract.SeatRoute{
		{Role: RoleBuilder, DriverID: "stub-driver", Model: "m"}, {Role: RoleVerifier, DriverID: "stub-driver", Model: "m"},
	}}
	reg := g.r.cfg.Registry
	for _, role := range []string{RoleBuilder, RoleVerifier} {
		auth := harness.Authority{ReadOnly: true}
		if role == RoleBuilder {
			auth = harness.Authority{WriteScope: []string{"/x"}}
		}
		r, _, err := resolveRoute(reg, routing, role, auth, nil)
		if err != nil || r.DriverID == "stub-driver" {
			t.Fatalf("%s routed to %+v %v: a driver the daemon did not register must never be picked", role, r, err)
		}
	}
}

// ---- P1: a Team of Reviewers rejecting one commit is one failed cycle ---------------

func TestTeamOfReviewersRejectingOneCommitSendsTheBuilderBackOnce(t *testing.T) {
	g := newRig(t)
	g.rule("risky", "*danger*", "team_of_reviewers")
	g.checker.set("FIXTURE_REVIEW", "defects_once_each")
	g.checker.set("FIXTURE_STATE", t.TempDir())
	task := g.task("RM-T2", "danger zone change")

	g.step(func() bool { return g.status(task) == "done" })

	if n := len(g.builder.launched()); n != 2 {
		t.Fatalf("builder launches = %d, want 2 (build, one fix)", n)
	}
	if got := g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=? AND verdict='defects_found'`, task); got != 2 {
		t.Fatalf("defects verdicts = %d, want both reviewers to have rejected commit 1", got)
	}
	if got := g.count(`SELECT COUNT(*) FROM task_cycles WHERE task_id=? AND outcome='failed' AND family_key='review_defects'`, task); got != 1 {
		t.Fatalf("two reviewers rejecting one commit counted as %d failed cycles, want 1", got)
	}
	if got := g.count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind='task.cycle_escalated'`, task); got != 0 {
		t.Fatal("the stuck-loop breaker tripped on a single rejected commit")
	}
	if got := g.count(`SELECT COUNT(DISTINCT commit_sha) FROM task_facts WHERE task_id=?`, task); got != 2 {
		t.Fatalf("verified commits = %d, want 2", got)
	}
	latest := g.str(`SELECT commit_sha FROM task_facts WHERE task_id=? ORDER BY rowid DESC LIMIT 1`, task)
	if got := g.count(`SELECT COUNT(DISTINCT seat_id) FROM task_reviews WHERE task_id=? AND commit_sha=? AND verdict='clean'`, task, latest); got != 2 {
		t.Fatalf("clean reviewers of the fixed commit = %d, want 2", got)
	}
}

// ---- P1: abort_task really aborts --------------------------------------------------

func TestAbortTaskRulingStopsTheRunnerForGood(t *testing.T) {
	g := newRig(t)
	g.builder.set("FIXTURE_BUILD", "nochange")
	task := g.task("RM-AB", "plain change")
	g.step(func() bool { return g.status(task) == "parked_needs_decision" })
	launches := len(g.builder.launched())

	dec := g.str(`SELECT decision_id FROM decisions WHERE task_id=? AND status='open'`, task)
	if _, err := g.env.E.ResolveDecision(context.Background(), g.alice(), core.ResolveRequest{DecisionID: dec, ExpectedDecisionRevision: 1, ChoiceID: core.ChoiceAbortTask}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		g.step(func() bool { return true })
		time.Sleep(30 * time.Millisecond)
	}
	if got := g.status(task); got != "parked_blocked" {
		t.Fatalf("status = %q", got)
	}
	if got := g.str(`SELECT waiting_reason FROM tasks WHERE task_id=?`, task); got != core.WaitAbortedByHuman {
		t.Fatalf("waiting reason = %q", got)
	}
	if got := g.str(`SELECT state FROM task_leases WHERE task_id=? AND lease_epoch=1`, task); got != "ended" {
		t.Fatalf("lease = %q", got)
	}
	if g.count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND state='active'`, task) != 0 {
		t.Fatal("an aborted task holds compute")
	}
	if n := len(g.builder.launched()); n != launches {
		t.Fatalf("the builder was relaunched for an aborted task: %d -> %d launches", launches, n)
	}
	if g.count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind='task.aborted'`, task) != 1 {
		t.Fatal("task.aborted missing")
	}
}

// ---- P1: marker-only blast-radius rules fire through the runner -----------------------

func markerRig(t *testing.T) *rig {
	g := newRig(t, func(c *Config) { c.VerifyCmd = "true" })
	g.policy(contract.PolicyConfig{BlastRadiusRules: []contract.BlastRadiusRule{{RuleID: "auth-marker", Markers: []string{"AUTH"}, EvidenceFloor: "builder_verifier"}}})
	return g
}

func TestMarkerOnlyRuleFiresOnTheDiffContent(t *testing.T) {
	g := markerRig(t)
	g.builder.set("FIXTURE_FILE", "notes.txt")
	g.builder.set("FIXTURE_CONTENT", "this change touches the Auth token flow")
	task := g.task("RM-M1", "plain change")
	g.step(func() bool { return g.status(task) == "done" })
	if got := g.str(`SELECT markers_json FROM task_facts WHERE task_id=?`, task); got != `["auth"]` {
		t.Fatalf("recorded markers = %s", got)
	}
	if got := g.str(`SELECT evidence_floor_rule_id FROM tasks WHERE task_id=?`, task); got != "auth-marker" {
		t.Fatalf("the marker rule did not fire: %q", got)
	}
	if g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=? AND verdict='clean'`, task) != 1 {
		t.Fatal("a marker rule must force an independent review")
	}
	if got := g.str(`SELECT group_concat(DISTINCT driver_id) FROM task_reviews WHERE task_id=?`, task); got != "claude-code" {
		t.Fatalf("the reviewer ran on %q, want the other harness", got)
	}
}

func TestMarkerOnlyRuleFiresOnTheChangedPath(t *testing.T) {
	g := markerRig(t)
	g.builder.set("FIXTURE_FILE", "auth_notes.txt")
	task := g.task("RM-M2", "plain change")
	g.step(func() bool { return g.status(task) == "done" })
	if got := g.str(`SELECT markers_json FROM task_facts WHERE task_id=?`, task); got != `["auth"]` {
		t.Fatalf("recorded markers = %s", got)
	}
	if g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=?`, task) != 1 {
		t.Fatal("the path-derived marker must force a review")
	}
}

func TestMarkerRuleStaysQuietWhenNothingMatches(t *testing.T) {
	g := markerRig(t)
	g.builder.set("FIXTURE_FILE", "notes.txt")
	task := g.task("RM-M3", "plain change")
	g.step(func() bool { return g.status(task) == "done" })
	if got := g.str(`SELECT markers_json FROM task_facts WHERE task_id=?`, task); got != `[]` {
		t.Fatalf("recorded markers = %s", got)
	}
	if g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=?`, task) != 0 {
		t.Fatal("a change that matches no rule needs no review")
	}
}

func TestMatchMarkers(t *testing.T) {
	cfg := []string{"auth", "money-movement", "pii"}
	cases := []struct {
		name      string
		paths     []string
		diff      string
		truncated bool
		want      []string
	}{
		{"nothing", []string{"README.md"}, "+hello\n", false, []string{}},
		{"path, case-insensitive", []string{"src/Auth/Login.go"}, "", false, []string{"auth"}},
		{"diff line, case-insensitive", []string{"a.go"}, "+// MONEY-MOVEMENT happens here\n", false, []string{"money-movement"}},
		{"removed line counts", []string{"a.go"}, "-stores PII in clear\n", false, []string{"pii"}},
		{"several", []string{"auth.go"}, "+pii\n", false, []string{"auth", "pii"}},
		{"a truncated diff assumes every marker (a rule can only add rigor)", []string{"a.go"}, "+x\n", true, cfg},
	}
	for _, c := range cases {
		if got := MatchMarkers(cfg, c.paths, c.diff, c.truncated); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	rules := []contract.BlastRadiusRule{{RuleID: "a", Markers: []string{" Auth ", "pii"}}, {RuleID: "b", Markers: []string{"AUTH", ""}}, {RuleID: "c", PathGlobs: []string{"x"}}}
	if got := ConfiguredMarkers(rules); !reflect.DeepEqual(got, []string{"auth", "pii"}) {
		t.Fatalf("configured markers = %v", got)
	}
}

// ---- P2: orphaned read-only slots are reclaimed at startup; conflicts do not spam ---------

func TestAnOrphanedReadOnlySlotIsReclaimedWhenTheRunnerStarts(t *testing.T) {
	g := newRig(t)
	g.rule("risky", "*danger*", "builder_verifier")
	task := g.task("RM-O", "danger zone change")
	// a previous daemon was SIGKILLed mid-review: its verifier slot was never released
	leaked, err := g.env.E.DispatchReadOnlySeat(context.Background(), contract.SeatDispatchRequest{TaskID: task, SeatID: "verifier-1", DriverID: "claude-code", SnapshotRef: "deadbeef"})
	if err != nil {
		t.Fatal(err)
	}

	g.step(func() bool { return g.status(task) == "done" })

	if got := g.str(`SELECT state FROM seat_slots WHERE slot_id=?`, leaked.SlotID); got != "released" {
		t.Fatalf("the orphaned slot is %q", got)
	}
	if g.count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind='seat.released' AND json_extract(detail,'$.reason')='orphaned_read_only_slot'`, task) != 1 {
		t.Fatal("the reclaim is not in the ledger")
	}
	if n := g.count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind='seat.dispatch.conflict'`, task); n != 0 {
		t.Fatalf("the review hit %d seat_already_placed conflicts: the orphan was not reclaimed first", n)
	}
	if g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=? AND verdict='clean'`, task) != 1 {
		t.Fatal("the review did not succeed")
	}
	if !strings.Contains(g.log.String(), "reclaimed 1 read-only seat slot") {
		t.Fatalf("the runner log does not mention the reclaim:\n%s", g.log.String())
	}
}

func TestOnlyLeaseFenceCodesAreFenced(t *testing.T) {
	mk := func(kind contract.ErrorKind, code string) error {
		return &contract.CoreError{Kind: kind, Code: code, Message: "x"}
	}
	fencedCodes := []string{"fence_stale_epoch", "fence_wrong_host", "fence_frozen_partition", "fence_stop_requested", "fence_lease_revoked", "fence_task_not_active", "task_done", "no_write_authority"}
	for _, c := range fencedCodes {
		k := contract.ErrConflict
		if c == "fence_wrong_host" || c == "no_write_authority" {
			k = contract.ErrDenied
		}
		if !fenced(mk(k, c)) {
			t.Errorf("%s must be a lease fence", c)
		}
	}
	for _, c := range []string{"seat_already_placed", contract.WaitHostQuotaExhausted, "no_capable_host", "commit_mismatch", contract.CodeFactsRequired, contract.CodeEvidenceFloorUnsatisfied} {
		if fenced(mk(contract.ErrConflict, c)) {
			t.Errorf("%s is retryable, not a lease fence: it must go through the cool-down", c)
		}
	}
	if fenced(nil) || fenced(fmt.Errorf("plain")) {
		t.Error("non-core errors are not fences")
	}
}

// ---- P2: exhausted alternating-family retries escalate durably ---------------------------

func TestAlternatingFamilyFailuresEscalateDurablyAtTheCap(t *testing.T) {
	g := newRig(t, func(c *Config) { c.VerifyCmd = "test -f never-exists" })
	task := g.task("RM-X", "plain change")
	g.builder.set("FIXTURE_BUILD", "nochange") // launch 0: no_commit
	g.step(func() bool {
		n := len(g.builder.launched())
		if g.status(task) != "active" { // the next launch alternates the failure family
			return true
		}
		if n%2 == 0 {
			g.builder.set("FIXTURE_BUILD", "nochange") // no_commit
		} else {
			g.builder.set("FIXTURE_BUILD", "commit") // verify_failed
			g.builder.set("FIXTURE_FILE", fmt.Sprintf("f%d.txt", n))
		}
		return false
	})
	if got := g.status(task); got != "parked_needs_decision" {
		t.Fatalf("status = %q: the exhausted task must be parked durably, not left active holding a slot", got)
	}
	if n := len(g.builder.launched()); n != maxBuildFailures {
		t.Fatalf("builder launches = %d, want exactly %d", n, maxBuildFailures)
	}
	if g.count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND state='active'`, task) != 0 {
		t.Fatal("the escalated task still holds a Lead slot")
	}
	if got := g.count(`SELECT COUNT(*) FROM decisions WHERE task_id=? AND status='open' AND escalation_kind='needs_decision'`, task); got != 1 {
		t.Fatalf("open needs_decision = %d", got)
	}
	choices := g.str(`SELECT r.choices FROM decisions d JOIN decision_revisions r ON r.decision_id=d.decision_id AND r.revision=d.revision WHERE d.task_id=? AND d.status='open'`, task)
	if !strings.Contains(choices, core.ChoiceRetryFresh) || !strings.Contains(choices, core.ChoiceAbortTask) {
		t.Fatalf("choices = %s", choices)
	}
	// and the runner does not touch it again
	for i := 0; i < 4; i++ {
		g.step(func() bool { return true })
		time.Sleep(20 * time.Millisecond)
	}
	if n := len(g.builder.launched()); n != maxBuildFailures {
		t.Fatalf("builder launches after the escalation = %d", n)
	}
	if !strings.Contains(strings.Join(g.events(task, "seat.activity.escalated"), "\n"), "needs a ruling") {
		t.Fatalf("the tail does not say why the task stopped: %v", g.events(task, "seat.activity."))
	}
}

// ---- P2: a Team of Reviewers gets distinct fault axes and distinct routes --------------------

func TestTeamOfReviewersSeatsGetDistinctFaultAxes(t *testing.T) {
	g := newRig(t)
	g.rule("risky", "*danger*", "team_of_reviewers")
	task := g.task("RM-AX", "danger zone change")
	g.step(func() bool { return g.status(task) == "done" })

	prompts := map[string]string{}
	for _, s := range g.checker.launched() {
		prompts[s.SeatID] = s.Prompt
	}
	p1, p2 := prompts["reviewer-1"], prompts["reviewer-2"]
	if p1 == "" || p2 == "" {
		t.Fatalf("reviewer prompts: %v", prompts)
	}
	if !strings.Contains(p1, "security, authority, fencing and untrusted-input") || strings.Contains(p1, "state, concurrency") {
		t.Fatalf("reviewer-1 axis:\n%s", p1)
	}
	if !strings.Contains(p2, "state, concurrency, edge cases and contract compliance") || strings.Contains(p2, "untrusted-input") {
		t.Fatalf("reviewer-2 axis:\n%s", p2)
	}
	if reviewFocus(3, 3) == reviewFocus(1, 3) || reviewFocus(3, 3) == reviewFocus(2, 3) || !strings.Contains(reviewFocus(3, 3), "proof-debt") || reviewFocus(7, 7) != reviewFocus(3, 7) {
		t.Fatal("seat 3+ must cover test proof-debt and regressions")
	}
	if !strings.Contains(reviewFocus(1, 1), "every fault axis") {
		t.Fatal("a lone verifier covers every axis")
	}
}

func TestTeamOfReviewersIsSpreadAcrossDistinctDrivers(t *testing.T) {
	g := newRig(t)
	third := &fixtureDriver{
		id: "devin", env: map[string]string{},
		caps: harness.NewCapabilitySet(harness.CapEnforceReadOnly),
		args: func(harness.SeatSpec) []string { return []string{"-p", "--output-format", "text"} },
	}
	if err := g.r.cfg.Registry.Register(third); err != nil {
		t.Fatal(err)
	}
	// Core sees the host's capabilities as snapshotted at registration: take a fresh snapshot including the third harness.
	if err := g.env.Reg.Register(harness.NewStub("devin", third.caps)); err != nil {
		t.Fatal(err)
	}
	if err := g.env.E.RegisterHost(context.Background(), "host_local", "local", 4, 8); err != nil {
		t.Fatal(err)
	}
	g.rule("risky", "*danger*", "team_of_reviewers")
	task := g.task("RM-SP", "danger zone change")
	g.step(func() bool { return g.status(task) == "done" })

	seatDriver := map[string]string{}
	for _, d := range []*fixtureDriver{g.checker, third, g.builder} {
		for _, s := range d.launched() {
			if strings.HasPrefix(s.SeatID, "reviewer-") {
				seatDriver[s.SeatID] = d.id
			}
		}
	}
	if seatDriver["reviewer-1"] == "" || seatDriver["reviewer-2"] == "" || seatDriver["reviewer-1"] == seatDriver["reviewer-2"] {
		t.Fatalf("reviewers were not spread across distinct drivers: %v", seatDriver)
	}
	for seat, d := range seatDriver {
		if d == "codex" {
			t.Fatalf("%s ran on the builder's own harness: %v", seat, seatDriver)
		}
	}
}

func TestResolveSeatRouteSpreadsByIndexAndKeepsTheBuilderOut(t *testing.T) {
	g := newRig(t)
	reg := g.r.cfg.Registry
	routing := contract.RoutingConfig{Routes: []contract.SeatRoute{
		{Role: RoleReviewer, DriverID: "claude-code", Model: "m-a"}, {Role: RoleReviewer, DriverID: "claude-code", Model: "m-b"},
	}}
	auth := harness.Authority{ReadOnly: true}
	builder := Route{DriverID: "codex"}
	r1, ind1, err1 := resolveSeatRoute(reg, routing, RoleReviewer, auth, &builder, 1, nil)
	r2, ind2, err2 := resolveSeatRoute(reg, routing, RoleReviewer, auth, &builder, 2, nil)
	r4, _, err4 := resolveSeatRoute(reg, routing, RoleReviewer, auth, &builder, 4, nil)
	if err1 != nil || err2 != nil || err4 != nil || !ind1 || !ind2 {
		t.Fatal(err1, err2, err4, ind1, ind2)
	}
	// the two configured models, then the registered default of the same harness, then around again
	if r1.DriverID != "claude-code" || r2.DriverID != "claude-code" || r1.Model == r2.Model || r4 != r1 {
		t.Fatalf("seat routes %+v %+v %+v: distinct models first, then wrap around", r1, r2, r4)
	}
	// with one other route every seat shares it (and is still independent of the builder)
	only := contract.RoutingConfig{}
	a, indA, _ := resolveSeatRoute(reg, only, RoleReviewer, auth, &builder, 1, nil)
	b, indB, _ := resolveSeatRoute(reg, only, RoleReviewer, auth, &builder, 2, nil)
	if a != b || !indA || !indB || a.DriverID != "claude-code" {
		t.Fatalf("%+v %+v", a, b)
	}
}
