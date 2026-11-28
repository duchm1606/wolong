package codex_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/codex"
)

// codexJSONScript is a fake `codex exec`: it consumes the prompt, prints the
// JSONL event stream the test gives it, and (when asked) writes the final
// message to the file named by -o, like the real CLI.
func codexJSONScript(t *testing.T, events, lastMessage string, writeFile bool) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "codex")
	msg := filepath.Join(dir, "message.txt")
	if err := os.WriteFile(msg, []byte(lastMessage), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
out=""
while [ $# -gt 0 ]; do
  case "$1" in -o|--output-last-message) out="$2"; shift;; esac
  shift
done
cat >/dev/null
cat <<'WOLONG_CODEX_EVENTS'
` + events + `
WOLONG_CODEX_EVENTS
`
	if writeFile {
		script += `cat '` + msg + `' > "$out"` + "\n"
	}
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func launchScriptedCodex(t *testing.T, bin string) harness.Seat {
	t.Helper()
	d := codex.NewLive(codex.LiveConfig{BinaryPath: bin, Grace: 200 * time.Millisecond})
	return launch(t, d, harness.SeatSpec{Workdir: workdir(t), Prompt: "review this"})
}

func usageOf(t *testing.T, seat harness.Seat) harness.Usage {
	t.Helper()
	r, ok := seat.Session.(harness.UsageReporter)
	if !ok {
		t.Fatalf("%T does not implement harness.UsageReporter", seat.Session)
	}
	return r.Usage()
}

func TestExecJSONUsageIsReportedAndOutputStaysTheLastMessageFile(t *testing.T) {
	bin := codexJSONScript(t, `{"type":"thread.started","thread_id":"0199a213-81c0-7800-8aa1-bbab2a035a53"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_3","type":"agent_message","text":"stream text that -o replaces"}}
{"type":"turn.completed","usage":{"input_tokens":24763,"cached_input_tokens":24448,"cache_write_input_tokens":17,"output_tokens":122,"cost_usd":0.0315,"model":"gpt-5-codex"},"model":"gpt-5-codex"}`, "VERDICT: CLEAN", true)
	seat := launchScriptedCodex(t, bin)

	if got := seat.Session.Output(); got != "VERDICT: CLEAN" {
		t.Fatalf("Output() = %q, want the -o last-message file", got)
	}
	u := usageOf(t, seat)
	if !u.Reported || u.InputTokens != 24763 || u.OutputTokens != 122 || u.CacheReadTokens != 24448 || u.CacheWriteTokens != 17 {
		t.Fatalf("usage = %+v", u)
	}
	if u.CostUSD == nil || *u.CostUSD != 0.0315 {
		t.Fatalf("cost = %v", u.CostUSD)
	}
	if u.Model != "gpt-5-codex" {
		t.Fatalf("model = %q", u.Model)
	}
}

func TestExecJSONUsageWithoutCostLeavesCostUnknown(t *testing.T) {
	bin := codexJSONScript(t, `{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":8,"output_tokens":3}}`, "done", true)
	seat := launchScriptedCodex(t, bin)
	u := usageOf(t, seat)
	if !u.Reported || u.InputTokens != 10 || u.CacheReadTokens != 8 || u.OutputTokens != 3 {
		t.Fatalf("usage = %+v", u)
	}
	if u.CostUSD != nil {
		t.Fatalf("a missing cost is unknown, not zero: %v", *u.CostUSD)
	}
}

func TestExecJSONExplicitZeroCostIsKept(t *testing.T) {
	bin := codexJSONScript(t, `{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":3,"cost_usd":0}}`, "done", true)
	seat := launchScriptedCodex(t, bin)
	u := usageOf(t, seat)
	if u.CostUSD == nil || *u.CostUSD != 0 {
		t.Fatalf("an explicit zero cost is reported, not unknown: %v", u.CostUSD)
	}
}

func TestTokenUsageUpdatedShapeUsesTheLatestTotalAndJSONLTextFallback(t *testing.T) {
	bin := codexJSONScript(t, `{"method":"thread/started","params":{"thread":{"model":"gpt-6-luna"}}}
{"method":"item/completed","params":{"item":{"type":"agentMessage","text":"fallback answer"}}}
{"method":"thread/tokenUsage/updated","params":{"tokenUsage":{"total":{"inputTokens":100,"cachedInputTokens":80,"cacheWriteInputTokens":4,"outputTokens":20},"last":{"inputTokens":100,"cachedInputTokens":80,"cacheWriteInputTokens":4,"outputTokens":20}}}}
{"method":"thread/tokenUsage/updated","params":{"tokenUsage":{"total":{"inputTokens":160,"cachedInputTokens":128,"cacheWriteInputTokens":9,"outputTokens":31},"last":{"inputTokens":60,"cachedInputTokens":48,"cacheWriteInputTokens":5,"outputTokens":11}}}}`, "", false)
	seat := launchScriptedCodex(t, bin)

	if got := seat.Session.Output(); got != "fallback answer" {
		t.Fatalf("Output() = %q, want the agent message extracted from JSONL", got)
	}
	u := usageOf(t, seat)
	if !u.Reported || u.InputTokens != 160 || u.CacheReadTokens != 128 || u.CacheWriteTokens != 9 || u.OutputTokens != 31 {
		t.Fatalf("usage = %+v, want the latest cumulative total", u)
	}
	if u.CostUSD != nil {
		t.Fatalf("cost = %v", u.CostUSD)
	}
	if u.Model != "gpt-6-luna" {
		t.Fatalf("model = %q", u.Model)
	}
}

func TestNoUsageEventIsUnreported(t *testing.T) {
	bin := codexJSONScript(t, `{"type":"thread.started","thread_id":"x"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_3","type":"agent_message","text":"done"}}`, "", false)
	seat := launchScriptedCodex(t, bin)
	u := usageOf(t, seat)
	if u.Reported || u.CostUSD != nil || u.InputTokens != 0 || u.OutputTokens != 0 || u.CacheReadTokens != 0 || u.CacheWriteTokens != 0 {
		t.Fatalf("no usage event must not invent usage: %+v", u)
	}
	if got := seat.Session.Output(); got != "done" {
		t.Fatalf("Output() = %q", got)
	}
}

// An invalid token figure is not a reported 0: a usage object with one cannot be
// summed without inventing a figure, so the report is unavailable as a whole.
func TestInvalidCodexTokenFigureMakesTheReportUnavailable(t *testing.T) {
	bin := codexJSONScript(t, `{"type":"turn.completed","usage":{"input_tokens":-10,"cached_input_tokens":8,"cache_write_input_tokens":2,"output_tokens":3,"cost_usd":1e999}}`, "done", true)
	seat := launchScriptedCodex(t, bin)
	u := usageOf(t, seat)
	if u.Reported {
		t.Fatalf("an invalid input token count was reported as a figure: %+v", u)
	}
	if u.InputTokens != 0 || u.OutputTokens != 0 || u.CacheReadTokens != 0 || u.CacheWriteTokens != 0 || u.CostUSD != nil {
		t.Fatalf("an unavailable report carries figures: %+v", u)
	}
}

// An invalid cost alone is an unknown cost: the token figures stand.
func TestInvalidCodexCostIsUnknownNotZero(t *testing.T) {
	bin := codexJSONScript(t, `{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":3,"cost_usd":1e999}}`, "done", true)
	seat := launchScriptedCodex(t, bin)
	u := usageOf(t, seat)
	if !u.Reported || u.InputTokens != 10 || u.OutputTokens != 3 || u.CostUSD != nil {
		t.Fatalf("usage = %+v", u)
	}
}

func TestPlainTranscriptFallbackStaysPlainWhenTheStreamIsNotJSON(t *testing.T) {
	bin, _ := scripted(t, "", false)
	d := codex.NewLive(codex.LiveConfig{BinaryPath: bin, Grace: 200 * time.Millisecond})
	seat := launch(t, d, harness.SeatSpec{Workdir: workdir(t), Authority: harness.Authority{ReadOnly: true}, Prompt: "the prompt"})
	out := seat.Session.Output()
	if !strings.Contains(out, "some transcript noise") || strings.Contains(out, `"type"`) {
		t.Fatalf("plain fallback changed: %q", out)
	}
	if u := usageOf(t, seat); u.Reported {
		t.Fatalf("plain output must not invent usage: %+v", u)
	}
}
