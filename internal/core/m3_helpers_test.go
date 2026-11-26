package core_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
)

// Milestone 3 test helpers. The fixture clock starts at a fixed instant and the
// engine defaults are: heartbeat timeout 30s, partition TTL 15m, archive grace
// 2m, purge retention 7d.
const (
	hbTimeout  = 30 * time.Second
	partTTL    = 15 * time.Minute
	archGrace  = 2 * time.Minute
	purgeAfter = 7 * 24 * time.Hour
	hostLocal  = "host_local"
	hostB      = "host_b"
	hostC      = "host_c"
)

var (
	alice = core.Caller{PrincipalID: Alice}
	bob   = core.Caller{PrincipalID: Bob}
	lead  = core.Caller{PrincipalID: Lead}
	carol = core.Caller{PrincipalID: Carol}
)

// wantCode asserts err is a core.Error with the given code.
func wantCode(t *testing.T, err error, code string) *core.Error {
	t.Helper()
	var ee *core.Error
	if !errors.As(err, &ee) {
		t.Fatalf("want core error %q, got %v", code, err)
	}
	if ee.Code != code {
		t.Fatalf("want code %q, got %q (%s)", code, ee.Code, ee.Message)
	}
	return ee
}

// tstate is a task's M3 ledger columns.
type tstate struct {
	Status, Tier, Home, Stop, Reason, FrozenFrom, Checkpoint string
	Epoch, Everstarted                                       int
	Deadline                                                 *int64
	Queued                                                   bool
	GraceSet                                                 bool
}

func task(t *testing.T, v *Env, id string) tstate {
	t.Helper()
	var s tstate
	var dl *int64
	var q, g int
	err := v.St.DB().QueryRow(`SELECT status, lifecycle_tier, home_host_id, COALESCE(stop_state,''), waiting_reason, COALESCE(frozen_from_status,''), COALESCE(checkpoint_ref,''),
		lease_epoch, ever_started, wait_deadline_at, queued_at IS NOT NULL, archive_grace_until IS NOT NULL FROM tasks WHERE task_id=?`, id).
		Scan(&s.Status, &s.Tier, &s.Home, &s.Stop, &s.Reason, &s.FrozenFrom, &s.Checkpoint, &s.Epoch, &s.Everstarted, &dl, &q, &g)
	if err != nil {
		t.Fatal(err)
	}
	s.Deadline, s.Queued, s.GraceSet = dl, q == 1, g == 1
	return s
}

func slots(v *Env, host string) int {
	return v.Count(`SELECT COUNT(*) FROM seat_slots WHERE host_id=? AND state='active'`, host)
}

func taskSlots(v *Env, taskID string) int {
	return v.Count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND state='active'`, taskID)
}

func events(v *Env, kind string) int {
	return v.Count(`SELECT COUNT(*) FROM events WHERE kind=?`, kind)
}

func taskEvents(v *Env, taskID, kind string) int {
	return v.Count(`SELECT COUNT(*) FROM events WHERE task_id=? AND kind=?`, taskID, kind)
}

// deniedBy counts audited denials of an action attributed to principal.
func deniedBy(v *Env, kindLike, principal string) int {
	return v.Count(`SELECT COUNT(*) FROM events WHERE kind=? AND principal_id=? AND outcome='denied'`, kindLike, principal)
}

func setQuota(t *testing.T, v *Env, host string, quota int) {
	t.Helper()
	must(t, v.E.UpdateHostQuota(bg, alice, host, quota, 100))
}

// beat heartbeats a host (liveness only).
func beat(t *testing.T, v *Env, host string) contract.HostHeartbeatAck {
	t.Helper()
	ack, err := v.E.HostHeartbeat(bg, host, contract.HostHeartbeat{})
	must(t, err)
	return ack
}

// addHost registers a second host with the given quota and keeps it fresh.
func addHost(t *testing.T, v *Env, id string, quota int) {
	t.Helper()
	must(t, v.E.RegisterHost(bg, id, id, quota, 100))
}

// openDec has the Lead open a routine decision on an existing task.
func openDec(t *testing.T, v *Env, taskID string) string {
	t.Helper()
	ref, err := v.E.OpenDecision(bg, lead, core.OpenDecisionRequest{TaskID: taskID, Escalation: contract.EscalationNeedsDecision, Tier: contract.TierRoutine,
		Summary: "Keep v1 compat?", Evidence: []string{"tests/webhook.spec.ts:84"}, Choices: Choices(), DefaultChoiceID: "opt_keep", CostOfWaiting: "blocks merge"})
	must(t, err)
	return ref.DecisionID
}

func resolve(t *testing.T, v *Env, decisionID string) {
	t.Helper()
	_, err := v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: decisionID, ExpectedDecisionRevision: 1, ChoiceID: "opt_keep"})
	must(t, err)
}

func cmd(t *testing.T, v *Env, c core.Caller, taskID string, k contract.TaskCommand) core.TaskCommandResult {
	t.Helper()
	r, err := v.E.TaskCommand(bg, c, taskID, k)
	must(t, err)
	return r
}

// partition lets the heartbeat of every host except the named ones lapse and sweeps.
func partition(t *testing.T, v *Env, keepFresh ...string) core.HostSweepResult {
	t.Helper()
	v.Clk.Advance(hbTimeout + time.Second)
	for _, h := range keepFresh {
		beat(t, v, h)
	}
	r, err := v.E.SweepHosts(bg)
	must(t, err)
	return r
}

// parallel runs fn(i) for i in [0,n) concurrently and waits.
func parallel(n int, fn func(i int)) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			fn(i)
		}(i)
	}
	close(start)
	wg.Wait()
}
