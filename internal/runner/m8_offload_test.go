package runner

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/api"
	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/runner/inproc"
)

// Milestone 8: independent read-only seats run on ANOTHER host. host_local is the
// rig's runner and the home of every write task; the remote host is a second
// runner on the same ledger with its own workspace and its own read-only driver.

// apiFor serves the ledger of g over the host API with one credential per host.
func (g *rig) apiFor(hostTokens map[string][]string) *httptest.Server {
	g.t.Helper()
	srv, err := api.NewServer(api.Config{
		Store: g.env.St, Engine: g.env.E, Harnesses: g.env.Reg,
		Tokens: map[string]string{"operator-token": coretest.Alice}, HostTokens: hostTokens,
	})
	if err != nil {
		g.t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	g.t.Cleanup(func() { ts.Close(); srv.Close() })
	return ts
}

// remoteHost is a second host of the rig's ledger.
type remoteHost struct {
	id    string
	r     *Runner
	drv   *fixtureDriver
	root  string
	probe string
	log   *syncBuf
}

// addRemote registers host id as an operator would and brings it online with the
// first heartbeat of its runner, which advertises what its own harness can
// enforce. repo is the source repository the host reads (the rig's own, shared,
// when ""); httpHost reaches Core over HTTP with a host token instead of in-process.
func (g *rig) addRemote(id string, httpHost bool, repo string, mut ...func(*Config)) *remoteHost {
	g.t.Helper()
	if repo == "" {
		repo = g.repo
	}
	h := &remoteHost{id: id, root: filepath.Join(g.t.TempDir(), "workspaces"), probe: filepath.Join(g.t.TempDir(), "probe"), log: &syncBuf{}}
	h.drv = &fixtureDriver{
		id: "claude-code", env: map[string]string{"FIXTURE_PROBE": h.probe},
		caps: harness.NewCapabilitySet(harness.CapEnforceReadOnly, harness.CapEnforceToolAllowlist, harness.CapSessionResume),
		args: func(harness.SeatSpec) []string { return []string{"-p", "--output-format", "text"} },
	}
	if err := g.env.E.RegisterRemoteHost(context.Background(), g.alice(), contract.RegisterHostRequest{HostID: id, Label: id, QuotaLimit: 4, OpenTasksLimit: 8}); err != nil {
		g.t.Fatal(err)
	}
	var client CoreClient = inproc.New(g.env.E, id)
	if httpHost {
		ts := g.apiFor(map[string][]string{"token-of-" + id: {id}})
		c, err := NewHTTPClient(ts.URL, id, "token-of-"+id)
		if err != nil {
			g.t.Fatal(err)
		}
		client = c
	}
	cfg := Config{
		Core: client, Registry: registryOf(g.t, h.drv), HostID: id, Repo: repo, WorkspaceRoot: h.root,
		VerifyCmd: "true", Interval: 10 * time.Millisecond, SeatTimeout: time.Minute, Log: h.log,
	}
	for _, m := range mut {
		m(&cfg)
	}
	r, err := New(cfg)
	if err != nil {
		g.t.Fatal(err)
	}
	h.r = r
	// the first heartbeat is what makes a registered host placeable
	if err := r.Beat(context.Background()); err != nil {
		g.t.Fatalf("first heartbeat of %s: %v", id, err)
	}
	if got := g.str(`SELECT status FROM hosts WHERE host_id=?`, id); got != "online" {
		g.t.Fatalf("host %s is %q after its first heartbeat", id, got)
	}
	g.t.Cleanup(func() {
		r.Close()
		if g.t.Failed() {
			g.t.Logf("%s runner log:\n%s", id, h.log.String())
		}
	})
	return h
}

// run starts the host's own poll loop; it stops with the test.
func (h *remoteHost) run(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); h.r.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

func (h *remoteHost) probes(t *testing.T) []string {
	t.Helper()
	raw, _ := os.ReadFile(h.probe)
	return strings.Fields(strings.ReplaceAll(strings.TrimSpace(string(raw)), "\n", " \n "))
}

func probeLines(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// seqOf is the ledger sequence of the first event of a kind on a task whose
// summary contains needle.
func (g *rig) seqOf(task, kind, needle string) int {
	g.t.Helper()
	return g.count(`SELECT COALESCE((SELECT seq FROM events WHERE task_id=? AND kind=? AND summary LIKE ? ORDER BY seq LIMIT 1), 0)`, task, kind, "%"+needle+"%")
}

func offloadedVerifierLoop(t *testing.T, httpHost bool) {
	g := newRig(t)
	g.rule("risky", "danger*", "builder_verifier")
	b := g.addRemote("host_z", httpHost, "")
	b.run(t)
	task := g.task("M8-1", "danger zone change")

	g.step(func() bool { return g.status(task) == "done" })

	// the verifier was placed on the OTHER host and ran there, not on the home host
	if got := g.str(`SELECT host_id FROM seat_slots WHERE task_id=? AND seat_id='verifier-1'`, task); got != "host_z" {
		t.Fatalf("the verifier was placed on %q, want host_z", got)
	}
	if n := len(g.checker.launched()); n != 0 {
		t.Fatalf("the home host ran %d read-only seats itself", n)
	}
	ls := b.drv.launched()
	if len(ls) != 1 || ls[0].SeatID != "verifier-1" || ls[0].Role != RoleVerifier || !ls[0].Authority.ReadOnly || len(ls[0].Authority.WriteScope) != 0 {
		t.Fatalf("host_z launches: %+v", ls)
	}
	if got := g.str(`SELECT host_id FROM seat_slots WHERE task_id=? AND seat_id='lead'`, task); got != "host_local" {
		t.Fatalf("the write seat was on %q: write locality broke", got)
	}

	// it read exactly the commit it was pinned to, in a detached checkout under _snapshots/<slot>
	commit := runGit(t, filepath.Join(g.root, task), "rev-parse", "HEAD")
	slot := g.str(`SELECT slot_id FROM seat_slots WHERE task_id=? AND seat_id='verifier-1'`, task)
	if want := filepath.Join(b.root, "_snapshots", slot); ls[0].Workdir != want {
		t.Fatalf("the verifier ran in %q, want %q", ls[0].Workdir, want)
	}
	if got := g.str(`SELECT snapshot_ref FROM seat_slots WHERE slot_id=?`, slot); got != commit {
		t.Fatalf("the slot is pinned to %s, the builder's commit is %s", got, commit)
	}
	probes := probeLines(t, b.probe)
	if len(probes) != 1 || !strings.Contains(probes[0], "head="+commit) || !strings.Contains(probes[0], "danger.txt") {
		t.Fatalf("the verifier did not run at the pinned commit with its content: %v", probes)
	}
	if !strings.HasSuffix(probes[0], "wolong_env=") {
		t.Fatalf("control-plane variables leaked into the seat: %v", probes)
	}
	// the source repository's HEAD is not what was read: it has no danger.txt
	if _, err := os.Stat(filepath.Join(g.repo, "danger.txt")); err == nil {
		t.Fatal("the builder's file reached the source checkout")
	}
	// the verdict is recorded BEFORE the slot is released (Core refuses it after), and the checkout is gone
	rec, rel := g.seqOf(task, "seat.review_recorded", ""), g.seqOf(task, "seat.released", slot)
	if rec == 0 || rel == 0 || rec > rel {
		t.Fatalf("verdict recorded at seq %d, slot released at seq %d", rec, rel)
	}
	if got := g.str(`SELECT seat_id || '|' || driver_id || '|' || verdict FROM task_reviews WHERE task_id=?`, task); got != "verifier-1|claude-code|clean" {
		t.Fatalf("review row = %q", got)
	}
	if _, err := os.Stat(filepath.Join(b.root, "_snapshots", slot)); err == nil {
		t.Fatal("the snapshot checkout outlived the seat")
	}
	if out := runGit(t, g.repo, "worktree", "list", "--porcelain"); strings.Contains(out, "_snapshots") {
		t.Fatalf("a snapshot is still registered:\n%s", out)
	}
	// the tail of the seat is written by the host that ran it
	if got := g.events(task, "seat.activity.verdict"); len(got) == 0 {
		t.Fatalf("no verdict line on the tail: %v", g.events(task, "seat.activity."))
	}
}

// (c) a verifier placed on host_z is picked up from its placed seats, run against
// the pinned snapshot, its verdict recorded before the slot is released, and the
// home host's task completes.
func TestVerifierIsOffloadedToAnotherHostInProcess(t *testing.T) { offloadedVerifierLoop(t, false) }

// ... the same with host_z speaking to Core only over HTTP with a host token.
func TestVerifierIsOffloadedToAnotherHostOverHTTP(t *testing.T) { offloadedVerifierLoop(t, true) }

// A Team of Reviewers is spread over the other host as well, and every seat of it
// is pinned to the commit.
func TestTeamOfReviewersIsOffloaded(t *testing.T) {
	g := newRig(t)
	g.rule("big", "danger*", "team_of_reviewers")
	b := g.addRemote("host_z", false, "")
	b.run(t)
	task := g.task("M8-2", "danger zone change")

	g.step(func() bool { return g.status(task) == "done" })

	n := g.count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND host_id='host_z' AND read_only=1`, task)
	if n < 2 {
		t.Fatalf("only %d reviewer(s) ran on host_z", n)
	}
	for _, l := range b.drv.launched() {
		if l.Role != RoleReviewer || !l.Authority.ReadOnly {
			t.Fatalf("host_z launch: %+v", l)
		}
	}
	if got := g.count(`SELECT COUNT(*) FROM seat_slots WHERE state='active'`); got != 1 && got != 0 {
		t.Fatalf("%d slots are still active", got)
	}
}

// (d) a host that is registered but not online is no place for a seat: the review
// falls back to the home host, exactly as in a single-host setup.
func TestReviewFallsBackToTheHomeHostWhenNoOtherHostIsOnline(t *testing.T) {
	g := newRig(t)
	g.rule("risky", "danger*", "builder_verifier")
	// registered, never heartbeated: partitioned, not placeable
	if err := g.env.E.RegisterRemoteHost(context.Background(), g.alice(), contract.RegisterHostRequest{HostID: "host_z", Label: "z", QuotaLimit: 4, OpenTasksLimit: 8}); err != nil {
		t.Fatal(err)
	}
	task := g.task("M8-3", "danger zone change")

	g.step(func() bool { return g.status(task) == "done" })

	if got := g.str(`SELECT host_id FROM seat_slots WHERE task_id=? AND seat_id='verifier-1'`, task); got != "host_local" {
		t.Fatalf("verifier placed on %q", got)
	}
	if len(g.checker.launched()) != 1 {
		t.Fatalf("the home host ran %d verifiers", len(g.checker.launched()))
	}
	if got := g.events(task, "seat.activity.placed_elsewhere"); len(got) != 0 {
		t.Fatalf("placed_elsewhere is gone, yet: %v", got)
	}
}

// The dispatch carries what the other host needs: who the seat is, how to route
// it, where it sits in a team, which lease and which base.
func TestDispatchCarriesTheMetadataAndPrefersAnotherHost(t *testing.T) {
	g := newRig(t)
	g.rule("risky", "danger*", "builder_verifier")
	b := g.addRemote("host_z", false, "")
	// not running: the seat stays placed so its metadata can be read back
	task := g.task("M8-4", "danger zone change")
	var seat contract.PlacedSeat
	for i := 0; i < 400 && seat.SlotID == ""; i++ {
		_ = g.r.Tick(context.Background())
		seats, err := inproc.New(g.env.E, "host_z").ListPlacedSeats(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(seats) > 0 {
			seat = seats[0]
		}
		time.Sleep(20 * time.Millisecond)
	}
	if seat.SlotID == "" {
		t.Fatalf("no seat was placed on host_z\nlog:\n%s", g.log.String())
	}
	commit := runGit(t, filepath.Join(g.root, task), "rev-parse", "HEAD")
	base := runGit(t, g.repo, "rev-parse", "HEAD")
	if seat.SeatID != "verifier-1" || seat.Role != RoleVerifier || seat.DriverID != "claude-code" || seat.SnapshotRef != commit ||
		seat.LeaseEpoch != 1 || seat.ReviewIndex != 1 || seat.ReviewTotal != 1 || seat.BaseCommit != base || seat.HomeHostID != "host_local" {
		t.Fatalf("placed seat: %+v (commit %s base %s)", seat, commit, base)
	}
	if seat.Branch != "wolong/"+task || len(seat.ChangedFiles) != 1 || seat.ChangedFiles[0] != "danger.txt" {
		t.Fatalf("what the seat reviews: branch %q files %v", seat.Branch, seat.ChangedFiles)
	}
	_ = b
}

// A review the other host never delivers does not hold the evidence floor for
// ever: the wait ends, the slot is released and the review is asked for again.
func TestRemoteReviewTimeoutReleasesTheSeatAndAsksAgain(t *testing.T) {
	g := newRig(t, func(c *Config) { c.RemoteSeatTimeout = 300 * time.Millisecond })
	g.rule("risky", "danger*", "builder_verifier")
	g.addRemote("host_z", false, "") // online, but its runner never polls: the seat is never run
	task := g.task("M8-5", "danger zone change")

	g.step(func() bool {
		return len(g.events(task, "seat.activity.review_timeout")) > 0 && g.count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND seat_id='verifier-1'`, task) >= 2
	})

	if n := g.count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND seat_id='verifier-1' AND state='released'`, task); n < 1 {
		t.Fatal("the unanswered seat was not released")
	}
	if got := g.status(task); got == "done" {
		t.Fatal("a task was accepted without a review")
	}
}

// Fail closed: a host that cannot read the pinned commit never says "clean", and
// never calls the commit defective either (nobody read it): it records NO verdict,
// says why on the task's tail, releases the seat and runs nothing. The home host,
// which sees no verdict arrive, parks the task as blocked once its retries are spent.
func TestSeatOnAHostWithoutTheCommitFailsClosed(t *testing.T) {
	g := newRig(t, func(c *Config) { c.RemoteSeatTimeout = 300 * time.Millisecond; c.SeatRetryMax = -1 })
	g.rule("risky", "danger*", "builder_verifier")
	other := newRepo(t) // a repository that does not have the builder's commit
	b := g.addRemote("host_z", false, other)
	b.run(t)
	task := g.task("M8-6", "danger zone change")

	g.step(func() bool { return g.status(task) == "parked_blocked" })

	if got := g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=?`, task); got != 0 {
		t.Fatalf("%d verdict(s) recorded: a seat that read nothing says nothing about the change", got)
	}
	if got := strings.Join(g.events(task, "seat.activity.seat_error"), "\n"); !strings.Contains(got, "could not run the review") {
		t.Fatalf("the tail does not say why the seat did not run: %q", got)
	}
	if n := len(b.drv.launched()); n != 0 {
		t.Fatalf("the seat was launched %d times with nothing to read", n)
	}
	if got := g.count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND seat_id='verifier-1' AND state='active'`, task); got != 0 {
		t.Fatalf("the unrunnable seat still holds %d slot(s)", got)
	}
}

// The home host does not wait out the seat's timeout for a seat the other host
// has already given up: a host that cannot run the seat (it lacks the commit)
// releases the slot at once without a verdict, the slot's disappearance is what
// the home host sees, and the retry/blocked escalation follows in seconds. The
// rig's remote timeout is left at its default (SeatTimeout + a minute), so only
// noticing the release can reach parked_blocked within the test's own limit.
func TestRemoteSlotReleaseWithoutVerdictIsNoticedWithoutWaitingForTheTimeout(t *testing.T) {
	g := newRig(t, func(c *Config) { c.SeatRetryMax = -1 })
	if g.r.cfg.RemoteSeatTimeout > 0 {
		t.Fatalf("fixture: the remote seat timeout is %s, this test relies on the long default", g.r.cfg.RemoteSeatTimeout)
	}
	g.rule("risky", "danger*", "builder_verifier")
	b := g.addRemote("host_z", false, newRepo(t)) // a repository that does not have the builder's commit
	b.run(t)
	started := time.Now()
	task := g.task("M9-F1", "danger zone change")

	g.step(func() bool { return g.status(task) == "parked_blocked" })

	if took, limit := time.Since(started), 30*time.Second; took > limit {
		t.Fatalf("parked after %s: the home host waited for the seat's timeout (> %s)", took, limit)
	}
	if got := strings.Join(g.events(task, "seat.activity.review_timeout"), "\n"); got != "" {
		t.Fatalf("the home host timed out instead of noticing the release: %q", got)
	}
	if got := strings.Join(g.events(task, "seat.activity.review_released"), "\n"); got == "" {
		t.Fatal("the tail does not say the seat was released without a verdict")
	}
	if got := g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=?`, task); got != 0 {
		t.Fatalf("%d verdict(s) recorded for a seat that read nothing", got)
	}
	if n := len(b.drv.launched()); n != 0 {
		t.Fatalf("the seat was launched %d times with nothing to read", n)
	}
}

// A scout the home runner dispatches is placed on another host; that host runs it
// against the pinned snapshot and records what it found (a funnel result of the
// scout seat) before releasing the seat.
func TestScoutIsOffloadedAndItsFindingsAreRecordedByTheHostThatRanIt(t *testing.T) {
	g := newRig(t)
	// host_a sorts before host_local: with both idle Core places the scout there
	b := g.addRemote("host_a", false, "")
	b.drv.set("FIXTURE_SCOUT_SAY", "ASSUMPTION: the endpoint stays under /v1")
	task, _ := g.gatedTask("M8-7")
	head := runGit(t, g.repo, "rev-parse", "HEAD")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for g.count(`SELECT COUNT(*) FROM task_assumptions WHERE task_id=?`, task) == 0 || g.count(`SELECT COUNT(*) FROM seat_slots WHERE state='active'`) != 0 {
		// the home runner dispatches; the other host's runner is stepped only after, so it can only pick the seat up
		if err := g.r.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if err := b.r.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		_ = g.r.WaitIdle(ctx)
		_ = b.r.WaitIdle(ctx)
		if ctx.Err() != nil {
			t.Fatalf("never finished\nhome log:\n%s\nhost_a log:\n%s", g.log.String(), b.log.String())
		}
		time.Sleep(20 * time.Millisecond)
	}

	if got := g.str(`SELECT host_id FROM seat_slots WHERE task_id=? AND seat_id='scout'`, task); got != "host_a" {
		t.Fatalf("the scout ran on %q", got)
	}
	if n := len(g.checker.launched()); n != 0 {
		t.Fatalf("the home host ran the scout itself (%d launches)", n)
	}
	slot := g.str(`SELECT slot_id FROM seat_slots WHERE task_id=? AND seat_id='scout'`, task)
	if ls := b.drv.launched(); len(ls) != 1 || ls[0].Workdir != filepath.Join(b.root, "_snapshots", slot) || ls[0].Role != RoleScout || !ls[0].Authority.ReadOnly {
		t.Fatalf("host_a launches: %+v", ls)
	}
	if probes := probeLines(t, b.probe); len(probes) != 1 || !strings.Contains(probes[0], "head="+head) {
		t.Fatalf("the scout did not read the pinned commit %s: %v", head, probes)
	}
	if got := g.assumptions(task); len(got) != 1 || !strings.HasPrefix(got[0], "the endpoint stays under /v1") {
		t.Fatalf("assumptions = %v", got)
	}
	rec, rel := g.seqOf(task, "assumption.recorded", ""), g.seqOf(task, "seat.released", slot)
	if rec == 0 || rel == 0 || rec > rel {
		t.Fatalf("assumption recorded at seq %d, slot released at seq %d", rec, rel)
	}
	if _, err := os.Stat(filepath.Join(b.root, "_snapshots", slot)); err == nil {
		t.Fatal("the snapshot checkout outlived the scout")
	}
	if st := g.status(task); st != gateParked {
		t.Fatalf("status %q", st)
	}
}

// ---- the HTTP client ----------------------------------------------------------

// Every call the runner makes round-trips against the real API server with a
// host credential, and a refusal comes back as the structured error of Core.
func TestHTTPClientRoundTripsAgainstTheAPIServer(t *testing.T) {
	g := newRig(t)
	ts := g.apiFor(map[string][]string{"tok-h": {"host_h"}, "tok-other": {"host_other"}})
	ctx := context.Background()
	if err := g.env.E.RegisterRemoteHost(ctx, g.alice(), contract.RegisterHostRequest{HostID: "host_h", Label: "h", QuotaLimit: 2, OpenTasksLimit: 4}); err != nil {
		t.Fatal(err)
	}
	cl, err := NewHTTPClient(ts.URL+"/", "host_h", "tok-h")
	if err != nil {
		t.Fatal(err)
	}

	ack, err := cl.Heartbeat(ctx, contract.HostHeartbeat{Harnesses: []string{"claude-code"}, Capabilities: map[string][]string{"claude-code": {"enforce_read_only"}}})
	if err != nil || !ack.Accepted || ack.Status != contract.HostOnline || ack.HostID != "host_h" {
		t.Fatalf("heartbeat: %+v %v", ack, err)
	}
	if tasks, err := cl.ListRunnableTasks(ctx); err != nil || tasks == nil {
		t.Fatalf("runnable: %v %v", tasks, err)
	}
	if seats, err := cl.ListPlacedSeats(ctx); err != nil || len(seats) != 0 {
		t.Fatalf("placed seats: %v %v", seats, err)
	}
	if rt, err := cl.EffectiveRouting(ctx); err != nil {
		t.Fatalf("routing: %+v %v", rt, err)
	}
	if _, err := cl.EffectivePolicy(ctx); err != nil {
		t.Fatalf("policy: %v", err)
	}
	if n, err := cl.ReleaseReadOnlySlots(ctx); err != nil || n != 0 {
		t.Fatalf("release-read-only: %d %v", n, err)
	}

	// a refusal is rebuilt as the structured error, kind and code intact
	mustCoreErr := func(what string, err error, kind contract.ErrorKind, code string) {
		t.Helper()
		var ce *contract.CoreError
		if !errors.As(err, &ce) || ce.Kind != kind || ce.Code != code {
			t.Fatalf("%s: %v (%T), want %s/%s", what, err, err, kind, code)
		}
	}
	mustCoreErr("unknown slot", cl.ReleaseSeat(ctx, "slot_nope"), contract.ErrNotFound, "unknown_slot")
	_, err = cl.DispatchReadOnlySeat(ctx, contract.SeatDispatchRequest{TaskID: "task_nope", SeatID: "verifier-1", DriverID: "claude-code", SnapshotRef: "abc"})
	mustCoreErr("dispatch for an unknown task", err, contract.ErrNotFound, "unknown_task")
	_, err = cl.DispatchReadOnlySeat(ctx, contract.SeatDispatchRequest{TaskID: "t", SeatID: "lead", DriverID: "d", SnapshotRef: "abc"})
	mustCoreErr("reserved seat id", err, contract.ErrInvalid, "reserved_seat_id")
	_, err = cl.ListReviewVerdicts(ctx, "task_nope", 1, "abc")
	mustCoreErr("reviews of an unknown task", err, contract.ErrNotFound, "unknown_task")

	// credentials: the three classes never stand in for one another
	other, _ := NewHTTPClient(ts.URL, "host_h", "tok-other")
	_, err = other.Heartbeat(ctx, contract.HostHeartbeat{})
	mustCoreErr("a token bound to another host", err, contract.ErrDenied, "host_not_bound")
	bad, _ := NewHTTPClient(ts.URL, "host_h", "no-such-token")
	_, err = bad.Heartbeat(ctx, contract.HostHeartbeat{})
	mustCoreErr("an unknown token", err, contract.ErrUnauthenticated, "invalid_token")
	op, _ := NewHTTPClient(ts.URL, "host_h", "operator-token")
	_, err = op.ListPlacedSeats(ctx)
	mustCoreErr("an Operator token on the host surface", err, contract.ErrDenied, "wrong_credential_type")

	// a body that is not an envelope is an internal error that says what came back
	teapot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "upstream down", http.StatusBadGateway) }))
	defer teapot.Close()
	px, _ := NewHTTPClient(teapot.URL, "host_h", "tok-h")
	_, err = px.ListRunnableTasks(ctx)
	mustCoreErr("a proxy error", err, contract.ErrInternal, "http_502")

	// an unreachable Core is a transport error, not a Core refusal
	ts.Close()
	if _, err := cl.Heartbeat(ctx, contract.HostHeartbeat{}); err == nil || coreErr(err) != nil {
		t.Fatalf("heartbeat to a closed server: %v", err)
	}
}

func TestNewHTTPClientRefusesWhatCannotWork(t *testing.T) {
	for name, args := range map[string][3]string{
		"no url":         {"", "h", "t"},
		"no scheme":      {"127.0.0.1:1", "h", "t"},
		"no host id":     {"http://127.0.0.1:1", "", "t"},
		"a path host id": {"http://127.0.0.1:1", "a/b", "t"},
		"no token":       {"http://127.0.0.1:1", "h", " "},
	} {
		if _, err := NewHTTPClient(args[0], args[1], args[2]); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The in-process client fails the way the HTTP one does, so a runner has one
// error vocabulary whichever it holds.
func TestInProcessClientErrorsAreWireErrors(t *testing.T) {
	g := newRig(t)
	err := inproc.New(g.env.E, "host_local").ReleaseSeat(context.Background(), "slot_nope")
	var ce *contract.CoreError
	if !errors.As(err, &ce) || ce.Kind != contract.ErrNotFound || ce.Code != "unknown_slot" {
		t.Fatalf("%v (%T)", err, err)
	}
	var coreE *core.Error
	if errors.As(err, &coreE) {
		t.Fatal("the in-process client leaks Core's own error type")
	}
}

// A lease is held from the first poll that sees it until the task is done.
func TestHeldLeasesFollowTheTaskThroughCompletion(t *testing.T) {
	g := newRig(t)
	task := g.task("M8-8", "plain change")
	g.step(func() bool { return g.status(task) == "done" })
	if got := g.r.HeldLeases(); len(got) != 0 {
		t.Fatalf("a finished task is still a held lease: %v", got)
	}
}

// A model or thinking level the dispatching host chose reaches a harness's command
// line, so only a plain name is ever run; anything else fails closed like any seat
// this host cannot run.
func TestSeatWithAnOptionLikeModelIsNotRun(t *testing.T) {
	for _, bad := range []string{"--dangerously-skip-permissions", "-x", "a b", "x\ny", strings.Repeat("a", 65)} {
		if routeLabel.MatchString(bad) {
			t.Errorf("%q passed as a plain name", bad)
		}
	}
	for _, ok := range []string{"", "claude-opus-4", "gpt-5.5", "anthropic/claude-3.5-sonnet", "high", "us.model:0", "o3-mini"} {
		if !routeLabel.MatchString(ok) {
			t.Errorf("%q was refused", ok)
		}
	}
}

// A seat this runner placed on itself and is running is never picked up a second
// time as a "placed seat" by the polls that keep ticking while it runs.
func TestLocalSeatIsNotRunTwiceWhilePollsKeepTicking(t *testing.T) {
	g := newRig(t)
	g.rule("risky", "danger*", "builder_verifier")
	g.checker.set("FIXTURE_REVIEW_SLEEP", "700ms") // many 10ms polls fit in one review
	task := g.task("M8-9", "danger zone change")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); g.r.Run(ctx) }()
	defer func() { cancel(); <-done }()

	deadline := time.Now().Add(60 * time.Second)
	for g.status(task) != "done" {
		if time.Now().After(deadline) {
			t.Fatalf("never done\n%s", g.log.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := len(g.checker.launched()); n != 1 {
		t.Fatalf("the verifier was launched %d times: a poll picked up a seat that was already being run", n)
	}
	if n := g.count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=?`, task); n != 1 {
		t.Fatalf("%d verdicts recorded", n)
	}
}

// Every scout runs against the commit it is pinned to, in a detached checkout
// under _snapshots/<slot>, also when the host that dispatched it runs it itself:
// not in the source repository, whatever its HEAD or working tree are.
func TestSelfPlacedScoutRunsInAPinnedSnapshot(t *testing.T) {
	g := newRig(t)
	probe := filepath.Join(t.TempDir(), "probe")
	g.checker.set("FIXTURE_PROBE", probe)
	head := runGit(t, g.repo, "rev-parse", "HEAD")
	task, _ := g.gatedTask("M8-10")

	g.step(g.scouted(task))

	slot := g.str(`SELECT slot_id FROM seat_slots WHERE task_id=? AND seat_id='scout'`, task)
	ls := g.checker.launched()
	if len(ls) != 1 || ls[0].Role != RoleScout || !ls[0].Authority.ReadOnly || ls[0].Workdir != filepath.Join(g.root, "_snapshots", slot) {
		t.Fatalf("scout launches: %+v (want a seat in %s)", ls, filepath.Join(g.root, "_snapshots", slot))
	}
	if probes := probeLines(t, probe); len(probes) != 1 || !strings.Contains(probes[0], "head="+head) {
		t.Fatalf("the scout did not read the pinned commit %s: %v", head, probes)
	}
	if got := g.str(`SELECT snapshot_ref FROM seat_slots WHERE slot_id=?`, slot); got != head {
		t.Fatalf("slot pinned to %s, want %s", got, head)
	}
	if _, err := os.Stat(filepath.Join(g.root, "_snapshots", slot)); err == nil {
		t.Fatal("the scout's snapshot outlived it")
	}
	if got := g.str(`SELECT state FROM seat_slots WHERE slot_id=?`, slot); got != "released" {
		t.Fatalf("slot state %q", got)
	}
}

// dropsReleases is a client whose seat releases never reach Core: the process of a
// runner that died before it could give its seats back.
type dropsReleases struct{ CoreClient }

func (dropsReleases) ReleaseSeat(context.Context, string) error { return nil }

// A home runner that restarts while a remote host went away mid-review finds the
// seat still placed (seat_already_placed). It waits for the verdict, and when the
// wait runs out it frees that seat by name, so the review is dispatched again and
// completes instead of being wedged behind a slot nobody will ever answer.
func TestRestartedHomeRunnerReleasesAStaleRemoteSeatAndTheReviewCompletes(t *testing.T) {
	g := newRig(t, func(c *Config) { c.Core = dropsReleases{c.Core} })
	g.rule("risky", "danger*", "builder_verifier")
	b := g.addRemote("host_z", false, "") // online; its runner is not polling: the seat is never answered
	task := g.task("M8-11", "danger zone change")
	ctx := context.Background()
	staleSlot := func() string {
		return g.str(`SELECT COALESCE((SELECT slot_id FROM seat_slots WHERE task_id=? AND seat_id='verifier-1' AND host_id='host_z' AND state='active' LIMIT 1),'')`, task)
	}
	var stale string
	deadline := time.Now().Add(60 * time.Second)
	for stale = staleSlot(); stale == ""; stale = staleSlot() {
		_ = g.r.Tick(ctx)
		if time.Now().After(deadline) {
			t.Fatalf("the verifier was never placed on host_z\n%s", g.log.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	g.r.Close() // the runner dies; its release never reached Core
	if staleSlot() != stale {
		t.Fatal("fixture: the slot was released by the dying runner")
	}

	fresh, err := New(Config{
		Core: inproc.New(g.env.E, "host_local"), Registry: g.r.cfg.Registry, HostID: "host_local", Repo: g.repo, WorkspaceRoot: g.root,
		VerifyCmd: "test -f plain.txt -o -f danger.txt -o -f fix-danger.txt", Interval: 10 * time.Millisecond, SeatTimeout: time.Minute,
		RemoteSeatTimeout: 400 * time.Millisecond, Log: g.log,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	g.r = fresh
	released := func() bool {
		return g.str(`SELECT state FROM seat_slots WHERE slot_id=?`, stale) == "released"
	}
	deadline = time.Now().Add(60 * time.Second)
	for !released() {
		_ = fresh.Tick(ctx)
		if time.Now().After(deadline) {
			t.Fatalf("the stale remote seat was never released: the review is wedged\n%s", g.log.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(g.events(task, "seat.activity.review_timeout")) == 0 {
		t.Fatalf("no review_timeout on the tail: %v", g.events(task, "seat.activity."))
	}

	// the other host comes up; the review is asked for again and the task completes
	b.run(t)
	g.step(func() bool { return g.status(task) == "done" })
	if n := g.count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND seat_id='verifier-1'`, task); n < 2 {
		t.Fatalf("the review was not dispatched again (%d slots)", n)
	}
	if got := g.str(`SELECT verdict FROM task_reviews WHERE task_id=?`, task); got != "clean" {
		t.Fatalf("verdict %q", got)
	}
}
