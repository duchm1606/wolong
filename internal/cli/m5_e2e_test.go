package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Milestone 5 end to end, through the COMPILED wolong binary: no in-process
// shortcut, no real harness binary and no paid model call. The "harnesses" are a
// compiled fixture CLI that answers to the argv shapes of the live codex-shaped
// (writable builder) and claude-shaped (read-only) drivers, run as real child
// processes against a real temporary git repository.

func buildFixtureHarness(t *testing.T, dir string) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	bin := filepath.Join(dir, "fixtureharness")
	cmd := exec.Command(goTool(), "build", "-o", bin, "./internal/runner/testdata/fixtureharness")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build fixtureharness: %v\n%s", err, out)
	}
	return bin
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@localhost")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

type m5Stack struct {
	t          *testing.T
	bin        string
	repo       string
	ws         string
	dbPath     string
	api        string
	tokens     localTokenFile
	daemon     *daemonProc
	srcHead    string
	transcript *strings.Builder
}

// startM5Stack builds the binaries, makes a real git repo and starts a daemon
// with the runner on and both fixture-backed live drivers registered. Any
// FIXTURE_* variables must be set (t.Setenv) before calling it: the daemon
// inherits them and so do the seats it launches.
func startM5Stack(t *testing.T, extra ...string) *m5Stack {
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
	s.srcHead = gitIn(t, s.repo, "rev-parse", "HEAD")
	s.ws = filepath.Join(tmp, "workspaces")
	s.dbPath = filepath.Join(tmp, "ledger.db")
	listen := freeLocalAddr(t)
	args := append([]string{
		"--claude-bin", fixture, "--codex-bin", fixture,
		"--repo", s.repo, "--verify-cmd", "ls *.txt", "--runner-interval", "100ms",
		"--workspace-root", s.ws, "--heartbeat-interval", "200ms", "--host-sweep-interval", "200ms",
	}, extra...)
	s.daemon = startDaemonWith(t, s.bin, s.dbPath, listen, args...)
	s.api = s.daemon.api
	s.tokens = readBootstrapTokens(t, s.dbPath)
	return s
}

func (s *m5Stack) human(args ...string) []string {
	return append(append([]string{}, args...), "--api", s.api, "--token", s.tokens.Human.Token)
}

func (s *m5Stack) run(args ...string) string {
	s.t.Helper()
	return mustRunCLI(s.t, s.transcript, s.bin, args...)
}

func (s *m5Stack) tryRun(args ...string) (int, string, string) {
	s.t.Helper()
	return runCLI(s.t, s.bin, args...)
}

// configure sets the routing table and the blast-radius policy.
func (s *m5Stack) configure() {
	s.t.Helper()
	s.run(s.human("config", "put", "routing", "--expected-rev", "0",
		"--json", `{"routes":[{"role":"scout","driverId":"claude-code"},{"role":"builder","driverId":"codex"},{"role":"verifier","driverId":"claude-code"}]}`,
		"--reason", "m5 e2e routing")...)
	s.run(s.human("config", "put", "policy", "--expected-rev", "0",
		"--json", `{"hostQuotas":[],"blastRadiusRules":[{"ruleId":"danger-zone","pathGlobs":["danger*"],"evidenceFloor":"builder_verifier"}]}`,
		"--reason", "m5 e2e blast radius")...)
}

// ingest opens a task through the connector credential and returns its ids.
func (s *m5Stack) ingest(ref, title string) (taskID, decisionID string) {
	s.t.Helper()
	out := s.run("ingest-signal", "--ref", ref, "--title", title, "--body", "implement it", "--kind", "work_requested",
		"--connection", localConnectionID, "--source-event-id", "m5-"+ref, "--api", s.api, "--token", s.tokens.Connector.Token)
	return outputValue(s.t, out, "taskId"), outputValue(s.t, out, "decisionId")
}

// waitFor polls fn until it returns true.
func (s *m5Stack) waitFor(what string, timeout time.Duration, fn func() bool) {
	s.t.Helper()
	deadline := time.Now().Add(timeout)
	for !fn() {
		if time.Now().After(deadline) {
			s.t.Fatalf("timed out waiting for %s\ndaemon stdout:\n%s\ndaemon stderr:\n%s\ntranscript:\n%s", what, s.daemon.stdout.String(), s.daemon.stderr.String(), s.transcript.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// tail is `wolong tail <task>[/<seat>]`: the curated tail of one seat.
func (s *m5Stack) tail(target string) string {
	s.t.Helper()
	code, out, errOut := s.tryRun(s.human("tail", target)...)
	if code != 0 {
		s.t.Fatalf("tail: exit %d: %s", code, errOut)
	}
	return out
}

func (s *m5Stack) row(taskID string) (status string, stopState string) {
	s.t.Helper()
	code, out, errOut := s.tryRun(s.human("ps", "--json")...)
	if code != 0 {
		s.t.Fatalf("ps --json: exit %d: %s", code, errOut)
	}
	row, ok := findTaskRow(decodePSJSON(s.t, out), taskID)
	if !ok {
		s.t.Fatalf("ps --json lacks %s", taskID)
	}
	if row.StopState != nil {
		stopState = *row.StopState
	}
	return row.Status, stopState
}

func pidAlive(pid int) bool { return pid > 0 && syscall.Kill(pid, 0) == nil }

// TestCompiledRunnerAutonomousLoop is the Milestone 5 pilot loop, driven only
// through the CLI: ingest-signal -> read-only scout -> decide grant_write ->
// the builder commits in <workspace>/<task> (the source checkout untouched) ->
// the blast-radius rule demands an independent read-only verifier on a distinct
// harness -> the verified commit plus a clean verdict complete the task, and
// tail / ps / why show the whole life of it.
func TestCompiledRunnerAutonomousLoop(t *testing.T) {
	s := startM5Stack(t)
	s.configure()

	taskID, decisionID := s.ingest("E2E-1", "danger zone change")
	if decisionID == "" {
		t.Fatal("no start-gate decision was opened")
	}

	// 1. the read-only scout looks at the task while the start gate is open
	s.waitFor("the scout's curated activity in the tail", 30*time.Second, func() bool {
		_, out, _ := s.tryRun(s.human("tail", taskID+"/scout")...) // the seat does not exist until the scout is dispatched
		return strings.Contains(out, "scout: the work belongs in a new file")
	})
	if status, _ := s.row(taskID); status != "parked_needs_decision" {
		t.Fatalf("task is %q while the start gate is open", status)
	}
	if got := gitIn(t, s.repo, "rev-parse", "HEAD"); got != s.srcHead {
		t.Fatalf("the scout moved the source HEAD")
	}

	// 2. the human grants write authority
	closeOut := s.run(s.human("decide", decisionID, "--choice", "grant_write")...)
	if !strings.Contains(closeOut, "closed as grant_write") {
		t.Fatalf("decide: %s", closeOut)
	}

	// 3. the loop runs to completion by itself
	s.waitFor("the task to be done", 90*time.Second, func() bool {
		status, _ := s.row(taskID)
		return status == "done"
	})

	// the builder worked in <workspace-root>/<task> on wolong/<task>; the source checkout is untouched
	wt := filepath.Join(s.ws, taskID)
	if got := gitIn(t, wt, "rev-parse", "--abbrev-ref", "HEAD"); got != "wolong/"+taskID {
		t.Fatalf("worktree branch = %q", got)
	}
	if _, err := os.Stat(filepath.Join(wt, "danger.txt")); err != nil {
		t.Fatalf("the builder's change is not in its worktree: %v", err)
	}
	if got := gitIn(t, s.repo, "rev-parse", "HEAD"); got != s.srcHead {
		t.Fatalf("source HEAD moved %s -> %s", s.srcHead, got)
	}
	if st := gitIn(t, s.repo, "status", "--porcelain"); st != "" {
		t.Fatalf("source checkout is dirty:\n%s", st)
	}
	if _, err := os.Stat(filepath.Join(s.repo, "danger.txt")); err == nil {
		t.Fatal("the builder's file reached the source checkout")
	}
	if got := gitIn(t, s.repo, "branch", "--list", "wolong/"+taskID); !strings.Contains(got, "wolong/"+taskID) {
		t.Fatalf("source repo lacks branch wolong/%s: %q", taskID, got)
	}
	if got := gitIn(t, wt, "log", "--format=%s", s.srcHead+"..HEAD"); !strings.Contains(got, "fixture commit: danger.txt") {
		t.Fatalf("builder commit missing: %q", got)
	}

	psOut := s.run(s.human("ps")...)
	scoutTail, leadTail, verifierTail := s.tail(taskID+"/scout"), s.tail(taskID), s.tail(taskID+"/verifier-1")
	whyOut := s.run(s.human("why", taskID)...)
	psJSON := s.run(s.human("ps", "--json")...)
	row, _ := findTaskRow(decodePSJSON(t, psJSON), taskID)
	if row.Status != "done" || row.TopologyShape != "builder_verifier" || row.EvidenceFloorStatus != "satisfied" {
		t.Fatalf("task row: %+v", row)
	}
	for _, want := range []string{taskID, "done"} {
		if !strings.Contains(psOut, want) {
			t.Errorf("ps lacks %q:\n%s", want, psOut)
		}
	}
	for tail, want := range map[string]string{
		scoutTail:    "scout: looked at the repository",
		leadTail:     "builder: committed danger.txt",
		verifierTail: "reviewer: read the diff",
	} {
		if !strings.Contains(tail, want) {
			t.Errorf("a seat's tail lacks %q:\n%s", want, tail)
		}
	}
	if !strings.Contains(verifierTail, "VERDICT: CLEAN") && !strings.Contains(verifierTail, "clean") {
		t.Errorf("the verifier's tail has no verdict:\n%s", verifierTail)
	}
	for _, want := range []string{"task.placed", "task.facts_recorded", "seat.review_recorded", "task.completed"} {
		if !strings.Contains(whyOut, want) {
			t.Errorf("why lacks %q:\n%s", want, whyOut)
		}
	}

	t.Logf("=== wolong ps (verbatim) ===\n%s", psOut)
	t.Logf("=== wolong tail %s/scout (verbatim) ===\n%s", taskID, scoutTail)
	t.Logf("=== wolong tail %s (the lead seat, verbatim) ===\n%s", taskID, leadTail)
	t.Logf("=== wolong tail %s/verifier-1 (verbatim) ===\n%s", taskID, verifierTail)
	t.Logf("=== wolong why %s (verbatim) ===\n%s", taskID, whyOut)
}

// TestCompiledStopKillsALiveSeatProcessTree: `wolong stop` on a task whose
// builder is mid-run kills the seat's whole process tree (the grandchild it
// spawned included) and the host confirms host_confirmed_stopped.
func TestCompiledStopKillsALiveSeatProcessTree(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pids")
	t.Setenv("FIXTURE_BUILD", "hang")
	t.Setenv("FIXTURE_PIDFILE", pidFile)
	s := startM5Stack(t)
	s.configure()
	taskID, decisionID := s.ingest("E2E-STOP", "plain change")
	s.run(s.human("decide", decisionID, "--choice", "grant_write")...)

	var seatPID, childPID int
	s.waitFor("the builder seat to be running", 45*time.Second, func() bool {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		f := strings.Fields(string(b))
		if len(f) != 2 {
			return false
		}
		seatPID, _ = strconv.Atoi(f[0])
		childPID, _ = strconv.Atoi(f[1])
		return true
	})
	if !pidAlive(seatPID) || !pidAlive(childPID) {
		t.Fatalf("seat %d / child %d not alive before the stop", seatPID, childPID)
	}

	stopOut := s.run(s.human("stop", taskID)...)
	t.Logf("wolong stop: %s", stopOut)

	s.waitFor("host_confirmed_stopped", 45*time.Second, func() bool {
		_, stop := s.row(taskID)
		return stop == "host_confirmed_stopped"
	})
	for _, pid := range []int{seatPID, childPID} {
		if pidAlive(pid) {
			t.Fatalf("process %d survived `wolong stop`", pid)
		}
	}
	whyOut := s.run(s.human("why", taskID)...)
	if !strings.Contains(whyOut, "task.host_confirmed_stopped") {
		t.Fatalf("why lacks the confirmation:\n%s", whyOut)
	}
	t.Logf("=== wolong why %s after stop (verbatim) ===\n%s", taskID, whyOut)
}

// TestCompiledDaemonShutdownKillsLiveSeats: stopping the daemon (SIGTERM) tears
// down the seats it launched; no seat process outlives wolong serve.
func TestCompiledDaemonShutdownKillsLiveSeats(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pids")
	t.Setenv("FIXTURE_BUILD", "hang")
	t.Setenv("FIXTURE_PIDFILE", pidFile)
	s := startM5Stack(t)
	s.configure()
	_, gate := s.ingest("E2E-SHUTDOWN", "plain change")
	s.run(s.human("decide", gate, "--choice", "grant_write")...)
	var seatPID, childPID int
	s.waitFor("the builder seat to be running", 45*time.Second, func() bool {
		b, err := os.ReadFile(pidFile)
		f := strings.Fields(string(b))
		if err != nil || len(f) != 2 {
			return false
		}
		seatPID, _ = strconv.Atoi(f[0])
		childPID, _ = strconv.Atoi(f[1])
		return true
	})
	s.daemon.stop(t)
	for _, pid := range []int{seatPID, childPID} {
		s.waitFor(fmt.Sprintf("process %d to be gone after the daemon stopped", pid), 10*time.Second, func() bool { return !pidAlive(pid) })
	}
}
