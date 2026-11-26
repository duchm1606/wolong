package beads

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/connector"
	"github.com/duchoang/wolong/internal/contract"
)

// fakeBd is the compiled testdata/fakebd fixture. No test in this package ever
// resolves "bd" from PATH, so the suite needs neither bd nor Dolt.
var fakeBd string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fakebd-")
	if err != nil {
		panic(err)
	}
	fakeBd = filepath.Join(dir, "fakebd")
	gobin := "go"
	if root := runtime.GOROOT(); root != "" {
		if c := filepath.Join(root, "bin", "go"); fileExists(c) {
			gobin = c
		}
	}
	out, err := exec.Command(gobin, "build", "-o", fakeBd, "./testdata/fakebd").CombinedOutput()
	if err != nil {
		os.Stderr.WriteString("building fakebd: " + err.Error() + "\n" + string(out))
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// seed writes the fixture's state file in dir.
type seedIssue struct {
	ID, Title, Description, Status, CreatedBy string
	Labels                                    []string
	Comments                                  []seedComment
	UpdatedAt                                 time.Time
}

type seedComment struct {
	ID, Author, Text string
	At               time.Time
}

func seed(t *testing.T, dir string, issues ...seedIssue) {
	t.Helper()
	type comment struct {
		ID        string    `json:"id"`
		IssueID   string    `json:"issue_id"`
		Author    string    `json:"author"`
		Text      string    `json:"text"`
		CreatedAt time.Time `json:"created_at"`
	}
	type issue struct {
		ID          string    `json:"id"`
		Title       string    `json:"title"`
		Description string    `json:"description,omitempty"`
		Status      string    `json:"status,omitempty"`
		CreatedBy   string    `json:"created_by,omitempty"`
		CreatedAt   time.Time `json:"created_at"`
		UpdatedAt   time.Time `json:"updated_at"`
		Labels      []string  `json:"labels,omitempty"`
		Comments    []comment `json:"comments,omitempty"`
	}
	st := struct {
		Issues      []issue `json:"issues"`
		NextComment int     `json:"nextComment"`
	}{NextComment: 1000}
	for _, i := range issues {
		out := issue{ID: i.ID, Title: i.Title, Description: i.Description, Status: i.Status, CreatedBy: i.CreatedBy, CreatedAt: i.UpdatedAt, UpdatedAt: i.UpdatedAt, Labels: i.Labels}
		if out.UpdatedAt.IsZero() {
			out.CreatedAt = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			out.UpdatedAt = out.CreatedAt
		}
		for _, c := range i.Comments {
			out.Comments = append(out.Comments, comment{ID: c.ID, IssueID: i.ID, Author: c.Author, Text: c.Text, CreatedAt: c.At})
		}
		st.Issues = append(st.Issues, out)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".beads-fake.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func newAdapter(t *testing.T, mutate ...func(*Config)) (*Adapter, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := Config{BdPath: fakeBd, Dir: dir, ConnectionID: "conn_beads", ProjectID: "proj", Actor: "wolong"}
	for _, m := range mutate {
		m(&cfg)
	}
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return a, dir
}

func poll(t *testing.T, a *Adapter, cursor string) ([]contract.NormalizedSignal, string) {
	t.Helper()
	sigs, next, err := a.Poll(context.Background(), cursor)
	if err != nil {
		t.Fatal(err)
	}
	return sigs, next
}

func find(sigs []contract.NormalizedSignal, id string) *contract.NormalizedSignal {
	for i := range sigs {
		if sigs[i].SourceEventID == id || sigs[i].ExternalMessageID == id {
			return &sigs[i]
		}
	}
	return nil
}

func TestNewDefaultsAndValidation(t *testing.T) {
	a, err := New(Config{ConnectionID: "c"})
	if err != nil {
		t.Fatal(err)
	}
	if a.cfg.BdPath != "bd" || a.cfg.Actor != "wolong" {
		t.Fatalf("defaults: %+v", a.cfg)
	}
	if _, err := New(Config{}); err == nil {
		t.Fatal("empty ConnectionID accepted")
	}
	m := a.Manifest()
	if m.ConnectorType != "beads" || !m.Reconcilable(contract.ActionPostComment) || !m.Idempotent(contract.ActionUpsertStatusCard) || m.Idempotent(contract.ActionPostComment) {
		t.Fatalf("manifest: %+v", m)
	}
	if err := m.CapabilityManifest.Validate(); err != nil {
		t.Fatalf("manifest does not validate: %v", err)
	}
}

func TestPollEmitsBacklogThenOnlyChanges(t *testing.T) {
	a, dir := newAdapter(t)
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	seed(t, dir, seedIssue{
		ID: "bd-1", Title: "Fix login", Description: "login fails", Status: "open", CreatedBy: "alice", UpdatedAt: base,
		Labels:   []string{"wolong"},
		Comments: []seedComment{{ID: "c1", Author: "alice", Text: "first", At: base}},
	})
	sigs, cur := poll(t, a, "")
	if len(sigs) != 2 {
		t.Fatalf("backlog signals: %+v", sigs)
	}
	issue := find(sigs, "bd:bd-1:issue:2026-03-01T10:00:00Z")
	if issue == nil || issue.SignalKind != contract.WorkRequested || issue.ExternalRef.Kind != "issue" || issue.ExternalRef.ID != "bd-1" ||
		issue.UntrustedPayload.Title != "Fix login" || issue.UntrustedPayload.Body != "login fails" || issue.Actor.IsSelfBot || issue.Actor.ExternalActorID != "alice" {
		t.Fatalf("issue signal: %+v", issue)
	}
	if issue.ConnectionID != "conn_beads" || issue.SchemaVersion != contract.SchemaVersion || issue.EnvelopeType != contract.EnvelopeNormalizedSignal {
		t.Fatalf("issue envelope: %+v", issue)
	}
	c := find(sigs, "bd:bd-1:comment:c1")
	if c == nil || c.ExternalMessageID != "c1" || c.ExternalRef.Kind != "comment" || c.ExternalRef.ParentRef == nil || c.ExternalRef.ParentRef.ID != "bd-1" || c.UntrustedPayload.Body != "first" {
		t.Fatalf("comment signal: %+v", c)
	}

	// Nothing changed: nothing emitted.
	again, cur2 := poll(t, a, cur)
	if len(again) != 0 {
		t.Fatalf("idle poll emitted %+v", again)
	}
	if cur2 != cur {
		t.Fatalf("cursor drifted without a change:\n%s\n%s", cur, cur2)
	}

	// A new comment (which also touches the issue) emits the comment and the issue update.
	seed(t, dir, seedIssue{
		ID: "bd-1", Title: "Fix login", Description: "login fails", Status: "open", CreatedBy: "alice", UpdatedAt: base.Add(time.Minute),
		Labels: []string{"wolong"},
		Comments: []seedComment{
			{ID: "c1", Author: "alice", Text: "first", At: base},
			{ID: "c2", Author: "bob", Text: "me too", At: base.Add(time.Minute)},
		},
	})
	next, _ := poll(t, a, cur2)
	if len(next) != 2 {
		t.Fatalf("change signals: %+v", next)
	}
	if u := find(next, "bd:bd-1:issue:2026-03-01T10:01:00Z"); u == nil || u.SignalKind != contract.WorkUpdated {
		t.Fatalf("issue update: %+v", u)
	}
	if c2 := find(next, "bd:bd-1:comment:c2"); c2 == nil || c2.Actor.ExternalActorID != "bob" || c2.Actor.IsSelfBot {
		t.Fatalf("comment c2: %+v", c2)
	}
}

func TestPollClosedIssueIsWorkClosed(t *testing.T) {
	a, dir := newAdapter(t)
	seed(t, dir, seedIssue{ID: "bd-9", Title: "done", Status: "closed", CreatedBy: "alice"})
	sigs, _ := poll(t, a, "")
	if len(sigs) != 1 || sigs[0].SignalKind != contract.WorkClosed {
		t.Fatalf("closed issue: %+v", sigs)
	}
}

func TestPollMarksSelfBotAndExtractsDeliveryKey(t *testing.T) {
	a, dir := newAdapter(t)
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	seed(t, dir, seedIssue{
		ID: "bd-1", Title: "t", CreatedBy: "alice", UpdatedAt: base,
		Comments: []seedComment{
			{ID: "c1", Author: "wolong", Text: "## Wolong decision\n\n[wolong:deliveryKey=del_dec_1_r1_primary]\n", At: base},
			{ID: "c2", Author: "alice", Text: "human reply, no marker", At: base.Add(time.Second)},
		},
	})
	sigs, _ := poll(t, a, "")
	bot := find(sigs, "bd:bd-1:comment:c1")
	if bot == nil || !bot.Actor.IsSelfBot || bot.OriginDeliveryKey != "del_dec_1_r1_primary" || bot.ExternalMessageID != "c1" {
		t.Fatalf("bot comment: %+v", bot)
	}
	human := find(sigs, "bd:bd-1:comment:c2")
	if human == nil || human.Actor.IsSelfBot || human.OriginDeliveryKey != "" {
		t.Fatalf("human comment must not look like an echo: %+v", human)
	}
}

func TestPollLabelFilterAndSeedBaseline(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	issues := []seedIssue{
		{ID: "bd-1", Title: "wanted", CreatedBy: "alice", UpdatedAt: base, Labels: []string{"wolong"}},
		{ID: "bd-2", Title: "unlabeled", CreatedBy: "alice", UpdatedAt: base},
	}
	a, dir := newAdapter(t, func(c *Config) { c.LabelFilter = "wolong"; c.SeedBaseline = true })
	seed(t, dir, issues...)
	sigs, cur := poll(t, a, "")
	if len(sigs) != 0 || cur == "" {
		t.Fatalf("seed baseline must emit nothing and return a cursor: %+v %q", sigs, cur)
	}
	// After the baseline only new work shows, and the label filter still applies.
	issues = append(issues,
		seedIssue{ID: "bd-3", Title: "new wanted", CreatedBy: "alice", UpdatedAt: base.Add(time.Hour), Labels: []string{"wolong"}},
		seedIssue{ID: "bd-4", Title: "new unlabeled", CreatedBy: "alice", UpdatedAt: base.Add(time.Hour)})
	seed(t, dir, issues...)
	sigs, _ = poll(t, a, cur)
	if len(sigs) != 1 || sigs[0].ExternalRef.ID != "bd-3" || sigs[0].SignalKind != contract.WorkRequested {
		t.Fatalf("after baseline: %+v", sigs)
	}

	// Without SeedBaseline the first poll does emit the filtered backlog.
	b, dirB := newAdapter(t, func(c *Config) { c.LabelFilter = "wolong" })
	seed(t, dirB, issues...)
	sigs, _ = poll(t, b, "")
	if len(sigs) != 2 {
		t.Fatalf("filtered backlog: %+v", sigs)
	}
}

func TestPollErrorsKeepCursor(t *testing.T) {
	a, dir := newAdapter(t)
	seed(t, dir, seedIssue{ID: "bd-1", Title: "t", CreatedBy: "alice"})
	t.Setenv("FAKEBD_FAIL_LIST", "1")
	sigs, cur, err := a.Poll(context.Background(), "keep-me")
	if err == nil || cur != "keep-me" || sigs != nil {
		t.Fatalf("failed list: %v %q %+v", err, cur, sigs)
	}
	t.Setenv("FAKEBD_FAIL_LIST", "")
	if _, cur, err := a.Poll(context.Background(), "{not json"); err == nil || cur != "{not json" {
		t.Fatalf("corrupt cursor accepted: %v %q", err, cur)
	}
	if _, _, err := a.Poll(context.Background(), `{"v":9}`); err == nil {
		t.Fatal("unknown cursor version accepted")
	}
}

func TestPollHonorsContextAndNeverUsesShell(t *testing.T) {
	a, dir := newAdapter(t)
	seed(t, dir, seedIssue{ID: "bd-1", Title: "t"})
	t.Setenv("FAKEBD_HANG", "30s")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, _, err := a.Poll(ctx, ""); err == nil {
		t.Fatal("hung bd did not fail the poll")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("poll ignored its context for %s", d)
	}

	// BdPath is an executable path, not a shell string: metacharacters are inert.
	marker := filepath.Join(t.TempDir(), "pwned")
	bad, err := New(Config{BdPath: "true; touch " + marker, ConnectionID: "c", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := bad.Poll(context.Background(), ""); err == nil {
		t.Fatal("bogus BdPath did not fail")
	}
	if fileExists(marker) {
		t.Fatal("BdPath was interpreted by a shell")
	}
}

func TestDeliverDecisionWritesMarkedCommentAndReconciles(t *testing.T) {
	a, dir := newAdapter(t)
	seed(t, dir, seedIssue{ID: "bd-1", Title: "t", CreatedBy: "alice"})
	d := contract.DecisionDelivery{
		DeliveryKey: "del_dec_1_r1_primary", DecisionID: "dec_1", DecisionRevision: 1, Summary: "Grant write?",
		Evidence: []string{"e1"}, Choices: []contract.Choice{{ChoiceID: "grant_write", Label: "Grant"}},
		Target: &contract.Target{ChannelID: "bd-1"},
	}
	res, err := a.Reconcile(context.Background(), d.DeliveryKey)
	if err != nil || res.Landed {
		t.Fatalf("reconcile before delivery: %+v %v", res, err)
	}
	out, err := a.DeliverDecision(context.Background(), d)
	if err != nil || out.Status != contract.DeliveryDelivered || out.ExternalMessageID == "" || out.ExternalThreadID != "bd-1" {
		t.Fatalf("deliver: %+v %v", out, err)
	}
	res, err = a.Reconcile(context.Background(), d.DeliveryKey)
	if err != nil || !res.Landed || res.ExternalMessageID != out.ExternalMessageID || res.ExternalThreadID != "bd-1" {
		t.Fatalf("reconcile after delivery: %+v %v (want id %s)", res, err, out.ExternalMessageID)
	}
	if res, _ := a.Reconcile(context.Background(), "del_other"); res.Landed {
		t.Fatal("reconcile matched an unrelated key")
	}
	// A key that is a prefix of the delivered key must not match.
	if res, _ := a.Reconcile(context.Background(), "del_dec_1_r1"); res.Landed {
		t.Fatal("reconcile matched a key prefix")
	}

	// The comment reads back as a self-bot echo carrying the key and the same id.
	sigs, _ := poll(t, a, "")
	echo := find(sigs, "bd:bd-1:comment:"+out.ExternalMessageID)
	if echo == nil || !echo.Actor.IsSelfBot || echo.OriginDeliveryKey != d.DeliveryKey || echo.ExternalMessageID != out.ExternalMessageID {
		t.Fatalf("echo signal: %+v", echo)
	}
	if !strings.Contains(echo.UntrustedPayload.Body, "Grant write?") {
		t.Fatalf("comment body: %q", echo.UntrustedPayload.Body)
	}
}

func TestDeliverDecisionTargetResolution(t *testing.T) {
	a, dir := newAdapter(t, func(c *Config) { c.ExternalTenantID = "bd-tenant" })
	seed(t, dir, seedIssue{ID: "bd-thread", Title: "a"}, seedIssue{ID: "bd-chan", Title: "b"}, seedIssue{ID: "bd-tenant", Title: "c"})
	for _, tc := range []struct {
		target *contract.Target
		want   string
	}{
		{&contract.Target{ChannelID: "bd-chan", ThreadID: "bd-thread"}, "bd-thread"},
		{&contract.Target{ChannelID: "bd-chan"}, "bd-chan"},
		{nil, "bd-tenant"},
	} {
		out, err := a.DeliverDecision(context.Background(), contract.DecisionDelivery{DeliveryKey: "k_" + tc.want, Summary: "s", Target: tc.target})
		if err != nil || out.Status != contract.DeliveryDelivered || out.ExternalThreadID != tc.want {
			t.Fatalf("target %+v: %+v %v", tc.target, out, err)
		}
	}
	// No resolvable issue: a definite permanent error, nothing written.
	b, _ := newAdapter(t)
	out, err := b.DeliverDecision(context.Background(), contract.DecisionDelivery{DeliveryKey: "k", Summary: "s"})
	if err != nil || out.Status != contract.DeliveryPermanentError {
		t.Fatalf("no target: %+v %v", out, err)
	}
	// An issue that does not exist is permanent too.
	out, err = a.DeliverDecision(context.Background(), contract.DecisionDelivery{DeliveryKey: "k", Summary: "s", Target: &contract.Target{ThreadID: "bd-missing"}})
	if err != nil || out.Status != contract.DeliveryPermanentError {
		t.Fatalf("missing issue: %+v %v", out, err)
	}
	// A key that cannot be embedded in the marker is refused before bd runs.
	for _, key := range []string{"", "a]b", "a b"} {
		out, err = a.DeliverDecision(context.Background(), contract.DecisionDelivery{DeliveryKey: key, Target: &contract.Target{ThreadID: "bd-chan"}})
		if err != nil || out.Status != contract.DeliveryPermanentError {
			t.Fatalf("key %q: %+v %v", key, out, err)
		}
	}
}

func wb(action contract.WritebackAction, key string, mutate func(*contract.ExternalWriteback)) contract.ExternalWriteback {
	w := contract.ExternalWriteback{
		DeliveryKey: key, ConnectionID: "conn_beads", Action: action,
		ExternalRef: contract.ExternalRef{Kind: "issue", ID: "bd-1"},
		Payload:     contract.WritebackPayload{CanonicalState: "active", Headline: "Working", BodyMarkdown: "body text", Artifacts: []contract.Artifact{}},
	}
	if mutate != nil {
		mutate(&w)
	}
	return w
}

func TestWritebackActions(t *testing.T) {
	a, dir := newAdapter(t)
	seed(t, dir, seedIssue{ID: "bd-1", Title: "t", Status: "open", CreatedBy: "alice"})
	ctx := context.Background()

	// post_comment and attach_artifact write marked comments.
	out, err := a.Writeback(ctx, wb(contract.ActionPostComment, "wb_1", nil))
	if err != nil || out.Status != contract.DeliveryDelivered || out.ExternalMessageID == "" {
		t.Fatalf("post_comment: %+v %v", out, err)
	}
	art := wb(contract.ActionAttachArtifact, "wb_2", func(w *contract.ExternalWriteback) {
		w.Payload.Artifacts = []contract.Artifact{{Label: "report", URL: "https://example.test/r"}}
	})
	out2, err := a.Writeback(ctx, art)
	if err != nil || out2.Status != contract.DeliveryDelivered || out2.ExternalMessageID == out.ExternalMessageID {
		t.Fatalf("attach_artifact: %+v %v", out2, err)
	}
	for key, id := range map[string]string{"wb_1": out.ExternalMessageID, "wb_2": out2.ExternalMessageID} {
		res, err := a.Reconcile(ctx, key)
		if err != nil || !res.Landed || res.ExternalMessageID != id {
			t.Fatalf("reconcile %s: %+v %v", key, res, err)
		}
	}

	// transition_state moves the beads status and is reconcilable.
	tr, err := a.Writeback(ctx, wb(contract.ActionTransitionState, "wb_3", func(w *contract.ExternalWriteback) { w.Payload.CanonicalState = "done" }))
	if err != nil || tr.Status != contract.DeliveryDelivered {
		t.Fatalf("transition: %+v %v", tr, err)
	}
	sigs, _ := poll(t, a, "")
	if i := issueSignal(sigs); i == nil || i.SignalKind != contract.WorkClosed {
		t.Fatalf("issue after done transition: %+v", i)
	}
	if res, err := a.Reconcile(ctx, "wb_3"); err != nil || !res.Landed || res.ExternalThreadID != "bd-1" {
		t.Fatalf("reconcile transition: %+v %v", res, err)
	}
	bad, err := a.Writeback(ctx, wb(contract.ActionTransitionState, "wb_4", func(w *contract.ExternalWriteback) { w.Payload.CanonicalState = "weird" }))
	if err != nil || bad.Status != contract.DeliveryPermanentError {
		t.Fatalf("unmapped state: %+v %v", bad, err)
	}

	// upsert_status_card is a true upsert: the same card slot every time.
	c1, err := a.Writeback(ctx, wb(contract.ActionUpsertStatusCard, "wb_5", nil))
	c2, err2 := a.Writeback(ctx, wb(contract.ActionUpsertStatusCard, "wb_6", nil))
	if err != nil || err2 != nil || c1.Status != contract.DeliveryDelivered || c1.ExternalMessageID != c2.ExternalMessageID {
		t.Fatalf("status card: %+v %v / %+v %v", c1, err, c2, err2)
	}
	if res, err := a.Reconcile(ctx, "wb_6"); err != nil || !res.Landed {
		t.Fatalf("reconcile status card: %+v %v", res, err)
	}
	// The status card was overwritten: the first key no longer shows up.
	if res, _ := a.Reconcile(ctx, "wb_5"); res.Landed {
		t.Fatal("a superseded status card still reconciles as landed")
	}

	// Unsupported action, empty ref and a missing issue.
	if o, err := a.Writeback(ctx, wb(contract.ActionUpdateMessage, "wb_7", nil)); err != nil || o.Status != contract.DeliveryPermanentError {
		t.Fatalf("update_message: %+v %v", o, err)
	}
	if o, err := a.Writeback(ctx, wb(contract.ActionPostComment, "wb_8", func(w *contract.ExternalWriteback) { w.ExternalRef.ID = "" })); err != nil || o.Status != contract.DeliveryPermanentError {
		t.Fatalf("empty ref: %+v %v", o, err)
	}
	if o, err := a.Writeback(ctx, wb(contract.ActionPostComment, "wb_9", func(w *contract.ExternalWriteback) { w.ExternalRef.ID = "bd-gone" })); err != nil || o.Status != contract.DeliveryPermanentError {
		t.Fatalf("missing issue: %+v %v", o, err)
	}
}

func issueSignal(sigs []contract.NormalizedSignal) *contract.NormalizedSignal {
	for i := range sigs {
		if sigs[i].ExternalRef.Kind == "issue" {
			return &sigs[i]
		}
	}
	return nil
}

// A bd that wrote the comment but then failed leaves the outcome unknown: the
// adapter returns an error (delivery_uncertain) and Reconcile finds the comment.
func TestLostResponseIsUncertainAndReconcilable(t *testing.T) {
	a, dir := newAdapter(t)
	seed(t, dir, seedIssue{ID: "bd-1", Title: "t", CreatedBy: "alice"})
	t.Setenv("FAKEBD_EXIT_AFTER_WRITE", "1")
	out, err := a.Writeback(context.Background(), wb(contract.ActionPostComment, "wb_lost", nil))
	if err == nil || out.Status != "" {
		t.Fatalf("lost response must be an unknown outcome: %+v %v", out, err)
	}
	t.Setenv("FAKEBD_EXIT_AFTER_WRITE", "")
	res, err := a.Reconcile(context.Background(), "wb_lost")
	if err != nil || !res.Landed || res.ExternalMessageID == "" || res.ExternalThreadID != "bd-1" {
		t.Fatalf("reconcile after lost response: %+v %v", res, err)
	}
}

func TestReconcileIgnoresLabelFilterAndRejectsBadKey(t *testing.T) {
	a, dir := newAdapter(t, func(c *Config) { c.LabelFilter = "wolong" })
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	seed(t, dir, seedIssue{ID: "bd-1", Title: "unlabeled", UpdatedAt: base,
		Comments: []seedComment{{ID: "c1", Author: "wolong", Text: "x [wolong:deliveryKey=k1]", At: base}}})
	if res, err := a.Reconcile(context.Background(), "k1"); err != nil || !res.Landed {
		t.Fatalf("reconcile outside the label filter: %+v %v", res, err)
	}
	if _, err := a.Reconcile(context.Background(), "bad key]"); err == nil {
		t.Fatal("invalid key accepted")
	}
	// Poll with the label filter does not see that issue.
	if sigs, _ := poll(t, a, ""); len(sigs) != 0 {
		t.Fatalf("label filter leaked: %+v", sigs)
	}
}

func TestDecodeShapes(t *testing.T) {
	if l, err := decodeJSONList[bdIssue]([]byte(`{"issues":null}`), "issues"); err != nil || len(l) != 0 {
		t.Fatalf("null issues: %v %v", l, err)
	}
	if l, err := decodeJSONList[bdIssue]([]byte(`{"items":[{"id":"x"}]}`), "issues"); err != nil || len(l) != 1 {
		t.Fatalf("items: %v %v", l, err)
	}
	if _, err := decodeJSONList[bdIssue]([]byte(`{}`), "issues"); err == nil {
		t.Fatal("object without a list accepted")
	}
	if _, err := decodeJSONList[bdIssue]([]byte(``), "issues"); err == nil {
		t.Fatal("empty output accepted")
	}
	if c, err := decodeJSONOne[bdComment]([]byte(`{"id":"c1"}`)); err != nil || c.ID != "c1" {
		t.Fatalf("one object: %+v %v", c, err)
	}
	if c, err := decodeJSONOne[bdComment]([]byte(`[{"id":"c2"}]`)); err != nil || c.ID != "c2" {
		t.Fatalf("one in list: %+v %v", c, err)
	}
	if _, err := decodeJSONOne[bdComment]([]byte(`[]`)); err == nil {
		t.Fatal("empty list accepted as one")
	}
}

var _ connector.Adapter = (*Adapter)(nil)

// ---- remediation: durable baseline (S1) -----------------------------------------

func restartedAdapter(t *testing.T, dir string, mutate ...func(*Config)) *Adapter {
	t.Helper()
	cfg := Config{BdPath: fakeBd, Dir: dir, ConnectionID: "conn_beads", ProjectID: "proj", Actor: "wolong", SeedBaseline: true}
	for _, m := range mutate {
		m(&cfg)
	}
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// --bd-seed-baseline must seed only the very first poll of a connection. A
// worker restart has an empty in-memory cursor; if that re-seeded, every issue
// and comment created while the worker was down would be dropped for good.
func TestSeedBaselineRestartDoesNotDropDowntimeWork(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	first := []seedIssue{{ID: "bd-1", Title: "existing", CreatedBy: "alice", UpdatedAt: base}}
	seed(t, dir, first...)

	a1 := restartedAdapter(t, dir)
	sigs, cur1 := poll(t, a1, "")
	if len(sigs) != 0 || cur1 == "" {
		t.Fatalf("the bootstrap poll seeds the baseline and emits nothing: %+v", sigs)
	}
	if !fileExists(filepath.Join(dir, ".wolong-beads-state-conn_beads.json")) {
		t.Fatal("the baseline cursor must be persisted in the default state file")
	}

	// The worker is down: a new issue appears and the existing one gets a comment.
	seed(t, dir,
		seedIssue{ID: "bd-1", Title: "existing", CreatedBy: "alice", UpdatedAt: base.Add(30 * time.Minute),
			Comments: []seedComment{{ID: "c-down", Author: "bob", Text: "commented while down", At: base.Add(30 * time.Minute)}}},
		seedIssue{ID: "bd-2", Title: "created while down", CreatedBy: "alice", UpdatedAt: base.Add(time.Hour)})

	a2 := restartedAdapter(t, dir) // a new process: nothing in memory
	sigs, cur2 := poll(t, a2, "")
	if s := find(sigs, "bd:bd-2:issue:"+timeKey(base.Add(time.Hour))); s == nil || s.SignalKind != contract.WorkRequested {
		t.Fatalf("bd-2 was created while the worker was down and must be emitted: %+v", sigs)
	}
	if find(sigs, "c-down") == nil {
		t.Fatalf("a comment added while the worker was down must be emitted: %+v", sigs)
	}
	if len(sigs) != 3 { // bd-2 issue, bd-1 updated, c-down
		t.Fatalf("exactly the downtime changes, not the baselined backlog: %d %+v", len(sigs), sigs)
	}

	// The worker crashes before Core accepted that batch: the next start replays it (at-least-once).
	a3 := restartedAdapter(t, dir)
	sigs, _ = poll(t, a3, "")
	if find(sigs, "bd:bd-2:issue:"+timeKey(base.Add(time.Hour))) == nil {
		t.Fatalf("an unacknowledged batch must be replayed after a restart: %+v", sigs)
	}

	// Once the batch was accepted the worker carries cur2 into its next poll, which
	// commits it: a later restart does not replay it forever.
	if sigs, _ := poll(t, a3, cur2); len(sigs) != 0 {
		t.Fatalf("nothing changed since cur2: %+v", sigs)
	}
	a4 := restartedAdapter(t, dir)
	if sigs, _ := poll(t, a4, ""); len(sigs) != 0 {
		t.Fatalf("an acknowledged batch must not be emitted again: %+v", sigs)
	}
}

func TestSeedBaselineStateFileIsConfigurableAndOnlyUsedWhenSeeding(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	dir, stateDir := t.TempDir(), t.TempDir()
	seed(t, dir, seedIssue{ID: "bd-1", Title: "t", CreatedBy: "alice", UpdatedAt: base})
	custom := filepath.Join(stateDir, "baseline.json")
	a := restartedAdapter(t, dir, func(c *Config) { c.StateFile = custom })
	poll(t, a, "")
	if !fileExists(custom) {
		t.Fatal("an explicit StateFile must be honoured")
	}
	if entries, _ := filepath.Glob(filepath.Join(dir, ".wolong-beads-state*")); len(entries) != 0 {
		t.Fatalf("the default file must not be written when StateFile is set: %v", entries)
	}
	// atomic replacement leaves no temporary files behind
	if tmp, _ := filepath.Glob(filepath.Join(stateDir, "*.tmp")); len(tmp) != 0 {
		t.Fatalf("temporary files left behind: %v", tmp)
	}

	// without SeedBaseline an empty cursor re-emits the backlog and nothing is persisted
	b, dirB := newAdapter(t)
	seed(t, dirB, seedIssue{ID: "bd-1", Title: "t", CreatedBy: "alice", UpdatedAt: base})
	if sigs, _ := poll(t, b, ""); len(sigs) != 1 {
		t.Fatalf("backlog: %+v", sigs)
	}
	if entries, _ := filepath.Glob(filepath.Join(dirB, ".wolong-beads-state*")); len(entries) != 0 {
		t.Fatalf("no state file without SeedBaseline: %v", entries)
	}
}

// An untrustworthy state file must stop the connection: re-baselining on top of
// it is exactly the silent loss this file exists to prevent.
func TestSeedBaselineUnreadableStateFileFailsClosed(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	for name, content := range map[string]string{
		"not json":         "{{{",
		"wrong version":    `{"v":9,"connectionId":"conn_beads","cursor":"{\"v\":1,\"issues\":{}}"}`,
		"another conn":     `{"v":1,"connectionId":"conn_other","cursor":"{\"v\":1,\"issues\":{}}"}`,
		"empty cursor":     `{"v":1,"connectionId":"conn_beads","cursor":""}`,
		"undecodable":      `{"v":1,"connectionId":"conn_beads","cursor":"nope"}`,
		"empty state file": ``,
	} {
		dir := t.TempDir()
		seed(t, dir, seedIssue{ID: "bd-1", Title: "t", CreatedBy: "alice", UpdatedAt: base})
		path := filepath.Join(dir, ".wolong-beads-state-conn_beads.json")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		a := restartedAdapter(t, dir)
		sigs, _, err := a.Poll(context.Background(), "")
		if err == nil || len(sigs) != 0 {
			t.Errorf("%s: want an error and no signals, got %v %+v", name, err, sigs)
		}
		if got, _ := os.ReadFile(path); string(got) != content {
			t.Errorf("%s: the state file was overwritten", name)
		}
	}
}

func TestStateFileNameIsSafeForAnyConnectionID(t *testing.T) {
	for _, id := range []string{"conn_a", "a.b-c", "../evil", "a/b", ".", ".."} {
		a, err := New(Config{ConnectionID: id, Dir: "/d", SeedBaseline: true})
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Dir(a.cfg.StateFile) != "/d" {
			t.Errorf("%q: state file escapes the directory: %s", id, a.cfg.StateFile)
		}
	}
	x, _ := New(Config{ConnectionID: "a/b", Dir: "/d", SeedBaseline: true})
	y, _ := New(Config{ConnectionID: "a_b", Dir: "/d", SeedBaseline: true})
	if x.cfg.StateFile == y.cfg.StateFile {
		t.Fatal("distinct connections must not share a state file")
	}
}

// ---- remediation: mirror rendering and closure (S2) --------------------------------

func TestMirrorDecisionIsMarkedReadOnlyAndDistinctFromPrimary(t *testing.T) {
	a, dir := newAdapter(t)
	seed(t, dir, seedIssue{ID: "bd-1", Title: "t", CreatedBy: "alice"})
	mk := func(role, key string) contract.DecisionDelivery {
		return contract.DecisionDelivery{
			DeliveryKey: key, DeliveryRole: role, DecisionID: "dec_1", DecisionRevision: 1, Summary: "Grant write?",
			Choices: []contract.Choice{{ChoiceID: "grant_write", Label: "Grant"}}, Target: &contract.Target{ChannelID: "bd-1"},
		}
	}
	body := func(role, key string) string {
		out, err := a.DeliverDecision(context.Background(), mk(role, key))
		if err != nil || out.Status != contract.DeliveryDelivered {
			t.Fatalf("%s: %+v %v", role, out, err)
		}
		sigs, _ := poll(t, a, "")
		echo := find(sigs, "bd:bd-1:comment:"+out.ExternalMessageID)
		if echo == nil {
			t.Fatalf("%s: no echo", role)
		}
		return echo.UntrustedPayload.Body
	}
	mirror := body(contract.RoleMirror, "del_m")
	if !strings.Contains(mirror, "[READ-ONLY MIRROR]") || !strings.Contains(mirror, "primary") || !strings.Contains(mirror, "Grant write?") {
		t.Fatalf("a mirror must say it is read-only: %q", mirror)
	}
	for _, role := range []string{contract.RolePrimary, contract.RoleFallback} {
		if got := body(role, "del_"+role); strings.Contains(got, "READ-ONLY") || strings.Contains(got, "MIRROR") || !strings.Contains(got, "`grant_write`") {
			t.Fatalf("%s must stay the actionable prompt: %q", role, got)
		}
	}
}

// Core closes a mirror prompt with an update_message whose externalRef is the
// delivered message (the prompt comment). Beads cannot edit a comment, so a
// marked [CLOSED] follow-up lands on the same issue and is reconcilable.
func TestUpdateMessageClosesAMirrorPromptWithAReconcilableFollowUp(t *testing.T) {
	ctx := context.Background()
	a, dir := newAdapter(t)
	seed(t, dir, seedIssue{ID: "bd-1", Title: "t", CreatedBy: "alice"}, seedIssue{ID: "bd-2", Title: "other", CreatedBy: "alice"})
	m := a.Manifest()
	if !m.Reconcilable(contract.ActionUpdateMessage) || m.Idempotent(contract.ActionUpdateMessage) {
		t.Fatalf("update_message is reconcilable and, being a new comment, not idempotent: %+v", m)
	}
	has := false
	for _, act := range m.WritebackActions {
		has = has || act == contract.ActionUpdateMessage
	}
	if !has {
		t.Fatal("update_message must be a declared writeback action")
	}
	if err := m.CapabilityManifest.Validate(); err != nil {
		t.Fatal(err)
	}

	prompt, err := a.DeliverDecision(ctx, contract.DecisionDelivery{DeliveryKey: "del_m", DeliveryRole: contract.RoleMirror, DecisionID: "dec_1", DecisionRevision: 1, Summary: "Grant?", Target: &contract.Target{ChannelID: "bd-2"}})
	if err != nil || prompt.Status != contract.DeliveryDelivered {
		t.Fatalf("%+v %v", prompt, err)
	}
	closed := contract.ExternalWriteback{
		DeliveryKey: "wb_closed_del_m", ConnectionID: "conn_beads", Action: contract.ActionUpdateMessage,
		ExternalRef: contract.ExternalRef{Kind: "message", ID: prompt.ExternalMessageID},
		Payload:     contract.WritebackPayload{CanonicalState: "closed", Headline: "Closed", BodyMarkdown: "Decision `dec_1` is **closed**: Grant (by usr_alice via portal).", Artifacts: []contract.Artifact{}},
	}
	out, err := a.Writeback(ctx, closed)
	if err != nil || out.Status != contract.DeliveryDelivered || out.ExternalMessageID == "" || out.ExternalMessageID == prompt.ExternalMessageID || out.ExternalThreadID != "bd-2" {
		t.Fatalf("the closure must be delivered on the prompt's own issue (bd-2): %+v %v", out, err)
	}
	res, err := a.Reconcile(ctx, closed.DeliveryKey)
	if err != nil || !res.Landed || res.ExternalMessageID != out.ExternalMessageID || res.ExternalThreadID != "bd-2" {
		t.Fatalf("reconcile: %+v %v", res, err)
	}
	cs, err := a.comments(ctx, "bd-2")
	if err != nil {
		t.Fatal(err)
	}
	var follow bdComment
	for _, c := range cs {
		if c.ID == out.ExternalMessageID {
			follow = c
		}
	}
	if !strings.Contains(follow.Text, "[CLOSED]") || !strings.Contains(follow.Text, prompt.ExternalMessageID) || !strings.Contains(follow.Text, "[wolong:deliveryKey=wb_closed_del_m]") || !strings.Contains(follow.Text, "is **closed**") {
		t.Fatalf("follow-up comment: %q", follow.Text)
	}

	// a message that does not exist is a permanent error, not an uncertain delivery
	gone := closed
	gone.DeliveryKey, gone.ExternalRef.ID = "wb_closed_x", "no-such-comment"
	if o, err := a.Writeback(ctx, gone); err != nil || o.Status != contract.DeliveryPermanentError {
		t.Fatalf("%+v %v", o, err)
	}
	// a ParentRef names the issue directly
	viaParent := closed
	viaParent.DeliveryKey = "wb_closed_p"
	viaParent.ExternalRef = contract.ExternalRef{Kind: "message", ID: "whatever", ParentRef: &contract.ParentRef{Kind: "issue", ID: "bd-1"}}
	if o, err := a.Writeback(ctx, viaParent); err != nil || o.Status != contract.DeliveryDelivered || o.ExternalThreadID != "bd-1" {
		t.Fatalf("%+v %v", o, err)
	}
}
