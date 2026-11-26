package runner

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/runner/inproc"
)

// holdsBuilder starts a task whose builder hangs and ticks until the runner holds
// its lease and its seat is up; it returns the task id and the seat's pids.
func (g *rig) holdsBuilder(ref string) (task string, seatPID, childPID int) {
	g.t.Helper()
	pidFile := filepath.Join(g.t.TempDir(), "pids")
	g.builder.set("FIXTURE_BUILD", "hang")
	g.builder.set("FIXTURE_PIDFILE", pidFile)
	task = g.task(ref, "plain change")
	deadline := time.Now().Add(20 * time.Second)
	for {
		if err := g.r.Tick(context.Background()); err != nil {
			g.t.Fatal(err)
		}
		if b, err := os.ReadFile(pidFile); err == nil {
			if f := strings.Fields(string(b)); len(f) == 2 {
				seatPID, _ = strconv.Atoi(f[0])
				childPID, _ = strconv.Atoi(f[1])
				return task, seatPID, childPID
			}
		}
		if time.Now().After(deadline) {
			g.t.Fatalf("the builder never started\n%s", g.log.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A runner reports the harnesses it can enforce and the leases it holds; Core
// takes both from the heartbeat, never from anywhere else.
func TestBeatAdvertisesCapabilitiesAndHeldLeases(t *testing.T) {
	g := newRig(t)
	task, _, _ := g.holdsBuilder("HB-1")
	if got := g.r.HeldLeases(); len(got) != 1 || got[0] != (contract.HeldLease{TaskID: task, LeaseEpoch: 1}) {
		t.Fatalf("held leases = %v", got)
	}
	if err := g.r.Beat(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := g.str(`SELECT harnesses FROM hosts WHERE host_id='host_local'`); got != `["claude-code","codex"]` {
		t.Fatalf("advertised harnesses = %s", got)
	}
	if got := g.str(`SELECT capabilities FROM hosts WHERE host_id='host_local'`); !strings.Contains(got, `"codex":["enforce_read_only","enforce_write_scope"]`) || !strings.Contains(got, `"claude-code":[`) {
		t.Fatalf("advertised capabilities = %s", got)
	}
}

// A partitioned host that comes back reports the lease it holds and its task is
// restored; one whose process restarted (it remembers nothing) is told which
// frozen tasks are its own, claims them at the epoch Core names, and gets them back.
func TestRestartedRunnerClaimsItsFrozenTaskBack(t *testing.T) {
	g := newRig(t)
	task, _, _ := g.holdsBuilder("HB-2")
	ctx := context.Background()
	g.env.Clk.Advance(2 * time.Minute) // longer than Core's heartbeat timeout: the host goes silent
	if res, err := g.env.E.SweepHosts(ctx); err != nil || res.Frozen != 1 {
		t.Fatalf("sweep: %+v %v", res, err)
	}
	if got := g.status(task); got != "frozen_partition" {
		t.Fatalf("status = %q", got)
	}

	// the process is replaced: same host, same ledger, an empty memory
	fresh, err := New(Config{
		Core: inproc.New(g.env.E, "host_local"), Registry: g.r.cfg.Registry, HostID: "host_local", Repo: g.repo, WorkspaceRoot: g.root,
		VerifyCmd: "true", Interval: 10 * time.Millisecond, Log: g.log,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if got := fresh.HeldLeases(); len(got) != 0 {
		t.Fatalf("a fresh runner holds %v", got)
	}
	if err := fresh.Beat(ctx); err != nil { // reports nothing: Core says what it froze
		t.Fatal(err)
	}
	if got := g.status(task); got != "frozen_partition" {
		t.Fatalf("a bare reconnect restored the task: %q", got)
	}
	if got := fresh.HeldLeases(); len(got) != 1 || got[0] != (contract.HeldLease{TaskID: task, LeaseEpoch: 1}) {
		t.Fatalf("the runner did not claim its frozen task back: %v", got)
	}
	if err := fresh.Beat(ctx); err != nil {
		t.Fatal(err)
	}
	if got := g.status(task); got != "active" {
		t.Fatalf("status after the lease was reported = %q", got)
	}
}

// A lease Core says it has moved past is dropped from what the runner reports.
func TestBeatDropsALeaseCoreFenced(t *testing.T) {
	g := newRig(t)
	task, _, _ := g.holdsBuilder("HB-3")
	g.r.mu.Lock()
	g.r.held[task] = 9 // what a stale process might believe
	g.r.mu.Unlock()
	if err := g.r.Beat(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, l := range g.r.HeldLeases() {
		if l.TaskID == task && l.LeaseEpoch == 9 {
			t.Fatalf("a void lease is still reported: %v", g.r.HeldLeases())
		}
	}
}

// Core asks for a stop in the heartbeat answer; the runner kills the task's seat
// process tree, and only then confirms to Core.
func TestBeatCarriesOutAStopCoreAsksFor(t *testing.T) {
	g := newRig(t)
	task, seatPID, childPID := g.holdsBuilder("HB-4")
	ctx := context.Background()
	if _, err := g.env.E.TaskCommand(ctx, g.alice(), task, contract.CmdStop); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Beat(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for g.str(`SELECT stop_state FROM tasks WHERE task_id=?`, task) != "host_confirmed_stopped" {
		if time.Now().After(deadline) {
			t.Fatalf("the stop was never confirmed\n%s", g.log.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, pid := range []int{seatPID, childPID} {
		if alive(pid) {
			t.Fatalf("pid %d survived the stop", pid)
		}
	}
	if got := g.r.HeldLeases(); len(got) != 0 {
		t.Fatalf("a stopped lease is still reported: %v", got)
	}
}

// A host Core declared dead is told so, loudly: it must not go on pretending.
func TestBeatOfADeadHostIsAnError(t *testing.T) {
	g := newRig(t)
	g.env.Clk.Advance(2 * time.Minute) // a host can be declared dead only once it is unreachable
	if _, err := g.env.E.SweepHosts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := g.env.E.HostCommand(context.Background(), g.alice(), "host_local", contract.HostCmdDeclareDead, "gone"); err != nil {
		t.Fatal(err)
	}
	if err := g.r.Beat(context.Background()); err == nil || !strings.Contains(err.Error(), "declared dead") {
		t.Fatalf("beat of a dead host: %v", err)
	}
}

// The runner copies the funnel bounds instead of importing them from Core (it
// must not import Core). This is what keeps the copy from drifting.
func TestFunnelBoundsMatchCore(t *testing.T) {
	for name, pair := range map[string][2]int{
		"choices": {maxPacketChoices, core.MaxChoices}, "evidence items": {maxPacketEvidence, core.MaxEvidenceItems},
		"assumption": {maxAssumptionBytes, core.MaxAssumptionBytes}, "summary": {maxSummaryBytes, core.MaxSummaryBytes},
		"evidence": {maxEvidenceBytes, core.MaxEvidenceBytes}, "cost": {maxCostOfWaitingBytes, core.MaxCostOfWaitingBytes},
		"label": {maxChoiceLabelBytes, core.MaxChoiceLabelBytes},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s: runner %d, Core %d", name, pair[0], pair[1])
		}
	}
	want := []string{core.ChoiceAbortTask, core.ChoiceGrantWrite, core.ChoiceKeepReadOnly, core.ChoiceRetryFresh}
	sort.Strings(want)
	got := append([]string(nil), reservedChoiceIDs...)
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("reserved choice ids: runner %v, Core %v", got, want)
	}
}
