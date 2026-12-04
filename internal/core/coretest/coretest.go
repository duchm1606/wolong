// Package coretest is the shared fixture for Core and view tests: an Engine
// over a local ledger with stub harness drivers, a fake clock, two projects
// and a small cast of principals. It makes no network or process calls.
package coretest

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/claude"
	"github.com/duchoang/wolong/internal/harness/codex"
	"github.com/duchoang/wolong/internal/store"
)

// Clock is a settable fake clock.
type Clock struct {
	mu sync.Mutex
	t  time.Time
}

// Now implements the Engine clock.
func (c *Clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }

// Advance moves the clock forward.
func (c *Clock) Advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// Principals and projects of the fixture.
const (
	Alice  = "usr_alice" // human; all tiers in both projects
	Bob    = "usr_bob"   // human; routine only
	Lead   = "svc_lead"  // service; granted every tier on purpose: kind must still deny
	Carol  = "usr_carol" // human; no grants
	ProjA  = "proj_a"    // autostarts work_requested
	ProjB  = "proj_b"    // no start policy: every new task fails the gate
	ConnA  = "conn_a"    // proj_a primary decision channel
	ConnM  = "conn_m"    // proj_a mirror channel
	ConnB  = "conn_b"    // proj_b primary decision channel
	Tenant = "tenant_1"
)

// Env is one fixture instance.
type Env struct {
	T      *testing.T
	St     *store.Store
	E      *core.Engine
	Clk    *Clock
	Reg    *harness.Registry
	Claude *harness.Stub
	Codex  *harness.Stub
	mu     sync.Mutex
	seq    int
}

// New builds a fixture over an in-memory ledger.
func New(t *testing.T) *Env {
	t.Helper()
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return setup(t, st)
}

// NewFile builds a fixture over a file ledger at dir.
func NewFile(t *testing.T, dir string) *Env {
	t.Helper()
	st, err := store.Open(filepath.Join(dir, "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return setup(t, st)
}

// Reopen closes the ledger file and reopens it with a fresh Engine, as after a restart.
func (v *Env) Reopen(dir string) *Env {
	v.T.Helper()
	if err := v.St.Close(); err != nil {
		v.T.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "ledger.db"))
	if err != nil {
		v.T.Fatal(err)
	}
	v.T.Cleanup(func() { st.Close() })
	n := &Env{T: v.T, St: st, Clk: v.Clk, Reg: v.Reg, Claude: v.Claude, Codex: v.Codex}
	n.E = core.New(st, core.Options{Now: v.Clk.Now, Harnesses: v.Reg})
	return n
}

func setup(t *testing.T, st *store.Store) *Env {
	ctx := context.Background()
	clk := &Clock{t: time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)}
	reg := harness.NewRegistry()
	cl, cx := claude.New(), codex.New()
	must(t, reg.Register(cl))
	must(t, reg.Register(cx))
	v := &Env{T: t, St: st, Clk: clk, Reg: reg, Claude: cl, Codex: cx}
	v.E = core.New(st, core.Options{Now: clk.Now, Harnesses: reg})

	must(t, st.PutPrincipal(ctx, Alice, contract.PrincipalHuman, "Alice"))
	must(t, st.PutPrincipal(ctx, Bob, contract.PrincipalHuman, "Bob"))
	must(t, st.PutPrincipal(ctx, Lead, contract.PrincipalService, "Lead"))
	must(t, st.PutPrincipal(ctx, Carol, contract.PrincipalHuman, "Carol"))
	all := []contract.AuthorityTier{contract.TierRoutine, contract.TierIrreversible, contract.TierPolicyLoosen}
	for _, p := range []string{ProjA, ProjB} {
		must(t, st.PutGrant(ctx, Alice, p, all...))
		must(t, st.PutGrant(ctx, Bob, p, contract.TierRoutine))
		must(t, st.PutGrant(ctx, Lead, p, all...))
	}
	a := core.Caller{PrincipalID: Alice}
	must(t, v.E.BindConnection(ctx, a, core.ConnectionBinding{ConnectionID: ConnA, ConnectorType: "typeX", ProjectID: ProjA, ExternalTenantID: Tenant, Enabled: true, PrimaryDecisionChannel: true}))
	must(t, v.E.BindConnection(ctx, a, core.ConnectionBinding{ConnectionID: ConnM, ConnectorType: "typeY", ProjectID: ProjA, ExternalTenantID: "tenant_2", Enabled: true, MirrorDecisionStatus: true}))
	must(t, v.E.BindConnection(ctx, a, core.ConnectionBinding{ConnectionID: ConnB, ConnectorType: "typeX", ProjectID: ProjB, ExternalTenantID: Tenant, Enabled: true, PrimaryDecisionChannel: true}))
	for _, c := range []string{ConnA, ConnB} {
		must(t, v.E.BindIdentity(ctx, a, c, "U_ALICE", Alice))
		must(t, v.E.BindIdentity(ctx, a, c, "U_BOB", Bob))
	}
	must(t, v.E.SetStartPolicy(ctx, a, ProjA, []contract.SignalKind{contract.WorkRequested}, true))
	must(t, v.E.RegisterHost(ctx, "host_local", "local", 4, 8))
	return v
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Ts formats the clock as an RFC3339 timestamp.
func (v *Env) Ts() string { return v.Clk.Now().UTC().Format(time.RFC3339) }

// Signal builds a platform-verified, human NormalizedSignal with a fresh sourceEventId.
func (v *Env) next() int { v.mu.Lock(); defer v.mu.Unlock(); v.seq++; return v.seq }

func (v *Env) Signal(conn string, kind contract.SignalKind, refKind, refID string, mut ...func(*contract.NormalizedSignal)) contract.NormalizedSignal {
	n := v.next()
	s := contract.NormalizedSignal{
		SchemaVersion: 1, EnvelopeType: contract.EnvelopeNormalizedSignal, ConnectionID: conn,
		SourceEventID: fmt.Sprintf("evt_%d", n), OccurredAt: v.Ts(), ReceivedAt: v.Ts(),
		ExternalRef:      contract.ExternalRef{Kind: refKind, ID: refID, URL: "https://example.invalid/" + refID},
		SignalKind:       kind,
		Actor:            contract.Actor{ExternalActorID: "ext_reporter", VerifiedByPlatform: true},
		UntrustedPayload: contract.UntrustedPayload{Title: "title " + refID, Body: "body"},
	}
	for _, m := range mut {
		m(&s)
	}
	return s
}

// Structured builds a structured_choice reply.
func (v *Env) Structured(conn, decisionID, deliveryKey, choice, actor string) contract.DecisionReply {
	n := v.next()
	return contract.DecisionReply{
		SchemaVersion: 1, EnvelopeType: contract.EnvelopeDecisionReply, ConnectionID: conn, SourceEventID: fmt.Sprintf("rep_%d", n),
		DeliveryKey: deliveryKey, OccurredAt: v.Ts(), ReceivedAt: v.Ts(), DecisionID: decisionID,
		ReplyMode: contract.ReplyStructuredChoice, ChoiceID: &choice,
		Actor: contract.Actor{ExternalActorID: actor, VerifiedByPlatform: true},
	}
}

// FreeText builds a free_text reply (choiceId always null).
func (v *Env) FreeText(conn, decisionID, deliveryKey, text, actor string) contract.DecisionReply {
	r := v.Structured(conn, decisionID, deliveryKey, "", actor)
	r.ReplyMode, r.ChoiceID, r.UntrustedText = contract.ReplyFreeText, nil, &text
	return r
}

// Choices is the standard two-choice packet.
func Choices() []contract.Choice {
	return []contract.Choice{{ChoiceID: "opt_keep", Label: "1. Keep"}, {ChoiceID: "opt_drop", Label: "2. Drop"}}
}

// Task opens a write-granted task in proj_a via an autostart signal.
func (v *Env) Task(refID string) string {
	v.T.Helper()
	r, err := v.E.IngestSignal(context.Background(), v.Signal(ConnA, contract.WorkRequested, "issue", refID))
	must(v.T, err)
	if !r.Created || !r.WriteAuthority {
		v.T.Fatalf("fixture task %s: %+v", refID, r)
	}
	return r.TaskID
}

// Decision has the Lead open a decision on a fresh proj_a task.
func (v *Env) Decision(refID string, tier contract.AuthorityTier) (taskID, decisionID string) {
	v.T.Helper()
	taskID = v.Task(refID)
	ref, err := v.E.OpenDecision(context.Background(), core.Caller{PrincipalID: Lead}, core.OpenDecisionRequest{
		TaskID: taskID, Escalation: contract.EscalationNeedsDecision, Tier: tier, Summary: "Keep v1 compat?",
		Evidence: []string{"tests/webhook.spec.ts:84"}, Choices: Choices(), DefaultChoiceID: "opt_keep", CostOfWaiting: "blocks merge",
	})
	must(v.T, err)
	return taskID, ref.DecisionID
}

// PrimaryKey is the primary deliveryKey of a decision revision.
func PrimaryKey(decisionID string, rev int) string {
	return fmt.Sprintf("del_%s_r%d_primary", decisionID, rev)
}

// Count runs a COUNT query.
func (v *Env) Count(q string, args ...any) int {
	v.T.Helper()
	var n int
	if err := v.St.DB().QueryRow(q, args...).Scan(&n); err != nil {
		v.T.Fatal(err)
	}
	return n
}

// Str runs a single-string query ("" for NULL/no rows).
func (v *Env) Str(q string, args ...any) string {
	v.T.Helper()
	var s sql.NullString
	err := v.St.DB().QueryRow(q, args...).Scan(&s)
	if err != nil && err != sql.ErrNoRows {
		v.T.Fatal(err)
	}
	return s.String
}

// EnableSLP reports the squad runner capability on host (as that host's runner
// does on every heartbeat): without it the host is pipeline-only.
func (v *Env) EnableSLP(host string) {
	v.T.Helper()
	_, err := v.E.HostHeartbeat(context.Background(), host, contract.HostHeartbeat{RunnerKinds: []string{string(contract.RunnerPipeline), string(contract.RunnerSLP)}})
	must(v.T, err)
}

// SLPTask opens a write-granted squad task in proj_a via an autostart signal.
// The squad-capable host must already be enabled (EnableSLP) for it to be placed.
func (v *Env) SLPTask(refID string) string {
	v.T.Helper()
	r, err := v.E.IngestSignal(context.Background(), v.Signal(ConnA, contract.WorkRequested, "issue", refID, func(s *contract.NormalizedSignal) { s.RunnerKind = contract.RunnerSLP }))
	must(v.T, err)
	if !r.Created || !r.WriteAuthority {
		v.T.Fatalf("fixture squad task %s: %+v", refID, r)
	}
	return r.TaskID
}
