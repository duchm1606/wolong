// Package runner is the local execution loop of a host: it turns the work Core
// says is runnable on this host into seats, and the seats' results into the
// externally verifiable facts Core measures acceptance against.
//
// It is deliberately harness-agnostic. A seat is launched through a
// harness.Registry by an opaque driver id picked from the routing table (or,
// failing that, from whatever registered driver can mechanically enforce the
// authority asked for), so the Harness Enforcement Ceiling holds on every path.
// The runner never trusts a seat's own claim of being done: a builder's work is
// a commit in an isolated git worktree plus a verification command the RUNNER
// ran and observed the exit code of; independent read-only reviewers, preferably
// on a different harness than the builder, satisfy the blast-radius evidence
// floor; and only then is the task completed.
package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/proc"
)

// Failure families the stuck-loop breaker compares: two consecutive failed
// builder cycles of one family park the task for a human ruling.
const (
	FamilySeatLaunch   = "seat_launch"
	FamilySeatError    = "seat_error"
	FamilySeatTimeout  = "seat_timeout"
	FamilyNoCommit     = "no_commit"
	FamilyDirty        = "uncommitted_changes"
	FamilyVerifyFailed = "verify_failed"
	FamilyCommitFailed = "commit_failed"
)

// Defaults.
const (
	defaultInterval    = 2 * time.Second
	defaultSeatTimeout = 30 * time.Minute
	// maxBuildFailures bounds how often one lease epoch's builder is retried
	// when its failures alternate between families (which the breaker, by
	// design, does not catch). The runner then escalates durably through Core:
	// the task is parked on a needs_decision and holds no compute.
	maxBuildFailures = 6
	stopWait         = 20 * time.Second
	ioTimeout        = 10 * time.Second
)

// Config configures a Runner.
type Config struct {
	Engine   *core.Engine
	Registry *harness.Registry
	// HostID is the host this runner provides compute for.
	HostID string
	// Repo is the source repository every task worktree is created from. It is
	// never modified.
	Repo string
	// WorkspaceRoot is the directory the task worktrees are created under
	// (<WorkspaceRoot>/<taskID>).
	WorkspaceRoot string
	// VerifyCmd is the verification command the runner itself runs in a task's
	// worktree; a non-zero exit is a failed cycle. Required.
	VerifyCmd string
	// Interval paces the poll loop (0: 2s).
	Interval time.Duration
	// SeatTimeout bounds one seat session (0: 30 minutes).
	SeatTimeout time.Duration
	// VerifyTimeout bounds one verification run (0: 10 minutes).
	VerifyTimeout time.Duration
	// Log receives one line per runner decision (nil: discarded).
	Log io.Writer
}

type jobKind string

const (
	kindScout    jobKind = "scout"
	kindBuild    jobKind = "build"
	kindReview   jobKind = "review"
	kindComplete jobKind = "complete"
)

type job struct {
	key    string
	taskID string
	kind   jobKind
	epoch  int
	cancel context.CancelFunc
	done   chan struct{}
	// cancelled is set once the reconciler has cancelled the job (logged once).
	cancelled bool
}

// seatRun is one live process the runner started for a task (a seat, or the
// verification command).
type seatRun struct {
	taskID string
	epoch  int
	label  string
	sess   harness.Session
}

// defect is what an independent review found in a commit; the next builder
// cycle is told to fix it.
type defect struct {
	epoch   int
	commit  string
	summary string
}

// taskState is the runner's own memory of one task at one lease epoch. It is
// only an optimisation and a prompt aid: Core's ledger stays the truth, and a
// restart that loses it at worst re-runs a review.
type taskState struct {
	epoch    int
	reviews  map[string]map[string]contract.ReviewVerdict // commit -> seat -> verdict
	defects  *defect
	builder  *Route
	lastFail string
	failures int
	ckpt     bool
	// reviewWaitCommit is the commit a "waiting for a reviewer slot" line was
	// already written for, so the tail records the transition, not every retry.
	reviewWaitCommit string
	// buildWaiting is set while the builder waits for its Lead slot back.
	buildWaiting bool
}

// Runner is the execution loop of one host.
type Runner struct {
	cfg Config
	wt  *WorktreeManager

	life     context.Context
	stopLife context.CancelFunc
	wg       sync.WaitGroup

	mu    sync.Mutex
	jobs  map[string]*job
	seats map[*seatRun]struct{}
	state map[string]*taskState
	cool  map[string]time.Time
	// reclaimed is set once the read-only slots a previous process leaked on this
	// host have been given back.
	reclaimed bool

	logMu sync.Mutex
}

// New validates cfg and returns a Runner. It starts nothing.
func New(cfg Config) (*Runner, error) {
	switch {
	case cfg.Engine == nil || cfg.Registry == nil:
		return nil, errors.New("runner: an engine and a harness registry are required")
	case cfg.HostID == "":
		return nil, errors.New("runner: a host id is required")
	case strings.TrimSpace(cfg.Repo) == "" || strings.TrimSpace(cfg.WorkspaceRoot) == "":
		return nil, errors.New("runner: a source repository and a workspace root are required")
	case strings.TrimSpace(cfg.VerifyCmd) == "":
		return nil, errors.New("runner: a verification command is required (acceptance is never the seat's own claim)")
	}
	if cfg.Interval <= 0 {
		cfg.Interval = defaultInterval
	}
	if cfg.SeatTimeout <= 0 {
		cfg.SeatTimeout = defaultSeatTimeout
	}
	life, stop := context.WithCancel(context.Background())
	return &Runner{
		cfg:      cfg,
		wt:       &WorktreeManager{Repo: cfg.Repo, Root: cfg.WorkspaceRoot, VerifyTimeout: cfg.VerifyTimeout},
		life:     life,
		stopLife: stop,
		jobs:     map[string]*job{},
		seats:    map[*seatRun]struct{}{},
		state:    map[string]*taskState{},
		cool:     map[string]time.Time{},
	}, nil
}

// Worktrees is the runner's worktree manager.
func (r *Runner) Worktrees() *WorktreeManager { return r.wt }

func (r *Runner) logf(format string, a ...any) {
	if r.cfg.Log == nil {
		return
	}
	r.logMu.Lock()
	defer r.logMu.Unlock()
	fmt.Fprintf(r.cfg.Log, "runner: "+format+"\n", a...)
}

// Run polls until ctx ends, then stops every seat it started and waits for them.
func (r *Runner) Run(ctx context.Context) {
	defer r.Close()
	tick := time.NewTicker(r.cfg.Interval)
	defer tick.Stop()
	for {
		if err := r.Tick(ctx); err != nil && ctx.Err() == nil {
			r.logf("poll: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Close cancels every job, which kills every seat process tree, and waits.
func (r *Runner) Close() {
	r.stopLife()
	r.wg.Wait()
}

// WaitIdle blocks until no job is running (or ctx ends). Tests use it to step the loop.
func (r *Runner) WaitIdle(ctx context.Context) error {
	for {
		r.mu.Lock()
		n := len(r.jobs)
		r.mu.Unlock()
		if n == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// ActivePIDs are the live process ids the runner holds for a task: its seats
// and its verification command. The archive teardown kills exactly these trees
// before it removes a workspace.
func (r *Runner) ActivePIDs(taskID string) []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	set := map[int]bool{}
	for s := range r.seats {
		if s.taskID != taskID {
			continue
		}
		if pid := s.sess.PID(); pid > 0 {
			set[pid] = true
		}
	}
	pids := make([]int, 0, len(set))
	for p := range set {
		pids = append(pids, p)
	}
	sort.Ints(pids)
	return pids
}

// ---- classification of Core errors --------------------------------------------

func coreErr(err error) *core.Error {
	var ce *core.Error
	if errors.As(err, &ce) {
		return ce
	}
	return nil
}

// fenced reports whether Core refused a write because this runner no longer
// holds the task: the lease fence (stale epoch, wrong host, stop, freeze, pause,
// archive: every fence_* code), no write authority, or a finished task. Other
// conflicts (a seat that is already placed, an unmet floor, no capacity, a
// superseded commit) are retryable and go through the cool-down instead, so they
// can never be written to the ledger on every tick.
func fenced(err error) bool {
	ce := coreErr(err)
	if ce == nil || ce.Kind != core.KindConflict && ce.Kind != core.KindDenied {
		return false
	}
	switch ce.Code {
	case "task_done", "no_write_authority", "task_not_live", "task_purged":
		return true
	}
	return strings.HasPrefix(ce.Code, "fence_")
}

func noCapacity(err error) bool {
	ce := coreErr(err)
	return ce != nil && ce.Kind == core.KindConflict && (ce.Code == core.WaitHostQuotaExhausted || ce.Code == "no_capable_host")
}

// ---- the poll ------------------------------------------------------------------

// Tick is one pass of the loop: reconcile what is running against what Core says
// is runnable, then start whatever the next step of each task needs. It never
// blocks on a seat.
func (r *Runner) Tick(ctx context.Context) error {
	if err := r.reclaimOrphans(ctx); err != nil {
		return err
	}
	tasks, err := r.cfg.Engine.ListRunnableTasks(ctx, r.cfg.HostID)
	if err != nil {
		return err
	}
	writes := map[string]contract.RunnableTask{}
	for _, t := range tasks {
		if t.Kind == contract.RunnableWrite {
			writes[t.TaskID] = t
		}
	}
	// A seat of a task that is no longer runnable here (stop requested, paused,
	// frozen by a partition, archived) or whose lease epoch moved on is cancelled
	// at once: its process tree is killed, and nothing it still writes is accepted.
	r.mu.Lock()
	var stale []*job
	for _, j := range r.jobs {
		if j.kind == kindScout {
			continue
		}
		if t, ok := writes[j.taskID]; (!ok || t.LeaseEpoch != j.epoch) && !j.cancelled {
			j.cancelled = true
			stale = append(stale, j)
		}
	}
	r.mu.Unlock()
	for _, j := range stale {
		r.logf("task %s lease %d is no longer runnable here: cancelling its seats", j.taskID, j.epoch)
		j.cancel()
	}
	for _, t := range tasks {
		switch t.Kind {
		case contract.RunnableScout:
			r.startScout(t)
		case contract.RunnableWrite:
			r.drive(ctx, t)
		}
	}
	return nil
}

// reclaimOrphans runs once, before the first poll acts: a read-only seat lives
// only inside a runner process, so a read-only slot this host still holds when a
// runner starts was leaked by a daemon that died mid-seat. Left alone it would
// hold host quota for good and could wedge every review.
func (r *Runner) reclaimOrphans(ctx context.Context) error {
	r.mu.Lock()
	done := r.reclaimed
	r.mu.Unlock()
	if done {
		return nil
	}
	n, err := r.cfg.Engine.ReleaseHostReadOnlySlots(ctx, r.cfg.HostID)
	if err != nil {
		return fmt.Errorf("reclaiming orphaned read-only slots: %w", err)
	}
	r.mu.Lock()
	r.reclaimed = true
	r.mu.Unlock()
	if n > 0 {
		r.logf("reclaimed %d read-only seat slot(s) left by a previous process", n)
	}
	return nil
}

func (r *Runner) coolingDown(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Now().Before(r.cool[key])
}

func (r *Runner) cooldown(key string) {
	r.mu.Lock()
	r.cool[key] = time.Now().Add(3 * r.cfg.Interval)
	r.mu.Unlock()
}

// start runs fn as a job unless a job with that key is already running.
func (r *Runner) start(key, taskID string, kind jobKind, epoch int, fn func(ctx context.Context)) bool {
	r.mu.Lock()
	if _, busy := r.jobs[key]; busy || r.life.Err() != nil {
		r.mu.Unlock()
		return false
	}
	jctx, cancel := context.WithCancel(r.life)
	j := &job{key: key, taskID: taskID, kind: kind, epoch: epoch, cancel: cancel, done: make(chan struct{})}
	r.jobs[key] = j
	r.wg.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.wg.Done()
		defer func() {
			cancel()
			r.mu.Lock()
			delete(r.jobs, key)
			r.mu.Unlock()
			close(j.done)
		}()
		fn(jctx)
	}()
	return true
}

// taskBusy reports whether a build, review or completion job of the task runs.
func (r *Runner) taskBusy(taskID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, j := range r.jobs {
		if j.taskID == taskID && j.kind != kindScout {
			return true
		}
	}
	return false
}

func (r *Runner) stateOf(taskID string, epoch int) *taskState {
	st := r.state[taskID]
	if st == nil || st.epoch != epoch {
		st = &taskState{epoch: epoch, reviews: map[string]map[string]contract.ReviewVerdict{}}
		r.state[taskID] = st
	}
	return st
}

// drive picks the next step of a write-authority task homed here.
func (r *Runner) drive(ctx context.Context, t contract.RunnableTask) {
	if r.taskBusy(t.TaskID) || r.coolingDown("task:"+t.TaskID) {
		return
	}
	r.mu.Lock()
	st := r.stateOf(t.TaskID, t.LeaseEpoch)
	pendingDefect := st.defects
	if pendingDefect != nil && pendingDefect.commit != t.CommitSHA {
		pendingDefect = nil // a newer commit superseded what was reviewed
	}
	r.mu.Unlock()
	epoch := t.LeaseEpoch
	switch {
	case t.CommitSHA != "" && t.EvidenceFloorStatus == contract.FloorSatisfied:
		r.start("complete:"+t.TaskID, t.TaskID, kindComplete, epoch, func(jctx context.Context) { r.complete(jctx, t) })
	case t.CommitSHA != "" && pendingDefect == nil:
		r.start("review:"+t.TaskID, t.TaskID, kindReview, epoch, func(jctx context.Context) { r.review(jctx, t) })
	default:
		r.start("build:"+t.TaskID, t.TaskID, kindBuild, epoch, func(jctx context.Context) { r.build(jctx, t, pendingDefect) })
	}
}

// ---- stop ----------------------------------------------------------------------

// StopTask is the host side of `wolong stop`: it cancels every job of the task
// at (or before) leaseEpoch, kills every seat and verification process tree it
// holds, verifies none is left alive, and only then confirms to Core that this
// host stopped the task. It refuses to confirm while any process survives.
func (r *Runner) StopTask(ctx context.Context, taskID string, leaseEpoch int) error {
	r.mu.Lock()
	var jobs []*job
	for _, j := range r.jobs {
		if j.taskID == taskID && j.epoch <= leaseEpoch {
			jobs = append(jobs, j)
		}
	}
	var live []*seatRun
	for s := range r.seats {
		if s.taskID == taskID && s.epoch <= leaseEpoch {
			live = append(live, s)
		}
	}
	r.mu.Unlock()
	for _, j := range jobs {
		j.cancel()
	}
	for _, s := range live {
		sctx, cancel := context.WithTimeout(ctx, stopWait)
		_ = s.sess.Stop(sctx)
		cancel()
	}
	for _, j := range jobs {
		select {
		case <-j.done:
		case <-time.After(stopWait):
			return fmt.Errorf("runner: task %s seats did not finish stopping within %s", taskID, stopWait)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if pids := r.ActivePIDs(taskID); len(pids) > 0 {
		return fmt.Errorf("runner: task %s still has live processes %v; not confirming the stop", taskID, pids)
	}
	return r.cfg.Engine.ConfirmHostStopped(ctx, r.cfg.HostID, contract.StopConfirmation{TaskID: taskID, LeaseEpoch: leaseEpoch})
}

// ---- seats ---------------------------------------------------------------------

func (r *Runner) track(taskID string, epoch int, label string, sess harness.Session) func() {
	s := &seatRun{taskID: taskID, epoch: epoch, label: label, sess: sess}
	r.mu.Lock()
	r.seats[s] = struct{}{}
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.seats, s)
		r.mu.Unlock()
	}
}

// say writes one curated line to the task's tail under a seat.
func (r *Runner) say(taskID, seatID, kind, line string) {
	ctx, cancel := context.WithTimeout(context.Background(), ioTimeout)
	defer cancel()
	if err := r.cfg.Engine.RecordSeatActivity(ctx, taskID, seatID, kind, line); err != nil {
		r.logf("task %s seat %s: activity not recorded: %v", taskID, seatID, err)
	}
}

func (r *Runner) emitter(taskID, seatID string) func(kind, line string) {
	return func(kind, line string) { r.say(taskID, seatID, kind, line) }
}

// runSeat launches a seat, tracks its process, streams its curated output and
// returns its captured output once it ends. If ctx ends first the whole process
// tree is stopped before it returns, and ctx.Err() is the error.
func (r *Runner) runSeat(ctx context.Context, route Route, spec harness.SeatSpec, epoch int) (string, error) {
	spec.Model, spec.Thinking = route.Model, route.Thinking
	spec.Timeout = r.cfg.SeatTimeout
	spec.Env = map[string]string{
		"GIT_AUTHOR_NAME": "wolong " + spec.SeatID, "GIT_AUTHOR_EMAIL": "wolong@localhost",
		"GIT_COMMITTER_NAME": "wolong " + spec.SeatID, "GIT_COMMITTER_EMAIL": "wolong@localhost",
	}
	seat, err := r.cfg.Registry.Launch(ctx, route.DriverID, spec)
	if err != nil {
		return "", &launchError{err}
	}
	if seat.Session == nil {
		return "", &launchError{fmt.Errorf("driver %q started no process", route.DriverID)}
	}
	untrack := r.track(spec.TaskID, epoch, spec.SeatID, seat.Session)
	defer untrack()
	werr := follow(ctx, seat.Session, r.emitter(spec.TaskID, spec.SeatID))
	if ctx.Err() != nil {
		sctx, cancel := context.WithTimeout(context.Background(), stopWait)
		defer cancel()
		_ = seat.Session.Stop(sctx)
		return seat.Session.Output(), ctx.Err()
	}
	return seat.Session.Output(), werr
}

type launchError struct{ err error }

func (e *launchError) Error() string { return "launch: " + e.err.Error() }
func (e *launchError) Unwrap() error { return e.err }

func seatFamily(err error) string {
	var le *launchError
	switch {
	case errors.As(err, &le):
		return FamilySeatLaunch
	case errors.Is(err, proc.ErrTimeout):
		return FamilySeatTimeout
	}
	return FamilySeatError
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
