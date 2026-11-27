package claude_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/claude"
	"github.com/duchoang/wolong/internal/harness/proc/proctest"
)

// claudeScript is a fake CLI that consumes its prompt and prints the exact
// structured output a test gives it. It never reaches a real Claude binary.
func claudeScript(t *testing.T, output string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "claude")
	script := "#!/bin/sh\ncat >/dev/null\ncat <<'WOLONG_CLAUDE_OUT'\n" + output + "\nWOLONG_CLAUDE_OUT\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func launchScriptedClaude(t *testing.T, bin string) harness.Seat {
	t.Helper()
	d := claude.NewLive(claude.LiveConfig{BinaryPath: bin, Grace: 200 * time.Millisecond})
	return launch(t, d, harness.SeatSpec{Workdir: t.TempDir(), Prompt: "review this"})
}

func usageOf(t *testing.T, seat harness.Seat) harness.Usage {
	t.Helper()
	r, ok := seat.Session.(harness.UsageReporter)
	if !ok {
		t.Fatalf("%T does not implement harness.UsageReporter", seat.Session)
	}
	return r.Usage()
}

func TestStreamJSONOutputIsAssistantTextAndResultUsageIsReported(t *testing.T) {
	bin := claudeScript(t, `{"type":"system","subtype":"init","model":"claude-sonnet-5"}
{"type":"user","message":{"role":"user","content":[{"type":"text","text":"review this"}]}}
{"type":"assistant","message":{"model":"claude-sonnet-5","content":[{"type":"text","text":"intermediate note"}],"usage":{"input_tokens":1,"output_tokens":2}}}
{"type":"result","subtype":"success","result":"VERDICT: CLEAN\nASSUMPTION: the parser sees text","total_cost_usd":0.0256444,"usage":{"input_tokens":2,"output_tokens":17,"cache_read_input_tokens":11352,"cache_creation_input_tokens":5835},"modelUsage":{"claude-sonnet-5":{"inputTokens":2,"outputTokens":17,"cacheReadInputTokens":11352,"cacheCreationInputTokens":5835,"costUSD":0.0256444}}}`)
	seat := launchScriptedClaude(t, bin)

	if got := seat.Session.Output(); got != "VERDICT: CLEAN\nASSUMPTION: the parser sees text" {
		t.Fatalf("Output() = %q, want only the result's assistant text", got)
	}
	u := usageOf(t, seat)
	if !u.Reported || u.InputTokens != 2 || u.OutputTokens != 17 || u.CacheReadTokens != 11352 || u.CacheWriteTokens != 5835 {
		t.Fatalf("usage = %+v", u)
	}
	if u.CostUSD == nil || *u.CostUSD != 0.0256444 {
		t.Fatalf("cost = %v", u.CostUSD)
	}
	if u.Model != "claude-sonnet-5" {
		t.Fatalf("model = %q", u.Model)
	}
}

func TestSingleJSONResultIsParsedAndMissingCostStaysUnknown(t *testing.T) {
	bin := claudeScript(t, `{
  "type": "result",
  "subtype": "success",
  "result": "done",
  "usage": {"input_tokens": 3, "output_tokens": 5, "cache_read_input_tokens": 7, "cache_creation_input_tokens": 11},
  "modelUsage": {"claude-opus": {"inputTokens": 3, "outputTokens": 5, "cacheReadInputTokens": 7, "cacheCreationInputTokens": 11}}
}`)
	seat := launchScriptedClaude(t, bin)
	if got := seat.Session.Output(); got != "done" {
		t.Fatalf("Output() = %q", got)
	}
	u := usageOf(t, seat)
	if !u.Reported || u.InputTokens != 3 || u.OutputTokens != 5 || u.CacheReadTokens != 7 || u.CacheWriteTokens != 11 {
		t.Fatalf("usage = %+v", u)
	}
	if u.CostUSD != nil {
		t.Fatalf("a missing cost is unknown, not zero: %v", *u.CostUSD)
	}
	if u.Model != "claude-opus" {
		t.Fatalf("model = %q", u.Model)
	}
}

func TestPlainTextOutputPassesThroughWithUsageUnreported(t *testing.T) {
	d, _ := fake(t, proctest.BehaviorOK, nil)
	seat := launch(t, d, harness.SeatSpec{Workdir: t.TempDir(), Prompt: "p"})
	if got := seat.Session.Output(); got != "fake-ok\n" {
		t.Fatalf("plain output changed: %q", got)
	}
	u := usageOf(t, seat)
	if u.Reported || u.CostUSD != nil || u.InputTokens != 0 || u.OutputTokens != 0 || u.CacheReadTokens != 0 || u.CacheWriteTokens != 0 {
		t.Fatalf("plain text must not invent usage: %+v", u)
	}
}

func TestInvalidFiguresAreIgnoredAndAnExplicitZeroCostIsKept(t *testing.T) {
	cases := []struct {
		name     string
		usage    string
		cost     string
		wantCost *float64
	}{
		{"negative figures", `{"input_tokens":-4,"output_tokens":6,"cache_read_input_tokens":-7,"cache_creation_input_tokens":8}`, `-0.1`, nil},
		{"overflow cost", `{"input_tokens":4,"output_tokens":6}`, `1e999`, nil},
		{"explicit zero cost", `{"input_tokens":4,"output_tokens":6}`, `0`, ptr(0)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := `{"type":"result","subtype":"success","result":"done","total_cost_usd":` + tc.cost + `,"usage":` + tc.usage + `,"model":"claude-test"}`
			seat := launchScriptedClaude(t, claudeScript(t, out))
			u := usageOf(t, seat)
			if !u.Reported {
				t.Fatal("a result usage object was not reported")
			}
			if u.InputTokens < 0 || u.OutputTokens < 0 || u.CacheReadTokens < 0 || u.CacheWriteTokens < 0 {
				t.Fatalf("negative figures leaked: %+v", u)
			}
			if tc.wantCost == nil {
				if u.CostUSD != nil {
					t.Fatalf("invalid cost became %v", *u.CostUSD)
				}
			} else if u.CostUSD == nil || *u.CostUSD != *tc.wantCost {
				t.Fatalf("cost = %v, want %v", u.CostUSD, *tc.wantCost)
			}
			if u.Model != "claude-test" {
				t.Fatalf("model = %q", u.Model)
			}
		})
	}
}

func ptr(f float64) *float64 { return &f }

func TestUsageOutputDoesNotIncludeStderrNoiseOrPromptEchoWhenStructured(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "claude")
	script := `#!/bin/sh
cat >/dev/null
printf '%s\n' 'warning on stderr' >&2
printf '%s\n' '{"type":"result","subtype":"success","result":"VERDICT: CLEAN","usage":{"input_tokens":1,"output_tokens":2}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	seat := launchScriptedClaude(t, bin)
	if got := seat.Session.Output(); got != "VERDICT: CLEAN" {
		t.Fatalf("Output() = %q", got)
	}
	if strings.Contains(seat.Session.Output(), "review this") {
		t.Fatal("the prompt echo leaked into the assistant text")
	}
}
