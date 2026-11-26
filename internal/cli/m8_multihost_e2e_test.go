package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	viewpkg "github.com/duchoang/wolong/internal/view"
)

// Milestone 8 end to end, through the COMPILED wolong binary: one `wolong serve`
// daemon (it runs no seats of its own) and two `wolong host-runner` processes,
// host_a and host_b, that reach it over HTTP with a host token each. There is no
// in-process shortcut, no real harness and no paid model call: the "harnesses"
// are the compiled fixture CLI of the M5 tests, run as real child processes
// against a real git repository both hosts read.

const (
	m8TokenA = "m8-host-token-of-host-a-0123456789abcdef"
	m8TokenB = "m8-host-token-of-host-b-fedcba9876543210"
	// leakSentinel is put in the environment of a runner process under the name of
	// the credential variable; it must never reach a seat or the verification command.
	m8LeakSentinel = "m8-leak-sentinel-must-not-reach-a-child"
)

// hostProc is one `wolong host-runner` process.
type hostProc struct {
	id     string
	cmd    *exec.Cmd
	stdout *lockedBuffer
	stderr *lockedBuffer
	ws     string
	probe  string
	done   chan struct{}
}

type m8Stack struct {
	t          *testing.T
	bin        string
	fixture    string
	tmp        string
	repo       string
	srcHead    string
	daemon     *daemonProc
	api        string
	tokens     localTokenFile
	hosts      map[string]*hostProc
	transcript *strings.Builder
}

// startM8Stack builds the binaries, makes a real git repository and starts the
// daemon with remote host credentials for host_a and host_b. FIXTURE_* variables
// must be set (t.Setenv) before it is called: the runners inherit them.
func startM8Stack(t *testing.T) *m8Stack {
	t.Helper()
	tmp := t.TempDir()
	s := &m8Stack{t: t, tmp: tmp, hosts: map[string]*hostProc{}, transcript: &strings.Builder{}}
	s.bin = buildWolong(t, tmp)
	s.fixture = buildFixtureHarness(t, tmp)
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

	dbPath := filepath.Join(tmp, "core", "ledger.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	s.daemon = startDaemonWith(t, s.bin, dbPath, freeLocalAddr(t),
		"--workspace-root", filepath.Join(tmp, "core", "workspaces"),
		"--heartbeat-interval", "500ms", "--heartbeat-timeout", "3s", "--host-sweep-interval", "200ms",
		"--host-token", "host_a="+m8TokenA, "--host-token", "host_b="+m8TokenB)
	s.api = s.daemon.api
	s.tokens = readBootstrapTokens(t, dbPath)

	// host_local is the daemon's own host and runs nothing here: it takes no placement.
	s.run(s.human("drain", "host_local")...)
	for _, id := range []string{"host_a", "host_b"} {
		out := s.run(s.human("host", "register", id, "--quota", "4")...)
		if !strings.Contains(out, "registered") || !strings.Contains(out, "partitioned") {
			t.Fatalf("host register %s: %s", id, out)
		}
	}
	return s
}

func (s *m8Stack) human(args ...string) []string {
	return append(append([]string{}, args...), "--api", s.api, "--token", s.tokens.Human.Token)
}

func (s *m8Stack) run(args ...string) string {
	s.t.Helper()
	return mustRunCLI(s.t, s.transcript, s.bin, args...)
}

func (s *m8Stack) tryRun(args ...string) (int, string, string) {
	s.t.Helper()
	return runCLI(s.t, s.bin, args...)
}

// startHost starts `wolong host-runner` for id. tokenInEnv hands the credential
// over in WOLONG_HOST_TOKEN instead of --host-token; otherwise WOLONG_HOST_TOKEN
// carries a sentinel that must reach no child. codex says whether the host also
// has the writable (builder) harness: host_b normally has only the read-only one.
func (s *m8Stack) startHost(id, token string, tokenInEnv, codex bool, verifyCmd string) *hostProc {
	s.t.Helper()
	h := &hostProc{id: id, ws: filepath.Join(s.tmp, "ws-"+id), probe: filepath.Join(s.tmp, "probe-"+id), stdout: &lockedBuffer{}, stderr: &lockedBuffer{}, done: make(chan struct{})}
	args := []string{"host-runner", "--api", s.api, "--host-id", id,
		"--repo", s.repo, "--verify-cmd", verifyCmd, "--workspace-root", h.ws,
		"--runner-interval", "100ms", "--heartbeat-interval", "200ms", "--claude-bin", s.fixture}
	if codex {
		args = append(args, "--codex-bin", s.fixture)
	}
	env := append(os.Environ(), "FIXTURE_PROBE="+h.probe)
	if tokenInEnv {
		env = append(env, "WOLONG_HOST_TOKEN="+token)
	} else {
		args = append(args, "--host-token", token)
		env = append(env, "WOLONG_HOST_TOKEN="+m8LeakSentinel)
	}
	h.cmd = exec.Command(s.bin, args...)
	h.cmd.Env = env
	h.cmd.Stdout, h.cmd.Stderr = h.stdout, h.stderr
	if err := h.cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	go func() { _ = h.cmd.Wait(); close(h.done) }()
	s.hosts[id] = h
	s.t.Cleanup(func() { s.stopHost(h, false) })
	return h
}

// stopHost ends a host-runner with SIGTERM (it stops every seat it started). With
// kill it is SIGKILL, as for a machine that died.
func (s *m8Stack) stopHost(h *hostProc, kill bool) {
	select {
	case <-h.done:
		return
	default:
	}
	_ = h.cmd.Process.Signal(syscall.SIGCONT)
	sig := syscall.SIGTERM
	if kill {
		sig = syscall.SIGKILL
	}
	_ = h.cmd.Process.Signal(sig)
	select {
	case <-h.done:
	case <-time.After(15 * time.Second):
		_ = h.cmd.Process.Kill()
		<-h.done
	}
}

func (s *m8Stack) waitFor(what string, timeout time.Duration, fn func() bool) {
	s.t.Helper()
	deadline := time.Now().Add(timeout)
	for !fn() {
		if time.Now().After(deadline) {
			var b strings.Builder
			for id, h := range s.hosts {
				fmt.Fprintf(&b, "--- %s stdout:\n%s--- %s stderr:\n%s", id, h.stdout.String(), id, h.stderr.String())
			}
			s.t.Fatalf("timed out waiting for %s\ndaemon stdout:\n%s\ndaemon stderr:\n%s\n%s\ntranscript:\n%s", what, s.daemon.stdout.String(), s.daemon.stderr.String(), b.String(), s.transcript.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (s *m8Stack) view() viewpkg.Doc {
	s.t.Helper()
	code, out, errOut := s.tryRun(s.human("ps", "--json")...)
	if code != 0 {
		s.t.Fatalf("ps --json: exit %d: %s", code, errOut)
	}
	return decodePSJSON(s.t, out)
}

func (s *m8Stack) host(id string) (viewpkg.Host, bool) {
	for _, h := range s.view().Hosts {
		if h.HostID == id {
			return h, true
		}
	}
	return viewpkg.Host{}, false
}

func (s *m8Stack) row(taskID string) viewpkg.Row {
	s.t.Helper()
	row, ok := findTaskRow(s.view(), taskID)
	if !ok {
		s.t.Fatalf("ps --json lacks %s", taskID)
	}
	return row
}

func (s *m8Stack) tail(target string) string {
	s.t.Helper()
	code, out, errOut := s.tryRun(s.human("tail", target)...)
	if code != 0 {
		s.t.Fatalf("tail %s: exit %d: %s", target, code, errOut)
	}
	return out
}

func (s *m8Stack) configure() {
	s.t.Helper()
	s.run(s.human("config", "put", "routing", "--expected-rev", "0",
		"--json", `{"routes":[{"role":"scout","driverId":"claude-code"},{"role":"builder","driverId":"codex"},{"role":"verifier","driverId":"claude-code"}]}`,
		"--reason", "m8 e2e routing")...)
	s.run(s.human("config", "put", "policy", "--expected-rev", "0",
		"--json", `{"hostQuotas":[],"blastRadiusRules":[{"ruleId":"danger-zone","pathGlobs":["danger*"],"evidenceFloor":"builder_verifier"}]}`,
		"--reason", "m8 e2e blast radius")...)
}

// openTask ingests a work request and returns the task and its start-gate decision.
func (s *m8Stack) openTask(ref, title string) (taskID, decisionID string) {
	s.t.Helper()
	out := s.run("ingest-signal", "--ref", ref, "--title", title, "--body", "implement it", "--kind", "work_requested",
		"--connection", localConnectionID, "--source-event-id", "m8-"+ref, "--api", s.api, "--token", s.tokens.Connector.Token)
	return outputValue(s.t, out, "taskId"), outputValue(s.t, out, "decisionId")
}

// waitIdle waits until no host holds a seat slot: the scout's slot is released
// only after it recorded its findings, and Core homes a write task on the
// least-used host, so granting write before that could home it on a host that
// has no writable harness.
func (s *m8Stack) waitIdle() {
	s.t.Helper()
	s.waitFor("every seat slot to be released", 30*time.Second, func() bool {
		for _, h := range s.view().Hosts {
			if h.QuotaUsed != 0 {
				return false
			}
		}
		return true
	})
}

// waitOnline waits until Core lists the host as online with exactly these harnesses.
func (s *m8Stack) waitOnline(id string, harnesses ...string) {
	s.t.Helper()
	s.waitFor("host "+id+" to be online", 30*time.Second, func() bool {
		h, ok := s.host(id)
		return ok && h.Status == "online" && strings.Join(h.Harnesses, ",") == strings.Join(harnesses, ",")
	})
}

// hostCall is one request with a host credential to the host surface; it returns
// the status and the {error:{kind,code}} it carried.
func (s *m8Stack) hostCall(token, method, path string, body any) (int, contract.CoreError) {
	s.t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			s.t.Fatal(err)
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, s.api+path, rdr)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var env contract.ErrorEnvelope
	_ = json.Unmarshal(raw, &env)
	return resp.StatusCode, env.Error
}

func probeOf(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// TestCompiledTwoHostOffload: a write task is built on its home host, host_a;
// the independent verifier is placed on host_b, which reads exactly the commit it
// was pinned to over the host API and records its verdict there; the task
// completes; and ps, why, tail and doctor show both hosts as they are.
func TestCompiledTwoHostOffload(t *testing.T) {
	s := startM8Stack(t)
	// the verification command fails if a control-plane variable reaches it
	verify := "ls *.txt && ! env | grep -q '^WOLONG_'"
	s.startHost("host_a", m8TokenA, false, true, verify)
	s.startHost("host_b", m8TokenB, true, false, verify)
	s.waitOnline("host_a", "claude-code", "codex")
	s.waitOnline("host_b", "claude-code")
	s.configure()

	taskID, gate := s.openTask("M8-E2E-1", "danger zone change")
	s.waitFor("the scout's tail", 30*time.Second, func() bool {
		_, out, _ := s.tryRun(s.human("tail", taskID+"/scout")...)
		return strings.Contains(out, "scout: the work belongs in a new file")
	})
	s.waitIdle()
	if out := s.run(s.human("decide", gate, "--choice", "grant_write")...); !strings.Contains(out, "closed as grant_write") {
		t.Fatalf("decide: %s", out)
	}
	s.waitFor("the task to be done", 90*time.Second, func() bool { return s.row(taskID).Status == "done" })

	// (a) the builder ran on the home host and nowhere else
	row := s.row(taskID)
	if row.HomeHostID != "host_a" {
		t.Fatalf("home host = %q, want host_a", row.HomeHostID)
	}
	wtA := filepath.Join(s.hosts["host_a"].ws, taskID)
	if got := gitIn(t, wtA, "rev-parse", "--abbrev-ref", "HEAD"); got != "wolong/"+taskID {
		t.Fatalf("host_a worktree branch = %q", got)
	}
	if _, err := os.Stat(filepath.Join(s.hosts["host_b"].ws, taskID)); err == nil {
		t.Fatal("host_b has a task worktree: it must never hold write authority")
	}
	commit := gitIn(t, wtA, "rev-parse", "HEAD")
	if got := gitIn(t, s.repo, "rev-parse", "HEAD"); got != s.srcHead {
		t.Fatalf("source HEAD moved %s -> %s", s.srcHead, got)
	}

	// ... the verifier was placed on host_b and read exactly that commit there
	whyOut := s.run(s.human("why", taskID)...)
	if !strings.Contains(whyOut, "dispatched to host host_b at snapshot "+commit) {
		t.Fatalf("why does not show the verifier placed on host_b at %s:\n%s", commit, whyOut)
	}
	if strings.Contains(whyOut, "dispatched to host host_a at snapshot "+commit) {
		t.Fatalf("the verifier was placed on the home host:\n%s", whyOut)
	}
	var verifierProbe []string
	for _, l := range probeOf(t, s.hosts["host_b"].probe) {
		if strings.Contains(l, "head="+commit) {
			verifierProbe = append(verifierProbe, l)
		}
	}
	if len(verifierProbe) != 1 {
		t.Fatalf("host_b ran %d seats at the pinned commit %s: %v", len(verifierProbe), commit, probeOf(t, s.hosts["host_b"].probe))
	}
	wsB, err := filepath.EvalSymlinks(s.hosts["host_b"].ws) // the seat reports its real working directory
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(verifierProbe[0], "cwd="+filepath.Join(wsB, "_snapshots")+string(filepath.Separator)) ||
		!strings.Contains(verifierProbe[0], "danger.txt") {
		t.Fatalf("the verifier did not run in a snapshot checkout with the builder's file: %s", verifierProbe[0])
	}
	// (d) no control-plane credential reached a seat or the verification command (which gated the task)
	for id, h := range s.hosts {
		for _, l := range probeOf(t, h.probe) {
			if !strings.HasSuffix(l, "wolong_env=") {
				t.Fatalf("%s: a seat saw control-plane variables: %s", id, l)
			}
		}
	}
	if left, _ := os.ReadDir(filepath.Join(s.hosts["host_b"].ws, "_snapshots")); len(left) != 0 {
		t.Fatalf("snapshot checkouts outlived their seats: %v", left)
	}
	verifierTail := s.tail(taskID + "/verifier-1")
	if !strings.Contains(verifierTail, "reviewer: read the diff") || !strings.Contains(verifierTail, "clean") {
		t.Fatalf("the verifier's tail (written by host_b):\n%s", verifierTail)
	}
	for _, want := range []string{"task.facts_recorded", "seat.dispatched", "seat.review_recorded", "task.completed"} {
		if !strings.Contains(whyOut, want) {
			t.Errorf("why lacks %q:\n%s", want, whyOut)
		}
	}

	// (c) ps, doctor reflect both hosts
	psOut := s.run(s.human("ps")...)
	docOut := s.run(s.human("doctor")...)
	for _, want := range []string{"host_a", "host_b", "online"} {
		if !strings.Contains(psOut, want) {
			t.Errorf("ps lacks %q:\n%s", want, psOut)
		}
	}
	if !strings.Contains(psOut, "claude-code,codex") {
		t.Errorf("ps does not show host_a's advertised harnesses:\n%s", psOut)
	}
	for _, want := range []string{"host host_a: status=online", "host host_b: status=online", "doctor: ok"} {
		if !strings.Contains(docOut, want) {
			t.Errorf("doctor lacks %q:\n%s", want, docOut)
		}
	}
	hb, _ := s.host("host_b")
	if hb.QuotaLimit != 4 || hb.QuotaUsed != 0 || strings.Join(hb.Harnesses, ",") != "claude-code" {
		t.Errorf("host_b in the view: %+v", hb)
	}

	// credentials stay separate: host_b's token speaks for host_b only
	if status, e := s.hostCall(m8TokenB, http.MethodGet, "/v1/hosts/host_a/runnable", nil); status != http.StatusForbidden || e.Code != "host_not_bound" {
		t.Errorf("host_b's token on host_a's path: %d %+v", status, e)
	}
	if status, e := s.hostCall(s.tokens.Human.Token, http.MethodGet, "/v1/hosts/host_a/runnable", nil); status != http.StatusForbidden || e.Code != "wrong_credential_type" {
		t.Errorf("the Operator token on the host surface: %d %+v", status, e)
	}

	t.Logf("=== wolong ps (verbatim) ===\n%s", psOut)
	t.Logf("=== wolong doctor (verbatim) ===\n%s", docOut)
	t.Logf("=== wolong tail %s/verifier-1 (written by host_b) ===\n%s", taskID, verifierTail)
	t.Logf("=== wolong why %s (verbatim) ===\n%s", taskID, whyOut)
}

// TestCompiledPartitionFreezesWritesWithoutStealing: host_a stops heartbeating
// (the process is suspended: a network partition, a hung machine) while its
// builder is mid-task. Core freezes the task fail-closed; host_b, which is online
// and could even run the builder, is never given the write lease and its token is
// refused every write; when host_a comes back the task is restored.
func TestCompiledPartitionFreezesWritesWithoutStealing(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pids")
	t.Setenv("FIXTURE_BUILD", "hang")
	t.Setenv("FIXTURE_PIDFILE", pidFile)
	s := startM8Stack(t)
	t.Cleanup(func() { // the hanging builder and its grandchild outlive a killed runner
		if b, err := os.ReadFile(pidFile); err == nil {
			for _, f := range strings.Fields(string(b)) {
				if pid, err := strconv.Atoi(f); err == nil && pid > 0 {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
	})
	s.startHost("host_a", m8TokenA, false, true, "ls *.txt")
	s.startHost("host_b", m8TokenB, true, true, "ls *.txt") // fully capable: nothing but the lease stops it building
	s.waitOnline("host_a", "claude-code", "codex")
	s.waitOnline("host_b", "claude-code", "codex")
	s.configure()

	taskID, gate := s.openTask("M8-E2E-2", "plain change")
	s.waitFor("the scout's tail", 30*time.Second, func() bool {
		_, out, _ := s.tryRun(s.human("tail", taskID+"/scout")...)
		return strings.Contains(out, "scout: the work belongs in a new file")
	})
	s.waitIdle()
	s.run(s.human("decide", gate, "--choice", "grant_write")...)
	s.waitFor("the builder seat to be running on host_a", 45*time.Second, func() bool {
		b, err := os.ReadFile(pidFile)
		return err == nil && len(strings.Fields(string(b))) == 2
	})
	row := s.row(taskID)
	if row.HomeHostID != "host_a" || row.Status != "active" {
		t.Fatalf("before the partition: %+v", row)
	}

	// host_a goes silent
	a := s.hosts["host_a"]
	if err := a.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	s.waitFor("host_a to be partitioned and its task frozen", 30*time.Second, func() bool {
		h, _ := s.host("host_a")
		return h.Status == "partitioned" && s.row(taskID).Status == "frozen_partition"
	})

	// fail closed, and nobody took the lease: it stays host_a's at the same epoch
	frozen := s.row(taskID)
	if frozen.HomeHostID != "host_a" || frozen.LeaseEpoch != row.LeaseEpoch || frozen.StopState != nil {
		t.Fatalf("the frozen task: %+v (before: %+v)", frozen, row)
	}
	if status, e := s.hostCall(m8TokenA, http.MethodPost, "/v1/hosts/host_a/facts", contract.CompletionFactsRequest{
		TaskID: taskID, LeaseEpoch: row.LeaseEpoch, Facts: contract.CompletionFacts{CommitSHA: strings.Repeat("a", 40), ChangedPaths: []string{"plain.txt"}, VerifyCmd: "true"}}); status != http.StatusConflict || e.Code != "fence_frozen_partition" {
		t.Errorf("a write from the partitioned home host: %d %+v, want 409 fence_frozen_partition", status, e)
	}
	for _, c := range []struct {
		path string
		body any
	}{
		{"/v1/hosts/host_b/complete", contract.CompleteTaskRequest{TaskID: taskID, LeaseEpoch: row.LeaseEpoch}},
		{"/v1/hosts/host_b/facts", contract.CompletionFactsRequest{TaskID: taskID, LeaseEpoch: row.LeaseEpoch, Facts: contract.CompletionFacts{CommitSHA: strings.Repeat("b", 40), ChangedPaths: []string{"plain.txt"}, VerifyCmd: "true"}}},
		{"/v1/hosts/host_b/lead/acquire", contract.LeadAcquireRequest{TaskID: taskID, LeaseEpoch: row.LeaseEpoch}},
	} {
		if status, e := s.hostCall(m8TokenB, http.MethodPost, c.path, c.body); status < 400 || e.Code != "fence_wrong_host" {
			t.Errorf("host_b on %s: %d %+v, want a fence_wrong_host refusal", c.path, status, e)
		}
	}
	// give host_b's runner many polls and Core's sweeps many passes to prove they stay put
	time.Sleep(3 * time.Second)
	still := s.row(taskID)
	if still.Status != "frozen_partition" || still.HomeHostID != "host_a" || still.LeaseEpoch != row.LeaseEpoch {
		t.Fatalf("after host_b had time to steal it: %+v", still)
	}
	if _, err := os.Stat(filepath.Join(s.hosts["host_b"].ws, taskID)); err == nil {
		t.Fatal("host_b provisioned a worktree for the task: it took over the write seat")
	}
	whyFrozen := s.run(s.human("why", taskID)...)
	for _, want := range []string{"task.frozen_partition", "Host host_a unreachable"} {
		if !strings.Contains(whyFrozen, want) {
			t.Errorf("why lacks %q:\n%s", want, whyFrozen)
		}
	}
	if strings.Contains(whyFrozen, "host host_b (lease epoch") {
		t.Errorf("why shows a placement on host_b:\n%s", whyFrozen)
	}
	hb, _ := s.host("host_b")
	if hb.Status != "online" || hb.QuotaUsed != 0 {
		t.Errorf("host_b: %+v", hb)
	}
	code, docOut, _ := s.tryRun(s.human("doctor")...)
	for _, want := range []string{"host host_a: status=partitioned", "host host_b: status=online", "frozen_partition on host host_a", "degraded"} {
		if !strings.Contains(docOut, want) {
			t.Errorf("doctor lacks %q:\n%s", want, docOut)
		}
	}
	if code != 1 {
		t.Errorf("doctor exit %d on a partitioned host, want 1", code)
	}
	psOut := s.run(s.human("ps")...)
	if !strings.Contains(psOut, "partitioned") || !strings.Contains(psOut, "frozen_partition") {
		t.Errorf("ps does not show the partition:\n%s", psOut)
	}

	// host_a reconnects with the lease it holds: the task is restored, still its own
	if err := a.cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	s.waitFor("host_a to reconnect and its task to be restored", 30*time.Second, func() bool {
		h, _ := s.host("host_a")
		return h.Status == "online" && s.row(taskID).Status != "frozen_partition"
	})
	back := s.row(taskID)
	if back.HomeHostID != "host_a" || back.LeaseEpoch != row.LeaseEpoch {
		t.Fatalf("after the reconnect: %+v", back)
	}
	whyBack := s.run(s.human("why", taskID)...)
	for _, want := range []string{"task.unfrozen", "Host host_a reconnected with matching epoch", "task.complete.denied", "host host_b is not the home host"} {
		if !strings.Contains(whyBack, want) {
			t.Errorf("why lacks %q after the reconnect:\n%s", want, whyBack)
		}
	}
	t.Logf("=== wolong doctor during the partition (verbatim, exit %d) ===\n%s", code, docOut)
	t.Logf("=== wolong ps during the partition (verbatim) ===\n%s", psOut)
	t.Logf("=== wolong why %s after the reconnect (verbatim) ===\n%s", taskID, whyBack)
}

// A host-runner whose credential Core refuses says so and exits; one started
// without a host credential never runs, and the Operator token is not one.
func TestCompiledHostRunnerCredentialHandling(t *testing.T) {
	s := startM8Stack(t)
	base := []string{"host-runner", "--api", s.api, "--host-id", "host_a", "--repo", s.repo, "--verify-cmd", "true", "--workspace-root", filepath.Join(s.tmp, "ws"), "--claude-bin", s.fixture}
	run := func(env []string, extra ...string) (int, string) {
		t.Helper()
		cmd := exec.Command(s.bin, append(append([]string{}, base...), extra...)...)
		cmd.Env = append(os.Environ(), env...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		done := make(chan error, 1)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if ee, ok := err.(*exec.ExitError); ok {
				return ee.ExitCode(), stderr.String()
			}
			return 0, stderr.String()
		case <-time.After(20 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			t.Fatalf("host-runner kept running: %s", stderr.String())
		}
		return -1, ""
	}
	if code, out := run([]string{"WOLONG_HOST_TOKEN="}); code != 2 || !strings.Contains(out, "requires a host credential") {
		t.Errorf("no credential: exit %d: %s", code, out)
	}
	if code, out := run([]string{"WOLONG_HOST_TOKEN=", "WOLONG_TOKEN=" + s.tokens.Human.Token}); code != 2 || !strings.Contains(out, "requires a host credential") {
		t.Errorf("WOLONG_TOKEN taken for a host credential: exit %d: %s", code, out)
	}
	for name, tc := range map[string]struct {
		token string
		want  string
	}{
		"an unknown token":                 {"no-such-host-credential", "invalid_token"},
		"another host's token":             {m8TokenB, "host_not_bound"},
		"the Operator token":               {s.tokens.Human.Token, "wrong_credential_type"},
		"the connector token":              {s.tokens.Connector.Token, "wrong_credential_type"},
		"the local host token of the file": {s.tokens.Host.Token, "host_not_bound"},
	} {
		code, out := run([]string{"WOLONG_HOST_TOKEN=" + tc.token})
		if code != 1 || !strings.Contains(out, "Core refused the host credential") || !strings.Contains(out, tc.want) {
			t.Errorf("%s: exit %d: %s", name, code, out)
		}
	}
	// --token is the Operator's flag, not a host runner's
	cmd := exec.Command(s.bin, append([]string{"--token", s.tokens.Human.Token}, base...)...)
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 2 || !strings.Contains(string(out), "not --token") {
		t.Errorf("--token on host-runner: %v: %s", err, out)
	}
}
