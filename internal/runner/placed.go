package runner

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/harness"
)

// ranRetention is how long a finished slot is remembered, so a read of the
// placed seats that predates its release can never run it a second time.
const ranRetention = 30 * time.Minute

// routeLabel is what a model or thinking-level name may look like: it may be
// empty (the harness default) and never starts with a dash, so it cannot read as an option.
var routeLabel = regexp.MustCompile(`^(?:[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,63})?$`)

func claimKey(taskID, seatID string) string { return taskID + "\x00" + seatID }

// claimSeat marks (task, seat) as one a dispatcher job of this runner places and
// runs itself, from BEFORE Core is asked to place it until the job is done with
// it, and returns the release. The placed-seat poll never runs a claimed seat:
// without the claim a seat the home host dispatches to itself would be run twice,
// once by its dispatcher and once as a placed seat.
func (r *Runner) claimSeat(taskID, seatID string) func() {
	k := claimKey(taskID, seatID)
	r.mu.Lock()
	r.claims[k] = true
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.claims, k)
		r.mu.Unlock()
	}
}

func (r *Runner) claimed(taskID, seatID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.claims[claimKey(taskID, seatID)]
}

// markRan remembers that this runner ran (and recorded the result of) a slot.
func (r *Runner) markRan(slotID string) {
	r.mu.Lock()
	r.ran[slotID] = time.Now()
	r.mu.Unlock()
}

func (r *Runner) wasRan(slotID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.ran[slotID]
	return ok
}

// pickPlaced is the host side of read mobility: it lists the read-only seats
// Core placed on THIS host and runs the ones no job of this runner already
// serves. A seat is the part of another host's task that needs this host's
// compute; it is pinned to one commit, so it reads that commit, not whatever the
// repository's HEAD is here.
//
// A running placed seat whose slot Core no longer lists (the home host released
// it: the lease moved on, the review timed out) is cancelled at once.
func (r *Runner) pickPlaced(ctx context.Context) error {
	seats, err := r.cfg.Core.ListPlacedSeats(ctx)
	if err != nil {
		return fmt.Errorf("listing placed seats: %w", err)
	}
	active := make(map[string]bool, len(seats))
	for _, s := range seats {
		active[s.SlotID] = true
	}
	now := time.Now()
	r.mu.Lock()
	for id, at := range r.ran {
		if now.Sub(at) > ranRetention {
			delete(r.ran, id)
		}
	}
	var gone []*job
	for _, j := range r.jobs {
		if j.kind == kindPlaced && !j.cancelled && !active[strings.TrimPrefix(j.key, "placed:")] {
			j.cancelled = true
			gone = append(gone, j)
		}
	}
	r.mu.Unlock()
	for _, j := range gone {
		r.logf("seat of slot %s is no longer placed here: cancelling it", strings.TrimPrefix(j.key, "placed:"))
		j.cancel()
	}
	for _, s := range seats {
		key := "placed:" + s.SlotID
		switch {
		case r.claimed(s.TaskID, s.SeatID) || r.coolingDown(key):
		case r.wasRan(s.SlotID):
			// Done, but the slot is still listed: the release did not land. Only the
			// release is owed, retried after a cool-down, not on every poll.
			s := s
			rk := "release:" + s.SlotID
			if !r.coolingDown(rk) {
				r.start(rk, s.TaskID, kindPlaced, s.LeaseEpoch, func(jctx context.Context) {
					if r.releaseSlot(s) != nil {
						r.cooldown(rk)
					}
				})
			}
		default:
			s := s
			r.start(key, s.TaskID, kindPlaced, s.LeaseEpoch, func(jctx context.Context) { r.runPlaced(jctx, s) })
		}
	}
	return nil
}

func (r *Runner) releaseSlot(s contract.PlacedSeat) error {
	c, cancel := bg()
	defer cancel()
	err := r.cfg.Core.ReleaseSeat(c, s.SlotID)
	if err != nil {
		r.logf("seat %s of task %s: release slot %s: %v", s.SeatID, s.TaskID, s.SlotID, err)
	}
	return err
}

// placedRole is the part a placed seat plays: what the dispatcher said, else
// what its seat id shows.
func placedRole(s contract.PlacedSeat) string {
	switch {
	case s.SeatID == contract.ScoutSeatID:
		return RoleScout
	case s.Role == RoleVerifier || s.Role == RoleReviewer:
		return s.Role
	case strings.HasPrefix(s.SeatID, RoleReviewer):
		return RoleReviewer
	}
	return RoleVerifier
}

// runPlaced runs one read-only seat Core placed on this host, against a detached
// checkout of exactly the commit it is pinned to.
//
// Whatever the seat produces is recorded in the ledger BEFORE its slot is
// released: Core accepts a verdict only from a host that still holds the seat.
// It fails closed. A seat that cannot be run (the commit is not in this host's
// repository, no repository for the project, a harness that cannot enforce
// read-only, a seat that crashes or times out) never yields a clean verdict, and
// is never reported as a defect of the commit either: it records NO verdict, says
// why on the task's tail and gives its slot back, so the home host retries it.
func (r *Runner) runPlaced(ctx context.Context, s contract.PlacedSeat) {
	key := "placed:" + s.SlotID
	say := r.emitter(s.TaskID, s.SeatID)
	// The task as the prompts see it: the text is untrusted data, framed as such by them.
	// The rulings and assumptions are the ledger's, as Core listed them with the seat.
	rt := contract.RunnableTask{TaskID: s.TaskID, ProjectID: s.ProjectID, Title: s.TaskTitle, RefKind: s.RefKind, RefID: s.RefID, Body: s.TaskBody,
		Rulings: s.Rulings, Assumptions: s.Assumptions}
	role := placedRole(s)
	route := withEffective(r.cfg.Registry, Route{DriverID: s.DriverID, Model: s.Model, Thinking: s.Thinking})
	// The seat runs to the shorter of this host's own cap and the budget the
	// dispatching host gave it (which waits that budget plus a grace for it).
	var budget time.Duration
	if s.SeatTimeoutMS > 0 {
		budget = time.Duration(s.SeatTimeoutMS) * time.Millisecond
	}
	auth := harness.Authority{ReadOnly: true}
	retry := false // a result that could not reach Core is kept for the next attempt: the slot stays held
	defer func() {
		if !retry {
			_ = r.releaseSlot(s)
		}
	}()

	// record delivers the seat's result; for a reviewer it is the verdict.
	recordVerdict := func(verdict contract.ReviewVerdict, summary string) {
		c, cancel := bg()
		defer cancel()
		err := r.cfg.Core.RecordReviewVerdict(c, contract.ReviewVerdictRequest{
			TaskID: s.TaskID, LeaseEpoch: s.LeaseEpoch, CommitSHA: s.SnapshotRef, SeatID: s.SeatID, DriverID: route.DriverID, Model: route.modelLabel(), Verdict: verdict, Summary: summary,
		})
		if err != nil {
			if coreErr(err) == nil { // not a refusal: Core was not reached
				retry = true
				r.cooldown(key)
			}
			r.logf("seat %s of task %s: verdict not recorded: %v", s.SeatID, s.TaskID, err)
			return
		}
		r.markRan(s.SlotID)
		say("verdict", fmt.Sprintf("%s: %s", verdict, clip(summary, 200)))
	}
	failClosed := func(why string) {
		r.logf("seat %s of task %s: %s", s.SeatID, s.TaskID, why)
		if role == RoleScout {
			say("failed", clip(why, 200))
			r.markRan(s.SlotID)
			return
		}
		// A seat this host could not run says nothing about the commit, so it records
		// NO verdict (never defects_found, which would send the builder back to fix a
		// defect nobody found): the slot is given back and the home host, which sees
		// no verdict arrive, asks for the review again after a backoff and parks the
		// task as blocked if that keeps failing.
		say("seat_error", "this host could not run the review: "+clip(why, 160))
		r.markRan(s.SlotID)
	}

	if ctx.Err() != nil {
		return
	}
	// The routing labels were chosen by the dispatching host and are handed to a
	// harness's command line: only plain names are run.
	if !routeLabel.MatchString(s.Model) || !routeLabel.MatchString(s.Thinking) {
		failClosed(fmt.Sprintf("the seat names a model or thinking level (%q, %q) that is not a plain name", clip(s.Model, 40), clip(s.Thinking, 40)))
		return
	}
	proj, ok := r.projectOf(s.ProjectID)
	if !ok {
		r.skipUnconfigured(s.ProjectID)
		failClosed(fmt.Sprintf("host %s has no repository for project %s", r.cfg.HostID, s.ProjectID))
		return
	}
	if err := r.cfg.Registry.CheckCeiling(route.DriverID, auth); err != nil {
		failClosed(fmt.Sprintf("host %s cannot enforce a read-only seat on %s: %v", r.cfg.HostID, route.DriverID, err))
		return
	}
	snap, err := proj.wt.CheckoutSnapshot(ctx, s.SlotID, s.SnapshotRef)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		failClosed(err.Error())
		return
	}
	defer func() {
		c, cancel := bg()
		defer cancel()
		snap.Remove(c)
	}()

	if role == RoleScout {
		say("started", fmt.Sprintf("read-only scout on %s at %s (host %s)", route.DriverID, short(snap.Commit), r.cfg.HostID))
		prompt := scoutPrompt(rt, snap.Commit) + scoutBaseNote(proj.wt.BaseBranch)
		out, err := r.runSeat(ctx, route, harness.SeatSpec{
			SeatID: s.SeatID, TaskID: s.TaskID, Role: role, Authority: auth, Workdir: snap.Path, Prompt: prompt, Timeout: budget,
		}, s.LeaseEpoch)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			say("failed", "scout ended with an error: "+clip(err.Error(), 200))
		default:
			say("finished", "scout finished")
			r.consumeFunnel(rt, 0, s.SeatID, out, prompt)
		}
		r.markRan(s.SlotID)
		return
	}

	say("started", fmt.Sprintf("%s reviews commit %s on %s (host %s)", s.SeatID, short(snap.Commit), route.DriverID, r.cfg.HostID))
	base := ""
	if commitIDPattern.MatchString(s.BaseCommit) {
		base = s.BaseCommit
	}
	prompt := reviewPrompt(rt, reviewTarget{Commit: snap.Commit, Branch: s.Branch, Base: base, Changed: s.ChangedFiles, Detached: true}, s.ReviewIndex, s.ReviewTotal)
	out, err := r.runSeat(ctx, route, harness.SeatSpec{
		SeatID: s.SeatID, TaskID: s.TaskID, Role: role, Authority: auth, Workdir: snap.Path, Prompt: prompt, Timeout: budget,
	}, s.LeaseEpoch)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		failClosed(fmt.Sprintf("%s: %s", seatFamily(err), seatErrorExcerpt(err, out)))
		return
	}
	verdict, summary := parseVerdict(out, prompt, nil)
	recordVerdict(verdict, summary)
}
