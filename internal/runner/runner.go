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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/proc"
	"github.com/duchoang/wolong/internal/redact"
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
	defaultInterval = 2 * time.Second
	// defaultSeatIdleTimeout kills a seat that produces zero output/activity for
	// this long (hung socket, deadlocked subprocess). Wall-clock SeatTimeout
	// defaults to 0 (unbounded) so long active tasks never get cut mid-work.
	defaultSeatIdleTimeout = 15 * time.Minute
	// defaultSeatWarnAfter emits a single soft seat_long_running alert/tail line
	// when a seat has been running this long without finishing (never kills it).
	defaultSeatWarnAfter = 30 * time.Minute
	// maxBuildFailures bounds how often one lease epoch's builder is retried
	// when its failures alternate between families (which the breaker, by
	// design, does not catch). The runner then escalates durably through Core:
	// the task is parked on a needs_decision and holds no compute.
	maxBuildFailures = 6
	stopWait         = 20 * time.Second
	ioTimeout        = 10 * time.Second
	// defaultSeatRetryMax is how many times a seat that failed for a transient
	// reason (it would not start, timed out, or crashed) is started again before the
	// task is parked as blocked.
	defaultSeatRetryMax = 3
	// maxSeatBackoff caps the wait between two attempts of a failing seat (unless
	// the configured base is already longer).
	maxSeatBackoff = 5 * time.Minute
	// blockedExcerptRunes bounds the error excerpt a blocked escalation carries.
	blockedExcerptRunes = 400
)

// Opt-in post-acceptance delivery modes of a project.
const (
	// DeliveryRebaseMerge rebases the accepted task branch onto the project's base
	// branch, verifies it again, and fast-forwards the base branch to it.
	DeliveryRebaseMerge = "rebase-merge"
	// DeliveryHook rebases and verifies like DeliveryRebaseMerge, then hands the
	// result to an operator-supplied command instead of moving the base branch.
	DeliveryHook = "hook"
)

// ProjectConfig is where one project's code lives on this host and how its work
// is verified. It is host-local configuration, never part of Core's ledger.
type ProjectConfig struct {
	// RepoPath is the project's source repository. It is never modified: task
	// worktrees are created from it.
	RepoPath string
	// BaseBranch is the ref task worktrees fork from and a task's changes are
	// measured against ("" : the repository's current HEAD).
	BaseBranch string
	// VerifyCmd is the verification command the runner itself runs in a task's
	// worktree ("" : Config.VerifyCmd).
	VerifyCmd string
	// DeliveryMode opts the project in to delivering an accepted task's commit
	// before the task is marked done: "" (the default) delivers nothing and the
	// task is completed exactly as before, DeliveryRebaseMerge or DeliveryHook. It
	// is never inherited from Config: delivery is chosen per project.
	DeliveryMode string
	// DeliveryHook is the shell command (sh -c, run in the task's worktree) of
	// DeliveryHook mode, and only of it. It sees WOLONG_TASK_ID, WOLONG_PROJECT_ID,
	// WOLONG_BRANCH, WOLONG_BASE_BRANCH, WOLONG_COMMIT and WOLONG_LEASE_EPOCH. A
	// restart can run it again for the same commit, so it must tolerate that.
	DeliveryHook string
	// ArtifactExcludes are path patterns of the project's build or tool artifacts
	// (see WorktreeManager.ArtifactExcludes): the runner never commits them for a
	// builder and never counts them as uncommitted work. Verification runs in a
	// detached checkout of the commit, so what it writes never reaches the
	// worktree in the first place.
	ArtifactExcludes []string
}

// Config configures a Runner.
type Config struct {
	// Core is the runner's whole view of Core: the in-process engine of a
	// single-host daemon (internal/runner/inproc) or an HTTPClient. It must be
	// bound to HostID.
	Core     CoreClient
	Registry *harness.Registry
	// HostID is the host this runner provides compute for.
	HostID string
	// Repo is the source repository the task worktrees of every project NOT named
	// in Projects are created from. It is never modified. Optional when Projects
	// is set.
	Repo string
	// BaseBranch is the base ref of Repo (see ProjectConfig.BaseBranch).
	BaseBranch string
	// Projects maps a project id to its own repository, base branch and
	// verification command, so one runner serves several independent projects at
	// once. A task of a project that is not listed here uses Repo and VerifyCmd;
	// without a Repo it is skipped (and said so in the log), never run in a
	// repository that is not its own.
	Projects map[string]ProjectConfig
	// WorkspaceRoot is the directory the task worktrees are created under
	// (<WorkspaceRoot>/<taskID>).
	WorkspaceRoot string
	// VerifyCmd is the verification command the runner itself runs in a task's
	// worktree; a non-zero exit is a failed cycle. Required with Repo, and the
	// default of every Projects entry that sets none.
	VerifyCmd string
	// DeliveryMode and DeliveryHook are the delivery settings of the default
	// repository (see ProjectConfig). Projects entries set their own.
	DeliveryMode string
	DeliveryHook string
	// ArtifactExcludes are the artifact patterns of the default repository (see
	// ProjectConfig). Projects entries set their own.
	ArtifactExcludes []string
	// UnrestrictedBuilders runs a builder seat with no path confinement at all:
	// it asks its harness for an empty authority (the full permissions of the
	// host user, inside the task's worktree as its working directory) instead of
	// a write scope only a harness that can enforce one may take. It is the
	// operator's explicit opt-in, and it widens only the builder: scouts,
	// verifiers and reviewers stay mechanically read-only.
	UnrestrictedBuilders bool
	// Interval paces the poll loop (0: 2s).
	Interval time.Duration
	// RemoteSeatTimeout bounds how long this host waits for the verdict of a
	// review seat another host runs (0: SeatTimeout plus a minute when SeatTimeout
	// is set, or unbounded when SeatTimeout is 0, relying on slot release and host
	// heartbeats). When it runs out the seat's slot is released and retried.
	RemoteSeatTimeout time.Duration
	// SeatTimeout is an optional hard wall-clock bound on one seat session
	// (0: unbounded; active seats may run as long as they keep producing output).
	SeatTimeout time.Duration
	// SeatIdleTimeout kills a seat that produces no output/activity for this long
	// (0: default 15 minutes; negative: disabled).
	SeatIdleTimeout time.Duration
	// SeatWarnAfter emits one soft seat_long_running notice/alert when a seat has
	// been running this long without finishing, without killing it (0: default 30
	// minutes; negative: disabled).
	SeatWarnAfter time.Duration
	// SeatRetryMax is how many times a seat that failed for a transient reason
	// (launch, timeout, crash) is retried, with exponential backoff, before the
	// task is parked as blocked (0: 3, negative: no retry).
	SeatRetryMax int
	// SeatRetryBase is the first backoff before such a retry; it doubles on every
	// further one (0: twice Interval).
	SeatRetryBase time.Duration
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
	// kindPlaced is a read-only seat of ANOTHER host's task that Core placed here.
	// It belongs to no lease this host holds, so the lease reconciler leaves it alone.
	kindPlaced jobKind = "placed"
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
	// seatFails counts the transient failures of each seat run since it last
	// succeeded, by retry key (see seatFailed).
	seatFails map[string]int
	// blocked is a blocked escalation the runner owes Core: set when a retry budget
	// ran out or a delivery could not be done, cleared once Core took it.
	blocked *pendingBlock
	// declined are the hosts that gave a review seat back without a verdict, by
	// review retry key: the next dispatch of that seat tries them last.
	declined map[string][]string
}

// pendingBlock is what a blocked escalation will say.
type pendingBlock struct{ summary, excerpt string }

// Runner is the execution loop of one host.
type Runner struct {
	cfg Config
	// wt is the manager of the default repository; with no default it only
	// carries the workspace root (Path).
	wt *WorktreeManager
	// projects are the resolved per-project managers, by project id.
	projects map[string]*project
	// fallback is the project of every id not in projects (nil: none).
	fallback *project
	// unconfigured remembers the project ids a "no repository" line was written for.
	unconfigured map[string]bool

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
	// claims are the (task, seat) pairs a dispatcher job of this runner is placing
	// or running itself, so the placed-seat poll never runs the same seat twice.
	claims map[string]bool
	// ran are the slots this runner already ran (slot id -> when), so a stale read
	// of the placed seats can never run one again.
	ran map[string]time.Time
	// held are the write leases this runner knows it holds (task id -> lease
	// epoch), the ones its heartbeat reports.
	held map[string]int
	// stopping are the tasks a stop is being carried out for.
	stopping map[string]bool

	logMu sync.Mutex
}

// New validates cfg and returns a Runner. It starts nothing.
func New(cfg Config) (*Runner, error) {
	hasDefault := strings.TrimSpace(cfg.Repo) != ""
	switch {
	case cfg.Core == nil || cfg.Registry == nil:
		return nil, errors.New("runner: a Core client and a harness registry are required")
	case cfg.HostID == "":
		return nil, errors.New("runner: a host id is required")
	case (!hasDefault && len(cfg.Projects) == 0) || strings.TrimSpace(cfg.WorkspaceRoot) == "":
		return nil, errors.New("runner: a source repository and a workspace root are required")
	case hasDefault && strings.TrimSpace(cfg.VerifyCmd) == "":
		return nil, errors.New("runner: a verification command is required (acceptance is never the seat's own claim)")
	case !hasDefault && cfg.BaseBranch != "":
		return nil, errors.New("runner: a base branch needs the default source repository it applies to")
	}
	if cfg.Interval <= 0 {
		cfg.Interval = defaultInterval
	}
	if cfg.SeatTimeout < 0 {
		cfg.SeatTimeout = 0
	}
	switch {
	case cfg.SeatIdleTimeout == 0:
		cfg.SeatIdleTimeout = defaultSeatIdleTimeout
	case cfg.SeatIdleTimeout < 0:
		cfg.SeatIdleTimeout = 0
	}
	switch {
	case cfg.SeatWarnAfter == 0:
		cfg.SeatWarnAfter = defaultSeatWarnAfter
	case cfg.SeatWarnAfter < 0:
		cfg.SeatWarnAfter = 0
	}
	switch {
	case cfg.SeatRetryMax == 0:
		cfg.SeatRetryMax = defaultSeatRetryMax
	case cfg.SeatRetryMax < 0:
		cfg.SeatRetryMax = 0
	}
	if cfg.SeatRetryBase <= 0 {
		cfg.SeatRetryBase = 2 * cfg.Interval
	}
	for _, pat := range cfg.ArtifactExcludes {
		if err := ValidArtifactExclude(pat); err != nil {
			return nil, fmt.Errorf("runner: %w", err)
		}
	}
	if hasDefault {
		if err := checkDelivery(cfg.DeliveryMode, cfg.DeliveryHook, cfg.BaseBranch); err != nil {
			return nil, fmt.Errorf("runner: the default repository: %w", err)
		}
	} else if cfg.DeliveryMode != "" || cfg.DeliveryHook != "" {
		return nil, errors.New("runner: a delivery mode needs the default source repository it applies to")
	}
	r := &Runner{
		cfg:          cfg,
		wt:           &WorktreeManager{Repo: cfg.Repo, Root: cfg.WorkspaceRoot, BaseBranch: cfg.BaseBranch, VerifyTimeout: cfg.VerifyTimeout, ArtifactExcludes: cfg.ArtifactExcludes},
		projects:     map[string]*project{},
		unconfigured: map[string]bool{},
		jobs:         map[string]*job{},
		seats:        map[*seatRun]struct{}{},
		state:        map[string]*taskState{},
		cool:         map[string]time.Time{},
		claims:       map[string]bool{},
		ran:          map[string]time.Time{},
		held:         map[string]int{},
		stopping:     map[string]bool{},
	}
	if hasDefault {
		r.fallback = &project{wt: r.wt, verifyCmd: cfg.VerifyCmd, deliveryMode: cfg.DeliveryMode, deliveryHook: cfg.DeliveryHook}
	}
	for id, pc := range cfg.Projects {
		verify := strings.TrimSpace(pc.VerifyCmd)
		if verify == "" {
			verify = cfg.VerifyCmd
		}
		switch {
		case strings.TrimSpace(id) == "":
			return nil, errors.New("runner: a project id must not be empty")
		case strings.TrimSpace(pc.RepoPath) == "":
			return nil, fmt.Errorf("runner: project %q needs a source repository", id)
		case strings.TrimSpace(verify) == "":
			return nil, fmt.Errorf("runner: project %q needs a verification command (acceptance is never the seat's own claim)", id)
		case strings.HasPrefix(pc.BaseBranch, "-"):
			return nil, fmt.Errorf("runner: project %q has an invalid base branch %q", id, pc.BaseBranch)
		}
		if err := checkDelivery(pc.DeliveryMode, pc.DeliveryHook, pc.BaseBranch); err != nil {
			return nil, fmt.Errorf("runner: project %q: %w", id, err)
		}
		for _, pat := range pc.ArtifactExcludes {
			if err := ValidArtifactExclude(pat); err != nil {
				return nil, fmt.Errorf("runner: project %q: %w", id, err)
			}
		}
		r.projects[id] = &project{
			wt:           &WorktreeManager{Repo: pc.RepoPath, Root: cfg.WorkspaceRoot, BaseBranch: pc.BaseBranch, VerifyTimeout: cfg.VerifyTimeout, ArtifactExcludes: pc.ArtifactExcludes},
			verifyCmd:    verify,
			deliveryMode: pc.DeliveryMode,
			deliveryHook: pc.DeliveryHook,
		}
	}
	r.life, r.stopLife = context.WithCancel(context.Background())
	return r, nil
}

// project is what the runner needs to work one project's tasks.
type project struct {
	wt        *WorktreeManager
	verifyCmd string
	// deliveryMode and deliveryHook are the opt-in delivery of an accepted commit.
	deliveryMode string
	deliveryHook string
}

// projectOf resolves a task's project: its own entry, else the default
// repository. ok is false when neither exists; the task is then left alone.
func (r *Runner) projectOf(projectID string) (*project, bool) {
	if p, ok := r.projects[projectID]; ok {
		return p, true
	}
	return r.fallback, r.fallback != nil
}

// skipUnconfigured logs, once per project id, that the runner has no repository
// for a project it was handed work of.
func (r *Runner) skipUnconfigured(projectID string) {
	r.mu.Lock()
	first := !r.unconfigured[projectID]
	r.unconfigured[projectID] = true
	r.mu.Unlock()
	if first {
		r.logf("project %q has no configured repository on this host (no --projects-file entry and no default --repo): its tasks are skipped", projectID)
	}
}

// builderAuthority is the authority a builder seat asks its harness for: the
// task's worktree as its write scope, or nothing at all when the operator opted
// into unrestricted builders.
func (r *Runner) builderAuthority(worktreePath string) harness.Authority {
	if r.cfg.UnrestrictedBuilders {
		return harness.Authority{}
	}
	return harness.Authority{WriteScope: []string{worktreePath}}
}

// Worktrees is the worktree manager of the default repository. Every project's
// worktrees live under the same root, so its Path is every task's workspace.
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

// ---- the poll ------------------------------------------------------------------

// Tick is one pass of the loop: reconcile what is running against what Core says
// is runnable, then start whatever the next step of each task needs. It never
// blocks on a seat.
func (r *Runner) Tick(ctx context.Context) error {
	if err := r.reclaimOrphans(ctx); err != nil {
		return err
	}
	tasks, err := r.cfg.Core.ListRunnableTasks(ctx)
	if err != nil {
		return err
	}
	writes := map[string]contract.RunnableTask{}
	r.mu.Lock()
	for _, t := range tasks {
		if t.Kind == contract.RunnableWrite {
			writes[t.TaskID] = t
			r.held[t.TaskID] = t.LeaseEpoch
		}
	}
	r.mu.Unlock()
	// A seat of a task that is no longer runnable here (stop requested, paused,
	// frozen by a partition, archived) or whose lease epoch moved on is cancelled
	// at once: its process tree is killed, and nothing it still writes is accepted.
	r.mu.Lock()
	var stale []*job
	for _, j := range r.jobs {
		if j.kind == kindScout || j.kind == kindPlaced {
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
		if _, ok := r.projectOf(t.ProjectID); !ok {
			r.skipUnconfigured(t.ProjectID)
			continue
		}
		switch t.Kind {
		case contract.RunnableScout:
			r.startScout(t)
		case contract.RunnableWrite:
			r.drive(ctx, t)
		}
	}
	return r.pickPlaced(ctx)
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
	n, err := r.cfg.Core.ReleaseReadOnlySlots(ctx)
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
	r.cooldownFor(key, 3*r.cfg.Interval) // never shortens a longer wait, a seat's retry backoff included
}

// cooldownFor holds the key off for d (never shortening a longer wait).
func (r *Runner) cooldownFor(key string, d time.Duration) {
	r.mu.Lock()
	if until := time.Now().Add(d); until.After(r.cool[key]) {
		r.cool[key] = until
	}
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
		if j.taskID == taskID && j.kind != kindScout && j.kind != kindPlaced {
			return true
		}
	}
	return false
}

func (r *Runner) stateOf(taskID string, epoch int) *taskState {
	st := r.state[taskID]
	if st == nil || st.epoch != epoch {
		st = &taskState{epoch: epoch, reviews: map[string]map[string]contract.ReviewVerdict{}, seatFails: map[string]int{}, declined: map[string][]string{}}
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
	owed := st.blocked != nil
	r.mu.Unlock()
	epoch := t.LeaseEpoch
	switch {
	case owed:
		// Core still has to be told this task is blocked: nothing else runs for it.
		r.start("block:"+t.TaskID, t.TaskID, kindBuild, epoch, func(context.Context) { r.flushBlocked(t) })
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
	if err := r.cfg.Core.ConfirmHostStopped(ctx, contract.StopConfirmation{TaskID: taskID, LeaseEpoch: leaseEpoch}); err != nil {
		return err
	}
	r.mu.Lock()
	if r.held[taskID] <= leaseEpoch {
		delete(r.held, taskID) // the lease is ended: it is no longer one this host reports
	}
	r.mu.Unlock()
	return nil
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

// say writes one curated line to the task's tail under a seat. The line is
// masked of credentials before it leaves the host: a seat's output, an error a
// command printed, anything that ends up in a line may carry one.
func (r *Runner) say(taskID, seatID, kind, line string) {
	line = redact.Secrets(line)
	ctx, cancel := context.WithTimeout(context.Background(), ioTimeout)
	defer cancel()
	if err := r.cfg.Core.RecordSeatActivity(ctx, taskID, seatID, kind, line); err != nil {
		r.logf("task %s seat %s: activity not recorded: %v", taskID, seatID, err)
	}
}

func (r *Runner) emitter(taskID, seatID string) func(kind, line string) {
	return func(kind, line string) { r.say(taskID, seatID, kind, line) }
}

// runSeat launches a seat, tracks its process, streams its curated output and
// returns its captured output once it ends. If ctx ends first the whole process
// tree is stopped before it returns, and ctx.Err() is the error. What the seat
// consumed is reported to Core once its session has ended (best effort: see
// reportSeatUsage).
func (r *Runner) runSeat(ctx context.Context, route Route, spec harness.SeatSpec, epoch int) (string, error) {
	spec.Model, spec.Thinking = route.Model, route.Thinking
	if r.cfg.SeatTimeout > 0 && (spec.Timeout <= 0 || spec.Timeout > r.cfg.SeatTimeout) {
		spec.Timeout = r.cfg.SeatTimeout // a caller may only shorten this host's cap
	}
	if r.cfg.SeatIdleTimeout > 0 && (spec.IdleTimeout <= 0 || spec.IdleTimeout > r.cfg.SeatIdleTimeout) {
		spec.IdleTimeout = r.cfg.SeatIdleTimeout
	}
	spec.Env = map[string]string{
		"GIT_AUTHOR_NAME": "wolong " + spec.SeatID, "GIT_AUTHOR_EMAIL": "wolong@localhost",
		"GIT_COMMITTER_NAME": "wolong " + spec.SeatID, "GIT_COMMITTER_EMAIL": "wolong@localhost",
	}
	started := time.Now()
	seat, err := r.cfg.Registry.Launch(ctx, route.DriverID, spec)
	if err != nil {
		return "", &launchError{err}
	}
	if seat.Session == nil {
		return "", &launchError{fmt.Errorf("driver %q started no process", route.DriverID)}
	}
	untrack := r.track(spec.TaskID, epoch, spec.SeatID, seat.Session)
	defer untrack()
	if r.cfg.SeatWarnAfter > 0 {
		warnAfter := r.cfg.SeatWarnAfter
		wt := time.AfterFunc(warnAfter, func() {
			r.say(spec.TaskID, spec.SeatID, "long_running",
				fmt.Sprintf("seat %s (%s) has been running for %s without finishing (still running; not killed — inspect with `wolong tail` or stop with `wolong stop`)",
					spec.SeatID, spec.Role, warnAfter))
		})
		defer wt.Stop()
	}
	// Deferred, so it runs once the session has ended on every path out (it is
	// stopped below when ctx ended first) and before the seat is untracked.
	defer r.reportSeatUsage(spec, route, epoch, seat.Session, started)
	werr := follow(ctx, seat.Session, r.emitter(spec.TaskID, spec.SeatID))
	if ctx.Err() != nil {
		sctx, cancel := context.WithTimeout(context.Background(), stopWait)
		defer cancel()
		_ = seat.Session.Stop(sctx)
		return seat.Session.Output(), ctx.Err()
	}
	return seat.Session.Output(), werr
}

// reportSeatUsage tells Core what one finished seat run consumed. A session that
// can say (harness.UsageReporter) yields a "reported" figure, anything else an
// "unavailable" one with no figures at all, the run's wall-clock duration
// included: an absent figure is never a zero, and a run nobody could measure
// adds nothing to a total.
// Usage is a fact about work already done, so it is reported even when the seat
// was stopped. It is best effort: a failure is logged and never fails or delays
// the task, and the dedup key is the identity of this run, so a repeat of the
// same report is recorded once.
func (r *Runner) reportSeatUsage(spec harness.SeatSpec, route Route, epoch int, sess harness.Session, started time.Time) {
	req := contract.RecordSeatUsageRequest{
		TaskID: spec.TaskID, LeaseEpoch: epoch, SeatID: spec.SeatID, Role: spec.Role, DriverID: route.DriverID, Model: route.modelLabel(),
		DedupKey:    seatUsageKey(r.cfg.HostID, spec.TaskID, spec.SeatID, epoch, sess.PID(), started),
		UsageSource: contract.UsageUnavailable,
	}
	if ur, ok := sess.(harness.UsageReporter); ok {
		if u := ur.Usage(); u.Reported {
			req.UsageSource = contract.UsageReported
			req.DurationMS = max(time.Since(started).Milliseconds(), 0)
			req.InputTokens, req.OutputTokens = max(u.InputTokens, 0), max(u.OutputTokens, 0)
			req.CacheReadTokens, req.CacheWriteTokens = max(u.CacheReadTokens, 0), max(u.CacheWriteTokens, 0)
			if c := u.CostUSD; c != nil && !math.IsNaN(*c) && !math.IsInf(*c, 0) && *c >= 0 {
				cost := *c
				req.CostUSD = &cost
			}
			if m := strings.TrimSpace(u.Model); m != "" {
				req.Model = m // what the harness says it ran outranks what was asked for
			}
		}
	}
	c, cancel := context.WithTimeout(context.Background(), ioTimeout)
	defer cancel()
	if _, err := r.cfg.Core.RecordSeatUsage(c, req); err != nil {
		r.logf("task %s seat %s: usage not recorded: %v", spec.TaskID, spec.SeatID, err)
	}
}

// seatUsageKey is the identity of one seat run: the same run always has the same
// key, two runs of one seat (another cycle, another commit) never share one. It is
// hashed so it stays within Core's bound however long the ids are.
func seatUsageKey(host, task, seat string, epoch, pid int, started time.Time) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%d\x00%d", host, task, seat, epoch, pid, started.UnixNano())))
	return "seat:" + hex.EncodeToString(sum[:])
}

type launchError struct{ err error }

func (e *launchError) Error() string { return "launch: " + e.err.Error() }
func (e *launchError) Unwrap() error { return e.err }

// ---- transient seat failures ---------------------------------------------------

// seatBackoff is the wait before the attempt-th retry (1-based) of a failing
// seat: SeatRetryBase, doubled every time, capped.
func (r *Runner) seatBackoff(attempt int) time.Duration {
	base := r.cfg.SeatRetryBase
	limit := max(maxSeatBackoff, base)
	d := base
	for i := 1; i < attempt && d < limit; i++ {
		d *= 2
	}
	return min(d, limit)
}

// seatFailed accounts one transient failure of a seat (it would not start, timed
// out, crashed, or its remote verdict never came): not a defect in the work, so it
// never counts as a failed cycle and never records a review verdict. While the
// retry budget lasts the task is held off for an exponentially growing backoff and
// the seat is started again; once it is spent the task is queued to be parked as
// blocked (see flushBlocked), with a concise excerpt of what went wrong. retryKey
// names the seat run being retried.
func (r *Runner) seatFailed(t contract.RunnableTask, retryKey, seatID, family, excerpt string) {
	r.mu.Lock()
	st := r.stateOf(t.TaskID, t.LeaseEpoch)
	st.seatFails[retryKey]++
	n := st.seatFails[retryKey]
	r.mu.Unlock()
	if n <= r.cfg.SeatRetryMax {
		wait := r.seatBackoff(n)
		r.say(t.TaskID, seatID, "seat_retry", fmt.Sprintf("%s: %s: retry %d of %d in %s", family, clip(excerpt, 160), n, r.cfg.SeatRetryMax, wait))
		r.cooldownFor("task:"+t.TaskID, wait)
		return
	}
	r.say(t.TaskID, seatID, "seat_failed", fmt.Sprintf("%s: %s: no retry left (%d attempts)", family, clip(excerpt, 160), n))
	r.markBlocked(t, fmt.Sprintf("seat %s kept failing (%s) after %d attempts", seatID, family, n), excerpt)
}

// seatSucceeded forgets the failures of a seat run that has now worked.
func (r *Runner) seatSucceeded(t contract.RunnableTask, retryKey string) {
	r.mu.Lock()
	delete(r.stateOf(t.TaskID, t.LeaseEpoch).seatFails, retryKey)
	r.mu.Unlock()
}

// markBlocked records that the task must be parked as blocked; the first reason
// of a lease epoch wins. flushBlocked sends it.
func (r *Runner) markBlocked(t contract.RunnableTask, summary, excerpt string) {
	r.mu.Lock()
	if st := r.stateOf(t.TaskID, t.LeaseEpoch); st.blocked == nil {
		st.blocked = &pendingBlock{summary: summary, excerpt: boundExcerpt(excerpt)}
	}
	r.mu.Unlock()
}

// flushBlocked parks the task as blocked if a reason was queued: a blocked
// escalation (never a needs_decision), carrying the excerpt a human decides on.
// A refusal because this runner no longer holds the task drops it; any other
// failure keeps it queued, and the next poll sends it again before anything else
// runs for the task.
func (r *Runner) flushBlocked(t contract.RunnableTask) {
	r.mu.Lock()
	pb := r.stateOf(t.TaskID, t.LeaseEpoch).blocked
	r.mu.Unlock()
	if pb == nil {
		return
	}
	c, cancel := bg()
	defer cancel()
	id, err := r.cfg.Core.EscalateBlocked(c, contract.EscalateBlockedRequest{TaskID: t.TaskID, LeaseEpoch: t.LeaseEpoch, Summary: pb.summary, ErrorExcerpt: pb.excerpt})
	if err != nil {
		if fenced(err) {
			r.mu.Lock()
			r.stateOf(t.TaskID, t.LeaseEpoch).blocked = nil
			r.mu.Unlock()
		}
		r.abortOrCool(err, "blocked escalation of "+t.TaskID, "task:"+t.TaskID)
		return
	}
	r.mu.Lock()
	st := r.stateOf(t.TaskID, t.LeaseEpoch)
	st.blocked, st.seatFails = nil, map[string]int{}
	r.mu.Unlock()
	r.say(t.TaskID, contract.LeadSeatID, "blocked", fmt.Sprintf("%s: task parked, decision %s needs a ruling", clip(pb.summary, 160), id))
}

var ansiSequence = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?`)

// boundExcerpt makes text safe to send to Core as the evidence of a blocked
// task: terminal escapes and control characters gone, credentials masked, one
// line, at most blockedExcerptRunes runes.
func boundExcerpt(s string) string {
	s = ansiSequence.ReplaceAllString(strings.ToValidUTF8(s, "�"), "")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = redact.Secrets(s)
	return clip(s, blockedExcerptRunes)
}

// seatErrorExcerpt is the concise reason a seat failed: the error, then the last
// lines of what the seat printed (a crashing harness says why there).
func seatErrorExcerpt(err error, out string) string {
	var parts []string
	if err != nil {
		parts = append(parts, clip(err.Error(), 200))
	}
	var tail []string
	lines := strings.Split(out, "\n")
	for i := len(lines) - 1; i >= 0 && len(tail) < 3; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			tail = append([]string{clip(l, 120)}, tail...)
		}
	}
	if len(tail) > 0 {
		parts = append(parts, "output: "+strings.Join(tail, " / "))
	}
	if len(parts) == 0 {
		return "the seat failed without saying why"
	}
	return boundExcerpt(strings.Join(parts, " | "))
}

// checkDelivery validates one project's delivery settings.
func checkDelivery(mode, hook, baseBranch string) error {
	switch mode {
	case "":
		if strings.TrimSpace(hook) != "" {
			return errors.New("a delivery hook needs delivery mode \"hook\"")
		}
	case DeliveryRebaseMerge:
		if strings.TrimSpace(hook) != "" {
			return errors.New("a delivery hook applies to delivery mode \"hook\" only")
		}
		if strings.TrimSpace(baseBranch) == "" {
			return errors.New("delivery mode \"rebase-merge\" needs a base branch: it moves that branch")
		}
	case DeliveryHook:
		if strings.TrimSpace(hook) == "" {
			return errors.New("delivery mode \"hook\" needs a delivery hook command")
		}
	default:
		return fmt.Errorf("unknown delivery mode %q (want \"\", %q or %q)", mode, DeliveryRebaseMerge, DeliveryHook)
	}
	return nil
}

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
