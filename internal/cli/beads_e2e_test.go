package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/core"
)

// buildFakeBd compiles the beads adapter's testdata fixture. The test never
// resolves "bd" from PATH, so it needs neither bd nor Dolt.
func buildFakeBd(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "fakebd")
	cmd := exec.Command(goTool(), "build", "-o", bin, "./internal/connector/beads/testdata/fakebd")
	cmd.Dir = filepath.Clean(filepath.Join(mustGetwd(t), "..", ".."))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build fakebd: %v\n%s", err, out)
	}
	return bin
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return wd
}

type fakeBdState struct {
	Issues []struct {
		ID       string            `json:"id"`
		Status   string            `json:"status"`
		Metadata map[string]string `json:"metadata"`
		Comments []struct {
			ID     string `json:"id"`
			Author string `json:"author"`
			Text   string `json:"text"`
		} `json:"comments"`
	} `json:"issues"`
}

func readFakeBd(t *testing.T, dir string) fakeBdState {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, ".beads-fake.json"))
	if err != nil {
		t.Fatal(err)
	}
	var st fakeBdState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func rowCount(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestBeadsBidirectionalEndToEnd runs a real Core and HTTP API, the compiled
// `wolong worker --adapter beads` process and a fake bd binary. An issue created
// in bd becomes a Core task; Core's decision prompt and status card are written
// back through bd as marked comments; the next poll reads those comments back
// and Core's echo filter suppresses them, while a human comment on the very same
// issue is ingested as evidence.
func TestBeadsBidirectionalEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	bin := buildWolong(t, tmp)
	fakebd := buildFakeBd(t, tmp)
	bdDir := filepath.Join(tmp, "beads-db")
	if err := os.Mkdir(bdDir, 0o700); err != nil {
		t.Fatal(err)
	}
	runBd := func(args ...string) {
		t.Helper()
		cmd := exec.Command(fakebd, args...)
		cmd.Dir = bdDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fakebd %v: %v\n%s", args, err, out)
		}
	}
	// The fixture has no create command; seed its state file directly.
	now := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	seedState := `{"nextComment":1,"issues":[{"id":"bd-1","title":"Login is broken","description":"Users cannot log in.","status":"open","created_by":"alice","created_at":"` + now + `","updated_at":"` + now + `"}]}`
	if err := os.WriteFile(filepath.Join(bdDir, ".beads-fake.json"), []byte(seedState), 0o600); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(tmp, "ledger.db")
	ctx := context.Background()
	parts, err := prepareDaemon(ctx, dbPath, daemonOptions{bootstrap: true, hosts: defaultHostOptions()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { parts.close() })
	// Decisions for this connection are delivered to the beads issue bd-1.
	issueTarget := "bd-1"
	if err := parts.engine.BindConnection(ctx, core.Caller{PrincipalID: localHumanPrincipal}, core.ConnectionBinding{
		ConnectionID: localConnectionID, ConnectorType: localConnectorType, ProjectID: localProjectID, ExternalTenantID: localTenantID,
		Enabled: true, PrimaryDecisionChannel: true, TargetChannelID: &issueTarget,
	}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(parts.handler)
	t.Cleanup(srv.Close)
	tok := readBootstrapTokens(t, dbPath)
	db := parts.store.DB()

	w := startWorker(t, bin, "--api", srv.URL, "--token", tok.Connector.Token, "--connection", localConnectionID,
		"--poll-interval", "50ms", "--adapter", "beads", "--bd-path", fakebd, "--bd-dir", bdDir, "--bd-actor", "wolong")

	// 1. Inbound: the bd issue becomes exactly one Core task (via the issue ref).
	waitFor(t, 20*time.Second, "bd issue ingested as a Core task", func() bool {
		return rowCount(t, db, `SELECT COUNT(*) FROM task_refs WHERE ref_kind='issue' AND ref_id='bd-1'`) == 1
	})
	var taskID string
	if err := db.QueryRow(`SELECT task_id FROM task_refs WHERE ref_kind='issue' AND ref_id='bd-1'`).Scan(&taskID); err != nil {
		t.Fatal(err)
	}

	// 2. Outbound: the decision prompt and the status card reach bd.
	var promptComment, receiptKey string
	waitFor(t, 20*time.Second, "decision prompt delivered as a bd comment", func() bool {
		for _, i := range readFakeBd(t, bdDir).Issues {
			for _, c := range i.Comments {
				if strings.Contains(c.Text, "Grant write authority") && strings.Contains(c.Text, "[wolong:deliveryKey=") {
					promptComment = c.ID
					if c.Author != "wolong" {
						t.Fatalf("decision comment author %q, want the configured actor", c.Author)
					}
				}
			}
		}
		return promptComment != ""
	})
	waitFor(t, 20*time.Second, "delivery receipt carrying the bd comment id", func() bool {
		err := db.QueryRow(`SELECT delivery_key FROM delivery_receipts WHERE connection_id=? AND status='delivered' AND external_message_id=?`, localConnectionID, promptComment).Scan(&receiptKey)
		return err == nil
	})
	if !strings.HasPrefix(receiptKey, "del_") {
		t.Fatalf("decision receipt key %q", receiptKey)
	}
	waitFor(t, 20*time.Second, "status card written to bd metadata", func() bool {
		for _, i := range readFakeBd(t, bdDir).Issues {
			if strings.Contains(i.Metadata["wolong_status_card"], "[wolong:deliveryKey=wb_"+taskID+"_status_") {
				return true
			}
		}
		return false
	})

	// 3. Echo suppression: the next polls read the prompt comment back with its
	// externalMessageId and originDeliveryKey; Core files it as an echo.
	echoSource := "bd:bd-1:comment:" + promptComment
	waitFor(t, 20*time.Second, "echo of the prompt comment filtered by Core", func() bool {
		return rowCount(t, db, `SELECT COUNT(*) FROM events WHERE kind='signal.echo_filtered' AND detail LIKE ?`, "%"+echoSource+"%") == 1
	})
	if n := rowCount(t, db, `SELECT COUNT(*) FROM task_evidence WHERE task_id=? AND source_event_id=? AND kind='observation'`, taskID, echoSource); n != 1 {
		t.Fatalf("echo not stored as a non-triggering observation: %d", n)
	}
	if n := rowCount(t, db, `SELECT COUNT(*) FROM task_evidence WHERE task_id=? AND source_event_id=? AND kind='signal'`, taskID, echoSource); n != 0 {
		t.Fatalf("echo stored as triggering evidence: %d", n)
	}

	// 4. The same issue is not muted: a human comment on bd-1 IS ingested.
	runBd("comments", "add", "bd-1", "Please go ahead, I checked the logs.", "--author", "alice")
	var humanComment string
	for _, i := range readFakeBd(t, bdDir).Issues {
		for _, c := range i.Comments {
			if c.Author == "alice" {
				humanComment = c.ID
			}
		}
	}
	if humanComment == "" {
		t.Fatal("human comment was not written")
	}
	humanSource := "bd:bd-1:comment:" + humanComment
	waitFor(t, 20*time.Second, "human comment ingested as evidence", func() bool {
		return rowCount(t, db, `SELECT COUNT(*) FROM task_evidence WHERE task_id=? AND source_event_id=? AND kind='signal'`, taskID, humanSource) == 1
	})
	if n := rowCount(t, db, `SELECT COUNT(*) FROM events WHERE kind='signal.echo_filtered' AND detail LIKE ?`, "%"+humanSource+"%"); n != 0 {
		t.Fatalf("human comment was filtered as an echo")
	}

	// 5. No loop: with nothing changing, the ledger stops growing. One task and
	// one decision remain, and every Core-written comment still has exactly one
	// matching receipt.
	time.Sleep(600 * time.Millisecond)
	settled := rowCount(t, db, `SELECT COUNT(*) FROM events`)
	time.Sleep(1200 * time.Millisecond)
	if after := rowCount(t, db, `SELECT COUNT(*) FROM events`); after != settled {
		t.Fatalf("ledger still growing with an idle bd (%d -> %d): echo loop", settled, after)
	}
	if n := rowCount(t, db, `SELECT COUNT(*) FROM tasks`); n != 1 {
		t.Fatalf("tasks=%d, want 1", n)
	}
	if n := rowCount(t, db, `SELECT COUNT(*) FROM decisions`); n != 1 {
		t.Fatalf("decisions=%d, want 1", n)
	}
	bdComments := 0
	for _, i := range readFakeBd(t, bdDir).Issues {
		bdComments += len(i.Comments)
	}
	if bdComments != 2 { // the decision prompt + alice's comment; the status card is metadata
		t.Fatalf("bd holds %d comments, want 2 (a feedback loop would add more)", bdComments)
	}

	// 6. Resolving the decision writes the new status card back; still no loop.
	var decisionID string
	if err := db.QueryRow(`SELECT decision_id FROM decisions LIMIT 1`).Scan(&decisionID); err != nil {
		t.Fatal(err)
	}
	if _, err := parts.engine.ResolveDecision(ctx, core.Caller{PrincipalID: localHumanPrincipal}, core.ResolveRequest{DecisionID: decisionID, ExpectedDecisionRevision: 1, ChoiceID: core.ChoiceKeepReadOnly}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "second status card written to bd", func() bool {
		for _, i := range readFakeBd(t, bdDir).Issues {
			if strings.Contains(i.Metadata["wolong_status_card"], "[wolong:deliveryKey=wb_"+taskID+"_status_2]") ||
				strings.Contains(i.Metadata["wolong_status_card"], "[wolong:deliveryKey=wb_"+taskID+"_status_3]") {
				return true
			}
		}
		return false
	})

	if err := w.finish(syscall.SIGTERM, 5*time.Second); err != nil || !strings.Contains(w.stdout.String(), "wolong worker stopped") {
		t.Fatalf("worker did not stop cleanly: %v\n%s\n%s", err, w.stdout.String(), w.stderr.String())
	}
}

func TestWorkerBeadsFlagValidation(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"bd-dir is not a directory", []string{"worker", "--token", "t", "--connection", "c", "--adapter", "beads", "--bd-dir", "/nonexistent/wolong-bd"}, "--bd-dir"},
		{"unknown adapter lists beads", []string{"worker", "--token", "t", "--connection", "c", "--adapter", "slack"}, `"beads"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out, errb lockedBuffer
			if code := Run(c.args, &out, &errb); code != 2 || !strings.Contains(errb.String(), c.want) {
				t.Fatalf("exit %d, stderr %q (want 2 containing %q)", code, errb.String(), c.want)
			}
		})
	}
}
