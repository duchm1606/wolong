package core_test

import (
	"encoding/base64"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
)

// The seat roster over a hand-built ledger. Every figure below is worked out
// from the rows in seatsFixture, which writes the ledger directly so each
// derivation tier is exercised on its own.
//
//	slot            task proj host        seat        state     started  released dispatch      usage reports (recorded)
//	sl_ver_m2       ta2  A    host_b      verifier    active    -70k     -        -             reported 5/5/0/0 $0.10 (-60k), unavailable (-50k)
//	sl_ver_m1       ta2  A    host_b      verifier    released  -90k     -80k     -             reported 7/3/0/0 $0.20 (-85k)
//	sl_tie_z        ta1  A    host_b      tie-z       released  -90k     -80k     -             -
//	sl_tie_a        ta1  A    host_b      tie-a       released  -90k     -80k     -             -
//	sl_b1           tb1  B    host_local  lead        active    -100k    -        -             -
//	sl_x_a2         ta2  A    host_c      weird       released  -150k    -140k    -             reported 1/2/3/4, no price (-145k), role custom
//	sl_rev_a2       ta2  A    host_b      reviewer-1  active    -200k    -        -             -
//	sl_ver_a1       ta1  A    host_b      verifier-2  released  -300k    -250k    -             reported 0/0/0/0 $0.00 (-260k)
//	sl_scout_a1     ta1  A    host_b      scout       released  -500k    -400k    scout/m-scout unavailable (-450k)
//	sl_lead_a1      ta1  A    host_local  lead        active    -600k    -        -             reported 100/50/10/5 $0.25 (-300k), role builder
//	sl_none         ta1  A    host_local  helper      released  -700k    -690k    -             -
//	sl_lead_disp    ta2  A    host_local  lead        released  -800k    -750k    builder       -
type seatsRig struct {
	*Env
	t0 int64
}

const (
	pa     = "usr_proj_a_only"
	ghost  = "usr_ghost"
	taskA1 = "ta1"
	taskA2 = "ta2"
	taskB1 = "tb1"
)

func seatsFixture(t *testing.T) *seatsRig {
	t.Helper()
	v := New(t)
	r := &seatsRig{Env: v, t0: v.Clk.Now().UnixMilli()}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := v.St.DB().Exec(query, args...); err != nil {
			t.Fatalf("fixture SQL failed: %v\n%s", err, query)
		}
	}
	must(t, v.St.PutPrincipal(bg, pa, contract.PrincipalHuman, "pa"))
	must(t, v.St.PutGrant(bg, pa, ProjA, contract.TierRoutine))

	host := func(id, status string, draining int) {
		exec(`INSERT INTO hosts(host_id,label,status,last_heartbeat_at,harnesses,quota_limit,open_tasks_limit,draining) VALUES (?,?,?,?, '[]',4,8,?)`, id, "label "+id, status, r.t0, draining)
	}
	host("host_b", "online", 0)
	host("host_c", "online", 1)
	host("host_d", "partitioned", 0)
	host("host_e", "dead", 0)

	for _, tk := range [][2]string{{taskA1, ProjA}, {taskA2, ProjA}, {taskB1, ProjB}} {
		exec(`INSERT INTO tasks(task_id,project_id,origin_connection_id,ref_kind,ref_id,ref_url,title,status,lifecycle_tier,write_authority,lease_epoch,created_at,updated_at,home_host_id,ever_started)
			VALUES (?,?,?,'issue',?,?,?,'active','ACTIVE',0,1,?,?,'host_local',1)`, tk[0], tk[1], ConnA, tk[0], "https://example.invalid/"+tk[0], "title "+tk[0], r.t0-1_000_000, r.t0-1_000_000)
	}

	slot := func(id, task, hostID, seat, driver string, ro int, epoch int64, startedAgo int64, releasedAgo int64) {
		state, released := "active", any(nil)
		if releasedAgo != 0 {
			state, released = "released", r.t0-releasedAgo
		}
		exec(`INSERT INTO seat_slots(slot_id,task_id,host_id,seat_id,driver_id,read_only,lease_epoch,state,started_at,released_at) VALUES (?,?,?,?,?,?,?,?,?,?)`,
			id, task, hostID, seat, driver, ro, epoch, state, r.t0-startedAgo, released)
	}
	slot("sl_ver_m2", taskA2, "host_b", "verifier", "drv_ro", 1, 2, 70_000, 0)
	slot("sl_ver_m1", taskA2, "host_b", "verifier", "drv_ro", 1, 2, 90_000, 80_000)
	slot("sl_tie_z", taskA1, "host_b", "tie-z", "drv_ro", 1, 1, 90_000, 80_000)
	slot("sl_tie_a", taskA1, "host_b", "tie-a", "drv_ro", 1, 1, 90_000, 80_000)
	slot("sl_b1", taskB1, "host_local", "lead", "drv_rw", 0, 1, 100_000, 0)
	slot("sl_x_a2", taskA2, "host_c", "weird", "", 1, 1, 150_000, 140_000)
	slot("sl_rev_a2", taskA2, "host_b", "reviewer-1", "drv_ro", 1, 1, 200_000, 0)
	slot("sl_ver_a1", taskA1, "host_b", "verifier-2", "drv_ro", 1, 1, 300_000, 250_000)
	slot("sl_scout_a1", taskA1, "host_b", "scout", "drv_ro", 1, 1, 500_000, 400_000)
	slot("sl_lead_a1", taskA1, "host_local", "lead", "drv_rw", 0, 1, 600_000, 0)
	slot("sl_none", taskA1, "host_local", "helper", "drv_rw", 0, 1, 700_000, 690_000)
	slot("sl_lead_disp", taskA2, "host_local", "lead", "drv_rw", 0, 0, 800_000, 750_000)

	exec(`INSERT INTO seat_dispatches(slot_id,task_id,host_id,role,model,created_at) VALUES ('sl_scout_a1',?,'host_b','scout','m-scout',?)`, taskA1, r.t0-500_000)
	exec(`INSERT INTO seat_dispatches(slot_id,task_id,host_id,role,model,created_at) VALUES ('sl_lead_disp',?,'host_local','builder','',?)`, taskA2, r.t0-800_000)

	usage := func(key, task, project, hostID, seat, role, driver, model string, epoch, agoRecorded, in, out, cr, cw int64, cost any, source string) {
		exec(`INSERT INTO seat_usage(dedup_key,task_id,project_id,host_id,seat_id,role,driver_id,model,lease_epoch,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,cost_usd,usage_source,duration_ms,recorded_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,?)`, key, task, project, hostID, seat, role, driver, model, epoch, in, out, cr, cw, cost, source, r.t0-agoRecorded)
	}
	usage("u_m2a", taskA2, ProjA, "host_b", "verifier", "verifier", "drv_ro", "m-v", 2, 60_000, 5, 5, 0, 0, 0.10, contract.UsageReported)
	usage("u_m2b", taskA2, ProjA, "host_b", "verifier", "verifier", "drv_ro", "m-v", 2, 50_000, 0, 0, 0, 0, nil, contract.UsageUnavailable)
	usage("u_m1", taskA2, ProjA, "host_b", "verifier", "verifier", "drv_ro", "m-v", 2, 85_000, 7, 3, 0, 0, 0.20, contract.UsageReported)
	usage("u_x", taskA2, ProjA, "host_c", "weird", "custom", "drv_u", "m-u", 1, 145_000, 1, 2, 3, 4, nil, contract.UsageReported)
	usage("u_ver_a1", taskA1, ProjA, "host_b", "verifier-2", "", "drv_ro", "", 1, 260_000, 0, 0, 0, 0, 0.0, contract.UsageReported)
	usage("u_scout", taskA1, ProjA, "host_b", "scout", "scout", "drv_ro", "m-scout", 1, 450_000, 0, 0, 0, 0, nil, contract.UsageUnavailable)
	usage("u_lead", taskA1, ProjA, "host_local", "lead", "builder", "drv_rw", "m-lead", 1, 300_000, 100, 50, 10, 5, 0.25, contract.UsageReported)
	return r
}

func seatsAs(t *testing.T, v *Env, principal string, q contract.SeatsQuery) contract.SeatsResponse {
	t.Helper()
	resp, err := v.E.Seats(bg, core.Caller{PrincipalID: principal}, q)
	must(t, err)
	return resp
}

func slotIDs(resp contract.SeatsResponse) []string {
	ids := []string{}
	for _, s := range resp.Seats {
		ids = append(ids, s.SlotID)
	}
	return ids
}

func seatByID(t *testing.T, resp contract.SeatsResponse, id string) contract.SeatRecord {
	t.Helper()
	for _, s := range resp.Seats {
		if s.SlotID == id {
			return s
		}
	}
	t.Fatalf("seat %s is not in %v", id, slotIDs(resp))
	return contract.SeatRecord{}
}

var allSeatsNewestFirst = []string{"sl_ver_m2", "sl_ver_m1", "sl_tie_z", "sl_tie_a", "sl_b1", "sl_x_a2", "sl_rev_a2", "sl_ver_a1", "sl_scout_a1", "sl_lead_a1", "sl_none", "sl_lead_disp"}

func i64(n int64) *int64     { return &n }
func f64(f float64) *float64 { return &f }

// Newest first with slot_id breaking ties, and each seat's own facts.
func TestSeatsRosterOrderAndFacts(t *testing.T) {
	r := seatsFixture(t)
	resp := seatsAs(t, r.Env, Alice, contract.SeatsQuery{})
	if got := slotIDs(resp); !slices.Equal(got, allSeatsNewestFirst) {
		t.Fatalf("order:\n got %v\nwant %v", got, allSeatsNewestFirst)
	}
	if resp.AsOf != r.t0 || resp.NextCursor != "" {
		t.Fatalf("asOf %d (want %d) nextCursor %q", resp.AsOf, r.t0, resp.NextCursor)
	}

	// An active seat's duration runs to asOf; a released seat's to its release.
	m2 := seatByID(t, resp, "sl_ver_m2")
	if m2.State != "active" || m2.ReleasedAt != nil || m2.DurationMS != 70_000 || m2.StartedAt != r.t0-70_000 ||
		m2.TaskID != taskA2 || m2.ProjectID != ProjA || m2.HostID != "host_b" || m2.SeatID != "verifier" || m2.DriverID != "drv_ro" || !m2.ReadOnly {
		t.Fatalf("active seat: %+v", m2)
	}
	sc := seatByID(t, resp, "sl_scout_a1")
	if sc.State != "released" || sc.ReleasedAt == nil || *sc.ReleasedAt != r.t0-400_000 || sc.DurationMS != 100_000 {
		t.Fatalf("released seat: %+v", sc)
	}
	lead := seatByID(t, resp, "sl_lead_a1")
	if lead.ReadOnly || lead.DurationMS != 600_000 {
		t.Fatalf("lead seat: %+v", lead)
	}

	// A clock that runs behind the ledger never yields a negative duration.
	r.Clk.Advance(-2 * time.Hour)
	back := seatsAs(t, r.Env, Alice, contract.SeatsQuery{})
	if d := seatByID(t, back, "sl_ver_m2").DurationMS; d != 0 {
		t.Fatalf("duration with the clock behind the ledger: %d", d)
	}
}

// Role comes from, in order: the dispatch; the Lead seat; the usage report's own
// word; the seat id's prefix; and otherwise it is unknown, never guessed.
func TestSeatsRoleModelDriverDerivation(t *testing.T) {
	r := seatsFixture(t)
	resp := seatsAs(t, r.Env, Alice, contract.SeatsQuery{})
	for _, want := range []struct{ slot, role, model, driver string }{
		{"sl_lead_disp", "builder", "", "drv_rw"}, // 1: dispatch role beats the Lead seat id
		{"sl_scout_a1", "scout", "m-scout", "drv_ro"},
		{"sl_lead_a1", "lead", "m-lead", "drv_rw"}, // 2: Lead seat beats the usage report's "builder"
		{"sl_b1", "lead", "", "drv_rw"},
		{"sl_x_a2", "custom", "m-u", "drv_u"}, // 3: the usage report's role, and its driver where the slot has none
		{"sl_ver_m2", "verifier", "m-v", "drv_ro"},
		{"sl_ver_a1", "verifier", "", "drv_ro"}, // 3: usage role empty, so 4: seat id prefix verifier-*
		{"sl_rev_a2", "reviewer", "", "drv_ro"}, // 4: prefix reviewer-*
		{"sl_tie_a", "", "", "drv_ro"},          // unknown: "tie-a" says nothing, and nothing defaults to verifier
		{"sl_none", "", "", "drv_rw"},
	} {
		got := seatByID(t, resp, want.slot)
		if got.Role != want.role || got.Model != want.model || got.DriverID != want.driver {
			t.Errorf("%s: role %q model %q driver %q, want %q %q %q", want.slot, got.Role, got.Model, got.DriverID, want.role, want.model, want.driver)
		}
	}
}

// Unreported, unavailable, reported-zero and unpriced are four different answers.
func TestSeatsUsageKeepsUnknownDistinctFromZero(t *testing.T) {
	r := seatsFixture(t)
	resp := seatsAs(t, r.Env, Alice, contract.SeatsQuery{})

	if u := seatByID(t, resp, "sl_none").Usage; u != nil {
		t.Fatalf("a seat nobody reported on has usage %+v", u)
	}
	// Unavailable: no figures at all, not zeros.
	if u := seatByID(t, resp, "sl_scout_a1").Usage; !reflect.DeepEqual(u, &contract.SeatUsage{Source: "unavailable"}) {
		t.Fatalf("unavailable usage: %+v", u)
	}
	// Reported zero tokens at a price of exactly zero: real zeros, all present.
	zero := seatByID(t, resp, "sl_ver_a1").Usage
	if !reflect.DeepEqual(zero, &contract.SeatUsage{Source: "reported", InputTokens: i64(0), OutputTokens: i64(0), CacheReadTokens: i64(0), CacheWriteTokens: i64(0), TotalTokens: i64(0), CostUSD: f64(0)}) {
		t.Fatalf("reported zero usage: %+v", zero)
	}
	// Reported tokens that were never priced: the cost is unknown, not 0.
	unpriced := seatByID(t, resp, "sl_x_a2").Usage
	if !reflect.DeepEqual(unpriced, &contract.SeatUsage{Source: "reported", InputTokens: i64(1), OutputTokens: i64(2), CacheReadTokens: i64(3), CacheWriteTokens: i64(4), TotalTokens: i64(10)}) {
		t.Fatalf("unpriced usage: %+v", unpriced)
	}
	lead := seatByID(t, resp, "sl_lead_a1").Usage
	if !reflect.DeepEqual(lead, &contract.SeatUsage{Source: "reported", InputTokens: i64(100), OutputTokens: i64(50), CacheReadTokens: i64(10), CacheWriteTokens: i64(5), TotalTokens: i64(165), CostUSD: f64(0.25)}) {
		t.Fatalf("lead usage: %+v", lead)
	}
}

// Two slots of one (task, host, seat, epoch) split its reports by when they were
// recorded; no report is counted twice or lost.
func TestSeatsUsageAcrossSlotsOfOneTupleIsNeverDoubleCounted(t *testing.T) {
	r := seatsFixture(t)
	resp := seatsAs(t, r.Env, Alice, contract.SeatsQuery{})

	// u_m1 (-85k) falls in m1's life [-90k, -70k); u_m2a (-60k) and u_m2b (-50k) in m2's.
	m1 := seatByID(t, resp, "sl_ver_m1").Usage
	if !reflect.DeepEqual(m1, &contract.SeatUsage{Source: "reported", InputTokens: i64(7), OutputTokens: i64(3), CacheReadTokens: i64(0), CacheWriteTokens: i64(0), TotalTokens: i64(10), CostUSD: f64(0.20)}) {
		t.Fatalf("first slot: %+v", m1)
	}
	// m2 aggregates a reported report and an unavailable one: the figures of the
	// reported one, and no cost because one report behind the seat has none.
	m2 := seatByID(t, resp, "sl_ver_m2").Usage
	if !reflect.DeepEqual(m2, &contract.SeatUsage{Source: "reported", InputTokens: i64(5), OutputTokens: i64(5), CacheReadTokens: i64(0), CacheWriteTokens: i64(0), TotalTokens: i64(10)}) {
		t.Fatalf("second slot: %+v", m2)
	}

	// Across the whole roster every reported token appears exactly once.
	var total int64
	for _, s := range resp.Seats {
		if s.Usage != nil && s.Usage.TotalTokens != nil {
			total += *s.Usage.TotalTokens
		}
	}
	var want int64
	if err := r.St.DB().QueryRow(`SELECT COALESCE(SUM(input_tokens+output_tokens+cache_read_tokens+cache_write_tokens),0) FROM seat_usage`).Scan(&want); err != nil {
		t.Fatal(err)
	}
	if total != want || total != 10+10+10+165 {
		t.Fatalf("tokens across seats %d, in the usage ledger %d", total, want)
	}

	// A report recorded before any slot of its tuple started is kept, on the first slot.
	if _, err := r.St.DB().Exec(`INSERT INTO seat_usage(dedup_key,task_id,project_id,host_id,seat_id,lease_epoch,input_tokens,usage_source,recorded_at) VALUES ('u_early',?,?,'host_b','verifier',2,1,'reported',?)`, taskA2, ProjA, r.t0-1_000_000); err != nil {
		t.Fatal(err)
	}
	resp = seatsAs(t, r.Env, Alice, contract.SeatsQuery{})
	if got := *seatByID(t, resp, "sl_ver_m1").Usage.InputTokens; got != 8 {
		t.Fatalf("early report: first slot input tokens %d, want 8", got)
	}
	if got := *seatByID(t, resp, "sl_ver_m2").Usage.InputTokens; got != 5 {
		t.Fatalf("early report moved the second slot: %d", got)
	}
}

// A caller sees only seats of projects it holds a grant in.
func TestSeatsAreScopedToTheCallersGrants(t *testing.T) {
	r := seatsFixture(t)

	all := seatsAs(t, r.Env, Alice, contract.SeatsQuery{})
	onlyA := seatsAs(t, r.Env, pa, contract.SeatsQuery{})
	if len(all.Seats) != 12 || len(onlyA.Seats) != 11 {
		t.Fatalf("alice sees %d seats, the proj_a-only principal %d", len(all.Seats), len(onlyA.Seats))
	}
	for _, s := range onlyA.Seats {
		if s.ProjectID != ProjA || s.SlotID == "sl_b1" {
			t.Fatalf("proj_a-only principal sees %+v", s)
		}
	}
	if !slices.Equal(slotIDs(onlyA), slices.DeleteFunc(slices.Clone(allSeatsNewestFirst), func(id string) bool { return id == "sl_b1" })) {
		t.Fatalf("proj_a-only order: %v", slotIDs(onlyA))
	}

	// Asking for a project the caller has no grant in is refused, even with a task filter.
	_, err := r.E.Seats(bg, core.Caller{PrincipalID: pa}, contract.SeatsQuery{ProjectID: ProjB})
	wantCode(t, err, "no_authority")
	_, err = r.E.Seats(bg, core.Caller{PrincipalID: pa}, contract.SeatsQuery{ProjectID: ProjB, TaskID: taskB1})
	wantCode(t, err, "no_authority")
	// A task of another project, named without a project, is just not visible.
	leak := seatsAs(t, r.Env, pa, contract.SeatsQuery{TaskID: taskB1})
	if len(leak.Seats) != 0 || leak.Seats == nil {
		t.Fatalf("task filter leaked another project's seats: %+v", leak.Seats)
	}
	// Likewise a task of the right project named under the wrong project.
	both := seatsAs(t, r.Env, Alice, contract.SeatsQuery{ProjectID: ProjB, TaskID: taskA1})
	if len(both.Seats) != 0 {
		t.Fatalf("task outside the project filter: %+v", both.Seats)
	}
	if only := seatsAs(t, r.Env, Alice, contract.SeatsQuery{ProjectID: ProjB}); !slices.Equal(slotIDs(only), []string{"sl_b1"}) {
		t.Fatalf("project filter: %v", slotIDs(only))
	}

	// No grants: an empty roster and no hosts, not another project's.
	none := seatsAs(t, r.Env, Carol, contract.SeatsQuery{})
	if none.Seats == nil || none.Hosts == nil || len(none.Seats) != 0 || len(none.Hosts) != 0 || none.AsOf != r.t0 {
		t.Fatalf("a principal with no grants sees %+v", none)
	}
	_, err = r.E.Seats(bg, core.Caller{PrincipalID: Carol}, contract.SeatsQuery{ProjectID: ProjA})
	wantCode(t, err, "no_authority")
	// Unknown principals are refused with or without a filter.
	_, err = r.E.Seats(bg, core.Caller{PrincipalID: ghost}, contract.SeatsQuery{})
	wantCode(t, err, "unknown_principal")
	_, err = r.E.Seats(bg, core.Caller{PrincipalID: ghost}, contract.SeatsQuery{ProjectID: ProjA})
	wantCode(t, err, "unknown_principal")
}

func TestSeatsFilters(t *testing.T) {
	r := seatsFixture(t)
	check := func(name string, q contract.SeatsQuery, want ...string) {
		t.Helper()
		if got := slotIDs(seatsAs(t, r.Env, Alice, q)); !slices.Equal(got, want) {
			t.Errorf("%s:\n got %v\nwant %v", name, got, want)
		}
	}
	check("host", contract.SeatsQuery{HostID: "host_c"}, "sl_x_a2")
	check("host with no seats", contract.SeatsQuery{HostID: "host_e"})
	check("unknown host", contract.SeatsQuery{HostID: "host_nope"})
	check("task", contract.SeatsQuery{TaskID: taskB1}, "sl_b1")
	check("task and host", contract.SeatsQuery{TaskID: taskA2, HostID: "host_local"}, "sl_lead_disp")
	check("active", contract.SeatsQuery{State: "active"}, "sl_ver_m2", "sl_b1", "sl_rev_a2", "sl_lead_a1")
	check("released", contract.SeatsQuery{State: "released"}, "sl_ver_m1", "sl_tie_z", "sl_tie_a", "sl_x_a2", "sl_ver_a1", "sl_scout_a1", "sl_none", "sl_lead_disp")
	check("all", contract.SeatsQuery{State: "all"}, allSeatsNewestFirst...)
	check("active in a project", contract.SeatsQuery{State: "active", ProjectID: ProjA}, "sl_ver_m2", "sl_rev_a2", "sl_lead_a1")
	// since is inclusive.
	check("since", contract.SeatsQuery{Since: r.t0 - 150_000}, "sl_ver_m2", "sl_ver_m1", "sl_tie_z", "sl_tie_a", "sl_b1", "sl_x_a2")
	check("since after everything", contract.SeatsQuery{Since: r.t0 + 1})
	check("limit", contract.SeatsQuery{Limit: 2}, "sl_ver_m2", "sl_ver_m1")

	// Hosts are narrowed by the host filter and left whole by every other.
	if hs := seatsAs(t, r.Env, Alice, contract.SeatsQuery{HostID: "host_c"}).Hosts; len(hs) != 1 || hs[0].HostID != "host_c" {
		t.Fatalf("host filter on hosts: %+v", hs)
	}
	if hs := seatsAs(t, r.Env, Alice, contract.SeatsQuery{HostID: "host_nope"}).Hosts; hs == nil || len(hs) != 0 {
		t.Fatalf("unknown host filter on hosts: %+v", hs)
	}
	if hs := seatsAs(t, r.Env, Alice, contract.SeatsQuery{TaskID: taskB1, State: "released"}).Hosts; len(hs) != 5 {
		t.Fatalf("hosts under a seat filter: %+v", hs)
	}
}

func TestSeatsKeysetPagination(t *testing.T) {
	r := seatsFixture(t)
	for _, limit := range []int{1, 2, 3, 5, 11, 12, 13} {
		var got []string
		cursor := ""
		pages := 0
		for {
			resp := seatsAs(t, r.Env, Alice, contract.SeatsQuery{Limit: limit, Cursor: cursor})
			got = append(got, slotIDs(resp)...)
			pages++
			if resp.NextCursor == "" {
				break
			}
			if len(resp.Seats) != limit {
				t.Fatalf("limit %d: a page with a next cursor holds %d seats", limit, len(resp.Seats))
			}
			cursor = resp.NextCursor
			if pages > 20 {
				t.Fatalf("limit %d: pagination does not end", limit)
			}
		}
		if !slices.Equal(got, allSeatsNewestFirst) {
			t.Errorf("limit %d walked\n got %v\nwant %v", limit, got, allSeatsNewestFirst)
		}
		if want := (12 + limit - 1) / limit; limit < 12 && pages != want {
			t.Errorf("limit %d took %d pages, want %d", limit, pages, want)
		}
	}

	// A seat that starts after page one was read does not shift page two, and the
	// cursor keeps its meaning when the page it came from is gone.
	first := seatsAs(t, r.Env, Alice, contract.SeatsQuery{Limit: 3})
	if _, err := r.St.DB().Exec(`INSERT INTO seat_slots(slot_id,task_id,host_id,seat_id,state,started_at,released_at) VALUES ('sl_new',?, 'host_e','n','released',?,?)`, taskA1, r.t0-1, r.t0); err != nil {
		t.Fatal(err)
	}
	next := seatsAs(t, r.Env, Alice, contract.SeatsQuery{Limit: 3, Cursor: first.NextCursor})
	if got := slotIDs(next); !slices.Equal(got, []string{"sl_tie_a", "sl_b1", "sl_x_a2"}) {
		t.Fatalf("page two after a new seat: %v", got)
	}

	// Filters apply along with the cursor.
	p1 := seatsAs(t, r.Env, Alice, contract.SeatsQuery{State: "released", Limit: 2})
	p2 := seatsAs(t, r.Env, Alice, contract.SeatsQuery{State: "released", Limit: 2, Cursor: p1.NextCursor})
	if got := slotIDs(p2); !slices.Equal(got, []string{"sl_tie_z", "sl_tie_a"}) {
		t.Fatalf("filtered page two: %v", got)
	}
}

func TestSeatsRejectBadQueries(t *testing.T) {
	r := seatsFixture(t)
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	for name, q := range map[string]contract.SeatsQuery{
		"unknown state":                {State: "running"},
		"state case":                   {State: "Active"},
		"negative since":               {Since: -1},
		"negative limit":               {Limit: -1},
		"limit over the max":           {Limit: contract.SeatsMaxLimit + 1},
		"cursor not base64":            {Cursor: "!!not base64!!"},
		"cursor padded":                {Cursor: base64.URLEncoding.EncodeToString([]byte(`{"startedAt":1,"slotId":"x"}`))},
		"cursor not json":              {Cursor: enc("startedAt=1")},
		"cursor empty object":          {Cursor: enc(`{}`)},
		"cursor no slot":               {Cursor: enc(`{"startedAt":1,"slotId":""}`)},
		"cursor negative time":         {Cursor: enc(`{"startedAt":-1,"slotId":"x"}`)},
		"cursor extra field":           {Cursor: enc(`{"startedAt":1,"slotId":"x","extra":1}`)},
		"cursor trailing":              {Cursor: enc(`{"startedAt":1,"slotId":"x"}{}`)},
		"cursor trailing object close": {Cursor: enc(`{"startedAt":1,"slotId":"x"}}`)},
		"cursor trailing array close":  {Cursor: enc(`{"startedAt":1,"slotId":"x"}]`)},
		"cursor trailing close and x":  {Cursor: enc(`{"startedAt":1,"slotId":"x"}}x`)},
		"cursor trailing closers":      {Cursor: enc(`{"startedAt":1,"slotId":"x"}}]`)},
		"cursor uppercase key":         {Cursor: enc(`{"STARTEDAT":1,"slotId":"x"}`)},
		"cursor lowercase key":         {Cursor: enc(`{"startedAt":1,"slotid":"x"}`)},
		"cursor duplicate key":         {Cursor: enc(`{"startedAt":1,"startedAt":1,"slotId":"x"}`)},
		"cursor wrong type":            {Cursor: enc(`{"startedAt":"1","slotId":"x"}`)},
	} {
		_, err := r.E.Seats(bg, alice, q)
		if ee := wantCodeNoFatal(err); ee != "bad_seats_query" {
			t.Errorf("%s: code %q, want bad_seats_query (%v)", name, ee, err)
		}
	}
	// The largest page is allowed.
	if resp := seatsAs(t, r.Env, Alice, contract.SeatsQuery{Limit: contract.SeatsMaxLimit}); len(resp.Seats) != 12 {
		t.Fatalf("max limit: %d seats", len(resp.Seats))
	}
}

func wantCodeNoFatal(err error) string {
	var ee *core.Error
	if errors.As(err, &ee) {
		return ee.Code
	}
	return ""
}

// Host capacity is live, global, and says "no room" for a host that takes no new seats.
func TestSeatsHostCapacity(t *testing.T) {
	r := seatsFixture(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := r.St.DB().Exec(query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	// host_c drains with a live seat of its own; host_d and host_e hold live seats too.
	for i, h := range []string{"host_c", "host_d", "host_e"} {
		exec(`INSERT INTO seat_slots(slot_id,task_id,host_id,seat_id,state,started_at) VALUES (?,?,?,?, 'active',?)`, fmt.Sprintf("sl_live_%d", i), taskA1, h, fmt.Sprintf("live-%d", i), r.t0-int64(i)-1)
	}
	// host_f is over its limit: its quota was lowered under live seats.
	exec(`INSERT INTO hosts(host_id,label,status,last_heartbeat_at,harnesses,quota_limit,open_tasks_limit) VALUES ('host_f','f','online',?, '[]',4,8)`, r.t0)
	for i := range 3 {
		exec(`INSERT INTO seat_slots(slot_id,task_id,host_id,seat_id,state,started_at) VALUES (?,?,'host_f',?, 'active',?)`, fmt.Sprintf("sl_f_%d", i), taskB1, fmt.Sprintf("f-%d", i), r.t0-int64(i))
	}
	exec(`UPDATE hosts SET quota_limit=2 WHERE host_id='host_f'`)

	resp := seatsAs(t, r.Env, pa, contract.SeatsQuery{}) // a caller with no grant in proj_b still sees host_f's global count
	want := []contract.SeatHost{
		{HostID: "host_b", Label: "label host_b", Status: "online", QuotaUsed: 2, QuotaLimit: 4, QuotaIdle: 2},
		{HostID: "host_c", Label: "label host_c", Status: "draining", Draining: true, QuotaUsed: 1, QuotaLimit: 4, QuotaIdle: 0},
		{HostID: "host_d", Label: "label host_d", Status: "partitioned", QuotaUsed: 1, QuotaLimit: 4, QuotaIdle: 0},
		{HostID: "host_e", Label: "label host_e", Status: "dead", QuotaUsed: 1, QuotaLimit: 4, QuotaIdle: 0},
		{HostID: "host_f", Label: "f", Status: "online", QuotaUsed: 3, QuotaLimit: 2, QuotaIdle: 0},
		{HostID: "host_local", Label: "local", Status: "online", QuotaUsed: 2, QuotaLimit: 4, QuotaIdle: 2},
	}
	if !reflect.DeepEqual(resp.Hosts, want) {
		t.Fatalf("hosts:\n got %+v\nwant %+v", resp.Hosts, want)
	}
	// A draining host that is also partitioned reads as partitioned (dead > partitioned > draining).
	exec(`UPDATE hosts SET status='partitioned', draining=1 WHERE host_id='host_f'`)
	for _, h := range seatsAs(t, r.Env, Alice, contract.SeatsQuery{HostID: "host_f"}).Hosts {
		if h.Status != "partitioned" || !h.Draining || h.QuotaIdle != 0 {
			t.Fatalf("partitioned and draining: %+v", h)
		}
	}
	// A seat released frees its room at once.
	exec(`UPDATE seat_slots SET state='released', released_at=? WHERE slot_id='sl_b1'`, r.t0)
	for _, h := range seatsAs(t, r.Env, Alice, contract.SeatsQuery{HostID: "host_local"}).Hosts {
		if h.QuotaUsed != 1 || h.QuotaIdle != 3 {
			t.Fatalf("after a release: %+v", h)
		}
	}
}

// Reading the roster writes nothing.
func TestSeatsIsReadOnly(t *testing.T) {
	r := seatsFixture(t)
	count := func() int {
		return r.Count(`SELECT (SELECT COUNT(*) FROM seat_slots)+(SELECT COUNT(*) FROM seat_usage)+(SELECT COUNT(*) FROM events)+(SELECT COUNT(*) FROM hosts)`)
	}
	before := count()
	seatsAs(t, r.Env, Alice, contract.SeatsQuery{})
	_, _ = r.E.Seats(bg, core.Caller{PrincipalID: ghost}, contract.SeatsQuery{})
	if count() != before {
		t.Fatal("reading the roster changed the ledger")
	}
}
