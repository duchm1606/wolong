package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	viewpkg "github.com/duchoang/wolong/internal/view"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type daemonProc struct {
	cmd    *exec.Cmd
	stdout *lockedBuffer
	stderr *lockedBuffer
	api    string
	mu     sync.Mutex
	waited bool
}

func goTool() string {
	if goroot := runtime.GOROOT(); goroot != "" {
		candidate := filepath.Join(goroot, "bin", "go")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return "go"
}

func buildWolong(t *testing.T, dir string) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	bin := filepath.Join(dir, "wolong")
	cmd := exec.Command(goTool(), "build", "-o", bin, "./cmd/wolong")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build ./cmd/wolong: %v\n%s", err, out)
	}
	return bin
}

func freeLocalAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func startDaemon(t *testing.T, bin, dbPath, listen string) *daemonProc {
	t.Helper()
	return startDaemonWith(t, bin, dbPath, listen)
}

func startDaemonWith(t *testing.T, bin, dbPath, listen string, extra ...string) *daemonProc {
	t.Helper()
	apiURL := "http://" + listen
	cmd := exec.Command(bin, append([]string{"serve", "--db", dbPath, "--listen", listen, "--bootstrap-local"}, extra...)...)
	stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	d := &daemonProc{cmd: cmd, stdout: stdout, stderr: stderr, api: apiURL}
	t.Cleanup(func() { d.stop(t) })

	deadline := time.Now().Add(8 * time.Second)
	for {
		resp, err := http.Get(apiURL + "/v1/health")
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return d
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not become healthy\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (d *daemonProc) stop(t *testing.T) {
	t.Helper()
	d.mu.Lock()
	if d.waited {
		d.mu.Unlock()
		return
	}
	d.waited = true
	d.mu.Unlock()
	if d.cmd.Process == nil {
		return
	}
	_ = d.cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- d.cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon exited with error: %v\nstdout:\n%s\nstderr:\n%s", err, d.stdout.String(), d.stderr.String())
		}
	case <-time.After(5 * time.Second):
		_ = d.cmd.Process.Kill()
		<-done
		t.Fatalf("daemon did not stop cleanly\nstdout:\n%s\nstderr:\n%s", d.stdout.String(), d.stderr.String())
	}
}

func runCLI(t *testing.T, bin string, args ...string) (int, string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		t.Fatalf("wolong %s timed out\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), stdout.String(), stderr.String())
	}
	if err == nil {
		return 0, stdout.String(), stderr.String()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), stdout.String(), stderr.String()
	}
	t.Fatalf("run wolong %s: %v", strings.Join(args, " "), err)
	return 1, stdout.String(), stderr.String()
}

func mustRunCLI(t *testing.T, transcript *strings.Builder, bin string, args ...string) string {
	t.Helper()
	code, stdout, stderr := runCLI(t, bin, args...)
	recordCLI(transcript, args, code, stdout, stderr)
	if code != 0 {
		t.Fatalf("wolong %s exited %d\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), code, stdout, stderr)
	}
	return stdout
}

func redactedArgs(args []string) string {
	redacted := append([]string(nil), args...)
	for i, arg := range redacted {
		if arg == "--token" && i+1 < len(redacted) {
			redacted[i+1] = "<redacted-local-token>"
		}
		if strings.HasPrefix(arg, "--token=") {
			redacted[i] = "--token=<redacted-local-token>"
		}
	}
	return strings.Join(redacted, " ")
}

func recordCLI(transcript *strings.Builder, args []string, code int, stdout, stderr string) {
	fmt.Fprintf(transcript, "$ wolong %s\n", redactedArgs(args))
	transcript.WriteString(stdout)
	if stderr != "" {
		transcript.WriteString(stderr)
	}
	fmt.Fprintf(transcript, "[exit %d]\n\n", code)
}

func readBootstrapTokens(t *testing.T, dbPath string) localTokenFile {
	t.Helper()
	raw, err := os.ReadFile(tokenFilePath(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	var f localTokenFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if err := f.validate(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(tokenFilePath(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("token file mode=%o, want 600", got)
	}
	return f
}

func outputValue(t *testing.T, output, key string) string {
	t.Helper()
	prefix := key + ": "
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	t.Fatalf("output lacks %s:\n%s", key, output)
	return ""
}

func decodePSJSON(t *testing.T, output string) viewpkg.Doc {
	t.Helper()
	var doc viewpkg.Doc
	if err := json.Unmarshal([]byte(output), &doc); err != nil {
		t.Fatalf("decode ps --json output: %v\n%s", err, output)
	}
	return doc
}

func TestCompiledCLIEndToEndVerticalSlice(t *testing.T) {
	tmp := t.TempDir()
	bin := buildWolong(t, tmp)
	dbPath := filepath.Join(tmp, "ledger.db")
	listen := freeLocalAddr(t)
	daemon := startDaemon(t, bin, dbPath, listen)
	apiURL := daemon.api
	tokens := readBootstrapTokens(t, dbPath)
	transcript := &strings.Builder{}

	doctorOut := mustRunCLI(t, transcript, bin, "doctor", "--api", apiURL, "--token", tokens.Human.Token)
	for _, want := range []string{"health: ok", "harnesses: ok (claude-code, codex)", "view: ok", "doctor: ok"} {
		if !strings.Contains(doctorOut, want) {
			t.Fatalf("doctor output lacks %q:\n%s", want, doctorOut)
		}
	}

	ingestOut := mustRunCLI(t, transcript, bin, "ingest-signal", "--sample", "--api", apiURL, "--token", tokens.Connector.Token)
	taskID := outputValue(t, ingestOut, "taskId")
	decisionID := outputValue(t, ingestOut, "decisionId")
	if got := outputValue(t, ingestOut, "created"); got != "true" {
		t.Fatalf("sample signal created=%s", got)
	}
	if got := outputValue(t, ingestOut, "gateReason"); got != "no_start_policy" {
		t.Fatalf("sample signal gateReason=%s", got)
	}

	// Credentials are not interchangeable: Operator tokens cannot ingest, the connector token cannot operate.
	code, out403, err403 := runCLI(t, bin, "ingest-signal", "--sample", "--api", apiURL, "--token", tokens.Service.Token)
	if code == 0 || !strings.Contains(err403, "wrong_credential_type") {
		t.Fatalf("service Operator token ingested a signal: exit %d\nstdout:\n%s\nstderr:\n%s", code, out403, err403)
	}
	code, out403, err403 = runCLI(t, bin, "ps", "--api", apiURL, "--token", tokens.Connector.Token)
	if code == 0 || !strings.Contains(err403, "wrong_credential_type") {
		t.Fatalf("connector token read the Operator view: exit %d\nstdout:\n%s\nstderr:\n%s", code, out403, err403)
	}

	psOut := mustRunCLI(t, transcript, bin, "--api", apiURL, "--token", tokens.Human.Token, "ps")
	for _, want := range []string{taskID, decisionID, "parked_needs_decision", "policy_loosen"} {
		if !strings.Contains(psOut, want) {
			t.Fatalf("ps output lacks %q:\n%s", want, psOut)
		}
	}

	code, psViewOut, psViewErr := runCLI(t, bin, "ps", "--view", "--api", apiURL, "--token", tokens.Human.Token)
	if code != 0 {
		t.Fatalf("ps --view exited %d\nstderr:\n%s", code, psViewErr)
	}
	openDoc := decodePSJSON(t, psViewOut)
	if len(openDoc.DecisionInbox) != 1 || openDoc.DecisionInbox[0].DecisionID != decisionID {
		t.Fatalf("ps --view did not return the open decision in raw ViewDoc: %+v", openDoc.DecisionInbox)
	}

	whyOut := mustRunCLI(t, transcript, bin, "why", decisionID, "--api", apiURL, "--token", tokens.Human.Token)
	for _, want := range []string{"DECISION " + decisionID, "evidence:", "choices:", "grant_write", "keep_read_only", "pending amendments:", "recent events:"} {
		if !strings.Contains(whyOut, want) {
			t.Fatalf("why output lacks %q:\n%s", want, whyOut)
		}
	}

	code, serviceOut, serviceErr := runCLI(t, bin, "decide", decisionID, "--choice", "keep_read_only", "--api", apiURL, "--token", tokens.Service.Token)
	recordCLI(transcript, []string{"decide", decisionID, "--choice", "keep_read_only", "--api", apiURL, "--token", "<service-token>"}, code, serviceOut, serviceErr)
	if code == 0 {
		t.Fatalf("service decide unexpectedly succeeded\nstdout:\n%s", serviceOut)
	}
	if !strings.Contains(serviceErr, "human_principal_required") {
		t.Fatalf("service decide stderr lacks human_principal_required:\n%s", serviceErr)
	}

	closeOut := mustRunCLI(t, transcript, bin, "decide", decisionID, "--choice", "keep_read_only", "--api", apiURL, "--token", tokens.Human.Token)
	if !strings.Contains(closeOut, "closed as keep_read_only") {
		t.Fatalf("close output unexpected:\n%s", closeOut)
	}

	code, loserOut, loserErr := runCLI(t, bin, "decide", decisionID, "--choice", "keep_read_only", "--rev", "1", "--api", apiURL, "--token", tokens.Human.Token)
	recordCLI(transcript, []string{"decide", decisionID, "--choice", "keep_read_only", "--rev", "1", "--api", apiURL, "--token", "<human-token>"}, code, loserOut, loserErr)
	if code == 0 {
		t.Fatalf("second decide unexpectedly succeeded\nstdout:\n%s", loserOut)
	}
	wantLoser := "Not applied: decision already closed as keep_read_only by usr_local_human via operator_api"
	if !strings.Contains(loserErr, wantLoser) {
		t.Fatalf("second decide stderr lacks exact loser %q:\n%s", wantLoser, loserErr)
	}

	psJSONOut := mustRunCLI(t, transcript, bin, "ps", "--json", "--api", apiURL, "--token", tokens.Human.Token)
	doc := decodePSJSON(t, psJSONOut)
	if doc.Version != viewpkg.Version {
		t.Fatalf("ViewDoc version=%d", doc.Version)
	}
	if len(doc.DecisionInbox) != 0 {
		t.Fatalf("decision inbox still has %d open decisions", len(doc.DecisionInbox))
	}
	row, ok := findTaskRow(doc, taskID)
	if !ok {
		t.Fatalf("ps --json lacks task %s", taskID)
	}
	if row.Status != "active" || row.WriteAuthority {
		t.Fatalf("closed task row unexpected: %+v", row)
	}

	daemon.stop(t)
	startDaemon(t, bin, dbPath, listen)
	psAfterRestart := mustRunCLI(t, transcript, bin, "ps", "--json", "--api", apiURL, "--token", tokens.Human.Token)
	doc = decodePSJSON(t, psAfterRestart)
	if _, ok := findTaskRow(doc, taskID); !ok {
		t.Fatalf("task %s did not persist across daemon restart", taskID)
	}
	if len(doc.DecisionInbox) != 0 {
		t.Fatalf("closed decision reopened across restart: %+v", doc.DecisionInbox)
	}

	t.Logf("compiled CLI vertical slice transcript:\n%s", transcript.String())
}
