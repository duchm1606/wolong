package connector_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/connector"
	"github.com/duchoang/wolong/internal/connector/fake"
	"github.com/duchoang/wolong/internal/contract"
)

// ingressCore fronts a stubCore (outbound API) with a programmable
// POST /v1/ingress/signals.
type ingressCore struct {
	*stubCore
	mu     sync.Mutex
	got    []contract.NormalizedSignal
	tokens []string
	status map[string]int // sourceEventId -> HTTP status to answer; absent = 200
}

func newIngressCore(t *testing.T) (*ingressCore, *connector.Client) {
	t.Helper()
	stub, stubClient := newStubCore(t, conn)
	ic := &ingressCore{stubCore: stub, status: map[string]int{}}
	target, err := url.Parse(stubClient.Base())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/ingress/signals", func(w http.ResponseWriter, r *http.Request) {
		var sig contract.NormalizedSignal
		if err := json.NewDecoder(r.Body).Decode(&sig); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		ic.mu.Lock()
		ic.got = append(ic.got, sig)
		ic.tokens = append(ic.tokens, r.Header.Get("Authorization"))
		st := ic.status[sig.SourceEventID]
		ic.mu.Unlock()
		if st != 0 && st != 200 {
			w.WriteHeader(st)
			w.Write([]byte(`{"error":{"code":"scripted","message":"scripted refusal"}}`))
			return
		}
		w.Write([]byte(`{"outcome":"accepted"}`))
	})
	mux.Handle("/", proxy)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ic, connector.NewClient(ts.URL, testToken, nil)
}

func (c *ingressCore) forwarded() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var ids []string
	for _, s := range c.got {
		ids = append(ids, s.SourceEventID)
	}
	return ids
}

func (c *ingressCore) setStatus(id string, st int) {
	c.mu.Lock()
	c.status[id] = st
	c.mu.Unlock()
}

func sig(id string) contract.NormalizedSignal {
	return contract.NormalizedSignal{
		SchemaVersion: contract.SchemaVersion, EnvelopeType: contract.EnvelopeNormalizedSignal, ConnectionID: conn, SourceEventID: id,
		OccurredAt: "2026-11-26T09:00:00Z", ReceivedAt: "2026-11-26T09:00:01Z",
		ExternalRef: contract.ExternalRef{Kind: "issue", ID: "I-1"}, SignalKind: contract.WorkRequested,
	}
}

func TestPostSignalSendsBearerAndBody(t *testing.T) {
	core, cl := newIngressCore(t)
	if err := cl.PostSignal(context.Background(), sig("e1")); err != nil {
		t.Fatal(err)
	}
	if ids := core.forwarded(); !reflect.DeepEqual(ids, []string{"e1"}) || core.tokens[0] != "Bearer "+testToken {
		t.Fatalf("%v %v", ids, core.tokens)
	}
	core.setStatus("e2", 400)
	var he *connector.HTTPError
	if err := cl.PostSignal(context.Background(), sig("e2")); !errors.As(err, &he) || he.Status != 400 || he.Code != "scripted" {
		t.Fatalf("want an *HTTPError 400, got %v", err)
	}
}

func TestInboundPollForwardsAndAdvancesCursor(t *testing.T) {
	core, cl := newIngressCore(t)
	ad := fake.NewPolling()
	ad.SetBatchSize(2)
	ad.Enqueue(sig("e1"), sig("e2"), sig("e3"))
	w := newWorker(t, core.stubCore, cl, ad, newClock())

	if !step(t, w) { // forwarding signals counts as work
		t.Fatal("forwarding signals must report work")
	}
	if ids := core.forwarded(); !reflect.DeepEqual(ids, []string{"e1", "e2"}) {
		t.Fatalf("first batch %v", ids)
	}
	step(t, w)
	step(t, w)
	if ids := core.forwarded(); !reflect.DeepEqual(ids, []string{"e1", "e2", "e3"}) {
		t.Fatalf("every signal exactly once, in order: %v", ids)
	}
	if step(t, w) {
		t.Fatal("an empty poll is not work")
	}
	if got, want := ad.PollCursors(), []string{"", "2", "3", "3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("cursors %v, want %v", got, want)
	}
}

func TestInboundPollFailureDoesNotStarveOutbound(t *testing.T) {
	core, cl := newIngressCore(t)
	ad := fake.NewPolling()
	ad.FailPolls(errors.New("platform 500"))
	ad.Enqueue(sig("e1"))
	w := newWorker(t, core.stubCore, cl, ad, newClock())

	core.push(decision(conn, "k1", false))
	if !step(t, w) {
		t.Fatal("outbound must still be handled")
	}
	if r := lastReceipt(t, core.stubCore); r.DeliveryKey != "k1" || r.Status != contract.DeliveryDelivered {
		t.Fatalf("receipt %+v", r)
	}
	if len(core.forwarded()) != 0 {
		t.Fatal("nothing was polled successfully")
	}
	step(t, w) // the next poll retries from the unchanged cursor and succeeds
	if ids := core.forwarded(); !reflect.DeepEqual(ids, []string{"e1"}) {
		t.Fatalf("%v", ids)
	}
	if got, want := ad.PollCursors(), []string{"", ""}; !reflect.DeepEqual(got, want) {
		t.Fatalf("a failed poll must not move the cursor: %v, want %v", got, want)
	}
}

// A transient Core failure keeps the cursor, replays the batch (Core dedups),
// and reports no progress so Run backs off instead of hammering Core.
func TestInboundTransientIngressFailureKeepsCursor(t *testing.T) {
	core, cl := newIngressCore(t)
	ad := fake.NewPolling()
	ad.Enqueue(sig("e1"), sig("e2"))
	core.setStatus("e2", 503)
	w := newWorker(t, core.stubCore, cl, ad, newClock())

	core.push(decision(conn, "k1", false))
	if !step(t, w) { // outbound still delivered in the same RunOnce
		t.Fatal("outbound must be handled")
	}
	if ids := core.forwarded(); !reflect.DeepEqual(ids, []string{"e1", "e2"}) {
		t.Fatalf("%v", ids)
	}
	if step(t, w) {
		t.Fatal("a replay that fails again is no progress")
	}
	core.setStatus("e2", 200)
	if !step(t, w) {
		t.Fatal("recovered forward is work")
	}
	if step(t, w) {
		t.Fatal("cursor advanced: nothing left")
	}
	if got, want := ad.PollCursors(), []string{"", "", "", "2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("cursors %v, want %v", got, want)
	}
}

// Core definitively refusing one signal must not wedge the ones behind it.
func TestInboundPermanentRefusalIsSkipped(t *testing.T) {
	core, cl := newIngressCore(t)
	ad := fake.NewPolling()
	ad.Enqueue(sig("bad"), sig("good"))
	core.setStatus("bad", 400)
	w := newWorker(t, core.stubCore, cl, ad, newClock())
	step(t, w)
	step(t, w)
	if ids := core.forwarded(); !reflect.DeepEqual(ids, []string{"bad", "good"}) {
		t.Fatalf("a refused signal is not retried and does not block: %v", ids)
	}
	if got := ad.PollCursors(); got[len(got)-1] != "2" {
		t.Fatalf("cursor must have advanced past the refused signal: %v", got)
	}
}

// 401/403 describe the connector's standing, not the signal: never skip them.
func TestInboundAuthRefusalKeepsCursor(t *testing.T) {
	for _, st := range []int{401, 403, 429} {
		core, cl := newIngressCore(t)
		ad := fake.NewPolling()
		ad.Enqueue(sig("e1"))
		core.setStatus("e1", st)
		w := newWorker(t, core.stubCore, cl, ad, newClock())
		step(t, w)
		step(t, w)
		if got := ad.PollCursors(); got[len(got)-1] != "" {
			t.Fatalf("HTTP %d: cursor advanced past an unaccepted signal: %v", st, got)
		}
	}
}

func TestInboundNotPolledWhenDisabledOrNotAPoller(t *testing.T) {
	core, cl := newIngressCore(t)
	ad := fake.NewPolling()
	ad.Enqueue(sig("e1"))
	core.setConfig(func(c *connector.ConnectionConfig) { c.Enabled = false })
	w := newWorker(t, core.stubCore, cl, ad, newClock())
	step(t, w)
	if len(ad.PollCursors()) != 0 || len(core.forwarded()) != 0 {
		t.Fatal("a disabled connection must not poll")
	}

	core2, cl2 := newIngressCore(t)
	plain := fake.New() // push-only: not a Poller
	if _, ok := any(plain).(connector.Poller); ok {
		t.Fatal("the plain fake adapter must stay push-only")
	}
	w2 := newWorker(t, core2.stubCore, cl2, plain, newClock())
	core2.push(decision(conn, "k1", false))
	step(t, w2)
	if len(core2.forwarded()) != 0 || lastReceipt(t, core2.stubCore).Status != contract.DeliveryDelivered {
		t.Fatal("a non-Poller adapter keeps its outbound-only behavior")
	}
}

type hangPoller struct{ *fake.Adapter }

func (hangPoller) Poll(ctx context.Context, _ string) ([]contract.NormalizedSignal, string, error) {
	<-ctx.Done()
	return nil, "", ctx.Err()
}

type panicPoller struct{ *fake.Adapter }

func (panicPoller) Poll(context.Context, string) ([]contract.NormalizedSignal, string, error) {
	panic("poll boom")
}

// A poll that never answers, or panics, is bounded and cannot stop outbound delivery.
func TestInboundHangOrPanicDoesNotStarveOutbound(t *testing.T) {
	for name, ad := range map[string]connector.Adapter{"hang": hangPoller{fake.New()}, "panic": panicPoller{fake.New()}} {
		core, cl := newIngressCore(t)
		w, err := connector.NewWorker(connector.WorkerConfig{ConnectionID: conn, Client: cl, Adapter: ad, Now: newClock().Now,
			AttemptTimeout: 50 * time.Millisecond, ClaimTTL: time.Minute, Logf: t.Logf})
		if err != nil {
			t.Fatal(err)
		}
		core.push(decision(conn, "k1", false))
		done := make(chan error, 1)
		go func() { _, err := w.RunOnce(context.Background()); done <- err }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s: a poll failure must not surface as a RunOnce error: %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: RunOnce blocked on the inbound poll", name)
		}
		if lastReceipt(t, core.stubCore).DeliveryKey != "k1" {
			t.Fatalf("%s: outbound starved", name)
		}
	}
}
