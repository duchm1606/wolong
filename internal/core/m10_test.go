package core_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
)

// Milestone 10: Core's half of the pilot-drift hardening pack.

func runnable(t *testing.T, v *Env, host, id string) contract.RunnableTask {
	t.Helper()
	ts, err := v.E.ListRunnableTasks(bg, host)
	must(t, err)
	for _, rt := range ts {
		if rt.TaskID == id {
			return rt
		}
	}
	t.Fatalf("task %s is not runnable on %s", id, host)
	return contract.RunnableTask{}
}

// An amendment of a closed seat question opens a new decision that supersedes
// it. Once that one is ruled, the ruling in force is the amended one: Core never
// hands a builder or a reviewer the obsolete ruling, and while the amendment is
// open there is no ruling on that question at all.
func TestAmendedRulingSupersedesTheObsoleteOne(t *testing.T) {
	v := New(t)
	id := v.Task("M10-AM")
	ref, err := v.E.OpenHostDecision(bg, hostLocal, hostDec("q1")(id, 1))
	must(t, err)
	_, err = v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: ref.DecisionID, ExpectedDecisionRevision: 1, ChoiceID: "camel"})
	must(t, err)
	if rt := runnable(t, v, hostLocal, id); len(rt.Rulings) != 1 || rt.Rulings[0].ChoiceID != "camel" {
		t.Fatalf("original ruling = %+v", rt.Rulings)
	}

	am, err := v.E.AmendDecision(bg, alice, core.AmendRequest{DecisionID: ref.DecisionID, ExpectedDecisionRevision: 1,
		Summary: "Should the public DTO use snake_case or camelCase?", Evidence: []string{"api/dto.go:12"},
		Choices:         []contract.Choice{{ChoiceID: "snake2", Label: "snake_case everywhere"}, {ChoiceID: "camel2", Label: "camelCase everywhere"}},
		DefaultChoiceID: "snake2", CostOfWaiting: "parked"})
	must(t, err)
	// the amendment parks the task: nothing runs on the obsolete ruling meanwhile
	if ts, _ := v.E.ListRunnableTasks(bg, hostLocal); slices.ContainsFunc(ts, func(rt contract.RunnableTask) bool { return rt.TaskID == id }) {
		t.Fatal("a task whose ruling was reopened by an amendment is runnable")
	}
	_, err = v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: am.DecisionID, ExpectedDecisionRevision: 1, ChoiceID: "snake2"})
	must(t, err)

	rt := runnable(t, v, hostLocal, id)
	want := contract.Ruling{DecisionID: am.DecisionID, Question: "Should the public DTO use snake_case or camelCase?", ChoiceID: "snake2", ChoiceLabel: "snake_case everywhere"}
	if len(rt.Rulings) != 1 || rt.Rulings[0] != want {
		t.Fatalf("rulings = %+v, want only the amended %+v", rt.Rulings, want)
	}
	// a builder that asks the original question again is answered with the ruling in force
	again, err := v.E.OpenHostDecision(bg, hostLocal, hostDec("q1")(id, 1))
	must(t, err)
	if again.DecisionID != am.DecisionID || again.Status != "closed" {
		t.Fatalf("replay answered %+v, want the amended decision %s", again, am.DecisionID)
	}
}

// A placed reviewer seat carries the ledger's rulings and open assumptions, read
// by Core, never anything the dispatching host chose; and the budget the
// dispatcher gave it.
func TestPlacedSeatCarriesLedgerRulingsAndTheDispatchedBudget(t *testing.T) {
	v := New(t)
	id := verifierSetup(t, v, "M10-PS")
	_, err := v.E.RecordAssumption(bg, hostLocal, asm(id, 1, "a1", "reuse the retry helper"))
	must(t, err)
	ref, err := v.E.OpenHostDecision(bg, hostLocal, hostDec("q1")(id, 1))
	must(t, err)
	_, err = v.E.ResolveDecision(bg, alice, core.ResolveRequest{DecisionID: ref.DecisionID, ExpectedDecisionRevision: 1, ChoiceID: "camel"})
	must(t, err)
	remoteHost(t, v, "host_b", 2, readOnlyCaps)
	_, err = v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "verifier", DriverID: drvRO, SnapshotRef: "sha1",
		Role: "verifier", LeaseEpoch: 1, AvoidHostID: hostLocal, SeatTimeoutMS: 90000})
	must(t, err)
	seats, err := v.E.ListPlacedSeats(bg, "host_b")
	must(t, err)
	if len(seats) != 1 {
		t.Fatalf("placed seats %+v", seats)
	}
	s := seats[0]
	if len(s.Rulings) != 1 || s.Rulings[0].DecisionID != ref.DecisionID || s.Rulings[0].ChoiceID != "camel" {
		t.Fatalf("rulings = %+v", s.Rulings)
	}
	if len(s.Assumptions) != 1 || s.Assumptions[0].Text != "reuse the retry helper" {
		t.Fatalf("assumptions = %+v", s.Assumptions)
	}
	if s.SeatTimeoutMS != 90000 {
		t.Fatalf("seat budget = %d", s.SeatTimeoutMS)
	}
}

// Dispatch bounds the budget and the declined hosts, and tries a host that
// declined the seat only after every other capable host, the avoided one included.
func TestDispatchTriesADecliningHostLast(t *testing.T) {
	v := New(t)
	id := verifierSetup(t, v, "M10-DC")
	remoteHost(t, v, "host_b", 2, readOnlyCaps)
	remoteHost(t, v, "host_c", 2, readOnlyCaps)
	for name, req := range map[string]contract.SeatDispatchRequest{
		"negative budget":   {SeatTimeoutMS: -1},
		"huge budget":       {SeatTimeoutMS: contract.MaxSeatTimeoutMS + 1},
		"too many declined": {DeclinedHostIDs: make([]string, contract.MaxDeclinedHosts+1)},
	} {
		req.TaskID, req.SeatID, req.DriverID, req.SnapshotRef = id, "verifier", drvRO, "sha1"
		if _, err := v.E.DispatchReadOnlySeat(bg, req); err == nil {
			t.Fatalf("%s: dispatch accepted", name)
		}
	}
	slot, err := v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "verifier", DriverID: drvRO, SnapshotRef: "sha1",
		AvoidHostID: hostLocal, DeclinedHostIDs: []string{"host_b"}})
	must(t, err)
	if slot.HostID != "host_c" {
		t.Fatalf("placed on %s, want host_c (host_b declined, host_local avoided)", slot.HostID)
	}
	must(t, v.E.ReleaseSeat(bg, slot.SlotID))
	slot, err = v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "verifier", DriverID: drvRO, SnapshotRef: "sha1",
		AvoidHostID: hostLocal, DeclinedHostIDs: []string{"host_b", "host_c"}})
	must(t, err)
	if slot.HostID != hostLocal {
		t.Fatalf("placed on %s, want the avoided host before the declining ones", slot.HostID)
	}
}

// A write task tells its home host which drivers OTHER online hosts run, and
// the route its builder recorded with the commit's fact.
func TestRunnableTaskCarriesPlaceableDriversAndTheBuilderRoute(t *testing.T) {
	v := New(t)
	id := v.Task("M10-PD")
	f := passing("sha1", "a.go")
	f.BuilderDriverID, f.BuilderModel, f.BuilderThinking = "drv-a", "m-1", "high"
	record(t, v, id, 1, f)
	remoteHost(t, v, "host_b", 2, map[string][]string{"drv-b": {"enforce_read_only"}})
	rt := runnable(t, v, hostLocal, id)
	if rt.BuilderDriverID != "drv-a" || rt.BuilderModel != "m-1" || rt.BuilderThinking != "high" {
		t.Fatalf("builder route = %q/%q/%q", rt.BuilderDriverID, rt.BuilderModel, rt.BuilderThinking)
	}
	if caps, ok := rt.PlaceableDrivers["drv-b"]; !ok || !slices.Contains(caps, "enforce_read_only") {
		t.Fatalf("placeable drivers = %+v", rt.PlaceableDrivers)
	}
	for d := range rt.PlaceableDrivers {
		if v.Count(`SELECT COUNT(*) FROM hosts WHERE host_id='host_b' AND capabilities LIKE ?`, "%\""+d+"\"%") == 0 {
			t.Fatalf("driver %s is only the asking host's own", d)
		}
	}
	bad := passing("sha2", "a.go")
	bad.BuilderModel = strings.Repeat("m", 65)
	if _, err := v.E.RecordCompletionFacts(bg, hostLocal, 1, id, bad); err == nil {
		t.Fatal("an oversized builder model was accepted")
	}
}
