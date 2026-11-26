package view

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTailViewWireShape(t *testing.T) {
	tv := TailView{Version: TailVersion, TaskID: "task_1", SeatID: "seat_1", HostID: "host_1", LifecycleTier: "PARKED", Availability: TailAvailable,
		Lines: []TailLine{{At: 1795433950000, Kind: TailKindFact, Text: "x"}, {At: 2, Kind: TailKindLifecycle, Text: "y", Seq: 42}}}
	b, err := json.Marshal(tv)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	for k, want := range map[string]any{"version": 1.0, "taskId": "task_1", "seatId": "seat_1", "hostId": "host_1", "lifecycleTier": "PARKED", "availability": "available"} {
		if m[k] != want {
			t.Fatalf("%s = %v, want %v", k, m[k], want)
		}
	}
	lines := m["lines"].([]any)
	if first := lines[0].(map[string]any); first["seq"] != nil || first["at"] != 1795433950000.0 || first["kind"] != "fact" || first["text"] != "x" {
		t.Fatalf("a line without a ledger event omits seq: %v", first)
	}
	if second := lines[1].(map[string]any); second["seq"] != 42.0 {
		t.Fatalf("seq missing: %v", second)
	}
	// the documented example (no seq) decodes: seq is additive
	var doc TailView
	if err := json.Unmarshal([]byte(`{"version":1,"taskId":"t","seatId":"s","hostId":"h","lifecycleTier":"PARKED","availability":"host_offline","lines":[{"at":1,"kind":"fact","text":"a"}]}`), &doc); err != nil || doc.Availability != TailHostOffline || doc.Lines[0].Seq != 0 {
		t.Fatalf("%+v %v", doc, err)
	}
}

func TestTailAvailabilityIsClosed(t *testing.T) {
	for _, a := range []TailAvailability{"available", "host_offline", "archived_summary_only", "purged"} {
		if !a.Valid() {
			t.Fatalf("%q", a)
		}
	}
	for _, a := range []TailAvailability{"", "offline", "archived"} {
		if a.Valid() {
			t.Fatalf("%q must be invalid", a)
		}
	}
}

func TestViewChangedEventWireShape(t *testing.T) {
	b, _ := json.Marshal(ViewChangedEvent{Version: Version, SnapshotEtag: `"abc"`, Seq: 9})
	for _, want := range []string{`"version":1`, `"snapshotEtag":"\"abc\""`, `"seq":9`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("missing %s in %s", want, b)
		}
	}
	if EventViewChanged != "view_changed" {
		t.Fatal("SSE event name changed")
	}
}
