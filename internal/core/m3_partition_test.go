package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
)

func alertCount(v *Env, kind string) int {
	return v.Count(`SELECT COUNT(*) FROM alerts WHERE kind=?`, kind)
}

// Heartbeat timeout freezes the host's tasks with a visible deadline; the TTL
// raises an alert and NEVER moves authority.
func TestPartitionFreezesTasksTTLAlertsButNeverTransfersAuthority(t *testing.T) {
	v := New(t)
	a := v.Task("PT-1")
	dec := openDec(t, v, v.Task("PT-2")) // a second task parked on a decision, same host
	_ = dec
	parked := v.Str(`SELECT task_id FROM tasks WHERE status='parked_needs_decision'`)
	addHost(t, v, hostB, 4)

	// Within the timeout nothing happens.
	v.Clk.Advance(hbTimeout - time.Second)
	r, err := v.E.SweepHosts(bg)
	must(t, err)
	if r.Partitioned != 0 || task(t, v, a).Status != "active" {
		t.Fatalf("early sweep %+v", r)
	}

	v.Clk.Advance(2 * time.Second)
	beat(t, v, hostB)
	frozenAt := v.Clk.Now().UnixMilli()
	r, err = v.E.SweepHosts(bg)
	must(t, err)
	if r.Partitioned != 1 || r.Frozen != 2 {
		t.Fatalf("sweep %+v", r)
	}
	sa := task(t, v, a)
	if sa.Status != "frozen_partition" || sa.FrozenFrom != "active" || sa.Deadline == nil || *sa.Deadline != frozenAt+partTTL.Milliseconds() {
		t.Fatalf("frozen task %+v", sa)
	}
	if sp := task(t, v, parked); sp.Status != "frozen_partition" || sp.FrozenFrom != "parked_needs_decision" {
		t.Fatalf("a parked task is frozen too, remembering where it was: %+v", sp)
	}
	if v.Str(`SELECT status FROM hosts WHERE host_id='host_local'`) != "partitioned" || alertCount(v, "host_partition") != 1 {
		t.Fatal("host not partitioned / alert missing")
	}
	// idempotent
	r, _ = v.E.SweepHosts(bg)
	if r.Partitioned != 0 || r.Frozen != 0 || alertCount(v, "host_partition") != 1 {
		t.Fatalf("second sweep %+v", r)
	}
	// A new write task is not placed on the partitioned host.
	nw := v.Task("PT-3")
	if s := task(t, v, nw); s.Home != hostB || s.Status != "active" {
		t.Fatalf("new work must go to the healthy host: %+v", s)
	}

	// TTL: alert, nothing else.
	v.Clk.Advance(partTTL + time.Minute)
	beat(t, v, hostB)
	r, err = v.E.SweepHosts(bg)
	must(t, err)
	if r.TTLExpired != 2 || alertCount(v, "partition_ttl_expired") != 2 {
		t.Fatalf("ttl sweep %+v alerts=%d", r, alertCount(v, "partition_ttl_expired"))
	}
	for _, id := range []string{a, parked} {
		s := task(t, v, id)
		if s.Status != "frozen_partition" || s.Home != hostLocal || s.Epoch != 1 || s.Stop != "" {
			t.Fatalf("authority moved after TTL expiry: %+v", s)
		}
	}
	r, _ = v.E.SweepHosts(bg)
	if r.TTLExpired != 0 || alertCount(v, "partition_ttl_expired") != 2 {
		t.Fatal("ttl alert must be raised once")
	}
	// Lead reassignment is blocked, however long the wait.
	_, err = v.E.TaskCommand(bg, alice, a, contract.CmdResume)
	wantCode(t, err, "host_partitioned")
	if s := task(t, v, a); s.Home != hostLocal || s.Epoch != 1 {
		t.Fatalf("blocked resume moved the task %+v", s)
	}
	// Only stop is accepted on a frozen task; pause/archive/etc are refused.
	for _, c := range []contract.TaskCommand{contract.CmdPause, contract.CmdArchive, contract.CmdUnarchive, contract.CmdReopen} {
		_, err = v.E.TaskCommand(bg, alice, a, c)
		wantCode(t, err, "task_frozen")
	}
}

// Reassignment needs the OWNING host's confirmation at the EXACT epoch, or a human declare_dead.
func TestReassignmentBlockedUntilOwningHostConfirmsStopAtExactEpoch(t *testing.T) {
	v := New(t)
	a := v.Task("RS-1")
	addHost(t, v, hostB, 4)
	addHost(t, v, hostC, 4)
	partition(t, v, hostB, hostC)

	r := cmd(t, v, alice, a, contract.CmdStop)
	if r.StopState != contract.StopRequested || task(t, v, a).Status != "frozen_partition" {
		t.Fatalf("stop on a frozen task: %+v", r)
	}
	if taskSlots(v, a) != 1 {
		t.Fatal("stop_requested keeps the slot: the host's compute may still be running")
	}
	if v.Count(`SELECT COUNT(*) FROM tasks WHERE task_id=? AND stop_epoch=1`, a) != 1 {
		t.Fatal("stop must record the epoch it applies to")
	}
	_, err := v.E.TaskCommand(bg, alice, a, contract.CmdResume)
	wantCode(t, err, "stop_pending")

	// wrong host: refused and audited
	before := events(v, "task.confirm_stopped.denied")
	wantCode(t, v.E.ConfirmHostStopped(bg, hostB, contract.StopConfirmation{TaskID: a, LeaseEpoch: 1}), "fence_wrong_host")
	if events(v, "task.confirm_stopped.denied") != before+1 {
		t.Fatal("wrong-host confirmation not audited")
	}
	// stale epoch: refused and audited
	before = events(v, "task.confirm_stopped.conflict")
	wantCode(t, v.E.ConfirmHostStopped(bg, hostLocal, contract.StopConfirmation{TaskID: a, LeaseEpoch: 2}), "fence_stale_epoch")
	wantCode(t, v.E.ConfirmHostStopped(bg, hostLocal, contract.StopConfirmation{TaskID: a, LeaseEpoch: 0}), "missing_fields")
	if events(v, "task.confirm_stopped.conflict") != before+1 {
		t.Fatal("stale-epoch confirmation not audited")
	}
	// None of the refusals changed anything.
	if s := task(t, v, a); s.Stop != "stop_requested" || taskSlots(v, a) != 1 {
		t.Fatalf("a refused confirmation changed state: %+v", s)
	}
	_, err = v.E.TaskCommand(bg, alice, a, contract.CmdResume)
	wantCode(t, err, "stop_pending")

	// the owning host at the exact epoch
	must(t, v.E.ConfirmHostStopped(bg, hostLocal, contract.StopConfirmation{TaskID: a, LeaseEpoch: 1}))
	s := task(t, v, a)
	if s.Stop != "host_confirmed_stopped" || s.Status != "parked_waiting" || s.Reason != "stopped" || s.Queued || taskSlots(v, a) != 0 {
		t.Fatalf("after confirmation %+v", s)
	}
	if taskEvents(v, a, "task.host_confirmed_stopped") != 1 {
		t.Fatal("no immutable task.host_confirmed_stopped event")
	}
	if v.Count(`SELECT COUNT(*) FROM task_leases WHERE task_id=? AND lease_epoch=1 AND state='ended' AND ended_reason='host_confirmed_stopped'`, a) != 1 {
		t.Fatal("lease row not ended")
	}
	must(t, v.E.ConfirmHostStopped(bg, hostLocal, contract.StopConfirmation{TaskID: a, LeaseEpoch: 1})) // idempotent
	if taskEvents(v, a, "task.host_confirmed_stopped") != 1 {
		t.Fatal("a repeated confirmation must not append another event")
	}
	// the scheduler never auto-reassigns a stopped task
	if _, err := v.E.ScheduleWaitingTasks(bg); err != nil {
		t.Fatal(err)
	}
	if s := task(t, v, a); s.Status != "parked_waiting" || s.Epoch != 1 {
		t.Fatalf("scheduler moved a stopped task: %+v", s)
	}

	// Lead reassignment now: epoch+1 on a healthy host.
	r = cmd(t, v, alice, a, contract.CmdResume)
	if r.LeaseEpoch != 2 || r.Status != "active" || r.StopState != "" || (r.HomeHostID != hostB && r.HomeHostID != hostC) {
		t.Fatalf("reassigned %+v", r)
	}
	if v.Count(`SELECT COUNT(*) FROM task_leases WHERE task_id=? AND lease_epoch=2 AND state='active' AND host_id=?`, a, r.HomeHostID) != 1 {
		t.Fatal("new lease row missing")
	}
	if taskEvents(v, a, "lease.reassigned") != 1 {
		t.Fatal("reassignment not recorded")
	}
	// the old holder is fenced
	wantCode(t, write(t, v, hostLocal, a, 1), "fence_wrong_host")
}

// A human declares an unreachable host dead: leases revoked (never "killed"), slots freed, reassignment possible.
func TestDeclareDeadRevokesLeasesUnconfirmedNeverKilled(t *testing.T) {
	v := New(t)
	a := v.Task("DD-1")
	b := v.Task("DD-2")
	decB := openDec(t, v, b) // parked on a decision: its status must survive
	_ = decB
	addHost(t, v, hostB, 4)

	// The host is reachable: refused, audited, nothing changes.
	wantCode(t, v.E.HostCommand(bg, alice, hostLocal, contract.HostCmdDeclareDead, "looks dead to me"), "host_reachable")
	if events(v, "host.declare_dead.conflict") != 1 || v.Str(`SELECT status FROM hosts WHERE host_id='host_local'`) != "online" {
		t.Fatal("reachable-host refusal not audited, or the host changed")
	}
	partition(t, v, hostB)

	// A service principal is refused even holding every grant; empty reason is invalid.
	wantCode(t, v.E.HostCommand(bg, lead, hostLocal, contract.HostCmdDeclareDead, "because"), "human_principal_required")
	if deniedBy(v, "host.declare_dead.denied", Lead) != 1 {
		t.Fatal("service refusal not audited")
	}
	wantCode(t, v.E.HostCommand(bg, alice, hostLocal, contract.HostCmdDeclareDead, "  "), "missing_reason")
	if v.Str(`SELECT status FROM hosts WHERE host_id='host_local'`) == "dead" {
		t.Fatal("host declared dead by a refused command")
	}

	must(t, v.E.HostCommand(bg, alice, hostLocal, contract.HostCmdDeclareDead, "power supply failed; confirmed with datacenter"))
	if v.Str(`SELECT status FROM hosts WHERE host_id='host_local'`) != "dead" || v.Str(`SELECT declared_dead_by FROM hosts WHERE host_id='host_local'`) != Alice {
		t.Fatal("host not marked dead by the human")
	}
	for _, id := range []string{a, b} {
		s := task(t, v, id)
		if s.Stop != "lease_revoked_unconfirmed" {
			t.Fatalf("stop_state %q, want lease_revoked_unconfirmed", s.Stop)
		}
		if taskSlots(v, id) != 0 {
			t.Fatal("slots must be released so reassignment can proceed")
		}
		if v.Count(`SELECT COUNT(*) FROM task_leases WHERE task_id=? AND lease_epoch=1 AND state='ended' AND ended_reason='lease_revoked_unconfirmed'`, id) != 1 {
			t.Fatal("lease row not ended")
		}
		if taskEvents(v, id, "task.lease_revoked") != 1 {
			t.Fatal("no lease_revoked event")
		}
	}
	if s := task(t, v, a); s.Status != "parked_waiting" || s.Reason != "lease_revoked" || s.Queued {
		t.Fatalf("a running task is held: %+v", s)
	}
	if s := task(t, v, b); s.Status != "parked_needs_decision" {
		t.Fatalf("a decision-parked task keeps its status (the decision is still open): %+v", s)
	}
	// The ledger fact is principal-attributed and immutable.
	var principal, kind string
	must(t, v.St.DB().QueryRow(`SELECT principal_id, principal_kind FROM events WHERE kind='host.declared_dead'`).Scan(&principal, &kind))
	if principal != Alice || kind != "human" {
		t.Fatalf("host.declared_dead attributed to %q/%q", principal, kind)
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE summary LIKE '%killed%' OR detail LIKE '%killed%'`) != 0 {
		t.Fatal("Core must never claim a process was killed")
	}
	if v.Count(`SELECT COUNT(*) FROM tasks WHERE stop_state='killed'`) != 0 {
		t.Fatal("killed is not a state")
	}
	if _, err := v.St.DB().Exec(`UPDATE tasks SET stop_state='killed' WHERE task_id=?`, a); err == nil {
		t.Fatal("the ledger must refuse a 'killed' stop state")
	}
	// declare_dead again, drain on a dead host: conflicts.
	wantCode(t, v.E.HostCommand(bg, alice, hostLocal, contract.HostCmdDeclareDead, "again"), "host_dead")
	wantCode(t, v.E.HostCommand(bg, alice, hostLocal, contract.HostCmdDrain, ""), "host_dead")

	// Reassignment at epoch+1 on the healthy host; a decision-parked task stays parked on its decision.
	r := cmd(t, v, alice, a, contract.CmdResume)
	if r.LeaseEpoch != 2 || r.HomeHostID != hostB || r.Status != "active" || r.StopState != "" {
		t.Fatalf("reassigned %+v", r)
	}
	r = cmd(t, v, alice, b, contract.CmdResume)
	if r.LeaseEpoch != 2 || r.Status != "parked_needs_decision" {
		t.Fatalf("reassigned decision-parked task must keep waiting on its decision: %+v", r)
	}

	// The dead host's heartbeat is refused and every lease it reports is void.
	ack, err := v.E.HostHeartbeat(bg, hostLocal, contract.HostHeartbeat{HeldLeases: []contract.HeldLease{{TaskID: a, LeaseEpoch: 1}}})
	must(t, err)
	if ack.Accepted || ack.Status != contract.HostDead || len(ack.Fenced) != 1 || ack.Fenced[0].CurrentEpoch != 2 || len(ack.Resumed) != 0 {
		t.Fatalf("dead host ack %+v", ack)
	}
	if v.Str(`SELECT status FROM hosts WHERE host_id='host_local'`) != "dead" {
		t.Fatal("a heartbeat must not resurrect a dead host")
	}
}

// Heartbeat recovery: only tasks whose held epoch matches the ledger are unfrozen.
func TestHeartbeatRecoveryUnfreezesOnlyMatchingEpochs(t *testing.T) {
	v := New(t)
	a := v.Task("HB-1")
	b := v.Task("HB-2")
	c := v.Task("HB-3")
	openDec(t, v, c)
	addHost(t, v, hostB, 4)
	partition(t, v, hostB)
	if v.Count(`SELECT COUNT(*) FROM tasks WHERE status='frozen_partition'`) != 3 {
		t.Fatal("fixture: three frozen tasks")
	}
	ack, err := v.E.HostHeartbeat(bg, hostLocal, contract.HostHeartbeat{HeldLeases: []contract.HeldLease{
		{TaskID: a, LeaseEpoch: 1}, // matches
		{TaskID: b, LeaseEpoch: 7}, // the host believes a different epoch: must not be unfrozen
		{TaskID: "task_ghost", LeaseEpoch: 1},
	}})
	must(t, err)
	if !ack.Accepted || ack.Status != contract.HostOnline || len(ack.Resumed) != 1 || ack.Resumed[0].TaskID != a {
		t.Fatalf("ack %+v", ack)
	}
	// c is frozen and was not reported at all: it is told so (it stays frozen).
	if len(ack.Fenced) != 3 {
		t.Fatalf("fenced %+v", ack.Fenced)
	}
	reasons := map[string]string{}
	for _, f := range ack.Fenced {
		reasons[f.TaskID] = f.Reason
	}
	if reasons[b] != "stale_epoch" || reasons["task_ghost"] != "unknown_task" || reasons[c] != "frozen_lease_not_reported" {
		t.Fatalf("fence reasons %v", reasons)
	}
	if s := task(t, v, a); s.Status != "active" || s.Deadline != nil || s.FrozenFrom != "" {
		t.Fatalf("matching task not restored: %+v", s)
	}
	if s := task(t, v, b); s.Status != "frozen_partition" {
		t.Fatalf("mismatching epoch must stay frozen: %+v", s)
	}
	if s := task(t, v, c); s.Status != "frozen_partition" {
		t.Fatalf("a task the host did not list stays frozen: %+v", s)
	}
	if events(v, "host.fenced_lease_reported") != 3 { // b stale, ghost unknown, c omitted
		t.Fatal("fenced reports not audited")
	}
	// The host is back: a human cannot declare it dead.
	wantCode(t, v.E.HostCommand(bg, alice, hostLocal, contract.HostCmdDeclareDead, "nope"), "host_reachable")
	// Heartbeats from unknown hosts are errors, not registrations.
	_, err = v.E.HostHeartbeat(bg, "host_nobody", contract.HostHeartbeat{})
	wantCode(t, err, "unknown_host")
}

// A decision opened or resolved while a task is frozen must not overwrite the freeze.
func TestDecisionsNeverOverwriteFrozenPartition(t *testing.T) {
	v := New(t)
	a := v.Task("FZ-1")
	addHost(t, v, hostB, 4)
	partition(t, v, hostB)
	dec := openDec(t, v, a)
	s := task(t, v, a)
	if s.Status != "frozen_partition" || s.FrozenFrom != "parked_needs_decision" {
		t.Fatalf("openDecision overwrote the freeze: %+v", s)
	}
	if taskSlots(v, a) != 0 {
		t.Fatal("the park still yields the slot")
	}
	resolve(t, v, dec)
	s = task(t, v, a)
	if s.Status != "frozen_partition" || s.FrozenFrom != "active" {
		t.Fatalf("resolving must not unfreeze: %+v", s)
	}
	// Reconnect: it was running but lost its slot meanwhile, so it re-enters the queue and is placed back on its home host.
	_, err := v.E.HostHeartbeat(bg, hostLocal, contract.HostHeartbeat{HeldLeases: []contract.HeldLease{{TaskID: a, LeaseEpoch: 1}}})
	must(t, err)
	s = task(t, v, a)
	if s.Status != "active" || s.Home != hostLocal || taskSlots(v, a) != 1 {
		t.Fatalf("after reconnect %+v", s)
	}
}

// ---- who may command -------------------------------------------------------

// Every host-level and stop command refuses a service principal even when it
// holds every grant, and the refusal is an audited ledger fact. State is untouched.
func TestServicePrincipalIsRefusedAndAuditedOnEveryOperatorCommand(t *testing.T) {
	v := New(t)
	a := v.Task("SP-1")
	addHost(t, v, hostB, 4)
	partition(t, v, hostB) // so declare_dead is otherwise legal

	check := func(name, action string, err error, wantC string) {
		t.Helper()
		wantCode(t, err, wantC)
		if n := deniedBy(v, action, Lead); n < 1 {
			t.Fatalf("%s: refusal by the service principal not audited as %s", name, action)
		}
	}
	check("declare_dead", "host.declare_dead.denied", v.E.HostCommand(bg, lead, hostLocal, contract.HostCmdDeclareDead, "service says so"), "human_principal_required")
	check("drain", "host.drain.denied", v.E.HostCommand(bg, lead, hostB, contract.HostCmdDrain, ""), "human_principal_required")
	check("undrain", "host.undrain.denied", v.E.HostCommand(bg, lead, hostB, contract.HostCmdUndrain, ""), "human_principal_required")
	check("update_quota", "host.update_quota.denied", v.E.UpdateHostQuota(bg, lead, hostB, 99, 99), "human_principal_required")
	for _, c := range []contract.TaskCommand{contract.CmdStop, contract.CmdResume, contract.CmdPause, contract.CmdArchive, contract.CmdUnarchive, contract.CmdReopen} {
		_, err := v.E.TaskCommand(bg, lead, a, c)
		check(string(c), "task."+string(c)+".denied", err, "human_principal_required")
	}
	// nothing changed
	if v.Str(`SELECT status FROM hosts WHERE host_id='host_local'`) != "partitioned" || v.Count(`SELECT draining FROM hosts WHERE host_id='host_b'`) != 0 ||
		v.Count(`SELECT quota_limit FROM hosts WHERE host_id='host_b'`) != 4 {
		t.Fatal("a refused service command changed a host")
	}
	if s := task(t, v, a); s.Stop != "" || s.GraceSet || s.Status != "frozen_partition" {
		t.Fatalf("a refused service command changed the task: %+v", s)
	}

	// Humans without operator authority: Bob holds only routine grants, Carol none, a stranger nothing.
	wantCode(t, v.E.HostCommand(bg, bob, hostB, contract.HostCmdDrain, ""), "no_authority")
	wantCode(t, v.E.HostCommand(bg, carol, hostB, contract.HostCmdDrain, ""), "no_authority")
	wantCode(t, v.E.HostCommand(bg, core.Caller{PrincipalID: "usr_ghost"}, hostB, contract.HostCmdDrain, ""), "unknown_principal")
	wantCode(t, v.E.UpdateHostQuota(bg, bob, hostB, 99, 99), "no_authority")
	_, err := v.E.TaskCommand(bg, bob, a, contract.CmdStop)
	wantCode(t, err, "no_authority")
	if deniedBy(v, "host.drain.denied", Bob) != 1 || deniedBy(v, "host.drain.denied", Carol) != 1 {
		t.Fatal("human refusals not audited")
	}
	// A human operator succeeds: positive control for every one of the above.
	must(t, v.E.HostCommand(bg, alice, hostB, contract.HostCmdDrain, ""))
	must(t, v.E.UpdateHostQuota(bg, alice, hostB, 5, 9))
	if r := cmd(t, v, alice, a, contract.CmdStop); r.StopState != contract.StopRequested {
		t.Fatalf("stop by a human operator: %+v", r)
	}
	if !strings.Contains(v.Str(`SELECT summary FROM events WHERE kind='task.stop_requested'`), Alice) {
		t.Fatal("stop must be attributed to the human")
	}
	if taskEvents(v, a, "task.stop_requested") != 1 {
		t.Fatal("task.stop_requested event missing")
	}
	// Heartbeat tells the owner to stop (and only the owner).
	ack, err := v.E.HostHeartbeat(bg, hostLocal, contract.HostHeartbeat{})
	must(t, err)
	if len(ack.StopRequested) != 1 || ack.StopRequested[0].TaskID != a || ack.StopRequested[0].LeaseEpoch != 1 {
		t.Fatalf("stop request not delivered to the owning host: %+v", ack)
	}
	if ack = beat(t, v, hostB); len(ack.StopRequested) != 0 {
		t.Fatal("a stop request must reach only the owning host")
	}
}
