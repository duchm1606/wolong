package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"slices"
	"strings"

	"github.com/duchoang/wolong/internal/contract"
)

// Milestone 12: the Operator Seat Roster. Seats reads the seat ledger back out
// as a bounded, newest-first, keyset-paged list with what each seat consumed,
// and the live capacity of the hosts. It reads existing tables only and writes
// nothing.

// seatsCursor is the position after the last seat of a page. It is opaque to
// callers: base64url of this JSON.
type seatsCursor struct {
	StartedAt int64  `json:"startedAt"`
	SlotID    string `json:"slotId"`
}

func encodeSeatsCursor(c seatsCursor) string {
	b, _ := json.Marshal(c) // two plain fields: cannot fail
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeSeatsCursor(s string) (seatsCursor, error) {
	var c seatsCursor
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return c, invalid("bad_seats_query", "cursor is not a cursor this API issued")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var extra any
	if err := dec.Decode(&c); err != nil || dec.Decode(&extra) != io.EOF ||
		c.SlotID == "" || c.StartedAt < 0 || encodeSeatsCursor(c) != s {
		return c, invalid("bad_seats_query", "cursor is not a cursor this API issued")
	}
	return c, nil
}

// Seats reads the seat roster the caller may see.
//
// It is scoped exactly like Stats: the caller must be a principal known to the
// ledger; asking for one project needs a grant in it; an unfiltered query lists
// only seats of tasks in projects the caller holds a grant in (none: an empty
// roster, never another project's seats). A task filter narrows inside that
// scope and can never widen it. Hosts are not project-owned, so the capacity
// of every host is reported to any caller with a grant, counting active slots
// of all projects.
func (e *Engine) Seats(ctx context.Context, c Caller, q contract.SeatsQuery) (contract.SeatsResponse, error) {
	switch q.State {
	case "", contract.SeatsStateAll, contract.SeatsStateActive, contract.SeatsStateReleased:
	default:
		return contract.SeatsResponse{}, invalid("bad_seats_query", "state must be %q, %q or %q", contract.SeatsStateActive, contract.SeatsStateReleased, contract.SeatsStateAll)
	}
	if q.Since < 0 {
		return contract.SeatsResponse{}, invalid("bad_seats_query", "since is a non-negative Unix millisecond value")
	}
	limit := q.Limit
	if limit == 0 {
		limit = contract.SeatsDefaultLimit
	}
	if limit < 0 || limit > contract.SeatsMaxLimit {
		return contract.SeatsResponse{}, invalid("bad_seats_query", "limit must be between 1 and %d", contract.SeatsMaxLimit)
	}
	var after *seatsCursor
	if q.Cursor != "" {
		cur, err := decodeSeatsCursor(q.Cursor)
		if err != nil {
			return contract.SeatsResponse{}, err
		}
		after = &cur
	}

	out := contract.SeatsResponse{Seats: []contract.SeatRecord{}, Hosts: []contract.SeatHost{}}
	err := e.readTx(ctx, func(t *tc) error {
		out.AsOf = t.now
		if _, ok, err := t.loadPrincipal(c.PrincipalID); err != nil {
			return err
		} else if !ok {
			return &Error{Kind: KindDenied, Code: "unknown_principal", Message: "principal is not known to the ledger"}
		}
		granted, err := t.grantedProjects(c.PrincipalID)
		if err != nil {
			return err
		}
		projects := granted
		if q.ProjectID != "" {
			if !slices.Contains(granted, q.ProjectID) {
				return &Error{Kind: KindDenied, Code: "no_authority", Message: "principal has no authority over this project"}
			}
			projects = []string{q.ProjectID}
		} else if len(granted) == 0 {
			return nil // nothing granted, nothing to list
		}
		seats, more, err := t.seatPage(q, projects, after, limit)
		if err != nil {
			return err
		}
		if err := t.attachSeatUsage(seats, t.now); err != nil {
			return err
		}
		out.Seats = seats
		if more {
			last := seats[len(seats)-1]
			out.NextCursor = encodeSeatsCursor(seatsCursor{StartedAt: last.StartedAt, SlotID: last.SlotID})
		}
		out.Hosts, err = t.seatHosts(q.HostID)
		return err
	})
	if err != nil {
		return contract.SeatsResponse{}, err
	}
	return out, nil
}

// seatPage reads one page of seats, newest first, bounded to projects. more
// reports whether seats exist beyond the page.
func (t *tc) seatPage(q contract.SeatsQuery, projects []string, after *seatsCursor, limit int) ([]contract.SeatRecord, bool, error) {
	var sb strings.Builder
	sb.WriteString(`SELECT s.slot_id, s.task_id, t.project_id, s.host_id, s.seat_id, s.driver_id, s.read_only, s.state, s.started_at, s.released_at,
		COALESCE(d.role,''), COALESCE(d.model,'')
		FROM seat_slots s JOIN tasks t ON t.task_id=s.task_id LEFT JOIN seat_dispatches d ON d.slot_id=s.slot_id
		WHERE t.project_id IN (?` + strings.Repeat(",?", len(projects)-1) + `)`)
	args := make([]any, 0, len(projects)+8)
	for _, p := range projects {
		args = append(args, p)
	}
	if q.ProjectID != "" { // already one of projects; kept explicit so the filter reads as asked
		sb.WriteString(` AND t.project_id=?`)
		args = append(args, q.ProjectID)
	}
	if q.HostID != "" {
		sb.WriteString(` AND s.host_id=?`)
		args = append(args, q.HostID)
	}
	if q.TaskID != "" {
		sb.WriteString(` AND s.task_id=?`)
		args = append(args, q.TaskID)
	}
	if q.State == contract.SeatsStateActive || q.State == contract.SeatsStateReleased {
		sb.WriteString(` AND s.state=?`)
		args = append(args, q.State)
	}
	if q.Since > 0 {
		sb.WriteString(` AND s.started_at>=?`)
		args = append(args, q.Since)
	}
	if after != nil {
		sb.WriteString(` AND (s.started_at<? OR (s.started_at=? AND s.slot_id<?))`)
		args = append(args, after.StartedAt, after.StartedAt, after.SlotID)
	}
	sb.WriteString(` ORDER BY s.started_at DESC, s.slot_id DESC LIMIT ?`)
	args = append(args, limit+1)

	rows, err := t.tx.QueryContext(t.ctx, sb.String(), args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var seats []contract.SeatRecord
	for rows.Next() {
		var r contract.SeatRecord
		var readOnly int
		var released sql.NullInt64
		var role, model string
		if err := rows.Scan(&r.SlotID, &r.TaskID, &r.ProjectID, &r.HostID, &r.SeatID, &r.DriverID, &readOnly, &r.State, &r.StartedAt, &released, &role, &model); err != nil {
			return nil, false, err
		}
		r.ReadOnly = readOnly == 1
		if released.Valid {
			r.ReleasedAt = &released.Int64
		}
		// Role and Model are settled once usage is known (attachSeatUsage); until
		// then they hold the dispatch's own words.
		r.Role, r.Model = role, model
		seats = append(seats, r)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(seats) > limit
	if more {
		seats = seats[:limit]
	}
	if seats == nil {
		seats = []contract.SeatRecord{}
	}
	return seats, more, nil
}

type slotKey struct {
	task, host, seat string
	epoch            int64
}

type usageRow struct {
	role, driver, model string
	in, out, cr, cw     int64
	cost                sql.NullFloat64
	source              string
	at                  int64
}

// attachSeatUsage settles duration, role, driver, model and usage of each seat.
//
// seat_usage has no slot id: a report names the (task, host, seat, lease epoch)
// it ran under. When one such tuple has run several slots (a seat re-dispatched
// within an epoch) each report is attributed to exactly one of them: the latest
// slot that had started by the time the report was recorded (the first slot, if
// the report predates them all). So a report is never counted twice. A report
// that arrives only after a later slot of the same tuple started is attributed
// to that later slot: the ledger cannot tell them apart.
func (t *tc) attachSeatUsage(seats []contract.SeatRecord, asOf int64) error {
	var tasks []string
	for _, s := range seats {
		if !slices.Contains(tasks, s.TaskID) {
			tasks = append(tasks, s.TaskID)
		}
	}
	slots, err := t.slotsOfTasks(tasks)
	if err != nil {
		return err
	}
	usage, err := t.usageOfTasks(tasks)
	if err != nil {
		return err
	}
	bySlot := map[string][]usageRow{}
	for k, rows := range usage {
		group := slots[k]
		if len(group) == 0 {
			continue
		}
		for _, u := range rows { // rows are in recorded order
			target := group[0]
			for _, s := range group {
				if s.startedAt <= u.at {
					target = s
				}
			}
			bySlot[target.id] = append(bySlot[target.id], u)
		}
	}
	for i := range seats {
		s := &seats[i]
		if s.ReleasedAt != nil {
			s.DurationMS = max(*s.ReleasedAt-s.StartedAt, 0)
		} else if s.State == contract.SeatsStateActive {
			s.DurationMS = max(asOf-s.StartedAt, 0)
		}
		us := bySlot[s.SlotID]
		var usageRole, usageModel, usageDriver string
		for _, u := range us { // the latest non-empty word wins
			usageRole = firstNonEmpty(u.role, usageRole)
			usageModel = firstNonEmpty(u.model, usageModel)
			usageDriver = firstNonEmpty(u.driver, usageDriver)
		}
		s.Role = seatRole(s.Role, s.SeatID, usageRole)
		s.Model = firstNonEmpty(s.Model, usageModel)
		s.DriverID = firstNonEmpty(s.DriverID, usageDriver)
		s.Usage = foldSeatUsage(us)
	}
	return nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// seatRole derives the role of a seat: the dispatch's own, else lead for the
// Lead seat, else what the usage report called it, else what the seat id says,
// else unknown (never a guess).
func seatRole(dispatched, seatID, reported string) string {
	if dispatched != "" {
		return dispatched
	}
	if seatID == contract.LeadSeatID {
		return contract.LeadSeatID
	}
	if reported != "" {
		return reported
	}
	for _, role := range []string{"scout", "verifier", "reviewer"} {
		if seatID == role || strings.HasPrefix(seatID, role+"-") {
			return role
		}
	}
	return ""
}

// foldSeatUsage sums the reports attributed to one seat. No report: nil.
// Reported figures are summed over the reported reports; with none reported the
// seat is "unavailable" with no figures. The cost is a number only when every
// report behind the seat priced itself (0 is a price): a missing price anywhere
// leaves the seat's cost unknown rather than understated.
func foldSeatUsage(rows []usageRow) *contract.SeatUsage {
	if len(rows) == 0 {
		return nil
	}
	var in, out, cr, cw int64
	var cost float64
	reported, costKnown := false, true
	for _, u := range rows {
		if u.source == contract.UsageReported {
			reported = true
			in, out, cr, cw = in+u.in, out+u.out, cr+u.cr, cw+u.cw
		}
		if !u.cost.Valid {
			costKnown = false
		} else {
			cost += u.cost.Float64
		}
	}
	if !reported {
		return &contract.SeatUsage{Source: contract.UsageUnavailable}
	}
	total := in + out + cr + cw
	su := &contract.SeatUsage{Source: contract.UsageReported, InputTokens: &in, OutputTokens: &out, CacheReadTokens: &cr, CacheWriteTokens: &cw, TotalTokens: &total}
	if costKnown {
		su.CostUSD = &cost
	}
	return su
}

type slotRef struct {
	id        string
	startedAt int64
}

// slotsOfTasks is every slot (not just the page's) of the tasks, grouped by the
// tuple seat_usage reports under, each group ordered by (started_at, slot_id).
func (t *tc) slotsOfTasks(tasks []string) (map[slotKey][]slotRef, error) {
	out := map[slotKey][]slotRef{}
	if len(tasks) == 0 {
		return out, nil
	}
	args := make([]any, len(tasks))
	for i, id := range tasks {
		args[i] = id
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT slot_id, task_id, host_id, seat_id, lease_epoch, started_at FROM seat_slots
		WHERE task_id IN (?`+strings.Repeat(",?", len(tasks)-1)+`) ORDER BY started_at ASC, slot_id ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k slotKey
		var s slotRef
		if err := rows.Scan(&s.id, &k.task, &k.host, &k.seat, &k.epoch, &s.startedAt); err != nil {
			return nil, err
		}
		out[k] = append(out[k], s)
	}
	return out, rows.Err()
}

// usageOfTasks is every usage report of the tasks grouped by tuple, in the
// order they were recorded.
func (t *tc) usageOfTasks(tasks []string) (map[slotKey][]usageRow, error) {
	out := map[slotKey][]usageRow{}
	if len(tasks) == 0 {
		return out, nil
	}
	args := make([]any, len(tasks))
	for i, id := range tasks {
		args[i] = id
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT task_id, host_id, seat_id, lease_epoch, role, driver_id, model,
		input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_usd, usage_source, recorded_at FROM seat_usage
		WHERE task_id IN (?`+strings.Repeat(",?", len(tasks)-1)+`) ORDER BY recorded_at ASC, usage_id ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k slotKey
		var u usageRow
		if err := rows.Scan(&k.task, &k.host, &k.seat, &k.epoch, &u.role, &u.driver, &u.model, &u.in, &u.out, &u.cr, &u.cw, &u.cost, &u.source, &u.at); err != nil {
			return nil, err
		}
		out[k] = append(out[k], u)
	}
	return out, rows.Err()
}

// seatHosts is the live capacity of the hosts (just hostID, when given).
func (t *tc) seatHosts(hostID string) ([]contract.SeatHost, error) {
	query := `SELECT h.host_id, h.label, h.status, h.draining, h.quota_limit,
		(SELECT COUNT(*) FROM seat_slots s WHERE s.host_id=h.host_id AND s.state='active') FROM hosts h`
	var args []any
	if hostID != "" {
		query += ` WHERE h.host_id=?`
		args = append(args, hostID)
	}
	rows, err := t.tx.QueryContext(t.ctx, query+` ORDER BY h.host_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contract.SeatHost{}
	for rows.Next() {
		var h contract.SeatHost
		var stored string
		var draining int
		if err := rows.Scan(&h.HostID, &h.Label, &stored, &draining, &h.QuotaLimit, &h.QuotaUsed); err != nil {
			return nil, err
		}
		h.Draining = draining == 1
		h.Status = string(contract.EffectiveHostStatus(stored, h.Draining))
		if h.Status == string(contract.HostOnline) && !h.Draining {
			h.QuotaIdle = max(h.QuotaLimit-h.QuotaUsed, 0)
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
