package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/duchoang/wolong/internal/api"
	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core/coretest"
)

const m12Token = "m12-seats-operator-token"

// seatsFake is an API that records what `wolong seats` sent and answers with body.
type seatsFake struct {
	mu    sync.Mutex
	paths []string
	query []string
	auths []string
	body  string
	code  int
}

func (f *seatsFake) serve(t *testing.T) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.query = append(f.query, r.URL.RawQuery)
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if f.code != 0 {
			w.WriteHeader(f.code)
		}
		w.Write([]byte(f.body))
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

func (f *seatsFake) calls() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.paths) }

const m12EmptyBody = `{"asOf":1795514400000,"seats":[],"hosts":[]}`

func TestM12SeatsCLIForwardsEveryFlag(t *testing.T) {
	f := &seatsFake{body: m12EmptyBody}
	base := f.serve(t)

	code, _, stderr := runM4CLI("seats", "--api", base, "--token", m12Token,
		"--project", "proj_a", "--host", "host_b", "--task", "task 1", "--state", "released", "--since", "1795514000000", "--limit", "25", "--cursor", "abc-_9")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if f.calls() != 1 || f.paths[0] != "/v1/seats" || f.auths[0] != "Bearer "+m12Token {
		t.Fatalf("request: paths %v auths %v", f.paths, f.auths)
	}
	q, err := parseQuery(f.query[0])
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"project": "proj_a", "host": "host_b", "task": "task 1", "state": "released", "since": "1795514000000", "limit": "25", "cursor": "abc-_9"}
	if len(q) != len(want) {
		t.Fatalf("query %v, want exactly %v", q, want)
	}
	for k, v := range want {
		if q[k] != v {
			t.Errorf("query %s=%q, want %q", k, q[k], v)
		}
	}

	// No flag, no parameter: the server's own defaults apply.
	if code, _, stderr = runM4CLI("seats", "--api", base, "--token", m12Token); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if f.query[1] != "" {
		t.Fatalf("a bare `seats` sent query %q", f.query[1])
	}
	// Flags may follow --json (interspersed), as on `stats`.
	if code, _, stderr = runM4CLI("seats", "--json", "--state", "active", "--api", base, "--token", m12Token); code != 0 || f.query[2] != "state=active" {
		t.Fatalf("exit %d query %q: %s", code, f.query[2], stderr)
	}
}

func parseQuery(raw string) (map[string]string, error) {
	vals, err := url.ParseQuery(raw)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for k, v := range vals {
		out[k] = v[0]
	}
	return out, nil
}

func TestM12SeatsCLIJSONIsTheRawResponse(t *testing.T) {
	body := `{"asOf":1795514400000,"seats":[{"slotId":"s1","taskId":"t1","projectId":"p","hostId":"h","seatId":"scout","role":"scout","driverId":"d","readOnly":true,"state":"active","startedAt":1795514390000,"durationMs":10000,"usage":{"source":"unavailable"}}],"hosts":[],"nextCursor":"abc"}`
	f := &seatsFake{body: body}
	base := f.serve(t)
	code, stdout, stderr := runM4CLI("seats", "--json", "--api", base, "--token", m12Token)
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
	if stdout != body+"\n" {
		t.Fatalf("--json is not the server's bytes:\n%q", stdout)
	}
	var back contract.SeatsResponse
	if err := json.Unmarshal([]byte(stdout), &back); err != nil || back.NextCursor != "abc" || back.Seats[0].Usage.Source != "unavailable" {
		t.Fatalf("decode: %v %+v", err, back)
	}
}

func TestM12SeatsCLITextSanitizesHostAuthoredStrings(t *testing.T) {
	const esc = "\x1b[31mRED\x1b[0m"
	i := func(n int64) *int64 { return &n }
	resp := contract.SeatsResponse{
		AsOf: 1795514400000,
		Seats: []contract.SeatRecord{{
			SlotID: "slot" + esc, TaskID: "task\nINJECTED", ProjectID: "proj\r", HostID: "host\x07", SeatID: "seat" + esc, Role: "role\x00", DriverID: "drv\u202e", Model: "model" + esc,
			State: "active", StartedAt: 1795514390000, DurationMS: 10_000,
			Usage: &contract.SeatUsage{Source: "reported", TotalTokens: i(5)},
		}},
		Hosts:      []contract.SeatHost{{HostID: "h" + esc, Label: "label\nFORGED ROW", Status: "online\x1b", QuotaUsed: 1, QuotaLimit: 4, QuotaIdle: 3}},
		NextCursor: "cur" + esc,
	}
	raw, _ := json.Marshal(resp)
	f := &seatsFake{body: string(raw)}
	base := f.serve(t)
	code, stdout, stderr := runM4CLI("seats", "--api", base, "--token", m12Token)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, r := range stdout {
		if r < ' ' && r != '\n' && r != '\t' || r == 0x7f || r == 0x202e {
			t.Fatalf("control character %U in output:\n%q", r, stdout)
		}
	}
	for _, want := range []string{`slot\x1b[31mRED\x1b[0m`, `task\nINJECTED`, `proj\r`, `host\a`, `role\x00`, `drv\u202e`, `label\nFORGED ROW`, `online\x1b`, `--cursor cur\x1b[31mRED\x1b[0m`} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output lacks the escaped %q:\n%s", want, stdout)
		}
	}
	// One header, one host row, one seat row: no injected line made it through.
	for _, forged := range []string{"\nINJECTED", "\nFORGED ROW"} {
		if strings.Contains(stdout, forged) {
			t.Errorf("injected line %q survived:\n%s", forged, stdout)
		}
	}
}

// Unknown is never printed as zero: no report is "-", unavailable is "n/a" with an
// unknown cost, an unpriced report is "unknown", and a free report is $0.0000.
func TestM12SeatsCLITextKeepsUnknownDistinctFromZero(t *testing.T) {
	i := func(n int64) *int64 { return &n }
	zero, price := 0.0, 0.1234
	rec := func(slot string, u *contract.SeatUsage) contract.SeatRecord {
		return contract.SeatRecord{SlotID: slot, TaskID: "t", ProjectID: "p", HostID: "h", SeatID: "s", State: "released", StartedAt: 1795514390000, Usage: u}
	}
	resp := contract.SeatsResponse{AsOf: 1795514400000, Hosts: []contract.SeatHost{}, Seats: []contract.SeatRecord{
		rec("sl_none", nil),
		rec("sl_unavail", &contract.SeatUsage{Source: "unavailable"}),
		rec("sl_unpriced", &contract.SeatUsage{Source: "reported", TotalTokens: i(0)}),
		rec("sl_free", &contract.SeatUsage{Source: "reported", TotalTokens: i(0), CostUSD: &zero}),
		rec("sl_priced", &contract.SeatUsage{Source: "reported", TotalTokens: i(165), CostUSD: &price}),
	}}
	var out strings.Builder
	renderSeats(&out, resp)
	cols := map[string][]string{}
	for _, line := range strings.Split(out.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 2 && strings.HasPrefix(fields[0], "sl_") {
			cols[fields[0]] = fields[len(fields)-2:]
		}
	}
	want := map[string][]string{
		"sl_none": {"-", "-"}, "sl_unavail": {"n/a", "unknown"}, "sl_unpriced": {"0", "unknown"}, "sl_free": {"0", "$0.0000"}, "sl_priced": {"165", "$0.1234"},
	}
	for slot, w := range want {
		if len(cols[slot]) != 2 || cols[slot][0] != w[0] || cols[slot][1] != w[1] {
			t.Errorf("%s: tokens/cost %v, want %v\n%s", slot, cols[slot], w, out.String())
		}
	}
	if !strings.Contains(out.String(), "seats as of: 2026-") {
		t.Errorf("header:\n%s", out.String())
	}
}

func TestM12SeatsCLIRejectsBadFlagsBeforeCallingTheAPI(t *testing.T) {
	f := &seatsFake{body: m12EmptyBody}
	base := f.serve(t)
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"positional argument": {[]string{"seats", "extra"}, "does not accept positional arguments"},
		"bad state":           {[]string{"seats", "--state", "running"}, "--state must be active, released or all"},
		"negative since":      {[]string{"seats", "--since", "-1"}, "--since must be a non-negative"},
		"negative limit":      {[]string{"seats", "--limit", "-1"}, "--limit must be between 1 and 500"},
		"limit over the max":  {[]string{"seats", "--limit", "501"}, "--limit must be between 1 and 500"},
	} {
		code, _, stderr := runM4CLI(append(tc.args, "--api", base, "--token", m12Token)...)
		if code != 2 || !strings.Contains(stderr, tc.want) {
			t.Errorf("%s: exit %d stderr %q, want exit 2 containing %q", name, code, stderr, tc.want)
		}
	}
	if f.calls() != 0 {
		t.Fatalf("a rejected invocation reached the API %d times", f.calls())
	}
}

func TestM12SeatsCLIReportsAPIRefusals(t *testing.T) {
	f := &seatsFake{code: 403, body: `{"error":{"kind":"denied","code":"no_authority","message":"principal has no authority over this project"}}`}
	base := f.serve(t)
	code, stdout, stderr := runM4CLI("seats", "--project", "proj_x", "--api", base, "--token", m12Token)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "denied no_authority") {
		t.Fatalf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
}

// The command against the real API: scoped, filtered and paged like the endpoint.
func TestM12SeatsCLIAgainstTheRealAPI(t *testing.T) {
	env := coretest.New(t)
	t0 := env.Clk.Now().UnixMilli()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := env.St.DB().Exec(query, args...); err != nil {
			t.Fatalf("fixture SQL failed: %v\n%s", err, query)
		}
	}
	exec(`INSERT INTO tasks(task_id,project_id,origin_connection_id,ref_kind,ref_id,ref_url,title,status,lifecycle_tier,write_authority,lease_epoch,created_at,updated_at,home_host_id,ever_started)
		VALUES ('ta',?,?,'issue','ta','https://example.invalid/ta','t','active','ACTIVE',0,1,?,?,'host_local',1)`, coretest.ProjA, coretest.ConnA, t0, t0)
	exec(`INSERT INTO seat_slots(slot_id,task_id,host_id,seat_id,driver_id,read_only,lease_epoch,state,started_at) VALUES ('sl_lead','ta','host_local','lead','drv',0,1,'active',?)`, t0-60_000)
	exec(`INSERT INTO seat_slots(slot_id,task_id,host_id,seat_id,driver_id,read_only,lease_epoch,state,started_at,released_at) VALUES ('sl_scout','ta','host_local','scout','drv',1,1,'released',?,?)`, t0-120_000, t0-90_000)
	exec(`INSERT INTO seat_usage(dedup_key,task_id,project_id,host_id,seat_id,lease_epoch,input_tokens,output_tokens,cost_usd,usage_source,recorded_at) VALUES ('u',?,?,'host_local','scout',1,40,2,0.5,'reported',?)`, "ta", coretest.ProjA, t0-95_000)

	srv, err := api.NewServer(api.Config{Store: env.St, Engine: env.E, Harnesses: env.Reg, Tokens: map[string]string{m12Token: coretest.Alice}, Now: env.Clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(func() { srv.Close(); ts.Close() })

	code, stdout, stderr := runM4CLI("seats", "--api", ts.URL, "--token", m12Token)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, want := range []string{"seats as of: 2026-11-24T10:00:00Z", "HOSTS", "host_local", "local", "SEATS", "sl_lead", "sl_scout", "lead", "released ro", "1m0s", "30s", "$0.5000", "42"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output lacks %q:\n%s", want, stdout)
		}
	}
	if strings.Index(stdout, "sl_lead") > strings.Index(stdout, "sl_scout") {
		t.Errorf("newest seat must come first:\n%s", stdout)
	}

	// Page by page through --json and --cursor.
	code, raw, stderr := runM4CLI("seats", "--json", "--limit", "1", "--api", ts.URL, "--token", m12Token)
	var p1, p2 contract.SeatsResponse
	if err := json.Unmarshal([]byte(raw), &p1); code != 0 || err != nil || len(p1.Seats) != 1 || p1.Seats[0].SlotID != "sl_lead" || p1.NextCursor == "" {
		t.Fatalf("page one: exit %d err %v %s %s", code, err, raw, stderr)
	}
	code, raw, stderr = runM4CLI("seats", "--json", "--limit", "1", "--cursor", p1.NextCursor, "--api", ts.URL, "--token", m12Token)
	if err := json.Unmarshal([]byte(raw), &p2); code != 0 || err != nil || len(p2.Seats) != 1 || p2.Seats[0].SlotID != "sl_scout" || p2.NextCursor != "" {
		t.Fatalf("page two: exit %d err %v %s %s", code, err, raw, stderr)
	}
	// A bad cursor is the API's refusal, shown as an error.
	code, _, stderr = runM4CLI("seats", "--cursor", "!!", "--api", ts.URL, "--token", m12Token)
	if code != 1 || !strings.Contains(stderr, "bad_seats_query") {
		t.Fatalf("bad cursor: exit %d %q", code, stderr)
	}
}
