package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
)

// Milestone 5 remediation: the Lead's idle slot, per-commit review cycles, an
// abort that sticks, durable escalation, orphaned read-only slots and the floor
// status at a new lease epoch.

func dispatchReviewer(v *Env, id, seat, sha string) (contract.SeatSlot, error) {
	return v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: seat, DriverID: "claude-code", SnapshotRef: sha})
}

func leaseState(v *Env, id string, epoch int) (state, reason string) {
	v.T.Helper()
	if err := v.St.DB().QueryRow(`SELECT state, COALESCE(ended_reason,'') FROM task_leases WHERE task_id=? AND lease_epoch=?`, id, epoch).Scan(&state, &reason); err != nil {
		v.T.Fatal(err)
	}
	return
}

// A Lead whose verified commit awaits review is idle: it yields its slot (the
// task stays active and keeps its lease) so that even a host with room for ONE
// seat can seat the reviewer the task is waiting for. A fix cycle takes it back.
func TestIdleLeadYieldsItsSlotSoAReviewerFitsAtQuotaOne(t *testing.T) {
	v := New(t)
	must(t, v.E.UpdateHostQuota(bg, alice, hostLocal, 1, 8))
	setPolicy(t, v, rule("auth", "builder_verifier", globs("auth/**")))
	id := v.Task("RM-1")
	if taskSlots(v, id) != 1 {
		t.Fatal("fixture: a running Lead holds its slot")
	}
	record(t, v, id, 1, passing("sha1", "auth/x.go"))

	if taskSlots(v, id) != 0 {
		t.Fatal("the Lead did not yield its slot while its commit awaits review")
	}
	if st := task(t, v, id); st.Status != "active" || st.Tier != "ACTIVE" {
		t.Fatalf("yielding the slot must not park the task: %+v", st)
	}
	if state, _ := leaseState(v, id, 1); state != "active" {
		t.Fatalf("the lease must survive the yield: %s", state)
	}
	if n := taskEvents(v, id, "task.lead_yielded"); n != 1 {
		t.Fatalf("task.lead_yielded events = %d", n)
	}
	// the sole slot is free for the reviewer: no deadlock
	slot, err := dispatchReviewer(v, id, "verifier-1", "sha1")
	if err != nil {
		t.Fatalf("a reviewer must fit at quota 1: %v", err)
	}
	// while the reviewer holds it, the Lead cannot take its slot back, and says so without writing to the ledger
	before := v.Count(`SELECT COUNT(*) FROM events WHERE task_id=?`, id)
	wantCode(t, v.E.AcquireLeadSlot(bg, hostLocal, 1, id), core.WaitHostQuotaExhausted)
	if after := v.Count(`SELECT COUNT(*) FROM events WHERE task_id=?`, id); after != before {
		t.Fatalf("a refused Lead re-acquisition wrote %d event(s)", after-before)
	}
	must(t, review(v, id, 1, "sha1", "verifier-1", contract.VerdictDefectsFound))
	must(t, v.E.ReleaseSeat(bg, slot.SlotID))

	// the fix cycle takes its compute back, fenced like every lease-holder write
	wantCode(t, v.E.AcquireLeadSlot(bg, hostLocal, 2, id), "fence_stale_epoch")
	must(t, v.E.AcquireLeadSlot(bg, hostLocal, 1, id))
	must(t, v.E.AcquireLeadSlot(bg, hostLocal, 1, id)) // idempotent
	if taskSlots(v, id) != 1 || v.Count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND seat_id='lead' AND state='active'`, id) != 1 {
		t.Fatal("the Lead must hold exactly one slot again")
	}
	// the next verified commit pends again, so it yields again
	record(t, v, id, 1, passing("sha2", "auth/x.go"))
	if taskSlots(v, id) != 0 {
		t.Fatal("the Lead did not yield for the second commit")
	}
}

// Two tasks both waiting for a verifier on a host with quota 2: both Leads are
// idle, so both reviewers fit. (With the Leads holding slots the quota would be
// full and neither review could ever start.)
func TestTwoTasksNeedingVerifiersFitAtQuotaTwo(t *testing.T) {
	v := New(t)
	must(t, v.E.UpdateHostQuota(bg, alice, hostLocal, 2, 8))
	setPolicy(t, v, rule("auth", "builder_verifier", globs("auth/**")))
	a, b := v.Task("RM-2A"), v.Task("RM-2B")
	if v.Count(`SELECT COUNT(*) FROM seat_slots WHERE state='active'`) != 2 {
		t.Fatal("fixture: both Leads hold a slot")
	}
	record(t, v, a, 1, passing("sha-a", "auth/x.go"))
	record(t, v, b, 1, passing("sha-b", "auth/y.go"))
	if v.Count(`SELECT COUNT(*) FROM seat_slots WHERE state='active'`) != 0 {
		t.Fatal("both idle Leads must have yielded")
	}
	sa, err := dispatchReviewer(v, a, "verifier-1", "sha-a")
	must(t, err)
	sb, err := dispatchReviewer(v, b, "verifier-1", "sha-b")
	must(t, err)
	must(t, review(v, a, 1, "sha-a", "verifier-1", contract.VerdictClean))
	must(t, review(v, b, 1, "sha-b", "verifier-1", contract.VerdictClean))
	must(t, v.E.ReleaseSeat(bg, sa.SlotID))
	must(t, v.E.ReleaseSeat(bg, sb.SlotID))
	must(t, v.E.CompleteTask(bg, hostLocal, 1, a))
	must(t, v.E.CompleteTask(bg, hostLocal, 1, b))
	if v.Count(`SELECT COUNT(*) FROM seat_slots WHERE state='active'`) != 0 {
		t.Fatal("slots leaked")
	}
}

// A Lead that holds no slot on purpose must not be pushed back through the queue
// when its host reconnects after a partition.
func TestAnIdleLeadIsNotRequeuedWhenItsHostReconnects(t *testing.T) {
	v := New(t)
	setPolicy(t, v, rule("auth", "builder_verifier", globs("auth/**")))
	id := v.Task("RM-3")
	record(t, v, id, 1, passing("sha1", "auth/x.go"))
	partition(t, v)
	if st := task(t, v, id); st.Status != "frozen_partition" {
		t.Fatalf("fixture: %+v", st)
	}
	if _, err := v.E.HostHeartbeat(bg, hostLocal, contract.HostHeartbeat{HeldLeases: []contract.HeldLease{{TaskID: id, LeaseEpoch: 1}}}); err != nil {
		t.Fatal(err)
	}
	st := task(t, v, id)
	if st.Status != "active" || taskSlots(v, id) != 0 {
		t.Fatalf("an idle Lead must come back active and slot-less, not through the queue: %+v slots=%d", st, taskSlots(v, id))
	}
}

// Two reviewers rejecting the SAME commit are one failed review round: only a
// SECOND consecutive commit that also fails review trips the breaker.
func TestTwoReviewersRejectingOneCommitAreOneFailedCycle(t *testing.T) {
	v := New(t)
	setPolicy(t, v, rule("auth", "team_of_reviewers", globs("auth/**")))
	id := v.Task("RM-4")
	record(t, v, id, 1, passing("sha1", "auth/x.go"))
	must(t, review(v, id, 1, "sha1", "reviewer-1", contract.VerdictDefectsFound))
	must(t, review(v, id, 1, "sha1", "reviewer-2", contract.VerdictDefectsFound))

	if n := v.Count(`SELECT COUNT(*) FROM task_cycles WHERE task_id=? AND outcome='failed' AND family_key='review_defects'`, id); n != 1 {
		t.Fatalf("two reviewers on one commit recorded %d failed cycles, want 1", n)
	}
	if v.Count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=? AND verdict='defects_found'`, id) != 2 {
		t.Fatal("both verdicts are still recorded as verdicts")
	}
	if st := task(t, v, id); st.Status != "active" {
		t.Fatalf("one failed round must give the builder a fix cycle, not park the task: %+v", st)
	}
	// a second commit that is also rejected IS the stuck loop
	record(t, v, id, 1, passing("sha2", "auth/x.go"))
	must(t, review(v, id, 1, "sha2", "reviewer-1", contract.VerdictDefectsFound))
	if st := task(t, v, id); st.Status != "parked_needs_decision" {
		t.Fatalf("two consecutive rejected commits must escalate: %+v", st)
	}
	if n := v.Count(`SELECT COUNT(*) FROM task_cycles WHERE task_id=? AND outcome='failed' AND family_key='review_defects'`, id); n != 2 {
		t.Fatalf("failed review cycles = %d, want 2 (one per commit)", n)
	}
}

// Ruling abort_task on a stuck-loop decision actually aborts: the lease ends,
// the slots are gone, the task is parked_blocked/aborted_by_human and is never
// runnable again unless a human resumes it. retry_fresh still reactivates.
func TestAbortTaskRulingAbortsTheTask(t *testing.T) {
	v := New(t)
	id := v.Task("RM-5")
	for i := 0; i < 2; i++ {
		_, _, err := v.E.RecordCycleFailure(bg, hostLocal, 1, id, "build", "compile_error", "does not compile")
		must(t, err)
	}
	dec := v.Str(`SELECT decision_id FROM decisions WHERE task_id=? AND status='open'`, id)
	_, err := v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: dec, ExpectedDecisionRevision: 1, ChoiceID: core.ChoiceAbortTask})
	must(t, err)

	st := task(t, v, id)
	if st.Status != "parked_blocked" || st.Tier != "PARKED" || st.Reason != core.WaitAbortedByHuman {
		t.Fatalf("an aborted task is parked_blocked/aborted_by_human: %+v", st)
	}
	if state, reason := leaseState(v, id, 1); state != "ended" || reason != "aborted" {
		t.Fatalf("the lease must end: %s %s", state, reason)
	}
	if taskSlots(v, id) != 0 || st.Queued {
		t.Fatalf("an aborted task holds no compute and is not queued: slots=%d %+v", taskSlots(v, id), st)
	}
	if taskEvents(v, id, "task.aborted") != 1 {
		t.Fatal("task.aborted event missing")
	}
	tasks, err := v.E.ListRunnableTasks(bg, hostLocal)
	must(t, err)
	for _, r := range tasks {
		if r.TaskID == id {
			t.Fatalf("an aborted task is still runnable: %+v", r)
		}
	}
	// nothing the old holder writes is accepted, and no sweep brings the task back
	_, _, err = v.E.RecordCycleFailure(bg, hostLocal, 1, id, "build", "x", "x")
	wantCode(t, err, "fence_task_not_active")
	if _, err := v.E.ScheduleWaitingTasks(bg); err != nil {
		t.Fatal(err)
	}
	if st := task(t, v, id); st.Status != "parked_blocked" || taskSlots(v, id) != 0 {
		t.Fatalf("a scheduling pass revived an aborted task: %+v", st)
	}
	// the human commands that remain are the ones that never restart it
	if r := cmd(t, v, alice, id, contract.CmdArchive); r.Status != "parked_blocked" {
		t.Fatalf("%+v", r)
	}
	// the archive sweep re-checks "parked with no open decision" before it tears down: it must not read that as a closure to settle
	v.Clk.Advance(archGrace + time.Second)
	if res := sweep(t, v, &fakeHooks{}); res.Archived != 1 {
		t.Fatalf("sweep: %+v", res)
	}
	if st := task(t, v, id); st.Tier != "ARCHIVED" || st.Status != "parked_blocked" || taskSlots(v, id) != 0 {
		t.Fatalf("the archive of an aborted task revived it: %+v", st)
	}
}

// When the runner's alternating-family retries are exhausted it escalates through
// Core: the task parks on a needs_decision and its Lead slot is released.
func TestExhaustedRetriesEscalateDurably(t *testing.T) {
	v := New(t)
	id := v.Task("RM-6")
	for _, fam := range []string{"no_commit", "verify_failed", "no_commit", "verify_failed", "no_commit", "verify_failed"} {
		esc, _, err := v.E.RecordCycleFailure(bg, hostLocal, 1, id, "build", fam, "failed: "+fam)
		must(t, err)
		if esc {
			t.Fatalf("alternating families must not trip the 2-cycle breaker (%s)", fam)
		}
	}
	if taskSlots(v, id) != 1 {
		t.Fatal("fixture: the task holds its Lead slot")
	}
	_, err := v.E.EscalateExhaustedRetries(bg, hostLocal, 1, id, 0, "x")
	wantCode(t, err, "bad_attempts")
	_, err = v.E.EscalateExhaustedRetries(bg, hostLocal, 2, id, 6, "x")
	wantCode(t, err, "fence_stale_epoch")

	dec, err := v.E.EscalateExhaustedRetries(bg, hostLocal, 1, id, 6, "verify_failed: tests fail")
	must(t, err)
	if st := task(t, v, id); st.Status != "parked_needs_decision" || st.Tier != "PARKED" {
		t.Fatalf("%+v", st)
	}
	if taskSlots(v, id) != 0 {
		t.Fatal("the escalated task still holds its Lead slot")
	}
	var def, choices string
	if err := v.St.DB().QueryRow(`SELECT r.default_choice_id, r.choices FROM decisions d JOIN decision_revisions r ON r.decision_id=d.decision_id AND r.revision=d.revision WHERE d.decision_id=? AND d.status='open' AND d.escalation_kind='needs_decision'`, dec).Scan(&def, &choices); err != nil {
		t.Fatalf("no open needs_decision %s: %v", dec, err)
	}
	if def != core.ChoiceRetryFresh || !strings.Contains(choices, core.ChoiceRetryFresh) || !strings.Contains(choices, core.ChoiceAbortTask) {
		t.Fatalf("choices %s default %s", choices, def)
	}
	// the ruling resumes it
	_, err = v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: dec, ExpectedDecisionRevision: 1, ChoiceID: core.ChoiceRetryFresh})
	must(t, err)
	if st := task(t, v, id); st.Status != "active" || taskSlots(v, id) != 1 {
		t.Fatalf("retry_fresh must resume it: %+v", st)
	}
}

// Read-only slots are ephemeral: one still active when a runner starts was
// leaked by a process that died. They are reclaimed; the Lead slot is not.
func TestReleaseHostReadOnlySlotsReclaimsOnlyOrphans(t *testing.T) {
	v := New(t)
	id := v.Task("RM-7")
	if _, err := dispatchReviewer(v, id, "verifier-1", "sha1"); err != nil {
		t.Fatal(err)
	}
	if _, err := dispatchReviewer(v, id, "reviewer-2", "sha1"); err != nil {
		t.Fatal(err)
	}
	if taskSlots(v, id) != 3 {
		t.Fatal("fixture: lead + two read-only seats")
	}
	_, err := v.E.ReleaseHostReadOnlySlots(bg, "")
	wantCode(t, err, "missing_fields")
	n, err := v.E.ReleaseHostReadOnlySlots(bg, hostLocal)
	must(t, err)
	if n != 2 || taskSlots(v, id) != 1 || v.Count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND seat_id='lead' AND state='active'`, id) != 1 {
		t.Fatalf("released %d, slots left %d: only the read-only slots may go", n, taskSlots(v, id))
	}
	if again, err := v.E.ReleaseHostReadOnlySlots(bg, hostLocal); err != nil || again != 0 {
		t.Fatalf("second reclaim: %d %v", again, err)
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind='seat.released' AND json_extract(detail,'$.reason')='orphaned_read_only_slot'`, id) != 2 {
		t.Fatal("each reclaimed slot is audited")
	}
}

// The floor STATUS is per lease epoch: a pause/resume starts a new epoch with no
// commit fact, so a stale "satisfied"/"pending" must not be shown - but the
// ratchet (required reviewers, rule) is kept.
func TestEvidenceFloorStatusResetsAtANewLeaseEpoch(t *testing.T) {
	v := New(t)
	setPolicy(t, v, rule("auth", "team_of_reviewers", globs("auth/**")))
	id := v.Task("RM-8")
	record(t, v, id, 1, passing("sha1", "auth/x.go"))
	must(t, review(v, id, 1, "sha1", "reviewer-1", contract.VerdictClean))
	must(t, review(v, id, 1, "sha1", "reviewer-2", contract.VerdictClean))
	if _, _, status, _ := floor(v, id); status != "satisfied" {
		t.Fatalf("fixture: %q", status)
	}

	cmd(t, v, alice, id, contract.CmdPause)
	cmd(t, v, alice, id, contract.CmdResume)
	if st := task(t, v, id); st.Epoch != 2 || st.Status != "active" {
		t.Fatalf("fixture: %+v", st)
	}
	shape, ruleID, status, required := floor(v, id)
	if status != "" {
		t.Fatalf("a new epoch with no commit fact must not show %q", status)
	}
	if required != 2 || ruleID != "auth" || shape != string(contract.TopologyTeamOfReviewers) {
		t.Fatalf("the ratchet was lost: %s %s %d", shape, ruleID, required)
	}
	// and the runner-facing view agrees: there is no commit to review at epoch 2
	tasks, err := v.E.ListRunnableTasks(bg, hostLocal)
	must(t, err)
	for _, r := range tasks {
		if r.TaskID == id && (r.CommitSHA != "" || r.EvidenceFloorStatus == contract.FloorSatisfied) {
			t.Fatalf("epoch 2 shows %+v", r)
		}
	}
}

// An idle Lead stays slot-less across an operator decision round-trip. The
// ruling reactivates the task, but its verified commit is still waiting for
// independent review: taking the only host slot back would deadlock quota 1.
func TestIdleLeadStaysSlotlessAfterDecisionRoundTripAtQuotaOne(t *testing.T) {
	v := New(t)
	must(t, v.E.UpdateHostQuota(bg, alice, hostLocal, 1, 8))
	setPolicy(t, v, rule("auth", "builder_verifier", globs("auth/**")))
	id := v.Task("RM-9")
	record(t, v, id, 1, passing("sha1", "auth/x.go"))
	if v.Count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND seat_id='lead' AND state='active'`, id) != 0 {
		t.Fatal("fixture: the idle Lead must already have yielded its slot")
	}

	ref, err := v.E.OpenDecision(bg, alice, core.OpenDecisionRequest{TaskID: id, Escalation: contract.EscalationNeedsDecision, Tier: contract.TierRoutine,
		Summary: "Proceed with the reviewed change?", Evidence: []string{"operator review requested"}, Choices: Choices(), DefaultChoiceID: "opt_keep", CostOfWaiting: "review is blocked"})
	must(t, err)
	if st := task(t, v, id); st.Status != "parked_needs_decision" {
		t.Fatalf("fixture: the decision must park the task: %+v", st)
	}
	_, err = v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: ref.DecisionID, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
	must(t, err)

	st := task(t, v, id)
	if st.Status != "active" || st.Tier != "ACTIVE" || st.Reason != "" || st.Queued {
		t.Fatalf("the ruling must reactivate the task without queueing it: %+v", st)
	}
	if v.Count(`SELECT COUNT(*) FROM tasks WHERE task_id=? AND archive_grace_until IS NULL AND archive_claimed_at IS NULL`, id) != 1 {
		t.Fatal("reactivation must clear any archive claim and grace deadline")
	}
	if n := v.Count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND seat_id='lead' AND state='active'`, id); n != 0 {
		t.Fatalf("an idle Lead awaiting review re-acquired %d active slot(s)", n)
	}
	if n := slots(v, hostLocal); n != 0 {
		t.Fatalf("the host's only slot must still be free for the reviewer, used=%d", n)
	}
	if _, _, status, _ := floor(v, id); status != string(contract.FloorPendingBeforeAcceptance) {
		t.Fatalf("the evidence floor must still await acceptance: %q", status)
	}
	slot, err := dispatchReviewer(v, id, "verifier-1", "sha1")
	if err != nil {
		t.Fatalf("the reviewer must fit in the slot the Lead did not retake: %v", err)
	}
	must(t, v.E.ReleaseSeat(bg, slot.SlotID))
}

func openDecisionWithChoices(t *testing.T, v *Env, taskID string, choices []contract.Choice, def string) string {
	t.Helper()
	ref, err := v.E.OpenDecision(bg, alice, core.OpenDecisionRequest{TaskID: taskID, Escalation: contract.EscalationNeedsDecision, Tier: contract.TierRoutine,
		Summary: "What should happen to this task?", Evidence: []string{"operator escalation"}, Choices: choices, DefaultChoiceID: def, CostOfWaiting: "work remains blocked"})
	must(t, err)
	return ref.DecisionID
}

func abortChoices() []contract.Choice {
	return []contract.Choice{{ChoiceID: core.ChoiceAbortTask, Label: "1. Abort"}, {ChoiceID: "opt_continue", Label: "2. Continue"}}
}

// Closing an unrelated open decision must not resurrect a task another ruling
// already aborted: the abort is final until a human explicitly reopens the work.
func TestSecondDecisionClosureDoesNotReviveAbortedTask(t *testing.T) {
	v := New(t)
	id := v.Task("RM-10")
	d1 := openDecisionWithChoices(t, v, id, abortChoices(), core.ChoiceAbortTask)
	d2 := openDecisionWithChoices(t, v, id, Choices(), "opt_keep")
	if v.Count(`SELECT COUNT(*) FROM decisions WHERE task_id=? AND status='open'`, id) != 2 {
		t.Fatal("fixture: exactly two decisions must be open")
	}

	_, err := v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: d1, ExpectedDecisionRevision: 1, ChoiceID: core.ChoiceAbortTask})
	must(t, err)
	if st := task(t, v, id); st.Status != "parked_blocked" || st.Reason != core.WaitAbortedByHuman {
		t.Fatalf("fixture: abort did not stick: %+v", st)
	}
	_, err = v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: d2, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
	must(t, err)

	st := task(t, v, id)
	if st.Status != "parked_blocked" || st.Tier != "PARKED" || st.Reason != core.WaitAbortedByHuman || st.Queued {
		t.Fatalf("closing the second decision revived the aborted task: %+v", st)
	}
	if n := taskSlots(v, id); n != 0 {
		t.Fatalf("the revived task holds %d active slot(s)", n)
	}
	if state, reason := leaseState(v, id, 1); state != "ended" || reason != "aborted" {
		t.Fatalf("the aborted lease must remain ended: %s %s", state, reason)
	}
}

// The frozen form of the same race must keep the abort as the status restored
// when the partitioned host reconnects.
func TestSecondDecisionClosureDoesNotRewriteFrozenAbortedTask(t *testing.T) {
	v := New(t)
	id := v.Task("RM-11")
	d1 := openDecisionWithChoices(t, v, id, abortChoices(), core.ChoiceAbortTask)
	d2 := openDecisionWithChoices(t, v, id, Choices(), "opt_keep")
	partition(t, v)
	if st := task(t, v, id); st.Status != "frozen_partition" || st.FrozenFrom != "parked_needs_decision" {
		t.Fatalf("fixture: task must freeze from its decision park: %+v", st)
	}

	_, err := v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: d1, ExpectedDecisionRevision: 1, ChoiceID: core.ChoiceAbortTask})
	must(t, err)
	if st := task(t, v, id); st.Status != "frozen_partition" || st.FrozenFrom != "parked_blocked" || st.Reason != core.WaitAbortedByHuman {
		t.Fatalf("fixture: frozen abort was not recorded as the restore state: %+v", st)
	}
	_, err = v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: d2, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
	must(t, err)

	st := task(t, v, id)
	if st.Status != "frozen_partition" || st.FrozenFrom != "parked_blocked" || st.Reason != core.WaitAbortedByHuman {
		t.Fatalf("closing the second decision rewrote the frozen abort: %+v", st)
	}
	_, err = v.E.HostHeartbeat(bg, hostLocal, contract.HostHeartbeat{HeldLeases: []contract.HeldLease{{TaskID: id, LeaseEpoch: 1}}})
	must(t, err)
	st = task(t, v, id)
	if st.Status != "parked_blocked" || st.Tier != "PARKED" || st.Reason != core.WaitAbortedByHuman || st.Queued {
		t.Fatalf("reconnect must restore the abort, not runnable work: %+v", st)
	}
}
