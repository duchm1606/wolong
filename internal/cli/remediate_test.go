package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core/coretest"
	viewpkg "github.com/duchoang/wolong/internal/view"
)

const hostile = "innocent\nstatus: active (forged)\x1b[31mDECISION dec_forged\x1b[0m\r\x1b]0;pwned\a"

func assertNoTerminalInjection(t *testing.T, name, out string) {
	t.Helper()
	for _, bad := range []string{"\x1b", "\r", "\a"} {
		if strings.Contains(out, bad) {
			t.Fatalf("%s contains raw control byte %q:\n%q", name, bad, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "status: active (forged)") || strings.HasPrefix(trimmed, "DECISION dec_forged") {
			t.Fatalf("%s has a forged status line %q:\n%s", name, line, out)
		}
	}
}

// Item 5: untrusted ticket text cannot forge status lines or inject escapes.
func TestRenderEscapesUntrustedText(t *testing.T) {
	doc := viewpkg.Doc{
		Version:   viewpkg.Version,
		Principal: viewpkg.Principal{PrincipalID: "usr_x", PrincipalKind: "human"},
		Board: viewpkg.Board{Rows: []viewpkg.Row{{
			TaskID: "task_1", ProjectID: "proj_a", Status: "parked_needs_decision", LifecycleTier: "PARKED", Title: hostile,
			ExternalRef: viewpkg.ExternalRef{Kind: "issue", ID: hostile},
		}}},
		DecisionInbox: []viewpkg.InboxItem{{
			DecisionID: "dec_1", TaskID: "task_1", DecisionRevision: 1, EscalationKind: "needs_decision", AuthorityTier: "routine", Status: "open",
			Summary: hostile, Evidence: []string{hostile}, Choices: []viewpkg.Choice{{ChoiceID: "a", Label: hostile}}, DefaultChoiceID: "a", CostOfWaiting: hostile,
			PendingAmendments: []viewpkg.PendingAmendment{{AmendmentID: "amd_1", UntrustedText: hostile}},
		}},
		Details: map[string]viewpkg.TaskDetail{"task_1": {RecentEvents: []viewpkg.Event{{Seq: 1, Kind: "task.opened", Summary: hostile}}}},
	}

	var ps strings.Builder
	renderPS(&ps, doc)
	assertNoTerminalInjection(t, "ps", ps.String())
	if !strings.Contains(ps.String(), `\n`) || !strings.Contains(ps.String(), `\x1b[31m`) || !strings.Contains(ps.String(), "(untrusted)") {
		t.Fatalf("ps does not show escaped, labeled untrusted text:\n%s", ps.String())
	}

	for _, id := range []string{"dec_1", "task_1"} {
		var why strings.Builder
		if err := renderWhy(&why, doc, id); err != nil {
			t.Fatal(err)
		}
		assertNoTerminalInjection(t, "why "+id, why.String())
		for _, want := range []string{`\n`, `\x1b[31m`, "[untrusted]", "pending amendments:", "amd_1"} {
			if id == "dec_1" && !strings.Contains(why.String(), want) {
				t.Fatalf("why %s lacks %q:\n%s", id, want, why.String())
			}
		}
	}
}

func TestPrintableEscapesControlsButKeepsText(t *testing.T) {
	if got := printable("Not applied: closed as a\x1b[2J by usr via conn\nforged"); got != `Not applied: closed as a\x1b[2J by usr via conn\nforged` {
		t.Fatalf("printable=%q", got)
	}
	if got := printable("héllo 世界"); got != "héllo 世界" {
		t.Fatalf("printable mangled ordinary text: %q", got)
	}
}

// Item 2: the local token file issues a connector credential bound to conn_local.
func TestLocalTokenFileIssuesConnectorToken(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "ledger.db")
	f, path, err := ensureLocalTokenFile(db)
	if err != nil {
		t.Fatal(err)
	}
	if f.Connector.ConnectionID != localConnectionID || f.Connector.Token == "" {
		t.Fatalf("connector credential: %+v", f.Connector)
	}
	if f.Connector.Token == f.Human.Token || f.Connector.Token == f.Service.Token {
		t.Fatal("connector token reuses an Operator token")
	}
	if _, ok := f.tokenMap()[f.Connector.Token]; ok {
		t.Fatal("connector token is accepted as an Operator token")
	}
	if got := f.connectorTokenMap()[f.Connector.Token]; len(got) != 1 || got[0] != localConnectionID {
		t.Fatalf("connector binding: %v", got)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file %v mode %v", err, info)
	}
	again, _, err := ensureLocalTokenFile(db)
	if err != nil || again != f {
		t.Fatalf("token file is not stable across restarts: %v", err)
	}
}

// A token file written before connector credentials existed keeps its
// Operator tokens and gains a connector token on bootstrap; plain serve refuses it.
func TestLegacyTokenFileIsUpgradedOnBootstrap(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "ledger.db")
	legacy := `{"warning":"w","human":{"principalId":"usr_local_human","token":"human-tok"},"service":{"principalId":"svc_local_ingress","token":"service-tok"}}`
	path := tokenFilePath(db)
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareDaemon(context.Background(), db, daemonOptions{}); err == nil || !strings.Contains(err.Error(), "--bootstrap-local") {
		t.Fatalf("serve without bootstrap accepted a connector-less token file: %v", err)
	}
	f, _, err := ensureLocalTokenFile(db)
	if err != nil {
		t.Fatal(err)
	}
	if f.Human.Token != "human-tok" || f.Service.Token != "service-tok" || f.Connector.ConnectionID != localConnectionID || f.Connector.Token == "" {
		t.Fatalf("upgrade lost or missed credentials: %+v", f)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("upgraded token file mode: %v %v", err, info)
	}
	if _, err := readLocalTokenFile(path); err != nil {
		t.Fatalf("upgraded file does not validate: %v", err)
	}
}

// Item 6: the sweep raises decision_expired, never closes, and stops with its context.
func TestExpirySweepsRaiseAlertWithoutClosing(t *testing.T) {
	env := coretest.New(t)
	_, dec := env.Decision("CLI-EXP", contract.TierRoutine)
	env.Clk.Advance(25 * time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { runExpirySweeps(ctx, env.E, 10*time.Millisecond, io.Discard); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for env.Count(`SELECT COUNT(*) FROM alerts WHERE kind='decision_expired' AND subject_id=?`, dec) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("sweep never raised decision_expired")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if env.Str(`SELECT status FROM decisions WHERE decision_id=?`, dec) != "open" || env.Str(`SELECT closed_choice_id FROM decisions WHERE decision_id=?`, dec) != "" {
		t.Fatal("expiry closed or defaulted the decision")
	}
	time.Sleep(50 * time.Millisecond) // several more sweeps: still exactly one alert
	if n := env.Count(`SELECT COUNT(*) FROM alerts WHERE kind='decision_expired' AND subject_id=?`, dec); n != 1 {
		t.Fatalf("expiry alerts=%d, want 1", n)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("sweeper did not stop on context cancel")
	}
}

func writeSignalFile(t *testing.T, dir string, mut func(*contract.NormalizedSignal)) string {
	t.Helper()
	sig, err := sampleSignal()
	if err != nil {
		t.Fatal(err)
	}
	mut(&sig)
	raw, err := json.Marshal(sig)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "signal.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Item 6 end to end: the running daemon flags an expired decision and leaves it open.
func TestDaemonSweepsExpiredDecisions(t *testing.T) {
	tmp := t.TempDir()
	bin := buildWolong(t, tmp)
	dbPath := filepath.Join(tmp, "ledger.db")
	daemon := startDaemonWith(t, bin, dbPath, freeLocalAddr(t), "--decision-ttl", "300ms", "--expiry-interval", "100ms")
	tokens := readBootstrapTokens(t, dbPath)

	out := mustRunCLI(t, &strings.Builder{}, bin, "ingest-signal", "--sample", "--api", daemon.api, "--token", tokens.Connector.Token)
	decisionID := outputValue(t, out, "decisionId")

	deadline := time.Now().Add(8 * time.Second)
	for {
		_, raw, stderr := runCLI(t, bin, "ps", "--json", "--api", daemon.api, "--token", tokens.Human.Token)
		doc := decodePSJSON(t, raw)
		expired := false
		for _, a := range doc.Alerts {
			if a.Kind == "decision_expired" && a.SubjectID == decisionID {
				expired = true
			}
		}
		if expired {
			if len(doc.DecisionInbox) != 1 || doc.DecisionInbox[0].DecisionID != decisionID || doc.DecisionInbox[0].Status != "open" {
				t.Fatalf("expired decision is not still open in the inbox: %+v", doc.DecisionInbox)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon never raised decision_expired (stderr %q)\nalerts: %+v", stderr, doc.Alerts)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Item 5 end to end: hostile ticket text reaches ps and why only as escaped, labeled data.
func TestCompiledCLIEscapesHostileTicketText(t *testing.T) {
	tmp := t.TempDir()
	bin := buildWolong(t, tmp)
	dbPath := filepath.Join(tmp, "ledger.db")
	daemon := startDaemon(t, bin, dbPath, freeLocalAddr(t))
	tokens := readBootstrapTokens(t, dbPath)

	file := writeSignalFile(t, t.TempDir(), func(s *contract.NormalizedSignal) {
		s.UntrustedPayload.Title = hostile
		s.ExternalRef.ID = "ISSUE-" + hostile
	})
	out := mustRunCLI(t, &strings.Builder{}, bin, "ingest-signal", "--file", file, "--api", daemon.api, "--token", tokens.Connector.Token)
	taskID, decisionID := outputValue(t, out, "taskId"), outputValue(t, out, "decisionId")

	ps := mustRunCLI(t, &strings.Builder{}, bin, "ps", "--api", daemon.api, "--token", tokens.Human.Token)
	assertNoTerminalInjection(t, "ps", ps)
	for _, id := range []string{taskID, decisionID} {
		why := mustRunCLI(t, &strings.Builder{}, bin, "why", id, "--api", daemon.api, "--token", tokens.Human.Token)
		assertNoTerminalInjection(t, "why "+id, why)
		if !strings.Contains(why, `\x1b[31m`) || !strings.Contains(why, "[untrusted]") {
			t.Fatalf("why %s does not show escaped, labeled text:\n%s", id, why)
		}
	}
}
