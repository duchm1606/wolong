package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/harness"
)

func bg() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), ioTimeout)
}

// ---- scout ---------------------------------------------------------------------

func (r *Runner) startScout(t contract.RunnableTask) {
	key := "scout:" + t.TaskID
	if r.coolingDown(key) {
		return
	}
	r.start(key, t.TaskID, kindScout, t.LeaseEpoch, func(ctx context.Context) { r.scout(ctx, t, key) })
}

// scout runs the read-only first look at a task that holds no write lease yet.
// The seat is pinned to the repository's HEAD commit, holds one host slot for as
// long as it runs, and gives it back when it ends.
func (r *Runner) scout(ctx context.Context, t contract.RunnableTask, key string) {
	say := r.emitter(t.TaskID, contract.ScoutSeatID)
	proj, ok := r.projectOf(t.ProjectID)
	if !ok {
		r.skipUnconfigured(t.ProjectID)
		return
	}
	head, err := proj.wt.SourceHead(ctx)
	if err != nil {
		r.logf("scout %s: %v", t.TaskID, err)
		r.cooldown(key)
		return
	}
	routing, err := r.cfg.Core.EffectiveRouting(ctx)
	if err != nil {
		r.logf("scout %s: routing: %v", t.TaskID, err)
		r.cooldown(key)
		return
	}
	auth := harness.Authority{ReadOnly: true}
	route, _, err := resolveRoute(r.cfg.Registry, routing, RoleScout, auth, nil)
	if err != nil {
		say("no_route", err.Error())
		r.cooldown(key)
		return
	}
	// The seat is this runner's to run until Core says where it was placed.
	defer r.claimSeat(t.TaskID, contract.ScoutSeatID)()
	slot, err := r.cfg.Core.DispatchReadOnlySeat(ctx, contract.SeatDispatchRequest{
		TaskID: t.TaskID, SeatID: contract.ScoutSeatID, DriverID: route.DriverID, SnapshotRef: head,
		Role: RoleScout, Model: route.Model, Thinking: route.Thinking,
	})
	if err != nil {
		if !noCapacity(err) && !seatAlreadyPlaced(err) && ctx.Err() == nil {
			r.logf("scout %s: dispatch: %v", t.TaskID, err)
		}
		r.cooldown(key)
		return
	}
	if slot.HostID != r.cfg.HostID {
		// Placed on another host: that host's runner picks the seat up from its own
		// placed seats, runs it against the pinned snapshot and records what it
		// found. The slot stays active; it is that host's to release.
		r.logf("scout %s: placed on host %s (pinned at %s)", t.TaskID, slot.HostID, short(head))
		return
	}
	// A scout placed here is run like every placed seat: against a detached checkout
	// of the commit it is pinned to, whichever host dispatched it. runPlaced records
	// what it found and releases the slot.
	r.runPlaced(ctx, contract.PlacedSeat{
		SlotID: slot.SlotID, TaskID: t.TaskID, ProjectID: t.ProjectID, TaskTitle: t.Title, TaskBody: t.Body, RefKind: t.RefKind, RefID: t.RefID,
		SeatID: contract.ScoutSeatID, Role: RoleScout, DriverID: route.DriverID, Model: route.Model, Thinking: route.Thinking,
		LeaseEpoch: slot.LeaseEpoch, SnapshotRef: head,
	})
}

// ---- builder -------------------------------------------------------------------

// buildRetryKey names the builder seat run in the transient-failure accounting.
const buildRetryKey = "build"

// build runs one builder cycle: provision the worktree, run a writable seat bound
// to (task, lease epoch), then check what it did against reality: a new commit,
// a clean tree, and a verification command the runner ran itself.
func (r *Runner) build(ctx context.Context, t contract.RunnableTask, fix *defect) {
	eng, epoch := r.cfg.Core, t.LeaseEpoch
	say := r.emitter(t.TaskID, contract.LeadSeatID)
	key := "task:" + t.TaskID
	proj, ok := r.projectOf(t.ProjectID)
	if !ok {
		r.skipUnconfigured(t.ProjectID)
		return
	}
	verifyCmd := proj.verifyCmd

	wt, err := proj.wt.Provision(ctx, t.TaskID)
	if err != nil {
		say("workspace_failed", "could not provision the task worktree: "+clip(err.Error(), 200))
		r.logf("build %s: %v", t.TaskID, err)
		r.cooldown(key)
		return
	}
	r.mu.Lock()
	st := r.stateOf(t.TaskID, epoch)
	reported := st.ckpt
	lastFail := st.lastFail
	r.mu.Unlock()
	if !reported {
		if _, err := eng.ReportCheckpoint(ctx, contract.CheckpointReport{TaskID: t.TaskID, LeaseEpoch: epoch, WIPBranch: wt.Branch, WorkspacePath: wt.Path, Summary: "task worktree provisioned"}); err != nil {
			r.abortOrCool(err, "build "+t.TaskID+": checkpoint", key)
			return
		}
		r.mu.Lock()
		r.stateOf(t.TaskID, epoch).ckpt = true
		r.mu.Unlock()
	}

	routing, err := eng.EffectiveRouting(ctx)
	if err != nil {
		r.abortOrCool(err, "build "+t.TaskID+": routing", key)
		return
	}
	auth := r.builderAuthority(wt.Path)
	route, _, err := resolveRoute(r.cfg.Registry, routing, RoleBuilder, auth, nil)
	if err != nil {
		say("no_route", err.Error())
		r.cooldown(key)
		return
	}
	// A Lead whose commit awaited review yielded its slot; a fix cycle takes it back.
	if err := eng.AcquireLeadSlot(ctx, epoch, t.TaskID); err != nil {
		if noCapacity(err) {
			r.mu.Lock()
			st := r.stateOf(t.TaskID, epoch)
			first := !st.buildWaiting
			st.buildWaiting = true
			r.mu.Unlock()
			if first {
				say("build_waiting", "no free seat slot for the builder yet: it starts as soon as one frees up")
			}
			r.cooldown(key)
			return
		}
		r.abortOrCool(err, "build "+t.TaskID+": lead slot", key)
		return
	}
	r.mu.Lock()
	r.stateOf(t.TaskID, epoch).buildWaiting = false
	r.mu.Unlock()
	if err := eng.AdmitSeat(ctx, t.TaskID, route.DriverID, auth); err != nil {
		say("admission_refused", clip(err.Error(), 200))
		r.abortOrCool(err, "build "+t.TaskID+": admit", key)
		return
	}
	r.mu.Lock()
	r.stateOf(t.TaskID, epoch).builder = &route
	r.mu.Unlock()

	before, err := wt.Head(ctx)
	if err != nil {
		r.logf("build %s: %v", t.TaskID, err)
		r.cooldown(key)
		return
	}
	// What the worktree holds beyond HEAD is only carried into this attempt when
	// the runner knows where it came from (a park that is resuming); the unfinished
	// edits of an attempt that never ended cleanly are moved aside first, so they can
	// never be committed on a later attempt's account.
	workspace, ok := r.prepareAttempt(ctx, t, wt, before)
	if !ok {
		r.cooldown(key)
		return
	}
	say("started", fmt.Sprintf("builder on %s starts at %s in %s", route.DriverID, short(before), wt.Branch))
	prompt := buildPrompt(t, wt, fix, lastFail, workspace)
	out, runErr := r.runSeat(ctx, route, harness.SeatSpec{
		SeatID: contract.LeadSeatID, TaskID: t.TaskID, Role: RoleBuilder, Authority: auth, Workdir: wt.Path, Prompt: prompt,
	}, epoch)
	if ctx.Err() != nil {
		return // stopped, paused, frozen or superseded: nothing it produced is accepted
	}
	if runErr != nil {
		// The seat itself failed (would not start, timed out, crashed): not a defect
		// in the work, so no failed cycle. It is retried with backoff and, once the
		// budget is spent, the task is parked as blocked.
		r.seatFailed(t, buildRetryKey, contract.LeadSeatID, seatFamily(runErr), seatErrorExcerpt(runErr, out))
		r.flushBlocked(t)
		return
	}
	r.seatSucceeded(t, buildRetryKey)
	// What a builder that finished cleanly reported about its ambiguities. A
	// question for a human parks the task: nothing the builder left is committed,
	// verified or counted as a failed cycle; the next cycle resumes in the same
	// worktree once the decision is ruled.
	switch fo := r.consumeFunnel(t, epoch, contract.LeadSeatID, out, prompt); {
	case fo.fenced:
		return
	case fo.parked:
		// The edits it left are deliberate: the cycle that resumes after the ruling
		// starts from them, as long as nothing touched them in between.
		r.endAttempt(wt, epoch, attemptParked)
		say("parked", "the builder asked a question only a human can answer: the task is parked until it is ruled")
		return
	case fo.rejected != "":
		// It asked, and the ledger took no question: its work is NOT finished, so
		// it is neither committed, verified nor accepted. A failed cycle, so a
		// builder that does this again trips the stuck-loop breaker.
		r.failCycle(t, "build", fo.family, fo.rejected)
		return
	}
	// The seat ended cleanly: what it left is its finished result, whatever the
	// runner then makes of it.
	defer r.endAttempt(wt, epoch, attemptFinished)

	head, err := wt.Head(ctx)
	if err != nil {
		r.logf("build %s: %v", t.TaskID, err)
		r.cooldown(key)
		return
	}
	if head == before {
		// The seat's sandbox may keep git read-only for a linked worktree, so it
		// can edit files but not commit them. Whatever it left is committed here, by
		// the runner, outside the sandbox; the commit is then verified like any other.
		dirty, err := wt.Dirty(ctx)
		if err != nil {
			r.logf("build %s: %v", t.TaskID, err)
			r.cooldown(key)
			return
		}
		if dirty {
			sha, err := wt.CommitPending(ctx, fmt.Sprintf("wolong: changes of task %s (committed by the runner)", t.TaskID))
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				r.failCycle(t, "build", FamilyCommitFailed, "the runner could not commit the builder's changes: "+clip(err.Error(), 240))
				return
			}
			head = sha
			say("committed", fmt.Sprintf("builder left its changes uncommitted; the runner committed them as %s", short(head)))
		}
	}
	if head == before {
		r.failCycle(t, "build", FamilyNoCommit, "builder ended without making a new commit")
		return
	}
	if dirty, err := wt.Dirty(ctx); err != nil {
		r.logf("build %s: %v", t.TaskID, err)
		r.cooldown(key)
		return
	} else if dirty {
		r.failCycle(t, "build", FamilyDirty, "builder left uncommitted changes; the verification must describe the commit, so everything must be committed or discarded")
		return
	}
	vr, err := proj.wt.VerifyCommit(ctx, t.TaskID, head, verifyCmd, func(s harness.Session) func() { return r.track(t.TaskID, epoch, "verify", s) })
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		r.logf("build %s: verification could not run: %v", t.TaskID, err)
		r.cooldown(key)
		return
	}
	if vr.ExitCode != 0 {
		how := fmt.Sprintf("exited %d", vr.ExitCode)
		if vr.TimedOut {
			how = "timed out"
		}
		r.failCycle(t, "build", FamilyVerifyFailed, fmt.Sprintf("verification %q %s: %s", verifyCmd, how, vr.Digest))
		return
	}
	base, err := wt.Base(ctx)
	if err != nil {
		r.logf("build %s: %v", t.TaskID, err)
		r.cooldown(key)
		return
	}
	paths, err := wt.ChangedPaths(ctx, base)
	if err != nil {
		r.logf("build %s: %v", t.TaskID, err)
		r.cooldown(key)
		return
	}
	policy, err := eng.EffectivePolicy(ctx)
	if err != nil {
		r.abortOrCool(err, "build "+t.TaskID+": policy", key)
		return
	}
	var markers []string
	if configured := ConfiguredMarkers(policy.BlastRadiusRules); len(configured) > 0 {
		diff, truncated, err := wt.DiffText(ctx, base)
		if err != nil {
			r.logf("build %s: %v", t.TaskID, err)
			r.cooldown(key)
			return
		}
		markers = MatchMarkers(configured, paths, diff, truncated)
	}
	eval, err := eng.RecordCompletionFacts(ctx, epoch, t.TaskID, contract.CompletionFacts{
		SeatID: contract.LeadSeatID, Branch: wt.Branch, CommitSHA: head, ChangedPaths: paths, Markers: markers,
		VerifyCmd: verifyCmd, VerifyExitCode: vr.ExitCode, VerifyOutputDigest: vr.Digest,
		BuilderDriverID: route.DriverID, BuilderModel: route.modelLabel(), BuilderThinking: route.Thinking,
	})
	if err != nil {
		r.abortOrCool(err, "build "+t.TaskID+": completion facts", key)
		return
	}
	r.mu.Lock()
	st = r.stateOf(t.TaskID, epoch)
	st.lastFail, st.failures, st.defects = "", 0, nil
	r.mu.Unlock()
	say("verified", fmt.Sprintf("commit %s verified (%q exit 0, %d file(s) changed); evidence floor %s needs %d independent review(s)", short(head), verifyCmd, len(paths), eval.Topology, eval.RequiredReviewers))
	if _, err := eng.ReportCheckpoint(ctx, contract.CheckpointReport{TaskID: t.TaskID, LeaseEpoch: epoch, WIPBranch: wt.Branch, WorkspacePath: wt.Path, Summary: "verified commit " + short(head)}); err != nil {
		r.abortOrCool(err, "build "+t.TaskID+": checkpoint", key)
		return
	}
	if eval.RequiredReviewers == 0 {
		r.complete(ctx, contract.RunnableTask{TaskID: t.TaskID, ProjectID: t.ProjectID, LeaseEpoch: epoch, CommitSHA: head})
	}
}

// abortOrCool handles an error from a Core write: a fenced refusal means this
// runner's lease is gone and the work is simply abandoned; anything else is
// logged and retried after a cool-down.
func (r *Runner) abortOrCool(err error, what, key string) {
	if fenced(err) {
		r.logf("%s: refused, the lease no longer allows it: %v", what, err)
		return
	}
	if r.life.Err() == nil {
		r.logf("%s: %v", what, err)
	}
	r.cooldown(key)
}

// failCycle records one failed builder cycle and, when the breaker trips, says so.
func (r *Runner) failCycle(t contract.RunnableTask, phase, family, summary string) {
	say := r.emitter(t.TaskID, contract.LeadSeatID)
	say("failed", fmt.Sprintf("%s: %s", family, summary))
	c, cancel := bg()
	defer cancel()
	res, err := r.cfg.Core.RecordCycleFailure(c, contract.CycleFailureRequest{TaskID: t.TaskID, LeaseEpoch: t.LeaseEpoch, Phase: phase, FamilyKey: family, Summary: summary})
	escalated, decisionID := res.Escalated, res.DecisionID
	if err != nil {
		r.abortOrCool(err, "cycle failure of "+t.TaskID, "task:"+t.TaskID)
		return
	}
	r.mu.Lock()
	st := r.stateOf(t.TaskID, t.LeaseEpoch)
	st.lastFail = family + ": " + summary
	st.failures++
	capped := st.failures >= maxBuildFailures && !escalated
	if escalated {
		st.failures = 0
	}
	r.mu.Unlock()
	if escalated {
		say("escalated", fmt.Sprintf("stuck loop (%s): task parked, decision %s needs a ruling", family, decisionID))
		return
	}
	if !capped {
		return
	}
	// Alternating failure families never trip the 2-cycle breaker, so the runner
	// escalates durably itself: the task parks on a needs_decision and its Lead
	// slot is released, instead of an idle task holding quota forever.
	id, err := r.cfg.Core.EscalateExhaustedRetries(c, contract.EscalationRequest{TaskID: t.TaskID, LeaseEpoch: t.LeaseEpoch, Attempts: maxBuildFailures, Summary: family + ": " + summary})
	if err != nil {
		r.abortOrCool(err, "escalation of "+t.TaskID, "task:"+t.TaskID)
		return
	}
	r.mu.Lock()
	r.stateOf(t.TaskID, t.LeaseEpoch).failures = 0
	r.mu.Unlock()
	say("escalated", fmt.Sprintf("%d failed builder cycles without converging: task parked, decision %s needs a ruling", maxBuildFailures, id))
}

// complete asks Core to accept the task. Core itself refuses unless the ledger
// holds a passing fact at this lease epoch AND the evidence floor is satisfied.
//
// A project that opted in to delivery has its accepted commit delivered first,
// while this runner still holds the fenced lease: a task that is done is then a
// task whose commit was delivered, and a delivery that cannot be done parks the
// task as blocked instead of completing it.
func (r *Runner) complete(ctx context.Context, t contract.RunnableTask) {
	var delivery *contract.Delivery
	if proj, ok := r.projectOf(t.ProjectID); ok && proj.deliveryMode != "" {
		d, ok := r.deliver(ctx, t, proj)
		if !ok {
			return
		}
		delivery = d
	}
	var err error
	if delivery != nil {
		err = r.cfg.Core.CompleteTaskDelivered(ctx, contract.CompleteTaskRequest{TaskID: t.TaskID, LeaseEpoch: t.LeaseEpoch, Delivery: delivery})
	} else {
		err = r.cfg.Core.CompleteTask(ctx, t.LeaseEpoch, t.TaskID)
	}
	if err != nil {
		r.abortOrCool(err, "completion of "+t.TaskID, "task:"+t.TaskID)
		return
	}
	line := fmt.Sprintf("task accepted at commit %s", short(t.CommitSHA))
	if delivery != nil {
		line = fmt.Sprintf("task accepted at commit %s; delivered by %s as %s", short(t.CommitSHA), delivery.Mode, short(delivery.CommitSHA))
	}
	r.say(t.TaskID, contract.LeadSeatID, "completed", line)
	if proj, ok := r.projectOf(t.ProjectID); ok {
		proj.wt.clearState(t.TaskID) // the task is done: its delivery and attempt records have served
	}
	r.mu.Lock()
	delete(r.state, t.TaskID)
	delete(r.held, t.TaskID)
	r.mu.Unlock()
}

// digestTail is what a digest (see digest) says of the end of the output: the
// size and hash of it are for the ledger, not for the person reading an excerpt.
func digestTail(d string) string {
	if _, tail, ok := strings.Cut(d, " tail="); ok {
		return "output " + tail
	}
	return d
}

// deliver delivers an accepted task's commit as its project asked, and returns
// the record Core keeps of it. ok is false when the task must not be completed
// now: the delivery was refused (the task is then parked as blocked, with a
// concise reason), is to be tried again (the base branch moved, a step could not
// run), or the lease is gone.
//
// What is delivered derives from the accepted commit alone (t.CommitSHA: the
// commit the ledger's verification fact and every review verdict describe),
// never from wherever the task branch points now: a commit added to the task
// branch after the review is never delivered, and a task branch that moved past
// the accepted commit parks the task instead of completing it. The accepted
// commit is rebased onto the base branch in a detached scratch checkout, so what
// is delivered is what the base will contain: when that changed the commit it is
// verified again, by the runner, in that checkout, before anything moves. A
// restarted runner recognises a rebase or delivery of a previous attempt only by
// its own delivery record (see deliveryRecord), which ties the rebased commit to
// this accepted commit, lease epoch and base tip. It runs under the repository's
// delivery lock, so two tasks never race to move one branch.
func (r *Runner) deliver(ctx context.Context, t contract.RunnableTask, proj *project) (*contract.Delivery, bool) {
	m := proj.wt
	wt := Worktree{TaskID: t.TaskID, Path: m.Path(t.TaskID), Branch: BranchPrefix + t.TaskID, m: m}
	key := "task:" + t.TaskID
	accepted := t.CommitSHA
	block := func(why, excerpt string) (*contract.Delivery, bool) {
		r.say(t.TaskID, contract.LeadSeatID, "delivery_failed", clip(why+": "+excerpt, 200))
		r.markBlocked(t, "delivery of the accepted commit failed: "+why, excerpt)
		r.flushBlocked(t)
		return nil, false
	}
	// retry gives up for now without parking the task: whatever failed is not a
	// verdict on the work.
	retry := func(err error) (*contract.Delivery, bool) {
		if ctx.Err() == nil {
			r.logf("deliver %s: %v", t.TaskID, err)
			r.cooldown(key)
		}
		return nil, false
	}
	delivered := func(commit string) (*contract.Delivery, bool) {
		return &contract.Delivery{Mode: proj.deliveryMode, TargetBranch: m.BaseBranch, CommitSHA: commit, Status: "delivered"}, true
	}
	hook := proj.deliveryMode == DeliveryHook
	base := m.BaseBranch

	if !commitIDPattern.MatchString(accepted) {
		return block("the accepted commit is not a full commit id", clip(accepted, 80))
	}
	unlock, err := m.lockDelivery(ctx)
	if err != nil {
		return retry(err)
	}
	defer unlock()

	if _, err := os.Lstat(wt.Path); err != nil {
		return block("the task worktree is gone", clip(err.Error(), 300))
	}
	// A runner of an older version rebased in the task worktree and may have died
	// in the middle of it.
	if err := wt.AbortRebase(ctx); err != nil {
		return retry(err)
	}
	if !m.commitExists(ctx, accepted) {
		return block("the accepted commit is not in the repository", short(accepted))
	}
	rec, _ := m.readDelivery(t.TaskID)
	recOK := rec.matches(t.LeaseEpoch, accepted)
	head, err := wt.Head(ctx)
	if err != nil {
		return retry(err)
	}
	if head != accepted && !(recOK && head == rec.Rebased) {
		// Something committed to the task branch after the review: that commit was
		// never reviewed, so neither it nor the task is accepted on its account.
		return block("the task branch moved past the reviewed commit",
			fmt.Sprintf("the reviewed commit is %s but the task branch is at %s: a commit nobody reviewed is never delivered", short(accepted), short(head)))
	}
	if dirty, err := wt.Dirty(ctx); err != nil {
		return retry(err)
	} else if dirty {
		return block("the task worktree has uncommitted changes", "the accepted commit is not all there is in the worktree, so it is not delivered")
	}
	var tip string
	if hook {
		tip, err = m.SourceHead(ctx)
	} else {
		tip, err = m.BranchTip(ctx, base)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, false
		}
		return block("the base branch cannot be read", clip(err.Error(), 300))
	}
	if !hook {
		// A restart after the base branch moved but before Core was told: the
		// accepted commit, or the rebase of it this runner recorded and verified, is
		// already in the base branch, so there is nothing left to deliver.
		if in, err := isAncestor(ctx, m.Repo, accepted, tip); err != nil {
			return retry(err)
		} else if in {
			return delivered(accepted)
		}
		if recOK && rec.Verified && m.commitExists(ctx, rec.Rebased) {
			if in, err := isAncestor(ctx, m.Repo, rec.Rebased, tip); err != nil {
				return retry(err)
			} else if in {
				return delivered(rec.Rebased)
			}
		}
	}

	// The candidate: the accepted commit itself when it already sits on the tip
	// (the build verified exactly it), else its rebase onto the tip.
	var cand string
	var verified bool
	var snap *Snapshot
	defer func() {
		if snap != nil {
			c, cancel := bg()
			defer cancel()
			snap.Remove(c)
		}
	}()
	upToDate, err := isAncestor(ctx, m.Repo, tip, accepted)
	switch {
	case err != nil:
		return retry(err)
	case upToDate:
		cand, verified = accepted, true
	case recOK && rec.Onto == tip && m.commitExists(ctx, rec.Rebased):
		cand, verified = rec.Rebased, rec.Verified
	default:
		cand, snap, err = m.RebaseCommit(ctx, t.TaskID, accepted, tip)
		if err != nil {
			var conflict *RebaseConflict
			switch {
			case ctx.Err() != nil:
				return nil, false
			case errors.As(err, &conflict):
				return block("the task does not rebase cleanly onto the base branch", conflict.Error())
			}
			return block("the task could not be rebased onto the base branch", clip(err.Error(), 300))
		}
		if err := m.writeDelivery(t.TaskID, deliveryRecord{LeaseEpoch: t.LeaseEpoch, Accepted: accepted, Onto: tip, Rebased: cand}); err != nil {
			return retry(fmt.Errorf("recording the delivery: %w", err))
		}
	}

	// The ledger's verification fact describes the accepted commit; a rebased commit
	// is another one, and nothing is delivered that the runner did not verify.
	if !verified {
		track := func(s harness.Session) func() { return r.track(t.TaskID, t.LeaseEpoch, "verify", s) }
		var vr VerifyResult
		if snap != nil && snap.Commit == cand {
			vr, err = snap.at().Verify(ctx, proj.verifyCmd, track)
		} else {
			vr, err = m.VerifyCommit(ctx, t.TaskID, cand, proj.verifyCmd, track)
		}
		switch {
		case ctx.Err() != nil:
			return nil, false
		case err != nil:
			return retry(fmt.Errorf("verification after the rebase could not run: %w", err))
		case vr.ExitCode != 0:
			how := fmt.Sprintf("exited %d", vr.ExitCode)
			if vr.TimedOut {
				how = "timed out"
			}
			return block("verification failed after rebasing onto the base branch", fmt.Sprintf("%q %s: %s", clip(proj.verifyCmd, 120), how, digestTail(vr.Digest)))
		}
		if err := m.writeDelivery(t.TaskID, deliveryRecord{LeaseEpoch: t.LeaseEpoch, Accepted: accepted, Onto: tip, Rebased: cand, Verified: true}); err != nil {
			return retry(fmt.Errorf("recording the delivery: %w", err))
		}
		r.say(t.TaskID, contract.LeadSeatID, "delivery_verified", fmt.Sprintf("commit %s (accepted %s rebased onto %s) verified (%q exit 0)", short(cand), short(accepted), short(tip), proj.verifyCmd))
	}
	// The task branch names what is delivered, for the hook and for whoever reads it.
	if head != cand {
		if err := wt.MoveBranchTo(ctx, head, cand); err != nil {
			return retry(err)
		}
	}

	if hook {
		env := []string{
			"WOLONG_TASK_ID=" + t.TaskID, "WOLONG_PROJECT_ID=" + t.ProjectID, "WOLONG_BRANCH=" + wt.Branch,
			"WOLONG_BASE_BRANCH=" + base, "WOLONG_COMMIT=" + cand, "WOLONG_LEASE_EPOCH=" + strconv.Itoa(t.LeaseEpoch),
		}
		hr, err := wt.RunHook(ctx, proj.deliveryHook, env, func(s harness.Session) func() { return r.track(t.TaskID, t.LeaseEpoch, "delivery", s) })
		switch {
		case ctx.Err() != nil:
			return nil, false
		case err != nil:
			return block("the delivery hook could not run", clip(err.Error(), 300))
		case hr.ExitCode != 0:
			how := fmt.Sprintf("exited %d", hr.ExitCode)
			if hr.TimedOut {
				how = "timed out"
			}
			return block("the delivery hook failed", fmt.Sprintf("%q %s: %s", clip(proj.deliveryHook, 120), how, digestTail(hr.Digest)))
		}
		return delivered(cand)
	}

	switch err := m.FastForward(ctx, base, tip, cand); {
	case err == nil:
	case ctx.Err() != nil:
		return nil, false
	case errors.Is(err, ErrBaseMoved):
		return retry(err) // the next attempt rebases the accepted commit onto the new tip and verifies again
	default:
		return block("the base branch could not be fast-forwarded", clip(err.Error(), 300))
	}
	return delivered(cand)
}

// ---- verifier / team of reviewers ----------------------------------------------

// reviewRetryKey names one reviewer seat's run on one commit in the
// transient-failure accounting.
func reviewRetryKey(commit, seatID string) string { return "review:" + commit + ":" + seatID }

type reviewResult struct {
	seatID  string
	verdict contract.ReviewVerdict
	summary string
}

// review dispatches the independent read-only reviewers the evidence floor
// requires for the task's latest verified commit. Every seat is pinned to that
// exact commit, runs on a distinct harness from the builder whenever one is
// available, and holds a host slot through the host quota. When capacity is
// short the missing reviewers wait: the floor is never lowered to fit.
//
// Reviewers are read-only and read a pinned commit, so they need not run on the
// task's home host: the dispatch asks Core to prefer ANOTHER host (AvoidHostID),
// and falls back to this one when no other can take the seat. A seat placed here
// is run here; one placed elsewhere is left to that host's runner and waited for
// in the ledger, where its verdict is the evidence (see awaitRemoteReview).
func (r *Runner) review(ctx context.Context, t contract.RunnableTask) {
	eng, epoch, commit := r.cfg.Core, t.LeaseEpoch, t.CommitSHA
	key := "task:" + t.TaskID
	proj, ok := r.projectOf(t.ProjectID)
	if !ok {
		r.skipUnconfigured(t.ProjectID)
		return
	}
	n := t.RequiredReviewers
	if n <= 0 {
		r.logf("review %s: floor is %s but no reviewer is required", t.TaskID, t.EvidenceFloorStatus)
		r.cooldown(key)
		return
	}
	role := RoleReviewer
	if n == 1 {
		role = RoleVerifier
	}
	routing, err := eng.EffectiveRouting(ctx)
	if err != nil {
		r.abortOrCool(err, "review "+t.TaskID+": routing", key)
		return
	}
	auth := harness.Authority{ReadOnly: true}
	r.mu.Lock()
	st := r.stateOf(t.TaskID, epoch)
	var avoid *Route
	if st.builder != nil {
		b := *st.builder
		avoid = &b
	}
	r.mu.Unlock()
	switch {
	case avoid != nil:
	case t.BuilderDriverID != "":
		// After a restart: the route the builder of THIS commit actually ran on, as
		// its completion fact recorded it.
		avoid = &Route{DriverID: t.BuilderDriverID, Model: t.BuilderModel, Thinking: t.BuilderThinking, Effective: t.BuilderModel}
	default: // a fact that recorded no route: what the builder would be routed to now
		if b, _, err := resolveRoute(r.cfg.Registry, routing, RoleBuilder, r.builderAuthority(proj.wt.Path(t.TaskID)), nil); err == nil {
			avoid = &b
		}
	}
	// The change under review is the whole range base..commit, measured from the
	// accepted commit itself, never from wherever the task branch points now.
	base, _ := proj.wt.BaseOf(ctx, commit) // "" when unknown
	var changed []string
	if base != "" {
		changed, _ = proj.wt.ChangedBetween(ctx, base, commit)
	}
	target := reviewTarget{Commit: commit, Branch: BranchPrefix + t.TaskID, Base: base, Changed: changed}

	// What the ledger already holds for this commit outranks what this process
	// remembers: after a restart, or when another host's seat finished meanwhile.
	found := r.reconcileVerdicts(ctx, t, st)

	reviewCtx, cancelReview := context.WithCancel(ctx)
	defer cancelReview()
	var dispatchDone atomic.Bool

	var wg sync.WaitGroup
	results := make(chan reviewResult, n)
	waiting := false
	for i := 1; i <= n; i++ {
		if reviewCtx.Err() != nil {
			break
		}
		seatID := fmt.Sprintf("%s-%d", role, i)
		r.mu.Lock()
		done := st.reviews[commit][seatID] != ""
		r.mu.Unlock()
		if done {
			continue
		}
		route, independent, err := resolveSeatRoute(r.cfg.Registry, routing, role, auth, avoid, i, t.PlaceableDrivers)
		if err != nil {
			r.say(t.TaskID, seatID, "no_route", err.Error())
			r.cooldown(key)
			break
		}
		retryKey := reviewRetryKey(commit, seatID)
		r.mu.Lock()
		declined := slices.Clone(st.declined[retryKey])
		r.mu.Unlock()
		release := r.claimSeat(t.TaskID, seatID) // from before Core places it: the placed-seat poll must not also run it
		slot, err := eng.DispatchReadOnlySeat(reviewCtx, contract.SeatDispatchRequest{
			TaskID: t.TaskID, SeatID: seatID, DriverID: route.DriverID, SnapshotRef: commit,
			Role: role, Model: route.Model, Thinking: route.Thinking, ReviewIndex: i, ReviewTotal: n,
			LeaseEpoch: epoch, BaseCommit: base, AvoidHostID: r.cfg.HostID, DeclinedHostIDs: declined,
			SeatTimeoutMS: r.cfg.SeatTimeout.Milliseconds(),
		})
		if err != nil {
			release()
			if reviewCtx.Err() != nil {
				break
			}
			switch {
			case noCapacity(err):
				waiting = true
				r.mu.Lock()
				first := st.reviewWaitCommit != commit
				st.reviewWaitCommit = commit
				r.mu.Unlock()
				if first { // a state transition, not every retry
					r.say(t.TaskID, seatID, "review_waiting", fmt.Sprintf("no free seat slot for %s: the evidence floor still needs %d independent review(s), it is not lowered", seatID, n))
				}
			case seatAlreadyPlaced(err):
				// The seat holds a slot already: a previous job of this runner placed it
				// elsewhere and was lost (a restart). Wait for its verdict in the ledger.
				wg.Add(1)
				go func() {
					defer wg.Done()
					// Whatever ends the wait (a verdict, the timeout, a new lease epoch) the
					// seat is this task's own: free it by name, so a remote host that went
					// away mid-review cannot keep the seat placed (and the review wedged).
					defer func() {
						c, cancel := bg()
						defer cancel()
						if err := eng.ReleaseTaskSeat(c, t.TaskID, seatID); err != nil {
							r.logf("review %s: release %s: %v", t.TaskID, seatID, err)
						}
					}()
					if res, ok := r.awaitRemoteReview(reviewCtx, t, seatID, ""); ok {
						results <- res
						if res.verdict == contract.VerdictDefectsFound && r.reviewSlotsRevoked(t, seatID, false, dispatchDone.Load()) {
							cancelReview()
						}
					}
				}()
				continue
			default:
				r.abortOrCool(err, "review "+t.TaskID+": dispatch", key)
			}
			break
		}
		r.mu.Lock()
		st.reviewWaitCommit = "" // seated: the next wait is a new transition
		r.mu.Unlock()
		if slot.HostID != r.cfg.HostID {
			release()
			r.say(t.TaskID, seatID, "dispatched", fmt.Sprintf("%s reads commit %s on host %s (%s)", seatID, short(commit), slot.HostID, route.DriverID))
			host := slot.HostID
			wg.Add(1)
			go func() {
				defer wg.Done()
				// The slot is this task's own seat: give it back whatever happens here, so
				// a verdict that never comes (timeout, a new lease epoch) holds no capacity.
				defer func() {
					c, cancel := bg()
					defer cancel()
					if err := eng.ReleaseSeat(c, slot.SlotID); err != nil {
						r.logf("review %s: release %s: %v", t.TaskID, slot.SlotID, err)
					}
				}()
				if res, ok := r.awaitRemoteReview(reviewCtx, t, seatID, host); ok {
					results <- res
					if res.verdict == contract.VerdictDefectsFound && r.reviewSlotsRevoked(t, seatID, false, dispatchDone.Load()) {
						cancelReview()
					}
				}
			}()
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer release()
			defer func() {
				r.markRan(slot.SlotID)
				c, cancel := bg()
				defer cancel()
				if err := eng.ReleaseSeat(c, slot.SlotID); err != nil {
					r.logf("review %s: release %s: %v", t.TaskID, slot.SlotID, err)
				}
			}()
			if res, ok := r.reviewSeat(reviewCtx, t, proj, target, slot.SlotID, role, seatID, i, n, route, independent, avoid); ok {
				results <- res
				if res.verdict == contract.VerdictDefectsFound && r.reviewSlotsRevoked(t, seatID, true, dispatchDone.Load()) {
					cancelReview()
				}
			}
		}()
	}
	dispatchDone.Store(true)
	wg.Wait()
	close(results)
	r.flushBlocked(t) // a reviewer seat that spent its retries parks the task
	for res := range results {
		if res.verdict == contract.VerdictDefectsFound {
			found = append(found, res.seatID+": "+res.summary)
		}
	}
	if len(found) > 0 {
		r.mu.Lock()
		r.stateOf(t.TaskID, epoch).defects = &defect{epoch: epoch, commit: commit, summary: strings.Join(found, " | ")}
		r.mu.Unlock()
	}
	if waiting {
		r.cooldown(key)
	}
}

// reconcileVerdicts folds the verdicts the ledger holds for the task's commit
// into the runner's memory and returns the defects among them. A failed read is
// only logged: the runner then works from what it remembers, as it always did.
func (r *Runner) reconcileVerdicts(ctx context.Context, t contract.RunnableTask, st *taskState) (found []string) {
	recs, err := r.cfg.Core.ListReviewVerdicts(ctx, t.TaskID, t.LeaseEpoch, t.CommitSHA)
	if err != nil {
		if ctx.Err() == nil && !fenced(err) {
			r.logf("review %s: reading recorded verdicts: %v", t.TaskID, err)
		}
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range recs {
		if st.reviews[t.CommitSHA] == nil {
			st.reviews[t.CommitSHA] = map[string]contract.ReviewVerdict{}
		}
		st.reviews[t.CommitSHA][rec.SeatID] = rec.Verdict
		if rec.Verdict == contract.VerdictDefectsFound {
			found = append(found, rec.SeatID+": "+rec.Summary)
		}
	}
	return found
}

// remoteSeatGrace is how long past SeatTimeout the home host waits for a seat
// another host runs before it gives up on it: the remote seat has its own timeout
// and needs time to check the snapshot out and to record its verdict.
const remoteSeatGrace = time.Minute

// awaitRemoteReview waits for the verdict of a seat another host runs, reading
// the ledger: the verdict is recorded there by the host that ran the seat, and
// only there does it count. It returns when the verdict is in, when this runner
// no longer holds the lease (the job is cancelled, or Core fences the read),
// when the host gave the seat's slot back without recording a verdict (it could
// not run the seat: the home host does not wait out the timeout for that), or
// when the wait outlasts the seat's own timeout (a host that went away).
func (r *Runner) awaitRemoteReview(ctx context.Context, t contract.RunnableTask, seatID, hostID string) (reviewResult, bool) {
	epoch, commit := t.LeaseEpoch, t.CommitSHA
	every := r.cfg.Interval
	if every < 20*time.Millisecond {
		every = 20 * time.Millisecond
	}
	timeout := r.cfg.RemoteSeatTimeout
	if timeout <= 0 && r.cfg.SeatTimeout > 0 {
		timeout = r.cfg.SeatTimeout + remoteSeatGrace
	}
	var deadlineC <-chan time.Time
	if timeout > 0 {
		deadline := time.NewTimer(timeout)
		defer deadline.Stop()
		deadlineC = deadline.C
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	logged := false
	for {
		// The slot is asked about BEFORE the verdicts: a host records its verdict and
		// only then releases the slot, so a slot seen gone means any verdict it
		// recorded is already readable below, and none there means none was recorded.
		released := r.seatSlotReleased(ctx, t, seatID)
		recs, err := r.cfg.Core.ListReviewVerdicts(ctx, t.TaskID, epoch, commit)
		switch {
		case ctx.Err() != nil:
			return reviewResult{}, false
		case err == nil:
			for _, rec := range recs {
				if rec.SeatID != seatID {
					continue
				}
				r.mu.Lock()
				st := r.stateOf(t.TaskID, epoch)
				if st.reviews[commit] == nil {
					st.reviews[commit] = map[string]contract.ReviewVerdict{}
				}
				st.reviews[commit][seatID] = rec.Verdict
				r.mu.Unlock()
				r.say(t.TaskID, seatID, "verdict_received", fmt.Sprintf("%s: %s", rec.Verdict, clip(rec.Summary, 200)))
				return reviewResult{seatID: seatID, verdict: rec.Verdict, summary: rec.Summary}, true
			}
			if released {
				if hostID != "" {
					// That host could not run the seat (no repository for the project, the
					// commit missing there): the next dispatch of it tries every other
					// capable host first.
					rk := reviewRetryKey(commit, seatID)
					r.mu.Lock()
					st := r.stateOf(t.TaskID, epoch)
					if !slices.Contains(st.declined[rk], hostID) && len(st.declined[rk]) < contract.MaxDeclinedHosts {
						st.declined[rk] = append(st.declined[rk], hostID)
					}
					r.mu.Unlock()
				}
				r.say(t.TaskID, seatID, "review_released", fmt.Sprintf("%s was released by its host without a verdict: the review is asked for again", seatID))
				r.seatFailed(t, reviewRetryKey(commit, seatID), seatID, FamilySeatError, fmt.Sprintf("the host released %s without recording a verdict", seatID))
				return reviewResult{}, false
			}
		case fenced(err):
			r.logf("review %s: the lease no longer allows reading verdicts: %v", t.TaskID, err)
			return reviewResult{}, false
		case !logged:
			logged = true // a transient failure is retried; say it once per wait
			r.logf("review %s: reading the verdict of %s: %v", t.TaskID, seatID, err)
		}
		select {
		case <-ctx.Done():
			return reviewResult{}, false
		case <-deadlineC:
			r.say(t.TaskID, seatID, "review_timeout", fmt.Sprintf("no verdict from %s within %s: the seat is released and the review is asked for again", seatID, timeout))
			// The other host never answered: the seat failed there, whatever the reason.
			r.seatFailed(t, reviewRetryKey(commit, seatID), seatID, FamilySeatTimeout, fmt.Sprintf("no verdict from %s within %s", seatID, timeout))
			return reviewResult{}, false
		case <-tick.C:
		}
	}
}

// seatSlotReleased reports whether Core shows that the task, at this lease epoch,
// no longer has an active read-only slot for seatID. Anything short of a clear
// answer (the read failed, the task is not listed, an older Core that does not
// list the seats) is "no": the caller then keeps waiting for the verdict.
func (r *Runner) seatSlotReleased(ctx context.Context, t contract.RunnableTask, seatID string) bool {
	tasks, err := r.cfg.Core.ListRunnableTasks(ctx)
	if err != nil {
		return false
	}
	for _, rt := range tasks {
		if rt.TaskID == t.TaskID && rt.LeaseEpoch == t.LeaseEpoch && rt.ActiveReadOnlySeats != nil {
			return !slices.Contains(rt.ActiveReadOnlySeats, seatID)
		}
	}
	return false
}

// reviewSlotsRevoked reports whether Core has already revoked this review
// round's slots (e.g. a defects_found verdict tripped the stuck-loop breaker
// and parked the task, releasing every seat even if a human immediately
// resolved retry_fresh at the same lease epoch).
func (r *Runner) reviewSlotsRevoked(t contract.RunnableTask, seatID string, stillHeldLocally, allDispatched bool) bool {
	c, cancel := bg()
	defer cancel()
	tasks, err := r.cfg.Core.ListRunnableTasks(c)
	if err != nil {
		return false
	}
	for _, rt := range tasks {
		if rt.TaskID == t.TaskID && rt.LeaseEpoch == t.LeaseEpoch {
			if rt.ActiveReadOnlySeats == nil {
				return false
			}
			if stillHeldLocally {
				return !slices.Contains(rt.ActiveReadOnlySeats, seatID)
			}
			return allDispatched && len(rt.ActiveReadOnlySeats) == 0
		}
	}
	return true
}

// reviewSeat runs one reviewer this host was placed, against a detached
// checkout of exactly the commit under review (never the task's worktree: what
// the builder left there uncommitted is not part of the change), and records its
// verdict.
func (r *Runner) reviewSeat(ctx context.Context, t contract.RunnableTask, proj *project, target reviewTarget, slotID, role, seatID string, index, total int, route Route, independent bool, avoid *Route) (reviewResult, bool) {
	epoch, commit := t.LeaseEpoch, t.CommitSHA
	say := r.emitter(t.TaskID, seatID)
	retryKey := reviewRetryKey(commit, seatID)
	how := "a different harness from the builder"
	if !independent {
		how = "the SAME harness family as the builder (no demonstrably independent capable harness is available)"
	} else if avoid != nil && route.sameDriver(*avoid) {
		how = "a different model on the builder's harness"
	}
	snap, err := proj.wt.CheckoutSnapshot(ctx, slotID, commit)
	if ctx.Err() != nil {
		return reviewResult{}, false
	}
	if err != nil {
		r.seatFailed(t, retryKey, seatID, FamilySeatError, "the commit under review could not be checked out: "+clip(err.Error(), 200))
		return reviewResult{}, false
	}
	defer func() {
		c, cancel := bg()
		defer cancel()
		snap.Remove(c)
	}()
	say("started", fmt.Sprintf("%s reviews commit %s on %s (%s)", seatID, short(commit), routeName(route), how))
	target.Detached = true
	prompt := reviewPrompt(t, target, index, total)
	out, err := r.runSeat(ctx, route, harness.SeatSpec{
		SeatID: seatID, TaskID: t.TaskID, Role: role, Authority: harness.Authority{ReadOnly: true}, Workdir: snap.Path, Prompt: prompt,
	}, epoch)
	if ctx.Err() != nil {
		return reviewResult{}, false
	}
	if err != nil {
		// The reviewer never gave an answer (would not start, timed out, crashed): that
		// is a failure of the seat, not a finding about the commit, so NO verdict is
		// recorded. The slot is given back, the review is asked for again after a
		// backoff, and a seat that keeps failing parks the task as blocked.
		r.seatFailed(t, retryKey, seatID, seatFamily(err), seatErrorExcerpt(err, out))
		return reviewResult{}, false
	}
	r.seatSucceeded(t, retryKey)
	verdict, summary := parseVerdict(out, prompt, nil)
	c, cancel := bg()
	defer cancel()
	if err := r.cfg.Core.RecordReviewVerdict(c, contract.ReviewVerdictRequest{
		TaskID: t.TaskID, LeaseEpoch: epoch, CommitSHA: commit, SeatID: seatID, DriverID: route.DriverID, Model: route.modelLabel(), Verdict: verdict, Summary: summary,
	}); err != nil {
		r.abortOrCool(err, "review "+t.TaskID+": verdict of "+seatID, "task:"+t.TaskID)
		return reviewResult{}, false
	}
	r.mu.Lock()
	st := r.stateOf(t.TaskID, epoch)
	if st.reviews[commit] == nil {
		st.reviews[commit] = map[string]contract.ReviewVerdict{}
	}
	st.reviews[commit][seatID] = verdict
	r.mu.Unlock()
	say("verdict", fmt.Sprintf("%s: %s", verdict, clip(summary, 200)))
	return reviewResult{seatID: seatID, verdict: verdict, summary: summary}, true
}

// routeName is how a route is named on the tail: driver/model, the model
// being the effective one ("-" when unknown).
func routeName(r Route) string {
	m := r.modelLabel()
	if m == "" {
		m = "-"
	}
	return r.DriverID + "/" + m
}

// stripEchoedPrompt removes what a seat's harness echoed of the prompt it was
// sent (a CLI that prints the "user" turn before the answer), so text the runner
// itself sent, or text an outside party put in it, is never read as the
// reviewer's answer. When a whole copy of the prompt is in out, everything up to
// its LAST occurrence goes, and the cut is exact. Otherwise (the output keeps
// only its newest bytes, so an echo can arrive cut short) lines of out that are
// one of the prompt's own lines are returned in own, for the caller to skip.
func stripEchoedPrompt(out, prompt string) (rest string, own map[string]bool) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return out, nil
	}
	if i := strings.LastIndex(out, prompt); i >= 0 {
		return out[i+len(prompt):], nil
	}
	own = map[string]bool{}
	for _, l := range strings.Split(prompt, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			own[l] = true
		}
	}
	return out, own
}

func dropTruncatedPartialLine(out string) string {
	const marker = "[earlier output truncated]\n"
	if !strings.HasPrefix(out, marker) {
		return out
	}
	rest := out[len(marker):]
	if i := strings.IndexByte(rest, '\n'); i >= 0 {
		return rest[i+1:]
	}
	return ""
}

func trimVerdictDecoration(line string) string {
	return strings.TrimSpace(strings.Trim(line, "`*"))
}

// Bounds of the non-blocking notes a clean verdict keeps.
const (
	maxVerdictNotes        = 5
	maxVerdictSummaryRunes = 600
)

// parseVerdict reads a reviewer's structured verdict from its output. It fails
// closed: a non-zero exit, a timeout, no verdict line, or any DEFECTS line makes
// the verdict defects_found. Only an output whose final non-empty line (notes
// aside) is a "VERDICT: CLEAN" line, with no "VERDICT: DEFECTS" line anywhere,
// from a clean exit, is clean: a clean verdict quoted mid-transcript (in a ruling's label, a
// file the reviewer printed, an echo) is not an answer. Lines that start with
// "NOTE:" are non-blocking remarks: they are kept in a clean verdict's summary
// and change nothing about the verdict. prompt is what the seat was sent: an
// echoed copy of it in out is not an answer (see stripEchoedPrompt).
func parseVerdict(out, prompt string, runErr error) (contract.ReviewVerdict, string) {
	if runErr != nil {
		return contract.VerdictDefectsFound, "review seat did not finish cleanly: " + clip(runErr.Error(), 200)
	}
	out = dropTruncatedPartialLine(out)
	out, own := stripEchoedPrompt(out, prompt)
	defects := false
	var summary, last string
	var notes []string
	for _, line := range strings.Split(out, "\n") {
		l := strings.TrimSpace(line)
		if l == "" || own[l] {
			continue
		}
		candidate := trimVerdictDecoration(l)
		if candidate == "" {
			continue
		}
		upper := strings.ToUpper(candidate)
		if !strings.HasPrefix(upper, "NOTE:") {
			last = candidate // a note may follow the verdict line; nothing else may
		}
		switch {
		case strings.HasPrefix(upper, "NOTE:"):
			// A non-blocking remark (out-of-scope hardening, style): kept with a clean
			// verdict, never a reason for another build cycle.
			if n := strings.TrimSpace(candidate[len("NOTE:"):]); n != "" && len(notes) < maxVerdictNotes {
				notes = append(notes, clip(n, 120))
			}
		case strings.HasPrefix(upper, "VERDICT: DEFECTS"):
			defects = true
			rest := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(candidate[len("VERDICT: DEFECTS"):]), ":"))
			if rest != "" {
				summary = rest
			}
		}
	}
	upperLast := strings.ToUpper(last)
	switch {
	case defects:
		if summary == "" {
			summary = "reviewer reported defects"
		}
		return contract.VerdictDefectsFound, summary
	case upperLast == "VERDICT: CLEAN" || strings.HasPrefix(upperLast, "VERDICT: CLEAN "):
		summary = strings.TrimSpace(last[len("VERDICT: CLEAN"):])
		if summary == "" {
			summary = "no defects found"
		}
		if len(notes) > 0 {
			summary = clip(summary+" (notes: "+strings.Join(notes, " | ")+")", maxVerdictSummaryRunes)
		}
		return contract.VerdictClean, summary
	}
	return contract.VerdictDefectsFound, "review produced no parseable final VERDICT line (failing closed)"
}
