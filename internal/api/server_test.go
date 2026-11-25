package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/duchoang/wolong/internal/api"
	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/view"
)

const (
	aliceToken = "test-alice-token"
	leadToken  = "test-lead-token"
	connAToken = "test-connector-conn-a"
	connBToken = "test-connector-conn-b"
)

func newTestAPI(t *testing.T, env *coretest.Env) string {
	t.Helper()
	srv, err := api.NewServer(api.Config{
		Store: env.St, Engine: env.E, Harnesses: env.Reg,
		Tokens:          map[string]string{aliceToken: coretest.Alice, leadToken: coretest.Lead},
		ConnectorTokens: map[string][]string{connAToken: {coretest.ConnA}, connBToken: {coretest.ConnB}},
		Now:             env.Clk.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts.URL
}

func doJSON(t *testing.T, method, url, token string, body any) (int, http.Header, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, raw
}

func decodeBody[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode response %s: %v", raw, err)
	}
	return out
}

type errBody struct {
	Error struct {
		Kind    string `json:"kind"`
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Outcome struct {
		Outcome    string `json:"outcome"`
		DecisionID string `json:"decisionId"`
		Reply      string `json:"reply"`
	} `json:"outcome"`
}

type signalOutcome struct {
	Duplicate      bool   `json:"duplicate"`
	Created        bool   `json:"created"`
	TaskID         string `json:"taskId"`
	WriteAuthority bool   `json:"writeAuthority"`
	DecisionID     string `json:"decisionId"`
	GateReason     string `json:"gateReason"`
}

type resolveOutcome struct {
	Outcome    string `json:"outcome"`
	DecisionID string `json:"decisionId"`
	Revision   int    `json:"revision"`
	ChoiceID   string `json:"choiceId"`
	ClosedBy   string `json:"closedBy"`
	Channel    string `json:"channel"`
	Reply      string `json:"reply"`
}

func TestViewAuthenticationETagAndNotModified(t *testing.T) {
	env := coretest.New(t)
	base := newTestAPI(t, env)

	status, _, body := doJSON(t, http.MethodGet, base+"/v1/view", "", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("missing token status=%d body=%s", status, body)
	}
	status, _, body = doJSON(t, http.MethodGet, base+"/v1/view", "wrong", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("invalid token status=%d body=%s", status, body)
	}

	status, header, body := doJSON(t, http.MethodGet, base+"/v1/view", aliceToken, nil)
	if status != http.StatusOK {
		t.Fatalf("view status=%d body=%s", status, body)
	}
	doc := decodeBody[view.Doc](t, body)
	if doc.Version != view.Version {
		t.Fatalf("ViewDoc version=%d, want %d", doc.Version, view.Version)
	}
	if doc.SnapshotEtag == "" {
		t.Fatal("ViewDoc snapshotEtag is empty")
	}
	if got := header.Get("ETag"); got != doc.SnapshotEtag {
		t.Fatalf("ETag header=%q, want snapshotEtag %q", got, doc.SnapshotEtag)
	}

	req, err := http.NewRequest(http.MethodGet, base+"/v1/view", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	req.Header.Set("If-None-Match", doc.SnapshotEtag)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("If-None-Match status=%d body=%s", resp.StatusCode, raw)
	}
	if len(raw) != 0 {
		t.Fatalf("304 response body is not empty: %q", raw)
	}
	if got := resp.Header.Get("ETag"); got != doc.SnapshotEtag {
		t.Fatalf("304 ETag=%q, want %q", got, doc.SnapshotEtag)
	}
}

func ingestSignal(t *testing.T, base, token string, sig contract.NormalizedSignal) (int, signalOutcome, []byte) {
	t.Helper()
	status, _, raw := doJSON(t, http.MethodPost, base+"/v1/ingress/signals", token, sig)
	var out signalOutcome
	if status == http.StatusOK {
		out = decodeBody[signalOutcome](t, raw)
	}
	return status, out, raw
}

func TestIngressSignalPersistsReadOnlyTaskAndDedupsReplay(t *testing.T) {
	env := coretest.New(t)
	base := newTestAPI(t, env)
	sig := env.Signal(coretest.ConnB, contract.WorkRequested, "issue", "api-http-1")

	status, out, raw := ingestSignal(t, base, connBToken, sig)
	if status != http.StatusOK {
		t.Fatalf("ingress status=%d body=%s", status, raw)
	}
	if !out.Created || out.WriteAuthority || out.DecisionID == "" || out.TaskID == "" {
		t.Fatalf("unexpected ingress outcome: %+v", out)
	}
	if out.GateReason != "no_start_policy" {
		t.Fatalf("gateReason=%q, want no_start_policy", out.GateReason)
	}
	if got := env.Count(`SELECT COUNT(*) FROM tasks WHERE task_id=?`, out.TaskID); got != 1 {
		t.Fatalf("persisted task count=%d", got)
	}
	if got := env.Str(`SELECT status FROM decisions WHERE decision_id=?`, out.DecisionID); got != "open" {
		t.Fatalf("decision status=%q", got)
	}
	if got := env.Str(`SELECT escalation_kind FROM decisions WHERE decision_id=?`, out.DecisionID); got != string(contract.EscalationNeedsDecision) {
		t.Fatalf("escalation kind=%q", got)
	}

	tasksBefore := env.Count(`SELECT COUNT(*) FROM tasks`)
	status, replay, raw := ingestSignal(t, base, connBToken, sig)
	if status != http.StatusOK {
		t.Fatalf("replay status=%d body=%s", status, raw)
	}
	if !replay.Duplicate || replay.Created {
		t.Fatalf("replay was not deduped: %+v", replay)
	}
	if got := env.Count(`SELECT COUNT(*) FROM tasks`); got != tasksBefore {
		t.Fatalf("replay changed task count from %d to %d", tasksBefore, got)
	}

	bad := sig
	bad.SchemaVersion = 99
	status, _, raw = ingestSignal(t, base, connBToken, bad)
	if status != http.StatusBadRequest {
		t.Fatalf("invalid schema status=%d body=%s", status, raw)
	}
}

func resolve(t *testing.T, base, token, decisionID string, rev int, choice string) (int, resolveOutcome, errBody, []byte) {
	t.Helper()
	status, _, raw := doJSON(t, http.MethodPost, base+"/v1/decisions/"+decisionID+"/resolve", token, map[string]any{
		"expectedDecisionRevision": rev, "choiceId": choice,
	})
	var out resolveOutcome
	var eb errBody
	if status == http.StatusOK {
		out = decodeBody[resolveOutcome](t, raw)
	} else {
		eb = decodeBody[errBody](t, raw)
	}
	return status, out, eb, raw
}

func TestResolveAuthorizationRevisionClosureAndLoserReply(t *testing.T) {
	env := coretest.New(t)
	base := newTestAPI(t, env)
	sig := env.Signal(coretest.ConnB, contract.WorkRequested, "issue", "api-resolve-1")
	status, ing, raw := ingestSignal(t, base, connBToken, sig)
	if status != http.StatusOK {
		t.Fatalf("ingress status=%d body=%s", status, raw)
	}
	decisionID := ing.DecisionID

	status, _, eb, raw := resolve(t, base, leadToken, decisionID, 1, "keep_read_only")
	if status != http.StatusForbidden {
		t.Fatalf("service resolve status=%d body=%s", status, raw)
	}
	if eb.Error.Code != "human_principal_required" {
		t.Fatalf("service denial code=%q body=%s", eb.Error.Code, raw)
	}
	if got := env.Count(`SELECT COUNT(*) FROM events WHERE kind='decision.resolve.denied'`); got != 1 {
		t.Fatalf("denial audit events=%d", got)
	}

	status, _, eb, raw = resolve(t, base, aliceToken, decisionID, 2, "keep_read_only")
	if status != http.StatusConflict || eb.Error.Code != "stale_revision" {
		t.Fatalf("stale resolve status=%d error=%+v body=%s", status, eb, raw)
	}

	status, _, eb, raw = resolve(t, base, aliceToken, decisionID, 1, "not_a_choice")
	if status != http.StatusBadRequest || eb.Error.Code != "unknown_choice" {
		t.Fatalf("unknown choice status=%d error=%+v body=%s", status, eb, raw)
	}

	status, out, _, raw := resolve(t, base, aliceToken, decisionID, 1, "keep_read_only")
	if status != http.StatusOK {
		t.Fatalf("human resolve status=%d body=%s", status, raw)
	}
	if out.Outcome != "closed" || out.ChoiceID != "keep_read_only" || out.ClosedBy != coretest.Alice {
		t.Fatalf("unexpected close outcome: %+v", out)
	}

	status, _, eb, raw = resolve(t, base, aliceToken, decisionID, 1, "keep_read_only")
	if status != http.StatusConflict {
		t.Fatalf("second resolve status=%d body=%s", status, raw)
	}
	want := "Not applied: decision already closed as keep_read_only by usr_alice via operator_api"
	if eb.Error.Code != "decision_closed" || eb.Error.Message != want {
		t.Fatalf("loser error=%+v, want exact message %q", eb.Error, want)
	}
	if eb.Outcome.Reply != want || eb.Outcome.DecisionID != decisionID {
		t.Fatalf("loser outcome=%+v", eb.Outcome)
	}
	if got := env.Count(`SELECT COUNT(*) FROM events WHERE kind='decision.reply_not_applied'`); got != 1 {
		t.Fatalf("loser audit events=%d", got)
	}

	status, _, _, raw = resolve(t, base, aliceToken, "dec_missing", 1, "keep_read_only")
	if status != http.StatusNotFound {
		t.Fatalf("unknown decision status=%d body=%s", status, raw)
	}
}

func TestIngressDecisionReplyClosesThenReturnsStructuredLoserOutcome(t *testing.T) {
	env := coretest.New(t)
	base := newTestAPI(t, env)
	_, decisionID := env.Decision("api-reply-1", contract.TierRoutine)
	key := coretest.PrimaryKey(decisionID, 1)

	first := env.Structured(coretest.ConnA, decisionID, key, "opt_keep", "U_ALICE")
	status, _, raw := doJSON(t, http.MethodPost, base+"/v1/ingress/decision-replies", connAToken, first)
	if status != http.StatusOK {
		t.Fatalf("first reply status=%d body=%s", status, raw)
	}
	closed := decodeBody[resolveOutcome](t, raw)
	if closed.Outcome != "closed" || closed.ChoiceID != "opt_keep" {
		t.Fatalf("unexpected connector close outcome: %+v", closed)
	}
	if got := env.Str(`SELECT status FROM decisions WHERE decision_id=?`, decisionID); got != "closed" {
		t.Fatalf("decision status after connector reply=%q", got)
	}

	second := env.Structured(coretest.ConnA, decisionID, key, "opt_drop", "U_ALICE")
	status, _, raw = doJSON(t, http.MethodPost, base+"/v1/ingress/decision-replies", connAToken, second)
	if status != http.StatusConflict {
		t.Fatalf("loser reply status=%d body=%s", status, raw)
	}
	eb := decodeBody[errBody](t, raw)
	want := "Not applied: decision already closed as opt_keep by usr_alice via conn_a"
	if eb.Error.Message != want || eb.Outcome.Reply != want {
		t.Fatalf("loser body=%s, want exact reply %q", raw, want)
	}

	status, _, raw = doJSON(t, http.MethodPost, base+"/v1/ingress/decision-replies", connAToken, first)
	if status != http.StatusOK {
		t.Fatalf("replayed reply status=%d body=%s", status, raw)
	}
	duplicate := decodeBody[resolveOutcome](t, raw)
	if duplicate.Outcome != "duplicate" {
		t.Fatalf("replayed reply outcome=%+v", duplicate)
	}
}

func TestAmendDecisionEndpoint(t *testing.T) {
	env := coretest.New(t)
	base := newTestAPI(t, env)
	_, decisionID := env.Decision("api-amend-1", contract.TierRoutine)
	body := map[string]any{
		"expectedDecisionRevision": 1,
		"summary":                  "Keep v1 compatibility through v2?",
		"evidence":                 []string{"new evidence"},
		"choices":                  coretest.Choices(),
		"defaultChoiceId":          "opt_keep",
		"costOfWaiting":            "release remains blocked",
	}
	status, _, raw := doJSON(t, http.MethodPost, base+"/v1/decisions/"+decisionID+"/amend", aliceToken, body)
	if status != http.StatusOK {
		t.Fatalf("amend status=%d body=%s", status, raw)
	}
	ref := decodeBody[struct {
		DecisionID string `json:"decisionId"`
		Revision   int    `json:"revision"`
	}](t, raw)
	if ref.DecisionID != decisionID || ref.Revision != 2 {
		t.Fatalf("amend ref=%+v", ref)
	}
}

func TestHealthReportsHarnesses(t *testing.T) {
	env := coretest.New(t)
	base := newTestAPI(t, env)
	status, _, raw := doJSON(t, http.MethodGet, base+"/v1/health", "", nil)
	if status != http.StatusOK {
		t.Fatalf("health status=%d body=%s", status, raw)
	}
	if body := string(raw); !strings.Contains(body, "claude-code") || !strings.Contains(body, "codex") {
		t.Fatalf("health does not report harnesses: %s", body)
	}
}

func TestMalformedResolveJSONIsBadRequest(t *testing.T) {
	env := coretest.New(t)
	base := newTestAPI(t, env)
	req, err := http.NewRequest(http.MethodPost, base+"/v1/decisions/dec_x/resolve", strings.NewReader(`{"expectedDecisionRevision":"bad"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("malformed JSON status=%d body=%s", resp.StatusCode, raw)
	}
}

// Item 2: Operator API and connector ingress credentials are disjoint and connector tokens are connection-bound.
func TestCredentialSeparation(t *testing.T) {
	env := coretest.New(t)
	base := newTestAPI(t, env)
	sigB := env.Signal(coretest.ConnB, contract.WorkRequested, "issue", "api-cred-1")
	_, decisionID := env.Decision("api-cred-2", contract.TierRoutine)
	reply := env.Structured(coretest.ConnA, decisionID, coretest.PrimaryKey(decisionID, 1), "opt_keep", "U_BOB")

	// Operator API tokens (human or service) are refused on /v1/ingress/*.
	for _, tok := range []string{aliceToken, leadToken} {
		status, _, raw := doJSON(t, http.MethodPost, base+"/v1/ingress/signals", tok, sigB)
		if status != http.StatusForbidden {
			t.Fatalf("operator token on signal ingress status=%d body=%s", status, raw)
		}
		status, _, raw = doJSON(t, http.MethodPost, base+"/v1/ingress/decision-replies", tok, reply)
		if status != http.StatusForbidden {
			t.Fatalf("operator token on reply ingress status=%d body=%s", status, raw)
		}
	}
	// An unknown token is still just unauthenticated.
	if status, _, raw := doJSON(t, http.MethodPost, base+"/v1/ingress/signals", "nope", sigB); status != http.StatusUnauthorized {
		t.Fatalf("unknown token status=%d body=%s", status, raw)
	}
	if env.Count(`SELECT COUNT(*) FROM tasks`) != 1 || env.Str(`SELECT status FROM decisions WHERE decision_id=?`, decisionID) != "open" {
		t.Fatal("a rejected credential changed ledger state")
	}

	// A connector token for conn_a cannot speak for conn_b, on either envelope.
	status, _, raw := doJSON(t, http.MethodPost, base+"/v1/ingress/signals", connAToken, sigB)
	if status != http.StatusForbidden {
		t.Fatalf("conn_a token on a conn_b signal status=%d body=%s", status, raw)
	}
	if eb := decodeBody[errBody](t, raw); eb.Error.Code != "connection_not_bound" {
		t.Fatalf("error=%+v", eb.Error)
	}
	crossReply := env.Structured(coretest.ConnB, decisionID, coretest.PrimaryKey(decisionID, 1), "opt_keep", "U_BOB")
	if status, _, raw = doJSON(t, http.MethodPost, base+"/v1/ingress/decision-replies", connAToken, crossReply); status != http.StatusForbidden {
		t.Fatalf("conn_a token on a conn_b reply status=%d body=%s", status, raw)
	}
	if env.Count(`SELECT COUNT(*) FROM tasks`) != 1 || env.Count(`SELECT COUNT(*) FROM ingress`) != 1 {
		t.Fatal("a mis-bound connector token reached Core")
	}

	// Connector tokens are refused on the Operator API.
	status, _, raw = doJSON(t, http.MethodGet, base+"/v1/view", connAToken, nil)
	if status != http.StatusForbidden {
		t.Fatalf("connector token on /v1/view status=%d body=%s", status, raw)
	}
	for _, path := range []string{"/resolve", "/amend"} {
		status, _, raw = doJSON(t, http.MethodPost, base+"/v1/decisions/"+decisionID+path, connAToken, map[string]any{"expectedDecisionRevision": 1, "choiceId": "opt_keep"})
		if status != http.StatusForbidden {
			t.Fatalf("connector token on %s status=%d body=%s", path, status, raw)
		}
	}
	if env.Str(`SELECT status FROM decisions WHERE decision_id=?`, decisionID) != "open" {
		t.Fatal("a connector token resolved a decision through the Operator API")
	}

	// The bound token still works for its own connection.
	if status, _, raw = doJSON(t, http.MethodPost, base+"/v1/ingress/decision-replies", connAToken, reply); status != http.StatusOK {
		t.Fatalf("bound connector reply status=%d body=%s", status, raw)
	}
}

func TestNewServerRejectsAmbiguousCredentials(t *testing.T) {
	env := coretest.New(t)
	for name, cfg := range map[string]api.Config{
		"shared token":      {Tokens: map[string]string{"t": coretest.Alice}, ConnectorTokens: map[string][]string{"t": {coretest.ConnA}}},
		"unbound connector": {ConnectorTokens: map[string][]string{"c": nil}},
	} {
		cfg.Store, cfg.Engine = env.St, env.E
		if _, err := api.NewServer(cfg); err == nil {
			t.Fatalf("%s: NewServer accepted an ambiguous credential config", name)
		}
	}
}
