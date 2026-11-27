package connector_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/connector"
	"github.com/duchoang/wolong/internal/contract"
)

const (
	webhookConn      = "conn_webhook"
	webhookAuthToken = "webhook_token"
	webhookSigHeader = "X-Test-Signature"
)

var webhookSecret = []byte("webhook test secret")

func webhookSignal(sourceEventID string) contract.NormalizedSignal {
	return contract.NormalizedSignal{
		SchemaVersion: contract.SchemaVersion, EnvelopeType: contract.EnvelopeNormalizedSignal,
		ConnectionID: webhookConn, SourceEventID: sourceEventID,
		OccurredAt: "2026-11-26T09:00:00Z", ReceivedAt: "2026-11-26T09:00:01Z",
		ExternalRef: contract.ExternalRef{Kind: "issue", ID: "I-1"}, SignalKind: contract.WorkRequested,
		Actor:            contract.Actor{ExternalActorID: "u1", VerifiedByPlatform: true},
		UntrustedPayload: contract.UntrustedPayload{Title: "title", Body: "body"},
	}
}

func webhookBody(sourceEventID string) []byte {
	raw, err := json.Marshal(webhookSignal(sourceEventID))
	if err != nil {
		panic(err)
	}
	return raw
}

func signWebhookBody(body []byte) string {
	mac := hmac.New(sha256.New, webhookSecret)
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func normalizeTestWebhook(ctx context.Context, _ *http.Request, body []byte) (contract.NormalizedSignal, error) {
	if err := ctx.Err(); err != nil {
		return contract.NormalizedSignal{}, err
	}
	var sig contract.NormalizedSignal
	if err := json.Unmarshal(body, &sig); err != nil {
		return contract.NormalizedSignal{}, err
	}
	return sig, nil
}

func newTestWebhookIngress(t *testing.T, q connector.WebhookIngestQueue, cl *connector.Client, maxBody int64) *connector.WebhookIngress {
	t.Helper()
	wi, err := connector.NewWebhookIngress(connector.WebhookIngressConfig{
		Verifier:        connector.NewHMACSHA256Verifier(webhookSecret, webhookSigHeader),
		Normalizer:      connector.WebhookNormalizerFunc(normalizeTestWebhook),
		Queue:           q,
		Client:          cl,
		MaxBodyBytes:    maxBody,
		AckBudget:       500 * time.Millisecond,
		DrainInterval:   10 * time.Millisecond,
		DrainBatchSize:  10,
		ForwardTimeout:  250 * time.Millisecond,
		RetryBackoff:    10 * time.Millisecond,
		MaxRetryBackoff: 40 * time.Millisecond,
		Logf:            t.Logf,
	})
	if err != nil {
		t.Fatal(err)
	}
	return wi
}

func postWebhook(t *testing.T, url string, body []byte, signed bool) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if signed {
		req.Header.Set(webhookSigHeader, signWebhookBody(body))
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func queueEntryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

type webhookCore struct {
	mu               sync.Mutex
	status           int
	failuresBeforeOK int
	attempts         []contract.NormalizedSignal
	accepted         []contract.NormalizedSignal
	tokens           []string
	seen             map[string]bool
	effects          int
}

func newWebhookCore(t *testing.T) (*webhookCore, *connector.Client) {
	t.Helper()
	core := &webhookCore{seen: map[string]bool{}}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/ingress/signals" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var sig contract.NormalizedSignal
		if err := json.NewDecoder(r.Body).Decode(&sig); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		core.mu.Lock()
		core.attempts = append(core.attempts, sig)
		core.tokens = append(core.tokens, r.Header.Get("Authorization"))
		st := core.status
		if st == 0 {
			st = http.StatusOK
		}
		if core.failuresBeforeOK > 0 {
			core.failuresBeforeOK--
			st = http.StatusServiceUnavailable
		}
		if st >= 200 && st <= 299 {
			core.accepted = append(core.accepted, sig)
			key := sig.ConnectionID + "\x00" + sig.SourceEventID
			if !core.seen[key] {
				core.seen[key] = true
				core.effects++
			}
		}
		core.mu.Unlock()
		w.WriteHeader(st)
		_, _ = w.Write([]byte(`{"outcome":"accepted"}`))
	}))
	t.Cleanup(ts.Close)
	return core, connector.NewClient(ts.URL, webhookAuthToken, nil)
}

func (c *webhookCore) setStatus(status int) {
	c.mu.Lock()
	c.status = status
	c.mu.Unlock()
}

func (c *webhookCore) setFailuresBeforeOK(n int) {
	c.mu.Lock()
	c.failuresBeforeOK = n
	c.mu.Unlock()
}

func (c *webhookCore) counts() (attempts, accepted, effects int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.attempts), len(c.accepted), c.effects
}

func (c *webhookCore) acceptedSignals() []contract.NormalizedSignal {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]contract.NormalizedSignal(nil), c.accepted...)
}

func (c *webhookCore) firstToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.tokens) == 0 {
		return ""
	}
	return c.tokens[0]
}

type blockingWebhookCore struct {
	hits      atomic.Int32
	release   chan struct{}
	closeOnce sync.Once
}

func newBlockingWebhookCore(t *testing.T) (*blockingWebhookCore, *connector.Client) {
	t.Helper()
	core := &blockingWebhookCore{release: make(chan struct{})}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		core.hits.Add(1)
		<-core.release
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() {
		core.closeOnce.Do(func() { close(core.release) })
		ts.Close()
	})
	return core, connector.NewClient(ts.URL, webhookAuthToken, nil)
}

func openWebhookQueue(t *testing.T, dir string) *connector.FileIngestQueue {
	t.Helper()
	q, err := connector.OpenFileIngestQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func TestWebhookRejectsMissingOrInvalidSignatureWithoutPersisting(t *testing.T) {
	dir := t.TempDir()
	q := openWebhookQueue(t, dir)
	core, cl := newWebhookCore(t)
	wi := newTestWebhookIngress(t, q, cl, 0)
	upstream := httptest.NewServer(wi)
	defer upstream.Close()

	body := webhookBody("e-unauthorized")
	if status := postWebhook(t, upstream.URL, body, false); status != http.StatusUnauthorized {
		t.Fatalf("missing signature status=%d, want 401", status)
	}
	req, err := http.NewRequest(http.MethodPost, upstream.URL, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(webhookSigHeader, "sha256="+strings.Repeat("0", 64))
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("invalid signature status=%d, want 403", resp.StatusCode)
	}
	if names := queueEntryNames(t, dir); len(names) != 0 {
		t.Fatalf("rejected webhooks persisted files %v", names)
	}
	if attempts, accepted, _ := core.counts(); attempts != 0 || accepted != 0 {
		t.Fatalf("rejected webhooks reached Core: attempts=%d accepted=%d", attempts, accepted)
	}
}

func TestWebhookRejectsMethodOversizeAndMalformedWithoutPersisting(t *testing.T) {
	dir := t.TempDir()
	q := openWebhookQueue(t, dir)
	_, cl := newWebhookCore(t)
	wi := newTestWebhookIngress(t, q, cl, 1024)
	upstream := httptest.NewServer(wi)
	defer upstream.Close()

	resp, err := http.Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodPost {
		t.Fatalf("GET status=%d Allow=%q, want 405 POST", resp.StatusCode, resp.Header.Get("Allow"))
	}

	oversized := bytes.Repeat([]byte("x"), 1025)
	if status := postWebhook(t, upstream.URL, oversized, true); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status=%d, want 413", status)
	}

	malformed := []byte(`{"not-json`)
	if status := postWebhook(t, upstream.URL, malformed, true); status != http.StatusBadRequest {
		t.Fatalf("malformed body status=%d, want 400", status)
	}

	unnormalizable := webhookBody("")
	if status := postWebhook(t, upstream.URL, unnormalizable, true); status != http.StatusBadRequest {
		t.Fatalf("unnormalizable body status=%d, want 400", status)
	}

	if names := queueEntryNames(t, dir); len(names) != 0 {
		t.Fatalf("rejected requests persisted files %v", names)
	}
}

func TestWebhookAcceptedIntoDurableQueueWithoutContactingCore(t *testing.T) {
	dir := t.TempDir()
	q := openWebhookQueue(t, dir)
	blocking, cl := newBlockingWebhookCore(t)
	wi := newTestWebhookIngress(t, q, cl, 0)
	upstream := httptest.NewServer(wi)
	defer upstream.Close()

	body := webhookBody("e-fast")
	started := time.Now()
	status := postWebhook(t, upstream.URL, body, true)
	elapsed := time.Since(started)
	if status != http.StatusAccepted {
		t.Fatalf("status=%d, want 202", status)
	}
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("webhook ack took %s, exceeding its 500ms budget", elapsed)
	}
	if hits := blocking.hits.Load(); hits != 0 {
		t.Fatalf("ServeHTTP contacted Core %d times", hits)
	}
	records, err := q.List(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].Signal.SourceEventID != "e-fast" {
		t.Fatalf("pending records after 202: %+v", records)
	}
	if want := connector.WebhookSignalDedupKey(webhookSignal("e-fast")); records[0].DedupKey != want {
		t.Fatalf("dedupKey=%q, want %q", records[0].DedupKey, want)
	}
}

type failingWebhookQueue struct {
	calls atomic.Int32
}

func (q *failingWebhookQueue) Enqueue(context.Context, contract.NormalizedSignal) (connector.WebhookIngestRecord, error) {
	q.calls.Add(1)
	return connector.WebhookIngestRecord{}, errors.New("forced durable write failure")
}
func (q *failingWebhookQueue) List(context.Context, int) ([]connector.WebhookIngestRecord, error) {
	return nil, nil
}
func (q *failingWebhookQueue) Ack(context.Context, string) error { return nil }
func (q *failingWebhookQueue) Close() error                      { return nil }

func TestWebhookPersistenceFailureReturns503(t *testing.T) {
	q := &failingWebhookQueue{}
	_, cl := newWebhookCore(t)
	wi := newTestWebhookIngress(t, q, cl, 0)
	upstream := httptest.NewServer(wi)
	defer upstream.Close()

	if status := postWebhook(t, upstream.URL, webhookBody("e-disk"), true); status != http.StatusServiceUnavailable {
		t.Fatalf("persistence failure status=%d, want 503", status)
	}
	if q.calls.Load() != 1 {
		t.Fatalf("queue calls=%d, want 1", q.calls.Load())
	}
}

func TestWebhookQueueRestartDrainOnceAcksOnlyAfterCoreAcceptance(t *testing.T) {
	dir := t.TempDir()
	q1 := openWebhookQueue(t, dir)
	core, cl := newWebhookCore(t)
	core.setStatus(http.StatusServiceUnavailable)
	wi1 := newTestWebhookIngress(t, q1, cl, 0)
	upstream := httptest.NewServer(wi1)

	if status := postWebhook(t, upstream.URL, webhookBody("e-restart"), true); status != http.StatusAccepted {
		t.Fatalf("status=%d, want 202", status)
	}
	upstream.Close()
	if err := q1.Close(); err != nil {
		t.Fatal(err)
	}

	q2 := openWebhookQueue(t, dir)
	recovered, err := q2.List(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recovered) != 1 || recovered[0].Signal.SourceEventID != "e-restart" {
		t.Fatalf("recovered records: %+v", recovered)
	}

	wi2 := newTestWebhookIngress(t, q2, cl, 0)
	acked, err := wi2.DrainOnce(context.Background())
	if err == nil || acked != 0 {
		t.Fatalf("drain while Core refuses: acked=%d err=%v", acked, err)
	}
	if len(recovered) != 1 || len(queueEntryNames(t, dir)) != 1 {
		t.Fatalf("unaccepted record was removed: recovered=%d files=%v", len(recovered), queueEntryNames(t, dir))
	}

	core.setStatus(http.StatusOK)
	acked, err = wi2.DrainOnce(context.Background())
	if err != nil || acked != 1 {
		t.Fatalf("drain after recovery: acked=%d err=%v", acked, err)
	}
	accepted := core.acceptedSignals()
	if len(accepted) != 1 || accepted[0].SourceEventID != "e-restart" {
		t.Fatalf("accepted signals: %+v", accepted)
	}
	if token := core.firstToken(); token != "Bearer "+webhookAuthToken {
		t.Fatalf("Core authorization header %q", token)
	}
	if names := queueEntryNames(t, dir); len(names) != 0 {
		t.Fatalf("acked record leaked files %v", names)
	}
}

func waitForWebhookCondition(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestWebhookRunDrainsRecoveredRecordWhenCoreRecovers(t *testing.T) {
	dir := t.TempDir()
	q1 := openWebhookQueue(t, dir)
	if _, err := q1.Enqueue(context.Background(), webhookSignal("e-run")); err != nil {
		t.Fatal(err)
	}
	if err := q1.Close(); err != nil {
		t.Fatal(err)
	}
	q2 := openWebhookQueue(t, dir)

	core, cl := newWebhookCore(t)
	core.setStatus(http.StatusServiceUnavailable)
	wi := newTestWebhookIngress(t, q2, cl, 0)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		wi.Run(ctx)
	}()

	time.Sleep(30 * time.Millisecond) // prove the 503 period leaves the record queued
	if names := queueEntryNames(t, dir); len(names) != 1 {
		t.Fatalf("record disappeared before Core acceptance: %v", names)
	}
	core.setStatus(http.StatusOK)
	waitForWebhookCondition(t, 2*time.Second, "Run to drain and ack", func() bool {
		_, accepted, _ := core.counts()
		return accepted == 1 && len(queueEntryNames(t, dir)) == 0
	})
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop after cancellation")
	}
}

func TestWebhookDrainOnceRetriesTransientFailureWithinBound(t *testing.T) {
	dir := t.TempDir()
	q := openWebhookQueue(t, dir)
	core, cl := newWebhookCore(t)
	wi := newTestWebhookIngress(t, q, cl, 0)

	if _, err := q.Enqueue(context.Background(), webhookSignal("e-retry")); err != nil {
		t.Fatal(err)
	}
	core.setFailuresBeforeOK(2)
	acked, err := wi.DrainOnce(context.Background())
	if err != nil || acked != 1 {
		t.Fatalf("transient failure was not retried to success: acked=%d err=%v", acked, err)
	}
	if attempts, accepted, _ := core.counts(); attempts != 3 || accepted != 1 {
		t.Fatalf("attempts=%d accepted=%d, want exactly 3 attempts and 1 acceptance", attempts, accepted)
	}

	if _, err := q.Enqueue(context.Background(), webhookSignal("e-retry-bound")); err != nil {
		t.Fatal(err)
	}
	core.setFailuresBeforeOK(3)
	attemptsBefore, _, _ := core.counts()
	acked, err = wi.DrainOnce(context.Background())
	if err == nil || acked != 0 {
		t.Fatalf("exhausted retry bound: acked=%d err=%v", acked, err)
	}
	attemptsAfter, _, _ := core.counts()
	if attemptsAfter-attemptsBefore != 3 {
		t.Fatalf("failed record saw %d attempts, want the configured bound of 3", attemptsAfter-attemptsBefore)
	}
	if names := queueEntryNames(t, dir); len(names) != 1 {
		t.Fatalf("record removed after an unaccepted bounded retry: %v", names)
	}
}

func TestWebhookDuplicateDeliveriesPreserveDedupKeyAndDrainWithoutFileLeaks(t *testing.T) {
	dir := t.TempDir()
	q := openWebhookQueue(t, dir)
	core, cl := newWebhookCore(t)
	wi := newTestWebhookIngress(t, q, cl, 0)
	upstream := httptest.NewServer(wi)
	defer upstream.Close()

	body := webhookBody("e-duplicate")
	for i := 0; i < 2; i++ {
		if status := postWebhook(t, upstream.URL, body, true); status != http.StatusAccepted {
			t.Fatalf("duplicate delivery %d status=%d, want 202", i, status)
		}
	}
	records, err := q.List(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || records[0].ID == records[1].ID {
		t.Fatalf("duplicate queue records: %+v", records)
	}
	wantKey := connector.WebhookSignalDedupKey(webhookSignal("e-duplicate"))
	for _, rec := range records {
		if rec.DedupKey != wantKey {
			t.Fatalf("record %s dedupKey=%q, want %q", rec.ID, rec.DedupKey, wantKey)
		}
	}

	acked, err := wi.DrainOnce(context.Background())
	if err != nil || acked != 2 {
		t.Fatalf("drain duplicates: acked=%d err=%v", acked, err)
	}
	accepted := core.acceptedSignals()
	if len(accepted) != 2 {
		t.Fatalf("Core posts=%d, want the at-least-once duplicate replay of 2", len(accepted))
	}
	for _, sig := range accepted {
		if sig.ConnectionID != webhookConn || sig.SourceEventID != "e-duplicate" {
			t.Fatalf("duplicate did not preserve its Core dedup identity: %+v", sig)
		}
	}
	if _, _, effects := core.counts(); effects != 1 {
		t.Fatalf("idempotent Core effects=%d, want exactly 1", effects)
	}
	if names := queueEntryNames(t, dir); len(names) != 0 {
		t.Fatalf("duplicate drain leaked files %v", names)
	}
}

func TestFileIngestQueueRecoversOldestFirstAndAckIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	q := openWebhookQueue(t, dir)
	first, err := q.Enqueue(context.Background(), webhookSignal("e-first"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := q.Enqueue(context.Background(), webhookSignal("e-second"))
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := openWebhookQueue(t, dir)
	records, err := reopened.List(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || records[0].ID != first.ID || records[1].ID != second.ID {
		t.Fatalf("recovery order: %+v, want %s then %s", records, first.ID, second.ID)
	}
	if err := reopened.Ack(context.Background(), first.ID); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Ack(context.Background(), first.ID); err != nil {
		t.Fatalf("ack of an already missing record must be idempotent: %v", err)
	}
	if err := reopened.Ack(context.Background(), "../escape"); err == nil {
		t.Fatal("a malformed record id was accepted")
	}
	records, err = reopened.List(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].ID != second.ID {
		t.Fatalf("records after ack: %+v", records)
	}
}
