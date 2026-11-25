package core_test

import (
	"testing"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	. "github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/claude"
	"github.com/duchoang/wolong/internal/harness/codex"
)

// Acceptance 10 (core half): Core admits seats from capabilities + ledger authority only.
func TestAdmitSeatEnforcesCeilingAndWriteLease(t *testing.T) {
	v := New(t)
	writable := v.Task("CORE-90") // lease granted by the start gate
	// A read-only task (proj_b gate failed).
	gated, err := v.E.IngestSignal(bg, v.Signal(ConnB, contract.WorkRequested, "issue", "CORE-91"))
	must(t, err)

	builder := harness.Authority{WriteScope: []string{"src/"}, ToolAllowlist: []string{"read", "edit"}}
	must(t, v.E.AdmitSeat(bg, writable, claude.ID, builder))
	// codex cannot enforce a tool allowlist: refused, and the refusal is in the ledger.
	asErr(t, v.E.AdmitSeat(bg, writable, codex.ID, builder), core.KindDenied, "harness_ceiling")
	if v.Count(`SELECT COUNT(*) FROM events WHERE kind='seat.admit.denied' AND outcome='denied' AND task_id=?`, writable) != 1 {
		t.Fatal("ceiling refusal not recorded")
	}
	// A write seat on a task that holds no lease is refused regardless of harness.
	asErr(t, v.E.AdmitSeat(bg, gated.TaskID, claude.ID, harness.Authority{WriteScope: []string{"src/"}}), core.KindDenied, "no_write_authority")
	asErr(t, v.E.AdmitSeat(bg, gated.TaskID, claude.ID, harness.Authority{}), core.KindDenied, "no_write_authority") // unrestricted == may write
	// ...but a read-only scout is fine on both harnesses.
	must(t, v.E.AdmitSeat(bg, gated.TaskID, claude.ID, harness.Authority{ReadOnly: true}))
	must(t, v.E.AdmitSeat(bg, gated.TaskID, codex.ID, harness.Authority{ReadOnly: true}))
	asErr(t, v.E.AdmitSeat(bg, gated.TaskID, "no-such-driver", harness.Authority{ReadOnly: true}), core.KindInvalid, "unknown_driver")
	asErr(t, v.E.AdmitSeat(bg, "task_nope", claude.ID, harness.Authority{ReadOnly: true}), core.KindNotFound, "unknown_task")
	// Admission never launches: that is the runtime's job.
	if len(v.Claude.Launched())+len(v.Codex.Launched()) != 0 {
		t.Fatal("AdmitSeat must not launch")
	}
}
