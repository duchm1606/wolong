package view_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/duchoang/wolong/internal/contract"
	. "github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/view"
)

// details.<task>.activeSeats lists the seats that hold a live slot, read in the
// same snapshot as the rest of the document (it was always []).
func TestDetailsActiveSeatsComeFromLiveSlots(t *testing.T) {
	v := New(t)
	id := v.Task("M10-AS")
	must(t, v.E.RegisterHost(bg, "host_b", "b", 4, 8))
	if _, err := v.E.HostHeartbeat(bg, "host_b", contract.HostHeartbeat{Capabilities: map[string][]string{"claude-code": {"enforce_read_only"}}}); err != nil {
		t.Fatal(err)
	}
	slot, err := v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "verifier-1", DriverID: "claude-code", SnapshotRef: "abc"})
	must(t, err)

	got := build(t, v, Alice).Details[id].ActiveSeats
	if !slices.Contains(got, "verifier-1") || !slices.Contains(got, "lead") {
		t.Fatalf("activeSeats = %v, want the lead and verifier-1", got)
	}
	must(t, v.E.ReleaseSeat(bg, slot.SlotID))
	if got := build(t, v, Alice).Details[id].ActiveSeats; slices.Contains(got, "verifier-1") {
		t.Fatalf("a released seat is still listed: %v", got)
	}
}

// A task waiting on several open decisions names them all and the earliest
// deadline; a frozen task keeps host_partitioned and its partition deadline.
func TestWaitingReasonNamesEveryOpenDecisionAndNeverHidesAPartition(t *testing.T) {
	v := New(t)
	id := v.Task("M10-WR")
	d1 := openDecOn(t, v, id)
	v.Clk.Advance(1000)
	d2 := openDecOn(t, v, id)
	r := rowOf(t, v, id)
	if !strings.Contains(r.WaitingReason, d1) || !strings.Contains(r.WaitingReason, d2) || !strings.Contains(r.WaitingReason, "2 open decisions") {
		t.Fatalf("waitingReason = %q, want both %s and %s", r.WaitingReason, d1, d2)
	}
	var first int64
	for _, it := range build(t, v, Alice).DecisionInbox {
		if it.DecisionID == d1 && it.ExpiresAt != nil {
			first = *it.ExpiresAt
		}
	}
	if r.WaitDeadlineAt == nil || *r.WaitDeadlineAt != first {
		t.Fatalf("waitDeadlineAt = %v, want the earliest expiry %d", r.WaitDeadlineAt, first)
	}

	other := v.Task("M10-WR2")
	partitionLocal(t, v)
	frozenAt := v.Clk.Now().UnixMilli()
	openDecOn(t, v, other)
	fr := rowOf(t, v, other)
	if fr.Status != "frozen_partition" || fr.WaitingReason != "host_partitioned" || fr.WaitDeadlineAt == nil || *fr.WaitDeadlineAt != frozenAt+partTTL.Milliseconds() {
		t.Fatalf("frozen row %+v deadline=%v: the partition reason was overwritten", fr, fr.WaitDeadlineAt)
	}
}

// A seat's streamed output is an "output" line of its tail, not a lifecycle one,
// and it never crowds the lifecycle and decision events out of recentEvents.
func TestOutputLinesAreOutputKindAndStayOutOfRecentEvents(t *testing.T) {
	v := New(t)
	id := v.Task("M10-OUT")
	for i := 0; i < 40; i++ {
		must(t, v.E.RecordSeatActivity(bg, id, "lead", "output", "builder: still working"))
	}
	tv := tail(t, v, Alice, id, "", 0)
	var out int
	for _, l := range tv.Lines {
		if l.Text == "builder: still working" {
			out++
			if l.Kind != view.TailKindOutput {
				t.Fatalf("output line kind %q", l.Kind)
			}
		}
	}
	if out != 40 {
		t.Fatalf("%d output lines on the tail", out)
	}
	evs := build(t, v, Alice).Details[id].RecentEvents
	var lifecycle bool
	for _, e := range evs {
		if e.Kind == "seat.activity.output" {
			t.Fatalf("recentEvents carries seat output: %+v", e)
		}
		if strings.HasPrefix(e.Kind, "task.") || strings.HasPrefix(e.Kind, "lease.") {
			lifecycle = true
		}
	}
	if !lifecycle {
		t.Fatalf("lifecycle events were crowded out: %+v", evs)
	}
}

// A credential a seat printed is masked before it reaches the ledger, and in
// the tail.
func TestSeatActivityIsRedactedInTheLedgerAndTheTail(t *testing.T) {
	v := New(t)
	id := v.Task("M10-RD")
	must(t, v.E.RecordSeatActivity(bg, id, "lead", "output", `running: export API_KEY=sk-live-secret && curl -H "Authorization: Bearer abcdefgh12345678"`))
	if got := v.Str(`SELECT summary FROM events WHERE task_id=? AND kind='seat.activity.output'`, id); strings.Contains(got, "sk-live-secret") || strings.Contains(got, "abcdefgh12345678") {
		t.Fatalf("ledger event leaked a credential: %q", got)
	}
	var seen bool
	for _, l := range tail(t, v, Alice, id, "", 0).Lines {
		if strings.Contains(l.Text, "sk-live-secret") || strings.Contains(l.Text, "abcdefgh12345678") {
			t.Fatalf("tail leaked a credential: %q", l.Text)
		}
		seen = seen || strings.Contains(l.Text, "API_KEY=[redacted]")
	}
	if !seen {
		t.Fatal("the masked line is not on the tail")
	}
}
