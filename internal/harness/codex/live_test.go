package codex_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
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

// lastMsg stands for the per-launch file `-o` names, which argvOf substitutes.
const lastMsg = "<last-message-file>"

// argvOf is the recorded argv with the `-o` file (a fresh temp path per launch)
// replaced by lastMsg, after checking it lives outside the workdir.
func argvOf(t *testing.T, rec, workdir string) []string {
	t.Helper()
	args := append([]string(nil), proctest.ReadRecord(t, rec).Args...)
	for i, a := range args {
		if a == "-o" && i+1 < len(args) {
			if f := args[i+1]; !filepath.IsAbs(f) || strings.HasPrefix(f, workdir+string(filepath.Separator)) {
				t.Fatalf("the last-message file %q must be absolute and outside the worktree %q", f, workdir)
			}
			args[i+1] = lastMsg
		}
	}
	return args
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
			[]string{"exec", "--color", "never", "--json", "-s", "workspace-write", "-C", w, "-c", wr(w), "-o", lastMsg, "-"}},
		{"read only", harness.Authority{ReadOnly: true},
			[]string{"exec", "--color", "never", "--json", "-s", "read-only", "-C", w, "-o", lastMsg, "-"}},
		{"read only wins over a write scope", harness.Authority{ReadOnly: true, WriteScope: []string{"src"}},
			[]string{"exec", "--color", "never", "--json", "-s", "read-only", "-C", w, "-o", lastMsg, "-"}},
		{"one-dir write scope", harness.Authority{WriteScope: []string{"src"}},
			[]string{"exec", "--color", "never", "--json", "-s", "workspace-write", "-C", w + "/src", "-c", wr(w + "/src"),
				"-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true", "-c", "sandbox_workspace_write.exclude_slash_tmp=true", "-o", lastMsg, "-"}},
		{"multi-dir write scope, duplicates folded", harness.Authority{WriteScope: []string{"src", "docs/api", w + "/src"}},
			[]string{"exec", "--color", "never", "--json", "-s", "workspace-write", "-C", w + "/src", "--add-dir", w + "/docs/api", "-c", wr(w+"/src", w+"/docs/api"),
				"-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true", "-c", "sandbox_workspace_write.exclude_slash_tmp=true", "-o", lastMsg, "-"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, rec := fake(t, proctest.BehaviorOK, nil)
			launch(t, d, harness.SeatSpec{Workdir: w, Authority: tc.auth})
			if got := argvOf(t, rec, w); !reflect.DeepEqual(got, tc.want) {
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
	want := []string{"exec", "--color", "never", "--json", "-s", "workspace-write", "-C", w, "-c", wr(w),
		"-m", "deepseek-chat", "-p", "wolong", "-c", "model_provider=deepseek",
		"-c", "model_providers.deepseek.base_url=https://api.deepseek.com/v1",
		"-c", "model_providers.deepseek.env_key=DEEPSEEK_API_KEY",
		"-c", "model_providers.deepseek.name=DeepSeek",
		"--skip-git-repo-check", "-o", lastMsg, "-"}
	if got := argvOf(t, rec, w); !reflect.DeepEqual(got, want) {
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
		"output file flag":      func(c *codex.LiveConfig) { c.ExtraArgs = []string{"-o", "/tmp/x"} },
		"output file long":      func(c *codex.LiveConfig) { c.ExtraArgs = []string{"--output-last-message=/tmp/x"} },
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

// ---- --output-last-message ---------------------------------------------------------

// scripted is a fake `codex` that behaves like the real one in the one way that
// matters here: it prints a transcript that begins with an echo of the prompt
// ("user", the prompt, "codex") and, only when asked, writes its last message to
// the file named by -o. It records that file's path.
func scripted(t *testing.T, lastMessage string, writeFile bool) (bin, pathRecord string) {
	t.Helper()
	dir := t.TempDir()
	pathRecord = filepath.Join(dir, "outfile")
	bin = filepath.Join(dir, "codex")
	script := `#!/bin/sh
out=""
while [ $# -gt 0 ]; do
  case "$1" in -o|--output-last-message) out="$2"; shift;; esac
  shift
done
printf '%s' "$out" > '` + pathRecord + `'
prompt=$(cat)
printf 'OpenAI Codex v0.146.1\n--------\nuser\n%s\ncodex\nsome transcript noise\n' "$prompt"
`
	if writeFile {
		script += `printf '%s' '` + lastMessage + `' > "$out"` + "\n"
	}
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, pathRecord
}

func gitWorktree(t *testing.T) string {
	t.Helper()
	w, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "-q", "--allow-empty", "-m", "init"}} {
		cmd := exec.Command("git", a...)
		cmd.Dir = w
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", a, err, out)
		}
	}
	return w
}

func gitStatus(t *testing.T, w string) string {
	t.Helper()
	cmd := exec.Command("git", "status", "--porcelain", "--ignored")
	cmd.Dir = w
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git status: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func waitGone(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s was never removed", path)
}

func TestOutputIsTheLastMessageWhenCodexWroteOne(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	w := gitWorktree(t)
	bin, rec := scripted(t, "VERDICT: CLEAN", true)
	d := codex.NewLive(codex.LiveConfig{BinaryPath: bin, Grace: 200 * time.Millisecond})
	seat := launch(t, d, harness.SeatSpec{Workdir: w, Authority: harness.Authority{ReadOnly: true}, Prompt: "review this\nplease"})

	if got := seat.Session.Output(); got != "VERDICT: CLEAN" {
		t.Fatalf("output = %q: the prompt echo of the transcript must not be what callers read", got)
	}
	b, _ := os.ReadFile(rec)
	file := string(b)
	if file == "" || !filepath.IsAbs(file) || strings.HasPrefix(file, w+string(filepath.Separator)) {
		t.Fatalf("-o file %q must be absolute and outside the worktree %q", file, w)
	}
	waitGone(t, filepath.Dir(file)) // its directory does not outlive the process
	if got := seat.Session.Output(); got != "VERDICT: CLEAN" {
		t.Fatalf("output after cleanup = %q", got)
	}
	if st := gitStatus(t, w); st != "" {
		t.Fatalf("the last-message file dirtied the worktree:\n%s", st)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("temp files left behind: %v", left)
	}
}

func TestLastMessageFileReadIsBoundedKeepingTheTail(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	w := gitWorktree(t)
	const limit = 256
	verdict := "VERDICT: CLEAN bounded tail"
	payload := "BEGIN-SENTINEL\n" + strings.Repeat("x", limit*4) + "\n" + verdict + "\n"
	bin, _ := scripted(t, payload, true)
	d := codex.NewLive(codex.LiveConfig{BinaryPath: bin, Grace: 200 * time.Millisecond, OutputLimit: limit})
	seat := launch(t, d, harness.SeatSpec{Workdir: w, Authority: harness.Authority{ReadOnly: true}, Prompt: "review this"})

	got := seat.Session.Output()
	if len(got) > limit {
		t.Fatalf("output length = %d, want at most the configured %d bytes", len(got), limit)
	}
	if !strings.HasSuffix(got, verdict) {
		t.Fatalf("output tail = %q, want trailing verdict %q", got, verdict)
	}
	if strings.Contains(got, "BEGIN-SENTINEL") {
		t.Fatalf("output kept discarded leading bytes: %q", got)
	}
}

func TestOutputFallsBackToTheTranscriptWhenNoLastMessageWasWritten(t *testing.T) {
	for name, write := range map[string]bool{"no file": false, "empty file": true} {
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			w := gitWorktree(t)
			bin, rec := scripted(t, "", write)
			d := codex.NewLive(codex.LiveConfig{BinaryPath: bin, Grace: 200 * time.Millisecond})
			seat := launch(t, d, harness.SeatSpec{Workdir: w, Authority: harness.Authority{ReadOnly: true}, Prompt: "the prompt"})

			if got := seat.Session.Output(); !strings.Contains(got, "some transcript noise") || !strings.Contains(got, "user\nthe prompt\ncodex") {
				t.Fatalf("output = %q, want the captured transcript", got)
			}
			b, _ := os.ReadFile(rec)
			waitGone(t, filepath.Dir(string(b)))
			if st := gitStatus(t, w); st != "" {
				t.Fatalf("worktree dirtied:\n%s", st)
			}
		})
	}
}

// Nobody has to call Wait or Output for the directory to go, and a launch that
// fails leaves nothing behind.
func TestLastMessageDirIsRemovedEvenIfNobodyAsks(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	w := gitWorktree(t)
	bin, rec := scripted(t, "done", true)
	d := codex.NewLive(codex.LiveConfig{BinaryPath: bin, Grace: 200 * time.Millisecond})
	if _, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: w, Authority: harness.Authority{ReadOnly: true}, Prompt: "p"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if left, _ := os.ReadDir(tmp); len(left) == 0 {
			if _, err := os.Stat(rec); err == nil {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("temp files left behind: %v", left)
	}

	d = codex.NewLive(codex.LiveConfig{BinaryPath: filepath.Join(t.TempDir(), "no-such-codex")})
	if _, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: w, Authority: harness.Authority{ReadOnly: true}, Prompt: "p"}); err == nil {
		t.Fatal("want a start failure")
	}
	if _, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: w, Authority: harness.Authority{ReadOnly: true}, Prompt: " "}); err == nil {
		t.Fatal("want a validation failure")
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("a failed launch left temp files behind: %v", left)
	}
}

// UnrestrictedWrite lifts the sandbox ONLY for a seat whose authority constrains
// nothing: a read-only seat and a write-scoped seat keep the sandbox they asked
// for, whatever the operator configured.
func TestUnrestrictedWriteAppliesOnlyToAnUnconstrainedSeat(t *testing.T) {
	w := workdir(t)
	unrestricted := func(c *codex.LiveConfig) { c.UnrestrictedWrite = true }
	cases := []struct {
		name string
		auth harness.Authority
		want []string
	}{
		{"unconstrained gets no sandbox", harness.Authority{},
			[]string{"exec", "--color", "never", "--json", "-s", "danger-full-access", "-C", w, "-o", lastMsg, "-"}},
		{"read only keeps the read-only sandbox", harness.Authority{ReadOnly: true},
			[]string{"exec", "--color", "never", "--json", "-s", "read-only", "-C", w, "-o", lastMsg, "-"}},
		{"read only wins over a write scope", harness.Authority{ReadOnly: true, WriteScope: []string{"src"}},
			[]string{"exec", "--color", "never", "--json", "-s", "read-only", "-C", w, "-o", lastMsg, "-"}},
		{"a write scope keeps workspace-write on exactly the scope", harness.Authority{WriteScope: []string{"src"}},
			[]string{"exec", "--color", "never", "--json", "-s", "workspace-write", "-C", w + "/src", "-c", wr(w + "/src"),
				"-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true", "-c", "sandbox_workspace_write.exclude_slash_tmp=true", "-o", lastMsg, "-"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, rec := fake(t, proctest.BehaviorOK, unrestricted)
			launch(t, d, harness.SeatSpec{Workdir: w, Authority: tc.auth})
			if got := argvOf(t, rec, w); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("argv\n got %q\nwant %q", got, tc.want)
			}
		})
	}
	// off by default: the same unconstrained seat is workspace-write again
	d, rec := fake(t, proctest.BehaviorOK, nil)
	launch(t, d, harness.SeatSpec{Workdir: w})
	if got := argvOf(t, rec, w); !contains(got, "-s", "workspace-write") || contains(got, "-s", "danger-full-access") {
		t.Fatalf("without UnrestrictedWrite an unconstrained seat stays sandboxed: %q", got)
	}
	// and the capability set does not change: it is not a claim of enforcement
	live := codex.NewLive(codex.LiveConfig{UnrestrictedWrite: true})
	if want := []harness.Capability{harness.CapEnforceReadOnly, harness.CapEnforceWriteScope}; !reflect.DeepEqual(live.Capabilities().List(), want) {
		t.Fatalf("%v", live.Capabilities().List())
	}
}
