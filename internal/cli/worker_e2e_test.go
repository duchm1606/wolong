package cli

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	viewpkg "github.com/duchoang/wolong/internal/view"
)

// workerProc is a compiled `wolong worker` OS process, separate from the daemon.
type workerProc struct {
	cmd    *exec.Cmd
	stdout *lockedBuffer
	stderr *lockedBuffer
	done   chan error
	once   sync.Once
}

func startWorker(t *testing.T, bin string, args ...string) *workerProc {
	t.Helper()
	cmd := exec.Command(bin, append([]string{"worker"}, args...)...)
	w := &workerProc{cmd: cmd, stdout: &lockedBuffer{}, stderr: &lockedBuffer{}, done: make(chan error, 1)}
	cmd.Stdout, cmd.Stderr = w.stdout, w.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { w.done <- cmd.Wait() }()
	t.Cleanup(func() { w.finish(syscall.SIGKILL, 5*time.Second) })
	waitFor(t, 10*time.Second, "worker banner", func() bool { return strings.Contains(w.stdout.String(), "wolong worker serving") })
	return w
}

// finish sends sig and waits for exit; it reports the wait error.
func (w *workerProc) finish(sig syscall.Signal, within time.Duration) (err error) {
	w.once.Do(func() {
		_ = w.cmd.Process.Signal(sig)
		select {
		case err = <-w.done:
		case <-time.After(within):
			_ = w.cmd.Process.Kill()
			err = <-w.done
		}
	})
	return err
}

func waitFor(t *testing.T, within time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", within, what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func fetchView(t *testing.T, api, token string) viewpkg.Doc {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	doc, _, err := newAPIClient(api, token).fetchView(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func localConn(t *testing.T, doc viewpkg.Doc) viewpkg.Connection {
	t.Helper()
	for _, c := range doc.Connections {
		if c.ConnectionID == localConnectionID {
			return c
		}
	}
	t.Fatalf("view has no %s: %+v", localConnectionID, doc.Connections)
	return viewpkg.Connection{}
}

func doctor(t *testing.T, transcript *strings.Builder, bin, api, token string) (int, string) {
	t.Helper()
	code, stdout, stderr := runCLI(t, bin, "doctor", "--api", api, "--token", token)
	recordCLI(transcript, []string{"doctor", "--api", api, "--token", token}, code, stdout, stderr)
	return code, stdout
}

// TestCompiledWorkerProcessEndToEnd runs the real binaries: `wolong serve`, a
// separate `wolong worker` process per scenario, and `wolong doctor`.
func TestCompiledWorkerProcessEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	bin := buildWolong(t, tmp)
	dbPath := filepath.Join(tmp, "ledger.db")
	listen := freeLocalAddr(t)
	daemon := startDaemonWith(t, bin, dbPath, listen, "--outbound-sweep-interval", "100ms")
	api := daemon.api
	tok := readBootstrapTokens(t, dbPath)
	human, conn := tok.Human.Token, tok.Connector.Token
	tr := &strings.Builder{}
	defer func() { t.Logf("compiled worker E2E transcript:\n%s", tr.String()) }()

	// Credentials are checked up front: an Operator token, or a connection the
	// connector token is not bound to, never gets a running worker.
	code, _, errOut := runCLI(t, bin, "worker", "--api", api, "--token", human, "--connection", localConnectionID)
	if code != 1 || !strings.Contains(errOut, "wrong_credential_type") {
		t.Fatalf("worker with an Operator token: exit %d %s", code, errOut)
	}
	code, _, errOut = runCLI(t, bin, "worker", "--api", api, "--token", conn, "--connection", "conn_other")
	if code != 1 || !strings.Contains(errOut, "connection_not_bound") {
		t.Fatalf("worker for an unbound connection: exit %d %s", code, errOut)
	}

	// 1. Healthy: a decision prompt and status card are delivered by the worker
	// process and the connection reports healthy.
	w1 := startWorker(t, bin, "--api", api, "--token", conn, "--connection", localConnectionID, "--poll-interval", "50ms")
	mustRunCLI(t, tr, bin, "ingest-signal", "--sample", "--api", api, "--token", conn)
	waitFor(t, 15*time.Second, "decision delivered by the worker process", func() bool {
		doc := fetchView(t, api, human)
		return len(doc.DecisionInbox) == 1 && doc.DecisionInbox[0].DeliveryStatus == "delivered" && localConn(t, doc).QueueDepth == 0
	})
	code, out := doctor(t, tr, bin, api, human)
	for _, want := range []string{"health: ok", "connections: 1", "connection conn_local (local): status=healthy circuitState=closed queueDepth=0 deliveryUncertainCount=0 lastError=-", "doctor: ok"} {
		if !strings.Contains(out, want) {
			t.Fatalf("healthy doctor lacks %q (exit %d):\n%s", want, code, out)
		}
	}
	if code != 0 || strings.Contains(out, "alert ") {
		t.Fatalf("healthy doctor exit %d:\n%s", code, out)
	}
	if err := w1.finish(syscall.SIGTERM, 5*time.Second); err != nil || !strings.Contains(w1.stdout.String(), "wolong worker stopped") {
		t.Fatalf("worker did not stop cleanly: %v\n%s\n%s", err, w1.stdout.String(), w1.stderr.String())
	}

	// 2. A worker killed (SIGKILL) mid-attempt leaves no receipt. The daemon's
	// own outbound sweep turns the expired claim into delivery_uncertain.
	w2 := startWorker(t, bin, "--api", api, "--token", conn, "--connection", localConnectionID,
		"--poll-interval", "50ms", "--claim-ttl", "1s", "--fake-script", "hang")
	mustRunCLI(t, tr, bin, "ingest-signal", "--sample", "--api", api, "--token", conn)
	time.Sleep(700 * time.Millisecond) // the worker claims within one 50ms poll and then hangs
	if err := w2.finish(syscall.SIGKILL, 5*time.Second); err == nil {
		t.Fatal("SIGKILLed worker reported a clean exit")
	}
	waitFor(t, 15*time.Second, "delivery_uncertain after the lease expired", func() bool {
		for _, a := range fetchView(t, api, human).Alerts {
			if a.Kind == "delivery_uncertain" {
				return true
			}
		}
		return false
	})
	code, out = doctor(t, tr, bin, api, human)
	if !strings.Contains(out, "alert delivery_uncertain [warn]") || !strings.Contains(out, "reconciliation needed") || code != 1 {
		t.Fatalf("doctor after a crash does not surface delivery_uncertain (exit %d):\n%s", code, out)
	}

	// 3. A degraded platform: every attempt times out. Five consecutive failures
	// open the circuit; the decisions stay delivery_uncertain.
	w3 := startWorker(t, bin, "--api", api, "--token", conn, "--connection", localConnectionID,
		"--poll-interval", "50ms", "--fake-script", "timeout")
	for i := 0; i < 4; i++ {
		mustRunCLI(t, tr, bin, "ingest-signal", "--sample", "--api", api, "--token", conn)
	}
	waitFor(t, 20*time.Second, "circuit open reported by the worker process", func() bool {
		c := localConn(t, fetchView(t, api, human))
		return c.CircuitState == "open" && c.DeliveryUncertain > 0
	})
	code, out = doctor(t, tr, bin, api, human)
	for _, want := range []string{
		"connection conn_local (local): status=degraded circuitState=open",
		"deliveryUncertainCount=", "lastError=\"upstream timeout\"",
		"alert delivery_uncertain [warn]", "alert circuit_open [warn]", "doctor: degraded (conn_local)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("degraded doctor lacks %q (exit %d):\n%s", want, code, out)
		}
	}
	if code != 1 || strings.Contains(out, "deliveryUncertainCount=0 ") {
		t.Fatalf("degraded doctor must exit 1 with a non-zero uncertain count, got %d:\n%s", code, out)
	}
	if err := w3.finish(syscall.SIGTERM, 5*time.Second); err != nil {
		t.Fatalf("worker exit: %v\n%s", err, w3.stderr.String())
	}
}

func TestWorkerAndServeFlagValidation(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no connection", []string{"worker", "--token", "t"}, "requires at least one --connection"},
		{"no token", []string{"worker", "--connection", "c"}, "requires a connector token"},
		{"unknown adapter", []string{"worker", "--token", "t", "--connection", "c", "--adapter", "slack"}, "unknown adapter"},
		{"bad script", []string{"worker", "--token", "t", "--connection", "c", "--fake-script", "explode"}, "unknown scripted outcome"},
		{"bad poll", []string{"worker", "--token", "t", "--connection", "c", "--poll-interval", "0s"}, "must be positive"},
		{"claim-ttl equals attempt-timeout", []string{"worker", "--token", "t", "--connection", "c", "--claim-ttl", "5s", "--attempt-timeout", "5s"}, "--claim-ttl (5s) must exceed --attempt-timeout (5s)"},
		{"claim-ttl below attempt-timeout", []string{"worker", "--token", "t", "--connection", "c", "--claim-ttl", "1s", "--attempt-timeout", "30s"}, "must exceed --attempt-timeout"},
		{"attempt-timeout beyond the default claim-ttl", []string{"worker", "--token", "t", "--connection", "c", "--attempt-timeout", "2m"}, "must exceed --attempt-timeout"},
		{"negative attempt-timeout", []string{"worker", "--token", "t", "--connection", "c", "--attempt-timeout", "-1s"}, "must not be negative"},
		{"bad sweep", []string{"serve", "--db", "x.db", "--outbound-sweep-interval", "0s"}, "--outbound-sweep-interval"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out, errb lockedBuffer
			if code := Run(c.args, &out, &errb); code != 2 || !strings.Contains(errb.String(), c.want) {
				t.Fatalf("exit %d, stderr %q (want 2 containing %q)", code, errb.String(), c.want)
			}
		})
	}
}
