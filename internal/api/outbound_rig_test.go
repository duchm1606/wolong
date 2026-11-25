package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/api"
	"github.com/duchoang/wolong/internal/connector"
	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/view"
)

const connMToken = "test-connector-conn-m"

var bg = context.Background()

// wclock is a worker-side clock, independent of Core's clock.
type wclock struct{ t time.Time }

func (c *wclock) Now() time.Time          { return c.t }
func (c *wclock) Advance(d time.Duration) { c.t = c.t.Add(d) }

// rig is a real Core + the real HTTP API on 127.0.0.1, with one connector token
// per connection. Connector workers reach Core only through that API.
type rig struct {
	t      *testing.T
	env    *coretest.Env
	base   string
	tokens map[string]string // connectionId -> connector token
}

func newRig(t *testing.T) *rig {
	t.Helper()
	env := coretest.New(t)
	srv, err := api.NewServer(api.Config{
		Store: env.St, Engine: env.E, Harnesses: env.Reg,
		Tokens: map[string]string{aliceToken: coretest.Alice, leadToken: coretest.Lead},
		ConnectorTokens: map[string][]string{
			connAToken: {coretest.ConnA}, connBToken: {coretest.ConnB}, connMToken: {coretest.ConnM},
		},
		Now: env.Clk.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	// M_ALICE is Alice's account on the mirror/fallback connection.
	if err := env.E.BindIdentity(bg, core.Caller{PrincipalID: coretest.Alice}, coretest.ConnM, "M_ALICE", coretest.Alice); err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, env: env, base: ts.URL, tokens: map[string]string{coretest.ConnA: connAToken, coretest.ConnB: connBToken, coretest.ConnM: connMToken}}
}

func (r *rig) worker(conn string, ad connector.Adapter, clk *wclock) *connector.Worker {
	r.t.Helper()
	w, err := connector.NewWorker(connector.WorkerConfig{
		ConnectionID: conn, Client: connector.NewClient(r.base, r.tokens[conn], nil), Adapter: ad,
		Now: clk.Now, AttemptTimeout: 2 * time.Second, Logf: r.t.Logf,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return w
}

// drain runs a worker until it has nothing more to do.
func (r *rig) drain(w *connector.Worker) int {
	r.t.Helper()
	n := 0
	for i := 0; i < 50; i++ {
		worked, err := w.RunOnce(bg)
		if err != nil {
			r.t.Fatal(err)
		}
		if !worked {
			return n
		}
		n++
	}
	r.t.Fatal("worker never went idle")
	return n
}

func (r *rig) view() view.Doc {
	r.t.Helper()
	status, _, body := doJSON(r.t, http.MethodGet, r.base+"/v1/view", aliceToken, nil)
	if status != http.StatusOK {
		r.t.Fatalf("view status=%d %s", status, body)
	}
	return decodeBody[view.Doc](r.t, body)
}

func (r *rig) connection(id string) view.Connection {
	r.t.Helper()
	for _, c := range r.view().Connections {
		if c.ConnectionID == id {
			return c
		}
	}
	r.t.Fatalf("connection %s absent from the view", id)
	return view.Connection{}
}

func (r *rig) inboxItem(decisionID string) (view.InboxItem, bool) {
	for _, it := range r.view().DecisionInbox {
		if it.DecisionID == decisionID {
			return it, true
		}
	}
	return view.InboxItem{}, false
}

// openDecision has the Lead open a routine decision on an existing task.
func (r *rig) openDecision(taskID string) string {
	r.t.Helper()
	ref, err := r.env.E.OpenDecision(bg, core.Caller{PrincipalID: coretest.Lead}, core.OpenDecisionRequest{
		TaskID: taskID, Escalation: contract.EscalationNeedsDecision, Tier: contract.TierRoutine, Summary: "Keep v1 compat?",
		Evidence: []string{"tests/webhook.spec.ts:84"}, Choices: coretest.Choices(), DefaultChoiceID: "opt_keep", CostOfWaiting: "blocks merge",
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return ref.DecisionID
}

func (r *rig) receiptStatus(key string) string {
	return r.env.Str(`SELECT status FROM delivery_receipts WHERE delivery_key=? ORDER BY receipt_id DESC LIMIT 1`, key)
}

func mirrorKey(dec, conn string) string   { return "del_" + dec + "_r1_mirror_" + conn }
func fallbackKey(dec, conn string) string { return "del_" + dec + "_r1_fallback_" + conn }
