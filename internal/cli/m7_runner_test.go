package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/runner"
)

// ---- --projects-file ---------------------------------------------------------------

func writeProjectsFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "projects.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadProjectsFile(t *testing.T) {
	rel := writeProjectsFile(t, `{"proj_a":{"repoPath":"repos/a","baseBranch":"main","verifyCmd":"make test"},"proj_b":{"repoPath":"/abs/b"}}`)
	got, err := loadProjectsFile(rel)
	if err != nil {
		t.Fatal(err)
	}
	cwd, _ := os.Getwd()
	if a := got["proj_a"]; a.RepoPath != filepath.Join(cwd, "repos/a") || a.BaseBranch != "main" || a.VerifyCmd != "make test" {
		t.Fatalf("proj_a = %+v", a)
	}
	if b := got["proj_b"]; !reflect.DeepEqual(b, runner.ProjectConfig{RepoPath: "/abs/b"}) {
		t.Fatalf("proj_b = %+v", b)
	}
	// artifact excludes are read per project, and a pattern that could name a path
	// outside the worktree is refused
	ex := writeProjectsFile(t, `{"p":{"repoPath":"/r","artifactExcludes":["__pycache__","*.pyc"]}}`)
	if got, err := loadProjectsFile(ex); err != nil || !reflect.DeepEqual(got["p"].ArtifactExcludes, []string{"__pycache__", "*.pyc"}) {
		t.Fatalf("artifactExcludes = %+v %v", got["p"], err)
	}
	if _, err := loadProjectsFile(writeProjectsFile(t, `{"p":{"repoPath":"/r","artifactExcludes":["../x"]}}`)); err == nil {
		t.Fatal("an artifact exclude escaping the worktree was accepted")
	}
	for name, body := range map[string]string{
		"not JSON":        `nope`,
		"an array":        `[]`,
		"empty":           `{}`,
		"no repoPath":     `{"p":{"verifyCmd":"true"}}`,
		"blank id":        `{"":{"repoPath":"/r"}}`,
		"unknown key":     `{"p":{"repoPath":"/r","verify":"true"}}`,
		"flag as a base":  `{"p":{"repoPath":"/r","baseBranch":"--all"}}`,
		"second document": `{"p":{"repoPath":"/r"}} {"q":{"repoPath":"/r"}}`,
		"duplicate id":    `{"p":{"repoPath":"/a","verifyCmd":"true"},"q":{"repoPath":"/c"},"p":{"repoPath":"/b","verifyCmd":"true"}}`,
		"trailing text":   `{"p":{"repoPath":"/r"}} x`,
		"a scalar value":  `{"p":"/r"}`,
	} {
		if _, err := loadProjectsFile(writeProjectsFile(t, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := loadProjectsFile(writeProjectsFile(t, `{"p":{"repoPath":"/a"},"p":{"repoPath":"/b"}}`)); err == nil || !strings.Contains(err.Error(), `project "p" is listed twice`) {
		t.Errorf("a duplicate project id: err = %v", err)
	}
	if _, err := loadProjectsFile(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Error("a missing file was accepted")
	}
}

func TestServeProjectsFlagsFailFast(t *testing.T) {
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-q", "-m", "c")
	bin, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no `true` binary")
	}
	ok := writeProjectsFile(t, `{"proj_a":{"repoPath":`+jsonStr(repo)+`,"verifyCmd":"true"}}`)
	noVerify := writeProjectsFile(t, `{"proj_a":{"repoPath":`+jsonStr(repo)+`}}`)
	badRepo := writeProjectsFile(t, `{"proj_a":{"repoPath":`+jsonStr(t.TempDir())+`,"verifyCmd":"true"}}`)
	badBase := writeProjectsFile(t, `{"proj_a":{"repoPath":`+jsonStr(repo)+`,"baseBranch":"nope","verifyCmd":"true"}}`)
	for _, tc := range []struct {
		name string
		args []string
		code int
		msg  string
	}{
		{"base-branch without a repo", []string{"--base-branch", "main"}, 2, "--base-branch needs --repo"},
		{"base-branch with only a projects file", []string{"--projects-file", ok, "--base-branch", "main", "--claude-bin", bin}, 2, "--base-branch needs --repo"},
		{"full-access without a runner", []string{"--full-access-builders"}, 2, "--full-access-builders needs --repo or --projects-file"},
		{"verify-cmd without a repo or a projects file", []string{"--verify-cmd", "true"}, 2, "need --repo"},
		{"a missing projects file", []string{"--projects-file", filepath.Join(t.TempDir(), "x.json"), "--claude-bin", bin}, 2, "--projects-file"},
		{"a project with no verification", []string{"--projects-file", noVerify, "--claude-bin", bin}, 2, `project "proj_a"`},
		{"a repo that is not a git work tree", []string{"--projects-file", badRepo, "--claude-bin", bin}, 1, `project "proj_a" repoPath`},
		{"a base branch that does not exist", []string{"--projects-file", badBase, "--claude-bin", bin}, 1, `no base branch "nope"`},
		{"a projects file with no live driver", []string{"--projects-file", ok}, 1, "live harness driver"},
		{"a missing default base branch", []string{"--repo", repo, "--verify-cmd", "true", "--base-branch", "nope", "--claude-bin", bin}, 1, `no base branch "nope"`},
	} {
		code, stderr := serveExit(t, tc.args...)
		if code != tc.code || !strings.Contains(stderr, tc.msg) {
			t.Errorf("%s: exit %d, stderr %q; want exit %d containing %q", tc.name, code, stderr, tc.code, tc.msg)
		}
	}
}

func jsonStr(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestPrepareDaemonBuildsARunnerFromProjectsAlone(t *testing.T) {
	codexBin, _ := fakeCLI(t, "codex")
	repo := t.TempDir()
	opts := daemonOptions{
		bootstrap: true, hosts: hostOptionsWithWorkspace(t), harnesses: harnessOptions{codexBin: codexBin},
		runner: runnerOptions{projects: map[string]runner.ProjectConfig{"proj_local": {RepoPath: repo, VerifyCmd: "true"}}},
	}
	parts, err := prepareDaemon(context.Background(), filepath.Join(t.TempDir(), "l.db"), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer parts.close()
	if parts.runner == nil {
		t.Fatal("projects alone must enable the runner")
	}
}

// ---- --full-access-builders ---------------------------------------------------------

// The flag reaches the live drivers: an unconstrained seat is launched with no
// sandbox, a read-only seat keeps its enforcement, and without the flag nothing changes.
func TestFullAccessBuildersConfigureTheLiveDrivers(t *testing.T) {
	argvOf := func(full bool, driverID string, auth harness.Authority) []string {
		t.Helper()
		claudeBin, claudeArgv := fakeCLI(t, "claude")
		codexBin, codexArgv := fakeCLI(t, "codex")
		reg, _, err := buildHarnessRegistry(harnessOptions{claudeBin: claudeBin, codexBin: codexBin, liveOnly: true, fullAccessBuilders: full})
		if err != nil {
			t.Fatal(err)
		}
		seat, err := reg.Launch(context.Background(), driverID, harness.SeatSpec{SeatID: "s", Workdir: t.TempDir(), Prompt: "p", Authority: auth})
		if err != nil {
			t.Fatal(err)
		}
		if err := seat.Session.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
		file := claudeArgv
		if driverID == "codex" {
			file = codexArgv
		}
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	has := func(argv []string, a, b string) bool {
		for i := 0; i+1 < len(argv); i++ {
			if argv[i] == a && argv[i+1] == b {
				return true
			}
		}
		return false
	}
	ro := harness.Authority{ReadOnly: true}
	if a := argvOf(true, "claude-code", harness.Authority{}); !has(a, "--permission-mode", "bypassPermissions") {
		t.Errorf("claude builder: %q", a)
	}
	if a := argvOf(true, "claude-code", ro); !has(a, "--permission-mode", "plan") {
		t.Errorf("claude read-only: %q", a)
	}
	if a := argvOf(true, "codex", harness.Authority{}); !has(a, "-s", "danger-full-access") {
		t.Errorf("codex builder: %q", a)
	}
	if a := argvOf(true, "codex", ro); !has(a, "-s", "read-only") {
		t.Errorf("codex read-only: %q", a)
	}
	if a := argvOf(true, "codex", harness.Authority{WriteScope: []string{"."}}); !has(a, "-s", "workspace-write") {
		t.Errorf("codex write scope: %q", a)
	}
	if a := argvOf(false, "claude-code", harness.Authority{}); !has(a, "--permission-mode", "acceptEdits") {
		t.Errorf("claude default: %q", a)
	}
	if a := argvOf(false, "codex", harness.Authority{}); !has(a, "-s", "workspace-write") {
		t.Errorf("codex default: %q", a)
	}
}

// ---- compiled-binary E2E --------------------------------------------------------------

// startM7Stack is startM5Stack with the runner flags chosen by the test. mkArgs
// receives the stack (repo, workspace root) and the fixture harness binary.
func startM7Stack(t *testing.T, release bool, mkArgs func(s *m5Stack, fixture string) []string) *m5Stack {
	t.Helper()
	tmp := t.TempDir()
	s := &m5Stack{t: t, transcript: &strings.Builder{}}
	s.bin = buildWolong(t, tmp)
	fixture := buildFixtureHarness(t, tmp)
	s.repo = filepath.Join(tmp, "source-repo")
	if err := os.MkdirAll(s.repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, s.repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(s.repo, "README.md"), []byte("# source repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, s.repo, "add", "-A")
	gitIn(t, s.repo, "commit", "-q", "-m", "initial")
	if release {
		gitIn(t, s.repo, "checkout", "-q", "-b", "release")
		if err := os.WriteFile(filepath.Join(s.repo, "RELEASE.md"), []byte("release\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitIn(t, s.repo, "add", "-A")
		gitIn(t, s.repo, "commit", "-q", "-m", "release only")
		gitIn(t, s.repo, "checkout", "-q", "main")
	}
	s.srcHead = gitIn(t, s.repo, "rev-parse", "HEAD")
	s.ws = filepath.Join(tmp, "workspaces")
	s.dbPath = filepath.Join(tmp, "ledger.db")
	args := append([]string{
		"--runner-interval", "100ms", "--workspace-root", s.ws, "--heartbeat-interval", "200ms", "--host-sweep-interval", "200ms",
	}, mkArgs(s, fixture)...)
	s.daemon = startDaemonWith(t, s.bin, s.dbPath, freeLocalAddr(t), args...)
	s.api = s.daemon.api
	s.tokens = readBootstrapTokens(t, s.dbPath)
	return s
}

func (s *m5Stack) projectsFile(body string) string {
	s.t.Helper()
	return writeProjectsFile(s.t, strings.ReplaceAll(body, "$REPO", s.repo))
}

// The project the daemon serves is configured ONLY in --projects-file: its own
// repository, base branch (the repo's checked-out HEAD is another branch) and
// verification command. No --repo, no --verify-cmd.
func TestCompiledProjectsFileStandalone(t *testing.T) {
	s := startM7Stack(t, true, func(s *m5Stack, fixture string) []string {
		pf := s.projectsFile(`{"proj_local":{"repoPath":"$REPO","baseBranch":"release","verifyCmd":"ls RELEASE.md plain.txt"}}`)
		return []string{"--claude-bin", fixture, "--codex-bin", fixture, "--projects-file", pf}
	})
	s.configure()
	taskID, gate := s.ingest("E2E-PF", "plain change")
	s.run(s.human("decide", gate, "--choice", "grant_write")...)
	s.waitFor("the task to be done", 90*time.Second, func() bool { status, _ := s.row(taskID); return status == "done" })

	wt := filepath.Join(s.ws, taskID)
	if _, err := os.Stat(filepath.Join(wt, "RELEASE.md")); err != nil {
		t.Fatalf("the worktree is not on the project's base branch: %v", err)
	}
	release := gitIn(t, s.repo, "rev-parse", "release")
	if got := gitIn(t, wt, "merge-base", "HEAD", release); got != release {
		t.Fatalf("worktree forked from %s, want release %s", got, release)
	}
	if got := gitIn(t, s.repo, "rev-parse", "HEAD"); got != s.srcHead {
		t.Fatal("the source checkout moved")
	}
	if !strings.Contains(s.daemon.stdout.String(), "runner: projects proj_local") {
		t.Errorf("startup does not list the projects:\n%s", s.daemon.stdout.String())
	}
	why := s.run(s.human("why", taskID)...)
	if !strings.Contains(why, "ls RELEASE.md plain.txt") && !strings.Contains(why, "task.facts_recorded") {
		t.Errorf("why does not show the verified work:\n%s", why)
	}
}

// --repo / --verify-cmd stay the catch-all: a project that is not in the file
// uses them, and preflight validates the default alongside the listed projects.
func TestCompiledProjectsFileAlongsideTheDefaultRepo(t *testing.T) {
	s := startM7Stack(t, false, func(s *m5Stack, fixture string) []string {
		pf := s.projectsFile(`{"proj_other":{"repoPath":"$REPO","verifyCmd":"false"}}`)
		return []string{"--claude-bin", fixture, "--codex-bin", fixture, "--repo", s.repo, "--verify-cmd", "ls plain.txt", "--projects-file", pf}
	})
	s.configure()
	taskID, gate := s.ingest("E2E-FB", "plain change")
	s.run(s.human("decide", gate, "--choice", "grant_write")...)
	s.waitFor("the task to be done through the default repository", 90*time.Second, func() bool { status, _ := s.row(taskID); return status == "done" })
}

// --full-access-builders: the codex builder is launched with no sandbox, every
// read-only seat keeps its read-only enforcement, and the task completes.
func TestCompiledFullAccessBuilders(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "argv.log")
	s := startM7Stack(t, false, func(s *m5Stack, fixture string) []string {
		wrap := filepath.Join(filepath.Dir(fixture), "logged-codex")
		script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + logFile + "'\nexec '" + fixture + "' \"$@\"\n"
		if err := os.WriteFile(wrap, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return []string{"--claude-bin", fixture, "--codex-bin", wrap, "--repo", s.repo, "--verify-cmd", "ls plain.txt", "--full-access-builders"}
	})
	s.configure()
	taskID, gate := s.ingest("E2E-FA", "plain change")
	s.run(s.human("decide", gate, "--choice", "grant_write")...)
	s.waitFor("the task to be done", 90*time.Second, func() bool { status, _ := s.row(taskID); return status == "done" })
	b, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "-s danger-full-access") || strings.Contains(string(b), "workspace-write") {
		t.Fatalf("the builder was not launched without a sandbox:\n%s", b)
	}
	if !strings.Contains(s.daemon.stdout.String(), "FULL ACCESS builders") {
		t.Errorf("startup does not announce full access:\n%s", s.daemon.stdout.String())
	}
}

// The Scout Ambiguity Funnel end to end through the compiled binary: the scout's
// assumption lands in the ledger and `wolong why`; its question is a second
// open decision; grant_write alone leaves the task parked, ruling the question
// too lets the builder run.
func TestCompiledScoutAmbiguityFunnel(t *testing.T) {
	t.Setenv("FIXTURE_SCOUT_SAY", "ASSUMPTION: DTO fields stay snake_case internally\n"+
		`NEEDS_DECISION: {"question":"Should the public API rename the field?","choices":[{"id":"rename","label":"Rename it"},{"id":"keep","label":"Keep the old name"}],"default":"keep","costOfWaiting":"the task stays parked","evidence":["api/dto.go:12"]}`)
	s := startM5Stack(t)
	s.configure()
	taskID, gate := s.ingest("E2E-FUNNEL", "plain change")

	var ask string
	s.waitFor("the scout's question in the decision inbox", 45*time.Second, func() bool {
		for _, it := range decodePSJSON(t, s.run(s.human("ps", "--json")...)).DecisionInbox {
			if it.TaskID == taskID && strings.Contains(it.Summary, "rename the field") {
				ask = it.DecisionID
				if it.AuthorityTier != "routine" || it.DefaultChoiceID != "keep" || it.EscalationKind != "needs_decision" {
					t.Fatalf("the scout's decision: %+v", it)
				}
			}
		}
		return ask != ""
	})
	why := s.run(s.human("why", taskID)...)
	if !strings.Contains(why, "DTO fields stay snake_case internally") || !strings.Contains(why, "assumption.recorded") {
		t.Fatalf("why does not show the recorded assumption:\n%s", why)
	}
	// the ViewDoc v1 carries it too
	doc := decodePSJSON(t, s.run(s.human("ps", "--json")...))
	if as := doc.Details[taskID].RecordedAssumptions; len(as) != 1 || as[0].Status != "open" || !strings.Contains(as[0].Text, "snake_case") {
		t.Fatalf("recordedAssumptions = %+v", as)
	}

	s.run(s.human("decide", gate, "--choice", "grant_write")...)
	time.Sleep(1500 * time.Millisecond)
	if status, _ := s.row(taskID); status != "parked_needs_decision" {
		t.Fatalf("after grant_write alone the task is %q, want parked_needs_decision", status)
	}
	if _, err := os.Stat(filepath.Join(s.ws, taskID)); err == nil {
		t.Fatal("a builder was provisioned while the question was open")
	}
	s.run(s.human("decide", ask, "--choice", "keep")...)
	s.waitFor("the task to be done", 90*time.Second, func() bool { status, _ := s.row(taskID); return status == "done" })
}

// wolong --help documents the M7 serve flags.
func TestUsageDocumentsTheRunnerFlags(t *testing.T) {
	var out strings.Builder
	usage(&out)
	for _, want := range []string{"--projects-file", "--base-branch", "--full-access-builders", "repoPath", "NO sandbox"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("usage lacks %q", want)
		}
	}
}

// A builder that asks a question parks the task; the human's ruling reaches the
// resumed builder (the fixture keeps asking until its prompt carries the ruling),
// and the task completes. Through the compiled binary.
func TestCompiledBuilderQuestionRulingReachesTheResumedBuilder(t *testing.T) {
	t.Setenv("FIXTURE_BUILD", "ask_until_ruled")
	t.Setenv("FIXTURE_BUILD_SAY", "ASSUMPTION: keep the retry helper\n"+
		`NEEDS_DECISION: {"question":"Should the field be renamed?","choices":[{"id":"rename","label":"Rename it"},{"id":"keep","label":"Keep the name"}],"default":"keep","costOfWaiting":"the task stays parked","evidence":["api/dto.go:12"]}`)
	s := startM5Stack(t)
	s.configure()
	taskID, gate := s.ingest("E2E-BASK", "plain change")
	s.run(s.human("decide", gate, "--choice", "grant_write")...)

	var ask string
	s.waitFor("the builder's question in the decision inbox", 60*time.Second, func() bool {
		for _, it := range decodePSJSON(t, s.run(s.human("ps", "--json")...)).DecisionInbox {
			if it.TaskID == taskID && strings.Contains(it.Summary, "renamed") {
				ask = it.DecisionID
			}
		}
		return ask != ""
	})
	if status, _ := s.row(taskID); status != "parked_needs_decision" {
		t.Fatalf("status = %q", status)
	}
	s.run(s.human("decide", ask, "--choice", "keep")...)
	s.waitFor("the resumed builder to finish the task", 90*time.Second, func() bool { status, _ := s.row(taskID); return status == "done" })
	why := s.run(s.human("why", taskID)...)
	if !strings.Contains(why, "keep the retry helper") {
		t.Errorf("why lacks the builder's recorded assumption:\n%s", why)
	}
}
