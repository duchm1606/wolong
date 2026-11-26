package view_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/view"
)

const (
	hbTimeout = 30 * time.Second
	partTTL   = 15 * time.Minute
)

var alice = core.Caller{PrincipalID: Alice}

func lifecycleTask(t *testing.T, v *Env, doc view.Doc, id string) view.Row {
	t.Helper()
	for _, r := range doc.Board.Rows {
		if r.TaskID == id {
			return r
		}
	}
	t.Fatalf("task %s not on the board", id)
	return view.Row{}
}

func hostOf(t *testing.T, doc view.Doc, id string) view.Host {
	t.Helper()
	for _, h := range doc.Hosts {
		if h.HostID == id {
			return h
		}
	}
	t.Fatalf("host %s not in the view", id)
	return view.Host{}
}

func openDecOn(t *testing.T, v *Env, taskID string) string {
	t.Helper()
	ref, err := v.E.OpenDecision(bg, core.Caller{PrincipalID: Lead}, core.OpenDecisionRequest{TaskID: taskID, Escalation: contract.EscalationNeedsDecision, Tier: contract.TierRoutine,
		Summary: "q?", Evidence: []string{"e"}, Choices: Choices(), DefaultChoiceID: "opt_keep", CostOfWaiting: "c"})
	must(t, err)
	return ref.DecisionID
}

func tc(t *testing.T, v *Env, task string, c contract.TaskCommand) {
	t.Helper()
	_, err := v.E.TaskCommand(bg, alice, task, c)
	must(t, err)
}

func partitionLocal(t *testing.T, v *Env) {
	t.Helper()
	must(t, v.E.RegisterHost(bg, "host_b", "b", 4, 8))
	v.Clk.Advance(hbTimeout + time.Second)
	_, err := v.E.HostHeartbeat(bg, "host_b", contract.HostHeartbeat{})
	must(t, err)
	_, err = v.E.SweepHosts(bg)
	must(t, err)
}

// Row carries the lease facts: home host, epoch, stopState (null, never "killed"), waitDeadlineAt.
func TestViewRowsCarryLeaseStopAndDeadlineFacts(t *testing.T) {
	v := New(t)
	a := v.Task("V-1")
	b := v.Task("V-2")
	d := build(t, v, Alice)
	ra := lifecycleTask(t, v, d, a)
	if ra.HomeHostID != "host_local" || ra.LeaseEpoch != 1 || ra.StopState != nil || ra.WaitDeadlineAt != nil || ra.Status != "active" || !ra.WriteAuthority {
		t.Fatalf("active row %+v", ra)
	}
	raw, err := json.Marshal(ra)
	must(t, err)
	if !strings.Contains(string(raw), `"stopState":null`) || !strings.Contains(string(raw), `"waitDeadlineAt":null`) || !strings.Contains(string(raw), `"homeHostId":"host_local"`) || !strings.Contains(string(raw), `"leaseEpoch":1`) {
		t.Fatalf("wire form %s", raw)
	}

	tc(t, v, b, contract.CmdStop)
	rb := lifecycleTask(t, v, build(t, v, Alice), b)
	if rb.StopState == nil || *rb.StopState != "stop_requested" {
		t.Fatalf("stopState %+v", rb.StopState)
	}
	must(t, v.E.ConfirmHostStopped(bg, "host_local", contract.StopConfirmation{TaskID: b, LeaseEpoch: 1}))
	rb = lifecycleTask(t, v, build(t, v, Alice), b)
	if rb.StopState == nil || *rb.StopState != "host_confirmed_stopped" || rb.WaitingReason != "stopped" || rb.Status != "parked_waiting" {
		t.Fatalf("after confirmation %+v / %v", rb, rb.StopState)
	}

	// partition: frozen rows carry the visible deadline
	partitionLocal(t, v)
	frozenAt := v.Clk.Now().UnixMilli()
	ra = lifecycleTask(t, v, build(t, v, Alice), a)
	if ra.Status != "frozen_partition" || ra.WaitDeadlineAt == nil || *ra.WaitDeadlineAt != frozenAt+partTTL.Milliseconds() || ra.WaitingReason != "host_partitioned" {
		t.Fatalf("frozen row %+v deadline=%v", ra, ra.WaitDeadlineAt)
	}
	// declare dead: the ledger fact, never "killed"
	must(t, v.E.HostCommand(bg, alice, "host_local", contract.HostCmdDeclareDead, "unreachable"))
	ra = lifecycleTask(t, v, build(t, v, Alice), a)
	if ra.StopState == nil || *ra.StopState != "lease_revoked_unconfirmed" || ra.WaitDeadlineAt != nil {
		t.Fatalf("revoked row %+v / %v", ra, ra.StopState)
	}
	raw, _ = json.Marshal(build(t, v, Alice))
	if strings.Contains(string(raw), "killed") {
		t.Fatal("the ViewDoc must never render \"killed\"")
	}
}

func TestWaitingTaskRowShowsQuotaReason(t *testing.T) {
	v := New(t)
	must(t, v.E.UpdateHostQuota(bg, alice, "host_local", 1, 8))
	v.Task("Q-1")
	w := v.Task("Q-2")
	r := lifecycleTask(t, v, build(t, v, Alice), w)
	if r.Status != "parked_waiting" || r.WaitingReason != "host_quota_exhausted" || r.HomeHostID != "" || r.LeaseEpoch != 1 {
		t.Fatalf("%+v", r)
	}
}

// hosts[] is derived from the ledger: slots and homed tasks are counted, never stored.
func TestHostsAreLiveDerivedFromSlotsAndTasks(t *testing.T) {
	v := New(t)
	h := hostOf(t, build(t, v, Alice), "host_local")
	if h.QuotaUsed != 0 || h.QuotaLimit != 4 || h.OpenTasksCount != 0 || h.OpenTasksLimit != 8 || h.Status != "online" {
		t.Fatalf("idle host %+v", h)
	}
	a := v.Task("H-1")
	v.Task("H-2")
	ro := v.Task("H-3")
	if _, err := v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: ro, SeatID: "scout", DriverID: "claude-code", SnapshotRef: "abc"}); err != nil {
		t.Fatal(err)
	}
	d := build(t, v, Alice)
	h = hostOf(t, d, "host_local")
	if h.QuotaUsed != 4 || h.OpenTasksCount != 3 {
		t.Fatalf("3 lead slots + 1 read-only seat: %+v", h)
	}
	if d.Summary.SlotsUsed != 4 || d.Summary.SlotsCapacity != 4 || d.Summary.HostsOnline != 1 {
		t.Fatalf("summary %+v", d.Summary)
	}
	tc(t, v, a, contract.CmdPause) // yields a slot: the counter follows with no bookkeeping
	h = hostOf(t, build(t, v, Alice), "host_local")
	if h.QuotaUsed != 3 || h.OpenTasksCount != 3 {
		t.Fatalf("after pause %+v", h)
	}
	// the legacy stored counters were never maintained and are not what is shown
	if v.Count(`SELECT quota_used FROM hosts WHERE host_id='host_local'`) != 0 {
		t.Fatal("fixture: legacy column untouched")
	}
	must(t, v.E.UpdateHostQuota(bg, alice, "host_local", 10, 20))
	h = hostOf(t, build(t, v, Alice), "host_local")
	if h.QuotaLimit != 10 || h.OpenTasksLimit != 20 {
		t.Fatalf("%+v", h)
	}
}

func TestHostStatusAndPrincipalScopedHostActions(t *testing.T) {
	v := New(t)
	acts := func(p string) []string { return hostOf(t, build(t, v, p), "host_local").AllowedActions }
	if got := acts(Alice); !reflect.DeepEqual(got, []string{"drain", "update_quota"}) {
		t.Fatalf("alice on an online host: %v", got)
	}
	for _, p := range []string{Bob, Lead, Carol} {
		if got := acts(p); len(got) != 0 {
			t.Fatalf("%s must not be offered host commands, got %v", p, got)
		}
	}
	must(t, v.E.HostCommand(bg, alice, "host_local", contract.HostCmdDrain, ""))
	d := build(t, v, Alice)
	if h := hostOf(t, d, "host_local"); h.Status != "draining" || !reflect.DeepEqual(h.AllowedActions, []string{"undrain", "update_quota"}) {
		t.Fatalf("%+v", h)
	}
	if d.Summary.HostsOnline != 1 || d.Summary.HostsDegraded != 0 {
		t.Fatalf("a draining host still works: %+v", d.Summary)
	}
	must(t, v.E.HostCommand(bg, alice, "host_local", contract.HostCmdUndrain, ""))

	partitionLocal(t, v)
	d = build(t, v, Alice)
	if h := hostOf(t, d, "host_local"); h.Status != "partitioned" || !reflect.DeepEqual(h.AllowedActions, []string{"declare_dead", "update_quota"}) {
		t.Fatalf("%+v", h)
	}
	if d.Summary.HostsDegraded != 1 {
		t.Fatalf("summary %+v", d.Summary)
	}
	if got := hostOf(t, build(t, v, Lead), "host_local").AllowedActions; len(got) != 0 {
		t.Fatalf("a service principal is never shown declare_dead: %v", got)
	}
	must(t, v.E.HostCommand(bg, alice, "host_local", contract.HostCmdDeclareDead, "gone"))
	d = build(t, v, Alice)
	if h := hostOf(t, d, "host_local"); h.Status != "dead" || len(h.AllowedActions) != 0 {
		t.Fatalf("%+v", h)
	}
	if d.Summary.SlotsCapacity != 4 { // only host_b counts: a dead host has no capacity
		t.Fatalf("a dead host contributes no capacity: %+v", d.Summary)
	}
}

func m3AlertKinds(d view.Doc) map[string]int {
	m := map[string]int{}
	for _, a := range d.Alerts {
		m[a.Kind]++
	}
	return m
}

func TestPartitionAlertsAreLivenessFiltered(t *testing.T) {
	v := New(t)
	a := v.Task("AL-1")
	partitionLocal(t, v)
	d := build(t, v, Alice)
	if m3AlertKinds(d)["host_partition"] != 1 {
		t.Fatalf("alerts %+v", d.Alerts)
	}
	// TTL expiry
	v.Clk.Advance(partTTL + time.Minute)
	_, err := v.E.HostHeartbeat(bg, "host_b", contract.HostHeartbeat{})
	must(t, err)
	_, err = v.E.SweepHosts(bg)
	must(t, err)
	if k := m3AlertKinds(build(t, v, Alice)); k["partition_ttl_expired"] != 1 || k["host_partition"] != 1 {
		t.Fatalf("alerts %v", k)
	}
	// reconnect: both describe a condition that no longer holds
	_, err = v.E.HostHeartbeat(bg, "host_local", contract.HostHeartbeat{HeldLeases: []contract.HeldLease{{TaskID: a, LeaseEpoch: 1}}})
	must(t, err)
	if k := m3AlertKinds(build(t, v, Alice)); k["partition_ttl_expired"] != 0 || k["host_partition"] != 0 {
		t.Fatalf("stale alerts after reconnect: %v", k)
	}
	if v.Count(`SELECT COUNT(*) FROM alerts WHERE kind IN ('host_partition','partition_ttl_expired')`) != 2 {
		t.Fatal("the alert rows stay in the ledger")
	}
	// A second partition of the same host is a new, visible alert.
	v.Clk.Advance(hbTimeout + time.Second)
	_, err = v.E.HostHeartbeat(bg, "host_b", contract.HostHeartbeat{})
	must(t, err)
	_, err = v.E.SweepHosts(bg)
	must(t, err)
	if k := m3AlertKinds(build(t, v, Alice)); k["host_partition"] != 1 {
		t.Fatalf("second partition not alerted: %v", k)
	}
}

func TestArchiveCheckpointFailedAlertIsLiveUntilResolved(t *testing.T) {
	v := New(t)
	id := v.Task("AC-1")
	openDecOn(t, v, id)
	tc(t, v, id, contract.CmdArchive)
	v.Clk.Advance(3 * time.Minute)
	_, err := v.E.SweepLifecycle(bg, failingHooks{})
	must(t, err)
	if k := m3AlertKinds(build(t, v, Alice)); k["archive_checkpoint_failed"] != 1 {
		t.Fatalf("alerts %v", k)
	}
	// Asking again opens a fresh attempt: the failed one stops being the story.
	tc(t, v, id, contract.CmdArchive)
	if k := m3AlertKinds(build(t, v, Alice)); k["archive_checkpoint_failed"] != 0 {
		t.Fatalf("a re-requested archive keeps showing the old failure: %v", k)
	}
	v.Clk.Advance(3 * time.Minute)
	_, err = v.E.SweepLifecycle(bg, okHooks{})
	must(t, err)
	if k := m3AlertKinds(build(t, v, Alice)); k["archive_checkpoint_failed"] != 0 {
		t.Fatalf("alerts after a successful archive: %v", k)
	}
	if d := build(t, v, Alice); d.Summary.TasksArchivedRecent != 1 {
		t.Fatalf("archived count %+v", d.Summary)
	}
}

type failingHooks struct{}

func (failingHooks) Checkpoint(_ context.Context, _ contract.CheckpointRequest) (contract.CheckpointResult, error) {
	return contract.CheckpointResult{}, errors.New("remote unreachable")
}
func (failingHooks) Teardown(_ context.Context, _ contract.TeardownRequest) error { return nil }

type okHooks struct{}

func (okHooks) Checkpoint(_ context.Context, r contract.CheckpointRequest) (contract.CheckpointResult, error) {
	return contract.CheckpointResult{WIPBranch: "wip", Summary: "ok"}, nil
}
func (okHooks) Teardown(_ context.Context, _ contract.TeardownRequest) error { return nil }

// Carried M2 P3: re-opening a connection's circuit must not leave the earlier
// open episode's alert visible next to the new one.
func TestCircuitOpenAlertIsDedupedOnReopen(t *testing.T) {
	v := New(t)
	report := func(s contract.CircuitState) {
		t.Helper()
		must(t, v.E.ReportConnectionHealth(bg, ConnA, contract.ConnectionHealth{CircuitState: s, ConsecutiveFailures: 5}))
	}
	circuitAlerts := func() []view.Alert {
		var out []view.Alert
		for _, a := range build(t, v, Alice).Alerts {
			if a.Kind == "circuit_open" && strings.HasPrefix(a.SubjectID, ConnA+"@") {
				out = append(out, a)
			}
		}
		return out
	}
	report(contract.CircuitOpen)
	first := circuitAlerts()
	if len(first) != 1 {
		t.Fatalf("first open: %+v", first)
	}
	v.Clk.Advance(time.Minute)
	report(contract.CircuitHalfOpen)
	if len(circuitAlerts()) != 1 {
		t.Fatal("a half_open circuit has not recovered: its alert stays")
	}
	v.Clk.Advance(time.Minute)
	report(contract.CircuitClosed)
	if len(circuitAlerts()) != 0 {
		t.Fatal("closed: no alert")
	}
	v.Clk.Advance(time.Minute)
	report(contract.CircuitOpen)
	second := circuitAlerts()
	if len(second) != 1 || second[0].AlertID == first[0].AlertID || second[0].CreatedAt <= first[0].CreatedAt {
		t.Fatalf("re-open must show exactly the NEW alert, got %+v (first %+v)", second, first)
	}
	if v.Count(`SELECT COUNT(*) FROM alerts WHERE kind='circuit_open'`) != 2 {
		t.Fatal("both alert rows stay in the ledger")
	}
	// half_open -> open again (no close in between) is one episode too
	v.Clk.Advance(time.Minute)
	report(contract.CircuitHalfOpen)
	v.Clk.Advance(time.Minute)
	report(contract.CircuitOpen)
	third := circuitAlerts()
	if len(third) != 1 || third[0].AlertID == second[0].AlertID {
		t.Fatalf("%+v", third)
	}
	// another connection's alerts are independent
	must(t, v.E.ReportConnectionHealth(bg, ConnB, contract.ConnectionHealth{CircuitState: contract.CircuitOpen, ConsecutiveFailures: 5}))
	n := 0
	for _, a := range build(t, v, Alice).Alerts {
		if a.Kind == "circuit_open" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("one live alert per connection, got %d", n)
	}
}

// The hint and Core share one state machine: for every state and every command,
// the view offers it exactly when Core accepts it (and Core refuses it otherwise).
func TestAllowedTaskActionsMatchWhatCoreAccepts(t *testing.T) {
	type scenario struct {
		name  string
		build func(t *testing.T, v *Env) string
	}
	scenarios := []scenario{
		{"active", func(t *testing.T, v *Env) string { return v.Task("S") }},
		{"queued", func(t *testing.T, v *Env) string {
			must(t, v.E.UpdateHostQuota(bg, alice, "host_local", 1, 8))
			v.Task("S0")
			return v.Task("S")
		}},
		{"paused", func(t *testing.T, v *Env) string { id := v.Task("S"); tc(t, v, id, contract.CmdPause); return id }},
		{"decision_parked", func(t *testing.T, v *Env) string { id := v.Task("S"); openDecOn(t, v, id); return id }},
		{"frozen", func(t *testing.T, v *Env) string { id := v.Task("S"); partitionLocal(t, v); return id }},
		{"stop_requested", func(t *testing.T, v *Env) string { id := v.Task("S"); tc(t, v, id, contract.CmdStop); return id }},
		{"stop_confirmed", func(t *testing.T, v *Env) string {
			id := v.Task("S")
			tc(t, v, id, contract.CmdStop)
			must(t, v.E.ConfirmHostStopped(bg, "host_local", contract.StopConfirmation{TaskID: id, LeaseEpoch: 1}))
			return id
		}},
		{"lease_revoked", func(t *testing.T, v *Env) string {
			id := v.Task("S")
			partitionLocal(t, v)
			must(t, v.E.HostCommand(bg, alice, "host_local", contract.HostCmdDeclareDead, "gone"))
			return id
		}},
		{"archive_grace", func(t *testing.T, v *Env) string {
			id := v.Task("S")
			openDecOn(t, v, id)
			tc(t, v, id, contract.CmdArchive)
			return id
		}},
		{"read_only_active", func(t *testing.T, v *Env) string {
			r, err := v.E.IngestSignal(bg, v.Signal(ConnB, contract.WorkRequested, "issue", "RO"))
			must(t, err)
			resolveGate(t, v, r.DecisionID, "keep_read_only")
			return r.TaskID
		}},
	}
	refusals := map[string]bool{"command_not_allowed": true, "stop_pending": true, "host_partitioned": true, "task_frozen": true, "no_lease_holder": true, "archive_in_progress": true, "task_purged": true}
	cmds := []contract.TaskCommand{contract.CmdPause, contract.CmdResume, contract.CmdStop, contract.CmdArchive, contract.CmdUnarchive, contract.CmdReopen}
	for _, sc := range scenarios {
		// what the view offers, from one ledger
		v := New(t)
		id := sc.build(t, v)
		row := lifecycleTask(t, v, build(t, v, Alice), id)
		offered := map[string]bool{}
		for _, a := range row.AllowedActions {
			offered[a] = true
		}
		for _, c := range cmds {
			t.Run(fmt.Sprintf("%s/%s", sc.name, c), func(t *testing.T) {
				// what Core does, on a fresh identical ledger
				v := New(t)
				id := sc.build(t, v)
				_, err := v.E.TaskCommand(bg, alice, id, c)
				var ee *core.Error
				refused := errors.As(err, &ee) && refusals[ee.Code]
				if err != nil && !refused {
					t.Fatalf("unexpected failure: %v", err)
				}
				if offered[string(c)] == refused {
					t.Fatalf("view offers=%v but Core refused=%v (%v)", offered[string(c)], refused, err)
				}
				// the same command by a non-operator is never offered and never works
				_, err = v.E.TaskCommand(bg, core.Caller{PrincipalID: Bob}, id, c)
				if err == nil {
					t.Fatal("a non-operator ran a task command")
				}
			})
		}
		for _, a := range row.AllowedActions {
			if a != "decide" && !contract.TaskCommand(a).Valid() {
				t.Fatalf("%s: unknown action %q", sc.name, a)
			}
		}
	}
}

func resolveGate(t *testing.T, v *Env, dec, choice string) {
	t.Helper()
	_, err := v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: dec, ExpectedDecisionRevision: 1, ChoiceID: choice})
	must(t, err)
}
