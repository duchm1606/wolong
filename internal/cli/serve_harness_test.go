package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/duchoang/wolong/internal/harness"
)

// fakeCLI writes a shell script that records its argv (one per line) and
// stdin into dir and exits 0. No real claude, codex or devin is ever involved.
func fakeCLI(t *testing.T, name string) (bin, argvFile string) {
	t.Helper()
	dir := t.TempDir()
	argvFile = filepath.Join(dir, "argv")
	bin = filepath.Join(dir, name)
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\" >> '" + argvFile + "'; done\ncat > '" + argvFile + ".stdin'\necho fake-output\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, argvFile
}

func capsOf(t *testing.T, reg *harness.Registry, id string) []harness.Capability {
	t.Helper()
	cs, err := reg.Capabilities(id)
	if err != nil {
		t.Fatal(err)
	}
	return cs.List()
}

func TestDefaultRegistryIsStubsOnly(t *testing.T) {
	reg, live, err := buildHarnessRegistry(harnessOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 0 || !reflect.DeepEqual(reg.IDs(), []string{"claude-code", "codex"}) {
		t.Fatalf("default registration changed: live=%v ids=%v", live, reg.IDs())
	}
	// the stubs' modeled ceilings are untouched
	if got := capsOf(t, reg, "claude-code"); len(got) != 4 {
		t.Fatalf("claude-code stub: %v", got)
	}
	if got := capsOf(t, reg, "codex"); len(got) != 3 {
		t.Fatalf("codex stub: %v", got)
	}
	// and a stub launch runs no process
	seat, err := reg.Launch(context.Background(), "claude-code", harness.SeatSpec{SeatID: "s", Workdir: t.TempDir(), Prompt: "p", Authority: harness.Authority{WriteScope: []string{"src"}}})
	if err != nil || seat.Session != nil {
		t.Fatalf("a default seat has no process: %+v %v", seat, err)
	}
}

func TestOptInRegistersLiveDriversWithTheirTruthfulCapabilities(t *testing.T) {
	claudeBin, claudeArgv := fakeCLI(t, "claude")
	codexBin, codexArgv := fakeCLI(t, "codex")
	devinBin, _ := fakeCLI(t, "devin")
	reg, live, err := buildHarnessRegistry(harnessOptions{
		claudeBin: claudeBin,
		codexBin:  codexBin, codexModel: "deepseek-chat", codexProfile: "p1", codexProvider: "deepseek",
		codexConfig: kvFlag{"model_providers.deepseek.base_url": "https://api.deepseek.com/v1"},
		devinBin:    devinBin, devinReadOnlyMode: "plan",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(live, []string{"claude-code", "codex", "devin"}) || !reflect.DeepEqual(reg.IDs(), []string{"claude-code", "codex", "devin"}) {
		t.Fatalf("live=%v ids=%v", live, reg.IDs())
	}
	want := map[string][]harness.Capability{
		"claude-code": {harness.CapEnforceReadOnly, harness.CapEnforceToolAllowlist, harness.CapSessionResume},
		"codex":       {harness.CapEnforceReadOnly, harness.CapEnforceWriteScope},
		"devin":       {harness.CapEnforceReadOnly},
	}
	for id, caps := range want {
		if got := capsOf(t, reg, id); !reflect.DeepEqual(got, caps) {
			t.Errorf("%s: %v want %v", id, got, caps)
		}
	}

	ctx := context.Background()
	work := t.TempDir()
	seat, err := reg.Launch(ctx, "claude-code", harness.SeatSpec{SeatID: "s1", Workdir: work, Prompt: "claude prompt", Authority: harness.Authority{ReadOnly: true}})
	if err != nil || seat.Session == nil {
		t.Fatalf("an opted-in seat runs a process: %+v %v", seat, err)
	}
	if err := seat.Session.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(claudeArgv); !strings.Contains(string(b), "--permission-mode\nplan\n") {
		t.Fatalf("claude argv: %q", b)
	}
	seat, err = reg.Launch(ctx, "codex", harness.SeatSpec{SeatID: "s2", Workdir: work, Prompt: "codex prompt", Authority: harness.Authority{ReadOnly: true}})
	if err != nil {
		t.Fatal(err)
	}
	if err := seat.Session.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(codexArgv)
	for _, frag := range []string{"-s\nread-only\n", "-m\ndeepseek-chat\n", "-p\np1\n", "-c\nmodel_provider=deepseek\n", "-c\nmodel_providers.deepseek.base_url=https://api.deepseek.com/v1\n"} {
		if !strings.Contains(string(b), frag) {
			t.Fatalf("codex argv lacks %q: %q", frag, b)
		}
	}
	// the ceiling of a live driver is enforced by the registry
	var ce *harness.CeilingError
	_, err = reg.Launch(ctx, "claude-code", harness.SeatSpec{SeatID: "s3", Workdir: work, Prompt: "p", Authority: harness.Authority{WriteScope: []string{"src"}}})
	if err == nil || !strings.Contains(err.Error(), "enforce_write_scope") {
		t.Fatalf("live claude must reject a write scope: %v (%T)", err, ce)
	}
}

func TestDevinWithoutAReadOnlyModeClaimsNothing(t *testing.T) {
	devinBin, _ := fakeCLI(t, "devin")
	reg, _, err := buildHarnessRegistry(harnessOptions{devinBin: devinBin})
	if err != nil {
		t.Fatal(err)
	}
	if got := capsOf(t, reg, "devin"); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

// RegisterHost snapshots whatever the registry holds, so the host row carries
// the live drivers' real (narrower) capabilities and never the stubs'.
func TestRegisterHostSnapshotsLiveCapabilities(t *testing.T) {
	snapshot := func(opts harnessOptions) (ids []string, caps map[string][]string) {
		db := filepath.Join(t.TempDir(), "ledger.db")
		parts, err := prepareDaemon(context.Background(), db, daemonOptions{bootstrap: true, hosts: defaultHostOptions(), harnesses: opts})
		if err != nil {
			t.Fatal(err)
		}
		defer parts.close()
		var hs, cs string
		if err := parts.store.DB().QueryRow(`SELECT harnesses, capabilities FROM hosts WHERE host_id=?`, localHostID).Scan(&hs, &cs); err != nil && err != sql.ErrNoRows {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(hs), &ids); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(cs), &caps); err != nil {
			t.Fatal(err)
		}
		return ids, caps
	}

	ids, caps := snapshot(harnessOptions{})
	if !reflect.DeepEqual(ids, []string{"claude-code", "codex"}) || len(caps["claude-code"]) != 4 || len(caps["codex"]) != 3 {
		t.Fatalf("default snapshot: %v %v", ids, caps)
	}

	claudeBin, _ := fakeCLI(t, "claude")
	codexBin, _ := fakeCLI(t, "codex")
	devinBin, _ := fakeCLI(t, "devin")
	ids, caps = snapshot(harnessOptions{claudeBin: claudeBin, codexBin: codexBin, devinBin: devinBin, devinReadOnlyMode: "plan"})
	if !reflect.DeepEqual(ids, []string{"claude-code", "codex", "devin"}) {
		t.Fatalf("%v", ids)
	}
	want := map[string][]string{
		"claude-code": {"enforce_read_only", "enforce_tool_allowlist", "session_resume"},
		"codex":       {"enforce_read_only", "enforce_write_scope"},
		"devin":       {"enforce_read_only"},
	}
	if !reflect.DeepEqual(caps, want) {
		t.Fatalf("live snapshot\n got %v\nwant %v", caps, want)
	}
}

func TestServeFlagsAreValidatedBeforeAnythingStarts(t *testing.T) {
	bin, _ := fakeCLI(t, "x")
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"codex model without bin", []string{"--codex-model", "m"}, "--codex-model requires --codex-bin"},
		{"codex profile without bin", []string{"--codex-profile", "p"}, "--codex-profile requires --codex-bin"},
		{"codex config without bin", []string{"--codex-config", "a=b"}, "--codex-config requires --codex-bin"},
		{"devin args without bin", []string{"--devin-args", "acp"}, "--devin-args requires --devin-bin"},
		{"devin read-only mode without bin", []string{"--devin-read-only-mode", "plan"}, "--devin-read-only-mode requires --devin-bin"},
		{"devin auto-approve without bin", []string{"--devin-auto-approve"}, "--devin-auto-approve requires --devin-bin"},
		{"missing claude binary", []string{"--claude-bin", "/nonexistent/wolong/claude"}, "--claude-bin"},
		{"missing codex binary", []string{"--codex-bin", "/nonexistent/wolong/codex"}, "--codex-bin"},
		{"missing devin binary", []string{"--devin-bin", "/nonexistent/wolong/devin"}, "--devin-bin"},
		{"negative timeout", []string{"--claude-bin", bin, "--harness-timeout", "-1s"}, "--harness-timeout"},
		{"config without equals", []string{"--codex-bin", bin, "--codex-config", "novalue"}, "key=value"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			args := append([]string{"--db", filepath.Join(t.TempDir(), "x.db"), "--listen", "127.0.0.1:0"}, tc.args...)
			if code := runServe(args, &out, &errb); code != 2 || !strings.Contains(errb.String(), tc.want) {
				t.Fatalf("code %d, stderr %q", code, errb.String())
			}
		})
	}
}

func TestKVFlagIsRepeatableLastWinsAndNeverPrintsValues(t *testing.T) {
	var f kvFlag
	for _, v := range []string{"a=1", "b=secret-token", "a=2", "c=x=y"} {
		if err := f.Set(v); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(f, kvFlag{"a": "2", "b": "secret-token", "c": "x=y"}) {
		t.Fatalf("%v", f)
	}
	if strings.Contains(f.String(), "secret-token") || f.String() != "a,b,c" {
		t.Fatalf("String must not leak values: %q", f.String())
	}
	if err := f.Set("=v"); err == nil {
		t.Fatal("empty key")
	}
}

// The compiled `wolong serve` honours the opt-in flags end to end: the daemon
// says which drivers are live, and doctor lists devin (registered live only).
func TestCompiledServeOptInRegistersLiveDrivers(t *testing.T) {
	tmp := t.TempDir()
	bin := buildWolong(t, tmp)
	dbPath := filepath.Join(tmp, "ledger.db")
	claudeBin, _ := fakeCLI(t, "claude")
	devinBin, _ := fakeCLI(t, "devin")
	daemon := startDaemonWith(t, bin, dbPath, freeLocalAddr(t), "--claude-bin", claudeBin, "--devin-bin", devinBin, "--devin-read-only-mode", "plan")
	tokens := readBootstrapTokens(t, dbPath)
	out := mustRunCLI(t, &strings.Builder{}, bin, "doctor", "--api", daemon.api, "--token", tokens.Human.Token)
	if !strings.Contains(out, "harnesses: ok (claude-code, codex, devin)") {
		t.Fatalf("doctor:\n%s", out)
	}
	if got := daemon.stdout.String(); !strings.Contains(got, "live harness drivers (opt-in): claude-code, devin") {
		t.Fatalf("serve banner:\n%s", got)
	}
}
