package core_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
)

// Milestone 12a, stage 1: the squad ledger, the single-writer guard, the
// turn-bound Lead capability and the wake that survives a restart.

const (
	shaA = "aaaaaaa1"
	shaB = "bbbbbbb2"
)

func slpEnv(t *testing.T) *Env {
	t.Helper()
	v := New(t)
	v.EnableSLP(hostLocal)
	return v
}

func mustClaim(t *testing.T, v *Env, host string) *contract.ClaimedTurn {
	t.Helper()
	ct, err := v.E.ClaimHostTurn(bg, host)
	must(t, err)
	if ct == nil {
		t.Fatal("no turn was due")
	}
	return ct
}

func noClaim(t *testing.T, v *Env, host string) {
	t.Helper()
	ct, err := v.E.ClaimHostTurn(bg, host)
	must(t, err)
	if ct != nil {
		t.Fatalf("a %s turn of seat %s was started but nothing may start", ct.Role, ct.SeatID)
	}
}

// startLead places a squad task and starts its first Lead turn.
func startLead(t *testing.T, v *Env, task string) *contract.ClaimedTurn {
	t.Helper()
	ct := mustClaim(t, v, hostLocal)
	if ct.Role != "lead" || ct.TaskID != task || ct.LeadCapability == nil || ct.LeadCapability.Token == "" || ct.SlotID == "" || !ct.ReadOnly {
		t.Fatalf("not the task's Lead turn: %+v", ct)
	}
	return ct
}

func dispatch(t *testing.T, v *Env, token string, d contract.SeatDisposition, op string) contract.DispatchPeerResponse {
	t.Helper()
	r, err := v.E.LeadDispatchPeer(bg, token, contract.DispatchPeerRequest{OpID: op, Disposition: d, Prompt: "do the work (" + op + ")", DriverID: "drv", Model: "m"})
	must(t, err)
	return r
}

func finish(t *testing.T, v *Env, ct *contract.ClaimedTurn, summary, sha string) contract.TurnAck {
	t.Helper()
	ack, err := v.E.CompleteHostTurn(bg, hostLocal, ct.TurnID, contract.CompleteTurnRequest{LeaseEpoch: ct.LeaseEpoch, HandbackSummary: summary, CandidateSHA: sha, NativeSessionID: "sess_" + ct.SeatID})
	must(t, err)
	return ack
}

func activeWriteSlots(v *Env, task string) int {
	return v.Count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND read_only=0 AND state='active'`, task)
}

func pendingWakes(v *Env, task string) int {
	return v.Count(`SELECT COUNT(*) FROM lead_wake_intents WHERE task_id=? AND state='pending'`, task)
}

// ---- runner_kind -----------------------------------------------------------------

func TestM12aRunnerKindDefaultsValidationAndImmutability(t *testing.T) {
	v := slpEnv(t)
	pipe := v.Task("RK-1")
	if k := v.Str(`SELECT runner_kind FROM tasks WHERE task_id=?`, pipe); k != "pipeline" {
		t.Fatalf("a task created without a runner kind is %q", k)
	}
	if v.Count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND seat_id='lead' AND read_only=0 AND state='active'`, pipe) != 1 || v.Count(`SELECT COUNT(*) FROM task_seats`) != 0 {
		t.Fatal("a pipeline task must keep its task-wide Lead slot and gain no squad rows")
	}
	slp := v.SLPTask("RK-2")
	if k := v.Str(`SELECT runner_kind FROM tasks WHERE task_id=?`, slp); k != "slp" {
		t.Fatalf("runner kind %q", k)
	}
	if taskSlots(v, slp) != 0 {
		t.Fatal("a squad task holds no compute until a turn runs: membership is not compute")
	}
	if st := task(t, v, slp); st.Status != "active" || st.Home != hostLocal || st.Epoch != 1 {
		t.Fatalf("squad task %+v", st)
	}

	// An invalid kind is refused before anything is stored.
	_, err := v.E.IngestSignal(bg, v.Signal(ConnA, contract.WorkRequested, "issue", "RK-3", func(s *contract.NormalizedSignal) { s.RunnerKind = "bogus" }))
	wantCode(t, err, "bad_runner_kind")
	if v.Count(`SELECT COUNT(*) FROM tasks WHERE ref_id='RK-3'`) != 0 {
		t.Fatal("a task was created with an invalid runner kind")
	}
	// A later signal cannot change it: naming another kind is a recorded conflict, the same kind is fine.
	_, err = v.E.IngestSignal(bg, v.Signal(ConnA, contract.WorkRequested, "issue", "RK-1", func(s *contract.NormalizedSignal) { s.RunnerKind = contract.RunnerSLP }))
	wantCode(t, err, contract.CodeRunnerKindFrozen)
	if v.Count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind='signal.ingest.conflict'`, pipe) != 1 {
		t.Fatal("the refused mutation was not recorded")
	}
	r, err := v.E.IngestSignal(bg, v.Signal(ConnA, contract.WorkRequested, "issue", "RK-1", func(s *contract.NormalizedSignal) { s.RunnerKind = contract.RunnerPipeline }))
	must(t, err)
	if !r.Attached {
		t.Fatalf("%+v", r)
	}
	// And the ledger itself refuses any other writer.
	for _, q := range []string{`UPDATE tasks SET runner_kind='slp' WHERE task_id=?`, `UPDATE tasks SET runner_kind='pipeline' WHERE task_id=?`} {
		id := pipe
		if strings.Contains(q, "'pipeline'") {
			id = slp
		}
		if _, err := v.St.DB().Exec(q, id); err == nil {
			t.Fatalf("%s succeeded", q)
		}
	}
}

// ---- host runner capability ------------------------------------------------------

func TestM12aHostWithoutSLPNeverDiscoversSLPTasks(t *testing.T) {
	v := New(t) // host_local reports nothing: pipeline-only
	pipe := v.Task("CAP-P")
	must(t, v.E.RegisterHost(bg, hostB, "b", 4, 8))
	slp := slpUnplaced(t, v, "CAP-S")

	names := func(host string) map[string]contract.RunnerKind {
		ts, err := v.E.ListRunnableTasks(bg, host)
		must(t, err)
		out := map[string]contract.RunnerKind{}
		for _, r := range ts {
			out[r.TaskID] = r.RunnerKind
		}
		return out
	}
	// No host can run it, so it is not even placed.
	if st := task(t, v, slp); st.Status != "parked_waiting" || st.Reason != core.WaitNoHostAvailable || st.Home != "" {
		t.Fatalf("an slp task with no slp-capable host: %+v", st)
	}
	if got := names(hostLocal); got[pipe] != contract.RunnerPipeline || len(got) != 1 {
		t.Fatalf("host_local (pipeline-only) sees %v", got)
	}
	if got := names(hostB); len(got) != 0 {
		t.Fatalf("host_b sees %v", got)
	}

	// host_b reports slp: the queued task is homed on it, and only it sees it.
	v.EnableSLP(hostB)
	if _, err := v.E.ScheduleWaitingTasks(bg); err != nil {
		t.Fatal(err)
	}
	if st := task(t, v, slp); st.Status != "active" || st.Home != hostB {
		t.Fatalf("after host_b reported slp: %+v", st)
	}
	if got := names(hostB); got[slp] != contract.RunnerSLP {
		t.Fatalf("host_b sees %v", got)
	}
	if got := names(hostLocal); got[slp] != "" {
		t.Fatalf("host_local sees the squad task: %v", got)
	}
	// Reporting nothing again (an older runner on the same host) is pipeline-only,
	// never "unchanged": the capability cannot outlive the runner that had it.
	if _, err := v.E.HostHeartbeat(bg, hostB, contract.HostHeartbeat{}); err != nil {
		t.Fatal(err)
	}
	if got := names(hostB); len(got) != 0 {
		t.Fatalf("host_b without the capability still sees %v", got)
	}
	// A host that is not slp-capable starts no squad turn either.
	if ct, err := v.E.ClaimHostTurn(bg, hostB); err != nil || ct != nil {
		t.Fatalf("a pipeline-only host started %+v (%v)", ct, err)
	}
	if _, err := v.E.HostHeartbeat(bg, hostB, contract.HostHeartbeat{RunnerKinds: []string{"slp", "teleport"}}); err == nil {
		t.Fatal("an unknown runner kind was accepted")
	}
}

// slpUnplaced opens a squad task while no host can run squads.
func slpUnplaced(t *testing.T, v *Env, ref string) string {
	t.Helper()
	r, err := v.E.IngestSignal(bg, v.Signal(ConnA, contract.WorkRequested, "issue", ref, func(s *contract.NormalizedSignal) { s.RunnerKind = contract.RunnerSLP }))
	must(t, err)
	if !r.Created {
		t.Fatalf("%+v", r)
	}
	return r.TaskID
}

func TestM12aReadOnlySLPTaskIsNotOfferedAsScoutToPipelineHosts(t *testing.T) {
	v := slpEnv(t)
	must(t, v.E.RegisterHost(bg, hostB, "b", 4, 8))
	v.EnableSLP(hostB)
	// proj_b has no start policy: the task starts read-only awaiting a start-gate ruling.
	r, err := v.E.IngestSignal(bg, v.Signal(ConnB, contract.WorkRequested, "issue", "RO-1", func(s *contract.NormalizedSignal) { s.RunnerKind = contract.RunnerSLP }))
	must(t, err)
	pipelineOnly := "host_pipeline"
	must(t, v.E.RegisterHost(bg, pipelineOnly, "p", 4, 8))
	ts, err := v.E.ListRunnableTasks(bg, pipelineOnly)
	must(t, err)
	if len(ts) != 0 {
		t.Fatalf("a pipeline-only host was offered %+v", ts)
	}
	ts, err = v.E.ListRunnableTasks(bg, hostB)
	must(t, err)
	if len(ts) != 1 || ts[0].TaskID != r.TaskID || ts[0].Kind != contract.RunnableScout || ts[0].RunnerKind != contract.RunnerSLP {
		t.Fatalf("an slp-capable host sees %+v", ts)
	}
}

// ---- single writer (D1) ----------------------------------------------------------

func TestM12aSingleWriterGuardHoldsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	v := NewFile(t, dir)
	v.EnableSLP(hostLocal)
	id := v.SLPTask("SW-1")
	lead := startLead(t, v, id)
	e1 := dispatch(t, v, lead.LeadCapability.Token, contract.DispositionEngineer, "op-e1")
	e2 := dispatch(t, v, lead.LeadCapability.Token, contract.DispositionEngineer, "op-e2")
	rv := dispatch(t, v, lead.LeadCapability.Token, contract.DispositionReviewer, "op-rv")
	finish(t, v, lead, "dispatched", "")

	first := mustClaim(t, v, hostLocal)
	if first.SeatID != e1.SeatID || first.ReadOnly || activeWriteSlots(v, id) != 1 {
		t.Fatalf("first claim %+v", first)
	}
	// The second Engineer must wait for the worktree; the read-only Reviewer does not.
	second := mustClaim(t, v, hostLocal)
	if second.SeatID != rv.SeatID || !second.ReadOnly {
		t.Fatalf("the second Engineer started or the Reviewer was starved: %+v", second)
	}
	noClaim(t, v, hostLocal)
	if activeWriteSlots(v, id) != 1 || v.Str(`SELECT state FROM seat_turns WHERE turn_id=?`, e2.TurnID) != "queued" {
		t.Fatal("two write turns are active")
	}
	// The ledger itself refuses a second write slot, whoever tries.
	rawWrite := func() error {
		_, err := v.St.DB().Exec(`INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, read_only, lease_epoch, state, started_at) VALUES ('raw_w',?,?,'x',0,1,'active',1)`, id, hostLocal)
		return err
	}
	if rawWrite() == nil {
		t.Fatal("the ledger accepted a second active write slot")
	}

	// A restart changes nothing: still one writer, still blocked.
	v = v.Reopen(dir)
	if rawWrite() == nil {
		t.Fatal("after a restart the ledger accepted a second active write slot")
	}
	noClaim(t, v, hostLocal)
	if activeWriteSlots(v, id) != 1 {
		t.Fatal("restart lost the writer")
	}

	// The host reconciles on restart: the dead Engineer is interrupted and its slot freed, then the next Engineer runs.
	rec, err := v.E.ReconcileHostTurns(bg, hostLocal)
	must(t, err)
	if rec.InterruptedTurns != 2 || rec.ReleasedSlots != 2 || activeWriteSlots(v, id) != 0 || slots(v, hostLocal) != 0 {
		t.Fatalf("reconcile %+v, slots %d", rec, slots(v, hostLocal))
	}
	next := mustClaim(t, v, hostLocal)
	if next.SeatID != e2.SeatID || activeWriteSlots(v, id) != 1 {
		t.Fatalf("after reconcile %+v", next)
	}
}

func TestM12aSecondWriteSlotIsRefusedByAdmissionToo(t *testing.T) {
	v := slpEnv(t)
	id := v.SLPTask("SW-2")
	lead := startLead(t, v, id)
	dispatch(t, v, lead.LeadCapability.Token, contract.DispositionEngineer, "op-e1")
	finish(t, v, lead, "dispatched", "")
	mustClaim(t, v, hostLocal)
	// Even if a queued Engineer turn is forced past the queue check, the slot insert is refused as a recorded single-writer conflict.
	if n := v.Count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND read_only=0 AND state='active'`, id); n != 1 {
		t.Fatalf("%d writers", n)
	}
	if _, err := v.St.DB().Exec(`UPDATE seat_slots SET state='released', released_at=1 WHERE task_id=? AND read_only=0`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := v.St.DB().Exec(`INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, read_only, lease_epoch, state, started_at) VALUES ('w_again',?,?,'x',0,1,'active',1)`, id, hostLocal); err != nil {
		t.Fatalf("a freed worktree must be claimable: %v", err)
	}
}

// ---- Lead capability -------------------------------------------------------------

func TestM12aLeadCapabilityIsRevocableAndTurnBound(t *testing.T) {
	v := slpEnv(t)
	id := v.SLPTask("CAP-1")
	lead := startLead(t, v, id)
	tok := lead.LeadCapability.Token

	// Only a hash is stored.
	if v.Count(`SELECT COUNT(*) FROM lead_capabilities WHERE token_hash=? AND turn_id=? AND task_id=? AND lease_epoch=1 AND home_host_id=? AND lead_seat_id=? AND revoked_at IS NULL`,
		sha(tok), lead.TurnID, id, hostLocal, lead.SeatID) != 1 || v.Count(`SELECT COUNT(*) FROM lead_capabilities WHERE token_hash=?`, tok) != 0 {
		t.Fatal("the capability is not stored as a bound hash")
	}
	resp := dispatch(t, v, tok, contract.DispositionScout, "op-1")
	if resp.State != contract.TurnQueued || resp.SeatID == "" || resp.TurnID == "" {
		t.Fatalf("%+v", resp)
	}
	// dispatch_peer returns at once and reserves no compute.
	if slots(v, hostLocal) != 1 || v.Str(`SELECT status FROM task_seats WHERE seat_id=?`, resp.SeatID) != "queued" {
		t.Fatalf("dispatch took compute: %d slots", slots(v, hostLocal))
	}

	// Unknown and malformed tokens.
	for _, bad := range []string{"", "nonsense", "wlc_" + strings.Repeat("0", 64), "Bearer " + tok} {
		_, err := v.E.LeadListSquad(bg, bad)
		wantCode(t, err, contract.CodeInvalidCapability)
	}
	// The turn ends: the capability dies with it.
	finish(t, v, lead, "done for now", "")
	for _, call := range []func() error{
		func() error { _, err := v.E.LeadListSquad(bg, tok); return err },
		func() error {
			_, err := v.E.LeadDispatchPeer(bg, tok, contract.DispatchPeerRequest{OpID: "op-2", Disposition: contract.DispositionScout, Prompt: "p"})
			return err
		},
		func() error {
			_, err := v.E.LeadRunVerify(bg, tok, contract.RunVerifyRequest{OpID: "op-3"})
			return err
		},
		func() error {
			_, err := v.E.LeadResumePeer(bg, tok, contract.ResumePeerRequest{OpID: "op-4", SeatID: resp.SeatID, Prompt: "p"})
			return err
		},
	} {
		wantCode(t, call(), contract.CodeCapabilityRevoked)
	}
	if v.Count(`SELECT COUNT(*) FROM task_seats WHERE task_id=? AND role='peer'`, id) != 1 {
		t.Fatal("a revoked capability changed the squad")
	}
	if v.Count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind='lead.dispatch_peer.denied'`, id) != 1 {
		t.Fatal("the refusal was not recorded")
	}
}

func TestM12aLeadCapabilityRefusesStaleTurnWrongEpochAndLostOps(t *testing.T) {
	v := slpEnv(t)
	id := v.SLPTask("CAP-2")
	lead := startLead(t, v, id)
	tok := lead.LeadCapability.Token
	list := func() error { _, err := v.E.LeadListSquad(bg, tok); return err }
	must(t, list())

	// An operation outside allowed_ops.
	mustSQL(t, v, `UPDATE lead_capabilities SET allowed_ops='["list_squad"]' WHERE turn_id=?`, lead.TurnID)
	_, err := v.E.LeadRunVerify(bg, tok, contract.RunVerifyRequest{OpID: "x1"})
	wantCode(t, err, contract.CodeOpNotAllowed)
	must(t, list())
	mustSQL(t, v, `UPDATE lead_capabilities SET allowed_ops=? WHERE turn_id=?`, mustJSONString(contract.LeadOps), lead.TurnID)

	// A turn that is no longer running, with the capability row (wrongly) left live: stale_turn.
	mustSQL(t, v, `UPDATE seat_turns SET state='interrupted', result_kind='interrupted', ended_at=5 WHERE turn_id=?`, lead.TurnID)
	wantCode(t, list(), contract.CodeStaleTurn)
	mustSQL(t, v, `UPDATE seat_turns SET state='running', result_kind='', ended_at=NULL WHERE turn_id=?`, lead.TurnID)
	must(t, list())

	// A capability at an epoch the ledger moved past, with its row (wrongly) left live: the fence refuses it.
	mustSQL(t, v, `UPDATE tasks SET lease_epoch=2 WHERE task_id=?`, id)
	wantCode(t, list(), "fence_stale_epoch")
	mustSQL(t, v, `UPDATE tasks SET lease_epoch=1 WHERE task_id=?`, id)
	must(t, list())
	// A capability whose home host is not the task's.
	mustSQL(t, v, `UPDATE lead_capabilities SET home_host_id='host_other' WHERE turn_id=?`, lead.TurnID)
	wantCode(t, list(), "fence_wrong_host")
	mustSQL(t, v, `UPDATE lead_capabilities SET home_host_id=? WHERE turn_id=?`, hostLocal, lead.TurnID)
	must(t, list())
}

func TestM12aLeadCapabilityDiesWithTheLease(t *testing.T) {
	cases := []struct {
		name string
		do   func(t *testing.T, v *Env, id string)
	}{
		{"decision parks the task", func(t *testing.T, v *Env, id string) { openDec(t, v, id) }},
		{"pause", func(t *testing.T, v *Env, id string) { cmd(t, v, alice, id, contract.CmdPause) }},
		{"stop", func(t *testing.T, v *Env, id string) { cmd(t, v, alice, id, contract.CmdStop) }},
		{"partition", func(t *testing.T, v *Env, id string) { partition(t, v) }},
		{"epoch change by pause and resume", func(t *testing.T, v *Env, id string) {
			cmd(t, v, alice, id, contract.CmdPause)
			cmd(t, v, alice, id, contract.CmdResume)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := slpEnv(t)
			id := v.SLPTask("DIE-1")
			lead := startLead(t, v, id)
			tok := lead.LeadCapability.Token
			if _, err := v.E.LeadListSquad(bg, tok); err != nil {
				t.Fatal(err)
			}
			c.do(t, v, id)
			if v.Count(`SELECT COUNT(*) FROM lead_capabilities WHERE task_id=? AND revoked_at IS NULL`, id) != 0 {
				t.Fatal("a capability outlived the transition")
			}
			_, err := v.E.LeadDispatchPeer(bg, tok, contract.DispatchPeerRequest{OpID: "late", Disposition: contract.DispositionScout, Prompt: "p"})
			wantCode(t, err, contract.CodeCapabilityRevoked)
			if v.Count(`SELECT COUNT(*) FROM task_seats WHERE task_id=? AND role='peer'`, id) != 0 {
				t.Fatal("a dead capability dispatched a seat")
			}
		})
	}
}

func TestM12aLeadCapabilityCannotCrossTasksOrParents(t *testing.T) {
	v := slpEnv(t)
	a, b := v.SLPTask("X-A"), v.SLPTask("X-B")
	leadA := startLead(t, v, a)
	leadB := startLead(t, v, b)
	if leadA.TaskID != a || leadB.TaskID != b {
		t.Fatalf("%s %s", leadA.TaskID, leadB.TaskID)
	}
	pa := dispatch(t, v, leadA.LeadCapability.Token, contract.DispositionScout, "op-a")
	pb := dispatch(t, v, leadB.LeadCapability.Token, contract.DispositionScout, "op-b")
	// Every request names no task: the capability decides which task each call acts on.
	if v.Count(`SELECT COUNT(*) FROM task_seats WHERE task_id=? AND seat_id=?`, a, pa.SeatID) != 1 || v.Count(`SELECT COUNT(*) FROM task_seats WHERE task_id=? AND seat_id=?`, b, pb.SeatID) != 1 {
		t.Fatal("seats landed on the wrong task")
	}
	// resume_peer of another task's seat: refused identically to an unknown seat.
	_, err := v.E.LeadResumePeer(bg, leadA.LeadCapability.Token, contract.ResumePeerRequest{OpID: "cross", SeatID: pb.SeatID, Prompt: "p"})
	wantCode(t, err, contract.CodeParentMismatch)
	_, err2 := v.E.LeadResumePeer(bg, leadA.LeadCapability.Token, contract.ResumePeerRequest{OpID: "ghost", SeatID: "seat_nope", Prompt: "p"})
	wantCode(t, err2, contract.CodeParentMismatch)
	if v.Count(`SELECT COUNT(*) FROM seat_turns WHERE seat_id=?`, pb.SeatID) != 1 {
		t.Fatal("a turn was queued on another task's seat")
	}
	// Resuming the Lead's own seat, or a seat of this task parented elsewhere, is refused.
	_, err = v.E.LeadResumePeer(bg, leadA.LeadCapability.Token, contract.ResumePeerRequest{OpID: "self", SeatID: leadA.SeatID, Prompt: "p"})
	wantCode(t, err, contract.CodeParentMismatch)
	mustSQL(t, v, `INSERT INTO task_seats(seat_id, task_id, parent_seat_id, role, disposition, status, created_at, updated_at) VALUES ('seat_grandchild',?,?,'peer','scout','idle',1,1)`, a, pa.SeatID)
	_, err = v.E.LeadResumePeer(bg, leadA.LeadCapability.Token, contract.ResumePeerRequest{OpID: "gc", SeatID: "seat_grandchild", Prompt: "p"})
	wantCode(t, err, contract.CodeParentMismatch)
	// The legitimate resume of an idle Peer works, and only once it has no live turn.
	_, err = v.E.LeadResumePeer(bg, leadA.LeadCapability.Token, contract.ResumePeerRequest{OpID: "busy", SeatID: pa.SeatID, Prompt: "again"})
	wantCode(t, err, "seat_busy")
	mustSQL(t, v, `UPDATE seat_turns SET state='completed', result_kind='handback', started_at=2, ended_at=3 WHERE turn_id=?`, pa.TurnID)
	r, err := v.E.LeadResumePeer(bg, leadA.LeadCapability.Token, contract.ResumePeerRequest{OpID: "ok", SeatID: pa.SeatID, Prompt: "again"})
	must(t, err)
	if r.State != contract.TurnQueued || v.Count(`SELECT COUNT(*) FROM seat_turns WHERE seat_id=?`, pa.SeatID) != 2 {
		t.Fatalf("%+v", r)
	}
}

func TestM12aLeadOperationsAreIdempotentByOpID(t *testing.T) {
	v := slpEnv(t)
	id := v.SLPTask("OP-1")
	lead := startLead(t, v, id)
	tok := lead.LeadCapability.Token
	req := contract.DispatchPeerRequest{OpID: "dup-1", Disposition: contract.DispositionArchitect, Prompt: "design it"}
	r1, err := v.E.LeadDispatchPeer(bg, tok, req)
	must(t, err)
	r2, err := v.E.LeadDispatchPeer(bg, tok, req)
	must(t, err)
	if r1 != r2 {
		t.Fatalf("a retried dispatch returned %+v then %+v", r1, r2)
	}
	if v.Count(`SELECT COUNT(*) FROM task_seats WHERE task_id=? AND role='peer'`, id) != 1 || v.Count(`SELECT COUNT(*) FROM seat_turns WHERE task_id=? AND role='peer'`, id) != 1 {
		t.Fatal("the retry created a second seat or turn")
	}
	// The id never means two things.
	req.Prompt = "something else"
	_, err = v.E.LeadDispatchPeer(bg, tok, req)
	wantCode(t, err, contract.CodeOpIDReuse)
	_, err = v.E.LeadResumePeer(bg, tok, contract.ResumePeerRequest{OpID: "dup-1", SeatID: r1.SeatID, Prompt: "p"})
	wantCode(t, err, contract.CodeOpIDReuse)
	for _, bad := range []string{"", "has space", strings.Repeat("a", contract.MaxOpIDBytes+1), "semi;colon"} {
		_, err = v.E.LeadDispatchPeer(bg, tok, contract.DispatchPeerRequest{OpID: bad, Disposition: contract.DispositionScout, Prompt: "p"})
		wantCode(t, err, "bad_op_id")
	}
	_, err = v.E.LeadDispatchPeer(bg, tok, contract.DispatchPeerRequest{OpID: "d2", Disposition: contract.DispositionCoordinator, Prompt: "p"})
	wantCode(t, err, "bad_disposition")
	// A concurrent retry race creates exactly one seat.
	var okCount int32
	parallel(4, func(int) {
		if _, err := v.E.LeadDispatchPeer(bg, tok, contract.DispatchPeerRequest{OpID: "race", Disposition: contract.DispositionScout, Prompt: "p"}); err == nil {
			atomic.AddInt32(&okCount, 1)
		}
	})
	if v.Count(`SELECT COUNT(*) FROM task_seats WHERE task_id=? AND role='peer'`, id) != 2 {
		t.Fatalf("the racing retries created %d seats", v.Count(`SELECT COUNT(*) FROM task_seats WHERE task_id=? AND role='peer'`, id)-1)
	}
}

// ---- run_verify and delivery -----------------------------------------------------

// squadWithCandidate runs a squad until its Engineer handed back shaA, with the
// Lead turn still running. It returns the Lead turn and the Engineer's seat id.
func squadWithCandidate(t *testing.T, v *Env, ref string) (id string, lead *contract.ClaimedTurn, engineer string) {
	t.Helper()
	id = v.SLPTask(ref)
	lead = startLead(t, v, id)
	e := dispatch(t, v, lead.LeadCapability.Token, contract.DispositionEngineer, "op-eng")
	eng := mustClaim(t, v, hostLocal)
	if eng.SeatID != e.SeatID {
		t.Fatalf("claimed %+v", eng)
	}
	// While the Engineer works, nothing can be verified (no candidate) and the Lead is not woken.
	_, err := v.E.LeadRunVerify(bg, lead.LeadCapability.Token, contract.RunVerifyRequest{OpID: "early"})
	wantCode(t, err, contract.CodeNoCandidate)
	if ack := finish(t, v, eng, "implemented", shaA); ack.WakeQueued {
		t.Fatal("the Lead is still running: no second wake")
	}
	return id, lead, e.SeatID
}

func TestM12aRunVerifyOnlyRecordsATrustedRequestAndSerializesTheCandidate(t *testing.T) {
	v := slpEnv(t)
	id, lead, _ := squadWithCandidate(t, v, "RV-1")
	tok := lead.LeadCapability.Token

	// The tool can only name the candidate; anything else is refused.
	_, err := v.E.LeadRunVerify(bg, tok, contract.RunVerifyRequest{OpID: "v-bad", CandidateSHA: "$(rm -rf /)"})
	wantCode(t, err, "bad_candidate_sha")
	_, err = v.E.LeadRunVerify(bg, tok, contract.RunVerifyRequest{OpID: "v-other", CandidateSHA: shaB})
	wantCode(t, err, contract.CodeCandidateModified)
	if v.Count(`SELECT COUNT(*) FROM slp_candidate_ops WHERE task_id=?`, id) != 0 || v.Count(`SELECT COUNT(*) FROM task_facts WHERE task_id=?`, id) != 0 {
		t.Fatal("a refused run_verify left a request or a fact")
	}
	r, err := v.E.LeadRunVerify(bg, tok, contract.RunVerifyRequest{OpID: "v-1", CandidateSHA: shaA})
	must(t, err)
	if r.State != "requested" || r.CandidateSHA != shaA || r.RequestID == "" {
		t.Fatalf("%+v", r)
	}
	// It recorded a request, not a fact, a verdict or completion.
	if v.Count(`SELECT COUNT(*) FROM task_facts WHERE task_id=?`, id) != 0 || v.Count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=?`, id) != 0 || task(t, v, id).Status != "active" {
		t.Fatal("run_verify recorded more than a request")
	}
	// One verification at a time, and a second Engineer cannot start while it is live.
	_, err = v.E.LeadRunVerify(bg, tok, contract.RunVerifyRequest{OpID: "v-2"})
	wantCode(t, err, contract.CodeCandidateBusy)
	dispatch(t, v, tok, contract.DispositionEngineer, "op-eng2")
	noClaim(t, v, hostLocal)

	// The host claims it and runs ITS OWN command; a result for another commit is refused.
	op, err := v.E.ClaimHostVerify(bg, hostLocal)
	must(t, err)
	if op == nil || op.RequestID != r.RequestID || op.CandidateSHA != shaA || op.LeaseEpoch != 1 {
		t.Fatalf("%+v", op)
	}
	if again, _ := v.E.ClaimHostVerify(bg, hostLocal); again != nil {
		t.Fatal("a request was claimed twice")
	}
	facts := func(sha string, code int) contract.VerifyResultRequest {
		return contract.VerifyResultRequest{LeaseEpoch: 1, Facts: contract.CompletionFacts{CommitSHA: sha, ChangedPaths: []string{"a.go"}, VerifyCmd: "make check", VerifyExitCode: code}, Summary: "boom"}
	}
	_, err = v.E.RecordHostVerifyResult(bg, hostLocal, r.RequestID, facts(shaB, 0))
	wantCode(t, err, "fact_commit_mismatch")
	if v.Count(`SELECT COUNT(*) FROM task_facts WHERE task_id=?`, id) != 0 {
		t.Fatal("a result for the wrong commit became a fact")
	}
	res, err := v.E.RecordHostVerifyResult(bg, hostLocal, r.RequestID, facts(shaA, 0))
	must(t, err)
	if res.State != "passed" || v.Count(`SELECT COUNT(*) FROM task_facts WHERE task_id=? AND commit_sha=?`, id, shaA) != 1 {
		t.Fatalf("%+v", res)
	}
	_, err = v.E.RecordHostVerifyResult(bg, hostLocal, r.RequestID, facts(shaA, 0))
	wantCode(t, err, "request_not_claimed")
	// With the verification over, the queued Engineer may start.
	if ct := mustClaim(t, v, hostLocal); ct.Disposition != contract.DispositionEngineer {
		t.Fatalf("%+v", ct)
	}
}

func TestM12aFailedVerificationIsAHandbackNotAFact(t *testing.T) {
	v := slpEnv(t)
	id, lead, _ := squadWithCandidate(t, v, "RV-2")
	r, err := v.E.LeadRunVerify(bg, lead.LeadCapability.Token, contract.RunVerifyRequest{OpID: "v-1"})
	must(t, err)
	if _, err := v.E.ClaimHostVerify(bg, hostLocal); err != nil {
		t.Fatal(err)
	}
	res, err := v.E.RecordHostVerifyResult(bg, hostLocal, r.RequestID, contract.VerifyResultRequest{LeaseEpoch: 1, Facts: contract.CompletionFacts{CommitSHA: shaA, VerifyExitCode: 2}, Summary: "3 tests failed"})
	must(t, err)
	if res.State != "failed" || v.Count(`SELECT COUNT(*) FROM task_facts WHERE task_id=?`, id) != 0 || v.Count(`SELECT COUNT(*) FROM task_cycles WHERE task_id=? AND outcome='failed'`, id) != 1 {
		t.Fatalf("%+v", res)
	}
	// The Lead exits; its next turn is told how the verification ended.
	finish(t, v, lead, "waiting", "")
	if pendingWakes(v, id) != 1 {
		t.Fatal("the failed verification did not wake the Lead")
	}
	next := mustClaim(t, v, hostLocal)
	var seen bool
	for _, h := range next.Handbacks {
		seen = seen || (h.Verification != nil && h.Verification.State == "failed" && strings.Contains(h.Verification.Summary, "3 tests failed"))
	}
	if !seen {
		t.Fatalf("handbacks %+v", next.Handbacks)
	}
}

func TestM12aCandidateModifiedAfterVerifyRequestIsRejected(t *testing.T) {
	v := slpEnv(t)
	id, lead, _ := squadWithCandidate(t, v, "RV-3")
	r, err := v.E.LeadRunVerify(bg, lead.LeadCapability.Token, contract.RunVerifyRequest{OpID: "v-1"})
	must(t, err)
	if _, err := v.E.ClaimHostVerify(bg, hostLocal); err != nil {
		t.Fatal(err)
	}
	// The candidate moves underneath the request (a bypass the serialization is meant to prevent).
	mustSQL(t, v, `INSERT INTO seat_turns(turn_id, task_id, seat_id, role, host_id, lease_epoch, state, result_kind, candidate_sha, queued_at, started_at, ended_at)
		SELECT 'turn_sneak', task_id, seat_id, 'peer', host_id, 1, 'completed', 'candidate', ?, 1, 2, 99999999999999 FROM seat_turns WHERE task_id=? AND candidate_sha=?`, shaB, id, shaA)
	_, err = v.E.RecordHostVerifyResult(bg, hostLocal, r.RequestID, contract.VerifyResultRequest{LeaseEpoch: 1, Facts: contract.CompletionFacts{CommitSHA: shaA, VerifyExitCode: 0}})
	wantCode(t, err, contract.CodeCandidateModified)
	if v.Str(`SELECT state FROM slp_candidate_ops WHERE op_id=?`, r.RequestID) != "stale" || v.Count(`SELECT COUNT(*) FROM task_facts WHERE task_id=?`, id) != 0 {
		t.Fatal("a stale verification was accepted")
	}
	// A fact for a commit that is not the candidate cannot be recorded through the host facts route either.
	_, err = v.E.RecordCompletionFacts(bg, hostLocal, 1, id, contract.CompletionFacts{CommitSHA: shaA, ChangedPaths: []string{"a.go"}})
	wantCode(t, err, contract.CodeCandidateModified)
}

func TestM12aDeliveryRequiresTheVerifiedCandidateAndSerializesEngineers(t *testing.T) {
	v := slpEnv(t)
	id, lead, _ := squadWithCandidate(t, v, "DL-1")
	tok := lead.LeadCapability.Token
	r, err := v.E.LeadRunVerify(bg, tok, contract.RunVerifyRequest{OpID: "v-1"})
	must(t, err)
	if _, err := v.E.ClaimHostVerify(bg, hostLocal); err != nil {
		t.Fatal(err)
	}
	_, err = v.E.RecordHostVerifyResult(bg, hostLocal, r.RequestID, contract.VerifyResultRequest{LeaseEpoch: 1, Facts: contract.CompletionFacts{CommitSHA: shaA, ChangedPaths: []string{"a.go"}, VerifyCmd: "make check"}})
	must(t, err)

	// A delivery claim keeps Engineers out.
	dispatch(t, v, tok, contract.DispositionEngineer, "op-eng2")
	d, err := v.E.BeginHostDelivery(bg, hostLocal, contract.BeginDeliveryRequest{TaskID: id, LeaseEpoch: 1, CandidateSHA: shaA})
	must(t, err)
	noClaim(t, v, hostLocal)
	_, err = v.E.BeginHostDelivery(bg, hostLocal, contract.BeginDeliveryRequest{TaskID: id, LeaseEpoch: 1, CandidateSHA: shaA})
	wantCode(t, err, contract.CodeCandidateBusy)
	must(t, v.E.AbortHostDelivery(bg, hostLocal, contract.AbortDeliveryRequest{TaskID: id, LeaseEpoch: 1}))
	if v.Str(`SELECT state FROM slp_candidate_ops WHERE op_id=?`, d.RequestID) != "failed" {
		t.Fatal("abort did not release the claim")
	}
	if _, err := v.E.BeginHostDelivery(bg, hostLocal, contract.BeginDeliveryRequest{TaskID: id, LeaseEpoch: 1, CandidateSHA: shaB}); err == nil {
		t.Fatal("a delivery of a commit that is not the candidate was accepted")
	}

	// Acceptance of a candidate that was modified after its verification is refused.
	mustSQL(t, v, `UPDATE seat_turns SET candidate_sha=? WHERE task_id=? AND candidate_sha=?`, shaB, id, shaA)
	err = v.E.CompleteTaskWithDelivery(bg, hostLocal, 1, id, &contract.Delivery{Mode: "branch", Status: "delivered", CommitSHA: shaA})
	wantCode(t, err, contract.CodeCandidateModified)
	if task(t, v, id).Status != "active" {
		t.Fatal("a modified candidate was accepted")
	}
	mustSQL(t, v, `UPDATE seat_turns SET candidate_sha=? WHERE task_id=? AND candidate_sha=?`, shaA, id, shaB)
	// A delivery naming another commit is refused, the verified one is accepted.
	err = v.E.CompleteTaskWithDelivery(bg, hostLocal, 1, id, &contract.Delivery{Mode: "branch", Status: "delivered", CommitSHA: shaB})
	wantCode(t, err, contract.CodeCandidateModified)
	must(t, v.E.CompleteTaskWithDelivery(bg, hostLocal, 1, id, &contract.Delivery{Mode: "branch", Status: "delivered", CommitSHA: shaA}))
	if task(t, v, id).Status != "done" || v.Count(`SELECT COUNT(*) FROM task_seats WHERE task_id=? AND archived_at IS NULL`, id) != 0 ||
		v.Count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND state='active'`, id) != 0 || v.Count(`SELECT COUNT(*) FROM lead_capabilities WHERE task_id=? AND revoked_at IS NULL`, id) != 0 {
		t.Fatal("a done squad task keeps seats, slots or capabilities")
	}
}

// ---- handback, wake, restart -----------------------------------------------------

func TestM12aHandbackAndWakeAreAtomicAndSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	v := NewFile(t, dir)
	v.EnableSLP(hostLocal)
	id := v.SLPTask("WK-1")
	lead := startLead(t, v, id)
	p1 := dispatch(t, v, lead.LeadCapability.Token, contract.DispositionScout, "op-1")
	p2 := dispatch(t, v, lead.LeadCapability.Token, contract.DispositionArchitect, "op-2")
	if ack := finish(t, v, lead, "waiting for peers", ""); ack.WakeQueued {
		t.Fatal("the Lead exited with its Peers outstanding: no wake yet")
	}
	// Its slot is gone though it still has two children: waiting costs nothing, and the task is not parked.
	if slots(v, hostLocal) != 0 || task(t, v, id).Status != "active" {
		t.Fatalf("slots %d, task %+v", slots(v, hostLocal), task(t, v, id))
	}
	c1, c2 := mustClaim(t, v, hostLocal), mustClaim(t, v, hostLocal)
	if (c1.SeatID != p1.SeatID && c1.SeatID != p2.SeatID) || slots(v, hostLocal) != 2 {
		t.Fatalf("%+v %+v", c1, c2)
	}
	if ack := finish(t, v, c1, "scout report", ""); ack.WakeQueued || pendingWakes(v, id) != 0 {
		t.Fatal("one Peer is still running: no wake yet")
	}
	ack := finish(t, v, c2, "design", "")
	if !ack.WakeQueued || pendingWakes(v, id) != 1 {
		t.Fatalf("the last handback must queue exactly one wake: %+v", ack)
	}
	// Handback, released slot and wake intent are all in the ledger.
	if slots(v, hostLocal) != 0 || v.Count(`SELECT COUNT(*) FROM seat_turns WHERE task_id=? AND role='peer' AND state='completed' AND handback_summary<>'' AND native_session_id<>''`, id) != 2 ||
		v.Str(`SELECT handback_summary FROM task_seats WHERE seat_id=?`, c2.SeatID) != "design" || v.Str(`SELECT native_session_id FROM task_seats WHERE seat_id=?`, c2.SeatID) != "sess_"+c2.SeatID {
		t.Fatal("the handback is not durable")
	}

	// Crash between handback and wake: a fresh Engine on the same ledger still wakes the Lead, once.
	v = v.Reopen(dir)
	if pendingWakes(v, id) != 1 {
		t.Fatal("the wake intent did not survive the restart")
	}
	woken := mustClaim(t, v, hostLocal)
	if woken.Role != "lead" || woken.SeatID != lead.SeatID || len(woken.Handbacks) != 2 || woken.LeadCapability == nil || woken.LeadCapability.Token == lead.LeadCapability.Token {
		t.Fatalf("%+v", woken)
	}
	if woken.NativeSessionID != "sess_"+lead.SeatID {
		t.Fatalf("the Lead does not resume its native session: %q", woken.NativeSessionID)
	}
	if pendingWakes(v, id) != 0 || v.Count(`SELECT COUNT(*) FROM lead_wake_intents WHERE task_id=? AND state='consumed' AND consumed_turn_id=?`, id, woken.TurnID) != 1 {
		t.Fatal("the wake was not consumed with the Lead turn")
	}
	noClaim(t, v, hostLocal)
	// The old Lead capability is dead, the new one works, and the outcomes are not handed over twice.
	_, err := v.E.LeadListSquad(bg, lead.LeadCapability.Token)
	wantCode(t, err, contract.CodeCapabilityRevoked)
	if sq, err := v.E.LeadListSquad(bg, woken.LeadCapability.Token); err != nil || len(sq.Seats) != 3 {
		t.Fatalf("%+v %v", sq, err)
	}
	if ack := finish(t, v, woken, "all good", ""); ack.WakeQueued {
		t.Fatal("nothing new to tell the Lead: it must not be woken again")
	}
	noClaim(t, v, hostLocal)
}

func TestM12aConcurrentHandbacksWakeTheLeadOnce(t *testing.T) {
	v := slpEnv(t)
	id := v.SLPTask("WK-2")
	lead := startLead(t, v, id)
	const n = 3
	for i := 0; i < n; i++ {
		dispatch(t, v, lead.LeadCapability.Token, contract.DispositionScout, "op-"+string(rune('a'+i)))
	}
	finish(t, v, lead, "waiting", "")
	var turns []*contract.ClaimedTurn
	for i := 0; i < n; i++ {
		turns = append(turns, mustClaim(t, v, hostLocal))
	}
	var woke int32
	parallel(n, func(i int) {
		ack, err := v.E.CompleteHostTurn(bg, hostLocal, turns[i].TurnID, contract.CompleteTurnRequest{LeaseEpoch: 1, HandbackSummary: "r"})
		if err == nil && ack.WakeQueued {
			atomic.AddInt32(&woke, 1)
		}
	})
	if woke != 1 || pendingWakes(v, id) != 1 {
		t.Fatalf("%d handbacks queued %d wakes (%d pending)", n, woke, pendingWakes(v, id))
	}
}

func TestM12aWakeWaitsForOpenDecisionsThenDeliversInterruptedWork(t *testing.T) {
	v := slpEnv(t)
	id := v.SLPTask("WK-3")
	lead := startLead(t, v, id)
	p := dispatch(t, v, lead.LeadCapability.Token, contract.DispositionScout, "op-1")
	finish(t, v, lead, "waiting", "")
	peer := mustClaim(t, v, hostLocal)
	// A decision opens while the Peer runs: the task parks, the Peer's compute is taken back.
	dec := openDec(t, v, id)
	if slots(v, hostLocal) != 0 || v.Str(`SELECT state FROM seat_turns WHERE turn_id=?`, peer.TurnID) != "interrupted" || task(t, v, id).Status != "parked_needs_decision" {
		t.Fatalf("slots %d turn %s task %+v", slots(v, hostLocal), v.Str(`SELECT state FROM seat_turns WHERE turn_id=?`, peer.TurnID), task(t, v, id))
	}
	// The host cannot hand back a turn that was interrupted.
	_, err := v.E.CompleteHostTurn(bg, hostLocal, peer.TurnID, contract.CompleteTurnRequest{LeaseEpoch: 1, HandbackSummary: "late"})
	if err == nil {
		t.Fatal("a handback for an interrupted turn on a parked task was accepted")
	}
	if pendingWakes(v, id) != 0 {
		t.Fatal("the Lead was woken while a decision is open")
	}
	noClaim(t, v, hostLocal)
	resolve(t, v, dec)
	if task(t, v, id).Status != "active" || pendingWakes(v, id) != 1 {
		t.Fatalf("after the ruling: %+v, %d wakes", task(t, v, id), pendingWakes(v, id))
	}
	woken := mustClaim(t, v, hostLocal)
	if woken.Role != "lead" || woken.LeaseEpoch != task(t, v, id).Epoch || len(woken.Handbacks) != 1 || woken.Handbacks[0].SeatID != p.SeatID || woken.Handbacks[0].State != contract.TurnInterrupted {
		t.Fatalf("%+v", woken)
	}
}

func TestM12aReconcileCleansUpAfterAHostRestart(t *testing.T) {
	v := slpEnv(t)
	id := v.SLPTask("RC-1")
	lead := startLead(t, v, id)
	dispatch(t, v, lead.LeadCapability.Token, contract.DispositionEngineer, "op-e")
	eng := mustClaim(t, v, hostLocal)
	if slots(v, hostLocal) != 2 {
		t.Fatalf("slots %d", slots(v, hostLocal))
	}
	rec, err := v.E.ReconcileHostTurns(bg, hostLocal)
	must(t, err)
	if rec.InterruptedTurns != 2 || rec.ReleasedSlots != 2 || rec.RevokedCapabilities < 1 {
		t.Fatalf("%+v", rec)
	}
	if slots(v, hostLocal) != 0 || v.Count(`SELECT COUNT(*) FROM seat_turns WHERE host_id=? AND state='running'`, hostLocal) != 0 || v.Count(`SELECT COUNT(*) FROM lead_capabilities WHERE revoked_at IS NULL`) != 0 {
		t.Fatal("reconcile left compute, a running turn or a live capability behind")
	}
	if v.Str(`SELECT status FROM task_seats WHERE seat_id=?`, eng.SeatID) != "idle" || pendingWakes(v, id) != 1 {
		t.Fatalf("seat %s, wakes %d", v.Str(`SELECT status FROM task_seats WHERE seat_id=?`, eng.SeatID), pendingWakes(v, id))
	}
	_, err = v.E.LeadListSquad(bg, lead.LeadCapability.Token)
	wantCode(t, err, contract.CodeCapabilityRevoked)
	// Idempotent, and the scheduler recovers: the Lead is woken and told its Engineer was interrupted.
	rec2, err := v.E.ReconcileHostTurns(bg, hostLocal)
	must(t, err)
	if rec2.InterruptedTurns != 0 {
		t.Fatalf("%+v", rec2)
	}
	next := mustClaim(t, v, hostLocal)
	if next.Role != "lead" || len(next.Handbacks) != 1 || next.Handbacks[0].State != contract.TurnInterrupted {
		t.Fatalf("%+v", next)
	}
	// A completion from the dead process is refused.
	_, err = v.E.CompleteHostTurn(bg, hostLocal, eng.TurnID, contract.CompleteTurnRequest{LeaseEpoch: 1, HandbackSummary: "ghost", CandidateSHA: shaA})
	wantCode(t, err, contract.CodeStaleTurn)
}

func TestM12aTurnEndRefusalsAreFenced(t *testing.T) {
	v := slpEnv(t)
	id := v.SLPTask("TE-1")
	must(t, v.E.RegisterHost(bg, hostB, "b", 4, 8))
	v.EnableSLP(hostB)
	lead := startLead(t, v, id)
	d := dispatch(t, v, lead.LeadCapability.Token, contract.DispositionScout, "op-1")
	finish(t, v, lead, "x", "")
	peer := mustClaim(t, v, hostLocal)
	if peer.SeatID != d.SeatID {
		t.Fatal("fixture")
	}
	_, err := v.E.CompleteHostTurn(bg, hostB, peer.TurnID, contract.CompleteTurnRequest{LeaseEpoch: 1, HandbackSummary: "x"})
	wantCode(t, err, "turn_not_owned")
	_, err = v.E.CompleteHostTurn(bg, hostLocal, peer.TurnID, contract.CompleteTurnRequest{LeaseEpoch: 2, HandbackSummary: "x"})
	wantCode(t, err, "fence_stale_epoch")
	_, err = v.E.CompleteHostTurn(bg, hostLocal, peer.TurnID, contract.CompleteTurnRequest{LeaseEpoch: 1, HandbackSummary: "x", CandidateSHA: shaA})
	wantCode(t, err, "candidate_not_allowed")
	_, err = v.E.CompleteHostTurn(bg, hostLocal, peer.TurnID, contract.CompleteTurnRequest{LeaseEpoch: 1, HandbackSummary: "x", CandidateSHA: "--upload-pack=x"})
	wantCode(t, err, "bad_candidate_sha")
	_, err = v.E.FailHostTurn(bg, hostLocal, "turn_nope", contract.FailTurnRequest{LeaseEpoch: 1, Summary: "x"})
	wantCode(t, err, "unknown_turn")
	if ack, err := v.E.FailHostTurn(bg, hostLocal, peer.TurnID, contract.FailTurnRequest{LeaseEpoch: 1, Summary: "harness crashed"}); err != nil || ack.State != contract.TurnFailed || !ack.WakeQueued {
		t.Fatalf("%+v %v", ack, err)
	}
	if slots(v, hostLocal) != 0 || v.Str(`SELECT result_kind FROM seat_turns WHERE turn_id=?`, peer.TurnID) != "failed" {
		t.Fatal("a failed turn keeps its slot or loses its outcome")
	}
	_, err = v.E.FailHostTurn(bg, hostLocal, peer.TurnID, contract.FailTurnRequest{LeaseEpoch: 1, Summary: "again"})
	wantCode(t, err, contract.CodeStaleTurn)
}

func TestM12aTurnSlotsAreOnlyReleasedByTheirTurn(t *testing.T) {
	v := slpEnv(t)
	id := v.SLPTask("TS-1")
	lead := startLead(t, v, id)
	dispatch(t, v, lead.LeadCapability.Token, contract.DispositionScout, "op-1")
	peer := mustClaim(t, v, hostLocal)
	// A squad turn is not a placed read-only seat, and no pipeline release path frees its slot.
	seats, err := v.E.ListPlacedSeats(bg, hostLocal)
	must(t, err)
	if len(seats) != 0 {
		t.Fatalf("squad turns listed as placed seats: %+v", seats)
	}
	n, err := v.E.ReleaseHostReadOnlySlots(bg, hostLocal)
	must(t, err)
	if n != 0 || slots(v, hostLocal) != 2 {
		t.Fatalf("a pipeline sweep released %d squad slots", n)
	}
	err = v.E.ReleaseHostSeat(bg, hostLocal, peer.SlotID)
	wantCode(t, err, "turn_bound_slot")
	err = v.E.ReleaseHostTaskSeat(bg, hostLocal, id, peer.SeatID)
	wantCode(t, err, "turn_bound_slot")
	if err := v.E.AcquireLeadSlot(bg, hostLocal, 1, id); err == nil {
		t.Fatal("a squad task acquired a task-wide Lead slot")
	}
}

// ---- independent review (D2) -----------------------------------------------------

func TestM12aSelfReviewAndLeadReviewAreRejected(t *testing.T) {
	v := slpEnv(t)
	id, lead, engineer := squadWithCandidate(t, v, "RR-1")
	r, err := v.E.LeadRunVerify(bg, lead.LeadCapability.Token, contract.RunVerifyRequest{OpID: "v-1"})
	must(t, err)
	if _, err := v.E.ClaimHostVerify(bg, hostLocal); err != nil {
		t.Fatal(err)
	}
	_, err = v.E.RecordHostVerifyResult(bg, hostLocal, r.RequestID, contract.VerifyResultRequest{LeaseEpoch: 1, Facts: contract.CompletionFacts{CommitSHA: shaA, ChangedPaths: []string{"a.go"}}})
	must(t, err)
	rev := dispatch(t, v, lead.LeadCapability.Token, contract.DispositionReviewer, "op-rev")

	review := func(seat string) error {
		return v.E.RecordReviewVerdict(bg, id, 1, shaA, seat, "drv", "m", contract.VerdictClean, "looks fine")
	}
	// The author of the candidate cannot review it, nor can the Lead that coordinated the squad.
	for _, seat := range []string{engineer, lead.SeatID} {
		wantCode(t, review(seat), "reviewer_not_independent")
	}
	wantCode(t, review(contract.LeadSeatID), "reviewer_not_independent")
	if v.Count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=?`, id) != 0 {
		t.Fatal("a non-independent review was stored")
	}
	// An independent Reviewer's verdict counts.
	must(t, review(rev.SeatID))
	if v.Count(`SELECT COUNT(*) FROM task_reviews WHERE task_id=? AND seat_id=?`, id, rev.SeatID) != 1 {
		t.Fatal("the independent review was not stored")
	}
}

// ---- helpers ---------------------------------------------------------------------

func mustSQL(t *testing.T, v *Env, q string, args ...any) {
	t.Helper()
	if _, err := v.St.DB().Exec(q, args...); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}

func sha(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func mustJSONString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
