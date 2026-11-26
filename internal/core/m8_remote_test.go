package core_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/harness"
)

// Milestone 8: the host-scoped half of Core. host_local is the daemon's own host
// (it holds Leads); host_b and host_c are remote hosts registered by an operator.

const drvRO = "claude-code"

var readOnlyCaps = map[string][]string{drvRO: {"enforce_read_only"}}

// remoteHost registers host id as an operator would and has it heartbeat the
// given capabilities, the way a remote runner's first beat does.
func remoteHost(t *testing.T, v *Env, id string, quota int, caps map[string][]string) {
	t.Helper()
	must(t, v.E.RegisterRemoteHost(bg, alice, contract.RegisterHostRequest{HostID: id, Label: id, QuotaLimit: quota, OpenTasksLimit: 10}))
	ack, err := v.E.HostHeartbeat(bg, id, contract.HostHeartbeat{Harnesses: capDrivers(caps), Capabilities: caps})
	must(t, err)
	if !ack.Accepted || ack.Status != contract.HostOnline {
		t.Fatalf("first heartbeat of %s: %+v", id, ack)
	}
}

func capDrivers(m map[string][]string) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	return out
}

// verifierSetup is a write task on host_local at epoch 1 with a verified commit
// "sha1" that the policy says needs one independent review.
func verifierSetup(t *testing.T, v *Env, ref string) string {
	t.Helper()
	if v.Count(`SELECT COUNT(*) FROM config_state WHERE resource='policy'`) == 0 {
		setPolicy(t, v, rule("any", "independent_review", globs("a.go")))
	}
	id := v.Task(ref)
	ev := record(t, v, id, 1, passing("sha1", "a.go", "b/c.go"))
	if ev.RequiredReviewers != 1 {
		t.Fatalf("fixture: %+v", ev)
	}
	return id
}

func dispatchVerifier(t *testing.T, v *Env, id string) contract.SeatSlot {
	t.Helper()
	slot, err := v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "verifier", DriverID: drvRO, SnapshotRef: "sha1",
		Role: "verifier", Model: "model-x", Thinking: "high", ReviewIndex: 1, ReviewTotal: 1, LeaseEpoch: 1, BaseCommit: "base0", AvoidHostID: hostLocal})
	must(t, err)
	return slot
}

// (a) RegisterRemoteHost is operator-only, creates the host with quotas and no
// capabilities, and the host's first heartbeat is what makes it placeable.
func TestRegisterRemoteHostStartsEmptyAndHeartbeatPopulates(t *testing.T) {
	v := New(t)
	reg := func(c, id string) error {
		who := alice
		if c == "lead" {
			who = lead
		}
		return v.E.RegisterRemoteHost(bg, who, contract.RegisterHostRequest{HostID: id, Label: "remote", QuotaLimit: 3, OpenTasksLimit: 7})
	}
	wantCode(t, reg("lead", hostB), "human_principal_required")
	if deniedBy(v, "host.register.denied", Lead) != 1 || v.Count(`SELECT COUNT(*) FROM hosts WHERE host_id=?`, hostB) != 0 {
		t.Fatal("a service principal must be refused with an audited denial and create nothing")
	}
	for _, bad := range []string{"", "a/b", "../x", "has space", strings.Repeat("h", 65)} {
		wantCode(t, v.E.RegisterRemoteHost(bg, alice, contract.RegisterHostRequest{HostID: bad, QuotaLimit: 1}), "bad_host_id")
	}
	wantCode(t, v.E.RegisterRemoteHost(bg, alice, contract.RegisterHostRequest{HostID: "h", QuotaLimit: -1}), "bad_quota")
	wantCode(t, v.E.RegisterRemoteHost(bg, alice, contract.RegisterHostRequest{HostID: "h", QuotaLimit: 1 << 30}), "bad_quota")
	wantCode(t, v.E.RegisterRemoteHost(bg, core.Caller{PrincipalID: "nobody"}, contract.RegisterHostRequest{HostID: "h", QuotaLimit: 1}), "unknown_principal")

	must(t, reg("alice", hostB))
	var caps, harnesses, status string
	var quota, open int
	must(t, v.St.DB().QueryRow(`SELECT capabilities, harnesses, status, quota_limit, open_tasks_limit FROM hosts WHERE host_id=?`, hostB).Scan(&caps, &harnesses, &status, &quota, &open))
	if caps != "{}" || harnesses != "[]" || quota != 3 || open != 7 {
		t.Fatalf("registered host: caps %s harnesses %s quota %d open %d", caps, harnesses, quota, open)
	}
	if status != "partitioned" {
		t.Fatalf("a never-heard-from host is not online: %q", status)
	}
	wantCode(t, reg("alice", hostB), "host_exists")
	wantCode(t, reg("alice", hostLocal), "host_exists")

	// Never placeable before it speaks: host_b would win the least-used tie-break
	// for a Lead, and has advertised nothing a read-only seat could run on.
	id := v.Task("R-1")
	if s := task(t, v, id); s.Home != hostLocal {
		t.Fatalf("a Lead was homed on a host that never heartbeated: %+v", s)
	}
	slot, err := v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "verifier", DriverID: drvRO, SnapshotRef: "sha1"})
	must(t, err)
	if slot.HostID != hostLocal {
		t.Fatalf("seat placed on %s before host_b advertised anything", slot.HostID)
	}
	must(t, v.E.ReleaseSeat(bg, slot.SlotID))

	ack, err := v.E.HostHeartbeat(bg, hostB, contract.HostHeartbeat{Harnesses: []string{drvRO}, Capabilities: readOnlyCaps})
	must(t, err)
	if !ack.Accepted || ack.Status != contract.HostOnline {
		t.Fatalf("%+v", ack)
	}
	must(t, v.St.DB().QueryRow(`SELECT capabilities, status FROM hosts WHERE host_id=?`, hostB).Scan(&caps, &status))
	if status != "online" || !strings.Contains(caps, "enforce_read_only") || !strings.Contains(caps, drvRO) {
		t.Fatalf("after the first heartbeat: %s %s", status, caps)
	}
	// Quotas are never the host's to change.
	var q2 int
	must(t, v.St.DB().QueryRow(`SELECT quota_limit FROM hosts WHERE host_id=?`, hostB).Scan(&q2))
	if q2 != 3 {
		t.Fatalf("quota %d", q2)
	}
}

// (b) AdmitHostSeat checks the capabilities the target host advertised, not the
// daemon's local registry.
func TestAdmitHostSeatChecksTheHostsOwnCapabilities(t *testing.T) {
	v := New(t)
	id := v.Task("AD-1")
	remoteHost(t, v, hostB, 4, map[string][]string{drvRO: {"enforce_read_only"}, "remote-only-driver": {"enforce_read_only", "enforce_write_scope"}, "weak": {}})
	remoteHost(t, v, hostC, 4, map[string][]string{})
	ro := harness.Authority{ReadOnly: true}

	// The daemon's registry has never heard of this driver; host_b advertised it.
	if v.Reg.CheckCeiling("remote-only-driver", ro) == nil {
		t.Fatal("fixture: the local registry must not know the remote driver")
	}
	if err := v.E.AdmitHostSeat(bg, hostB, id, "remote-only-driver", ro); err != nil {
		t.Fatalf("a driver the host advertised was refused: %v", err)
	}
	if events(v, "seat.admitted") != 1 {
		t.Fatal("admission not recorded")
	}
	// Advertised, but without the capability the authority relies on.
	wantCode(t, v.E.AdmitHostSeat(bg, hostB, id, "weak", ro), "harness_ceiling")
	wantCode(t, v.E.AdmitHostSeat(bg, hostB, id, drvRO, harness.Authority{ReadOnly: true, ToolAllowlist: []string{"x"}}), "harness_ceiling")
	// Not advertised at all (the local registry has claude-code, host_c does not).
	wantCode(t, v.E.AdmitHostSeat(bg, hostC, id, drvRO, ro), "unknown_driver")
	// Unregistered host.
	wantCode(t, v.E.AdmitHostSeat(bg, "host_nope", id, drvRO, ro), "unknown_host")
	if deniedHost(v, "seat.admit.denied", hostB) != 2 || deniedHost(v, "seat.admit.denied", "host_nope") != 1 {
		t.Fatalf("refusals must be audited against the calling host: host_b %d host_nope %d", deniedHost(v, "seat.admit.denied", hostB), deniedHost(v, "seat.admit.denied", "host_nope"))
	}
	// A write seat: only on the task's home host, and only with write authority.
	wantCode(t, v.E.AdmitHostSeat(bg, hostB, id, "remote-only-driver", harness.Authority{WriteScope: []string{"src/"}}), "fence_wrong_host")
	// The home host runs the write seat, judged by what host_local advertised (the daemon's own drivers).
	if err := v.E.AdmitHostSeat(bg, hostLocal, id, drvRO, harness.Authority{WriteScope: []string{"src/"}}); err != nil {
		t.Fatalf("the home host's write seat: %v", err)
	}
	scout, _ := ungatedScout(t, v, "AD-RO")
	wantCode(t, v.E.AdmitHostSeat(bg, hostB, scout, "remote-only-driver", harness.Authority{WriteScope: []string{"src/"}}), "no_write_authority")
	wantCode(t, v.E.AdmitHostSeat(bg, hostB, "task_nope", drvRO, ro), "unknown_task")
	if deniedHost(v, "seat.admit.denied", hostB) != 4 { // + the wrong-host write seat and the task without write authority
		t.Fatalf("host_b denials: %d", deniedHost(v, "seat.admit.denied", hostB))
	}
}

// (c) A dispatched seat carries its metadata to the host it was placed on, and
// host selection offloads to the idle host while the Lead holds host_local.
func TestDispatchPersistsMetadataAndListPlacedSeats(t *testing.T) {
	v := New(t)
	id := verifierSetup(t, v, "DP-1")
	remoteHost(t, v, hostB, 4, readOnlyCaps)
	slot := dispatchVerifier(t, v, id)
	if slot.HostID != hostB || slot.LeaseEpoch != 1 || slot.SnapshotRef != "sha1" || !slot.ReadOnly {
		t.Fatalf("the verifier must be offloaded to the idle host: %+v", slot)
	}

	got, err := v.E.ListPlacedSeats(bg, hostB)
	must(t, err)
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	p := got[0]
	if p.SlotID != slot.SlotID || p.TaskID != id || p.ProjectID != ProjA || p.HomeHostID != hostLocal || p.SeatID != "verifier" || p.Role != "verifier" || p.DriverID != drvRO ||
		p.Model != "model-x" || p.Thinking != "high" || p.LeaseEpoch != 1 || p.SnapshotRef != "sha1" || p.ReviewIndex != 1 || p.ReviewTotal != 1 || p.BaseCommit != "base0" ||
		p.Branch != "wolong/t" || strings.Join(p.ChangedFiles, ",") != "a.go,b/c.go" || p.RefKind != "issue" || p.RefID != "DP-1" || p.TaskTitle == "" || p.StartedAt == 0 {
		t.Fatalf("placed seat: %+v", p)
	}
	if mine, err := v.E.ListPlacedSeats(bg, hostLocal); err != nil || len(mine) != 0 {
		t.Fatalf("host_local holds only its Lead, which is not a placed read-only seat: %+v %v", mine, err)
	}
	wantCode(t, errOf(v.E.ListPlacedSeats(bg, "host_nope")), "unknown_host")

	// Callers that pass no metadata place exactly the seat they always did.
	plain, err := v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "extra", DriverID: drvRO, SnapshotRef: "sha1"})
	must(t, err)
	got, err = v.E.ListPlacedSeats(bg, plain.HostID)
	must(t, err)
	found := false
	for _, s := range got {
		if s.SlotID == plain.SlotID {
			found = true
			if s.Role != "" || s.Model != "" || s.Thinking != "" || s.ReviewIndex != 0 || s.ReviewTotal != 0 || s.BaseCommit != "" || s.LeaseEpoch != 1 {
				t.Fatalf("%+v", s)
			}
		}
	}
	if !found {
		t.Fatal("the plain seat is not listed")
	}
	if n := v.Count(`SELECT COUNT(*) FROM seat_dispatches WHERE task_id=?`, id); n != 2 {
		t.Fatalf("%d dispatch rows", n)
	}

	// Released seats are not listed again.
	must(t, v.E.ReleaseHostSeat(bg, hostB, slot.SlotID))
	got, err = v.E.ListPlacedSeats(bg, hostB)
	must(t, err)
	for _, s := range got {
		if s.SlotID == slot.SlotID {
			t.Fatal("a released seat is still placed")
		}
	}
}

func TestDispatchMetadataValidationAndEpochFence(t *testing.T) {
	v := New(t)
	id := verifierSetup(t, v, "DV-1")
	remoteHost(t, v, hostB, 4, readOnlyCaps)
	d := func(mut func(*contract.SeatDispatchRequest)) error {
		r := contract.SeatDispatchRequest{TaskID: id, SeatID: "s", DriverID: drvRO, SnapshotRef: "sha1"}
		mut(&r)
		_, err := v.E.DispatchReadOnlySeat(bg, r)
		return err
	}
	wantCode(t, d(func(r *contract.SeatDispatchRequest) { r.ReviewIndex, r.ReviewTotal = 3, 2 }), "bad_review_position")
	wantCode(t, d(func(r *contract.SeatDispatchRequest) { r.ReviewIndex, r.ReviewTotal = 0, 2 }), "bad_review_position")
	wantCode(t, d(func(r *contract.SeatDispatchRequest) { r.ReviewIndex = -1 }), "bad_review_position")
	wantCode(t, d(func(r *contract.SeatDispatchRequest) { r.Model = strings.Repeat("m", 65) }), "text_too_large")
	wantCode(t, d(func(r *contract.SeatDispatchRequest) { r.Role = "a\x00b" }), "bad_text")
	wantCode(t, d(func(r *contract.SeatDispatchRequest) { r.LeaseEpoch = 2 }), "fence_stale_epoch")
	if v.Count(`SELECT COUNT(*) FROM seat_slots WHERE seat_id='s'`) != 0 {
		t.Fatal("a refused dispatch left a slot behind")
	}
	if err := d(func(r *contract.SeatDispatchRequest) { r.LeaseEpoch = 1; r.ReviewIndex, r.ReviewTotal = 2, 2 }); err != nil {
		t.Fatal(err)
	}
}

// A host reaches DispatchReadOnlySeatFrom: only the task's home host (or any live
// host while the task still has no home) places seats.
func TestDispatchReadOnlySeatFromIsHostBound(t *testing.T) {
	v := New(t)
	id := verifierSetup(t, v, "DF-1")
	remoteHost(t, v, hostB, 4, readOnlyCaps)
	remoteHost(t, v, hostC, 4, readOnlyCaps)
	req := contract.SeatDispatchRequest{TaskID: id, SeatID: "verifier", DriverID: drvRO, SnapshotRef: "sha1"}
	_, err := v.E.DispatchReadOnlySeatFrom(bg, hostB, req)
	wantCode(t, err, "fence_wrong_host")
	_, err = v.E.DispatchReadOnlySeatFrom(bg, "host_nope", req)
	wantCode(t, err, "unknown_host")
	if _, err := v.E.DispatchReadOnlySeatFrom(bg, hostLocal, req); err != nil {
		t.Fatalf("the home host must place its seats: %v", err)
	}
	// A task with no home yet (a scout's) is open to any live host.
	scout, _ := ungatedScout(t, v, "DF-S")
	if _, err := v.E.DispatchReadOnlySeatFrom(bg, hostC, contract.SeatDispatchRequest{TaskID: scout, SeatID: contract.ScoutSeatID, DriverID: drvRO, SnapshotRef: "head"}); err != nil {
		t.Fatalf("any live host may scout: %v", err)
	}
	// ...but not a dead one.
	v.Clk.Advance(hbTimeout + time.Second)
	beat(t, v, hostLocal)
	must(t, v.E.HostCommand(bg, alice, hostB, contract.HostCmdDeclareDead, "gone"))
	_, err = v.E.DispatchReadOnlySeatFrom(bg, hostB, contract.SeatDispatchRequest{TaskID: scout, SeatID: "again", DriverID: drvRO, SnapshotRef: "head"})
	wantCode(t, err, "host_dead")
}

// (d) ReleaseHostSeat is host-bound.
func TestReleaseHostSeatIsHostBound(t *testing.T) {
	v := New(t)
	id := verifierSetup(t, v, "RL-1")
	running := v.Task("RL-2") // its Lead is running: the slot below is a real Lead slot
	remoteHost(t, v, hostB, 4, readOnlyCaps)
	remoteHost(t, v, hostC, 4, readOnlyCaps)
	slot := dispatchVerifier(t, v, id)
	if slot.HostID != hostB {
		t.Fatalf("fixture: %s", slot.HostID)
	}
	active := func() int {
		return v.Count(`SELECT COUNT(*) FROM seat_slots WHERE slot_id=? AND state='active'`, slot.SlotID)
	}

	wantCode(t, v.E.ReleaseHostSeat(bg, hostC, slot.SlotID), "slot_not_owned")
	if active() != 1 || deniedHost(v, "seat.release.denied", hostC) != 1 {
		t.Fatal("another host's release must be refused, audited and change nothing")
	}
	wantCode(t, v.E.ReleaseHostSeat(bg, hostC, "slot_nope"), "unknown_slot")
	wantCode(t, v.E.ReleaseHostSeat(bg, "", slot.SlotID), "missing_fields")

	// The Lead's slot is never released directly, not even by its host.
	leadSlot := v.Str(`SELECT slot_id FROM seat_slots WHERE task_id=? AND seat_id='lead' AND state='active'`, running)
	wantCode(t, v.E.ReleaseHostSeat(bg, hostLocal, leadSlot), "lead_slot_not_releasable")
	wantCode(t, v.E.ReleaseHostSeat(bg, hostB, leadSlot), "slot_not_owned")

	// The home host of the task releases the seat it dispatched elsewhere.
	if err := v.E.ReleaseHostSeat(bg, hostLocal, slot.SlotID); err != nil {
		t.Fatalf("the dispatching home host must be able to release: %v", err)
	}
	if active() != 0 {
		t.Fatal("not released")
	}
	// Idempotent, and a host releases what it holds.
	must(t, v.E.ReleaseHostSeat(bg, hostB, slot.SlotID))
	slot2 := dispatchVerifier(t, v, id)
	must(t, v.E.ReleaseHostSeat(bg, slot2.HostID, slot2.SlotID))
	if v.Count(`SELECT COUNT(*) FROM seat_slots WHERE slot_id=? AND state='released'`, slot2.SlotID) != 1 {
		t.Fatal("holder could not release its own slot")
	}
}

func deniedHost(v *Env, kind, host string) int {
	return v.Count(`SELECT COUNT(*) FROM events WHERE kind=? AND surface='host' AND channel=? AND outcome='denied'`, kind, host)
}

// (e) A host records a review only for a seat it holds; the home host reads the
// verdicts back from the ledger and the floor follows.
func TestRecordHostReviewVerdictIsHostBound(t *testing.T) {
	v := New(t)
	id, id2 := verifierSetup(t, v, "RV-1"), verifierSetup(t, v, "RV-2")
	remoteHost(t, v, hostB, 4, readOnlyCaps)
	remoteHost(t, v, hostC, 4, readOnlyCaps)
	slot := dispatchVerifier(t, v, id)
	if slot.HostID != hostB {
		t.Fatalf("fixture: %s", slot.HostID)
	}
	verdict := func(host string, mut ...func(*contract.ReviewVerdictRequest)) error {
		r := contract.ReviewVerdictRequest{TaskID: id, LeaseEpoch: 1, CommitSHA: "sha1", SeatID: "verifier", DriverID: drvRO, Model: "model-x", Verdict: contract.VerdictClean, Summary: "ok"}
		for _, m := range mut {
			m(&r)
		}
		return v.E.RecordHostReviewVerdict(bg, host, r)
	}
	reviews := func() int { return v.Count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=?`, id) }

	wantCode(t, verdict(hostC), "no_review_seat")                                                                     // never ran it
	wantCode(t, verdict(hostLocal), "no_review_seat")                                                                 // the home host is not the reviewer either
	wantCode(t, verdict("host_nope"), "unknown_host")                                                                 // not registered
	wantCode(t, verdict(hostB, func(r *contract.ReviewVerdictRequest) { r.SeatID = "reviewer-2" }), "no_review_seat") // not its seat
	wantCode(t, verdict(hostB, func(r *contract.ReviewVerdictRequest) { r.CommitSHA = "sha2" }), "review_commit_not_pinned")
	wantCode(t, verdict(hostB, func(r *contract.ReviewVerdictRequest) { r.LeaseEpoch = 2 }), "fence_stale_epoch")
	wantCode(t, verdict(hostB, func(r *contract.ReviewVerdictRequest) { r.Verdict = "great" }), "bad_verdict")
	if reviews() != 0 || deniedHost(v, "seat.review.denied", hostC) != 1 || deniedHost(v, "seat.review.denied", hostLocal) != 1 {
		t.Fatalf("refusals must record nothing but their audit: %d reviews", reviews())
	}
	// Still pending: nobody has reviewed.
	if _, _, st, _ := floor(v, id); st != string(contract.FloorPendingBeforeAcceptance) {
		t.Fatalf("floor %s", st)
	}
	wantCode(t, v.E.CompleteTask(bg, hostLocal, 1, id), "evidence_floor_unsatisfied")

	// Home host cannot be refused its reads, nobody else may read them.
	if rs, err := v.E.ListReviewVerdicts(bg, hostLocal, id, 1, "sha1"); err != nil || len(rs) != 0 {
		t.Fatalf("%+v %v", rs, err)
	}
	if err := verdict(hostB); err != nil {
		t.Fatalf("the seat's own host must be able to record: %v", err)
	}
	rs, err := v.E.ListReviewVerdicts(bg, hostLocal, id, 1, "sha1")
	must(t, err)
	if len(rs) != 1 || rs[0].SeatID != "verifier" || rs[0].Verdict != contract.VerdictClean || rs[0].CommitSHA != "sha1" || rs[0].LeaseEpoch != 1 || rs[0].DriverID != drvRO || rs[0].Model != "model-x" || rs[0].ReviewID == "" || rs[0].CreatedAt == 0 {
		t.Fatalf("%+v", rs)
	}
	if rs, _ := v.E.ListReviewVerdicts(bg, hostLocal, id, 1, "sha-other"); len(rs) != 0 {
		t.Fatalf("verdicts of another commit: %+v", rs)
	}
	if rs, _ := v.E.ListReviewVerdicts(bg, hostLocal, id, 2, "sha1"); len(rs) != 0 {
		t.Fatalf("verdicts of another epoch: %+v", rs)
	}
	_, err = v.E.ListReviewVerdicts(bg, hostB, id, 1, "sha1")
	wantCode(t, err, "fence_wrong_host")
	_, err = v.E.ListReviewVerdicts(bg, hostC, id, 1, "sha1")
	wantCode(t, err, "fence_wrong_host")
	_, err = v.E.ListReviewVerdicts(bg, "host_nope", id, 1, "sha1")
	wantCode(t, err, "unknown_host")
	_, err = v.E.ListReviewVerdicts(bg, hostLocal, id, 0, "sha1")
	wantCode(t, err, "missing_fields")
	_, err = v.E.ListReviewVerdicts(bg, hostLocal, "task_nope", 1, "sha1")
	wantCode(t, err, "unknown_task")

	// The ledger now says the floor is met: completion is driven by it.
	must(t, v.E.CompleteTask(bg, hostLocal, 1, id))

	// A released seat cannot speak any more.
	s2 := dispatchVerifier(t, v, id2)
	must(t, v.E.ReleaseHostSeat(bg, s2.HostID, s2.SlotID))
	wantCode(t, v.E.RecordHostReviewVerdict(bg, s2.HostID, contract.ReviewVerdictRequest{TaskID: id2, LeaseEpoch: 1, CommitSHA: "sha1", SeatID: "verifier", Verdict: contract.VerdictClean}), "no_review_seat")
}

// A dead host's seat can no longer record a review.
func TestRecordHostReviewVerdictRefusesDeadHost(t *testing.T) {
	v := New(t)
	id := verifierSetup(t, v, "RD-1")
	remoteHost(t, v, hostB, 4, readOnlyCaps)
	dispatchVerifier(t, v, id)
	v.Clk.Advance(hbTimeout + time.Second)
	beat(t, v, hostLocal)
	must(t, v.E.HostCommand(bg, alice, hostB, contract.HostCmdDeclareDead, "gone"))
	wantCode(t, v.E.RecordHostReviewVerdict(bg, hostB, contract.ReviewVerdictRequest{TaskID: id, LeaseEpoch: 1, CommitSHA: "sha1", SeatID: "verifier", Verdict: contract.VerdictClean}), "host_dead")
}

// (f) RecordHostSeatActivity refuses an unknown, dead or unrelated host.
func TestRecordHostSeatActivityIsHostBound(t *testing.T) {
	v := New(t)
	id := verifierSetup(t, v, "AC-1")
	remoteHost(t, v, hostB, 4, readOnlyCaps)
	remoteHost(t, v, hostC, 4, readOnlyCaps)
	remoteHost(t, v, "host_d", 4, readOnlyCaps)
	slot := dispatchVerifier(t, v, id)
	if slot.HostID != hostB {
		t.Fatalf("fixture: %s", slot.HostID)
	}
	lines := func(seat string) int {
		return v.Count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind='seat.activity.note' AND json_extract(detail,'$.seatId')=?`, id, seat)
	}
	wantCode(t, v.E.RecordHostSeatActivity(bg, "host_nope", id, "verifier", "note", "x"), "unknown_host")
	wantCode(t, v.E.RecordHostSeatActivity(bg, hostC, id, "verifier", "note", "x"), "no_seat_on_task")
	wantCode(t, v.E.RecordHostSeatActivity(bg, hostB, id, "lead", "note", "forged lead line"), "no_seat_on_task")
	wantCode(t, v.E.RecordHostSeatActivity(bg, hostB, id, "verifier", "NOT OK", "x"), "bad_activity_kind")
	wantCode(t, v.E.RecordHostSeatActivity(bg, hostB, "task_nope", "verifier", "note", "x"), "unknown_task")
	if lines("verifier")+lines("lead") != 0 {
		t.Fatal("a refused line was written")
	}
	must(t, v.E.RecordHostSeatActivity(bg, hostB, id, "verifier", "note", "reading\nthe diff"))
	must(t, v.E.RecordHostSeatActivity(bg, hostLocal, id, "lead", "note", "home host speaks for its seats"))
	if lines("verifier") != 1 || lines("lead") != 1 {
		t.Fatalf("lines: %d %d", lines("verifier"), lines("lead"))
	}
	if s := v.Str(`SELECT summary FROM events WHERE task_id=? AND kind='seat.activity.note' AND json_extract(detail,'$.seatId')='verifier'`, id); s != "reading the diff" {
		t.Fatalf("line %q", s)
	}
	// A dead host is refused even for a seat it once held.
	v.Clk.Advance(hbTimeout + time.Second)
	beat(t, v, hostLocal)
	must(t, v.E.HostCommand(bg, alice, hostB, contract.HostCmdDeclareDead, "gone"))
	wantCode(t, v.E.RecordHostSeatActivity(bg, hostB, id, "verifier", "note", "x"), "host_dead")
}

func TestReleaseHostSeatOnDeadHostSlotsAlreadyReleasedIsHarmless(t *testing.T) {
	v := New(t)
	id := verifierSetup(t, v, "DD-1")
	remoteHost(t, v, hostB, 4, readOnlyCaps)
	slot := dispatchVerifier(t, v, id)
	v.Clk.Advance(hbTimeout + time.Second)
	beat(t, v, hostLocal)
	must(t, v.E.HostCommand(bg, alice, hostB, contract.HostCmdDeclareDead, "gone"))
	if v.Count(`SELECT COUNT(*) FROM seat_slots WHERE slot_id=? AND state='active'`, slot.SlotID) != 0 {
		t.Fatal("fixture: declare_dead releases the host's slots")
	}
	must(t, v.E.ReleaseHostSeat(bg, hostB, slot.SlotID))
	if _, err := v.E.ListPlacedSeats(bg, hostB); err == nil {
		t.Fatal("a dead host lists nothing")
	} else {
		wantCode(t, err, "host_dead")
	}
}

// Host selection: least-used first, ties by host ID; AvoidHostID is a soft preference.
func TestDispatchHostSelection(t *testing.T) {
	v := New(t)
	id := verifierSetup(t, v, "HS-1")
	busy := v.Task("HS-2") // a second Lead keeps host_local busy: its slot is held while HS-1's is yielded
	_ = busy
	remoteHost(t, v, "host_zz", 4, readOnlyCaps)
	n := 0
	req := func(avoid string) contract.SeatDispatchRequest {
		n++
		return contract.SeatDispatchRequest{TaskID: id, SeatID: fmt.Sprintf("s%d", n), DriverID: drvRO, SnapshotRef: "sha1", AvoidHostID: avoid}
	}
	// host_local holds the Lead of HS-2 (used 1); host_zz is idle (used 0).
	if slots(v, hostLocal) != 1 || slots(v, "host_zz") != 0 {
		t.Fatalf("fixture: %d %d", slots(v, hostLocal), slots(v, "host_zz"))
	}
	s1, err := v.E.DispatchReadOnlySeat(bg, req(""))
	must(t, err)
	if s1.HostID != "host_zz" {
		t.Fatalf("least-used: %s", s1.HostID)
	}
	// host_zz now has 1 slot, host_local 1: a tie goes to the lower host ID.
	s2, err := v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "tie", DriverID: drvRO, SnapshotRef: "sha1"})
	must(t, err)
	if s2.HostID != hostLocal {
		t.Fatalf("tie must go to the lowest host ID: %s", s2.HostID)
	}
	// Avoiding host_zz moves the next seat off it although host_local is no less used.
	must(t, v.E.ReleaseSeat(bg, s2.SlotID))
	s3, err := v.E.DispatchReadOnlySeat(bg, req("host_zz"))
	must(t, err)
	if s3.HostID != hostLocal {
		t.Fatalf("avoid host_zz: %s", s3.HostID)
	}
	// ...but only softly: when the avoided host is the only one with room, it is used.
	setQuota(t, v, hostLocal, 2) // host_local: lead + s3 = full
	s4, err := v.E.DispatchReadOnlySeat(bg, req(hostLocal))
	must(t, err)
	if s4.HostID != "host_zz" {
		t.Fatalf("%s", s4.HostID)
	}
	must(t, v.E.UpdateHostQuota(bg, alice, "host_zz", 2, 100)) // host_zz: s1 + s4 = full
	_, err = v.E.DispatchReadOnlySeat(bg, req("host_zz"))
	wantCode(t, err, "host_quota_exhausted")
	must(t, v.E.ReleaseSeat(bg, s1.SlotID))
	s5, err := v.E.DispatchReadOnlySeat(bg, req("host_zz"))
	must(t, err)
	if s5.HostID != "host_zz" {
		t.Fatalf("an avoided host with room is still used when nothing else has: %s", s5.HostID)
	}
}

// The home host frees a remote seat by name when it no longer knows the slot id
// (a restart, a dispatch refused with seat_already_placed).
func TestReleaseHostTaskSeatByName(t *testing.T) {
	v := New(t)
	id := verifierSetup(t, v, "RL-3")
	remoteHost(t, v, hostB, 4, readOnlyCaps)
	remoteHost(t, v, hostC, 4, readOnlyCaps)
	slot := dispatchVerifier(t, v, id)
	if slot.HostID != hostB {
		t.Fatalf("fixture: %s", slot.HostID)
	}
	active := func() int {
		return v.Count(`SELECT COUNT(*) FROM seat_slots WHERE slot_id=? AND state='active'`, slot.SlotID)
	}

	wantCode(t, v.E.ReleaseHostTaskSeat(bg, hostC, id, "verifier"), "slot_not_owned")
	if active() != 1 {
		t.Fatal("another host released a seat of a task it neither owns nor runs")
	}
	wantCode(t, v.E.ReleaseHostTaskSeat(bg, hostLocal, id, "lead"), "lead_slot_not_releasable")
	wantCode(t, v.E.ReleaseHostTaskSeat(bg, hostLocal, "", "verifier"), "missing_fields")
	must(t, v.E.ReleaseHostTaskSeat(bg, hostLocal, id, "verifier"))
	if active() != 0 {
		t.Fatal("the home host could not release the seat by name")
	}
	must(t, v.E.ReleaseHostTaskSeat(bg, hostLocal, id, "verifier")) // already free: a no-op
	must(t, v.E.ReleaseHostTaskSeat(bg, hostLocal, id, "no_such_seat"))
	// the seat can be placed again
	if again := dispatchVerifier(t, v, id); again.SlotID == slot.SlotID {
		t.Fatal("the released slot was reused")
	}
}
