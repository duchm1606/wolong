package core_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	. "github.com/duchoang/wolong/internal/core/coretest"
)

// ---- shared ---------------------------------------------------------------

// dirHooks are archive hooks over a REAL workspace directory. teardownRuns
// counts the Teardown calls; Teardown removes the directory, as the real one
// does. onCheckpoint / onTeardown run inside the matching hook, i.e. while the
// archive holds its claim and no ledger transaction is open.
type dirHooks struct {
	mu           sync.Mutex
	dir          string
	teardownRuns int
	onCheckpoint func()
	onTeardown   func()
}

func (h *dirHooks) Checkpoint(_ context.Context, r contract.CheckpointRequest) (contract.CheckpointResult, error) {
	if h.onCheckpoint != nil {
		h.onCheckpoint()
	}
	return contract.CheckpointResult{WIPBranch: "wip/" + r.TaskID, WorkspacePath: h.dir, Summary: "saved"}, nil
}

func (h *dirHooks) Teardown(_ context.Context, r contract.TeardownRequest) error {
	h.mu.Lock()
	h.teardownRuns++
	h.mu.Unlock()
	if h.onTeardown != nil {
		h.onTeardown()
	}
	return os.RemoveAll(r.WorkspacePath)
}

func (h *dirHooks) runs() int { h.mu.Lock(); defer h.mu.Unlock(); return h.teardownRuns }

func newWorkspace(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "ws")
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "wip.txt"), []byte("live work"), 0o600))
	return dir
}

func claimCols(v *Env, id string) (claimed, grace int) {
	return v.Count(`SELECT archive_claimed_at IS NOT NULL FROM tasks WHERE task_id=?`, id), v.Count(`SELECT archive_grace_until IS NOT NULL FROM tasks WHERE task_id=?`, id)
}

// ---- item 3: scheduler on reconnect ----------------------------------------

// A task that arrives while host_local is partitioned has nowhere to go. The
// reconnect heartbeat itself must place it, ahead of a later arrival, without
// waiting for some unrelated transition to free capacity.
func TestReconnectHeartbeatSchedulesTasksThatArrivedWhilePartitioned(t *testing.T) {
	v := New(t)
	setQuota(t, v, hostLocal, 1)
	partition(t, v) // host_local partitioned, no other host
	first := v.Task("RC-1")
	v.Clk.Advance(time.Second) // queue order is arrival time; same-instant ties fall back to random task ids
	second := v.Task("RC-2")
	for _, id := range []string{first, second} {
		if s := task(t, v, id); s.Status != "parked_waiting" || s.Reason != "no_host_available" {
			t.Fatalf("fixture: %+v", s)
		}
	}
	ack := beat(t, v, hostLocal)
	if !ack.Accepted || ack.Status != contract.HostOnline {
		t.Fatalf("ack %+v", ack)
	}
	if s := task(t, v, first); s.Status != "active" || s.Home != hostLocal {
		t.Fatalf("the first arrival must be placed by the reconnect heartbeat: %+v", s)
	}
	if s := task(t, v, second); s.Status != "parked_waiting" || s.Reason != "host_quota_exhausted" {
		t.Fatalf("the later arrival waits behind it: %+v", s)
	}
	if slots(v, hostLocal) != 1 {
		t.Fatalf("slots %d", slots(v, hostLocal))
	}
}

// ---- item 4: decision closure racing an archive ----------------------------

// The ruling that closes the task's last decision lands while the checkpoint
// hook runs. The archive must stand down BEFORE teardown: the workspace is
// intact and the task is never ARCHIVED while active.
func TestDecisionClosedDuringCheckpointAbortsArchiveBeforeTeardown(t *testing.T) {
	v := New(t)
	id, dec := parkedTask(t, v, "RA-1")
	h := &dirHooks{dir: newWorkspace(t)}
	h.onCheckpoint = func() { resolve(t, v, dec) }
	cmd(t, v, alice, id, contract.CmdArchive)
	v.Clk.Advance(archGrace + time.Second)

	r := sweep(t, v, h)
	if r.Archived != 0 || r.Aborted != 1 {
		t.Fatalf("sweep %+v", r)
	}
	if h.runs() != 0 {
		t.Fatal("teardown ran for a task whose decision had just closed")
	}
	if _, err := os.Stat(filepath.Join(h.dir, "wip.txt")); err != nil {
		t.Fatalf("live workspace touched: %v", err)
	}
	s := task(t, v, id)
	if s.Status != "active" || s.Tier != "ACTIVE" {
		t.Fatalf("the ruling must have reactivated the task, got %+v", s)
	}
	if claimed, grace := claimCols(v, id); claimed != 0 || grace != 0 {
		t.Fatalf("an active task must carry no archive claim/grace (claimed=%d grace=%d)", claimed, grace)
	}
	if v.Count(`SELECT COUNT(*) FROM tasks WHERE lifecycle_tier='ARCHIVED' AND status='active'`) != 0 || taskEvents(v, id, "task.archived") != 0 {
		t.Fatal("an active task was archived")
	}
	if taskSlots(v, id) != 1 {
		t.Fatal("the reactivated task must hold its Lead slot")
	}
	// Not sticky: nothing re-archives it later.
	v.Clk.Advance(time.Hour)
	if r := sweep(t, v, h); r.Archived != 0 || h.runs() != 0 {
		t.Fatalf("%+v", r)
	}
}

// The ruling lands while TEARDOWN runs (past the last pre-teardown check). It
// must not reactivate the task underneath the teardown; once the archive step
// finishes the task comes straight back (late-reply semantics), never ending
// active + ARCHIVED.
func TestDecisionClosedDuringTeardownIsDeferredThenRehydrated(t *testing.T) {
	v := New(t)
	id, dec := parkedTask(t, v, "RA-2")
	h := &dirHooks{dir: newWorkspace(t)}
	h.onTeardown = func() {
		resolve(t, v, dec)
		if s := task(t, v, id); s.Status == "active" || s.Tier != "PARKED" {
			t.Errorf("the task was reactivated underneath a running teardown: %+v", s)
		}
	}
	cmd(t, v, alice, id, contract.CmdArchive)
	v.Clk.Advance(archGrace + time.Second)

	r := sweep(t, v, h)
	if r.Archived != 1 || h.runs() != 1 {
		t.Fatalf("sweep %+v runs=%d", r, h.runs())
	}
	s := task(t, v, id)
	if s.Status != "active" || s.Tier != "ACTIVE" || s.Epoch != 2 {
		t.Fatalf("after the archive step the ruling must apply: %+v", s)
	}
	if v.Count(`SELECT COUNT(*) FROM tasks WHERE lifecycle_tier='ARCHIVED' AND status='active'`) != 0 {
		t.Fatal("active + ARCHIVED")
	}
	if taskEvents(v, id, "task.archived") != 1 || taskEvents(v, id, "task.rehydrated") != 1 || taskEvents(v, id, "task.reactivation_deferred") != 1 {
		t.Fatal("archive, deferral and rehydration must all be on the ledger")
	}
	if v.Count(`SELECT COUNT(*) FROM task_leases WHERE task_id=? AND lease_epoch=1 AND state='ended' AND ended_reason='archived'`, id) != 1 ||
		v.Count(`SELECT COUNT(*) FROM task_leases WHERE task_id=? AND lease_epoch=2 AND state='active'`, id) != 1 {
		t.Fatal("the archive ends lease 1; the rehydrated task opens lease 2")
	}
	if claimed, _ := claimCols(v, id); claimed != 0 {
		t.Fatal("claim left behind")
	}
}

// If that teardown fails, the deferred ruling still applies when the archive aborts.
func TestDecisionClosedDuringFailedTeardownStillReactivates(t *testing.T) {
	v := New(t)
	id, dec := parkedTask(t, v, "RA-3")
	h := &fakeHooks{tdErr: context.DeadlineExceeded}
	cmd(t, v, alice, id, contract.CmdArchive)
	v.Clk.Advance(archGrace + time.Second)
	hh := &failingTeardown{inner: h, onTeardown: func() { resolve(t, v, dec) }}
	if r := sweep(t, v, hh); r.Aborted != 1 || r.Archived != 0 {
		t.Fatalf("%+v", r)
	}
	if s := task(t, v, id); s.Status != "active" || s.Tier != "ACTIVE" {
		t.Fatalf("the deferred ruling must apply once the archive aborted: %+v", s)
	}
	if claimed, grace := claimCols(v, id); claimed != 0 || grace != 0 {
		t.Fatal("claim/grace left behind")
	}
}

type failingTeardown struct {
	inner      *fakeHooks
	onTeardown func()
}

func (f *failingTeardown) Checkpoint(ctx context.Context, r contract.CheckpointRequest) (contract.CheckpointResult, error) {
	return f.inner.Checkpoint(ctx, r)
}
func (f *failingTeardown) Teardown(ctx context.Context, r contract.TeardownRequest) error {
	f.onTeardown()
	return f.inner.Teardown(ctx, r)
}

// ---- item 5: fencing by tier ------------------------------------------------

func writebackClaimable(t *testing.T, v *Env, key string) bool {
	t.Helper()
	v.Clk.Advance(time.Hour) // past any backoff
	_, ok := byKey(claim(t, v, ConnA, 20, time.Minute))[key]
	return ok
}

// PARKED, ARCHIVED and PURGED tasks write nothing, and no fenced effect of
// theirs leaves; only a PARKED task may still report a checkpoint.
func TestParkedArchivedAndPurgedTasksAreFencedAtEveryBoundary(t *testing.T) {
	v := New(t)
	id, _ := parkedTask(t, v, "FT-1") // opened a decision: PARKED
	// Queue an effect while the task was ACTIVE would be the realistic path; the
	// row below is queued first on a sibling active task's lease, then the task parks.
	id2 := v.Task("FT-2")
	must(t, v.E.EnqueueFencedWriteback(bg, hostLocal, 1, id2, fencedWB("wb_parked")))
	openDec(t, v, id2) // id2 is now PARKED with a pending fenced effect

	for _, tid := range []string{id, id2} {
		wantCode(t, write(t, v, hostLocal, tid, 1), "fence_task_not_active")
		wantCode(t, v.E.EnqueueFencedWriteback(bg, hostLocal, 1, tid, fencedWB("wb_new_"+tid)), "fence_task_not_active")
	}
	if _, err := v.E.ReportCheckpoint(bg, hostLocal, contract.CheckpointReport{TaskID: id, LeaseEpoch: 1, WIPBranch: "wip/parked"}); err != nil {
		t.Fatalf("a PARKED task's host must still be able to report its checkpoint: %v", err)
	}
	if writebackClaimable(t, v, "wb_parked") {
		t.Fatal("a PARKED task's fenced effect left")
	}
	if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key='wb_parked' AND terminal=0`) != 1 {
		t.Fatal("a parked task's effect is held, not lost")
	}

	// ARCHIVED
	archiveAndSweep(t, v, id2)
	if task(t, v, id2).Tier != "ARCHIVED" {
		t.Fatal("fixture")
	}
	wantCode(t, write(t, v, hostLocal, id2, 1), "fence_task_not_active")
	wantCode(t, v.E.EnqueueFencedWriteback(bg, hostLocal, 1, id2, fencedWB("wb_arch")), "fence_task_not_active")
	_, err := v.E.ReportCheckpoint(bg, hostLocal, contract.CheckpointReport{TaskID: id2, LeaseEpoch: 1, WIPBranch: "wip/late"})
	wantCode(t, err, "fence_task_not_active")
	if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key='wb_parked' AND terminal=1`) != 1 {
		t.Fatal("archiving must close the pending lease-fenced effect")
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind='delivery.fenced_rejected'`, id2) != 1 {
		t.Fatal("closing it must leave an immutable event")
	}
	if v.Count(`SELECT COUNT(*) FROM task_leases WHERE task_id=? AND state='active'`, id2) != 0 ||
		v.Count(`SELECT COUNT(*) FROM task_leases WHERE task_id=? AND state='ended' AND ended_reason='archived'`, id2) != 1 {
		t.Fatal("archiving must end the lease row")
	}
	if writebackClaimable(t, v, "wb_parked") {
		t.Fatal("an ARCHIVED task's fenced effect left")
	}

	// PURGED
	v.Clk.Advance(purgeAfter + time.Hour)
	if r := sweep(t, v, &fakeHooks{}); r.Purged != 1 {
		t.Fatalf("%+v", r)
	}
	wantCode(t, write(t, v, hostLocal, id2, 1), "fence_task_not_active")
	wantCode(t, v.E.EnqueueFencedWriteback(bg, hostLocal, 1, id2, fencedWB("wb_purged")), "fence_task_not_active")
	_, err = v.E.ReportCheckpoint(bg, hostLocal, contract.CheckpointReport{TaskID: id2, LeaseEpoch: 1, WIPBranch: "wip/later"})
	wantCode(t, err, "fence_task_not_active")
}

// Pausing ends the lease; resuming opens the next epoch, so a write made before
// the pause can never be confused with one made after the resume.
func TestPauseEndsLeaseAndResumeAdvancesEpoch(t *testing.T) {
	v := New(t)
	id := v.Task("PR-1")
	must(t, v.E.EnqueueFencedWriteback(bg, hostLocal, 1, id, fencedWB("wb_prepause")))
	cmd(t, v, alice, id, contract.CmdPause)
	if v.Count(`SELECT COUNT(*) FROM task_leases WHERE task_id=? AND lease_epoch=1 AND state='ended' AND ended_reason='paused'`, id) != 1 {
		t.Fatal("pause must end the active lease row")
	}
	wantCode(t, write(t, v, hostLocal, id, 1), "fence_task_not_active")

	r := cmd(t, v, alice, id, contract.CmdResume)
	if r.LeaseEpoch != 2 || r.Status != "active" || r.HomeHostID != hostLocal {
		t.Fatalf("resume %+v", r)
	}
	if v.Count(`SELECT COUNT(*) FROM task_leases WHERE task_id=? AND lease_epoch=2 AND state='active' AND host_id=?`, id, hostLocal) != 1 {
		t.Fatal("resume must open a lease row for the new epoch")
	}
	wantCode(t, write(t, v, hostLocal, id, 1), "fence_stale_epoch")
	if err := write(t, v, hostLocal, id, 2); err != nil {
		t.Fatalf("the resumed holder at the new epoch must write: %v", err)
	}
	if writebackClaimable(t, v, "wb_prepause") {
		t.Fatal("a pre-pause effect must not leave after the resume")
	}
	if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key='wb_prepause' AND terminal=1`) != 1 {
		t.Fatal("the pre-pause effect must be closed")
	}
}

// ---- item 7: frozen leases reconciled on every heartbeat ---------------------

func TestBareReconnectReportsOmittedFrozenLeaseThenALaterBeatUnfreezes(t *testing.T) {
	v := New(t)
	id := v.Task("FL-1")
	addHost(t, v, hostB, 4)
	partition(t, v, hostB)
	if task(t, v, id).Status != "frozen_partition" {
		t.Fatal("fixture")
	}
	ack := beat(t, v, hostLocal) // bare: reports nothing
	if !ack.Accepted || ack.Status != contract.HostOnline || len(ack.Resumed) != 0 {
		t.Fatalf("ack %+v", ack)
	}
	if len(ack.Fenced) != 1 || ack.Fenced[0].TaskID != id || ack.Fenced[0].CurrentEpoch != 1 || ack.Fenced[0].Reason != "frozen_lease_not_reported" {
		t.Fatalf("the omitted frozen lease must be reported back as fenced: %+v", ack.Fenced)
	}
	if task(t, v, id).Status != "frozen_partition" {
		t.Fatal("a bare heartbeat must not unfreeze")
	}
	// Still reported on the next bare beat (the host has not learned yet), without repeating the ledger record.
	ack = beat(t, v, hostLocal)
	if len(ack.Fenced) != 1 {
		t.Fatalf("second bare beat: %+v", ack.Fenced)
	}
	if taskEvents(v, id, "host.fenced_lease_reported") != 1 {
		t.Fatalf("the ledger record is written once, not per beat: %d", taskEvents(v, id, "host.fenced_lease_reported"))
	}
	// The host reports the lease on a LATER beat: the task is restored.
	ack, err := v.E.HostHeartbeat(bg, hostLocal, contract.HostHeartbeat{HeldLeases: []contract.HeldLease{{TaskID: id, LeaseEpoch: 1}}})
	must(t, err)
	if len(ack.Resumed) != 1 || ack.Resumed[0].TaskID != id || len(ack.Fenced) != 0 {
		t.Fatalf("ack %+v", ack)
	}
	if s := task(t, v, id); s.Status != "active" || s.Deadline != nil {
		t.Fatalf("%+v", s)
	}
}
