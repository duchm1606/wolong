package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A runner that has a repo to work in must never see a no-op stub: a stub
// driver starts no process, so a fallback route that picked one would "run" a
// seat that does nothing. Only the drivers with a configured live binary exist.
func TestLiveRunnerRegistersOnlyLiveDrivers(t *testing.T) {
	codexBin, _ := fakeCLI(t, "codex")
	claudeBin, _ := fakeCLI(t, "claude")

	reg, live, err := buildHarnessRegistry(harnessOptions{codexBin: codexBin, liveOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reg.IDs(), []string{"codex"}) || !reflect.DeepEqual(live, []string{"codex"}) {
		t.Fatalf("a live runner with --codex-bin registered %v (live %v): no claude-code stub may exist", reg.IDs(), live)
	}
	reg, _, err = buildHarnessRegistry(harnessOptions{codexBin: codexBin, claudeBin: claudeBin, liveOnly: true})
	if err != nil || !reflect.DeepEqual(reg.IDs(), []string{"claude-code", "codex"}) {
		t.Fatalf("both live: %v %v", reg.IDs(), err)
	}
	// without --repo nothing changes: every M1-M4 surface keeps its stubs
	reg, _, err = buildHarnessRegistry(harnessOptions{codexBin: codexBin})
	if err != nil || !reflect.DeepEqual(reg.IDs(), []string{"claude-code", "codex"}) {
		t.Fatalf("stub registration changed: %v %v", reg.IDs(), err)
	}
}

// `wolong serve --repo ... --codex-bin ...`: the daemon registers (and tells Core
// the host runs) only the live codex driver.
func TestServeWithARepoRegistersNoStubDriversOnTheHost(t *testing.T) {
	codexBin, _ := fakeCLI(t, "codex")
	hostHarnesses := func(opts daemonOptions) []string {
		db := filepath.Join(t.TempDir(), "ledger.db")
		opts.bootstrap, opts.hosts = true, defaultHostOptions()
		opts.hosts.workspaceRoot = filepath.Join(t.TempDir(), "workspaces")
		parts, err := prepareDaemon(context.Background(), db, opts)
		if err != nil {
			t.Fatal(err)
		}
		defer parts.close()
		var hs string
		if err := parts.store.DB().QueryRow(`SELECT harnesses FROM hosts WHERE host_id=?`, localHostID).Scan(&hs); err != nil {
			t.Fatal(err)
		}
		var ids []string
		if err := json.Unmarshal([]byte(hs), &ids); err != nil {
			t.Fatal(err)
		}
		if opts.runner.enabled() && parts.runner == nil {
			t.Fatal("the runner was not built")
		}
		return ids
	}
	repo := t.TempDir()
	if got := hostHarnesses(daemonOptions{harnesses: harnessOptions{codexBin: codexBin}, runner: runnerOptions{repo: repo, verifyCmd: "true"}}); !reflect.DeepEqual(got, []string{"codex"}) {
		t.Fatalf("with --repo the host registered %v, want only the live codex", got)
	}
	if got := hostHarnesses(daemonOptions{harnesses: harnessOptions{codexBin: codexBin}}); !reflect.DeepEqual(got, []string{"claude-code", "codex"}) {
		t.Fatalf("without --repo the host registered %v: the stub registration must be unchanged", got)
	}
	// and a repo with no live driver at all is refused up front
	db := filepath.Join(t.TempDir(), "ledger.db")
	if _, err := prepareDaemon(context.Background(), db, daemonOptions{bootstrap: true, hosts: hostOptionsWithWorkspace(t), runner: runnerOptions{repo: repo, verifyCmd: "true"}}); err == nil || !strings.Contains(err.Error(), "live harness driver") {
		t.Fatalf("err = %v", err)
	}
}

// --devin-args says what the real default is.
func TestDevinArgsHelpNamesTheRealDefault(t *testing.T) {
	var stdout, stderr bytes.Buffer
	runServe([]string{"-h"}, &stdout, &stderr)
	help := stdout.String() + stderr.String()
	if !strings.Contains(help, `default "acp --process-model in-process"`) {
		t.Fatalf("--devin-args help does not name the real default:\n%s", help)
	}
}

func hostOptionsWithWorkspace(t *testing.T) hostOptions {
	h := defaultHostOptions()
	h.workspaceRoot = filepath.Join(t.TempDir(), "workspaces")
	return h
}
