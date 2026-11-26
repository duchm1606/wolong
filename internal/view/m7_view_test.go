package view_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/duchoang/wolong/internal/contract"
	. "github.com/duchoang/wolong/internal/core/coretest"
)

// ViewDoc v1 details.<taskId>.recordedAssumptions is [{id,text,status}] as
// docs/VIEW-PROJECTION.md specifies: [] when none, oldest first, and the etag
// moves when one is recorded.
func TestViewRecordedAssumptionsShape(t *testing.T) {
	v := New(t)
	id, other := v.Task("M7-1"), v.Task("M7-2")

	rawDetail := func(task string) map[string]json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(build(t, v, Alice))
		must(t, err)
		var doc struct {
			Version int `json:"version"`
			Details map[string]map[string]json.RawMessage
		}
		must(t, json.Unmarshal(raw, &doc))
		if doc.Version != 1 {
			t.Fatalf("ViewDoc version %d: the shape fix keeps v1", doc.Version)
		}
		return doc.Details[task]
	}
	if got := string(rawDetail(id)["recordedAssumptions"]); got != `[]` {
		t.Fatalf("no assumptions must serialize as [], got %s", got)
	}
	etag := build(t, v, Alice).SnapshotEtag

	a1, err := v.E.RecordAssumption(bg, "host_local", contract.AssumptionInput{TaskID: id, LeaseEpoch: 1, DedupKey: "k1", Text: "Use snake_case for internal DTO"})
	must(t, err)
	a2, err := v.E.RecordAssumption(bg, "host_local", contract.AssumptionInput{TaskID: id, LeaseEpoch: 1, DedupKey: "k2", Text: `say "hi"`})
	must(t, err)

	want := `[{"id":"` + a1.ID + `","text":"Use snake_case for internal DTO","status":"open"},{"id":"` + a2.ID + `","text":"say \"hi\"","status":"open"}]`
	if got := string(rawDetail(id)["recordedAssumptions"]); got != want {
		t.Fatalf("recordedAssumptions:\n got %s\nwant %s", got, want)
	}
	if got := string(rawDetail(other)["recordedAssumptions"]); got != `[]` {
		t.Fatalf("another task's assumptions leaked: %s", got)
	}
	if build(t, v, Alice).SnapshotEtag == etag {
		t.Fatal("recording an assumption did not change the snapshot etag")
	}
	// the typed projection agrees, and the status follows the ledger
	if _, err := v.St.DB().Exec(`UPDATE task_assumptions SET status='closed', closed_at=1, closed_by='x', close_reason='done' WHERE assumption_id=?`, a1.ID); err != nil {
		t.Fatal(err)
	}
	got := build(t, v, Alice).Details[id].RecordedAssumptions
	if len(got) != 2 || got[0].ID != a1.ID || got[0].Status != contract.AssumptionClosed || got[1].Status != contract.AssumptionOpen {
		t.Fatalf("typed projection: %+v", got)
	}
	if strings.Contains(string(rawDetail(id)["recordedAssumptions"]), "null") {
		t.Fatal("null leaked")
	}
}
