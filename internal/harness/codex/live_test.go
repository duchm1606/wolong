package codex_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/codex"
	"github.com/duchoang/wolong/internal/harness/proc"
	"github.com/duchoang/wolong/internal/harness/proc/proctest"
)

func TestMain(m *testing.M) {
	proctest.MaybeRunFake()
	os.Exit(m.Run())
}

func fake(t *testing.T, behavior string, mut func(*codex.LiveConfig)) (*codex.Live, string) {
	t.Helper()
	rec := t.TempDir()
	cfg := codex.LiveConfig{BinaryPath: os.Args[0], BaseEnv: proctest.Env(rec, behavior), Grace: 200 * time.Millisecond}
	if mut != nil {
		mut(&cfg)
	}
	return codex.NewLive(cfg), rec
}

func workdir(t *testing.T) string {
	t.Helper()
	w, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"src", "docs/api"} {
		if err := os.MkdirAll(filepath.Join(w, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func launch(t *testing.T, d *codex.Live, spec harness.SeatSpec) harness.Seat {
	t.Helper()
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

func contains(args []string, seq ...string) bool {
	for i := 0; i+len(seq) <= len(args); i++ {
		if reflect.DeepEqual(args[i:i+len(seq)], seq) {
			return true
		}
	}
	return false
}

func TestStubIsUnchangedAndLiveNeverClaimsMoreThanItEnforces(t *testing.T) {
	stub := codex.New()
	if !stub.Capabilities().Has(harness.CapSessionResume) || stub.Capabilities().Has(harness.CapEnforceToolAllowlist) {
		t.Fatalf("the stub keeps its modeled ceiling: %v", stub.Capabilities().List())
	}
	live := codex.NewLive(codex.LiveConfig{})
	if live.ID() != codex.ID {
		t.Fatal(live.ID())
	}
	want := []harness.Capability{harness.CapEnforceReadOnly, harness.CapEnforceWriteScope}
	if !reflect.DeepEqual(live.Capabilities().List(), want) {
		t.Fatalf("%v", live.Capabilities().List())
	}
}

// wr is the writable_roots override a workspace-write launch must carry.
func wr(roots ...string) string {
	q := make([]string, len(roots))
	for i, r := range roots {
		q[i] = strconv.Quote(r)
	}
	return "sandbox_workspace_write.writable_roots=[" + strings.Join(q, ",") + "]"
}

func TestArgvPerAuthorityTier(t *testing.T) {
	w := workdir(t)
	cases := []struct {
		name string
		auth harness.Authority
		want []string
	}{
		{"unconstrained is workspace-write on the workdir", harness.Authority{},
			[]string{"exec", "--color", "never", "-s", "workspace-write", "-C", w, "-c", wr(w), "-"}},
		{"read only", harness.Authority{ReadOnly: true},
			[]string{"exec", "--color", "never", "-s", "read-only", "-C", w, "-"}},
		{"read only wins over a write scope", harness.Authority{ReadOnly: true, WriteScope: []string{"src"}},
			[]string{"exec", "--color", "never", "-s", "read-only", "-C", w, "-"}},
		{"one-dir write scope", harness.Authority{WriteScope: []string{"src"}},
			[]string{"exec", "--color", "never", "-s", "workspace-write", "-C", w + "/src", "-c", wr(w + "/src"),
				"-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true", "-c", "sandbox_workspace_write.exclude_slash_tmp=true", "-"}},
		{"multi-dir write scope, duplicates folded", harness.Authority{WriteScope: []string{"src", "docs/api", w + "/src"}},
			[]string{"exec", "--color", "never", "-s", "workspace-write", "-C", w + "/src", "--add-dir", w + "/docs/api", "-c", wr(w+"/src", w+"/docs/api"),
				"-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true", "-c", "sandbox_workspace_write.exclude_slash_tmp=true", "-"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, rec := fake(t, proctest.BehaviorOK, nil)
			launch(t, d, harness.SeatSpec{Workdir: w, Authority: tc.auth})
			if got := proctest.ReadRecord(t, rec).Args; !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("argv\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// The operator's own ~/.codex/config.toml may list writable_roots; a -c override
// beats it, so every workspace-write launch pins the roots to the seat's scope.
func TestWorkspaceWriteAlwaysPinsWritableRoots(t *testing.T) {
	w := workdir(t)
	for name, tc := range map[string]struct {
		auth harness.Authority
		want string
	}{
		"unconstrained":  {harness.Authority{}, wr(w)},
		"scoped":         {harness.Authority{WriteScope: []string{"src"}}, wr(w + "/src")},
		"scoped several": {harness.Authority{WriteScope: []string{"src", "docs/api"}}, wr(w+"/src", w+"/docs/api")},
	} {
		d, rec := fake(t, proctest.BehaviorOK, nil)
		launch(t, d, harness.SeatSpec{Workdir: w, Authority: tc.auth})
		if got := proctest.ReadRecord(t, rec).Args; !contains(got, "-c", tc.want) {
			t.Errorf("%s: writable_roots not pinned to %s: %q", name, tc.want, got)
		}
	}
	// a read-only seat has no writable roots to pin
	d, rec := fake(t, proctest.BehaviorOK, nil)
	launch(t, d, harness.SeatSpec{Workdir: w, Authority: harness.Authority{ReadOnly: true}})
	for _, a := range proctest.ReadRecord(t, rec).Args {
		if strings.Contains(a, "writable_roots") {
			t.Errorf("read-only must not carry writable_roots: %q", a)
		}
	}
	// operator config cannot set them either
	d, _ = fake(t, proctest.BehaviorOK, func(c *codex.LiveConfig) {
		c.ConfigOverrides = map[string]string{"sandbox_workspace_write.writable_roots": `["/"]`}
	})
	if _, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: w, Prompt: "p"}); err == nil {
		t.Error("a ConfigOverride of writable_roots must be rejected")
	}
}

func TestWriteScopeMustStayInsideTheWorkdir(t *testing.T) {
	w := workdir(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(w, "link")); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"../elsewhere", outside, "link", "missing", ""} {
		d, rec := fake(t, proctest.BehaviorOK, nil)
		_, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: w, Prompt: "p", Authority: harness.Authority{WriteScope: []string{scope}}})
		if err == nil {
			t.Errorf("write scope %q must be rejected", scope)
		}
		if _, err := os.Stat(filepath.Join(rec, "record.json")); err == nil {
			t.Errorf("write scope %q spawned the CLI", scope)
		}
	}
}

func TestModelProfileProviderAndConfigOverrides(t *testing.T) {
	w := workdir(t)
	// the DeepSeek-through-Codex shape: a provider defined purely by -c overrides
	d, rec := fake(t, proctest.BehaviorOK, func(c *codex.LiveConfig) {
		c.Model = "deepseek-chat"
		c.Profile = "wolong"
		c.Provider = "deepseek"
		c.ConfigOverrides = map[string]string{
			"model_providers.deepseek.name":     "DeepSeek",
			"model_providers.deepseek.base_url": "https://api.deepseek.com/v1",
			"model_providers.deepseek.env_key":  "DEEPSEEK_API_KEY",
		}
		c.ExtraArgs = []string{"--skip-git-repo-check"}
	})
	launch(t, d, harness.SeatSpec{Workdir: w})
	want := []string{"exec", "--color", "never", "-s", "workspace-write", "-C", w, "-c", wr(w),
		"-m", "deepseek-chat", "-p", "wolong", "-c", "model_provider=deepseek",
		"-c", "model_providers.deepseek.base_url=https://api.deepseek.com/v1",
		"-c", "model_providers.deepseek.env_key=DEEPSEEK_API_KEY",
		"-c", "model_providers.deepseek.name=DeepSeek",
		"--skip-git-repo-check", "-"}
	if got := proctest.ReadRecord(t, rec).Args; !reflect.DeepEqual(got, want) {
		t.Fatalf("argv\n got %q\nwant %q", got, want)
	}

	// a seat's model and thinking override the configured defaults
	d, rec = fake(t, proctest.BehaviorOK, func(c *codex.LiveConfig) { c.Model = "default-model" })
	launch(t, d, harness.SeatSpec{Workdir: w, Model: "seat-model", Thinking: "high"})
	got := proctest.ReadRecord(t, rec).Args
	if !contains(got, "-m", "seat-model") || contains(got, "default-model") || !contains(got, "-c", "model_reasoning_effort=high") {
		t.Fatalf("%q", got)
	}
}

// Codex 0.146.1 requires wire_api="responses" for a custom provider; the
// driver passes that override through untouched, with its TOML quotes, next to
// base_url and env_key.
func TestWireAPIResponsesOverrideIsAccepted(t *testing.T) {
	w := workdir(t)
	d, rec := fake(t, proctest.BehaviorOK, func(c *codex.LiveConfig) {
		c.Provider = "deepseek"
		c.ConfigOverrides = map[string]string{
			"model_providers.deepseek.base_url": "https://api.deepseek.com/v1",
			"model_providers.deepseek.env_key":  "DEEPSEEK_API_KEY",
			"model_providers.deepseek.wire_api": `"responses"`,
		}
	})
	launch(t, d, harness.SeatSpec{Workdir: w})
	got := proctest.ReadRecord(t, rec).Args
	for _, kv := range []string{
		"model_providers.deepseek.base_url=https://api.deepseek.com/v1",
		"model_providers.deepseek.env_key=DEEPSEEK_API_KEY",
		`model_providers.deepseek.wire_api="responses"`,
	} {
		if !contains(got, "-c", kv) {
			t.Fatalf("argv lacks -c %s: %q", kv, got)
		}
	}
}

func TestEnvOverridesReachTheProcessAndSeatWins(t *testing.T) {
	d, rec := fake(t, proctest.BehaviorOK, func(c *codex.LiveConfig) {
		c.BaseEnv["DEEPSEEK_API_KEY"] = "base-key"
		c.BaseEnv["SHARED"] = "from-base"
	})
	launch(t, d, harness.SeatSpec{Workdir: workdir(t), Prompt: "line one\nline two", Env: map[string]string{"SHARED": "from-seat", "SEAT_ONLY": "s"}})
	r := proctest.ReadRecord(t, rec)
	if r.Env["DEEPSEEK_API_KEY"] != "base-key" || r.Env["SHARED"] != "from-seat" || r.Env["SEAT_ONLY"] != "s" || r.Env["PATH"] == "" {
		t.Fatalf("env: %v", r.Env)
	}
	if r.Stdin != "line one\nline two" {
		t.Fatalf("the prompt travels over stdin: %q", r.Stdin)
	}
}

func TestReservedAndInvalidConfigAndExtraArgsAreRejected(t *testing.T) {
	cfgs := map[string]func(*codex.LiveConfig){
		"sandbox override": func(c *codex.LiveConfig) {
			c.ConfigOverrides = map[string]string{"sandbox_mode": `"danger-full-access"`}
		},
		"nested sandbox": func(c *codex.LiveConfig) {
			c.ConfigOverrides = map[string]string{"sandbox_workspace_write.network_access": "true"}
		},
		"approval policy":       func(c *codex.LiveConfig) { c.ConfigOverrides = map[string]string{"approval_policy": "never"} },
		"key with equals":       func(c *codex.LiveConfig) { c.ConfigOverrides = map[string]string{"a=b": "c"} },
		"empty key":             func(c *codex.LiveConfig) { c.ConfigOverrides = map[string]string{"": "c"} },
		"bypass flag":           func(c *codex.LiveConfig) { c.ExtraArgs = []string{"--dangerously-bypass-approvals-and-sandbox"} },
		"sandbox flag":          func(c *codex.LiveConfig) { c.ExtraArgs = []string{"-s", "danger-full-access"} },
		"sandbox attached":      func(c *codex.LiveConfig) { c.ExtraArgs = []string{"-sdanger-full-access"} },
		"sandbox attached eq":   func(c *codex.LiveConfig) { c.ExtraArgs = []string{"-s=danger-full-access"} },
		"config attached":       func(c *codex.LiveConfig) { c.ExtraArgs = []string{"-csandbox_mode=danger-full-access"} },
		"config attached roots": func(c *codex.LiveConfig) { c.ExtraArgs = []string{"-csandbox_workspace_write.writable_roots=[\"/\"]"} },
		"cd attached":           func(c *codex.LiveConfig) { c.ExtraArgs = []string{"-C/"} },
		"sandbox equals form":   func(c *codex.LiveConfig) { c.ExtraArgs = []string{"--sandbox=danger-full-access"} },
		"config flag":           func(c *codex.LiveConfig) { c.ExtraArgs = []string{"-c", "sandbox_mode=x"} },
		"flag-like profile":     func(c *codex.LiveConfig) { c.Profile = "--yolo" },
		"flag-like provider":    func(c *codex.LiveConfig) { c.Provider = "-x" },
		"flag-like default mdl": func(c *codex.LiveConfig) { c.Model = "-x" },
	}
	for name, mut := range cfgs {
		d, rec := fake(t, proctest.BehaviorOK, mut)
		if _, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: workdir(t), Prompt: "p"}); err == nil {
			t.Errorf("%s: want an error", name)
		}
		if _, err := os.Stat(filepath.Join(rec, "record.json")); err == nil {
			t.Errorf("%s: spawned the CLI", name)
		}
	}
}

func TestCeilingRejectsToolAllowlistAndResumeBeforeAnyProcessStarts(t *testing.T) {
	d, rec := fake(t, proctest.BehaviorOK, nil)
	w := workdir(t)
	spec := harness.SeatSpec{Workdir: w, Prompt: "p", Authority: harness.Authority{ToolAllowlist: []string{"Read"}}}
	var ce *harness.CeilingError
	if _, err := d.Launch(context.Background(), spec); !errors.As(err, &ce) || ce.Driver != codex.ID ||
		!reflect.DeepEqual(ce.Missing, []harness.Capability{harness.CapEnforceToolAllowlist}) {
		t.Fatalf("%v", err)
	}
	reg := harness.NewRegistry()
	if err := reg.Register(d); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Launch(context.Background(), codex.ID, spec); !errors.As(err, &ce) {
		t.Fatalf("%v", err)
	}
	// resume is not an authority, so the ceiling cannot see it; Launch refuses it itself
	if _, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: w, Prompt: "p", SessionID: "abc"}); err == nil || !strings.Contains(err.Error(), "resume") {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(filepath.Join(rec, "record.json")); err == nil {
		t.Fatal("a rejected seat must never spawn the CLI")
	}
}

func TestLaunchValidation(t *testing.T) {
	d, _ := fake(t, proctest.BehaviorOK, nil)
	w := workdir(t)
	for name, spec := range map[string]harness.SeatSpec{
		"no prompt":       {Workdir: w},
		"no workdir":      {Prompt: "p"},
		"missing workdir": {Workdir: "/nonexistent/wolong", Prompt: "p"},
		"flag-like model": {Workdir: w, Prompt: "p", Model: "--yolo"},
	} {
		if _, err := d.Launch(context.Background(), spec); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestStartFailureNamesNoEnvValue(t *testing.T) {
	d := codex.NewLive(codex.LiveConfig{BinaryPath: "/nonexistent/codex", BaseEnv: map[string]string{"DEEPSEEK_API_KEY": "sk-secret-value"}})
	_, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: workdir(t), Prompt: "p", Env: map[string]string{"X": "seat-secret"}})
	if err == nil || strings.Contains(err.Error(), "sk-secret-value") || strings.Contains(err.Error(), "seat-secret") {
		t.Fatalf("%v", err)
	}
}

func TestTimeoutKillsTheTreeIncludingGrandchildren(t *testing.T) {
	d, rec := fake(t, proctest.BehaviorGrandchild, nil)
	seat, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: workdir(t), Prompt: "p", Timeout: 700 * time.Millisecond})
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

func TestStopKillsTheTreeIncludingGrandchildren(t *testing.T) {
	d, rec := fake(t, proctest.BehaviorGrandchild, nil)
	seat, err := d.Launch(context.Background(), harness.SeatSpec{SeatID: "seat-1", Workdir: workdir(t), Prompt: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if seat.SeatID != "seat-1" || seat.Driver != codex.ID || seat.Session == nil {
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
