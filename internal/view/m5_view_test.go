package view_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/view"
)

func putPolicy(t *testing.T, v *Env, rules ...contract.BlastRadiusRule) {
	t.Helper()
	b, err := json.Marshal(contract.PolicyConfig{HostQuotas: []contract.HostQuota{}, BlastRadiusRules: rules})
	must(t, err)
	_, err = v.E.PutConfig(bg, core.Caller{PrincipalID: Alice}, core.ConfigPut{Resource: contract.ResourcePolicy, ExpectedRev: 0, Config: b})
	must(t, err)
}

func facts(sha string, paths ...string) contract.CompletionFacts {
	return contract.CompletionFacts{CommitSHA: sha, ChangedPaths: paths, VerifyCmd: "go test ./...", VerifyExitCode: 0}
}

func rowOf(t *testing.T, v *Env, task string) view.Row {
	t.Helper()
	for _, r := range build(t, v, Alice).Board.Rows {
		if r.TaskID == task {
			return r
		}
	}
	t.Fatalf("task %s not on the board", task)
	return view.Row{}
}

// RecordSeatActivity lines reach the curated tail of exactly the seat they name,
// and a follower resumes after the last seq it saw.
func TestSeatActivitySurfacesInTailBySeat(t *testing.T) {
	v := New(t)
	id := v.Task("M5-1")
	must(t, v.E.RegisterHost(bg, "host_b", "b", 4, 8))
	if _, err := v.E.HostHeartbeat(bg, "host_b", contract.HostHeartbeat{Capabilities: map[string][]string{"claude-code": {"enforce_read_only"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: contract.ScoutSeatID, DriverID: "claude-code", SnapshotRef: "main@abc"}); err != nil {
		t.Fatal(err)
	}
	must(t, v.E.RecordSeatActivity(bg, id, "lead", "tool_call", "Edited internal/lead_only.go"))
	must(t, v.E.RecordSeatActivity(bg, id, contract.ScoutSeatID, "note", "Scout read the failing test"))

	lead := tail(t, v, Alice, id, "", 0)
	if !hasText(lead, "Edited internal/lead_only.go") || hasText(lead, "Scout read the failing test") {
		t.Fatalf("the Lead's tail carries the Lead's line only: %+v", lead.Lines)
	}
	scout := tail(t, v, Alice, id, contract.ScoutSeatID, 0)
	if scout.SeatID != contract.ScoutSeatID || !hasText(scout, "Scout read the failing test") || hasText(scout, "lead_only") {
		t.Fatalf("the scout's tail carries the scout's line only: %+v", scout.Lines)
	}
	// a follower resumes after the last line it saw
	last := lead.Lines[len(lead.Lines)-1].Seq
	must(t, v.E.RecordSeatActivity(bg, id, "lead", "tool_call", "Ran go test"))
	next := tail(t, v, Alice, id, "", last)
	if len(next.Lines) != 1 || !hasText(next, "Ran go test") {
		t.Fatalf("%+v", next.Lines)
	}
}

// Facts, completion and cycle failures are curated lines; the facts line is a "fact".
func TestTailShowsFactsCycleAndCompletionLines(t *testing.T) {
	v := New(t)
	id := v.Task("M5-2")
	if _, _, err := v.E.RecordCycleFailure(bg, "host_local", 1, id, "build", "compile_error", "does not compile"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.E.RecordCompletionFacts(bg, "host_local", 1, id, facts("abcdef1234567890", "README.md")); err != nil {
		t.Fatal(err)
	}
	must(t, v.E.CompleteTask(bg, "host_local", 1, id))
	tv := tail(t, v, Alice, id, "", 0)
	want := map[string]string{"Cycle failed in build": view.TailKindLifecycle, "Verified commit abcdef123456": view.TailKindFact, "Completed at commit abcdef123456": view.TailKindLifecycle}
	for sub, kind := range want {
		ok := false
		for _, l := range tv.Lines {
			ok = ok || strings.Contains(l.Text, sub) && l.Kind == kind
		}
		if !ok {
			t.Fatalf("no %s line %q in %+v", kind, sub, tv.Lines)
		}
	}
}

// An archived tail stays lifecycle/decision only: no facts, no seat activity.
func TestArchivedTailOmitsFactsAndSeatActivity(t *testing.T) {
	v := New(t)
	id := v.Task("M5-3")
	if _, err := v.E.RecordCompletionFacts(bg, "host_local", 1, id, facts("sha1", "README.md")); err != nil {
		t.Fatal(err)
	}
	must(t, v.E.RecordSeatActivity(bg, id, "lead", "tool_call", "Edited a file"))
	before := tail(t, v, Alice, id, "", 0)
	if !hasText(before, "Verified commit") || !hasText(before, "Edited a file") {
		t.Fatalf("fixture: %+v", before.Lines)
	}
	tc(t, v, id, contract.CmdPause)
	tc(t, v, id, contract.CmdArchive)
	v.Clk.Advance(2*time.Minute + time.Second)
	if r, err := v.E.SweepLifecycle(bg, okHooks{}); err != nil || r.Archived != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	arch := tail(t, v, Alice, id, "", 0)
	if arch.Availability != view.TailArchivedSummaryOnly || hasText(arch, "Verified commit") || hasText(arch, "Edited a file") || len(arch.Lines) == 0 {
		t.Fatalf("%+v", arch)
	}
}

// The ViewDoc row states the floor once facts were evaluated, and not before.
func TestViewRowShowsTopologyAndEvidenceFloor(t *testing.T) {
	v := New(t)
	putPolicy(t, v, contract.BlastRadiusRule{RuleID: "auth", PathGlobs: []string{"internal/auth/**"}, EvidenceFloor: "team_of_reviewers"})
	id := v.Task("M5-4")

	r := rowOf(t, v, id)
	if r.TopologyShape != "" || r.EvidenceFloor != "" || r.EvidenceFloorStatus != "" {
		t.Fatalf("no floor is stated before facts: %+v", r)
	}
	raw, _ := json.Marshal(r)
	for _, k := range []string{"topologyShape", "evidenceFloor", "evidenceFloorStatus"} {
		if strings.Contains(string(raw), k) {
			t.Fatalf("%s must be omitted before facts: %s", k, raw)
		}
	}

	if _, err := v.E.RecordCompletionFacts(bg, "host_local", 1, id, facts("sha1", "internal/auth/token.go")); err != nil {
		t.Fatal(err)
	}
	r = rowOf(t, v, id)
	if r.TopologyShape != "team_of_reviewers" || r.EvidenceFloor != "team_of_reviewers" || r.EvidenceFloorStatus != "pending_before_acceptance" {
		t.Fatalf("%+v", r)
	}
	for i, seat := range []string{"verifier-1", "verifier-2"} {
		must(t, v.E.RecordReviewVerdict(bg, id, 1, "sha1", seat, "d", "m", contract.VerdictClean, "ok"))
		want := "pending_before_acceptance"
		if i == 1 {
			want = "satisfied"
		}
		if got := rowOf(t, v, id).EvidenceFloorStatus; got != want {
			t.Fatalf("after review %d: %q, want %q", i+1, got, want)
		}
	}
	must(t, v.E.CompleteTask(bg, "host_local", 1, id))
	r = rowOf(t, v, id)
	if r.Status != "done" || r.EvidenceFloorStatus != "satisfied" || r.TopologyShape != "team_of_reviewers" {
		t.Fatalf("%+v", r)
	}
	// the per-task recent events carry the new kinds
	got := map[string]bool{}
	for _, e := range build(t, v, Alice).Details[id].RecentEvents {
		got[e.Kind] = true
	}
	for _, k := range []string{"task.facts_recorded", "seat.review_recorded", "task.completed"} {
		if !got[k] {
			t.Fatalf("recentEvents lacks %s: %v", k, got)
		}
	}

	// a task whose change touches no sensitive surface needs no reviewers
	id2 := v.Task("M5-5")
	if _, err := v.E.RecordCompletionFacts(bg, "host_local", 1, id2, facts("sha2", "README.md")); err != nil {
		t.Fatal(err)
	}
	if r := rowOf(t, v, id2); r.TopologyShape != "single" || r.EvidenceFloor != "single" || r.EvidenceFloorStatus != "satisfied" {
		t.Fatalf("%+v", r)
	}
}
