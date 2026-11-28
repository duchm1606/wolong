package codex_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/codex"
)

// A codex seat mid-run has emitted a command_execution frame carrying a
// credential. Output() is curated text only: never a raw JSONL frame, never the
// credential, and "" while there is no agent message yet. Once an agent message
// arrives it is that message alone.
func TestOutputNeverReturnsRawEventFramesMidRun(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "codex")
	gate := filepath.Join(dir, "gate")
	script := `#!/bin/sh
cat >/dev/null
printf '%s\n' '{"type":"thread.started","thread_id":"t"}'
printf '%s\n' '{"type":"item.started","item":{"id":"i1","type":"command_execution","command":"export API_KEY=sk-live-secret && make test"}}'
while [ ! -f '` + gate + `' ]; do sleep 0.05; done
printf '%s\n' '{"type":"item.completed","item":{"id":"i2","type":"agent_message","text":"working on it"}}'
sleep 30
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	d := codex.NewLive(codex.LiveConfig{BinaryPath: bin, Grace: 200 * time.Millisecond})
	seat, err := d.Launch(context.Background(), harness.SeatSpec{Workdir: workdir(t), Authority: harness.Authority{ReadOnly: true}, Prompt: "review"})
	if err != nil {
		t.Fatal(err)
	}
	defer seat.Session.Stop(context.Background())
	clean := func(what, out string) {
		t.Helper()
		if strings.Contains(out, `"type":`) || strings.Contains(out, "sk-live-secret") || strings.Contains(out, "API_KEY") {
			t.Fatalf("%s: Output() leaked a raw frame: %q", what, out)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		clean("before any agent message", seat.Session.Output())
		time.Sleep(50 * time.Millisecond)
		if time.Now().After(deadline.Add(-4500 * time.Millisecond)) {
			break
		}
	}
	if got := seat.Session.Output(); got != "" {
		t.Fatalf("Output() with no agent message yet = %q, want \"\"", got)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for time.Now().Before(deadline) && seat.Session.Output() != "working on it" {
		clean("after the agent message", seat.Session.Output())
		time.Sleep(20 * time.Millisecond)
	}
	if got := seat.Session.Output(); got != "working on it" {
		t.Fatalf("Output() = %q, want the agent message", got)
	}
}

// A codex that exits with frames but no agent message and no last message hands
// back no frame either.
func TestOutputOnAMessagelessExitHasNoFrames(t *testing.T) {
	bin := codexJSONScript(t, `{"type":"thread.started","thread_id":"t"}
{"type":"item.completed","item":{"id":"i1","type":"command_execution","command":"cat ~/.netrc","aggregated_output":"password=hunter2"}}
{"type":"turn.failed","error":{"message":"stream disconnected"}}`, "", false)
	seat := launchScriptedCodex(t, bin)
	if got := seat.Session.Output(); strings.Contains(got, `"type":`) || strings.Contains(got, "hunter2") {
		t.Fatalf("Output() = %q", got)
	}
}
