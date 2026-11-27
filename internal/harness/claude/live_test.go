package claude_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/claude"
	"github.com/duchoang/wolong/internal/harness/proc"
	"github.com/duchoang/wolong/internal/harness/proc/proctest"
)

func TestMain(m *testing.M) {
	proctest.MaybeRunFake()
	os.Exit(m.Run())
}

// fake builds a live driver whose "claude" is this test binary, steered to behave.
func fake(t *testing.T, behavior string, mut func(*claude.LiveConfig)) (*claude.Live, string) {
	t.Helper()
	rec := t.TempDir()
	cfg := claude.LiveConfig{BinaryPath: os.Args[0], BaseEnv: proctest.Env(rec, behavior), Grace: 200 * time.Millisecond}
	if mut != nil {
		mut(&cfg)
	}
	return claude.NewLive(cfg), rec
}

func launch(t *testing.T, d *claude.Live, spec harness.SeatSpec) harness.Seat {
	t.Helper()
	if spec.Workdir == "" {
		spec.Workdir = t.TempDir()
	}
	if spec.Prompt == "" {
		spec.Prompt = "do the thing"
	}
	seat, err := d.Launch(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := seat.Session.Wait(context.Background()); err != nil {
		t.Fatalf("%v (output %q)", err, seat.Session.Output())
	}
	return seat
}

func TestStubIsUnchangedAndLiveNeverClaimsMoreThanItEnforces(t *testing.T) {
	stub := claude.New()
	for _, c := range []harness.Capability{harness.CapEnforceReadOnly, harness.CapEnforceWriteScope, harness.CapEnforceToolAllowlist, harness.CapSessionResume} {
		if !stub.Capabilities().Has(c) {
			t.Fatalf("the stub must keep %s", c)
		}
	}
	live := claude.NewLive(claude.LiveConfig{})
	if live.ID() != claude.ID {
		t.Fatal(live.ID())
	}
	want := []harness.Capability{harness.CapEnforceReadOnly, harness.CapEnforceToolAllowlist, harness.CapSessionResume}
	if !reflect.DeepEqual(live.Capabilities().List(), want) {
		t.Fatalf("%v", live.Capabilities().List())
	}
	if live.Capabilities().Has(harness.CapEnforceWriteScope) {
		t.Fatal("claude cannot mechanically confine writes to a path scope")
	}
}

func TestArgvPerAuthorityTier(t *testing.T) {
	base := []string{"-p", "--output-format", "stream-json", "--verbose", "--permission-prompts", "none", "--setting-sources", "user"}
	cases := []struct {
		name string
		spec harness.SeatSpec
		cfg  func(*claude.LiveConfig)
		tail []string
	}{
		{"unconstrained gets acceptEdits", harness.SeatSpec{}, nil,
			[]string{"--permission-mode", "acceptEdits"}},
		{"unconstrained can run with every permission check bypassed", harness.SeatSpec{}, func(c *claude.LiveConfig) { c.DefaultPermissionMode = "bypassPermissions" },
			[]string{"--permission-mode", "bypassPermissions"}},
		{"bypassPermissions never loosens a read-only seat", harness.SeatSpec{Authority: harness.Authority{ReadOnly: true}}, func(c *claude.LiveConfig) { c.DefaultPermissionMode = "bypassPermissions" },
			[]string{"--permission-mode", "plan", "--tools", "Read,Grep,Glob", "--disallowedTools", "Write,Edit,MultiEdit,NotebookEdit,Bash", "--strict-mcp-config"}},
		{"unconstrained honours the configured mode", harness.SeatSpec{}, func(c *claude.LiveConfig) { c.DefaultPermissionMode = "dontAsk" },
			[]string{"--permission-mode", "dontAsk"}},
		{"read only", harness.SeatSpec{Authority: harness.Authority{ReadOnly: true}}, nil,
			[]string{"--permission-mode", "plan", "--tools", "Read,Grep,Glob", "--disallowedTools", "Write,Edit,MultiEdit,NotebookEdit,Bash", "--strict-mcp-config"}},
		{"allowlist", harness.SeatSpec{Authority: harness.Authority{ToolAllowlist: []string{"Read", "Bash(git log *)", "mcp__x__y", "Read"}}}, nil,
			[]string{"--permission-mode", "dontAsk", "--tools", "Bash,Read", "--allowedTools", "Read,Bash(git log *),mcp__x__y,Read", "--strict-mcp-config"}},
		{"read only narrows an allowlist and always denies writers", harness.SeatSpec{Authority: harness.Authority{ReadOnly: true, ToolAllowlist: []string{"Read", "Bash", "Edit(src/**)", "Grep"}}}, nil,
			[]string{"--permission-mode", "plan", "--tools", "Read,Grep", "--disallowedTools", "Write,Edit,MultiEdit,NotebookEdit,Bash", "--strict-mcp-config", "--allowedTools", "Read,Grep"}},
		{"read only with only writers allowed has no tools at all", harness.SeatSpec{Authority: harness.Authority{ReadOnly: true, ToolAllowlist: []string{"Bash"}}}, nil,
			[]string{"--permission-mode", "plan", "--tools", "", "--disallowedTools", "Write,Edit,MultiEdit,NotebookEdit,Bash", "--strict-mcp-config"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, rec := fake(t, proctest.BehaviorOK, tc.cfg)
			launch(t, d, tc.spec)
			got := proctest.ReadRecord(t, rec).Args
			if want := append(append([]string{}, base...), tc.tail...); !reflect.DeepEqual(got, want) {
				t.Fatalf("argv\n got %q\nwant %q", got, want)
			}
		})
	}
}

// A seat runs inside an untrusted repository: its .claude/settings*.json (hooks,
// env, permission rules) must never load, on any authority tier, and operator
// ExtraArgs cannot widen the sources again.
func TestEveryLaunchIsolatesProjectSettingsAndExtraArgsCannotWidenThem(t *testing.T) {
	for name, spec := range map[string]harness.SeatSpec{
		"unconstrained": {},
		"read only":     {Authority: harness.Authority{ReadOnly: true}},
		"allowlist":     {Authority: harness.Authority{ToolAllowlist: []string{"Read"}}},
	} {
		d, rec := fake(t, proctest.BehaviorOK, nil)
		launch(t, d, spec)
		args := proctest.ReadRecord(t, rec).Args
		if !contains(args, "--setting-sources", "user") {
			t.Errorf("%s: project settings are not isolated: %q", name, args)
		}
		n := 0
		for _, a := range args {
			if a == "--setting-sources" {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s: --setting-sources appears %d times", name, n)
		}
	}
	for _, extra := range [][]string{{"--setting-sources", "user,project"}, {"--setting-sources=project,local"}} {
		d, rec := fake(t, proctest.BehaviorOK, func(c *claude.LiveConfig) { c.ExtraArgs = extra })
		if _, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: t.TempDir(), Prompt: "p"}); err == nil {
			t.Errorf("%v must be rejected", extra)
		}
		if _, err := os.Stat(filepath.Join(rec, "record.json")); err == nil {
			t.Errorf("%v spawned the CLI", extra)
		}
	}
}

func TestModelThinkingResumeAndExtraArgs(t *testing.T) {
	d, rec := fake(t, proctest.BehaviorOK, func(c *claude.LiveConfig) {
		c.DefaultModel = "default-model"
		c.ExtraArgs = []string{"--verbose"}
	})
	launch(t, d, harness.SeatSpec{})
	if got := proctest.ReadRecord(t, rec).Args; !contains(got, "--model", "default-model") || got[len(got)-1] != "--verbose" || contains(got, "--effort") || contains(got, "--resume") {
		t.Fatalf("%q", got)
	}
	d, rec = fake(t, proctest.BehaviorOK, func(c *claude.LiveConfig) { c.DefaultModel = "default-model" })
	launch(t, d, harness.SeatSpec{Model: "seat-model", Thinking: "high", SessionID: "sess-123"})
	got := proctest.ReadRecord(t, rec).Args
	if !contains(got, "--model", "seat-model") || !contains(got, "--effort", "high") || !contains(got, "--resume", "sess-123") || contains(got, "default-model") {
		t.Fatalf("the seat's model overrides the default: %q", got)
	}
}

func contains(args []string, seq ...string) bool {
	for i := 0; i+len(seq) <= len(args); i++ {
		if reflect.DeepEqual(args[i:i+len(seq)], seq) {
			return true
		}
	}
	return false
}

func TestPromptWorkdirAndEnvReachTheProcess(t *testing.T) {
	work := t.TempDir()
	d, rec := fake(t, proctest.BehaviorOK, func(c *claude.LiveConfig) {
		c.BaseEnv["BASE_ONLY"] = "b"
		c.BaseEnv["SHARED"] = "from-base"
	})
	launch(t, d, harness.SeatSpec{Workdir: work, Prompt: "-p looks like a flag\nline two", Env: map[string]string{"SHARED": "from-seat", "SEAT_ONLY": "s"}})
	r := proctest.ReadRecord(t, rec)
	if r.Stdin != "-p looks like a flag\nline two" {
		t.Fatalf("the prompt travels over stdin, never argv: %q", r.Stdin)
	}
	for _, a := range r.Args {
		if strings.Contains(a, "looks like a flag") {
			t.Fatalf("prompt leaked into argv: %q", r.Args)
		}
	}
	wantDir, _ := filepath.EvalSymlinks(work)
	if gotDir, _ := filepath.EvalSymlinks(r.Dir); gotDir != wantDir {
		t.Fatalf("cwd %q want %q", r.Dir, wantDir)
	}
	if r.Env["BASE_ONLY"] != "b" || r.Env["SEAT_ONLY"] != "s" || r.Env["SHARED"] != "from-seat" {
		t.Fatalf("env layering (spec over base): %v", r.Env)
	}
	if r.Env["PATH"] == "" {
		t.Fatal("the inherited environment must survive")
	}
}

func TestCeilingRejectsWriteScopeBeforeAnyProcessStarts(t *testing.T) {
	d, rec := fake(t, proctest.BehaviorOK, nil)
	spec := harness.SeatSpec{Workdir: t.TempDir(), Prompt: "p", Authority: harness.Authority{WriteScope: []string{"src"}}}
	_, err := d.Launch(context.Background(), spec)
	var ce *harness.CeilingError
	if !errors.As(err, &ce) || ce.Driver != claude.ID || !reflect.DeepEqual(ce.Missing, []harness.Capability{harness.CapEnforceWriteScope}) {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(filepath.Join(rec, "record.json")); err == nil {
		t.Fatal("a rejected seat must never spawn the CLI")
	}
	// and through the registry, which is how Core launches
	reg := harness.NewRegistry()
	if err := reg.Register(d); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Launch(context.Background(), claude.ID, spec); !errors.As(err, &ce) {
		t.Fatalf("%v", err)
	}
	if err := reg.CheckCeiling(claude.ID, harness.Authority{ReadOnly: true, ToolAllowlist: []string{"Read"}}); err != nil {
		t.Fatal(err)
	}
}

func TestLaunchValidation(t *testing.T) {
	d, rec := fake(t, proctest.BehaviorOK, nil)
	ok := harness.SeatSpec{Workdir: t.TempDir(), Prompt: "p"}
	bad := map[string]func(*harness.SeatSpec){
		"no prompt":           func(s *harness.SeatSpec) { s.Prompt = "  " },
		"no workdir":          func(s *harness.SeatSpec) { s.Workdir = "" },
		"missing workdir":     func(s *harness.SeatSpec) { s.Workdir = "/nonexistent/wolong/dir" },
		"flag-like model":     func(s *harness.SeatSpec) { s.Model = "--dangerously-skip-permissions" },
		"flag-like session":   func(s *harness.SeatSpec) { s.SessionID = "-x" },
		"newline in thinking": func(s *harness.SeatSpec) { s.Thinking = "a\nb" },
	}
	for name, mut := range bad {
		spec := ok
		mut(&spec)
		if _, err := d.Launch(context.Background(), spec); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if _, err := os.Stat(filepath.Join(rec, "record.json")); err == nil {
		t.Fatal("no invalid seat may spawn the CLI")
	}
}

func TestExtraArgsCannotOverrideAuthorityFlags(t *testing.T) {
	for _, extra := range [][]string{{"--dangerously-skip-permissions"}, {"--permission-mode=bypassPermissions"}, {"--allowedTools", "Bash"}, {"--model", "x"}, {"-p"}} {
		d, rec := fake(t, proctest.BehaviorOK, func(c *claude.LiveConfig) { c.ExtraArgs = extra })
		if _, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: t.TempDir(), Prompt: "p"}); err == nil {
			t.Errorf("%v must be rejected", extra)
		}
		if _, err := os.Stat(filepath.Join(rec, "record.json")); err == nil {
			t.Errorf("%v spawned the CLI", extra)
		}
	}
}

func TestFailingCLISurfacesThroughWait(t *testing.T) {
	d, _ := fake(t, proctest.BehaviorFail, nil)
	seat, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: t.TempDir(), Prompt: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if err := seat.Session.Wait(context.Background()); err == nil || !strings.Contains(seat.Session.Output(), "fake failure") {
		t.Fatalf("%v %q", err, seat.Session.Output())
	}
}

func TestStartFailureNamesNoEnvValue(t *testing.T) {
	d := claude.NewLive(claude.LiveConfig{BinaryPath: "/nonexistent/claude", BaseEnv: map[string]string{"ANTHROPIC_API_KEY": "sk-secret-value"}})
	_, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: t.TempDir(), Prompt: "p", Env: map[string]string{"X": "seat-secret"}})
	if err == nil || strings.Contains(err.Error(), "sk-secret-value") || strings.Contains(err.Error(), "seat-secret") {
		t.Fatalf("%v", err)
	}
}

func TestTimeoutKillsTheTreeIncludingGrandchildren(t *testing.T) {
	d, rec := fake(t, proctest.BehaviorGrandchild, nil)
	seat, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: t.TempDir(), Prompt: "p", Timeout: 700 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	gc := proctest.WaitGrandchild(t, rec)
	leader := seat.Session.PID()
	if err := seat.Session.Wait(context.Background()); !errors.Is(err, proc.ErrTimeout) {
		t.Fatalf("%v", err)
	}
	if !proctest.Gone(leader) || !proctest.Gone(gc) {
		t.Fatalf("leader %d or grandchild %d survived the timeout", leader, gc)
	}
}

func TestDefaultTimeoutAppliesAndSeatTimeoutWins(t *testing.T) {
	d, _ := fake(t, proctest.BehaviorHang, func(c *claude.LiveConfig) { c.DefaultTimeout = 300 * time.Millisecond })
	seat, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: t.TempDir(), Prompt: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if err := seat.Session.Wait(context.Background()); !errors.Is(err, proc.ErrTimeout) {
		t.Fatalf("the default timeout must apply: %v", err)
	}
	seat, err = d.Launch(context.Background(), harness.SeatSpec{Workdir: t.TempDir(), Prompt: "p", Timeout: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := seat.Session.Wait(ctxTimeout(t, 500*time.Millisecond)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the seat's own timeout replaces the default: %v", err)
	}
	if err := seat.Session.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func ctxTimeout(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func TestStopKillsTheTreeIncludingGrandchildren(t *testing.T) {
	d, rec := fake(t, proctest.BehaviorGrandchild, nil)
	seat, err := d.Launch(context.Background(), harness.SeatSpec{SeatID: "seat-1", Workdir: t.TempDir(), Prompt: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if seat.SeatID != "seat-1" || seat.Driver != claude.ID || seat.Session == nil {
		t.Fatalf("%+v", seat)
	}
	gc := proctest.WaitGrandchild(t, rec)
	leader := seat.Session.PID()
	if err := seat.Session.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !proctest.Gone(leader) || !proctest.Gone(gc) {
		t.Fatalf("leader %d or grandchild %d survived Stop", leader, gc)
	}
}
