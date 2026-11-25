package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/connector"
	"github.com/duchoang/wolong/internal/connector/fake"
	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/core/coretest"
)

func postSignal(t *testing.T, r *rig, token string, s contract.NormalizedSignal) signalOutcome {
	t.Helper()
	status, _, raw := doJSON(t, "POST", r.base+"/v1/ingress/signals", token, s)
	if status != http.StatusOK {
		t.Fatalf("signal: %d %s", status, raw)
	}
	return decodeBody[signalOutcome](t, raw)
}

func postReply(t *testing.T, r *rig, token string, rep contract.DecisionReply) (int, []byte) {
	t.Helper()
	status, _, raw := doJSON(t, "POST", r.base+"/v1/ingress/decision-replies", token, rep)
	return status, raw
}

// ---- 2. full isolated round trip ------------------------------------------------

func TestRoundTripSignalToClosedMirrorWritebackAndEchoFilter(t *testing.T) {
	r := newRig(t)
	env := r.env
	clkA, clkM := &wclock{t: time.Now()}, &wclock{t: time.Now()}
	adA, adM := fake.New(), fake.New()
	wa, wm := r.worker(coretest.ConnA, adA, clkA), r.worker(coretest.ConnM, adM, clkM)

	// 1. A NormalizedSignal over HTTP creates the task; Core opens a decision.
	sig := env.Signal(coretest.ConnA, contract.WorkRequested, "issue", "RT-1")
	out := postSignal(t, r, connAToken, sig)
	if !out.Created || !out.WriteAuthority {
		t.Fatalf("signal: %+v", out)
	}
	dec := r.openDecision(out.TaskID)
	pk, mk := coretest.PrimaryKey(dec, 1), mirrorKey(dec, coretest.ConnM)

	// 2. The conn_a worker, over HTTP only, delivers the decision prompt and the
	// (latest-wins) status card, and posts a receipt for each.
	r.drain(wa)
	if got := r.receiptStatus(pk); got != "delivered" {
		t.Fatalf("primary receipt=%q", got)
	}
	cardKey := env.Str(`SELECT delivery_key FROM outbox WHERE connection_id=? AND intent_type='ExternalWriteback' AND terminal=1 AND delivery_key IN (SELECT delivery_key FROM delivery_receipts WHERE status='delivered')`, coretest.ConnA)
	if cardKey == "" {
		t.Fatal("no status card was delivered to the origin connection")
	}
	cards := adA.CallsFor("writeback", cardKey)
	if len(cards) != 1 || cards[0].Action != contract.ActionUpsertStatusCard || cards[0].ExternalRefID != "RT-1" {
		t.Fatalf("status card writeback: %+v", cards)
	}
	if dc := adA.CallsFor("decision", pk); len(dc) != 1 || dc[0].IsRetry {
		t.Fatalf("decision delivery: %+v", dc)
	}
	if it, ok := r.inboxItem(dec); !ok || it.DeliveryStatus != "delivered" {
		t.Fatalf("view after primary delivery: %+v ok=%v", it, ok)
	}

	// 3. The mirror worker delivers the read-only status copy.
	r.drain(wm)
	mirrorMsg := env.Str(`SELECT external_message_id FROM delivery_receipts WHERE delivery_key=? AND status='delivered'`, mk)
	if mirrorMsg == "" {
		t.Fatal("mirror prompt not delivered")
	}

	// 4. A reply on the primary connection closes the decision.
	status, raw := postReply(t, r, connAToken, env.Structured(coretest.ConnA, dec, pk, "opt_keep", "U_ALICE"))
	if status != http.StatusOK || decodeBody[resolveOutcome](t, raw).Outcome != "closed" {
		t.Fatalf("reply: %d %s", status, raw)
	}

	// 5. Core enqueued an update_message "Closed" for the delivered mirror message.
	closedKey := "wb_closed_" + mk
	if env.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key=? AND connection_id=?`, closedKey, coretest.ConnM) != 1 {
		t.Fatal("no closed writeback enqueued for the mirror message")
	}
	r.drain(wm)
	calls := adM.CallsFor("writeback", closedKey)
	if len(calls) != 1 || calls[0].Action != contract.ActionUpdateMessage || calls[0].Headline != "Closed" || calls[0].ExternalRefID != mirrorMsg {
		t.Fatalf("closed writeback must update the mirror message %q: %+v", mirrorMsg, calls)
	}
	if got := r.receiptStatus(closedKey); got != "delivered" {
		t.Fatalf("closed writeback receipt=%q", got)
	}
	if c := r.connection(coretest.ConnM); c.QueueDepth != 0 || c.Status != "healthy" {
		t.Fatalf("mirror connection after round trip: %+v", c)
	}

	// 6. The platform echoes our own update back as a brand-new event: filtered
	// against the recorded receipt, over both ingress doors.
	echoID := env.Str(`SELECT external_message_id FROM delivery_receipts WHERE delivery_key=? AND status='delivered'`, closedKey)
	if echoID == "" {
		t.Fatal("closed writeback receipt carries no externalMessageId")
	}
	tasksBefore := env.Count(`SELECT COUNT(*) FROM tasks`)
	status, _, raw = doJSON(t, "POST", r.base+"/v1/ingress/signals", connMToken,
		env.Signal(coretest.ConnM, contract.WorkUpdated, "issue", "RT-1", func(s *contract.NormalizedSignal) { s.ExternalMessageID = echoID }))
	echo := decodeBody[struct {
		Echo        bool `json:"echo"`
		Observation bool `json:"observation"`
	}](t, raw)
	if status != http.StatusOK || !echo.Echo || !echo.Observation || env.Count(`SELECT COUNT(*) FROM tasks`) != tasksBefore {
		t.Fatalf("echoed signal not filtered: %d %s", status, raw)
	}
	turn := contract.HumanChatTurn{SchemaVersion: 1, EnvelopeType: contract.EnvelopeHumanChatTurn, ConnectionID: coretest.ConnM,
		SourceEventID: "chat_echo", ExternalMessageID: mirrorMsg, OccurredAt: env.Ts(), ConversationKey: "c", UntrustedText: "Closed",
		Actor: contract.Actor{ExternalActorID: "bot", IsSelfBot: true}}
	status, _, raw = doJSON(t, "POST", r.base+"/v1/ingress/chat-turns", connMToken, turn)
	echo = decodeBody[struct {
		Echo        bool `json:"echo"`
		Observation bool `json:"observation"`
	}](t, raw)
	if status != http.StatusOK || !echo.Echo || !echo.Observation {
		t.Fatalf("echoed chat turn not filtered: %d %s", status, raw)
	}
	if n := env.Count(`SELECT COUNT(*) FROM chat_turns`); n != 0 {
		t.Fatalf("an echo was stored as a human turn (%d)", n)
	}
	// A real human turn still lands.
	turn.SourceEventID, turn.ExternalMessageID, turn.Actor = "chat_human", "human_msg_1", contract.Actor{ExternalActorID: "M_ALICE", VerifiedByPlatform: true}
	if status, _, raw = doJSON(t, "POST", r.base+"/v1/ingress/chat-turns", connMToken, turn); status != http.StatusOK || env.Count(`SELECT COUNT(*) FROM chat_turns`) != 1 {
		t.Fatalf("human chat turn: %d %s", status, raw)
	}
}

// ---- 3. controlled fallback -------------------------------------------------------

func TestPermanentPrimaryErrorFallsBackAndClosesOnTheFallbackChannel(t *testing.T) {
	r := newRig(t)
	env := r.env
	clkA, clkM := &wclock{t: time.Now()}, &wclock{t: time.Now()}
	adA, adM := fake.New(), fake.New()
	wa, wm := r.worker(coretest.ConnA, adA, clkA), r.worker(coretest.ConnM, adM, clkM)

	_, dec := env.Decision("FB-1", contract.TierRoutine)
	pk, fk := coretest.PrimaryKey(dec, 1), fallbackKey(dec, coretest.ConnM)
	adA.Script(pk, fake.Permanent("channel_archived"))

	r.drain(wa)
	if got := r.receiptStatus(pk); got != "permanent_error" {
		t.Fatalf("primary receipt=%q", got)
	}
	if n := len(adA.CallsFor("decision", pk)); n != 1 {
		t.Fatalf("a permanent error was retried (%d attempts)", n)
	}
	if env.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key=?`, fk) != 0 {
		t.Fatal("fallback exists before Core's sweep")
	}
	res, err := env.E.SweepOutbound(bg)
	if err != nil || res.FallbacksEnqueued != 1 {
		t.Fatalf("sweep: %+v %v", res, err)
	}

	r.drain(wm)
	if got := r.receiptStatus(fk); got != "delivered" {
		t.Fatalf("fallback receipt=%q", got)
	}
	fb := adM.CallsFor("decision", fk)
	if len(fb) != 1 {
		t.Fatalf("fallback not delivered by the secondary worker: %+v", adM.Calls())
	}

	it, ok := r.inboxItem(dec)
	if !ok || it.DeliveryStatus != "failed_fallback_active" {
		t.Fatalf("ViewDoc v1 deliveryStatus=%q ok=%v, want failed_fallback_active", it.DeliveryStatus, ok)
	}

	// A valid reply on the fallback prompt closes the decision for good.
	status, raw := postReply(t, r, connMToken, env.Structured(coretest.ConnM, dec, fk, "opt_drop", "M_ALICE"))
	if o := decodeBody[resolveOutcome](t, raw); status != http.StatusOK || o.Outcome != "closed" || o.Channel != coretest.ConnM || o.ChoiceID != "opt_drop" {
		t.Fatalf("fallback reply: %d %s", status, raw)
	}
	// The delivered fallback and mirror prompts are both closed out with a "Closed" update.
	r.drain(wm)
	for _, key := range []string{fk, mirrorKey(dec, coretest.ConnM)} {
		wb := adM.CallsFor("writeback", "wb_closed_"+key)
		if len(wb) != 1 || wb[0].Action != contract.ActionUpdateMessage || wb[0].Headline != "Closed" {
			t.Fatalf("closed writeback for %s: %+v", key, wb)
		}
		if got := r.receiptStatus("wb_closed_" + key); got != "delivered" {
			t.Fatalf("closed writeback %s receipt=%q", key, got)
		}
	}
	if _, open := r.inboxItem(dec); open {
		t.Fatal("decision still open after the fallback reply")
	}
	// The primary never delivered, so there is no message to mark closed there.
	if env.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key=?`, "wb_closed_"+pk) != 0 {
		t.Fatal("closed writeback enqueued for an undelivered prompt")
	}
}

// ---- 4. worker killed mid-attempt ---------------------------------------------------

func TestWorkerKilledMidAttemptBecomesUncertainThenRetriesWithIsRetry(t *testing.T) {
	r := newRig(t)
	env := r.env
	_, dec := env.Decision("CR-1", contract.TierRoutine)
	pk := coretest.PrimaryKey(dec, 1)

	// Worker 1 starts the primary attempt, then dies before any receipt.
	ad1 := fake.New()
	ad1.Script(pk, fake.Hang())
	w1 := r.worker(coretest.ConnA, ad1, &wclock{t: time.Now()})
	ctx, kill := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { defer close(done); w1.Run(ctx) }()
	select {
	case key := <-ad1.Hung():
		if key != pk {
			t.Fatalf("hung on %s", key)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("first attempt never started")
	}
	kill()
	<-done
	if n := env.Count(`SELECT COUNT(*) FROM delivery_receipts WHERE delivery_key=?`, pk); n != 0 {
		t.Fatalf("the dead worker left %d receipts", n)
	}
	if env.Count(`SELECT COUNT(*) FROM outbox WHERE delivery_key=? AND claimed_at IS NOT NULL`, pk) != 1 {
		t.Fatal("the intent should still be leased to the dead worker")
	}

	// Core's lease runs out; its sweep authors delivery_uncertain.
	env.Clk.Advance(2 * time.Minute)
	res, err := env.E.SweepOutbound(bg)
	if err != nil || res.ExpiredClaims != 1 {
		t.Fatalf("sweep: %+v %v", res, err)
	}
	if got := r.receiptStatus(pk); got != "delivery_uncertain" {
		t.Fatalf("receipt after sweep=%q", got)
	}
	c := r.connection(coretest.ConnA)
	if c.DeliveryUncertain != 1 || c.Status != "degraded" {
		t.Fatalf("connection view after crash: %+v", c)
	}

	// Worker 2 (fresh process) claims it again with isRetry=true and delivers.
	env.Clk.Advance(10 * time.Minute) // past the retry backoff
	ad2 := fake.New()
	w2 := r.worker(coretest.ConnA, ad2, &wclock{t: time.Now()})
	r.drain(w2)
	calls := ad2.CallsFor("decision", pk)
	if len(calls) != 1 || !calls[0].IsRetry {
		t.Fatalf("recovered delivery: %+v (want one attempt with isRetry=true)", calls)
	}
	if got := r.receiptStatus(pk); got != "delivered" {
		t.Fatalf("receipt after retry=%q", got)
	}
	if c := r.connection(coretest.ConnA); c.DeliveryUncertain != 0 || c.Status != "healthy" {
		t.Fatalf("connection view after recovery: %+v", c)
	}
}

// ---- 5. ExternalWriteback retry rules against a real Core -------------------------------

func TestWritebackRetryRulesEndToEnd(t *testing.T) {
	type tc struct {
		name         string
		idempotent   []contract.WritebackAction
		reconcilable []contract.WritebackAction
		first        fake.Behavior
		wantWrites   int // adapter Writeback calls for the card after all rounds
		wantReconcs  int
		wantFinal    string
	}
	cases := []tc{
		{name: "idempotent action is retried blindly", idempotent: []contract.WritebackAction{contract.ActionUpsertStatusCard},
			first: fake.Timeout(), wantWrites: 2, wantReconcs: 0, wantFinal: "delivered"},
		{name: "reconcilable action that landed is not sent twice", reconcilable: []contract.WritebackAction{contract.ActionUpsertStatusCard},
			first: fake.TimeoutAfterLanding(), wantWrites: 1, wantReconcs: 1, wantFinal: "delivered"},
		{name: "reconcilable action that did not land is retried", reconcilable: []contract.WritebackAction{contract.ActionUpsertStatusCard},
			first: fake.Timeout(), wantWrites: 2, wantReconcs: 1, wantFinal: "delivered"},
		{name: "neither: blind retries stop and stay delivery_uncertain", first: fake.Timeout(),
			wantWrites: 1, wantReconcs: 0, wantFinal: "delivery_uncertain"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			env := r.env
			ad := fake.New()
			m := ad.Manifest()
			m.IdempotentActions, m.ReconcilableActions = c.idempotent, c.reconcilable
			ad.SetManifest(m)
			wc := &wclock{t: time.Now()}
			w := r.worker(coretest.ConnA, ad, wc)
			// Receipts are idempotent per (key, status, attemptedAt), so a worker clock
			// that moves with Core's is what makes each round a distinct attempt.
			advance := func() { env.Clk.Advance(10 * time.Minute); wc.Advance(10 * time.Minute) }

			taskID := env.Task("WB-1")
			cardKey := env.Str(`SELECT delivery_key FROM outbox WHERE task_id=? AND intent_type='ExternalWriteback' ORDER BY rowid DESC LIMIT 1`, taskID)
			ad.Script(cardKey, c.first)
			for round := 0; round < 4; round++ {
				r.drain(w)
				advance() // past Core's backoff
			}
			if got := len(ad.CallsFor("writeback", cardKey)); got != c.wantWrites {
				t.Fatalf("Writeback calls=%d, want %d (%+v)", got, c.wantWrites, ad.Calls())
			}
			if got := len(ad.CallsFor("reconcile", cardKey)); got != c.wantReconcs {
				t.Fatalf("Reconcile calls=%d, want %d", got, c.wantReconcs)
			}
			if got := r.receiptStatus(cardKey); got != c.wantFinal {
				t.Fatalf("final receipt=%q, want %s", got, c.wantFinal)
			}
			// footprint is everything a re-claim loop would keep growing for this key.
			type footprint struct{ receipts, events, attempts, terminal, alerts int }
			measure := func() footprint {
				return footprint{
					receipts: env.Count(`SELECT COUNT(*) FROM delivery_receipts WHERE delivery_key=?`, cardKey),
					events:   env.Count(`SELECT COUNT(*) FROM events WHERE summary LIKE ? OR detail LIKE ?`, "%"+cardKey+"%", "%"+cardKey+"%"),
					attempts: env.Count(`SELECT attempt_count FROM outbox WHERE delivery_key=?`, cardKey),
					terminal: env.Count(`SELECT terminal FROM outbox WHERE delivery_key=?`, cardKey),
					alerts:   env.Count(`SELECT COUNT(*) FROM alerts WHERE kind='delivery_uncertain' AND subject_id=?`, cardKey),
				}
			}
			settled := measure()
			if c.wantFinal == "delivered" {
				if settled.terminal != 1 {
					t.Fatalf("a delivered writeback must be terminal: %+v", settled)
				}
				return
			}
			// Blind retries stopped: the intent is parked (terminal), visible as an alert
			// and as a delivery_uncertain connection, and the very first retry was the last.
			if settled.terminal != 1 || settled.alerts != 1 {
				t.Fatalf("a stopped writeback must be parked and visible as one delivery_uncertain alert: %+v", settled)
			}
			if settled.attempts != 2 || settled.receipts != 2 {
				t.Fatalf("want exactly the original attempt and the one refused retry, got %+v", settled)
			}
			if c := r.connection(coretest.ConnA); c.DeliveryUncertain == 0 || c.Status != "degraded" {
				t.Fatalf("a parked writeback must degrade the connection: %+v", c)
			}
			// It stays parked: many more backoff rounds never touch the platform and
			// never grow receipts, events or attempts.
			for round := 0; round < 12; round++ {
				r.drain(w)
				advance()
			}
			if got := len(ad.CallsFor("writeback", cardKey)); got != 1 {
				t.Fatalf("a parked writeback was blindly retried: %d calls", got)
			}
			if after := measure(); after != settled {
				t.Fatalf("a parked writeback keeps growing: before %+v, after %+v", settled, after)
			}
			if got := r.receiptStatus(cardKey); got != "delivery_uncertain" {
				t.Fatalf("parked receipt=%q", got)
			}
		})
	}
}

// ---- 6. per-connection isolation ---------------------------------------------------------

func bindBreaker(t *testing.T, env *coretest.Env, failures, cooldownSec int) {
	t.Helper()
	err := env.E.BindConnection(bg, core.Caller{PrincipalID: coretest.Alice}, core.ConnectionBinding{
		ConnectionID: coretest.ConnA, ConnectorType: "typeX", ProjectID: coretest.ProjA, ExternalTenantID: coretest.Tenant,
		Enabled: true, PrimaryDecisionChannel: true, CircuitBreaker: &contract.CircuitBreakerConfig{ConsecutiveFailures: failures, CooldownSec: cooldownSec},
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A worker process restarted while Core holds an open circuit resumes its
// cooldown (measured from Core's circuitChangedAt) instead of resetting to
// closed, hammering the platform and reporting a bogus open -> closed.
func TestRestartedWorkerHonorsCoresOpenCircuit(t *testing.T) {
	r := newRig(t)
	env := r.env
	bindBreaker(t, env, 2, 30)
	clk := &wclock{t: env.Clk.Now()}
	down := fake.New()
	down.SetDefault(fake.Retryable("503 upstream"))
	w1 := r.worker(coretest.ConnA, down, clk)
	for _, ref := range []string{"RS-1", "RS-2", "RS-3"} {
		env.Decision(ref, contract.TierRoutine)
	}
	r.drain(w1) // two failures open the circuit; Core persists it
	if c := r.connection(coretest.ConnA); c.CircuitState != "open" {
		t.Fatalf("setup: circuit not open in Core: %+v", c)
	}
	changes := env.Count(`SELECT COUNT(*) FROM events WHERE kind='connection.circuit_changed'`)

	// The process dies and restarts; the platform has recovered.
	up := fake.New()
	w2 := r.worker(coretest.ConnA, up, clk)
	env.Clk.Advance(10 * time.Second)
	clk.Advance(10 * time.Second)
	if n := r.drain(w2); n != 0 || len(up.Calls()) != 0 {
		t.Fatalf("a restarted worker attempted %d deliveries (%d adapter calls) while Core's circuit was open", n, len(up.Calls()))
	}
	if c := r.connection(coretest.ConnA); c.CircuitState != "open" {
		t.Fatalf("restart reset Core's open circuit: %+v", c)
	}
	if got := env.Count(`SELECT COUNT(*) FROM events WHERE kind='connection.circuit_changed'`); got != changes {
		t.Fatalf("restart recorded %d bogus circuit transitions", got-changes)
	}

	// After the cooldown the restarted worker probes and recovers through half_open.
	env.Clk.Advance(25 * time.Second)
	clk.Advance(25 * time.Second)
	r.drain(w2)
	if len(up.Calls()) == 0 {
		t.Fatal("the restarted worker never probed after the cooldown")
	}
	if c := r.connection(coretest.ConnA); c.CircuitState != "closed" {
		t.Fatalf("circuit did not recover: %+v", c)
	}
	if env.Count(`SELECT COUNT(*) FROM events WHERE kind='connection.circuit_changed' AND summary LIKE '% circuit open -> closed'`) != 0 {
		t.Fatal("recovery must pass through half_open, never open -> closed")
	}
}

func TestCircuitBreakerIsolatesOneConnection(t *testing.T) {
	r := newRig(t)
	env := r.env
	bindBreaker(t, env, 2, 30)
	clkA, clkB, clkM := &wclock{t: time.Now()}, &wclock{t: time.Now()}, &wclock{t: time.Now()}
	adA, adB, adM := fake.New(), fake.New(), fake.New()
	adA.SetDefault(fake.Retryable("503 upstream"))
	wa, wb, wm := r.worker(coretest.ConnA, adA, clkA), r.worker(coretest.ConnB, adB, clkB), r.worker(coretest.ConnM, adM, clkM)

	// conn_a gets three decisions it cannot deliver; conn_b (another project)
	// and conn_m (a mirror) get deliverable work.
	var decs []string
	for _, ref := range []string{"ISO-1", "ISO-2", "ISO-3"} {
		_, d := env.Decision(ref, contract.TierRoutine)
		decs = append(decs, d)
	}
	gate := postSignal(t, r, connBToken, env.Signal(coretest.ConnB, contract.WorkRequested, "issue", "ISO-B"))
	if gate.DecisionID == "" {
		t.Fatalf("conn_b should have a start-gate decision: %+v", gate)
	}

	r.drain(wa) // fails twice, trips open, then claims nothing more
	r.drain(wb)
	r.drain(wm)

	a := r.connection(coretest.ConnA)
	if a.CircuitState != "open" || a.Status != "degraded" || a.QueueDepth == 0 {
		t.Fatalf("conn_a must be open/degraded with a backlog: %+v", a)
	}
	for _, id := range []string{coretest.ConnB, coretest.ConnM} {
		if c := r.connection(id); c.CircuitState != "closed" || c.Status != "healthy" || c.QueueDepth != 0 {
			t.Fatalf("%s degraded by conn_a's outage: %+v", id, c)
		}
	}
	if got := r.receiptStatus("del_" + gate.DecisionID + "_r1_primary"); got != "delivered" {
		t.Fatalf("conn_b delivery blocked by conn_a: %q", got)
	}
	for _, d := range decs {
		if got := r.receiptStatus(mirrorKey(d, coretest.ConnM)); got != "delivered" {
			t.Fatalf("conn_m mirror of %s blocked by conn_a: %q", d, got)
		}
	}
	if env.Count(`SELECT COUNT(*) FROM alerts WHERE kind='circuit_open'`) != 1 {
		t.Fatal("opening the circuit must raise one alert")
	}
	// An open breaker stops hammering: further polls make no attempt.
	attempts := len(adA.Calls())
	r.drain(wa)
	if len(adA.Calls()) != attempts {
		t.Fatal("conn_a kept attempting while open")
	}

	// Cooldown elapses; the platform is back. half_open probe -> closed.
	clkA.Advance(31 * time.Second)
	env.Clk.Advance(10 * time.Minute)
	adA.SetDefault(fake.Delivered(""))
	if _, err := wa.RunOnce(bg); err != nil {
		t.Fatal(err)
	}
	if c := r.connection(coretest.ConnA); c.CircuitState != "closed" {
		t.Fatalf("a successful probe must close conn_a: %+v", c)
	}
}

func TestRateLimitedConnectionDoesNotSlowOthers(t *testing.T) {
	r := newRig(t)
	env := r.env
	clkA, clkM := &wclock{t: time.Now()}, &wclock{t: time.Now()}
	adA, adM := fake.New(), fake.New()
	adA.SetDefault(fake.RateLimited(time.Hour))
	wa, wm := r.worker(coretest.ConnA, adA, clkA), r.worker(coretest.ConnM, adM, clkM)

	for _, ref := range []string{"RL-1", "RL-2", "RL-3"} {
		env.Decision(ref, contract.TierRoutine)
	}
	r.drain(wa)
	r.drain(wm)
	if n := len(adA.Calls()); n != 1 {
		t.Fatalf("a 429 with Retry-After=1h must pause conn_a after one attempt, saw %d", n)
	}
	if n := env.Count(`SELECT COUNT(*) FROM delivery_receipts WHERE connection_id=? AND status='delivered'`, coretest.ConnM); n != 3 {
		t.Fatalf("conn_m delivered %d of 3", n)
	}
	// A configured rate limit is enforced from Core's settings, per connection.
	err := env.E.BindConnection(bg, core.Caller{PrincipalID: coretest.Alice}, core.ConnectionBinding{
		ConnectionID: coretest.ConnM, ConnectorType: "typeY", ProjectID: coretest.ProjA, ExternalTenantID: "tenant_2",
		Enabled: true, MirrorDecisionStatus: true, RateLimit: &contract.RateLimitConfig{RPM: 60, Burst: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"RL-4", "RL-5"} {
		env.Decision(ref, contract.TierRoutine)
	}
	before := len(adM.Calls())
	r.drain(wm)
	r.drain(wm)
	if got := len(adM.Calls()) - before; got != 1 {
		t.Fatalf("burst=1 allowed %d attempts at once", got)
	}
}

var _ connector.Adapter = (*fake.Adapter)(nil)
