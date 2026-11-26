package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/duchoang/wolong/internal/view"
)

// handleTail serves GET /v1/tasks/{taskId}/tail: the curated, project-scoped
// activity of one seat (the Lead by default). Optional query parameters:
// seat=<seatId> and afterSeq=<N> (only lines newer than ledger seq N, for
// follow without repeats). The view is derived from ledger events only; it is
// never a raw transcript.
func (s *Server) handleTail(w http.ResponseWriter, r *http.Request) {
	var after int64
	if v := r.URL.Query().Get("afterSeq"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid", "bad_after_seq", "afterSeq must be a non-negative integer", nil)
			return
		}
		after = n
	}
	tv, err := view.BuildTail(r.Context(), s.st, principalFrom(r.Context()), r.PathValue("taskId"), r.URL.Query().Get("seat"), after)
	switch {
	case errors.Is(err, view.ErrUnknownPrincipal):
		writeError(w, http.StatusForbidden, "denied", "unknown_principal", "authenticated principal is not known to the ledger", nil)
	case errors.Is(err, view.ErrTaskForbidden):
		writeError(w, http.StatusForbidden, "denied", "no_authority", "principal has no authority in the task's project", nil)
	case errors.Is(err, view.ErrTaskNotFound):
		writeError(w, http.StatusNotFound, "not_found", "unknown_task", "task does not exist", nil)
	case errors.Is(err, view.ErrSeatNotFound):
		writeError(w, http.StatusNotFound, "not_found", "unknown_seat", "the task has no such seat", nil)
	case err != nil:
		writeCoreError(w, err, nil)
	default:
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, tv)
	}
}
