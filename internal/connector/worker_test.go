package connector_test

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/connector"
	"github.com/duchoang/wolong/internal/connector/fake"
	"github.com/duchoang/wolong/internal/contract"
)

const conn = "conn_x"

func newWorker(t *testing.T, core *stubCore, cl *connector.Client, ad connector.Adapter, clk *clock) *connector.Worker {
	t.Helper()
	w, err := connector.NewWorker(connector.WorkerConfig{ConnectionID: conn, Client: cl, Adapter: ad, Now: clk.Now,
		AttemptTimeout: time.Second, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func step(t *testing.T, w *connector.Worker) bool {
	t.Helper()
	worked, err := w.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return worked
}

func lastReceipt(t *testing.T, c *stubCore) contract.DeliveryReceipt {
	t.Helper()
	r := c.receiptList()
	if len(r) == 0 {
		t.Fatal("no receipt was posted")
	}
	return r[len(r)-1]
}

// TestBoundaryImports proves the decoupling claim: nothing under
// internal/connector (tests included) imports Core or the store, directly or
// through any dependency.
func TestBoundaryImports(t *testing.T) {
	forbidden := func(p string) bool {
		return strings.Contains(p, "wolong/internal/core") || strings.Contains(p, "wolong/internal/store") || strings.Contains(p, "wolong/internal/api")
	}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if forbidden(p) {
				t.Errorf("%s imports %s", path, p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	gobin := "go"
	if root := runtime.GOROOT(); root != "" {
		if c := filepath.Join(root, "bin", "go"); fileExists(c) {
			gobin = c
		}
	}
	out, err := exec.Command(gobin, "list", "-test", "-deps", "./...").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	for _, dep := range strings.Fields(string(out)) {
		if forbidden(dep) {
			t.Errorf("transitive dependency on %s", dep)
		}
	}
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestDecisionDeliveryDeliversAndRetriesAtLeastOnce(t *testing.T) {
	core, cl := newStubCore(t, conn)
	ad := fake.New()
	ad.Script("k1", fake.Retryable("503"))
	clk := newClock()
	w := newWorker(t, core, cl, ad, clk)

	core.push(decision(conn, "k1", false))
	if !step(t, w) {
		t.Fatal("nothing handled")
	}
	r := lastReceipt(t, core)
	if r.Status != contract.DeliveryRetryableError || r.DeliveryKey != "k1" || r.ConnectionID != conn || r.Error == nil {
		t.Fatalf("receipt after 503: %+v", r)
	}

	// Core re-offers it (isRetry, same key): the worker sends it again.
	core.push(decision(conn, "k1", true))
	step(t, w)
	r = lastReceipt(t, core)
	if r.Status != contract.DeliveryDelivered || r.ExternalMessageID == "" || r.Error != nil {
		t.Fatalf("retry receipt: %+v", r)
	}
	calls := ad.CallsFor("decision", "k1")
	if len(calls) != 2 || calls[0].IsRetry || !calls[1].IsRetry {
		t.Fatalf("adapter saw %+v, want first attempt then isRetry=true on the same key", calls)
	}
}

func TestWritebackRetryRules(t *testing.T) {
	type tc struct {
		name       string
		action     contract.WritebackAction
		retry      bool
		setup      func(a *fake.Adapter)
		wantStatus contract.DeliveryStatus
		wantWrite  int // Writeback calls
		wantRecon  int // Reconcile calls
		wantMsgID  string
	}
	cases := []tc{
		{name: "first attempt of a non-idempotent action is sent without reconciling", action: contract.ActionTransitionState,
			wantStatus: contract.DeliveryDelivered, wantWrite: 1},
		{name: "idempotent action retries blindly", action: contract.ActionUpdateMessage, retry: true,
			wantStatus: contract.DeliveryDelivered, wantWrite: 1},
		{name: "reconcilable action: reconcile says not landed, so retry", action: contract.ActionPostComment, retry: true,
			setup:      func(a *fake.Adapter) { a.SetReconcile("k", connector.ReconcileResult{Landed: false}, nil) },
			wantStatus: contract.DeliveryDelivered, wantWrite: 1, wantRecon: 1},
		{name: "reconcilable action: reconcile says landed, so never re-send", action: contract.ActionPostComment, retry: true,
			setup: func(a *fake.Adapter) {
				a.SetReconcile("k", connector.ReconcileResult{Landed: true, ExternalMessageID: "m_landed"}, nil)
			},
			wantStatus: contract.DeliveryDelivered, wantWrite: 0, wantRecon: 1, wantMsgID: "m_landed"},
		{name: "reconcilable action: reconcile fails, so stop and report uncertain", action: contract.ActionPostComment, retry: true,
			setup: func(a *fake.Adapter) {
				a.SetReconcile("k", connector.ReconcileResult{}, errors.New("upstream search down"))
			},
			wantStatus: contract.DeliveryUncertain, wantWrite: 0, wantRecon: 1},
		{name: "neither idempotent nor reconcilable: no blind retry, uncertain", action: contract.ActionTransitionState, retry: true,
			wantStatus: contract.DeliveryUncertain, wantWrite: 0, wantRecon: 0},
		{name: "attach_artifact is not idempotent either", action: contract.ActionAttachArtifact, retry: true,
			wantStatus: contract.DeliveryUncertain, wantWrite: 0, wantRecon: 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			core, cl := newStubCore(t, conn)
			ad := fake.New()
			if c.setup != nil {
				c.setup(ad)
			}
			w := newWorker(t, core, cl, ad, newClock())
			core.push(writeback(conn, "k", c.action, c.retry))
			step(t, w)
			r := lastReceipt(t, core)
			if r.Status != c.wantStatus {
				t.Fatalf("status %s, want %s (%+v)", r.Status, c.wantStatus, r)
			}
			if got := len(ad.CallsFor("writeback", "k")); got != c.wantWrite {
				t.Fatalf("Writeback calls=%d, want %d", got, c.wantWrite)
			}
			if got := len(ad.CallsFor("reconcile", "k")); got != c.wantRecon {
				t.Fatalf("Reconcile calls=%d, want %d", got, c.wantRecon)
			}
			if c.wantMsgID != "" && r.ExternalMessageID != c.wantMsgID {
				t.Fatalf("externalMessageId=%q, want %q", r.ExternalMessageID, c.wantMsgID)
			}
			if c.wantStatus != contract.DeliveryDelivered && (r.Error == nil || *r.Error == "") {
				t.Fatalf("a non-delivered receipt must say why: %+v", r)
			}
		})
	}
}

func TestWritebackLostResponseIsReconciledNotDuplicated(t *testing.T) {
	core, cl := newStubCore(t, conn)
	ad := fake.New()
	ad.Script("k", fake.TimeoutAfterLanding()) // the comment posted, the answer was lost
	w := newWorker(t, core, cl, ad, newClock())

	core.push(writeback(conn, "k", contract.ActionPostComment, false))
	step(t, w)
	if r := lastReceipt(t, core); r.Status != contract.DeliveryUncertain {
		t.Fatalf("lost response: %+v", r)
	}
	core.push(writeback(conn, "k", contract.ActionPostComment, true))
	step(t, w)
	r := lastReceipt(t, core)
	if r.Status != contract.DeliveryDelivered || r.ExternalMessageID == "" {
		t.Fatalf("after reconcile: %+v", r)
	}
	if n := len(ad.CallsFor("writeback", "k")); n != 1 {
		t.Fatalf("the comment was posted %d times, want exactly 1", n)
	}
}

func TestUnsupportedActionIsPermanent(t *testing.T) {
	core, cl := newStubCore(t, conn)
	ad := fake.New()
	m := ad.Manifest()
	m.WritebackActions = []contract.WritebackAction{contract.ActionPostComment}
	ad.SetManifest(m)
	w := newWorker(t, core, cl, ad, newClock())
	core.push(writeback(conn, "k", contract.ActionTransitionState, false))
	step(t, w)
	if r := lastReceipt(t, core); r.Status != contract.DeliveryPermanentError || len(ad.Calls()) != 0 {
		t.Fatalf("unsupported action: receipt %+v calls %+v", r, ad.Calls())
	}
}

func TestAdapterPanicAndErrorAreUncertainAndIsolated(t *testing.T) {
	core, cl := newStubCore(t, conn)
	ad := fake.New()
	ad.Script("p", fake.Panic())
	ad.Script("e", fake.Timeout())
	w := newWorker(t, core, cl, ad, newClock())
	core.push(decision(conn, "p", false), decision(conn, "e", false), decision(conn, "ok", false))
	step(t, w)
	step(t, w)
	step(t, w)
	rs := core.receiptList()
	if len(rs) != 3 || rs[0].Status != contract.DeliveryUncertain || rs[1].Status != contract.DeliveryUncertain || rs[2].Status != contract.DeliveryDelivered {
		t.Fatalf("receipts: %+v", rs)
	}
	if !strings.Contains(*rs[0].Error, "panic") {
		t.Fatalf("panic not reported: %s", *rs[0].Error)
	}
}

func TestAttemptTimeoutIsUncertain(t *testing.T) {
	core, cl := newStubCore(t, conn)
	ad := fake.New()
	ad.Script("k", fake.Hang())
	w, err := connector.NewWorker(connector.WorkerConfig{ConnectionID: conn, Client: cl, Adapter: ad, AttemptTimeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	core.push(decision(conn, "k", false))
	step(t, w)
	r := lastReceipt(t, core)
	if r.Status != contract.DeliveryUncertain || !strings.Contains(*r.Error, "timed out") {
		t.Fatalf("timeout receipt: %+v", r)
	}
}

func TestShutdownMidAttemptPostsNoReceipt(t *testing.T) {
	core, cl := newStubCore(t, conn)
	ad := fake.New()
	ad.Script("k", fake.Hang())
	w := newWorker(t, core, cl, ad, newClock())
	core.push(decision(conn, "k", false))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	select {
	case <-ad.Hung():
	case <-time.After(5 * time.Second):
		t.Fatal("attempt never started")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop")
	}
	if rs := core.receiptList(); len(rs) != 0 {
		t.Fatalf("a worker that died mid-attempt must leave no receipt (Core's lease expiry reports it): %+v", rs)
	}
}

func TestCircuitBreakerLifecycle(t *testing.T) {
	core, cl := newStubCore(t, conn)
	ad := fake.New()
	clk := newClock()
	w := newWorker(t, core, cl, ad, clk)
	ad.SetDefault(fake.Retryable("503"))

	for i := 0; i < 3; i++ { // threshold 3
		core.push(decision(conn, "k"+strconv.Itoa(i), false))
		step(t, w)
	}
	if h := w.Health(); h.CircuitState != contract.CircuitOpen || h.ConsecutiveFailures != 3 {
		t.Fatalf("after 3 failures: %+v", h)
	}
	hs := core.healthList()
	if hs[len(hs)-1].CircuitState != contract.CircuitOpen || hs[len(hs)-1].LastError == "" {
		t.Fatalf("open was not reported to Core with its cause: %+v", hs)
	}

	// Open: no claims at all until the cooldown has passed.
	core.push(decision(conn, "later", false))
	claims := core.claimCount()
	clk.Advance(29 * time.Second)
	if step(t, w) || core.claimCount() != claims {
		t.Fatal("an open breaker claimed work before its cooldown")
	}
	clk.Advance(2 * time.Second)
	ad.SetDefault(fake.Retryable("still down"))
	if !step(t, w) {
		t.Fatal("half_open probe was not attempted")
	}
	if h := w.Health(); h.CircuitState != contract.CircuitOpen {
		t.Fatalf("a failed probe must re-open the breaker: %+v", h)
	}
	if core.claimCount() != claims+1 {
		t.Fatalf("probe claimed %d intents, want exactly 1", core.claimCount()-claims)
	}

	// Cooldown again, then a successful probe closes it.
	clk.Advance(31 * time.Second)
	ad.SetDefault(fake.Delivered(""))
	core.push(decision(conn, "probe2", false))
	step(t, w)
	if h := w.Health(); h.CircuitState != contract.CircuitClosed || h.ConsecutiveFailures != 0 {
		t.Fatalf("a successful probe must close the breaker: %+v", h)
	}
	var states []contract.CircuitState
	for _, h := range core.healthList() {
		if len(states) == 0 || states[len(states)-1] != h.CircuitState {
			states = append(states, h.CircuitState)
		}
	}
	// closed first: the failure counts 1 and 2 are reported while still closed.
	want := []contract.CircuitState{contract.CircuitClosed, contract.CircuitOpen, contract.CircuitHalfOpen, contract.CircuitOpen, contract.CircuitHalfOpen, contract.CircuitClosed}
	if len(states) != len(want) {
		t.Fatalf("reported circuit states %v, want %v", states, want)
	}
	for i := range want {
		if states[i] != want[i] {
			t.Fatalf("reported circuit states %v, want %v", states, want)
		}
	}
}

func TestPermanentErrorDoesNotTripTheBreaker(t *testing.T) {
	core, cl := newStubCore(t, conn)
	ad := fake.New()
	ad.SetDefault(fake.Permanent("channel_not_found"))
	w := newWorker(t, core, cl, ad, newClock())
	for i := 0; i < 5; i++ {
		core.push(decision(conn, "k"+strconv.Itoa(i), false))
		step(t, w)
	}
	if h := w.Health(); h.CircuitState != contract.CircuitClosed {
		t.Fatalf("permanent errors are about the intent, not the connection: %+v", h)
	}
}

func TestRateLimitAndRetryAfterPause(t *testing.T) {
	core, cl := newStubCore(t, conn)
	core.setConfig(func(c *connector.ConnectionConfig) { c.RateLimit = contract.RateLimitConfig{RPM: 60, Burst: 2} })
	ad := fake.New()
	clk := newClock()
	w := newWorker(t, core, cl, ad, clk)
	for i := 0; i < 4; i++ {
		core.push(decision(conn, "k"+strconv.Itoa(i), false))
	}
	if !step(t, w) || !step(t, w) {
		t.Fatal("burst of 2 was not honored")
	}
	claims := core.claimCount()
	if step(t, w) || core.claimCount() != claims {
		t.Fatal("rate limit exceeded: a third attempt started within the burst window (and an intent would have been leased for nothing)")
	}
	clk.Advance(time.Second) // 60 rpm = 1 token/s
	if !step(t, w) {
		t.Fatal("token was not refilled")
	}

	// A 429 pauses this worker for Retry-After and nothing else.
	ad.Script("k3", fake.RateLimited(10*time.Second))
	clk.Advance(time.Second)
	step(t, w)
	if r := lastReceipt(t, core); r.Status != contract.DeliveryRetryableError {
		t.Fatalf("429 receipt: %+v", r)
	}
	core.push(decision(conn, "after429", false))
	clk.Advance(9 * time.Second)
	claims = core.claimCount()
	if step(t, w) || core.claimCount() != claims {
		t.Fatal("worker claimed during the upstream Retry-After window")
	}
	clk.Advance(2 * time.Second)
	if !step(t, w) {
		t.Fatal("worker did not resume after Retry-After")
	}
}

func TestDisabledConnectionClaimsNothing(t *testing.T) {
	core, cl := newStubCore(t, conn)
	core.setConfig(func(c *connector.ConnectionConfig) { c.Enabled = false })
	w := newWorker(t, core, cl, fake.New(), newClock())
	core.push(decision(conn, "k", false))
	if step(t, w) || core.claimCount() != 0 {
		t.Fatal("a disabled connection was polled")
	}
}

func TestWorkerSendsItsConnectorToken(t *testing.T) {
	core, cl := newStubCore(t, conn)
	w := newWorker(t, core, cl, fake.New(), newClock())
	step(t, w)
	if len(core.tokens) == 0 || core.tokens[0] != "Bearer "+testToken {
		t.Fatalf("authorization header: %v", core.tokens)
	}
}

// A worker restarted while Core holds an open circuit resumes that breaker: it
// claims nothing during the cooldown (measured from when Core says the circuit
// opened) and never reports a closed state it has not earned.
func TestRestartedWorkerHonorsCoresOpenCircuitCooldown(t *testing.T) {
	core, cl := newStubCore(t, conn)
	clk := newClock()
	core.setConfig(func(c *connector.ConnectionConfig) {
		c.Health = contract.ConnectionHealth{CircuitState: contract.CircuitOpen, ConsecutiveFailures: 3}
		c.CircuitChangedAt = clk.Now().Add(-10 * time.Second).UnixMilli() // cooldown is 30s
	})
	ad := fake.New()
	w := newWorker(t, core, cl, ad, clk)
	core.push(decision(conn, "k", false))

	if step(t, w) || core.claimCount() != 0 {
		t.Fatal("a restarted worker claimed work while Core's circuit was still open")
	}
	if h := w.Health(); h.CircuitState != contract.CircuitOpen || h.ConsecutiveFailures != 3 {
		t.Fatalf("restarted breaker did not resume Core's state: %+v", h)
	}
	if hs := core.healthList(); len(hs) != 0 {
		t.Fatalf("a restarted worker must not report a state change during the cooldown: %+v", hs)
	}
	clk.Advance(15 * time.Second) // 25s since Core opened it: still cooling down
	if step(t, w) || core.claimCount() != 0 {
		t.Fatal("claimed before the cooldown since Core's circuitChangedAt had passed")
	}
	clk.Advance(6 * time.Second) // 31s: half_open, exactly one probe
	if !step(t, w) || core.claimCount() != 1 {
		t.Fatalf("no half_open probe after the cooldown (claims=%d)", core.claimCount())
	}
	var states []contract.CircuitState
	for _, h := range core.healthList() {
		states = append(states, h.CircuitState)
	}
	if len(states) < 2 || states[0] != contract.CircuitHalfOpen || states[len(states)-1] != contract.CircuitClosed {
		t.Fatalf("reported %v, want half_open ... closed and never a direct open -> closed", states)
	}
	for _, s := range states {
		if s == contract.CircuitOpen {
			t.Fatalf("unexpected open report: %v", states)
		}
	}
}

func TestRestartedWorkerResumesCoresFailureCountAndHalfOpen(t *testing.T) {
	core, cl := newStubCore(t, conn)
	clk := newClock()
	// Core holds 2 of 3 failures while closed: one more failure opens the circuit.
	core.setConfig(func(c *connector.ConnectionConfig) {
		c.Health = contract.ConnectionHealth{CircuitState: contract.CircuitClosed, ConsecutiveFailures: 2}
	})
	ad := fake.New()
	ad.SetDefault(fake.Retryable("503"))
	w := newWorker(t, core, cl, ad, clk)
	core.push(decision(conn, "k", false))
	step(t, w)
	if h := w.Health(); h.CircuitState != contract.CircuitOpen || h.ConsecutiveFailures != 3 {
		t.Fatalf("failure count was not resumed from Core: %+v", h)
	}

	// A worker restarted in half_open resumes probing: one failure re-opens it.
	core2, cl2 := newStubCore(t, conn)
	core2.setConfig(func(c *connector.ConnectionConfig) {
		c.Health = contract.ConnectionHealth{CircuitState: contract.CircuitHalfOpen, ConsecutiveFailures: 3}
	})
	w2 := newWorker(t, core2, cl2, ad, clk)
	core2.push(decision(conn, "k2", false))
	if !step(t, w2) {
		t.Fatal("half_open must admit its probe")
	}
	if h := w2.Health(); h.CircuitState != contract.CircuitOpen {
		t.Fatalf("a failed probe must re-open the breaker: %+v", h)
	}
}

// ClaimTTL must outlive AttemptTimeout, or Core's lease expires under a worker
// that is still (legitimately) delivering.
func TestNewWorkerRequiresClaimTTLToExceedAttemptTimeout(t *testing.T) {
	_, cl := newStubCore(t, conn)
	mk := func(claim, attempt time.Duration) (*connector.Worker, error) {
		return connector.NewWorker(connector.WorkerConfig{ConnectionID: conn, Client: cl, Adapter: fake.New(), ClaimTTL: claim, AttemptTimeout: attempt})
	}
	for _, c := range []struct{ claim, attempt time.Duration }{
		{time.Second, time.Second}, {time.Second, 5 * time.Second}, {time.Minute, 2 * time.Minute},
	} {
		if _, err := mk(c.claim, c.attempt); err == nil || !strings.Contains(err.Error(), "ClaimTTL") {
			t.Errorf("ClaimTTL=%s AttemptTimeout=%s accepted (err=%v)", c.claim, c.attempt, err)
		}
	}
	if _, err := mk(time.Minute, 20*time.Second); err != nil {
		t.Errorf("valid pair rejected: %v", err)
	}
	if _, err := mk(0, 0); err != nil {
		t.Errorf("defaults rejected: %v", err)
	}
	// Unset AttemptTimeout: the default, which must itself fit under a short explicit lease.
	if _, err := mk(time.Second, 0); err != nil {
		t.Errorf("a short explicit ClaimTTL with the default AttemptTimeout was rejected: %v", err)
	}
	// An explicit AttemptTimeout at or above the default lease must come with a longer ClaimTTL.
	if _, err := mk(0, 2*time.Minute); err == nil {
		t.Error("AttemptTimeout longer than the default ClaimTTL accepted")
	}
	// The pool builds workers through the same check.
	_, err := connector.NewPool(connector.PoolConfig{Client: cl, Connections: []string{conn}, ClaimTTL: time.Second, AttemptTimeout: 2 * time.Second,
		NewAdapter: func(string) (connector.Adapter, error) { return fake.New(), nil }})
	if err == nil {
		t.Error("pool accepted ClaimTTL <= AttemptTimeout")
	}
}

func TestPoolRunsOneWorkerPerConnectionAndStopsOnCancel(t *testing.T) {
	core, cl := newStubCore(t, conn)
	core.push(decision(conn, "k", false))
	pool, err := connector.NewPool(connector.PoolConfig{Client: cl, Connections: []string{conn},
		NewAdapter:   func(string) (connector.Adapter, error) { return fake.New(), nil },
		PollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); pool.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(core.receiptList()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("pool never delivered")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if _, err := connector.NewPool(connector.PoolConfig{Client: cl, Connections: []string{"a", "a"}, NewAdapter: func(string) (connector.Adapter, error) { return fake.New(), nil }}); err == nil {
		t.Fatal("duplicate connection accepted")
	}
}
