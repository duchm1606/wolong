package view

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/redact"
	"github.com/duchoang/wolong/internal/store"
)

// Errors BuildTail returns for the caller to map (404 / 403).
var (
	ErrTaskNotFound  = errors.New("view: unknown task")
	ErrTaskForbidden = errors.New("view: principal has no grant in the task's project")
	ErrSeatNotFound  = errors.New("view: unknown seat")
)

const (
	// LeadSeatID is the seat of a task's write-authority Lead.
	LeadSeatID = "lead"
	// tailLimit bounds the lines of one TailView; a follower pages with afterSeq.
	tailLimit = 200
	// tailTextLimit bounds one line's text in runes.
	tailTextLimit = 400
)

// beginRead opens a read-only snapshot transaction on the ledger's connection.
func beginRead(ctx context.Context, st *store.Store) (*sql.Tx, func(), error) {
	conn, err := st.DB().Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA query_only=ON`); err != nil {
		conn.Close()
		return nil, nil, err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		conn.ExecContext(context.Background(), `PRAGMA query_only=OFF`)
		conn.Close()
		return nil, nil, err
	}
	return tx, func() {
		tx.Rollback()
		conn.ExecContext(context.Background(), `PRAGMA query_only=OFF`)
		conn.Close()
	}, nil
}

// BuildTail computes the curated TailView of one seat of a task for
// principalID. It never writes and never returns a raw transcript: lines are
// derived only from the ledger's own events (their curated summaries), never
// from evidence payloads, chat turns or anything a host or harness holds.
//
//   - The principal must exist (ErrUnknownPrincipal) and hold a grant in the
//     task's project (ErrTaskForbidden); an unknown task is ErrTaskNotFound.
//   - seatID defaults to the Lead seat. A seat that never held a slot is
//     ErrSeatNotFound (the Lead seat is always valid).
//   - afterSeq > 0 returns only lines whose ledger seq is greater, oldest
//     first, so a follower can resume without repeating lines.
//   - Availability: a PURGED task is "purged" (no lines); an ARCHIVED task is
//     "archived_summary_only" (lifecycle and decision lines only); a seat whose
//     host is not online is "host_offline" (the ledger lines are shown and may
//     be stale); otherwise "available".
func BuildTail(ctx context.Context, st *store.Store, principalID, taskID, seatID string, afterSeq int64) (TailView, error) {
	if seatID == "" {
		seatID = LeadSeatID
	}
	tv := TailView{Version: TailVersion, TaskID: taskID, SeatID: seatID, Lines: []TailLine{}}
	tx, done, err := beginRead(ctx, st)
	if err != nil {
		return tv, err
	}
	defer done()

	var kind string
	if err := tx.QueryRowContext(ctx, `SELECT kind FROM principals WHERE principal_id=?`, principalID).Scan(&kind); errors.Is(err, sql.ErrNoRows) {
		return tv, ErrUnknownPrincipal
	} else if err != nil {
		return tv, err
	}
	var project, tier, home string
	err = tx.QueryRowContext(ctx, `SELECT project_id, lifecycle_tier, home_host_id FROM tasks WHERE task_id=?`, taskID).Scan(&project, &tier, &home)
	if errors.Is(err, sql.ErrNoRows) {
		return tv, ErrTaskNotFound
	}
	if err != nil {
		return tv, err
	}
	var granted int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM principal_grants WHERE principal_id=? AND project_id=?`, principalID, project).Scan(&granted); err != nil {
		return tv, err
	}
	if granted == 0 {
		return tv, ErrTaskForbidden
	}
	tv.LifecycleTier = tier

	// Which host holds (or last held) the seat.
	var host string
	err = tx.QueryRowContext(ctx, `SELECT host_id FROM seat_slots WHERE task_id=? AND seat_id=? ORDER BY (state='active') DESC, started_at DESC, rowid DESC LIMIT 1`, taskID, seatID).Scan(&host)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if seatID != LeadSeatID {
			return tv, ErrSeatNotFound
		}
		host = home
	case err != nil:
		return tv, err
	}
	if seatID == LeadSeatID {
		// The Lead follows its task's home host while it has one.
		var active string
		err := tx.QueryRowContext(ctx, `SELECT host_id FROM seat_slots WHERE task_id=? AND seat_id=? AND state='active'`, taskID, seatID).Scan(&active)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return tv, err
		}
		switch {
		case active != "":
			host = active
		case home != "":
			host = home
		}
	}
	tv.HostID = host

	tv.Availability = TailAvailable
	if host != "" {
		var stored string
		var draining int
		err := tx.QueryRowContext(ctx, `SELECT status, draining FROM hosts WHERE host_id=?`, host).Scan(&stored, &draining)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return tv, err
		}
		if err != nil { // a host the ledger does not know cannot be reached
			tv.Availability = TailHostOffline
		} else if st := contract.EffectiveHostStatus(stored, draining == 1); st != contract.HostOnline && st != contract.HostDraining {
			tv.Availability = TailHostOffline
		}
	}
	switch tier {
	case "ARCHIVED":
		tv.Availability = TailArchivedSummaryOnly
	case "PURGED":
		tv.Availability = TailPurged
		return tv, nil
	}

	// Curated lines: lifecycle, decision and fact events of the task that
	// succeeded or were informational. Denials and conflicts are audit records,
	// not activity; delivery, chat, signal and identity events are not the seat's.
	q := `SELECT seq, at, kind, summary FROM events WHERE task_id=? AND outcome IN ('ok','info') AND seq>?
		AND (kind LIKE 'task.%' OR kind LIKE 'lease.%' OR kind LIKE 'seat.%' OR kind LIKE 'decision.%' OR kind='evidence.attached')
		AND kind NOT IN ('task.writeback_enqueued','decision.fallback_enqueued','decision.amendment_recorded')
		AND (json_extract(detail,'$.seatId') IS NULL OR json_extract(detail,'$.seatId')=?)`
	if tv.Availability == TailArchivedSummaryOnly {
		q += ` AND kind NOT LIKE 'task.write.%' AND kind<>'evidence.attached' AND kind NOT LIKE 'seat.activity.%' AND kind<>'task.facts_recorded'`
	}
	if afterSeq > 0 {
		q += ` ORDER BY seq ASC LIMIT ?`
	} else {
		q = `SELECT seq, at, kind, summary FROM (` + q + ` ORDER BY seq DESC LIMIT ?) ORDER BY seq ASC`
	}
	rows, err := tx.QueryContext(ctx, q, taskID, afterSeq, seatID, tailLimit)
	if err != nil {
		return tv, err
	}
	defer rows.Close()
	for rows.Next() {
		var l TailLine
		var k, text string
		if err := rows.Scan(&l.Seq, &l.At, &k, &text); err != nil {
			return tv, err
		}
		l.Kind, l.Text = tailKind(k), clipText(redact.Secrets(text)) // a line recorded before redaction existed is masked here too
		tv.Lines = append(tv.Lines, l)
	}
	return tv, rows.Err()
}

// tailKind maps a ledger event kind to a TailLine kind.
func tailKind(kind string) string {
	switch {
	case kind == "decision.opened":
		return TailKindDecisionOpened
	case kind == "evidence.attached", kind == "task.facts_recorded", kind == "seat.review_recorded", strings.HasPrefix(kind, "task.write."):
		return TailKindFact
	case kind == "seat.activity.output":
		return TailKindOutput
	}
	return TailKindLifecycle
}

// clipText bounds a line to tailTextLimit runes on valid UTF-8, on one line.
func clipText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) <= tailTextLimit {
		return s
	}
	r := []rune(s)
	return string(r[:tailTextLimit-1]) + "…"
}
