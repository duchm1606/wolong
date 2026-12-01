package core_test

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	. "github.com/duchoang/wolong/internal/core/coretest"
)

// Concurrent admission never exceeds the hard quota; the overflow waits, visibly.
func TestConcurrentQuotaAdmissionNeverExceedsLimitAndOverflowWaitsVisibly(t *testing.T) {
	v := New(t)
	setQuota(t, v, hostLocal, 3)
	const n = 16
	var failed atomic.Int32
	parallel(n, func(i int) {
		if _, err := v.E.IngestSignal(bg, v.Signal(ConnA, contract.WorkRequested, "issue", fmt.Sprintf("Q-%d", i))); err != nil {
			failed.Add(1)
		}
	})
	if failed.Load() != 0 {
		t.Fatalf("%d ingests failed", failed.Load())
	}
	if used := slots(v, hostLocal); used != 3 {
		t.Fatalf("active slots %d, want exactly the quota 3", used)
	}
	if a := v.Count(`SELECT COUNT(*) FROM tasks WHERE status='active'`); a != 3 {
		t.Fatalf("active tasks %d", a)
	}
	if w := v.Count(`SELECT COUNT(*) FROM tasks WHERE status='parked_waiting' AND waiting_reason='host_quota_exhausted' AND queued_at IS NOT NULL AND ever_started=0 AND home_host_id=''`); w != n-3 {
		t.Fatalf("visibly waiting tasks %d, want %d", w, n-3)
	}
	// The wait is a ledger fact and a view fact, not a silent drop.
	if events(v, "task.waiting") != n-3 {
		t.Fatalf("task.waiting events %d", events(v, "task.waiting"))
	}
}

// Even a buggy or future code path cannot exceed the quota: the ledger itself refuses.
func TestSeatSlotQuotaCeilingIsEnforcedByTheLedger(t *testing.T) {
	v := New(t)
	setQuota(t, v, hostLocal, 1)
	id := v.Task("Q-T")
	ins := func(slot string) error {
		_, err := v.St.DB().Exec(`INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, read_only, snapshot_ref, state, started_at) VALUES (?,?,?,?,1,'abc',?,1)`, slot, id, hostLocal, "scout_"+slot, "active")
		return err
	}
	if err := ins("raw1"); err == nil {
		t.Fatal("a second active slot on a quota-1 host must be refused by the ledger")
	}
	setQuota(t, v, hostLocal, 2)
	if err := ins("raw2"); err != nil {
		t.Fatalf("with quota 2 a second slot fits: %v", err)
	}
	if err := ins("raw3"); err == nil {
		t.Fatal("quota 2 is full")
	}
	// Unknown host: no quota row, no slot.
	if _, err := v.St.DB().Exec(`INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, state, started_at) VALUES ('x',?,'host_nope','s','active',1)`, id); err == nil {
		t.Fatal("a slot on an unregistered host must be refused")
	}
	// A second live Lead slot for one task is refused too.
	setQuota(t, v, hostLocal, 9)
	if _, err := v.St.DB().Exec(`INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, state, started_at) VALUES ('lead2',?,?,'lead','active',1)`, id, hostLocal); err == nil {
		t.Fatal("a task may hold only one live Lead slot")
	}
}

// Entering PARKED yields the slot immediately; ownership (home host, epoch) is retained.
func TestParkingReleasesSlotImmediatelyAndRetainsOwnership(t *testing.T) {
	v := New(t)
	id := v.Task("P-1")
	if taskSlots(v, id) != 1 {
		t.Fatal("an active write task holds its Lead slot")
	}
	openDec(t, v, id)
	if taskSlots(v, id) != 0 || slots(v, hostLocal) != 0 {
		t.Fatalf("slot not released on PARKED: task=%d host=%d", taskSlots(v, id), slots(v, hostLocal))
	}
	if s := task(t, v, id); s.Status != "parked_needs_decision" || s.Home != hostLocal || s.Epoch != 1 || s.Everstarted != 1 {
		t.Fatalf("task %+v", s)
	}
	// pause yields too (and ends the lease), and resume re-acquires on the same
	// host at the NEXT epoch, so a pre-pause write can never pass for a post-resume one
	id2 := v.Task("P-2")
	cmd(t, v, alice, id2, contract.CmdPause)
	if taskSlots(v, id2) != 0 || task(t, v, id2).Status != "parked_waiting" || task(t, v, id2).Reason != "paused" {
		t.Fatalf("pause: %+v slots=%d", task(t, v, id2), taskSlots(v, id2))
	}
	cmd(t, v, alice, id2, contract.CmdResume)
	if s := task(t, v, id2); s.Status != "active" || s.Home != hostLocal || s.Epoch != 2 || taskSlots(v, id2) != 1 {
		t.Fatalf("resume: %+v", s)
	}
}

// On unblock a previously-started task takes capacity ahead of a never-started
// task of equal priority, even though the never-started one queued first.
func TestPreviouslyStartedTaskResumesAheadOfNeverStartedEqualPriority(t *testing.T) {
	v := New(t)
	setQuota(t, v, hostLocal, 1)
	a := v.Task("A")         // starts, holds the only slot
	decA := openDec(t, v, a) // parks: slot yielded
	x := v.Task("X")         // takes the freed slot
	y := v.Task("Y")         // never started: queues FIRST
	if task(t, v, x).Status != "active" || task(t, v, y).Status != "parked_waiting" {
		t.Fatalf("x=%+v y=%+v", task(t, v, x), task(t, v, y))
	}
	v.Clk.Advance(time.Second)
	resolve(t, v, decA) // A unblocks: queues SECOND, still waiting (quota 1 is held by X)
	sa := task(t, v, a)
	if sa.Status != "parked_waiting" || sa.Reason != "host_quota_exhausted" || sa.Everstarted != 1 || !sa.Queued {
		t.Fatalf("A after unblock %+v", sa)
	}
	var qa, qy int64
	must(t, v.St.DB().QueryRow(`SELECT queued_at FROM tasks WHERE task_id=?`, a).Scan(&qa))
	must(t, v.St.DB().QueryRow(`SELECT queued_at FROM tasks WHERE task_id=?`, y).Scan(&qy))
	if qy >= qa {
		t.Fatalf("fixture: Y must have queued before A (%d vs %d)", qy, qa)
	}
	// X yields: A (ever_started) must win the slot over the earlier-queued, never-started Y.
	openDec(t, v, x)
	if sa := task(t, v, a); sa.Status != "active" || taskSlots(v, a) != 1 {
		t.Fatalf("previously-started A must take the freed slot: %+v", sa)
	}
	if sy := task(t, v, y); sy.Status != "parked_waiting" || sy.Everstarted != 0 {
		t.Fatalf("never-started Y must keep waiting: %+v", sy)
	}
	if slots(v, hostLocal) != 1 {
		t.Fatalf("quota breached: %d", slots(v, hostLocal))
	}
}

// Same-class tasks keep first-come order.
func TestQueueIsFirstComeAmongEquals(t *testing.T) {
	v := New(t)
	setQuota(t, v, hostLocal, 1)
	first := v.Task("F-0")
	var q []string
	for i := 1; i <= 3; i++ {
		v.Clk.Advance(time.Second)
		q = append(q, v.Task(fmt.Sprintf("F-%d", i)))
	}
	cmd(t, v, alice, first, contract.CmdPause)
	for i, id := range q {
		want := "parked_waiting"
		if i == 0 {
			want = "active"
		}
		if s := task(t, v, id).Status; s != want {
			t.Fatalf("task %d status %s want %s", i, s, want)
		}
	}
}

// Raising the quota (human-only) hands the new capacity to the queue at once.
func TestRaisingQuotaAdmitsWaitingTasks(t *testing.T) {
	v := New(t)
	setQuota(t, v, hostLocal, 1)
	v.Task("R-1")
	w := v.Task("R-2")
	if task(t, v, w).Status != "parked_waiting" {
		t.Fatal("fixture")
	}
	setQuota(t, v, hostLocal, 2)
	if task(t, v, w).Status != "active" {
		t.Fatalf("queued task not admitted by the new quota: %+v", task(t, v, w))
	}
	// Lowering evicts nothing.
	setQuota(t, v, hostLocal, 0)
	if slots(v, hostLocal) != 2 {
		t.Fatal("lowering a quota must not evict running seats")
	}
}

func TestNewTaskWaitsWithNoHostAvailableUntilOneRegisters(t *testing.T) {
	v := New(t)
	if _, err := v.St.DB().Exec(`UPDATE hosts SET status='dead' WHERE host_id='host_local'`); err != nil {
		t.Fatal(err)
	}
	id := v.Task("N-1")
	if s := task(t, v, id); s.Status != "parked_waiting" || s.Reason != "no_host_available" {
		t.Fatalf("task %+v", s)
	}
	addHost(t, v, hostB, 2) // registration schedules the queue
	if s := task(t, v, id); s.Status != "active" || s.Home != hostB {
		t.Fatalf("task %+v", s)
	}
}

// Drain blocks new placement while existing work continues; undrain reopens it.
func TestDrainBlocksNewPlacementButExistingWorkContinues(t *testing.T) {
	v := New(t)
	running := v.Task("D-1")
	must(t, v.E.HostCommand(bg, alice, hostLocal, contract.HostCmdDrain, ""))
	if s := task(t, v, running); s.Status != "active" || taskSlots(v, running) != 1 {
		t.Fatalf("existing work must continue: %+v", s)
	}
	nw := v.Task("D-2")
	if s := task(t, v, nw); s.Status != "parked_waiting" || s.Reason != "no_host_available" {
		t.Fatalf("a draining host must not take new work: %+v", s)
	}
	// A parked task of the draining host does not slip back in either.
	openDec(t, v, running)
	if s := task(t, v, running); s.Status != "parked_needs_decision" {
		t.Fatal(s)
	}
	must(t, v.E.HostCommand(bg, alice, hostLocal, contract.HostCmdUndrain, ""))
	if s := task(t, v, nw); s.Status != "active" {
		t.Fatalf("undrain must admit the queue: %+v", s)
	}
}

func TestRegisterHostNeverLoosensOrRevertsConfiguredQuota(t *testing.T) {
	v := New(t)
	setQuota(t, v, hostLocal, 2)
	must(t, v.E.RegisterHost(bg, hostLocal, "renamed", 99, 99)) // a restart with bigger defaults
	var q, o int
	must(t, v.St.DB().QueryRow(`SELECT quota_limit, open_tasks_limit FROM hosts WHERE host_id=?`, hostLocal).Scan(&q, &o))
	if q != 2 || o != 100 {
		t.Fatalf("re-registration changed the configured quota to %d/%d", q, o)
	}
	if v.Str(`SELECT label FROM hosts WHERE host_id=?`, hostLocal) != "renamed" {
		t.Fatal("label refresh is allowed")
	}
	// A heartbeat can only refresh liveness, harnesses and capabilities.
	before := v.Count(`SELECT quota_limit FROM hosts WHERE host_id='host_local'`)
	beat(t, v, hostLocal)
	if v.Count(`SELECT quota_limit FROM hosts WHERE host_id='host_local'`) != before {
		t.Fatal("heartbeat changed the quota")
	}
}

// ---- read-only seats -----------------------------------------------------

func capHeartbeat(t *testing.T, v *Env, host string, caps map[string][]string) {
	t.Helper()
	hs := []string{}
	for d := range caps {
		hs = append(hs, d)
	}
	_, err := v.E.HostHeartbeat(bg, host, contract.HostHeartbeat{Harnesses: hs, Capabilities: caps})
	must(t, err)
}

func TestReadOnlySeatDispatchesToAnyCapableOnlineHostPinnedToSnapshot(t *testing.T) {
	v := New(t)
	id := v.Task("S-1")          // write task homed on host_local
	setQuota(t, v, hostLocal, 1) // host_local is now full
	addHost(t, v, hostB, 1)
	addHost(t, v, hostC, 4)
	addHost(t, v, "host_d", 4)
	roOnly := map[string][]string{"claude-code": {"enforce_read_only"}}
	capHeartbeat(t, v, hostB, roOnly)
	capHeartbeat(t, v, hostC, map[string][]string{"claude-code": {"enforce_write_scope"}}) // cannot enforce read-only
	capHeartbeat(t, v, "host_d", roOnly)
	must(t, v.E.HostCommand(bg, alice, "host_d", contract.HostCmdDrain, ""))

	req := contract.SeatDispatchRequest{TaskID: id, SeatID: "scout_1", DriverID: "claude-code", SnapshotRef: "9fceb02"}
	slot, err := v.E.DispatchReadOnlySeat(bg, req)
	must(t, err)
	if slot.HostID != hostB || !slot.ReadOnly || slot.SnapshotRef != "9fceb02" || slot.State != "active" || slot.LeaseEpoch != 1 {
		t.Fatalf("slot %+v: only host_b is online, not draining, with quota and a read-only-capable driver", slot)
	}
	if task(t, v, id).Home != hostLocal {
		t.Fatal("a read-only seat must not move the task's home")
	}
	if v.Count(`SELECT COUNT(*) FROM seat_slots WHERE slot_id=? AND read_only=1 AND snapshot_ref='9fceb02'`, slot.SlotID) != 1 {
		t.Fatal("slot not persisted with its snapshot")
	}

	// host_b is now at quota 1; host_c cannot enforce read-only; host_d drains; host_local is full.
	_, err = v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "scout_2", DriverID: "claude-code", SnapshotRef: "9fceb02"})
	wantCode(t, err, "host_quota_exhausted")
	// Freeing the slot makes it dispatchable again.
	must(t, v.E.ReleaseSeat(bg, slot.SlotID))
	must(t, v.E.ReleaseSeat(bg, slot.SlotID)) // idempotent
	if _, err := v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "scout_2", DriverID: "claude-code", SnapshotRef: "9fceb02"}); err != nil {
		t.Fatal(err)
	}
	// Nobody can enforce read-only for an unknown driver.
	_, err = v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "s3", DriverID: "mystery", SnapshotRef: "x"})
	wantCode(t, err, "no_capable_host")
}

func TestReadOnlySeatRequiresExplicitSnapshotAndLiveTask(t *testing.T) {
	v := New(t)
	id := v.Task("S-2")
	for _, ref := range []string{"", "   "} {
		_, err := v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "s", DriverID: "claude-code", SnapshotRef: ref})
		wantCode(t, err, "missing_snapshot_ref")
	}
	_, err := v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "lead", DriverID: "claude-code", SnapshotRef: "x"})
	wantCode(t, err, "reserved_seat_id")
	_, err = v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: "task_nope", SeatID: "s", DriverID: "claude-code", SnapshotRef: "x"})
	wantCode(t, err, "unknown_task")
	if _, err = v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "s", DriverID: "claude-code", SnapshotRef: "x"}); err != nil {
		t.Fatal(err)
	}
	_, err = v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "s", DriverID: "claude-code", SnapshotRef: "x"})
	wantCode(t, err, "seat_already_placed")
	if v.Count(`SELECT COUNT(*) FROM seat_slots WHERE seat_id='s'`) != 1 {
		t.Fatal("refused dispatches must not leave slots")
	}
}

// A read-only task (no write authority, no home host) can still get seats anywhere.
func TestReadOnlySeatNeedsNoWriteAuthorityOrHomeHost(t *testing.T) {
	v := New(t)
	r, err := v.E.IngestSignal(bg, v.Signal(ConnB, contract.WorkRequested, "issue", "RO-9"))
	must(t, err)
	if s := task(t, v, r.TaskID); s.Home != "" || s.Epoch != 0 {
		t.Fatalf("fixture %+v", s)
	}
	slot, err := v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: r.TaskID, SeatID: "scout", DriverID: "codex", SnapshotRef: "abc"})
	if err != nil {
		t.Fatalf("a read-only seat needs no write authority: %v", err)
	}
	if slot.HostID != hostLocal {
		t.Fatalf("slot %+v", slot)
	}
}

// Dispatching concurrently never exceeds the host quota either.
func TestConcurrentReadOnlyDispatchRespectsQuota(t *testing.T) {
	v := New(t)
	id := v.Task("S-3")
	setQuota(t, v, hostLocal, 4) // 1 lead + 3 seats
	var ok atomic.Int32
	parallel(12, func(i int) {
		if _, err := v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: fmt.Sprintf("s%d", i), DriverID: "claude-code", SnapshotRef: "c"}); err == nil {
			ok.Add(1)
		}
	})
	if ok.Load() != 3 || slots(v, hostLocal) != 4 {
		t.Fatalf("admitted %d seats, host slots %d", ok.Load(), slots(v, hostLocal))
	}
}

// Parking releases the read-only seats of the task as well.
func TestParkingReleasesReadOnlySeatsToo(t *testing.T) {
	v := New(t)
	id := v.Task("S-4")
	if _, err := v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "s", DriverID: "claude-code", SnapshotRef: "c"}); err != nil {
		t.Fatal(err)
	}
	openDec(t, v, id)
	if taskSlots(v, id) != 0 {
		t.Fatalf("PARKED must release every seat, %d left", taskSlots(v, id))
	}
}
