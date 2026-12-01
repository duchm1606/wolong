package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/redact"
)

// Milestone 5 execution: the fenced completion facts a runner records, the
// blast-radius evidence floor those facts are measured against, the independent
// reviews that satisfy it, the 2-cycle stuck-loop breaker, and the one
// transition (CompleteTask) that moves a task to done. Core never launches or
// observes a seat: it only records what the runner reports under a fence and
// refuses to accept work until the ledger shows the floor is met.

// Choices of the stuck-loop escalation.
const (
	ChoiceRetryFresh = "retry_fresh"
	ChoiceAbortTask  = "abort_task"
)

// Stable refusal codes of the execution loop.
const (
	CodeFactsRequired            = contract.CodeFactsRequired
	CodeEvidenceFloorUnsatisfied = contract.CodeEvidenceFloorUnsatisfied
)

const (
	// maxFactPaths bounds the changed-path and marker lists of one fact record.
	maxFactPaths = 10000
	// maxDeliveryFieldBytes bounds each free-text field of a reported delivery.
	maxDeliveryFieldBytes = 512
	// maxSeatLineRunes bounds one curated seat activity line.
	maxSeatLineRunes = 400
	// cycleFamilyBreaker is how many consecutive failed cycles of one family trip the breaker.
	cycleFamilyBreaker = 2
	// reviewDefectsFamily is the cycle family of a review that found defects.
	reviewDefectsFamily = "review_defects"
	// boundaryPhase marks the 'ok' row written when the breaker trips, so the
	// failures that tripped it are not counted again after a ruling resumes the task.
	boundaryPhase = "escalation_boundary"
)

var execSys = who{surface: "core", channel: "execution"}

// ---- effective config (internal, for the local runner) --------------------

// EffectiveRouting returns the routing table currently in effect (empty when
// none was ever written). It is the runner's own read of Core's config and
// needs no Operator API grant.
func (e *Engine) EffectiveRouting(ctx context.Context) (contract.RoutingConfig, error) {
	var c contract.RoutingConfig
	err := e.readTx(ctx, func(t *tc) error {
		var err error
		c, err = t.effectiveRouting()
		return err
	})
	return c, err
}

// EffectivePolicy returns the policy currently in effect (empty when none was
// ever written): the blast-radius rules a change is measured against.
func (e *Engine) EffectivePolicy(ctx context.Context) (contract.PolicyConfig, error) {
	var c contract.PolicyConfig
	err := e.readTx(ctx, func(t *tc) error {
		var err error
		c, err = t.effectivePolicy()
		return err
	})
	return c, err
}

func (t *tc) effectiveRouting() (contract.RoutingConfig, error) {
	c := contract.RoutingConfig{Routes: []contract.SeatRoute{}}
	rev, body, err := t.configState(contract.ResourceRouting, contract.DefaultConfigKey)
	if err != nil || rev == 0 {
		return c, err
	}
	if err := json.Unmarshal([]byte(body), &c); err != nil {
		return c, fmt.Errorf("core: stored routing config is unreadable: %w", err)
	}
	if c.Routes == nil {
		c.Routes = []contract.SeatRoute{}
	}
	return c, nil
}

func (t *tc) effectivePolicy() (contract.PolicyConfig, error) {
	c := contract.PolicyConfig{HostQuotas: []contract.HostQuota{}, BlastRadiusRules: []contract.BlastRadiusRule{}}
	rev, body, err := t.configState(contract.ResourcePolicy, contract.DefaultConfigKey)
	if err != nil || rev == 0 {
		return c, err
	}
	if err := json.Unmarshal([]byte(body), &c); err != nil {
		return c, fmt.Errorf("core: stored policy config is unreadable: %w", err)
	}
	if c.HostQuotas == nil {
		c.HostQuotas = []contract.HostQuota{}
	}
	if c.BlastRadiusRules == nil {
		c.BlastRadiusRules = []contract.BlastRadiusRule{}
	}
	return c, nil
}

// ---- blast radius ---------------------------------------------------------

// floorRigor maps a rule's evidenceFloor string to the topology it requires and
// the independent clean verdicts it needs. team_of_reviewers and dual_review
// need two; any other non-empty floor needs one; an empty floor requires nothing.
func floorRigor(floor string) (contract.TopologyShape, int) {
	switch strings.ToLower(strings.TrimSpace(floor)) {
	case "":
		return contract.TopologySingle, 0
	case "team_of_reviewers", "dual_review":
		return contract.TopologyTeamOfReviewers, 2
	}
	return contract.TopologyBuilderVerifier, 1
}

// EvaluateBlastRadius measures a change against the blast-radius rules and
// returns the floor it must meet. It is pure.
//
// A rule matches when ANY of its matchers fires: a path glob matches a changed
// path (path.Match per segment; a "**" segment matches any number of directory
// segments, and a pattern ending in "/" covers everything below it), a marker
// is present (case-insensitive), or at least MinFiles distinct paths changed.
// Any-of is the conservative reading: a rule can only add rigor. A malformed
// glob cannot be evaluated, so it is treated as matching rather than letting a
// typo lower the floor. The highest rigor across all matched rules wins (the
// first such rule in policy order names it); no matching rule means a Single
// with no required reviewers. Rules can never lower the floor below it.
func EvaluateBlastRadius(changedPaths, markers []string, rules []contract.BlastRadiusRule) contract.BlastRadiusEvaluation {
	ev := contract.BlastRadiusEvaluation{Topology: contract.TopologySingle, MatchedRuleIDs: []string{}}
	paths := map[string]bool{}
	for _, p := range changedPaths {
		if n := normalizePath(p); n != "" {
			paths[n] = true
		}
	}
	marks := map[string]bool{}
	for _, m := range markers {
		if m = strings.ToLower(strings.TrimSpace(m)); m != "" {
			marks[m] = true
		}
	}
	for _, r := range rules {
		if !ruleMatches(r, paths, marks) {
			continue
		}
		ev.MatchedRuleIDs = append(ev.MatchedRuleIDs, r.RuleID)
		shape, n := floorRigor(r.EvidenceFloor)
		if ev.RuleID == "" || n > ev.RequiredReviewers {
			ev.Topology, ev.RequiredReviewers, ev.RuleID, ev.EvidenceFloor = shape, n, r.RuleID, r.EvidenceFloor
		}
	}
	return ev
}

func ruleMatches(r contract.BlastRadiusRule, paths, marks map[string]bool) bool {
	if r.MinFiles > 0 && len(paths) >= r.MinFiles {
		return true
	}
	for _, m := range r.Markers {
		if marks[strings.ToLower(strings.TrimSpace(m))] {
			return true
		}
	}
	for _, g := range r.PathGlobs {
		pat, bad := splitGlob(g)
		if bad {
			return true // fail closed: an unevaluable glob must not lower the floor
		}
		if len(pat) == 0 {
			continue
		}
		for p := range paths {
			if matchSegments(pat, strings.Split(p, "/")) {
				return true
			}
		}
	}
	return false
}

func normalizePath(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	for strings.HasPrefix(p, "./") {
		p = p[2:]
	}
	return strings.Trim(p, "/")
}

// splitGlob splits a pattern into segments and reports whether any segment is malformed.
func splitGlob(g string) (segs []string, bad bool) {
	g = strings.TrimSpace(g)
	for strings.HasPrefix(g, "./") {
		g = g[2:]
	}
	g = strings.TrimPrefix(g, "/")
	if g == "" {
		return nil, false
	}
	if strings.HasSuffix(g, "/") {
		g += "**"
	}
	segs = strings.Split(g, "/")
	for _, s := range segs {
		if s == "**" {
			continue
		}
		if _, err := path.Match(s, ""); err != nil {
			return nil, true
		}
	}
	return segs, false
}

// matchSegments matches name segments against pattern segments where "**"
// stands for zero or more whole segments.
func matchSegments(pat, name []string) bool {
	memo := map[[2]int]bool{}
	seen := map[[2]int]bool{}
	var rec func(i, j int) bool
	rec = func(i, j int) bool {
		k := [2]int{i, j}
		if seen[k] {
			return memo[k]
		}
		seen[k] = true
		var ok bool
		switch {
		case i == len(pat):
			ok = j == len(name)
		case pat[i] == "**":
			for x := j; x <= len(name) && !ok; x++ {
				ok = rec(i+1, x)
			}
		case j == len(name):
			ok = false
		default:
			m, err := path.Match(pat[i], name[j])
			ok = err == nil && m && rec(i+1, j+1)
		}
		memo[k] = ok
		return ok
	}
	return rec(0, 0)
}

// ---- completion facts -----------------------------------------------------

// floorRow is the execution state of one task.
type floorRow struct {
	Shape, RuleID, Status string
	Required              int
}

func (t *tc) loadFloor(taskID string) (floorRow, error) {
	var f floorRow
	err := t.tx.QueryRowContext(t.ctx, `SELECT topology_shape, evidence_floor_rule_id, evidence_floor_status, required_reviewers FROM tasks WHERE task_id=?`, taskID).
		Scan(&f.Shape, &f.RuleID, &f.Status, &f.Required)
	return f, err
}

// latestFact is the newest passing fact of a (task, lease epoch).
func (t *tc) latestFact(taskID string, epoch int) (commit, seat string, ok bool, err error) {
	err = t.tx.QueryRowContext(t.ctx, `SELECT commit_sha, seat_id FROM task_facts WHERE task_id=? AND lease_epoch=? AND verify_exit_code=0 ORDER BY created_at DESC, rowid DESC LIMIT 1`, taskID, epoch).Scan(&commit, &seat)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return commit, seat, err == nil, err
}

// refreshFloor recomputes a task's evidence floor status from the ledger and
// stores it. The floor is met when the task's latest commit at this lease epoch
// has, from at least the required number of distinct reviewer seats, a latest
// verdict of clean and no reviewer's latest verdict is defects_found. A verdict
// is bound to one commit, so a new commit starts over. With no facts the status
// is left as it was.
func (t *tc) refreshFloor(taskID string, epoch int) (contract.EvidenceFloorStatus, error) {
	f, err := t.loadFloor(taskID)
	if err != nil {
		return "", err
	}
	commit, _, ok, err := t.latestFact(taskID, epoch)
	if err != nil || !ok {
		return contract.EvidenceFloorStatus(f.Status), err
	}
	status := contract.FloorSatisfied
	if f.Required > 0 {
		rows, err := t.tx.QueryContext(t.ctx, `SELECT seat_id, verdict FROM task_reviews WHERE task_id=? AND lease_epoch=? AND commit_sha=? ORDER BY rowid`, taskID, epoch, commit)
		if err != nil {
			return "", err
		}
		latest := map[string]string{}
		for rows.Next() {
			var seat, verdict string
			if err := rows.Scan(&seat, &verdict); err != nil {
				rows.Close()
				return "", err
			}
			latest[seat] = verdict
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return "", err
		}
		clean, defects := 0, 0
		for _, v := range latest {
			if v == string(contract.VerdictClean) {
				clean++
			} else {
				defects++
			}
		}
		if defects > 0 || clean < f.Required {
			status = contract.FloorPendingBeforeAcceptance
		}
	}
	if string(status) != f.Status {
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET evidence_floor_status=?, updated_at=? WHERE task_id=?`, string(status), t.now, taskID); err != nil {
			return "", err
		}
	}
	return status, nil
}

// RecordCompletionFacts stores the externally verifiable facts a runner
// observed about a lease holder's work and evaluates them against the policy's
// blast-radius rules. Fenced like every lease-holder write (host, lease epoch,
// ACTIVE, not frozen). Only a passing verification with a commit is a fact. The
// floor is a ratchet: it is set to the highest rigor measured and a later,
// smaller change never lowers it. The task's evidence floor is then pending
// until the required independent reviews of THIS commit exist, or satisfied at
// once when none are required.
func (e *Engine) RecordCompletionFacts(ctx context.Context, hostID string, leaseEpoch int, taskID string, f contract.CompletionFacts) (contract.BlastRadiusEvaluation, error) {
	var out contract.BlastRadiusEvaluation
	if err := validateCompletionFacts(f); err != nil {
		return out, err
	}
	err := e.run(ctx, func(t *tc) error {
		task, err := e.fencedTask(t, hostID, taskID, leaseEpoch, "task.facts", false)
		if err != nil {
			return err
		}
		if task.RunnerKind == contract.RunnerSLP {
			// A squad task's verified commit is its candidate and nothing else, and
			// only while no Engineer turn can still be changing it.
			if err := t.requireCandidateStable(task, f.CommitSHA, who{surface: SurfaceHost, channel: hostID}, "task.facts"); err != nil {
				return err
			}
		}
		out, err = t.recordFacts(task, hostID, leaseEpoch, f)
		return err
	})
	return out, err
}

// validateCompletionFacts checks the shape and bounds of a fact before any
// ledger work: only a passing verification with a commit is a fact.
func validateCompletionFacts(f contract.CompletionFacts) error {
	if strings.TrimSpace(f.CommitSHA) == "" {
		return invalid("missing_commit_sha", "commitSha is required: a completion fact is a commit")
	}
	if f.VerifyExitCode != 0 {
		return invalid("verify_failed", "verifyExitCode %d: only a passing verification is a completion fact (record the failure as a cycle failure)", f.VerifyExitCode)
	}
	if len(f.ChangedPaths) > maxFactPaths || len(f.Markers) > maxFactPaths {
		return invalid("too_many_paths", "at most %d changedPaths and %d markers", maxFactPaths, maxFactPaths)
	}
	for field, v := range map[string]string{"seatId": f.SeatID, "branch": f.Branch, "commitSha": f.CommitSHA, "verifyCmd": f.VerifyCmd, "verifyOutputDigest": f.VerifyOutputDigest} {
		if err := checkText(field, v); err != nil {
			return err
		}
	}
	for field, v := range map[string]string{"builderDriverId": f.BuilderDriverID, "builderModel": f.BuilderModel, "builderThinking": f.BuilderThinking} {
		if len(v) > maxDispatchLabel {
			return invalid("text_too_large", "%s exceeds %d bytes", field, maxDispatchLabel)
		}
		if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			return invalid("bad_text", "%s must be valid text", field)
		}
	}
	return nil
}

// recordFacts stores a validated, already-fenced completion fact, ratchets the
// evidence floor and yields the Lead's compute while independent review is owed.
func (t *tc) recordFacts(task taskRow, hostID string, leaseEpoch int, f contract.CompletionFacts) (contract.BlastRadiusEvaluation, error) {
	var out contract.BlastRadiusEvaluation
	seat := f.SeatID
	if seat == "" {
		seat = contract.LeadSeatID
	}
	paths, markers := nonNilStrings(f.ChangedPaths), nonNilStrings(f.Markers)
	policy, err := t.effectivePolicy()
	if err != nil {
		return out, err
	}
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO task_facts(fact_id, task_id, lease_epoch, seat_id, branch, commit_sha, changed_paths_json, markers_json, verify_cmd, verify_exit_code, verify_output_digest, created_at,
			builder_driver_id, builder_model, builder_thinking)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, newID("fact_"), task.ID, leaseEpoch, seat, f.Branch, f.CommitSHA, mustJSON(paths), mustJSON(markers), f.VerifyCmd, 0, f.VerifyOutputDigest, t.now,
		f.BuilderDriverID, f.BuilderModel, f.BuilderThinking); err != nil {
		return out, err
	}
	out = EvaluateBlastRadius(paths, markers, policy.BlastRadiusRules)
	prev, err := t.loadFloor(task.ID)
	if err != nil {
		return out, err
	}
	if prev.Required > out.RequiredReviewers { // ratchet: never lower the floor
		out.Topology, out.RequiredReviewers, out.RuleID, out.EvidenceFloor = contract.TopologyForReviewers(prev.Required), prev.Required, prev.RuleID, ""
		for _, r := range policy.BlastRadiusRules {
			if r.RuleID == prev.RuleID {
				out.EvidenceFloor = r.EvidenceFloor
			}
		}
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET topology_shape=?, evidence_floor_rule_id=?, required_reviewers=?, updated_at=? WHERE task_id=?`,
		string(out.Topology), out.RuleID, out.RequiredReviewers, t.now, task.ID); err != nil {
		return out, err
	}
	status, err := t.refreshFloor(task.ID, leaseEpoch)
	if err != nil {
		return out, err
	}
	if status == contract.FloorPendingBeforeAcceptance {
		// The Lead is idle until the independent reviews are in: it yields its
		// compute so a quota-bound host can seat the very reviewers the task is
		// waiting for (AcquireLeadSlot takes it back if a fix cycle is needed).
		if err := t.yieldLeadSlot(task, "awaiting_independent_review"); err != nil {
			return out, err
		}
	}
	_, err = t.event(task.ID, task.Project, "task.facts_recorded",
		fmt.Sprintf("Verified commit %s: %d file(s) changed, floor %s needs %d independent review(s) (%s)", shortSHA(f.CommitSHA), len(paths), out.Topology, out.RequiredReviewers, status),
		who{surface: SurfaceHost, channel: hostID}, "ok", map[string]any{
			"seatId": seat, "hostId": hostID, "leaseEpoch": leaseEpoch, "commitSha": f.CommitSHA, "branch": f.Branch, "changedFiles": len(paths),
			"topology": out.Topology, "requiredReviewers": out.RequiredReviewers, "ruleId": out.RuleID, "matchedRuleIds": out.MatchedRuleIDs, "evidenceFloorStatus": status,
		})
	return out, err
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// ---- independent reviews ---------------------------------------------------

// RecordReviewVerdict records the verdict of an independent read-only reviewer
// against one specific commit. The reviewer runs wherever read capacity is, so
// this is not host-fenced, but it is fenced to the task's lease epoch and to its
// latest verified commit: a verdict on a stale epoch or a different commit is
// refused. The Lead's own seat (and the seat that produced the commit) is not
// independent and is refused. A clean verdict counts toward the floor; once
// enough distinct reviewers are clean for the commit (and none reports
// defects) the floor is satisfied. A defects_found verdict keeps it pending,
// so the builder must fix and produce a new commit, and counts as a failed
// review cycle toward the stuck-loop breaker.
func (e *Engine) RecordReviewVerdict(ctx context.Context, taskID string, leaseEpoch int, commitSHA, seatID, driverID, model string, verdict contract.ReviewVerdict, summary string) error {
	return e.recordReview(ctx, "", taskID, leaseEpoch, commitSHA, seatID, driverID, model, verdict, summary)
}

// RecordHostReviewVerdict is RecordReviewVerdict on behalf of the reviewer host
// hostID. The verdict is accepted only when hostID is registered, not dead, and
// holds an ACTIVE read-only seat slot for exactly (taskId, seatId) at the given
// lease epoch pinned to the given commit: a host token cannot forge a review for
// a seat it never ran, nor for a commit it was not asked to read. Every other
// rule of RecordReviewVerdict (latest verified commit, an independent seat,
// the ratchet, the stuck-loop count) applies unchanged.
func (e *Engine) RecordHostReviewVerdict(ctx context.Context, hostID string, in contract.ReviewVerdictRequest) error {
	if hostID == "" {
		return invalid("missing_fields", "hostId is required")
	}
	return e.recordReview(ctx, hostID, in.TaskID, in.LeaseEpoch, in.CommitSHA, in.SeatID, in.DriverID, in.Model, in.Verdict, in.Summary)
}

func (e *Engine) recordReview(ctx context.Context, hostID string, taskID string, leaseEpoch int, commitSHA, seatID, driverID, model string, verdict contract.ReviewVerdict, summary string) error {
	switch {
	case taskID == "" || strings.TrimSpace(seatID) == "" || strings.TrimSpace(commitSHA) == "":
		return invalid("missing_fields", "taskId, commitSha and seatId are required")
	case !verdict.Valid():
		return invalid("bad_verdict", "verdict %q is not clean or defects_found", verdict)
	}
	for field, v := range map[string]string{"summary": summary, "seatId": seatID, "driverId": driverID, "model": model} {
		if err := checkText(field, v); err != nil {
			return err
		}
	}
	w := who{surface: "core", channel: "seat_review"}
	if hostID != "" {
		w = who{surface: SurfaceHost, channel: hostID}
	}
	return e.run(ctx, func(t *tc) error {
		task, err := t.loadTask(taskID)
		if err != nil {
			return err
		}
		const action = "seat.review"
		if hostID != "" {
			if err := t.requireReviewSeat(task, hostID, seatID, leaseEpoch, commitSHA, w, action); err != nil {
				return err
			}
		}
		switch {
		case task.Status == "done":
			return t.conflict(task.ID, task.Project, w, action, "task_done", "task is done")
		case task.Epoch != leaseEpoch:
			return t.conflict(task.ID, task.Project, w, action, "fence_stale_epoch", fmt.Sprintf("lease epoch %d is stale; the task's lease epoch is %d", leaseEpoch, task.Epoch))
		case task.Status != "active" || task.Tier != "ACTIVE":
			return t.conflict(task.ID, task.Project, w, action, "fence_task_not_active", fmt.Sprintf("task is %s/%s: a review is only recorded for a running task", task.Status, task.Tier))
		}
		commit, builder, ok, err := t.latestFact(task.ID, leaseEpoch)
		if err != nil {
			return err
		}
		switch {
		case !ok:
			return t.conflict(task.ID, task.Project, w, action, CodeFactsRequired, "no verified commit exists at this lease epoch to review")
		case commit != commitSHA:
			return t.conflict(task.ID, task.Project, w, action, "commit_mismatch", fmt.Sprintf("commit %s is not the task's latest verified commit %s", shortSHA(commitSHA), shortSHA(commit)))
		case seatID == contract.LeadSeatID || seatID == builder:
			return t.deny(task.ID, task.Project, w, action, "reviewer_not_independent", fmt.Sprintf("seat %q produced this commit; an independent reviewer is required", seatID))
		}
		// A squad's reviewer is independent of the seat that authored the candidate
		// and of the task's Lead, which coordinates (and so vouches for) the squad.
		if why, err := t.squadReviewConflict(task.ID, seatID, commitSHA); err != nil {
			return err
		} else if why != "" {
			return t.deny(task.ID, task.Project, w, action, "reviewer_not_independent", fmt.Sprintf("seat %q is %s; an independent reviewer is required", seatID, why))
		}
		// A failed review ROUND is one cycle however many reviewers reject the same
		// commit: only the first defects_found verdict of (task, epoch, commit)
		// counts toward the stuck-loop breaker.
		firstDefects := false
		if verdict == contract.VerdictDefectsFound {
			var prior int
			if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM task_reviews WHERE task_id=? AND lease_epoch=? AND commit_sha=? AND verdict=?`,
				task.ID, leaseEpoch, commitSHA, string(contract.VerdictDefectsFound)).Scan(&prior); err != nil {
				return err
			}
			firstDefects = prior == 0
		}
		if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO task_reviews(review_id, task_id, lease_epoch, commit_sha, seat_id, driver_id, model, verdict, summary, created_at) VALUES (?,?,?,?,?,?,?,?,?,?)`,
			newID("rev_"), task.ID, leaseEpoch, commitSHA, seatID, driverID, model, string(verdict), summary, t.now); err != nil {
			return err
		}
		status, err := t.refreshFloor(task.ID, leaseEpoch)
		if err != nil {
			return err
		}
		if _, err := t.event(task.ID, task.Project, "seat.review_recorded",
			fmt.Sprintf("Seat %s reviewed commit %s: %s (evidence floor %s)", seatID, shortSHA(commitSHA), verdict, status), w, "ok", map[string]any{
				"seatId": seatID, "driverId": driverID, "model": model, "leaseEpoch": leaseEpoch, "commitSha": commitSHA, "verdict": verdict, "evidenceFloorStatus": status,
			}); err != nil {
			return err
		}
		if firstDefects {
			_, _, err = t.recordCycle(task, "review", reviewDefectsFamily, boundLine(summary), w)
		}
		return err
	})
}

// ---- stuck-loop breaker ----------------------------------------------------

// RecordCycleFailure records one failed execution cycle of a lease holder's
// task, tagged with a failure family. Fenced like every lease-holder write.
// When the two most recent cycles of the task at this lease epoch both failed
// with the same family, the task is stuck in a loop: it is parked (releasing
// its seats) and a routine needs_decision is opened offering retry_fresh
// (the default, never auto-applied) or abort_task. Failures of different
// families do not trip it.
func (e *Engine) RecordCycleFailure(ctx context.Context, hostID string, leaseEpoch int, taskID, phase, familyKey, summary string) (escalated bool, decisionID string, err error) {
	if strings.TrimSpace(familyKey) == "" {
		return false, "", invalid("missing_family_key", "familyKey is required: the breaker compares the family of consecutive failures")
	}
	for field, v := range map[string]string{"phase": phase, "familyKey": familyKey, "summary": summary} {
		if err := checkText(field, v); err != nil {
			return false, "", err
		}
	}
	err = e.run(ctx, func(t *tc) error {
		task, err := e.fencedTask(t, hostID, taskID, leaseEpoch, "task.cycle", false)
		if err != nil {
			return err
		}
		escalated, decisionID, err = t.recordCycle(task, phase, familyKey, summary, who{surface: SurfaceHost, channel: hostID})
		return err
	})
	if err != nil {
		return false, "", err
	}
	return escalated, decisionID, nil
}

// recordCycle appends a failed cycle for the task's current lease epoch and
// trips the breaker when the last two cycles are failures of one family.
func (t *tc) recordCycle(task taskRow, phase, familyKey, summary string, w who) (bool, string, error) {
	cycleID := newID("cyc_")
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO task_cycles(cycle_id, task_id, lease_epoch, phase, family_key, outcome, summary, created_at) VALUES (?,?,?,?,?,'failed',?,?)`,
		cycleID, task.ID, task.Epoch, phase, familyKey, summary, t.now); err != nil {
		return false, "", err
	}
	if _, err := t.event(task.ID, task.Project, "task.cycle_failed", fmt.Sprintf("Cycle failed in %s (%s): %s", phase, familyKey, boundLine(summary)), w, "info",
		map[string]any{"cycleId": cycleID, "phase": phase, "familyKey": familyKey, "leaseEpoch": task.Epoch}); err != nil {
		return false, "", err
	}
	last, err := t.recentCycles(task, cycleFamilyBreaker)
	if err != nil {
		return false, "", err
	}
	if len(last) < cycleFamilyBreaker {
		return false, "", nil
	}
	for _, c := range last {
		if c.Outcome != "failed" || c.FamilyKey != familyKey {
			return false, "", nil
		}
	}
	id, err := t.escalateStuck(task, familyKey,
		fmt.Sprintf("Task %s failed %d consecutive cycles with the same failure (%s). Retry from a fresh start, or abort the task?", task.ID, cycleFamilyBreaker, familyKey), last, w)
	if err != nil {
		return false, "", err
	}
	return true, id, nil
}

// recentCycles is the newest n cycles of the task's current lease epoch, newest first.
func (t *tc) recentCycles(task taskRow, n int) ([]contract.CycleRecord, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT cycle_id, phase, family_key, outcome, summary FROM task_cycles WHERE task_id=? AND lease_epoch=? ORDER BY rowid DESC LIMIT ?`, task.ID, task.Epoch, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []contract.CycleRecord
	for rows.Next() {
		var c contract.CycleRecord
		if err := rows.Scan(&c.CycleID, &c.Phase, &c.FamilyKey, &c.Outcome, &c.Summary); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// escalateStuck parks a stuck task and opens the routine needs_decision that
// offers retry_fresh (the default, never auto-applied) or abort_task. The
// boundary row keeps the failures that tripped it from being counted again
// when a ruling resumes the task at the same lease epoch. Parking releases
// every slot the task holds.
func (t *tc) escalateStuck(task taskRow, familyKey, summary string, last []contract.CycleRecord, w who) (string, error) {
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO task_cycles(cycle_id, task_id, lease_epoch, phase, family_key, outcome, summary, created_at) VALUES (?,?,?,?,?,'ok','',?)`,
		newID("cyc_"), task.ID, task.Epoch, boundaryPhase, "", t.now); err != nil {
		return "", err
	}
	evidence := make([]string, 0, len(last))
	for i := len(last) - 1; i >= 0; i-- {
		evidence = append(evidence, fmt.Sprintf("cycle %s (%s, family %s): %s", last[i].CycleID, last[i].Phase, last[i].FamilyKey, boundLine(last[i].Summary)))
	}
	id, err := t.openDecision(decisionSpec{
		TaskID: task.ID, ProjectID: task.Project, Escalation: contract.EscalationNeedsDecision, Tier: contract.TierRoutine, Purpose: "generic",
		Summary:  summary,
		Evidence: evidence,
		Choices: []contract.Choice{
			{ChoiceID: ChoiceRetryFresh, Label: "1. Retry from a fresh start"},
			{ChoiceID: ChoiceAbortTask, Label: "2. Abort this task"},
		},
		DefaultChoiceID: ChoiceRetryFresh,
		CostOfWaiting:   "The task is parked and holds no compute: no progress until a ruling.",
	}, w)
	if err != nil {
		return "", err
	}
	_, err = t.event(task.ID, task.Project, "task.cycle_escalated", fmt.Sprintf("Stuck loop (%s): parked, decision %s opened", familyKey, id), w, "ok",
		map[string]any{"decisionId": id, "familyKey": familyKey, "leaseEpoch": task.Epoch})
	return id, err
}

// EscalateExhaustedRetries is the durable end of a builder that keeps failing in
// alternating families, which the 2-cycle breaker by design does not catch: the
// runner has retried `attempts` times and must not keep a Lead slot for a task
// nobody is working on. The task is parked in parked_needs_decision with its
// slots released and a needs_decision offering retry_fresh or abort_task.
// Fenced like every lease-holder write.
func (e *Engine) EscalateExhaustedRetries(ctx context.Context, hostID string, leaseEpoch int, taskID string, attempts int, summary string) (decisionID string, err error) {
	if attempts <= 0 {
		return "", invalid("bad_attempts", "attempts must be positive")
	}
	if err := checkText("summary", summary); err != nil {
		return "", err
	}
	err = e.run(ctx, func(t *tc) error {
		task, err := e.fencedTask(t, hostID, taskID, leaseEpoch, "task.cycle", false)
		if err != nil {
			return err
		}
		last, err := t.recentCycles(task, attempts)
		if err != nil {
			return err
		}
		decisionID, err = t.escalateStuck(task, "exhausted_retries",
			fmt.Sprintf("Task %s failed %d builder cycles at this lease without converging (the failures alternate between families). Last failure: %s. Retry from a fresh start, or abort the task?", task.ID, attempts, boundLine(summary)),
			last, who{surface: SurfaceHost, channel: hostID})
		return err
	})
	if err != nil {
		return "", err
	}
	return decisionID, nil
}

// EscalateBlocked parks a task its host cannot move forward for a reason that is
// not a defect in the work: a reviewer that cannot be reached, a harness that
// will not start, a credential that is gone. It opens a BLOCKED escalation (the
// task becomes parked_blocked, never needs_decision: nobody is being asked a
// question about the work) offering retry_fresh or abort_task, cites the
// concise error the host saw as its evidence, releases every slot the task
// holds, and queues the status delivery. Fenced like every lease-holder write:
// a stale epoch, another host, a stop or a freeze refuse it. The request must
// carry a non-empty error excerpt, because a human deciding whether to retry has
// to see what failed; the excerpt is clipped to one bounded line.
func (e *Engine) EscalateBlocked(ctx context.Context, hostID string, req contract.EscalateBlockedRequest) (decisionID string, err error) {
	if strings.TrimSpace(req.Summary) == "" {
		return "", invalid("missing_summary", "summary is required: say what was blocked")
	}
	if strings.TrimSpace(req.ErrorExcerpt) == "" {
		return "", invalid("missing_error_excerpt", "errorExcerpt is required: a blocked task must carry the error a human decides on")
	}
	for field, v := range map[string]string{"summary": req.Summary, "errorExcerpt": req.ErrorExcerpt} {
		if err := checkText(field, v); err != nil {
			return "", err
		}
	}
	err = e.run(ctx, func(t *tc) error {
		task, err := e.fencedTask(t, hostID, req.TaskID, req.LeaseEpoch, "task.blocked", false)
		if err != nil {
			return err
		}
		w := who{surface: SurfaceHost, channel: hostID}
		decisionID, err = t.openDecision(decisionSpec{
			TaskID: task.ID, ProjectID: task.Project, Escalation: contract.EscalationBlocked, Tier: contract.TierRoutine, Purpose: "generic",
			Summary:  fmt.Sprintf("Task %s is blocked: %s. Retry from a fresh start, or abort the task?", task.ID, boundLine(req.Summary)),
			Evidence: []string{"error: " + boundLine(req.ErrorExcerpt)},
			Choices: []contract.Choice{
				{ChoiceID: ChoiceRetryFresh, Label: "1. Retry from a fresh start"},
				{ChoiceID: ChoiceAbortTask, Label: "2. Abort this task"},
			},
			CostOfWaiting: "The task is parked and holds no compute: no progress until a ruling.",
		}, w)
		if err != nil {
			return err
		}
		_, err = t.event(task.ID, task.Project, "task.blocked_escalated", fmt.Sprintf("Blocked: parked, decision %s opened", decisionID), w, "ok",
			map[string]any{"decisionId": decisionID, "leaseEpoch": task.Epoch})
		return err
	})
	if err != nil {
		return "", err
	}
	return decisionID, nil
}

// ---- completion -----------------------------------------------------------

// CompleteTask moves a task to done. Fenced like every lease-holder write, and
// mechanically refused unless the ledger holds a passing verification fact at
// this lease epoch (facts_required) AND the evidence floor is satisfied
// (evidence_floor_unsatisfied): a seat's own claim of being finished is never
// enough. Done releases the task's seats, ends its lease, queues the done
// status card and records an immutable task.completed event.
func (e *Engine) CompleteTask(ctx context.Context, hostID string, leaseEpoch int, taskID string) error {
	return e.CompleteTaskWithDelivery(ctx, hostID, leaseEpoch, taskID, nil)
}

// CompleteTaskWithDelivery is CompleteTask that also records where the runner
// delivered the accepted commit. The delivery is evidence for the ledger and
// the status card and nothing else: it is validated (a mode and a status are
// required, every field is bounded) but it never decides whether the task is
// accepted.
func (e *Engine) CompleteTaskWithDelivery(ctx context.Context, hostID string, leaseEpoch int, taskID string, d *contract.Delivery) error {
	if d != nil {
		if strings.TrimSpace(d.Mode) == "" || strings.TrimSpace(d.Status) == "" {
			return invalid("bad_delivery", "a delivery needs a mode and a status")
		}
		for field, v := range map[string]string{"delivery.mode": d.Mode, "delivery.targetBranch": d.TargetBranch, "delivery.commitSha": d.CommitSHA, "delivery.status": d.Status} {
			if len(v) > maxDeliveryFieldBytes {
				return invalid("bad_delivery", "%s exceeds %d bytes", field, maxDeliveryFieldBytes)
			}
		}
	}
	return e.run(ctx, func(t *tc) error {
		task, err := e.fencedTask(t, hostID, taskID, leaseEpoch, "task.complete", false)
		if err != nil {
			return err
		}
		w := who{surface: SurfaceHost, channel: hostID}
		commit, _, ok, err := t.latestFact(task.ID, leaseEpoch)
		if err != nil {
			return err
		}
		if !ok {
			return t.conflict(task.ID, task.Project, w, "task.complete", CodeFactsRequired, "no passing verification fact exists at this lease epoch: the task cannot be accepted")
		}
		if task.RunnerKind == contract.RunnerSLP {
			if err := t.requireDeliverable(task, commit, d, w); err != nil {
				return err
			}
		}
		status, err := t.refreshFloor(task.ID, leaseEpoch)
		if err != nil {
			return err
		}
		if status != contract.FloorSatisfied {
			f, err := t.loadFloor(task.ID)
			if err != nil {
				return err
			}
			return t.conflict(task.ID, task.Project, w, "task.complete", CodeEvidenceFloorUnsatisfied,
				fmt.Sprintf("evidence floor is %s: %d independent clean review(s) of commit %s are required before acceptance", status, f.Required, shortSHA(commit)))
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET status='done', waiting_reason='', queued_at=NULL, wait_deadline_at=NULL, updated_at=? WHERE task_id=?`, t.now, task.ID); err != nil {
			return err
		}
		if _, err := t.releaseSlots(task.ID); err != nil {
			return err
		}
		if task.RunnerKind == contract.RunnerSLP {
			if err := t.finishSquad(task); err != nil {
				return err
			}
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE task_leases SET state='ended', ended_at=?, ended_reason='completed' WHERE task_id=? AND state='active'`, t.now, task.ID); err != nil {
			return err
		}
		summary := fmt.Sprintf("Completed at commit %s (evidence floor %s)", shortSHA(commit), status)
		detail := map[string]any{"hostId": hostID, "leaseEpoch": leaseEpoch, "commitSha": commit, "evidenceFloorStatus": status}
		if d != nil {
			summary += fmt.Sprintf("; delivery %s: %s", boundLine(d.Mode), boundLine(d.Status))
			detail["delivery"] = map[string]any{"mode": d.Mode, "targetBranch": d.TargetBranch, "commitSha": d.CommitSHA, "status": d.Status}
		}
		if _, err := t.event(task.ID, task.Project, "task.completed", summary, w, "ok", detail); err != nil {
			return err
		}
		if err := t.enqueueStatusCard(task.ID); err != nil {
			return err
		}
		_, err = t.schedule() // the slots just released may let a queued task run
		return err
	})
}

// ---- tail bridge and discovery ----------------------------------------------

// boundLine makes text one clipped line: control characters become spaces or
// are dropped, invalid UTF-8 is replaced, and it is cut to maxSeatLineRunes.
func boundLine(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case r < 0x20 || r == 0x7f:
			return -1
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) <= maxSeatLineRunes {
		return s
	}
	return string([]rune(s)[:maxSeatLineRunes-1]) + "…"
}

func validateSeatActivity(taskID, seatID, kind string) error {
	if taskID == "" || strings.TrimSpace(seatID) == "" || len(seatID) > 64 {
		return invalid("missing_fields", "taskId and seatId (at most 64 bytes) are required")
	}
	if !validActivityKind(kind) {
		return invalid("bad_activity_kind", "kind must be 1-32 characters of a-z, 0-9 or _")
	}
	return nil
}

func validActivityKind(k string) bool {
	if k == "" || len(k) > 32 {
		return false
	}
	for _, r := range k {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

// RecordSeatActivity writes one curated, bounded progress line of a running
// seat to the task's ledger as a seat.activity.<kind> event carrying detail.seatId,
// so the seat's TailView (and `wolong tail -f`) shows it live. It is the
// bridge from a runner's own observation of a seat to the curated tail; the
// text is clipped to one short line and is never a raw transcript. kind is a
// short lowercase token (a-z, 0-9, _). A purged task takes no lines.
func (e *Engine) RecordSeatActivity(ctx context.Context, taskID, seatID, kind, summary string) error {
	if err := validateSeatActivity(taskID, seatID, kind); err != nil {
		return err
	}
	line := boundLine(redact.Secrets(summary)) // whatever a seat printed, a credential never reaches the ledger
	return e.run(ctx, func(t *tc) error {
		task, err := t.loadTask(taskID)
		if err != nil {
			return err
		}
		if task.Tier == "PURGED" {
			return t.conflict(task.ID, task.Project, who{surface: "core", channel: "seat_activity"}, "seat.activity", "task_purged", "the task was purged")
		}
		_, err = t.event(task.ID, task.Project, "seat.activity."+kind, line, who{surface: "core", channel: "seat_activity"}, "ok", map[string]any{"seatId": seatID})
		if err != nil {
			return err
		}
		if kind == "long_running" {
			return t.alert(task.Project, "warn", "seat_long_running", fmt.Sprintf("%s:%s@%d", task.ID, seatID, task.Epoch), line)
		}
		return nil
	})
}

// ListRunnableTasks returns the work a runner on hostID may start or continue:
// read-only tasks still waiting on their start-gate ruling that have no scout
// seat yet (any online, non-draining host may scout: read mobility), and the
// active write-authority tasks homed on hostID, with their lease epoch and
// execution state. A task that is parked, frozen, stopping or done is not runnable.
func (e *Engine) ListRunnableTasks(ctx context.Context, hostID string) ([]contract.RunnableTask, error) {
	if hostID == "" {
		return nil, invalid("missing_fields", "hostId is required")
	}
	out := []contract.RunnableTask{}
	err := e.readTx(ctx, func(t *tc) error {
		h, err := t.loadHost(hostID)
		if err != nil {
			return err
		}
		scan := func(q string, kind string, args ...any) error {
			rows, err := t.tx.QueryContext(t.ctx, q, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				r := contract.RunnableTask{Kind: kind}
				var shape, floor string
				var runner string
				if err := rows.Scan(&r.TaskID, &r.ProjectID, &r.Title, &r.RefKind, &r.RefID, &r.Status, &r.LeaseEpoch, &shape, &floor, &r.RequiredReviewers, &r.CommitSHA, &runner); err != nil {
					return err
				}
				r.RunnerKind = contract.RunnerKind(runner)
				r.TopologyShape, r.EvidenceFloorStatus = contract.TopologyShape(shape), contract.EvidenceFloorStatus(floor)
				out = append(out, r)
			}
			return rows.Err()
		}
		var placeable map[string][]string
		fill := func(from int) error {
			for i := from; i < len(out); i++ {
				body, err := t.signalBody(out[i].TaskID)
				if err != nil {
					return err
				}
				out[i].Body = body
				if out[i].Kind == contract.RunnableWrite {
					if out[i].Rulings, err = t.hostRulings(out[i].TaskID); err != nil {
						return err
					}
					if out[i].Assumptions, err = t.openAssumptions(out[i].TaskID); err != nil {
						return err
					}
					if out[i].ActiveReadOnlySeats, err = t.activeReadOnlySeats(out[i].TaskID, out[i].LeaseEpoch); err != nil {
						return err
					}
					if out[i].CommitSHA != "" {
						err := t.tx.QueryRowContext(t.ctx, `SELECT builder_driver_id, builder_model, builder_thinking FROM task_facts
							WHERE task_id=? AND lease_epoch=? AND commit_sha=? AND verify_exit_code=0 ORDER BY created_at DESC, rowid DESC LIMIT 1`,
							out[i].TaskID, out[i].LeaseEpoch, out[i].CommitSHA).Scan(&out[i].BuilderDriverID, &out[i].BuilderModel, &out[i].BuilderThinking)
						if err != nil && !errors.Is(err, sql.ErrNoRows) {
							return err
						}
					}
					if placeable == nil {
						if placeable, err = t.placeableDrivers(hostID); err != nil {
							return err
						}
					}
					out[i].PlaceableDrivers = placeable
				}
			}
			return nil
		}
		const cols = `t.task_id, t.project_id, t.title, t.ref_kind, t.ref_id, t.status, t.lease_epoch, t.topology_shape, t.evidence_floor_status, t.required_reviewers,
			COALESCE((SELECT f.commit_sha FROM task_facts f WHERE f.task_id=t.task_id AND f.lease_epoch=t.lease_epoch AND f.verify_exit_code=0 ORDER BY f.created_at DESC, f.rowid DESC LIMIT 1),''), t.runner_kind`
		// A host is offered only the runner kinds it reported: a host that never
		// reported 'slp' can neither discover nor run a squad task as a pipeline one.
		kinds, err := t.hostRunnerKinds(hostID)
		if err != nil {
			return err
		}
		kindsJSON := mustJSON(kinds)
		if h.effectiveStatus() == contract.HostOnline {
			if err := scan(`SELECT `+cols+` FROM tasks t WHERE t.write_authority=0 AND t.status<>'done' AND t.lifecycle_tier IN ('ACTIVE','PARKED')
				AND EXISTS (SELECT 1 FROM decisions d WHERE d.task_id=t.task_id AND d.purpose='start_gate' AND d.status='open')
				AND NOT EXISTS (SELECT 1 FROM seat_slots s WHERE s.task_id=t.task_id AND s.seat_id=?)
				AND t.runner_kind IN (SELECT value FROM json_each(?))
				ORDER BY t.created_at, t.task_id`, contract.RunnableScout, contract.ScoutSeatID, kindsJSON); err != nil {
				return err
			}
		}
		if err := scan(`SELECT `+cols+` FROM tasks t WHERE t.write_authority=1 AND t.home_host_id=? AND t.status='active' AND t.lifecycle_tier='ACTIVE' AND t.stop_state IS NULL
			AND t.runner_kind IN (SELECT value FROM json_each(?))
			ORDER BY t.created_at, t.task_id`, contract.RunnableWrite, hostID, kindsJSON); err != nil {
			return err
		}
		return fill(0)
	})
	return out, err
}

// placeableDrivers maps every driver an online, non-draining host OTHER than
// exceptHost advertised to the union of the capabilities advertised for it
// (sorted). The asking host knows its own harnesses; what it learns here is what
// only other hosts can run. Never nil.
func (t *tc) placeableDrivers(exceptHost string) (map[string][]string, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT capabilities FROM hosts WHERE status='online' AND draining=0 AND host_id<>? ORDER BY host_id`, exceptHost)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sets := map[string]map[string]bool{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var caps map[string][]string
		if json.Unmarshal([]byte(raw), &caps) != nil {
			continue
		}
		for d, cs := range caps {
			if sets[d] == nil {
				sets[d] = map[string]bool{}
			}
			for _, c := range cs {
				sets[d][c] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(sets))
	for d, set := range sets {
		list := make([]string, 0, len(set))
		for c := range set {
			list = append(list, c)
		}
		sort.Strings(list)
		out[d] = list
	}
	return out, nil
}

// activeReadOnlySeats lists, ordered, the seats of the task that hold an active
// read-only slot at leaseEpoch. It is never nil: an empty list says "none".
func (t *tc) activeReadOnlySeats(taskID string, leaseEpoch int) ([]string, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT seat_id FROM seat_slots WHERE task_id=? AND read_only=1 AND state='active' AND lease_epoch=? ORDER BY seat_id`, taskID, leaseEpoch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seats := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		seats = append(seats, id)
	}
	return seats, rows.Err()
}

// signalBody is the free text of a task's signal evidence (kind 'signal'; an
// echo or self-bot 'observation' is never work), oldest first, identical texts
// folded, joined by a rule line and bounded to contract.MaxRunnableBodyRunes. It
// is read from the payload already stored with the evidence, so it needs no
// schema of its own. The text stays untrusted: it is data for the seat's prompt,
// never an input of any authority decision.
func (t *tc) signalBody(taskID string) (string, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT payload FROM task_evidence WHERE task_id=? AND kind='signal' ORDER BY evidence_id`, taskID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	const sep = "\n\n---\n\n"
	var b strings.Builder
	runes, seen := 0, map[string]bool{}
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return "", err
		}
		var p struct {
			Body string `json:"body"`
		}
		if json.Unmarshal([]byte(payload), &p) != nil {
			continue
		}
		body := strings.TrimSpace(p.Body)
		if body == "" || seen[body] {
			continue
		}
		seen[body] = true
		if runes > 0 {
			body = sep + body
		}
		room := contract.MaxRunnableBodyRunes - runes
		n := utf8.RuneCountInString(body)
		if n > room {
			b.WriteString(string([]rune(body)[:room]))
			b.WriteString(contract.BodyTruncationMarker)
			return b.String(), nil
		}
		runes += n
		b.WriteString(body)
	}
	return b.String(), rows.Err()
}
