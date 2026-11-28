package connector_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
)

// A disabled connection with a full batch of the oldest records no longer
// starves the healthy connections queued behind it: the drain pages past the
// paused connection, delivers the healthy record on the first pass, and leaves
// every disabled record queued in its original order.
func TestWebhookDrainPagesPastAPausedConnection(t *testing.T) {
	dir := t.TempDir()
	q := openWebhookQueue(t, dir)
	core, cl := newWebhookCore(t)
	wi := newTestWebhookIngress(t, q, cl, 0) // DrainBatchSize 10

	const disabled, healthy = "conn_disabled", "conn_healthy"
	var want []string
	for i := 0; i < 10; i++ {
		src := fmt.Sprintf("e-dis-%02d", i)
		rec, err := q.Enqueue(context.Background(), webhookSignalForConnection(disabled, src))
		if err != nil {
			t.Fatal(err)
		}
		core.setStatusForSource(src, http.StatusForbidden)
		want = append(want, rec.ID)
	}
	if _, err := q.Enqueue(context.Background(), webhookSignalForConnection(healthy, "e-ok")); err != nil {
		t.Fatal(err)
	}

	acked, err := wi.DrainOnce(context.Background())
	if err == nil {
		t.Fatal("the disabled connection's failure is not reported")
	}
	if acked != 1 {
		t.Fatalf("acked=%d on pass 1, want the healthy record delivered", acked)
	}
	accepted := core.acceptedSignals()
	if len(accepted) != 1 || accepted[0].ConnectionID != healthy {
		t.Fatalf("accepted %+v", accepted)
	}
	for _, id := range core.attemptedSourceEventIDs() {
		if id != "e-dis-00" && id != "e-ok" {
			t.Fatalf("a record behind the paused connection's head was forwarded out of order: %s", id)
		}
	}
	active, err := q.List(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != len(want) {
		t.Fatalf("%d records left, want the %d disabled ones", len(active), len(want))
	}
	for i, rec := range active {
		if rec.ID != want[i] || rec.Signal.ConnectionID != disabled {
			t.Fatalf("record %d = %s (%s), want %s in FIFO order", i, rec.ID, rec.Signal.ConnectionID, want[i])
		}
	}
	if names := quarantineEntryNames(t, dir); len(names) != 0 {
		t.Fatalf("connection-state refusals were quarantined: %v", names)
	}
}
