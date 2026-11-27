package devin_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/devin"
	"github.com/duchoang/wolong/internal/harness/proc"
	"github.com/duchoang/wolong/internal/harness/proc/proctest"
)

const (
	envACP  = "WOLONG_FAKE_ACP"      // "1": this process is the fake ACP server
	envOpts = "WOLONG_FAKE_ACP_OPTS" // comma separated behaviors
	envDir  = "WOLONG_FAKE_ACP_DIR"  // where the fake records what it saw
)

func TestMain(m *testing.M) {
	if os.Getenv(envACP) == "1" {
		runFakeACP()
		os.Exit(0)
	}
	proctest.MaybeRunFake() // the grandchild sleeper
	os.Exit(m.Run())
}

// ---------------------------------------------------------------- fake server

type msg struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func runFakeACP() {
	opts := map[string]string{}
	for _, o := range strings.Split(os.Getenv(envOpts), ",") {
		k, v, _ := strings.Cut(o, "=")
		opts[k] = v
	}
	dir := os.Getenv(envDir)
	logf, _ := os.OpenFile(filepath.Join(dir, "acp.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	defer logf.Close()
	wd, _ := os.Getwd()
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	b, _ := json.Marshal(map[string]any{"args": os.Args[1:], "dir": wd, "env": env})
	_ = os.WriteFile(filepath.Join(dir, "launch.json"), b, 0o600)

	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 1<<16), 1<<22)
	send := func(v any) {
		b, _ := json.Marshal(v)
		os.Stdout.Write(append(b, '\n'))
	}
	reply := func(id json.RawMessage, result any) {
		send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	fail := func(id json.RawMessage, code int, text string) {
		send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": text}})
	}
	update := func(sid string, u map[string]any) {
		send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": u}})
	}
	// next reads the next message from the client, recording it.
	next := func() (msg, bool) {
		for in.Scan() {
			fmt.Fprintln(logf, in.Text())
			var m msg
			if json.Unmarshal(in.Bytes(), &m) == nil {
				return m, true
			}
		}
		return msg{}, false
	}
	// await reads until the client answers request id, then returns its message.
	await := func(id string) (msg, bool) {
		for {
			r, ok := next()
			if !ok || string(r.ID) == id {
				return r, ok
			}
		}
	}
	sid := "sess-fake-1"
	modes := []string{"agent", "plan"}
	if v, ok := opts["modes"]; ok {
		modes = strings.Split(v, "+")
	}
	has := func(k string) bool { _, ok := opts[k]; return ok }
	for {
		m, ok := next()
		if !ok {
			return // stdin EOF: a clean exit
		}
		switch m.Method {
		case "initialize":
			if has("init_error") {
				fail(m.ID, -32000, "init refused")
				continue
			}
			if has("junk") {
				os.Stdout.WriteString("this is not json-rpc\n{\"half\": \n")
			}
			ver := 1
			if has("badversion") {
				ver = 7
			}
			reply(m.ID, map[string]any{"protocolVersion": ver, "agentCapabilities": map[string]any{}, "authMethods": []any{}})
		case "session/new":
			if has("new_error") {
				fail(m.ID, -32000, "auth_required")
				continue
			}
			res := map[string]any{"sessionId": sid}
			if !has("nomodes") {
				var avail []map[string]string
				for _, id := range modes {
					avail = append(avail, map[string]string{"id": id, "name": id})
				}
				res["modes"] = map[string]any{"currentModeId": "agent", "availableModes": avail}
			}
			reply(m.ID, res)
		case "session/set_mode":
			if has("setmode_error") {
				fail(m.ID, -32602, "mode refused")
				continue
			}
			reply(m.ID, map[string]any{})
		case "session/set_config_option":
			if has("config_error") {
				fail(m.ID, -32601, "Method not found")
				continue
			}
			reply(m.ID, map[string]any{})
		case "session/prompt":
			if has("grandchild") {
				gc := exec.Command(os.Args[0])
				gc.Env = append(os.Environ(), proctest.EnvFake+"=1", proctest.EnvBehavior+"="+proctest.BehaviorSleeper, envACP+"=0")
				if gc.Start() == nil {
					_ = os.WriteFile(filepath.Join(dir, "grandchild.pid"), []byte(strconv.Itoa(gc.Process.Pid)), 0o600)
				}
			}
			if has("die") {
				os.Stderr.WriteString("agent crashed: boom\n")
				os.Exit(1)
			}
			update(sid, map[string]any{"sessionUpdate": "agent_thought_chunk", "content": map[string]any{"type": "text", "text": "secret thoughts"}})
			update("some-other-session", map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "WRONG SESSION"}})
			update(sid, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "Hello "}})
			update(sid, map[string]any{"sessionUpdate": "tool_call", "toolCallId": "t1", "title": "Read   main.go"})
			if has("usage_updates") {
				update("some-other-session", map[string]any{"sessionUpdate": "usage_update", "usage": map[string]any{"inputTokens": 999, "outputTokens": 999}})
				update(sid, map[string]any{"sessionUpdate": "usage_update", "usage": map[string]any{"inputTokens": 10, "outputTokens": 5, "cachedTokens": 7, "cacheWriteTokens": 2, "costUsd": 0.01, "model": "swe-test"}})
				update(sid, map[string]any{"sessionUpdate": "usage_update", "tokenUsage": map[string]any{"input_tokens": 5, "output_tokens": 4, "cache_read_input_tokens": 4, "cache_creation_input_tokens": 3, "cost_usd": 0.02}})
			}
			if has("usage_snapshots") {
				update(sid, map[string]any{"sessionUpdate": "usage_update", "tokenUsage": map[string]any{"total": map[string]any{"inputTokens": 20, "outputTokens": 8, "cacheReadTokens": 12, "cacheWriteTokens": 4}}})
				update(sid, map[string]any{"sessionUpdate": "usage_update", "tokenUsage": map[string]any{"total": map[string]any{"inputTokens": 31, "outputTokens": 14, "cacheReadTokens": 20, "cacheWriteTokens": 6}}})
			}
			if has("usage_cost_object") {
				update(sid, map[string]any{"sessionUpdate": "usage_update", "used": 53000, "size": 200000, "cost": map[string]any{"amount": 0.045, "currency": "USD"}})
			}
			if has("permission") {
				send(map[string]any{"jsonrpc": "2.0", "id": 900, "method": "session/request_permission", "params": map[string]any{
					"sessionId": sid, "toolCall": map[string]any{"toolCallId": "t2", "title": "Edit main.go"},
					"options": []any{
						map[string]any{"optionId": "yes", "name": "Allow", "kind": "allow_once"},
						map[string]any{"optionId": "no", "name": "Reject", "kind": "reject_once"},
					}}})
				r, ok := await("900")
				if !ok {
					return
				}
				_ = os.WriteFile(filepath.Join(dir, "permission.json"), r.Result, 0o600)
			}
			if v, ok := opts["modeswitch"]; ok {
				// the agent moves itself to another session mode (ACP current_mode_update)
				update(sid, map[string]any{"sessionUpdate": "current_mode_update", "currentModeId": v})
			}
			if has("fsread") {
				send(map[string]any{"jsonrpc": "2.0", "id": 901, "method": "fs/read_text_file", "params": map[string]any{"sessionId": sid, "path": "/etc/passwd"}})
				r, ok := await("901")
				if !ok {
					return
				}
				_ = os.WriteFile(filepath.Join(dir, "fsread.json"), r.Error, 0o600)
			}
			if has("hang") {
				// never answers the prompt by itself; honours session/cancel unless told not to
				for {
					r, ok := next()
					if !ok {
						return
					}
					if r.Method == "session/cancel" && opts["hang"] != "ignore-cancel" {
						reply(m.ID, map[string]any{"stopReason": "cancelled"})
						break
					}
				}
				continue
			}
			update(sid, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "world"}})
			stop := "end_turn"
			if v, ok := opts["stop"]; ok {
				stop = v
			}
			if has("nostop") {
				reply(m.ID, map[string]any{})
			} else {
				res := map[string]any{"stopReason": stop}
				if has("usage_result") {
					res["usage"] = map[string]any{"inputTokens": 100, "outputTokens": 50, "cachedReadTokens": 80, "cachedWriteTokens": 20, "costUsd": 0.5, "model": "final-model"}
				}
				if has("usage_result_no_cost") {
					res["usage"] = map[string]any{"totalTokens": 18, "inputTokens": 12, "outputTokens": 6, "thoughtTokens": 2, "cachedReadTokens": 9, "cachedWriteTokens": 4}
				}
				if has("usage_zero_cost") {
					res["usage"] = map[string]any{"inputTokens": 12, "outputTokens": 6, "costUsd": 0}
				}
				if has("usage_invalid") {
					res["usage"] = map[string]any{"inputTokens": -12, "outputTokens": 6, "cachedTokens": -9, "cacheWriteTokens": 4, "costUsd": json.RawMessage("1e999"), "model": "invalid-cost-model"}
				}
				reply(m.ID, res)
			}
			if has("linger") {
				time.Sleep(10 * time.Minute) // ignores stdin EOF
			}
		}
	}
}

// ---------------------------------------------------------------- test helpers

func fake(t *testing.T, opts string, mut func(*devin.LiveConfig)) (*devin.Live, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := devin.LiveConfig{
		BinaryPath:   os.Args[0],
		Args:         []string{"acp", "--fake"},
		ReadOnlyMode: "plan",
		Grace:        300 * time.Millisecond,
		BaseEnv:      map[string]string{envACP: "1", envOpts: opts, envDir: dir},
	}
	if mut != nil {
		mut(&cfg)
	}
	return devin.NewLive(cfg), dir
}

func spec(t *testing.T) harness.SeatSpec {
	return harness.SeatSpec{SeatID: "seat-1", Workdir: t.TempDir(), Prompt: "review the code"}
}

// received is the methods the fake saw, in order.
func received(dir string) []string {
	f, err := os.Open(filepath.Join(dir, "acp.log"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m msg
		if json.Unmarshal(sc.Bytes(), &m) == nil && m.Method != "" {
			out = append(out, m.Method)
		}
	}
	return out
}

func params(t *testing.T, dir, method string) map[string]any {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, "acp.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m msg
		if json.Unmarshal(sc.Bytes(), &m) == nil && m.Method == method {
			var p map[string]any
			_ = json.Unmarshal(m.Params, &p)
			return p
		}
	}
	t.Fatalf("the agent never received %s (saw %v)", method, received(dir))
	return nil
}

func launchInfo(t *testing.T, dir string) (args []any, wd string, env map[string]any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "launch.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Args []any
		Dir  string
		Env  map[string]any
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v.Args, v.Dir, v.Env
}

func waitOK(t *testing.T, seat harness.Seat) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := seat.Session.Wait(ctx); err != nil {
		t.Fatalf("%v\ndiagnostics: %v", err, seat.Session.(*devin.Session).Diagnostics())
	}
}

func containsStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- tests

func TestStubIsModeledAndLiveClaimsOnlyWhatItCanEnforce(t *testing.T) {
	stub := devin.New()
	if stub.ID() != "devin" || !reflect.DeepEqual(stub.Capabilities().List(), []harness.Capability{harness.CapEnforceReadOnly}) {
		t.Fatalf("%v", stub.Capabilities().List())
	}
	if _, err := stub.Launch(context.Background(), harness.SeatSpec{SeatID: "s"}); err != nil {
		t.Fatal(err)
	}
	if got := devin.NewLive(devin.LiveConfig{ReadOnlyMode: "plan"}).Capabilities().List(); !reflect.DeepEqual(got, []harness.Capability{harness.CapEnforceReadOnly}) {
		t.Fatalf("%v", got)
	}
	if got := devin.NewLive(devin.LiveConfig{}).Capabilities().List(); len(got) != 0 {
		t.Fatalf("without a read-only mode nothing can be enforced: %v", got)
	}
}

func TestACPHandshakePromptUpdatesAndCleanExit(t *testing.T) {
	d, dir := fake(t, "", func(c *devin.LiveConfig) {
		c.DefaultModel = "swe-default"
		c.BaseEnv["SHARED"] = "base"
	})
	sp := spec(t)
	sp.Env = map[string]string{"SHARED": "seat"}
	seat, err := d.Launch(context.Background(), sp)
	if err != nil {
		t.Fatal(err)
	}
	if seat.SeatID != "seat-1" || seat.Driver != "devin" || seat.Session.PID() <= 0 {
		t.Fatalf("%+v", seat)
	}
	waitOK(t, seat)

	if got, want := received(dir), []string{"initialize", "session/new", "session/prompt"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ACP order\n got %v\nwant %v", got, want)
	}
	init := params(t, dir, "initialize")
	caps := init["clientCapabilities"].(map[string]any)
	if init["protocolVersion"].(float64) != 1 || caps["terminal"] != false || caps["fs"].(map[string]any)["writeTextFile"] != false {
		t.Fatalf("initialize %v", init)
	}
	wd, _ := filepath.EvalSymlinks(sp.Workdir)
	if n := params(t, dir, "session/new"); n["cwd"] != wd {
		t.Fatalf("session/new %v want cwd %q", n, wd)
	}
	p := params(t, dir, "session/prompt")
	blocks := p["prompt"].([]any)
	if p["sessionId"] != "sess-fake-1" || len(blocks) != 1 || blocks[0].(map[string]any)["text"] != "review the code" || blocks[0].(map[string]any)["type"] != "text" {
		t.Fatalf("session/prompt %v", p)
	}

	s := seat.Session.(*devin.Session)
	if s.SessionID() != "sess-fake-1" || s.StopReason() != "end_turn" {
		t.Fatalf("%q %q", s.SessionID(), s.StopReason())
	}
	out := seat.Session.Output()
	if out != "Hello \n[tool: Read main.go]\nworld" {
		t.Fatalf("transcript %q", out)
	}
	if strings.Contains(out, "secret thoughts") || strings.Contains(out, "WRONG SESSION") {
		t.Fatalf("thoughts and other sessions' updates stay out: %q", out)
	}
	args, gotDir, env := launchInfo(t, dir)
	if !reflect.DeepEqual(args, []any{"acp", "--fake"}) || gotDir != wd {
		t.Fatalf("%v %q", args, gotDir)
	}
	if env["DEVIN_MODEL"] != "swe-default" || env["SHARED"] != "seat" {
		t.Fatalf("env %v", env)
	}
	if seat.Session.PID() != 0 {
		t.Fatal("an ended session has no pid")
	}
}

func TestSeatModelAndThinkingReachTheAgent(t *testing.T) {
	d, dir := fake(t, "", func(c *devin.LiveConfig) { c.DefaultModel = "default-m"; c.DefaultThinking = "low" })
	sp := spec(t)
	sp.Model, sp.Thinking = "seat-m", "high"
	seat, err := d.Launch(context.Background(), sp)
	if err != nil {
		t.Fatal(err)
	}
	waitOK(t, seat)
	_, _, env := launchInfo(t, dir)
	if env["DEVIN_MODEL"] != "seat-m" {
		t.Fatalf("%v", env["DEVIN_MODEL"])
	}
	if c := params(t, dir, "session/set_config_option"); c["configId"] != "thinking" || c["value"] != "high" || c["sessionId"] != "sess-fake-1" {
		t.Fatalf("%v", c)
	}
}

func TestReadOnlySeatIsPutInTheReadOnlyModeBeforeItIsPrompted(t *testing.T) {
	d, dir := fake(t, "", nil)
	sp := spec(t)
	sp.Authority = harness.Authority{ReadOnly: true}
	seat, err := d.Launch(context.Background(), sp)
	if err != nil {
		t.Fatal(err)
	}
	waitOK(t, seat)
	if got, want := received(dir), []string{"initialize", "session/new", "session/set_mode", "session/prompt"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("a read-only seat must be moded before it is prompted\n got %v\nwant %v", got, want)
	}
	if m := params(t, dir, "session/set_mode"); m["modeId"] != "plan" || m["sessionId"] != "sess-fake-1" {
		t.Fatalf("%v", m)
	}
}

// An agent that was put in the read-only mode can still announce, mid-session,
// that it moved itself to another mode. The seat must then fail closed: the turn
// is cancelled, the whole tree is killed, and Wait reports the violation.
func TestReadOnlySeatFailsClosedWhenTheAgentSwitchesModeMidSession(t *testing.T) {
	// "hang=ignore-cancel" proves the kill does not depend on the agent cooperating.
	d, dir := fake(t, "modeswitch=agent,hang=ignore-cancel,grandchild", nil)
	sp := spec(t)
	sp.Authority = harness.Authority{ReadOnly: true}
	seat, err := d.Launch(context.Background(), sp)
	if err != nil {
		t.Fatal(err)
	}
	gc := proctest.WaitGrandchild(t, dir)
	leader := seat.Session.PID()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err = seat.Session.Wait(ctx)
	if !errors.Is(err, devin.ErrReadOnlyViolation) || !strings.Contains(err.Error(), `"agent"`) {
		t.Fatalf("want a read-only violation naming the mode, got %v", err)
	}
	if !proctest.Gone(leader) || !proctest.Gone(gc) {
		t.Fatalf("leader %d or grandchild %d survived the violation", leader, gc)
	}
	if !containsStr(received(dir), "session/cancel") {
		t.Fatalf("the turn must be cancelled: %v", received(dir))
	}
}

func TestReadOnlySeatMayAnnounceTheReadOnlyModeItIsAlreadyIn(t *testing.T) {
	d, _ := fake(t, "modeswitch=plan", nil)
	sp := spec(t)
	sp.Authority = harness.Authority{ReadOnly: true}
	seat, err := d.Launch(context.Background(), sp)
	if err != nil {
		t.Fatal(err)
	}
	waitOK(t, seat)
}

func TestModeSwitchIsAllowedForSeatsThatAreNotReadOnly(t *testing.T) {
	d, _ := fake(t, "modeswitch=agent", nil)
	seat, err := d.Launch(context.Background(), spec(t))
	if err != nil {
		t.Fatal(err)
	}
	waitOK(t, seat)
}

func TestWriteModeAppliesToNonReadOnlySeatsOnly(t *testing.T) {
	d, dir := fake(t, "modes=agent+plan+edit", func(c *devin.LiveConfig) { c.WriteMode = "edit" })
	seat, err := d.Launch(context.Background(), spec(t))
	if err != nil {
		t.Fatal(err)
	}
	waitOK(t, seat)
	if m := params(t, dir, "session/set_mode"); m["modeId"] != "edit" {
		t.Fatalf("%v", m)
	}
	// a read-only seat gets the read-only mode, never the write mode
	d, dir = fake(t, "modes=agent+plan+edit", func(c *devin.LiveConfig) { c.WriteMode = "edit" })
	sp := spec(t)
	sp.Authority = harness.Authority{ReadOnly: true}
	seat, err = d.Launch(context.Background(), sp)
	if err != nil {
		t.Fatal(err)
	}
	waitOK(t, seat)
	if m := params(t, dir, "session/set_mode"); m["modeId"] != "plan" {
		t.Fatalf("%v", m)
	}
}

func TestReadOnlyFailsClosedWhenTheModeCannotBeEnforced(t *testing.T) {
	cases := map[string]string{
		"agent has no modes":     "nomodes",
		"agent lacks the mode":   "modes=agent",
		"agent refuses set_mode": "setmode_error",
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			d, dir := fake(t, opts, nil)
			sp := spec(t)
			sp.Authority = harness.Authority{ReadOnly: true}
			if _, err := d.Launch(context.Background(), sp); err == nil {
				t.Fatal("a seat whose read-only mode is not confirmed must not run")
			}
			if containsStr(received(dir), "session/prompt") {
				t.Fatalf("the agent was prompted without read-only being enforced: %v", received(dir))
			}
		})
	}
}

func TestPermissionRequestsAreRejectedForReadOnlySeatsAndByDefault(t *testing.T) {
	for _, tc := range []struct {
		name     string
		readOnly bool
		auto     bool
		want     string
		denied   int
	}{
		{"read only, auto-approve on", true, true, "no", 1},
		{"not read only, default", false, false, "no", 1},
		{"not read only, auto-approve", false, true, "yes", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, dir := fake(t, "permission", func(c *devin.LiveConfig) { c.AutoApprove = tc.auto })
			sp := spec(t)
			sp.Authority = harness.Authority{ReadOnly: tc.readOnly}
			seat, err := d.Launch(context.Background(), sp)
			if err != nil {
				t.Fatal(err)
			}
			waitOK(t, seat)
			b, err := os.ReadFile(filepath.Join(dir, "permission.json"))
			if err != nil {
				t.Fatal(err)
			}
			var res struct {
				Outcome struct{ Outcome, OptionID string }
			}
			if err := json.Unmarshal(b, &res); err != nil {
				t.Fatal(err)
			}
			if res.Outcome.Outcome != "selected" || res.Outcome.OptionID != tc.want {
				t.Fatalf("%s", b)
			}
			s := seat.Session.(*devin.Session)
			if s.Denied() != tc.denied || strings.Contains(seat.Session.Output(), "permission denied") != (tc.denied > 0) {
				t.Fatalf("denied=%d output=%q", s.Denied(), seat.Session.Output())
			}
		})
	}
}

func TestFilesystemRequestsFromTheAgentAreRefused(t *testing.T) {
	d, dir := fake(t, "fsread", nil)
	seat, err := d.Launch(context.Background(), spec(t))
	if err != nil {
		t.Fatal(err)
	}
	waitOK(t, seat)
	b, err := os.ReadFile(filepath.Join(dir, "fsread.json"))
	if err != nil || !strings.Contains(string(b), "-32601") {
		t.Fatalf("%s %v", b, err)
	}
}

func TestCeilingRejectsWhatACPCannotEnforceBeforeAnyProcessStarts(t *testing.T) {
	d, dir := fake(t, "", nil)
	reg := harness.NewRegistry()
	if err := reg.Register(d); err != nil {
		t.Fatal(err)
	}
	for _, auth := range []harness.Authority{
		{WriteScope: []string{"src"}},
		{ToolAllowlist: []string{"Read"}},
		{ReadOnly: true, WriteScope: []string{"src"}},
	} {
		sp := spec(t)
		sp.Authority = auth
		var ce *harness.CeilingError
		if _, err := reg.Launch(context.Background(), devin.ID, sp); !errors.As(err, &ce) {
			t.Fatalf("%+v: %v", auth, err)
		}
		if _, err := d.Launch(context.Background(), sp); !errors.As(err, &ce) {
			t.Fatalf("a direct launch re-checks the ceiling: %v", err)
		}
	}
	// without a configured read-only mode, even read-only is above the ceiling
	d2 := devin.NewLive(devin.LiveConfig{BinaryPath: os.Args[0], BaseEnv: map[string]string{envACP: "1", envDir: dir}})
	sp := spec(t)
	sp.Authority = harness.Authority{ReadOnly: true}
	var ce *harness.CeilingError
	if _, err := d2.Launch(context.Background(), sp); !errors.As(err, &ce) || ce.Missing[0] != harness.CapEnforceReadOnly {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "launch.json")); err == nil {
		t.Fatal("a rejected seat must never spawn the agent")
	}
}

// An unset Args must start the agent in-process: `devin acp` otherwise delegates
// execution to a shared background daemon outside the seat's PID/KillTree boundary.
func TestDefaultArgsKeepTheAgentInProcess(t *testing.T) {
	for name, args := range map[string][]string{"nil": nil, "empty": {}} {
		d, dir := fake(t, "", func(c *devin.LiveConfig) { c.Args = args })
		seat, err := d.Launch(context.Background(), spec(t))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		waitOK(t, seat)
		got, _, _ := launchInfo(t, dir)
		if want := []any{"acp", "--process-model", "in-process"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: argv %v, want %v", name, got, want)
		}
	}
	// the package default is not aliased into the launched argv
	if !reflect.DeepEqual(devin.DefaultArgs, []string{"acp", "--process-model", "in-process"}) {
		t.Fatalf("DefaultArgs %v", devin.DefaultArgs)
	}
}

func TestLaunchValidation(t *testing.T) {
	d, dir := fake(t, "", nil)
	for name, mut := range map[string]func(*harness.SeatSpec){
		"no prompt":       func(s *harness.SeatSpec) { s.Prompt = "" },
		"no workdir":      func(s *harness.SeatSpec) { s.Workdir = "" },
		"missing workdir": func(s *harness.SeatSpec) { s.Workdir = "/nonexistent/wolong" },
		"resume":          func(s *harness.SeatSpec) { s.SessionID = "abc" },
		"control chars":   func(s *harness.SeatSpec) { s.Model = "a\nb" },
	} {
		sp := spec(t)
		mut(&sp)
		if _, err := d.Launch(context.Background(), sp); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "launch.json")); err == nil {
		t.Fatal("no invalid seat may spawn the agent")
	}
}

func TestProtocolErrorsFailTheLaunch(t *testing.T) {
	cases := map[string]struct{ opts, want string }{
		"initialize error":  {"init_error", "init refused"},
		"session/new error": {"new_error", "auth_required"},
		"wrong version":     {"badversion", "ACP v7"},
		"config error":      {"config_error", "Method not found"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			d, _ := fake(t, tc.opts, func(c *devin.LiveConfig) { c.DefaultThinking = "high" })
			_, err := d.Launch(context.Background(), spec(t))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q in %v", tc.want, err)
			}
		})
	}
}

func TestNonJSONStdoutIsToleratedAndKeptAsDiagnostics(t *testing.T) {
	d, _ := fake(t, "junk", nil)
	seat, err := d.Launch(context.Background(), spec(t))
	if err != nil {
		t.Fatal(err)
	}
	waitOK(t, seat)
	if diag := seat.Session.(*devin.Session).Diagnostics(); !strings.Contains(diag, "this is not json-rpc") {
		t.Fatalf("%q", diag)
	}
	if strings.Contains(seat.Session.Output(), "not json-rpc") {
		t.Fatal("junk must not pollute the transcript")
	}
}

func TestStopReasonsOtherThanEndTurnAreErrors(t *testing.T) {
	for opts, want := range map[string]string{"stop=refusal": "refusal", "stop=max_tokens": "max_tokens", "nostop": "no stopReason"} {
		d, _ := fake(t, opts, nil)
		seat, err := d.Launch(context.Background(), spec(t))
		if err != nil {
			t.Fatal(err)
		}
		if err := seat.Session.Wait(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", opts, err)
		}
	}
}

func TestAgentDyingMidPromptIsAnErrorWithItsStderr(t *testing.T) {
	d, _ := fake(t, "die", nil)
	seat, err := d.Launch(context.Background(), spec(t))
	if err != nil {
		t.Fatal(err)
	}
	err = seat.Session.Wait(context.Background())
	if err == nil || !strings.Contains(err.Error(), "agent crashed: boom") {
		t.Fatalf("%v", err)
	}
}

func TestStopCancelsTheTurnGracefully(t *testing.T) {
	d, dir := fake(t, "hang", nil)
	seat, err := d.Launch(context.Background(), spec(t))
	if err != nil {
		t.Fatal(err)
	}
	pid := seat.Session.PID()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := seat.Session.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := seat.Session.Wait(ctx); err != nil {
		t.Fatalf("a stopped session ends cleanly: %v", err)
	}
	if got := received(dir); !containsStr(got, "session/cancel") {
		t.Fatalf("Stop must send session/cancel first: %v", got)
	}
	if s := seat.Session.(*devin.Session); s.StopReason() != "cancelled" {
		t.Fatalf("%q", s.StopReason())
	}
	if !proctest.Gone(pid) {
		t.Fatal("agent survived Stop")
	}
	if err := seat.Session.Stop(ctx); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
}

func TestStopKillsAnAgentThatIgnoresCancelWithItsGrandchildren(t *testing.T) {
	d, dir := fake(t, "hang=ignore-cancel,grandchild", nil)
	seat, err := d.Launch(context.Background(), spec(t))
	if err != nil {
		t.Fatal(err)
	}
	gc := proctest.WaitGrandchild(t, dir)
	leader := seat.Session.PID()
	if err := seat.Session.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !proctest.Gone(leader) || !proctest.Gone(gc) {
		t.Fatalf("leader %d or grandchild %d survived Stop", leader, gc)
	}
	if err := seat.Session.Wait(context.Background()); err != nil {
		t.Fatalf("%v", err)
	}
}

func TestTimeoutKillsTheTreeIncludingGrandchildren(t *testing.T) {
	d, dir := fake(t, "hang=ignore-cancel,grandchild", nil)
	sp := spec(t)
	sp.Timeout = 1500 * time.Millisecond
	seat, err := d.Launch(context.Background(), sp)
	if err != nil {
		t.Fatal(err)
	}
	gc := proctest.WaitGrandchild(t, dir)
	leader := seat.Session.PID()
	if err := seat.Session.Wait(context.Background()); !errors.Is(err, proc.ErrTimeout) {
		t.Fatalf("%v", err)
	}
	if !proctest.Gone(leader) || !proctest.Gone(gc) {
		t.Fatalf("leader %d or grandchild %d survived the timeout", leader, gc)
	}
}

func TestAgentThatLingersAfterTheTurnIsKilledWithItsTree(t *testing.T) {
	d, dir := fake(t, "linger,grandchild", nil)
	seat, err := d.Launch(context.Background(), spec(t))
	if err != nil {
		t.Fatal(err)
	}
	gc := proctest.WaitGrandchild(t, dir)
	leader := seat.Session.PID()
	waitOK(t, seat)
	if !proctest.Gone(leader) || !proctest.Gone(gc) {
		t.Fatalf("leader %d or grandchild %d survived the end of the turn", leader, gc)
	}
	if got := seat.Session.(*devin.Session).StopReason(); got != "end_turn" {
		t.Fatal(got)
	}
}

func TestCancelledLaunchContextKillsTheAgent(t *testing.T) {
	d, dir := fake(t, "hang=ignore-cancel,grandchild", nil)
	ctx, cancel := context.WithCancel(context.Background())
	seat, err := d.Launch(ctx, spec(t))
	if err != nil {
		t.Fatal(err)
	}
	gc := proctest.WaitGrandchild(t, dir)
	leader := seat.Session.PID()
	cancel()
	if err := seat.Session.Wait(context.Background()); err == nil {
		t.Fatal("a cancelled session is not a clean one")
	}
	if !proctest.Gone(leader) || !proctest.Gone(gc) {
		t.Fatalf("leader %d or grandchild %d survived cancel", leader, gc)
	}
}

func TestSetupTimeoutKillsAnAgentThatNeverAnswers(t *testing.T) {
	// the process starts but is not an ACP server: it never answers initialize
	dir := t.TempDir()
	d := devin.NewLive(devin.LiveConfig{
		BinaryPath: os.Args[0], SetupTimeout: 400 * time.Millisecond, Grace: 200 * time.Millisecond,
		BaseEnv: proctest.Env(dir, proctest.BehaviorHang),
	})
	start := time.Now()
	if _, err := d.Launch(context.Background(), spec(t)); err == nil {
		t.Fatal("want a setup timeout")
	}
	if time.Since(start) > 15*time.Second {
		t.Fatal("setup did not give up")
	}
}

func TestBinaryThatCannotStartNamesNoEnvValue(t *testing.T) {
	d := devin.NewLive(devin.LiveConfig{BinaryPath: "/nonexistent/devin", BaseEnv: map[string]string{"DEVIN_API_KEY": "sk-secret-value"}})
	_, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: t.TempDir(), Prompt: "p", Env: map[string]string{"X": "seat-secret"}})
	if err == nil || strings.Contains(err.Error(), "sk-secret-value") || strings.Contains(err.Error(), "seat-secret") {
		t.Fatalf("%v", err)
	}
}

func TestConcurrentOutputPollingIsRaceFree(t *testing.T) {
	d, _ := fake(t, "", nil)
	seat, err := d.Launch(context.Background(), spec(t))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = seat.Session.Output()
			_ = seat.Session.PID()
			_ = seat.Session.Wait(context.Background())
			_ = seat.Session.Stop(context.Background())
		}()
	}
	wg.Wait()
}

func TestTranscriptIsBounded(t *testing.T) {
	d, _ := fake(t, "", func(c *devin.LiveConfig) { c.OutputLimit = 8 })
	seat, err := d.Launch(context.Background(), spec(t))
	if err != nil {
		t.Fatal(err)
	}
	waitOK(t, seat)
	out := seat.Session.Output()
	if !strings.HasPrefix(out, "[earlier output truncated]") || !strings.HasSuffix(out, "world") {
		t.Fatalf("%q", out)
	}
}

// A full-access builder is launched with an empty Authority: the driver needs
// no enforcement capability for it (even one that cannot enforce read-only at
// all), applies the configured write mode, and grants the agent's permission
// requests. The same driver still refuses a seat that asks for read-only.
func TestUnrestrictedBuilderRunsWithAnEmptyAuthorityAndAutoApproves(t *testing.T) {
	d, dir := fake(t, "permission,modes=agent+plan+edit", func(c *devin.LiveConfig) {
		c.ReadOnlyMode, c.WriteMode, c.AutoApprove = "", "edit", true
	})
	if len(d.Capabilities().List()) != 0 {
		t.Fatalf("no ReadOnlyMode: no capability is claimed, got %v", d.Capabilities().List())
	}
	if err := harness.EnforceCeiling(devin.ID, harness.Authority{}, d.Capabilities()); err != nil {
		t.Fatalf("an empty authority needs no capability: %v", err)
	}
	seat, err := d.Launch(context.Background(), spec(t))
	if err != nil {
		t.Fatal(err)
	}
	waitOK(t, seat)
	if m := params(t, dir, "session/set_mode"); m["modeId"] != "edit" {
		t.Fatalf("write mode not applied: %v", m)
	}
	b, err := os.ReadFile(filepath.Join(dir, "permission.json"))
	if err != nil || !strings.Contains(string(b), `"yes"`) {
		t.Fatalf("permission request not granted: %s %v", b, err)
	}
	sp := spec(t)
	sp.Authority = harness.Authority{ReadOnly: true}
	if _, err := d.Launch(context.Background(), sp); err == nil {
		t.Fatal("a driver that cannot enforce read-only must still refuse a read-only seat")
	}
}
