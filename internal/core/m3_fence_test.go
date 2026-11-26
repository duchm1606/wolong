package core_test

import (
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	. "github.com/duchoang/wolong/internal/core/coretest"
)

func write(t *testing.T, v *Env, host, taskID string, epoch int) error {
	t.Helper()
	_, err := v.E.RecordFencedWrite(bg, host, contract.FencedWrite{TaskID: taskID, LeaseEpoch: epoch, Kind: "progress", Summary: "did a thing"})
	return err
}

func fencedWB(key string) contract.ExternalWriteback {
	return contract.ExternalWriteback{SchemaVersion: 1, IntentType: contract.IntentExternalWriteback, DeliveryKey: key, ConnectionID: ConnA, Action: contract.ActionPostComment,
		ExternalRef: contract.ExternalRef{Kind: "issue", ID: "X-1"}, Payload: contract.WritebackPayload{CanonicalState: "active", Headline: "h", BodyMarkdown: "b", Artifacts: []contract.Artifact{}}}
}

// A write passes the fence only with the home host AND the exact current epoch;
// every other shape is refused with a stable code and leaves an audit row.
func TestFencedWriteRejectsStaleEpochWrongHostFrozenAndStopped(t *testing.T) {
	v := New(t)
	id := v.Task("W-1")
	addHost(t, v, hostB, 4)
	if s := task(t, v, id); s.Home != hostLocal || s.Epoch != 1 || s.Status != "active" {
		t.Fatalf("fixture task %+v", s)
	}
	// positive control: the genuine holder writes
	if err := write(t, v, hostLocal, id, 1); err != nil {
		t.Fatalf("the lease holder must be able to write: %v", err)
	}
	if taskEvents(v, id, "task.write.progress") != 1 {
		t.Fatal("accepted write not in the ledger")
	}
	denied := func(host string, epoch int, code string) {
		t.Helper()
		before := v.Count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind LIKE 'task.write.%' AND outcome IN ('denied','conflict')`, id)
		wantCode(t, write(t, v, host, id, epoch), code)
		after := v.Count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind LIKE 'task.write.%' AND outcome IN ('denied','conflict')`, id)
		if after != before+1 {
			t.Fatalf("refusal %s was not audited (%d -> %d)", code, before, after)
		}
		if taskEvents(v, id, "task.write.progress") != 1 {
			t.Fatalf("a refused write (%s) reached the ledger", code)
		}
	}
	denied(hostLocal, 0, "fence_stale_epoch")
	denied(hostLocal, 2, "fence_stale_epoch")
	denied(hostB, 1, "fence_wrong_host")
	if _, err := v.E.ReportCheckpoint(bg, hostB, contract.CheckpointReport{TaskID: id, LeaseEpoch: 1, WIPBranch: "wip"}); err == nil {
		t.Fatal("a checkpoint from the wrong host is a write too")
	}

	// stop requested fences the holder at once
	cmd(t, v, alice, id, contract.CmdStop)
	denied(hostLocal, 1, "fence_stop_requested")

	// no write authority at all
	ro := func() string {
		r, err := v.E.IngestSignal(bg, v.Signal(ConnB, contract.WorkRequested, "issue", "RO-1"))
		must(t, err)
		return r.TaskID
	}()
	wantCode(t, write(t, v, hostLocal, ro, 0), "no_write_authority")
	wantCode(t, write(t, v, hostLocal, "task_nope", 1), "unknown_task")
}

func TestFencedWriteRefusedWhileFrozenByPartitionAndAfterLeaseRevoked(t *testing.T) {
	v := New(t)
	id := v.Task("W-2")
	addHost(t, v, hostB, 4)
	partition(t, v, hostB)
	if s := task(t, v, id); s.Status != "frozen_partition" {
		t.Fatalf("task %+v", s)
	}
	wantCode(t, write(t, v, hostLocal, id, 1), "fence_frozen_partition")
	// a human declares the unreachable host dead: the lease is revoked, still refused
	must(t, v.E.HostCommand(bg, alice, hostLocal, contract.HostCmdDeclareDead, "disk on fire"))
	wantCode(t, write(t, v, hostLocal, id, 1), "fence_lease_revoked")
	// and after reassignment at epoch 2 the old holder is stale / wrong host
	cmd(t, v, alice, id, contract.CmdResume)
	if s := task(t, v, id); s.Epoch != 2 || s.Home != hostB {
		t.Fatalf("reassigned task %+v", s)
	}
	wantCode(t, write(t, v, hostLocal, id, 1), "fence_wrong_host")
	if err := write(t, v, hostB, id, 2); err != nil {
		t.Fatalf("the new holder must write: %v", err)
	}
	wantCode(t, write(t, v, hostB, id, 1), "fence_stale_epoch")
}

// The fence is re-checked when the connector worker claims, not only when the effect is queued.
func TestClaimOutboundRejectsStaleEpochOutboxRows(t *testing.T) {
	v := New(t)
	id := v.Task("W-3")
	addHost(t, v, hostB, 4)
	must(t, v.E.EnqueueFencedWriteback(bg, hostLocal, 1, id, fencedWB("wb_fresh")))
	must(t, v.E.EnqueueFencedWriteback(bg, hostLocal, 1, id, fencedWB("wb_stale")))
	if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key='wb_stale' AND lease_epoch=1`) != 1 {
		t.Fatal("the fenced row must carry its lease epoch")
	}
	if v.Count(`SELECT COUNT(*) FROM outbox WHERE lease_epoch<>0 AND delivery_key NOT LIKE 'wb_%'`) != 0 || v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key LIKE 'del_%' AND lease_epoch<>0`) != 0 {
		t.Fatal("Core-authored rows must stay unfenced (epoch 0)")
	}
	// Positive control: while the lease is current, the row is claimable.
	got := byKey(claim(t, v, ConnA, 20, time.Minute))
	if _, ok := got["wb_fresh"]; !ok {
		t.Fatalf("a current-epoch fenced row must be claimable; got %v", keys(got))
	}
	if _, ok := got["wb_stale"]; !ok {
		t.Fatal("wb_stale should also be claimable while its epoch is current")
	}
	must(t, v.E.RecordReceipt(bg, contract.DeliveryReceipt{SchemaVersion: 1, DeliveryKey: "wb_fresh", ConnectionID: ConnA, Status: contract.DeliveryDelivered, AttemptedAt: v.Ts()}))
	must(t, v.E.RecordReceipt(bg, contract.DeliveryReceipt{SchemaVersion: 1, DeliveryKey: "wb_stale", ConnectionID: ConnA, Status: contract.DeliveryRetryableError, AttemptedAt: v.Ts()}))

	// The lease moves on: stop, host confirms, human resumes onto host_b at epoch 2.
	must(t, v.E.EnqueueFencedWriteback(bg, hostLocal, 1, id, fencedWB("wb_queued_old")))
	cmd(t, v, alice, id, contract.CmdStop)
	must(t, v.E.ConfirmHostStopped(bg, hostLocal, contract.StopConfirmation{TaskID: id, LeaseEpoch: 1}))
	setQuota(t, v, hostLocal, 0) // force the new lease onto host_b
	cmd(t, v, alice, id, contract.CmdResume)
	if s := task(t, v, id); s.Epoch != 2 || s.Home != hostB {
		t.Fatalf("task %+v", s)
	}
	v.Clk.Advance(time.Hour) // past any retry backoff
	after := byKey(claim(t, v, ConnA, 20, time.Minute))
	for _, k := range []string{"wb_stale", "wb_queued_old"} {
		if _, ok := after[k]; ok {
			t.Fatalf("%s was claimed although its lease epoch is stale", k)
		}
		if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key=? AND terminal=1 AND attempt_count<=1`, k) != 1 {
			t.Fatalf("%s must be closed terminal", k)
		}
		if v.Count(`SELECT COUNT(*) FROM events WHERE kind='delivery.fenced_rejected' AND summary LIKE ?`, k+"%") != 1 {
			t.Fatalf("%s: no immutable delivery.fenced_rejected event", k)
		}
	}
	// A new-epoch effect from the new holder flows.
	must(t, v.E.EnqueueFencedWriteback(bg, hostB, 2, id, fencedWB("wb_new")))
	if _, ok := byKey(claim(t, v, ConnA, 20, time.Minute))["wb_new"]; !ok {
		t.Fatal("the new holder's effect must be claimable")
	}
	// Re-claiming never resurrects the closed rows, nor duplicates the audit event.
	claim(t, v, ConnA, 20, time.Minute)
	if events(v, "delivery.fenced_rejected") != 2 {
		t.Fatalf("fenced_rejected events %d, want 2", events(v, "delivery.fenced_rejected"))
	}
}

func keys(m map[string]contract.OutboundIntent) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// A frozen task's effects are held (not closed): they leave once the host is back with the same epoch.
func TestClaimOutboundHoldsFencedRowsWhileFrozenThenReleasesOnReconnect(t *testing.T) {
	v := New(t)
	id := v.Task("W-4")
	addHost(t, v, hostB, 4)
	must(t, v.E.EnqueueFencedWriteback(bg, hostLocal, 1, id, fencedWB("wb_held")))
	partition(t, v, hostB)
	if _, ok := byKey(claim(t, v, ConnA, 20, time.Minute))["wb_held"]; ok {
		t.Fatal("a frozen task's fenced effect must not leave")
	}
	if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key='wb_held' AND terminal=0`) != 1 {
		t.Fatal("a frozen task's effect is held, not closed")
	}
	ack, err := v.E.HostHeartbeat(bg, hostLocal, contract.HostHeartbeat{HeldLeases: []contract.HeldLease{{TaskID: id, LeaseEpoch: 1}}})
	must(t, err)
	if len(ack.Resumed) != 1 {
		t.Fatalf("ack %+v", ack)
	}
	if _, ok := byKey(claim(t, v, ConnA, 20, time.Minute))["wb_held"]; !ok {
		t.Fatal("after reconnect the held effect must flow")
	}
}

func TestEnqueueFencedWritebackIsFencedAndScoped(t *testing.T) {
	v := New(t)
	id := v.Task("W-5")
	addHost(t, v, hostB, 4)
	wantCode(t, v.E.EnqueueFencedWriteback(bg, hostB, 1, id, fencedWB("wb_x")), "fence_wrong_host")
	wantCode(t, v.E.EnqueueFencedWriteback(bg, hostLocal, 7, id, fencedWB("wb_x")), "fence_stale_epoch")
	bad := fencedWB("wb_y")
	bad.ConnectionID = ConnB // another project
	wantCode(t, v.E.EnqueueFencedWriteback(bg, hostLocal, 1, id, bad), "cross_project")
	must(t, v.E.EnqueueFencedWriteback(bg, hostLocal, 1, id, fencedWB("wb_ok")))
	wantCode(t, v.E.EnqueueFencedWriteback(bg, hostLocal, 1, id, fencedWB("wb_ok")), "delivery_key_taken")
	if v.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key IN ('wb_x','wb_y')`) != 0 {
		t.Fatal("refused effects must not be queued")
	}
}
