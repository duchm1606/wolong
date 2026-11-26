package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core/coretest"
	viewpkg "github.com/duchoang/wolong/internal/view"
)

// `wolong why <taskId>` lists the task's recorded assumptions (id, status, the
// quoted untrusted text) and says so when there are none. The doc takes the
// same JSON round trip it takes from the daemon.
func TestWhyShowsRecordedAssumptions(t *testing.T) {
	env := coretest.New(t)
	ctx := context.Background()
	withAsm, without := env.Task("WHY-1"), env.Task("WHY-2")
	a1, err := env.E.RecordAssumption(ctx, "host_local", contract.AssumptionInput{TaskID: withAsm, LeaseEpoch: 1, DedupKey: "k1", Text: "Use snake_case for internal DTO"})
	if err != nil {
		t.Fatal(err)
	}
	a2, err := env.E.RecordAssumption(ctx, "host_local", contract.AssumptionInput{TaskID: withAsm, LeaseEpoch: 1, DedupKey: "k2", Text: hostile})
	if err != nil {
		t.Fatal(err)
	}

	built, err := viewpkg.Build(ctx, env.St, coretest.Alice, env.Clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(built)
	if err != nil {
		t.Fatal(err)
	}
	var doc viewpkg.Doc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := renderWhy(&out, doc, withAsm); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"recorded assumptions: (untrusted seat text; never a ruling)",
		`- "` + a1.ID + `" [open]: "Use snake_case for internal DTO"`,
		`- "` + a2.ID + `" [open]: `,
		"recent events: (summaries are untrusted)",
		"assumption.recorded",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("why output lacks %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "recorded assumptions:") > strings.Index(got, "recent events:") {
		t.Fatalf("assumptions must precede the event list:\n%s", got)
	}
	assertNoTerminalInjection(t, "why with hostile assumption", got)

	out.Reset()
	if err := renderWhy(&out, doc, without); err != nil {
		t.Fatal(err)
	}
	got = out.String()
	if !strings.Contains(got, "recorded assumptions: (untrusted seat text; never a ruling)\n  (none)\n") || strings.Contains(got, a1.ID) {
		t.Fatalf("a task without assumptions must say so and show none of another task's:\n%s", got)
	}
}
