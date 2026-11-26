package core_test

import (
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core/coretest"
)

// A subscriber is woken by a commit, never by a failure, and a subscriber that
// never drains can neither block writers nor accumulate more than one signal.
func TestSubscribeNotifiesAfterCommitAndNeverBlocksWriters(t *testing.T) {
	v := coretest.New(t)
	ch, unsub := v.E.Subscribe()
	idle, unsubIdle := v.E.Subscribe() // never drained
	defer unsubIdle()

	select {
	case <-ch:
		t.Fatal("no commit yet: nothing to signal")
	default:
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 50; i++ {
			v.Task("ref-" + string(rune('a'+i%26)) + string(rune('a'+i/26)))
		}
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("a subscriber that never drains blocked the writer")
	}
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("commits did not notify")
	}
	if len(idle) != 1 {
		t.Fatalf("signals must coalesce to one pending, got %d", len(idle))
	}
	<-idle

	// a failed transaction (nothing committed) does not notify
	ch2, unsub2 := v.E.Subscribe()
	defer unsub2()
	if _, err := v.E.IngestSignal(bg, contract.NormalizedSignal{}); err == nil {
		t.Fatal("an empty signal must be refused")
	}
	select {
	case <-ch2:
		t.Fatal("a refused signal committed nothing and must not notify")
	default:
	}

	// unsubscribe is idempotent and stops delivery to that subscriber
	unsub()
	unsub()
	for len(ch) > 0 {
		<-ch
	}
	v.Task("after-unsub")
	if len(ch) != 0 {
		t.Fatal("an unsubscribed channel must not be signalled")
	}
	if len(ch2) != 1 {
		t.Fatal("other subscribers still hear commits")
	}
}
