package runner

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/duchoang/wolong/internal/contract"
)

// maxListedPaths bounds the paths a builder prompt lists of its worktree's state.
const maxListedPaths = 20

// prepareAttempt makes the task's worktree safe to start a builder attempt in,
// records that the attempt started, and returns what the builder must be told of
// the workspace it starts in ("" when it is clean at HEAD). ok is false when the
// worktree could not be inspected or made safe: no seat is run then.
//
// Uncommitted edits are only carried into the attempt when the runner recorded
// that the previous attempt left them on purpose: it parked on a question (and
// the edits are byte for byte what it left), or it ended cleanly. Anything else
// (an attempt that crashed, timed out or was cancelled mid-edit, a question the
// ledger refused, edits nobody accounts for) is unfinished work: it is moved
// into a commit no branch points at, the worktree is reset clean at HEAD, and the
// builder is told where the edits are. A retry that then changes nothing commits
// nothing, so unfinished edits are never accepted on its account.
func (r *Runner) prepareAttempt(ctx context.Context, t contract.RunnableTask, wt Worktree, head string) (string, bool) {
	paths, fp, err := wt.Pending(ctx)
	if err != nil {
		r.logf("build %s: inspecting the worktree: %v", t.TaskID, err)
		return "", false
	}
	prev, known := wt.m.readAttempt(t.TaskID)
	var note string
	switch {
	case len(paths) == 0:
	case known && prev.LeaseEpoch == t.LeaseEpoch && prev.Head == head && prev.Fingerprint == fp && (prev.State == attemptParked || prev.State == attemptFinished):
		why := "your previous attempt ended cleanly and left them"
		if prev.State == attemptParked {
			why = "you left them when you asked the question that has since been ruled"
		}
		note = fmt.Sprintf("WORKSPACE: HEAD is %s. Uncommitted edits are in the worktree (%s): %s. Continue from them; whatever you leave uncommitted is committed by the runner as your work.", head, why, listPaths(paths))
	default:
		ref := fmt.Sprintf("refs/wolong/wip/%s/%d-%d", t.TaskID, t.LeaseEpoch, time.Now().UnixNano())
		sha, err := wt.PreserveWIP(ctx, ref, fmt.Sprintf("wolong: unfinished edits of an interrupted attempt of task %s", t.TaskID))
		if err != nil {
			r.logf("build %s: preserving unfinished edits: %v", t.TaskID, err)
			r.say(t.TaskID, contract.LeadSeatID, "workspace_failed", "could not set aside the unfinished edits of the previous attempt: "+clip(err.Error(), 160))
			return "", false
		}
		r.say(t.TaskID, contract.LeadSeatID, "unfinished_preserved", fmt.Sprintf("the previous attempt did not end cleanly: its unfinished edits (%d path(s)) were set aside as %s (%s) and the worktree reset to %s", len(paths), short(sha), ref, short(head)))
		note = fmt.Sprintf("WORKSPACE: the previous attempt did not end cleanly (it crashed, timed out or was interrupted mid-edit). Its unfinished edits to %s were NOT left in the worktree: they are preserved as commit %s (ref %s; `git diff %s %s` shows them). The worktree is clean at HEAD %s. Re-apply only what is correct and finished; nothing of it is committed unless you redo it.", listPaths(paths), sha, ref, head, sha, head)
	}
	if err := wt.m.writeAttempt(t.TaskID, attemptRecord{LeaseEpoch: t.LeaseEpoch, State: attemptRunning, Head: head}); err != nil {
		r.logf("build %s: recording the attempt: %v", t.TaskID, err)
		return "", false
	}
	return note, true
}

// endAttempt records how a builder attempt ended, with the exact worktree state
// it left. A failure to record is logged: the record then still says the attempt
// is running, so the next attempt treats what it left as unfinished (the safe side).
func (r *Runner) endAttempt(wt Worktree, epoch int, state string) {
	c, cancel := bg()
	defer cancel()
	head, err := wt.Head(c)
	if err != nil {
		r.logf("build %s: recording the end of the attempt: %v", wt.TaskID, err)
		return
	}
	_, fp, err := wt.Pending(c)
	if err != nil {
		r.logf("build %s: recording the end of the attempt: %v", wt.TaskID, err)
		return
	}
	if err := wt.m.writeAttempt(wt.TaskID, attemptRecord{LeaseEpoch: epoch, State: state, Head: head, Fingerprint: fp}); err != nil {
		r.logf("build %s: recording the end of the attempt: %v", wt.TaskID, err)
	}
}

// listPaths renders a bounded, quoted list of worktree paths for a prompt.
func listPaths(paths []string) string {
	shown := paths
	if len(shown) > maxListedPaths {
		shown = shown[:maxListedPaths]
	}
	q := make([]string, len(shown))
	for i, p := range shown {
		q[i] = fmt.Sprintf("%q", clip(p, 200))
	}
	out := strings.Join(q, ", ")
	if n := len(paths) - len(shown); n > 0 {
		out += fmt.Sprintf(" and %d more", n)
	}
	return out
}
