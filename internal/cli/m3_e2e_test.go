package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/claude"
	"github.com/duchoang/wolong/internal/harness/codex"
	"github.com/duchoang/wolong/internal/store"
	viewpkg "github.com/duchoang/wolong/internal/view"
)

// hostAgent is the test-side stand-in for a host agent: it speaks the host API
// with the host token from the token file, over real HTTP, and can go silent.
// No fake-agent CLI subcommand ships; this lives in the test only.
type hostAgent struct {
	t      *testing.T
	api    string
	token  string
	hostID string
	stopCh chan struct{}
	wg     sync.WaitGroup
	once   sync.Once
}

func newHostAgent(t *testing.T, api, token, hostID string) *hostAgent {
	return &hostAgent{t: t, api: api, token: token, hostID: hostID, stopCh: make(chan struct{})}
}

func (h *hostAgent) post(path string, body any) (int, []byte) {
	h.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		h.t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, h.api+path, bytes.NewReader(raw))
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func (h *hostAgent) heartbeat(held ...contract.HeldLease) contract.HostHeartbeatAck {
	h.t.Helper()
	status, raw := h.post("/v1/hosts/"+h.hostID+"/heartbeat", contract.HostHeartbeat{HeldLeases: held})
	if status != http.StatusOK {
		h.t.Fatalf("heartbeat %d %s", status, raw)
	}
	var ack contract.HostHeartbeatAck
	if err := json.Unmarshal(raw, &ack); err != nil {
		h.t.Fatal(err)
	}
	return ack
}

// beat heartbeats every 200ms until silence() is called.
func (h *hostAgent) beat() {
	h.heartbeat()
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-h.stopCh:
				return
			case <-tick.C:
				req, _ := http.NewRequest(http.MethodPost, h.api+"/v1/hosts/"+h.hostID+"/heartbeat", strings.NewReader("{}"))
				req.Header.Set("Authorization", "Bearer "+h.token)
				if resp, err := http.DefaultClient.Do(req); err == nil {
					io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				}
			}
		}
	}()
}

// silence stops the heartbeats and waits until none is in flight.
func (h *hostAgent) silence() {
	h.once.Do(func() { close(h.stopCh) })
	h.wg.Wait()
}

// registerSecondHost adds host_b to the ledger from the test process (WAL +
// busy timeout make a second connection safe). No CLI command registers hosts:
// this is only test setup for a healthy host to reassign a Lead onto, and the
// registration's own heartbeat is what keeps it online for the next seconds.
func registerSecondHost(t *testing.T, dbPath, hostID string) {
	t.Helper()
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := harness.NewRegistry()
	if err := reg.Register(claude.New()); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(codex.New()); err != nil {
		t.Fatal(err)
	}
	if err := core.New(st, core.Options{Harnesses: reg}).RegisterHost(context.Background(), hostID, "second host", 4, 8); err != nil {
		t.Fatal(err)
	}
}

func psView(t *testing.T, bin, api, token string) viewpkg.Doc {
	t.Helper()
	code, out, errs := runCLI(t, bin, "ps", "--json", "--api", api, "--token", token)
	if code != 0 {
		t.Fatalf("ps --json exited %d: %s", code, errs)
	}
	return decodePSJSON(t, out)
}

func taskRow(t *testing.T, doc viewpkg.Doc, id string) viewpkg.Row {
	t.Helper()
	r, ok := findTaskRow(doc, id)
	if !ok {
		t.Fatalf("task %s is not in the view", id)
	}
	return r
}

func stopOf(r viewpkg.Row) string {
	if r.StopState == nil {
		return ""
	}
	return *r.StopState
}

func hostRow(t *testing.T, doc viewpkg.Doc, id string) viewpkg.Host {
	t.Helper()
	for _, h := range doc.Hosts {
		if h.HostID == id {
			return h
		}
	}
	t.Fatalf("host %s is not in the view", id)
	return viewpkg.Host{}
}

func wantContains(t *testing.T, what, out string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(out, s) {
			t.Fatalf("%s lacks %q:\n%s", what, s, out)
		}
	}
}

// grantedTask ingests a sample work request and has the human grant write, so
// the task is placed on host_local holding a lease at epoch 1.
func grantedTask(t *testing.T, tr *strings.Builder, bin, api string, tk localTokenFile) string {
	t.Helper()
	ingest := mustRunCLI(t, tr, bin, "ingest-signal", "--sample", "--api", api, "--token", tk.Connector.Token)
	taskID, decisionID := outputValue(t, ingest, "taskId"), outputValue(t, ingest, "decisionId")
	mustRunCLI(t, tr, bin, "decide", decisionID, "--choice", "grant_write", "--api", api, "--token", tk.Human.Token)
	return taskID
}

func TestCompiledCLIMultiHostBreakGlassEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	bin := buildWolong(t, tmp)
	dbPath := filepath.Join(tmp, "ledger.db")
	listen := freeLocalAddr(t)
	// The daemon's own host_local heartbeat is off so the test's host agent owns
	// liveness and can go silent; 4s timeout, 100ms sweeps.
	daemon := startDaemonWith(t, bin, dbPath, listen, "--heartbeat-interval", "0", "--heartbeat-timeout", "4s", "--host-sweep-interval", "100ms", "--partition-ttl", "10m")
	api := daemon.api
	tk := readBootstrapTokens(t, dbPath)
	if tk.Host.HostID != "host_local" || tk.Host.Token == "" {
		t.Fatalf("bootstrap issued no host token: %+v", tk.Host)
	}
	tr := &strings.Builder{}
	agent := newHostAgent(t, api, tk.Host.Token, "host_local")
	agent.beat()
	t.Cleanup(agent.silence)

	// Three credential classes are not interchangeable at the CLI either.
	for name, token := range map[string]string{"host": tk.Host.Token, "connector": tk.Connector.Token} {
		for _, args := range [][]string{{"ps"}, {"doctor"}, {"drain", "host_local"}} {
			code, out, errs := runCLI(t, bin, append(args, "--api", api, "--token", token)...)
			if code == 0 || !strings.Contains(out+errs, "wrong_credential_type") { // doctor reports on stdout
				t.Fatalf("%s token on `wolong %s`: exit %d\nstdout:\n%s\nstderr:\n%s", name, args[0], code, out, errs)
			}
		}
	}

	// ---- healthy host ----
	doctorOut := mustRunCLI(t, tr, bin, "doctor", "--api", api, "--token", tk.Human.Token)
	wantContains(t, "doctor", doctorOut, "hosts: 1", "host host_local: status=online quota=0/4", "doctor: ok")
	taskA := grantedTask(t, tr, bin, api, tk)
	taskB := grantedTask(t, tr, bin, api, tk)
	psOut := mustRunCLI(t, tr, bin, "ps", "--api", api, "--token", tk.Human.Token)
	wantContains(t, "ps", psOut, "HOSTS", "HOST ID", "LAST HEARTBEAT", "HARNESSES", "claude-code,codex", "host_local", "online", "2/4",
		"HOME HOST", "EPOCH", "STOP STATE", "TIER", taskA, taskB)
	for _, id := range []string{taskA, taskB} {
		if r := taskRow(t, psView(t, bin, api, tk.Human.Token), id); r.HomeHostID != "host_local" || r.LeaseEpoch != 1 || r.Status != "active" || r.StopState != nil {
			t.Fatalf("granted task %s: %+v", id, r)
		}
	}
	whyOut := mustRunCLI(t, tr, bin, "why", taskA, "--api", api, "--token", tk.Human.Token)
	wantContains(t, "why", whyOut, "home host: host_local", "lease epoch: 1", "lifecycle tier: ACTIVE", "stop state: -")

	// ---- wolong stop: a request, never "killed" ----
	code, out, errs := runCLI(t, bin, "stop", taskA, "--api", api, "--token", tk.Service.Token)
	recordCLI(tr, []string{"stop", taskA, "--api", api, "--token", "<service-token>"}, code, out, errs)
	if code == 0 || !strings.Contains(errs, "human_principal_required") {
		t.Fatalf("service token stopped a task: exit %d\n%s\n%s", code, out, errs)
	}
	if r := taskRow(t, psView(t, bin, api, tk.Human.Token), taskA); r.StopState != nil {
		t.Fatalf("a refused stop still changed the task: %+v", r)
	}
	stopOut := mustRunCLI(t, tr, bin, "stop", taskA, "--api", api, "--token", tk.Human.Token)
	wantContains(t, "stop", stopOut, "stop state: stop_requested", "lease epoch: 1", "home host: host_local")
	whyOut = mustRunCLI(t, tr, bin, "why", taskA, "--api", api, "--token", tk.Human.Token)
	wantContains(t, "why after stop", whyOut, "stop state: stop_requested")
	if strings.Contains(whyOut, "host_confirmed_stopped") {
		t.Fatalf("why claims a confirmation that never happened:\n%s", whyOut)
	}
	// A second stop while one is pending is refused.
	if code, _, errs := runCLI(t, bin, "stop", taskA, "--api", api, "--token", tk.Human.Token); code == 0 || !strings.Contains(errs, "stop_pending") {
		t.Fatalf("second stop: exit %d %s", code, errs)
	}

	// ---- host stop confirmation: wrong epoch refused, exact epoch recorded ----
	if status, raw := agent.post("/v1/hosts/host_local/stop-confirmations", contract.StopConfirmation{TaskID: taskA, LeaseEpoch: 9}); status != http.StatusConflict {
		t.Fatalf("stale-epoch confirmation: %d %s", status, raw)
	}
	if status, raw := agent.post("/v1/hosts/host_other/stop-confirmations", contract.StopConfirmation{TaskID: taskA, LeaseEpoch: 1}); status != http.StatusForbidden || !strings.Contains(string(raw), "host_not_bound") {
		t.Fatalf("unbound-host confirmation: %d %s", status, raw)
	}
	if r := taskRow(t, psView(t, bin, api, tk.Human.Token), taskA); stopOf(r) != "stop_requested" {
		t.Fatalf("a refused confirmation changed the stop state: %+v", r)
	}
	if status, raw := agent.post("/v1/hosts/host_local/stop-confirmations", contract.StopConfirmation{TaskID: taskA, LeaseEpoch: 1}); status != http.StatusOK {
		t.Fatalf("owning-host confirmation: %d %s", status, raw)
	}
	whyOut = mustRunCLI(t, tr, bin, "why", taskA, "--api", api, "--token", tk.Human.Token)
	wantContains(t, "why after confirmation", whyOut, "stop state: host_confirmed_stopped", "lease epoch: 1")

	// ---- Lead reassignment after a confirmed stop: epoch+1 ----
	resumeOut := mustRunCLI(t, tr, bin, "resume", taskA, "--api", api, "--token", tk.Human.Token)
	wantContains(t, "resume", resumeOut, "lease epoch: 2", "stop state: -")

	// ---- drain ----
	if code, out, errs := runCLI(t, bin, "drain", "host_local", "--api", api, "--token", tk.Service.Token); code == 0 || !strings.Contains(errs, "human_principal_required") {
		t.Fatalf("service token drained a host: exit %d %s %s", code, out, errs)
	}
	drainOut := mustRunCLI(t, tr, bin, "drain", "host_local", "--api", api, "--token", tk.Human.Token)
	wantContains(t, "drain", drainOut, "host host_local: draining")
	psOut = mustRunCLI(t, tr, bin, "ps", "--api", api, "--token", tk.Human.Token)
	wantContains(t, "ps after drain", psOut, "draining")
	doctorOut = mustRunCLI(t, tr, bin, "doctor", "--api", api, "--token", tk.Human.Token) // draining is a choice, not a fault
	wantContains(t, "doctor after drain", doctorOut, "status=draining", "doctor: ok")

	// ---- partition: the host goes silent ----
	agent.silence()
	waitFor(t, 15*time.Second, "host_local to be partitioned", func() bool {
		return hostRow(t, psView(t, bin, api, tk.Human.Token), "host_local").Status == "partitioned"
	})
	doc := psView(t, bin, api, tk.Human.Token)
	for _, id := range []string{taskA, taskB} {
		r := taskRow(t, doc, id)
		if r.Status != "frozen_partition" || r.WaitDeadlineAt == nil || r.HomeHostID != "host_local" {
			t.Fatalf("partition did not freeze %s visibly: %+v", id, r)
		}
	}
	psOut = mustRunCLI(t, tr, bin, "ps", "--api", api, "--token", tk.Human.Token)
	wantContains(t, "ps during partition", psOut, "partitioned", "frozen_partition", "WAIT DEADLINE", "(in ")
	whyOut = mustRunCLI(t, tr, bin, "why", taskB, "--api", api, "--token", tk.Human.Token)
	wantContains(t, "why during partition", whyOut, "status: frozen_partition", "wait deadline: ", "home host: host_local")
	code, doctorOut, errs = runCLI(t, bin, "doctor", "--api", api, "--token", tk.Human.Token)
	recordCLI(tr, []string{"doctor", "--api", api, "--token", "<human-token>"}, code, doctorOut, errs)
	if code != 1 {
		t.Fatalf("doctor exited %d during a partition, want 1:\n%s", code, doctorOut)
	}
	wantContains(t, "doctor during partition", doctorOut, "status=partitioned", "alert host_partition", "frozen_partition on host host_local, wait deadline", "doctor: degraded")

	// Reassignment is blocked while the host is partitioned.
	if code, _, errs := runCLI(t, bin, "resume", taskB, "--api", api, "--token", tk.Human.Token); code == 0 || !strings.Contains(errs, "conflict") {
		t.Fatalf("resume of a frozen task: exit %d %s", code, errs)
	}

	// ---- wolong host declare-dead: human only, reason required ----
	if code, out, errs := runCLI(t, bin, "host", "declare-dead", "host_local", "--reason", "x", "--api", api, "--token", tk.Service.Token); code == 0 || !strings.Contains(errs, "human_principal_required") {
		t.Fatalf("service token declared a host dead: exit %d %s %s", code, out, errs)
	}
	if code, _, errs := runCLI(t, bin, "host", "declare-dead", "host_local", "--api", api, "--token", tk.Human.Token); code != 2 || !strings.Contains(errs, "--reason") {
		t.Fatalf("declare-dead without a reason: exit %d %s", code, errs)
	}
	if code, _, _ := runCLI(t, bin, "host", "declare-dead", "host_local", "--reason", "   ", "--api", api, "--token", tk.Human.Token); code != 2 {
		t.Fatalf("declare-dead with a blank reason: exit %d", code)
	}
	if r := taskRow(t, psView(t, bin, api, tk.Human.Token), taskB); r.StopState != nil {
		t.Fatalf("a refused declare-dead revoked a lease: %+v", r)
	}
	registerSecondHost(t, dbPath, "host_b") // a healthy host for the reassignment below
	deadOut := mustRunCLI(t, tr, bin, "host", "declare-dead", "host_local", "--reason", "rack lost power", "--api", api, "--token", tk.Human.Token)
	wantContains(t, "declare-dead", deadOut, "host host_local: declared dead", `reason: [untrusted] "rack lost power"`,
		"task "+taskA+": lease_revoked_unconfirmed (lease epoch 2)", "task "+taskB+": lease_revoked_unconfirmed (lease epoch 1)", "NOT confirmed stopped")
	whyOut = mustRunCLI(t, tr, bin, "why", taskB, "--api", api, "--token", tk.Human.Token)
	wantContains(t, "why after declare-dead", whyOut, "stop state: lease_revoked_unconfirmed", "lease epoch: 1")
	code, doctorOut, errs = runCLI(t, bin, "doctor", "--api", api, "--token", tk.Human.Token)
	recordCLI(tr, []string{"doctor", "--api", api, "--token", "<human-token>"}, code, doctorOut, errs)
	if code != 1 {
		t.Fatalf("doctor exited %d with a dead host, want 1:\n%s", code, doctorOut)
	}
	wantContains(t, "doctor with a dead host", doctorOut, "status=dead", "doctor: degraded")
	// The dead host is refused and told every lease it reports is void.
	ack := agent.heartbeat(contract.HeldLease{TaskID: taskB, LeaseEpoch: 1})
	if ack.Accepted || len(ack.Fenced) != 1 || ack.Fenced[0].Reason != "host_declared_dead" {
		t.Fatalf("dead host heartbeat ack: %+v", ack)
	}

	// ---- Lead reassignment at epoch+1 ----
	resumeOut = mustRunCLI(t, tr, bin, "resume", taskB, "--api", api, "--token", tk.Human.Token)
	wantContains(t, "resume after declare-dead", resumeOut, "status: active (ACTIVE)", "lease epoch: 2", "stop state: -", "home host: host_b")
	if r := taskRow(t, psView(t, bin, api, tk.Human.Token), taskB); r.LeaseEpoch != 2 || r.StopState != nil || r.HomeHostID != "host_b" || r.Status != "active" {
		t.Fatalf("reassignment: %+v", r)
	}
	mustRunCLI(t, tr, bin, "ps", "--api", api, "--token", tk.Human.Token)
	mustRunCLI(t, tr, bin, "why", taskB, "--api", api, "--token", tk.Human.Token)

	if strings.Contains(strings.ToLower(tr.String()), "killed") {
		t.Fatalf("the transcript presents a stop as killed:\n%s", tr.String())
	}
	t.Logf("compiled CLI multi-host transcript:\n%s", tr.String())
}
