package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/duchoang/wolong/internal/view"
)

// DefaultSSEKeepAlive is how often an idle event stream sends a comment so
// proxies and clients can tell a live stream from a dead one.
const DefaultSSEKeepAlive = 15 * time.Second

// Close ends every open GET /v1/view/events stream. http.Server.Shutdown does
// not cancel in-flight request contexts, so a daemon registers it with
// httpServer.RegisterOnShutdown(apiServer.Close); otherwise Shutdown waits on
// open event streams until its own deadline. It is idempotent and does not stop
// the server from answering other requests.
func (s *Server) Close() { s.closeOnce.Do(func() { close(s.done) }) }

// handleViewEvents serves GET /v1/view/events: lightweight, principal-scoped
// view_changed invalidations as Server-Sent Events.
//
//	id: <seq>
//	event: view_changed
//	data: {"version":1,"snapshotEtag":"...","seq":<seq>}
//
// An event is sent only when what the caller's own ViewDoc would show changed;
// a commit in a project the caller has no grant in never reaches them. The
// client then refreshes with GET /v1/view. The stream ends when the client
// disconnects, the request context is cancelled, or Close is called.
//
// operatorOnly admits the Authorization: Bearer header alone: a token in the
// query string is not read. An optional If-None-Match header carrying the etag
// the client last got from GET /v1/view makes the first event arrive at once if
// the view already moved on since.
func (s *Server) handleViewEvents(w http.ResponseWriter, r *http.Request) {
	known := ""
	if h := strings.TrimSpace(r.Header.Get("If-None-Match")); h != "" && h != "*" && !strings.Contains(h, ",") {
		known = strings.Trim(strings.TrimPrefix(h, "W/"), `"`)
	}
	sub, err := s.hub.Subscribe(r.Context(), principalFrom(r.Context()), known)
	if errors.Is(err, view.ErrUnknownPrincipal) {
		writeError(w, http.StatusForbidden, "denied", "unknown_principal", "authenticated principal is not known to the ledger", nil)
		return
	}
	if err != nil {
		writeCoreError(w, err, nil)
		return
	}
	defer sub.Close()

	rc := http.NewResponseController(w)
	// A stream outlives any server WriteTimeout; clear the deadline for this response.
	_ = rc.SetWriteDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if err := rc.Flush(); err != nil {
		return
	}
	tick := time.NewTicker(s.sseKeepAlive)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.done:
			return
		case ev := <-sub.C:
			data, err := json.Marshal(ev)
			if err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, view.EventViewChanged, data); err != nil {
				return
			}
		case <-tick.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
}
