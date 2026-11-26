package view_test

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/view"
)

// ---- TailView ---------------------------------------------------------------

func epochOf(v *Env, task string) int {
	return v.Count(`SELECT lease_epoch FROM tasks WHERE task_id=?`, task)
}

func fact(t *testing.T, v *Env, task, summary string) int64 {
	t.Helper()
	seq, err := v.E.RecordFencedWrite(bg, "host_local", contract.FencedWrite{TaskID: task, LeaseEpoch: epochOf(v, task), Kind: "progress", Summary: summary, Detail: map[string]any{"secret": "hunter2"}})
	must(t, err)
	return seq
}

func tail(t *testing.T, v *Env, principal, task, seat string, after int64) view.TailView {
	t.Helper()
	tv, err := view.BuildTail(bg, v.St, principal, task, seat, after)
	must(t, err)
	return tv
}

func kinds(tv view.TailView) []string {
	var out []string
	for _, l := range tv.Lines {
		out = append(out, l.Kind)
	}
	return out
}

func hasText(tv view.TailView, sub string) bool {
	for _, l := range tv.Lines {
		if strings.Contains(l.Text, sub) {
			return true
		}
	}
	return false
}

func TestTailCuratedLinesFromTheLedger(t *testing.T) {
	v := New(t)
	id := v.Task("TAIL-1")
	factSeq := fact(t, v, id, "Scout inspected tests/webhook.spec.ts:84")
	openDecOn(t, v, id)
	// an audited denial on this task is a security record, not seat activity
	if _, err := v.E.TaskCommand(bg, core.Caller{PrincipalID: Lead}, id, contract.CmdPause); err == nil {
		t.Fatal("service principal must be refused")
	}

	tv := tail(t, v, Alice, id, "", 0)
	if tv.Version != view.TailVersion || tv.TaskID != id || tv.SeatID != view.LeadSeatID || tv.HostID != "host_local" || tv.Availability != view.TailAvailable {
		t.Fatalf("%+v", tv)
	}
	if tv.LifecycleTier != "PARKED" { // the opened decision parked the task
		t.Fatalf("tier %q", tv.LifecycleTier)
	}
	got := map[string]bool{}
	var prev int64
	for _, l := range tv.Lines {
		got[l.Kind] = true
		if l.Seq <= prev || l.At == 0 || l.Text == "" {
			t.Fatalf("lines must be ordered, timed and non-empty: %+v", tv.Lines)
		}
		prev = l.Seq
		if strings.Contains(strings.ToLower(l.Text), "denied") || strings.Contains(l.Text, "human principal") {
			t.Fatalf("a denial leaked into the tail: %+v", l)
		}
	}
	if !got[view.TailKindFact] || !got[view.TailKindDecisionOpened] || !got[view.TailKindLifecycle] {
		t.Fatalf("kinds %v", kinds(tv))
	}
	if !hasText(tv, "Scout inspected tests/webhook.spec.ts:84") {
		t.Fatalf("fact missing: %+v", tv.Lines)
	}
	found := false
	for _, l := range tv.Lines {
		found = found || (l.Seq == factSeq && l.Kind == view.TailKindFact)
	}
	if !found {
		t.Fatalf("fact must carry its ledger seq %d: %+v", factSeq, tv.Lines)
	}
	// Wire: lines is an array, never null
	raw, _ := json.Marshal(tail(t, v, Alice, id, "", 1<<40))
	if !strings.Contains(string(raw), `"lines":[]`) {
		t.Fatalf("empty tail must encode lines as []: %s", raw)
	}
}

func TestTailNeverExposesTranscriptsOrSecrets(t *testing.T) {
	v := New(t)
	id := v.Task("TAIL-SEC")
	fact(t, v, id, "progress note")
	// untrusted evidence on the same task, and a chat turn on its connection
	sig := v.Signal(ConnA, contract.WorkUpdated, "issue", "TAIL-SEC", func(s *contract.NormalizedSignal) {
		s.UntrustedPayload.Body = "RAW-TRANSCRIPT-BODY api_key=sk-live-123"
	})
	if r, err := v.E.IngestSignal(bg, sig); err != nil || !r.Attached {
		t.Fatalf("%+v %v", r, err)
	}
	raw, _ := json.Marshal(tail(t, v, Alice, id, "", 0))
	for _, bad := range []string{"RAW-TRANSCRIPT-BODY", "sk-live-123", "hunter2", "api_key"} {
		if strings.Contains(string(raw), bad) {
			t.Fatalf("tail leaked %q: %s", bad, raw)
		}
	}
	// an over-long host-supplied summary is clipped
	fact(t, v, id, strings.Repeat("x", 5000)+"\nsecond line")
	tv := tail(t, v, Alice, id, "", 0)
	last := tv.Lines[len(tv.Lines)-1]
	if n := len([]rune(last.Text)); n > 400 || strings.ContainsAny(last.Text, "\n\r") {
		t.Fatalf("line not clipped to one bounded line: %d", n)
	}
}

func TestTailAfterSeqFollowsWithoutRepeats(t *testing.T) {
	v := New(t)
	id := v.Task("TAIL-2")
	s1 := fact(t, v, id, "first")
	s2 := fact(t, v, id, "second")
	all := tail(t, v, Alice, id, "", 0)
	n := len(all.Lines)
	if n < 3 {
		t.Fatalf("%+v", all.Lines)
	}
	if after := tail(t, v, Alice, id, "", s1); len(after.Lines) != 1 || after.Lines[0].Seq != s2 || after.Lines[0].Text != "second" {
		t.Fatalf("afterSeq=%d: %+v", s1, after.Lines)
	}
	last := all.Lines[n-1].Seq
	if none := tail(t, v, Alice, id, "", last); len(none.Lines) != 0 || none.Lines == nil {
		t.Fatalf("nothing new: %+v", none.Lines)
	}
	s3 := fact(t, v, id, "third")
	if next := tail(t, v, Alice, id, "", last); len(next.Lines) != 1 || next.Lines[0].Seq != s3 {
		t.Fatalf("follow must return only the new line: %+v", next.Lines)
	}
	// a follower that resumes from every line it saw sees each line exactly once
	seen := map[int64]int{}
	var cursor int64
	for i := 0; i < 20; i++ {
		page := tail(t, v, Alice, id, "", cursor)
		if len(page.Lines) == 0 {
			break
		}
		for _, l := range page.Lines {
			seen[l.Seq]++
			cursor = l.Seq
		}
	}
	for seq, c := range seen {
		if c != 1 {
			t.Fatalf("seq %d seen %d times", seq, c)
		}
	}
}

func TestTailIsProjectScopedAndAuthenticated(t *testing.T) {
	v := New(t)
	idA := v.Task("TAIL-3")
	must(t, v.St.PutPrincipal(bg, "usr_b_only", contract.PrincipalHuman, "B"))
	must(t, v.St.PutGrant(bg, "usr_b_only", ProjB, contract.TierRoutine))
	_, err := view.BuildTail(bg, v.St, "usr_b_only", idA, "", 0)
	if !errors.Is(err, view.ErrTaskForbidden) {
		t.Fatalf("a proj_b principal must not read a proj_a task: %v", err)
	}
	if _, err := view.BuildTail(bg, v.St, Carol, idA, "", 0); !errors.Is(err, view.ErrTaskForbidden) {
		t.Fatalf("no grants: %v", err)
	}
	if _, err := view.BuildTail(bg, v.St, "usr_ghost", idA, "", 0); !errors.Is(err, view.ErrUnknownPrincipal) {
		t.Fatalf("unknown principal: %v", err)
	}
	if _, err := view.BuildTail(bg, v.St, Alice, "task_nope", "", 0); !errors.Is(err, view.ErrTaskNotFound) {
		t.Fatalf("unknown task: %v", err)
	}
	// Bob holds only the routine tier but is in scope: reading is not a tier decision.
	if _, err := view.BuildTail(bg, v.St, Bob, idA, "", 0); err != nil {
		t.Fatal(err)
	}
	// a read-only projection must not change the ledger
	before := fingerprint(t, v)
	tail(t, v, Alice, idA, "", 0)
	if fingerprint(t, v) != before {
		t.Fatal("BuildTail wrote to the ledger")
	}
}

func TestTailSeatSelection(t *testing.T) {
	v := New(t)
	id := v.Task("TAIL-4")
	if err := v.E.RegisterHost(bg, "host_b", "b", 2, 8); err != nil {
		t.Fatal(err)
	}
	slot, err := v.E.DispatchReadOnlySeat(bg, contract.SeatDispatchRequest{TaskID: id, SeatID: "scout", DriverID: v.Reg.IDs()[0], SnapshotRef: "snap1"})
	must(t, err)
	scout := tail(t, v, Alice, id, "scout", 0)
	if scout.SeatID != "scout" || scout.HostID != slot.HostID || scout.Availability != view.TailAvailable {
		t.Fatalf("%+v (slot on %s)", scout, slot.HostID)
	}
	if !hasText(scout, "Read-only seat scout dispatched") {
		t.Fatalf("the scout's own dispatch belongs to its tail: %+v", scout.Lines)
	}
	if lead := tail(t, v, Alice, id, "", 0); hasText(lead, "Read-only seat scout dispatched") || lead.SeatID != "lead" {
		t.Fatalf("another seat's activity must not appear in the Lead's tail: %+v", lead)
	}
	if _, err := view.BuildTail(bg, v.St, Alice, id, "no_such_seat", 0); !errors.Is(err, view.ErrSeatNotFound) {
		t.Fatalf("%v", err)
	}
	// a never-placed task still has a Lead seat to ask about
	b := v.Signal(ConnB, contract.WorkRequested, "issue", "TAIL-B")
	r, err := v.E.IngestSignal(bg, b)
	must(t, err)
	if tv := tail(t, v, Alice, r.TaskID, "lead", 0); tv.HostID != "" || tv.Availability != view.TailAvailable {
		t.Fatalf("%+v", tv)
	}
}

func TestTailAvailabilityMapping(t *testing.T) {
	v := New(t)
	id := v.Task("TAIL-5")
	fact(t, v, id, "a fact before the host went away")
	if tv := tail(t, v, Alice, id, "", 0); tv.Availability != view.TailAvailable || tv.LifecycleTier != "ACTIVE" {
		t.Fatalf("%+v", tv)
	}

	// host partitioned => host_offline; the ledger lines are still served
	v.Clk.Advance(hbTimeout + time.Second)
	if _, err := v.E.SweepHosts(bg); err != nil {
		t.Fatal(err)
	}
	off := tail(t, v, Alice, id, "", 0)
	if off.Availability != view.TailHostOffline || off.HostID != "host_local" || !hasText(off, "a fact before the host went away") {
		t.Fatalf("%+v", off)
	}
	// heartbeat brings it back
	if _, err := v.E.HostHeartbeat(bg, "host_local", contract.HostHeartbeat{HeldLeases: []contract.HeldLease{{TaskID: id, LeaseEpoch: epochOf(v, id)}}}); err != nil {
		t.Fatal(err)
	}
	if tv := tail(t, v, Alice, id, "", 0); tv.Availability != view.TailAvailable {
		t.Fatalf("%+v", tv)
	}
	// draining is still online
	must(t, v.E.HostCommand(bg, alice, "host_local", contract.HostCmdDrain, "maintenance"))
	if tv := tail(t, v, Alice, id, "", 0); tv.Availability != view.TailAvailable {
		t.Fatalf("a draining host is reachable: %+v", tv)
	}
	must(t, v.E.HostCommand(bg, alice, "host_local", contract.HostCmdUndrain, ""))

	// ARCHIVED => archived_summary_only: lifecycle and decision lines, no facts
	tc(t, v, id, contract.CmdPause)
	tc(t, v, id, contract.CmdArchive)
	v.Clk.Advance(2*time.Minute + time.Second)
	if r, err := v.E.SweepLifecycle(bg, okHooks{}); err != nil || r.Archived != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	arch := tail(t, v, Alice, id, "", 0)
	if arch.Availability != view.TailArchivedSummaryOnly || arch.LifecycleTier != "ARCHIVED" {
		t.Fatalf("%+v", arch)
	}
	if hasText(arch, "a fact before the host went away") {
		t.Fatalf("an archived tail is summary-only: %+v", arch.Lines)
	}
	if len(arch.Lines) == 0 {
		t.Fatal("the lifecycle summary must remain")
	}
	for _, l := range arch.Lines {
		if l.Kind == view.TailKindFact {
			t.Fatalf("fact line in an archived tail: %+v", l)
		}
	}

	// PURGED => purged, no lines
	v.Clk.Advance(7*24*time.Hour + time.Minute)
	if _, err := v.E.SweepLifecycle(bg, okHooks{}); err != nil {
		t.Fatal(err)
	}
	pg := tail(t, v, Alice, id, "", 0)
	if pg.Availability != view.TailPurged || pg.LifecycleTier != "PURGED" || len(pg.Lines) != 0 || pg.Lines == nil {
		t.Fatalf("%+v", pg)
	}
	for _, a := range []view.TailAvailability{pg.Availability, arch.Availability, off.Availability} {
		if !a.Valid() {
			t.Fatalf("invalid availability %q", a)
		}
	}
}

// ---- SSE hub ----------------------------------------------------------------

// countingNotifier wraps the engine's notifier and counts live subscriptions.
type countingNotifier struct {
	e      *core.Engine
	mu     sync.Mutex
	active int
	total  int
}

func (c *countingNotifier) Subscribe() (<-chan struct{}, func()) {
	ch, unsub := c.e.Subscribe()
	c.mu.Lock()
	c.active++
	c.total++
	c.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() { c.mu.Lock(); c.active--; c.mu.Unlock() })
		unsub()
	}
}

func (c *countingNotifier) counts() (active, total int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active, c.total
}

func newHub(v *Env) (*view.Hub, *countingNotifier) {
	n := &countingNotifier{e: v.E}
	return view.NewHub(v.St, n, view.HubOptions{Now: v.Clk.Now, Debounce: 10 * time.Millisecond}), n
}

func expectEvent(t *testing.T, s *view.Subscription, why string) view.ViewChangedEvent {
	t.Helper()
	select {
	case ev := <-s.C:
		return ev
	case <-time.After(3 * time.Second):
		t.Fatalf("no view_changed: %s", why)
	}
	return view.ViewChangedEvent{}
}

func expectQuiet(t *testing.T, s *view.Subscription, why string) {
	t.Helper()
	select {
	case ev := <-s.C:
		t.Fatalf("unexpected view_changed (%s): %+v", why, ev)
	case <-time.After(400 * time.Millisecond):
	}
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

func hashOf(t *testing.T, etag string) string {
	t.Helper()
	p := strings.SplitN(etag, "_", 4)
	if len(p) != 4 {
		t.Fatalf("etag shape %q", etag)
	}
	return p[2]
}

func TestHubEmitsOnlyWhenThePrincipalsViewChanges(t *testing.T) {
	v := New(t)
	must(t, v.St.PutPrincipal(bg, "usr_a_only", contract.PrincipalHuman, "A"))
	must(t, v.St.PutGrant(bg, "usr_a_only", ProjA, contract.TierRoutine))
	must(t, v.St.PutPrincipal(bg, "usr_b_only", contract.PrincipalHuman, "B"))
	must(t, v.St.PutGrant(bg, "usr_b_only", ProjB, contract.TierRoutine))
	h, _ := newHub(v)
	subA, err := h.Subscribe(bg, "usr_a_only", "")
	must(t, err)
	defer subA.Close()
	subB, err := h.Subscribe(bg, "usr_b_only", "")
	must(t, err)
	defer subB.Close()
	subAll, err := h.Subscribe(bg, Alice, "")
	must(t, err)
	defer subAll.Close()
	expectQuiet(t, subA, "nothing changed since subscribing")
	expectQuiet(t, subAll, "nothing changed since subscribing")

	// a change in proj_b: visible to usr_b_only and Alice, invisible to usr_a_only
	r, err := v.E.IngestSignal(bg, v.Signal(ConnB, contract.WorkRequested, "issue", "ONLY-B"))
	must(t, err)
	if !r.Created {
		t.Fatalf("%+v", r)
	}
	evB := expectEvent(t, subB, "proj_b task opened")
	expectEvent(t, subAll, "proj_b task opened (Alice sees every project)")
	expectQuiet(t, subA, "a proj_b mutation must not invalidate a proj_a-only subscriber")

	// the event is exactly what a fresh view would return for that principal
	doc := build(t, v, "usr_b_only")
	if evB.Version != 1 || evB.Seq <= 0 || hashOf(t, evB.SnapshotEtag) != hashOf(t, doc.SnapshotEtag) || !strings.HasSuffix(evB.SnapshotEtag, "_usr_b_only") {
		t.Fatalf("event %+v vs view etag %s", evB, doc.SnapshotEtag)
	}

	// a change in proj_a: the reverse. (A work_updated signal opens a read-only task that
	// takes no slot: a placed task would also move the host usage every principal sees.)
	if r, err := v.E.IngestSignal(bg, v.Signal(ConnA, contract.WorkUpdated, "issue", "ONLY-A")); err != nil || !r.Created || r.WriteAuthority {
		t.Fatalf("%+v %v", r, err)
	}
	expectEvent(t, subA, "proj_a task opened")
	expectEvent(t, subAll, "proj_a task opened")
	expectQuiet(t, subB, "a proj_a mutation must not invalidate a proj_b-only subscriber")

	// a commit that changes nobody's view (a denial recorded on no task, an echo) is silent
	if _, err := v.E.TaskCommand(bg, core.Caller{PrincipalID: Lead}, "task_nope", contract.CmdPause); err == nil {
		t.Fatal("unknown task")
	}
	expectQuiet(t, subA, "a commit with no visible change")
	expectQuiet(t, subB, "a commit with no visible change")
}

func TestHubIdlePumpHoldsNoNotifierSubscriptionAndStopsDelivering(t *testing.T) {
	v := New(t)
	h, n := newHub(v)
	if a, _ := n.counts(); a != 0 {
		t.Fatal("a hub with no subscribers must not subscribe to the engine")
	}
	if _, err := h.Subscribe(bg, "usr_ghost", ""); !errors.Is(err, view.ErrUnknownPrincipal) {
		t.Fatalf("%v", err)
	}
	if a, _ := n.counts(); a != 0 {
		t.Fatalf("an unknown principal must not start the pump: %d", a)
	}
	s1, err := h.Subscribe(bg, Alice, "")
	must(t, err)
	s2, err := h.Subscribe(bg, Alice, "")
	must(t, err)
	if a, _ := n.counts(); a != 1 {
		t.Fatalf("one in-process pump for all subscribers, got %d", a)
	}
	v.Task("IDLE-1")
	expectEvent(t, s1, "first subscriber")
	expectEvent(t, s2, "second subscriber of the same principal")
	s1.Close()
	s1.Close() // idempotent
	if a, _ := n.counts(); a != 1 {
		t.Fatalf("pump must stay while a subscriber remains: %d", a)
	}
	s2.Close()
	eventually(t, "pump unsubscribes from the engine when the last subscriber leaves", func() bool { a, _ := n.counts(); return a == 0 })
	// and comes back for the next subscriber
	s3, err := h.Subscribe(bg, Alice, "")
	must(t, err)
	defer s3.Close()
	v.Task("IDLE-2")
	expectEvent(t, s3, "re-subscribed pump")
	if _, total := n.counts(); total != 2 {
		t.Fatalf("pump restarts: %d", total)
	}
}

func TestHubSlowSubscriberNeverBlocksWritersAndSeesLatest(t *testing.T) {
	v := New(t)
	h, _ := newHub(v)
	s, err := h.Subscribe(bg, Alice, "")
	must(t, err)
	defer s.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 30; i++ { // nobody is reading s.C
			v.Task("BURST-" + string(rune('a'+i%26)) + string(rune('A'+i/26)))
		}
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("writers blocked by a slow subscriber")
	}
	time.Sleep(200 * time.Millisecond)
	ev := expectEvent(t, s, "burst")
	doc := build(t, v, Alice)
	// the pending event covers every commit since: it is the latest one
	if hashOf(t, ev.SnapshotEtag) != hashOf(t, doc.SnapshotEtag) {
		t.Fatalf("a slow subscriber must see the latest state, not a stale one: %s vs %s", ev.SnapshotEtag, doc.SnapshotEtag)
	}
	expectQuiet(t, s, "coalesced into one pending event")
}

func TestHubKnownEtagClosesTheGapBetweenViewAndSubscribe(t *testing.T) {
	v := New(t)
	h, _ := newHub(v)
	stale := build(t, v, Alice).SnapshotEtag
	v.Task("GAP-1") // the view moved on after the client's GET /v1/view
	s, err := h.Subscribe(bg, Alice, stale)
	must(t, err)
	defer s.Close()
	ev := expectEvent(t, s, "stale known etag")
	if hashOf(t, ev.SnapshotEtag) != hashOf(t, build(t, v, Alice).SnapshotEtag) {
		t.Fatalf("%+v", ev)
	}
	// holding a current etag: nothing to say
	cur := build(t, v, Alice).SnapshotEtag
	s2, err := h.Subscribe(bg, Alice, cur)
	must(t, err)
	defer s2.Close()
	expectQuiet(t, s2, "client already current")
	// a garbage etag is ignored, not an error
	s3, err := h.Subscribe(bg, Alice, "garbage")
	must(t, err)
	defer s3.Close()
	expectQuiet(t, s3, "unparseable etag ignored")
}

func TestHubSeesConfigWritesAsViewChanges(t *testing.T) {
	v := New(t)
	h, _ := newHub(v)
	s, err := h.Subscribe(bg, Alice, "")
	must(t, err)
	defer s.Close()
	// disabling a connection is visible in the connections list of the view
	raw, _ := json.Marshal(contract.ConnectionConfigPayload{Enabled: false, PrimaryDecisionChannel: true, RateLimit: core.DefaultRateLimit, CircuitBreaker: core.DefaultCircuitBreaker})
	if _, err := v.E.PutConfig(bg, alice, core.ConfigPut{Resource: contract.ResourceConnections, Key: ConnA, ExpectedRev: 0, Config: raw}); err != nil {
		t.Fatal(err)
	}
	expectEvent(t, s, "a tighten that disables a connection changes the view")
}
