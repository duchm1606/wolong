package view

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/duchoang/wolong/internal/store"
)

// Notifier is the post-commit change source the Hub listens to. core.Engine
// implements it: a value is sent only after a ledger transaction committed,
// sends coalesce, and the signal carries no data.
type Notifier interface {
	Subscribe() (<-chan struct{}, func())
}

// HubOptions configures a Hub.
type HubOptions struct {
	// Now is the clock handed to Build; defaults to time.Now.
	Now func() time.Time
	// Debounce is how long the hub waits after a commit signal before it
	// rebuilds, so a burst of commits costs one rebuild. Defaults to 50ms.
	Debounce time.Duration
}

// DefaultDebounce is the default Hub.Debounce.
const DefaultDebounce = 50 * time.Millisecond

// Hub fans ledger commits out to SSE subscribers as principal-scoped
// view_changed invalidations.
//
// There is one in-process pump. It holds a Notifier subscription only while at
// least one subscriber is connected, and it holds no SQLite connection while it
// waits: each rebuild borrows one via Build and returns it. For every
// distinct subscribed principal it rebuilds that principal's ViewDoc and emits a
// ViewChangedEvent only when the content of that doc changed, so a commit
// that changes nothing the principal can see (another project's task) never
// reaches that subscriber.
//
// The ViewDoc etag embeds the ledger's global MAX(seq) so it changes on every
// commit; the hub therefore compares the content hash part of the etag and
// reports the full etag (what a fresh GET /v1/view would return) when it
// differs.
type Hub struct {
	st       *store.Store
	src      Notifier
	now      func() time.Time
	debounce time.Duration

	mu      sync.Mutex
	subs    map[*Subscription]struct{}
	running bool
	poke    chan struct{} // cap 1: wake the pump without a ledger commit
}

// NewHub builds a Hub over a ledger and its commit notifier.
func NewHub(st *store.Store, src Notifier, o HubOptions) *Hub {
	h := &Hub{st: st, src: src, now: o.Now, debounce: o.Debounce, subs: map[*Subscription]struct{}{}, poke: make(chan struct{}, 1)}
	if h.now == nil {
		h.now = time.Now
	}
	if h.debounce <= 0 {
		h.debounce = DefaultDebounce
	}
	return h
}

// Subscription is one principal's stream of view_changed events.
type Subscription struct {
	hub       *Hub
	principal string
	// C delivers events. It has capacity 1 and the newest event replaces an
	// unread older one (the client only needs to know it is stale). It is never closed.
	C    chan ViewChangedEvent
	hash string // content hash of the last doc this subscriber was told about
	once sync.Once
}

// Close ends the subscription; it is idempotent.
func (s *Subscription) Close() {
	s.once.Do(func() {
		h := s.hub
		h.mu.Lock()
		delete(h.subs, s)
		h.mu.Unlock()
		h.wake()
	})
}

func (h *Hub) wake() {
	select {
	case h.poke <- struct{}{}:
	default:
	}
}

// etagParts splits "etag_<seq>_<hash>_<principal>" into the ledger seq and the
// content hash. ok is false for a string of another shape.
func etagParts(etag string) (seq int64, hash string, ok bool) {
	p := strings.SplitN(etag, "_", 4)
	if len(p) != 4 || p[0] != "etag" {
		return 0, "", false
	}
	n, err := strconv.ParseInt(p[1], 10, 64)
	if err != nil {
		return 0, "", false
	}
	return n, p[2], true
}

// Subscribe starts a stream for principalID. It builds the principal's doc
// once to learn the baseline (and to return ErrUnknownPrincipal for a principal
// the ledger does not know). knownEtag, when non-empty, is the etag the client
// already holds from GET /v1/view: if the doc has changed since, the first
// event is delivered immediately, closing the gap between that GET and this
// subscription. Without it the first event is the first later change.
func (h *Hub) Subscribe(ctx context.Context, principalID, knownEtag string) (*Subscription, error) {
	doc, err := Build(ctx, h.st, principalID, h.now())
	if err != nil {
		return nil, err
	}
	_, hash, _ := etagParts(doc.SnapshotEtag)
	s := &Subscription{hub: h, principal: principalID, C: make(chan ViewChangedEvent, 1), hash: hash}
	if _, known, ok := etagParts(knownEtag); ok && known != hash {
		s.hash = known // the next pump cycle sees a difference and delivers it
	}
	h.mu.Lock()
	h.subs[s] = struct{}{}
	if !h.running { // checked under the same lock the pump uses to decide to exit
		h.running = true
		sig, unsub := h.src.Subscribe()
		go h.pump(sig, unsub)
	}
	h.mu.Unlock()
	// Rebuild once more: a commit may have landed between the baseline above and
	// the pump's own subscription to the notifier.
	h.wake()
	return s, nil
}

// pump is the single goroutine that turns commit signals into events. It exits
// when the last subscriber leaves.
func (h *Hub) pump(sig <-chan struct{}, unsub func()) {
	defer unsub()
	for {
		h.mu.Lock()
		if len(h.subs) == 0 {
			h.running = false
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()
		select {
		case <-sig:
		case <-h.poke:
		}
		// Debounce: let a burst of commits settle, then rebuild once.
		t := time.NewTimer(h.debounce)
		<-t.C
		h.dispatch()
	}
}

// dispatch rebuilds one doc per distinct subscribed principal and notifies the
// subscribers whose content hash changed.
func (h *Hub) dispatch() {
	h.mu.Lock()
	byPrincipal := map[string][]*Subscription{}
	for s := range h.subs {
		byPrincipal[s.principal] = append(byPrincipal[s.principal], s)
	}
	h.mu.Unlock()
	for principal, subs := range byPrincipal {
		doc, err := Build(context.Background(), h.st, principal, h.now())
		if err != nil {
			continue // a transient read error or a removed principal: try again at the next commit
		}
		seq, hash, ok := etagParts(doc.SnapshotEtag)
		if !ok {
			continue
		}
		for _, s := range subs {
			h.mu.Lock()
			_, live := h.subs[s]
			changed := live && s.hash != hash
			if changed {
				s.hash = hash
			}
			h.mu.Unlock()
			if changed {
				s.deliver(ViewChangedEvent{Version: 1, SnapshotEtag: doc.SnapshotEtag, Seq: seq})
			}
		}
	}
}

// deliver puts ev on C without ever blocking: a pending older event is replaced.
// The pump is the only sender, so the second send cannot block.
func (s *Subscription) deliver(ev ViewChangedEvent) {
	select {
	case s.C <- ev:
	default:
		select {
		case <-s.C:
		default:
		}
		s.C <- ev
	}
}
