package core

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/duchoang/wolong/internal/contract"
)

// Milestone 9 telemetry: what seats consumed (an append-only ledger of reports
// from the hosts that ran them) and the statistics read back out of it and out
// of the rest of the ledger. Core measures nothing itself: a figure is whatever
// a host reported, kept exactly as reported, and a figure nobody could report
// stays visibly absent instead of becoming zero.

const (
	// maxDedupKeyBytes bounds the reporter's identity of one seat run.
	maxDedupKeyBytes = 256
	// maxUsageLabelBytes bounds the free-text description fields of a usage report.
	maxUsageLabelBytes = 200
)

// RecordSeatUsage appends what one seat run consumed, reported by host hostID.
//
// It is append-only and idempotent on DedupKey: a report whose key was recorded
// before is a clean no-op (Duplicate true, nothing written, no error), so a
// runner that retries after a lost answer cannot double-count. The row keeps
// cost as nullable (nil is unknown, never 0) and the usage source as reported or
// unavailable; an "unavailable" report must carry no figures at all.
//
// Usage is a fact about work already done, so it is not lease-fenced: a seat
// that finished a moment before the task was parked, completed or re-leased
// still gets its consumption recorded. It is authorised instead: hostID must be
// registered and not dead, and must either be the task's home host or hold (or
// have held) a slot for exactly this seat on the task, so a host token cannot
// invent consumption for work it never ran. Anyone else is refused with a
// recorded denial.
func (e *Engine) RecordSeatUsage(ctx context.Context, hostID string, req contract.RecordSeatUsageRequest) (contract.RecordSeatUsageResponse, error) {
	if err := validateSeatUsage(hostID, req); err != nil {
		return contract.RecordSeatUsageResponse{}, err
	}
	var resp contract.RecordSeatUsageResponse
	err := e.run(ctx, func(t *tc) error {
		task, err := t.loadTask(req.TaskID)
		if err != nil {
			return err
		}
		const action = "seat.usage"
		w := who{surface: SurfaceHost, channel: hostID}
		if err := t.requireLiveHost(hostID, task, w, action); err != nil {
			return err
		}
		if task.Home != hostID {
			var n int
			if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND host_id=? AND seat_id=?`, task.ID, hostID, req.SeatID).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return t.deny(task.ID, task.Project, w, action, "no_seat_on_task", fmt.Sprintf("host %s neither owns task %s nor ran a seat %q on it", hostID, task.ID, req.SeatID))
			}
		}
		var cost any
		if req.CostUSD != nil {
			cost = *req.CostUSD
		}
		r, err := t.tx.ExecContext(t.ctx, `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, role, driver_id, model, lease_epoch,
			input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_usd, usage_source, duration_ms, recorded_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(dedup_key) DO NOTHING`,
			req.DedupKey, task.ID, task.Project, hostID, req.SeatID, req.Role, req.DriverID, req.Model, req.LeaseEpoch,
			req.InputTokens, req.OutputTokens, req.CacheReadTokens, req.CacheWriteTokens, cost, req.UsageSource, req.DurationMS, t.now)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return err
		}
		resp = contract.RecordSeatUsageResponse{Recorded: n == 1, Duplicate: n == 0}
		return nil
	})
	if err != nil {
		return contract.RecordSeatUsageResponse{}, err
	}
	return resp, nil
}

func validateSeatUsage(hostID string, r contract.RecordSeatUsageRequest) error {
	switch {
	case hostID == "" || strings.TrimSpace(r.TaskID) == "" || strings.TrimSpace(r.SeatID) == "":
		return invalid("missing_fields", "hostId, taskId and seatId are required")
	case strings.TrimSpace(r.DedupKey) == "":
		return invalid("missing_dedup_key", "dedupKey is required: it is what makes a retried report a no-op")
	case len(r.DedupKey) > maxDedupKeyBytes:
		return invalid("text_too_large", "dedupKey exceeds %d bytes", maxDedupKeyBytes)
	case r.UsageSource != contract.UsageReported && r.UsageSource != contract.UsageUnavailable:
		return invalid("bad_usage_source", "usageSource must be %q or %q", contract.UsageReported, contract.UsageUnavailable)
	case r.LeaseEpoch < 0:
		return invalid("bad_usage", "leaseEpoch must not be negative")
	case r.InputTokens < 0 || r.OutputTokens < 0 || r.CacheReadTokens < 0 || r.CacheWriteTokens < 0 || r.DurationMS < 0:
		return invalid("bad_usage", "token counts and duration must not be negative")
	case r.CostUSD != nil && (math.IsNaN(*r.CostUSD) || math.IsInf(*r.CostUSD, 0) || *r.CostUSD < 0):
		return invalid("bad_usage", "costUsd must be a non-negative number, or absent when unknown")
	}
	if r.UsageSource == contract.UsageUnavailable && (r.CostUSD != nil || r.InputTokens != 0 || r.OutputTokens != 0 || r.CacheReadTokens != 0 || r.CacheWriteTokens != 0) {
		return invalid("bad_usage", "unavailable usage carries no figures: omit them rather than send zeros")
	}
	for field, v := range map[string]string{"seatId": r.SeatID, "role": r.Role, "driverId": r.DriverID, "model": r.Model} {
		if len(v) > maxUsageLabelBytes {
			return invalid("text_too_large", "%s exceeds %d bytes", field, maxUsageLabelBytes)
		}
	}
	return nil
}

// ---- Stats --------------------------------------------------------------------

// Stats reads the telemetry the ledger holds: consumption by project, host and
// driver+model, how long humans took to rule, how often independent review
// passed the first time, how often the execution loop got stuck or blocked, and
// how long accepted tasks took. It is a read: it writes nothing and is safe to
// call at any time. A zero StatsQuery counts everything.
func (e *Engine) Stats(ctx context.Context, q contract.StatsQuery) (contract.StatsResponse, error) {
	if q.Since < 0 || q.Until < 0 || q.Until != 0 && q.Until <= q.Since {
		return contract.StatsResponse{}, invalid("bad_window", "since and until are Unix milliseconds, and until must be after since")
	}
	out := contract.StatsResponse{
		Query:         q,
		ByProject:     []contract.UsageGroup{},
		ByHost:        []contract.UsageGroup{},
		ByDriverModel: []contract.UsageGroup{},
		Tasks:         contract.TaskStats{ByStatus: map[string]int{}},
	}
	err := e.readTx(ctx, func(t *tc) error {
		out.GeneratedAt = t.now
		var err error
		if out.Usage, err = t.usageTotals(q); err != nil {
			return err
		}
		if out.ByProject, err = t.usageGroups(q, "project_id"); err != nil {
			return err
		}
		if out.ByHost, err = t.usageGroups(q, "host_id"); err != nil {
			return err
		}
		if out.ByDriverModel, err = t.usageGroups(q, "driver_id", "model"); err != nil {
			return err
		}
		if out.Decisions, err = t.decisionStats(q); err != nil {
			return err
		}
		if out.Reviews, err = t.reviewStats(q); err != nil {
			return err
		}
		if out.StuckLoops, err = t.countWhere(`SELECT COUNT(*) FROM events WHERE kind='task.cycle_escalated'`, q, "project_id", "at"); err != nil {
			return err
		}
		if out.Blocked, err = t.countWhere(`SELECT COUNT(*) FROM decisions WHERE escalation_kind='blocked'`, q, "project_id", "created_at"); err != nil {
			return err
		}
		out.Tasks, err = t.taskStats(q)
		return err
	})
	if err != nil {
		return contract.StatsResponse{}, err
	}
	return out, nil
}

// bound is the " AND ..." tail that applies q to a table whose project and time
// columns are named.
func bound(q contract.StatsQuery, projectCol, timeCol string) (string, []any) {
	var sb strings.Builder
	var args []any
	if q.ProjectID != "" {
		sb.WriteString(" AND " + projectCol + "=?")
		args = append(args, q.ProjectID)
	}
	if q.Since > 0 {
		sb.WriteString(" AND " + timeCol + ">=?")
		args = append(args, q.Since)
	}
	if q.Until > 0 {
		sb.WriteString(" AND " + timeCol + "<?")
		args = append(args, q.Until)
	}
	return sb.String(), args
}

// countWhere runs a COUNT query that already has a WHERE clause, narrowed by q.
func (t *tc) countWhere(query string, q contract.StatsQuery, projectCol, timeCol string) (int, error) {
	tail, args := bound(q, projectCol, timeCol)
	var n int
	err := t.tx.QueryRowContext(t.ctx, query+tail, args...).Scan(&n)
	return n, err
}

const usageAggregates = `COUNT(*), COALESCE(SUM(usage_source='unavailable'),0), COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
	COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(cache_write_tokens),0), COUNT(cost_usd), COALESCE(SUM(cost_usd),0.0), COALESCE(SUM(duration_ms),0)`

func scanUsage(r rowScanner, lead ...any) (contract.UsageTotals, error) {
	var u contract.UsageTotals
	dest := append(lead, &u.Records, &u.UnavailableRecords, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens, &u.CostRecords, &u.CostUSD, &u.DurationMS)
	return u, r.Scan(dest...)
}

func (t *tc) usageTotals(q contract.StatsQuery) (contract.UsageTotals, error) {
	tail, args := bound(q, "project_id", "recorded_at")
	return scanUsage(t.tx.QueryRowContext(t.ctx, `SELECT `+usageAggregates+` FROM seat_usage WHERE 1=1`+tail, args...))
}

// usageGroups is the usage grouped by the given columns, ordered by them so the
// answer is stable. cols are internal constants, never caller text.
func (t *tc) usageGroups(q contract.StatsQuery, cols ...string) ([]contract.UsageGroup, error) {
	tail, args := bound(q, "project_id", "recorded_at")
	keys := strings.Join(cols, ", ")
	rows, err := t.tx.QueryContext(t.ctx, `SELECT `+keys+`, `+usageAggregates+` FROM seat_usage WHERE 1=1`+tail+` GROUP BY `+keys+` ORDER BY `+keys, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contract.UsageGroup{}
	for rows.Next() {
		var g contract.UsageGroup
		lead := make([]any, len(cols))
		for i, c := range cols {
			switch c {
			case "project_id":
				lead[i] = &g.ProjectID
			case "host_id":
				lead[i] = &g.HostID
			case "driver_id":
				lead[i] = &g.DriverID
			case "model":
				lead[i] = &g.Model
			}
		}
		if g.UsageTotals, err = scanUsage(rows, lead...); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (t *tc) decisionStats(q contract.StatsQuery) (contract.DecisionStats, error) {
	tail, args := bound(q, "project_id", "created_at")
	rows, err := t.tx.QueryContext(t.ctx, `SELECT status, created_at, closed_at FROM decisions WHERE 1=1`+tail, args...)
	if err != nil {
		return contract.DecisionStats{}, err
	}
	defer rows.Close()
	var ds contract.DecisionStats
	var turnaround []int64
	for rows.Next() {
		var status string
		var created int64
		var closed sql.NullInt64
		if err := rows.Scan(&status, &created, &closed); err != nil {
			return ds, err
		}
		ds.Opened++
		if status == "closed" && closed.Valid {
			ds.Closed++
			turnaround = append(turnaround, max(closed.Int64-created, 0))
		} else {
			ds.Open++
		}
	}
	ds.Turnaround = durationStats(turnaround)
	return ds, rows.Err()
}

func (t *tc) reviewStats(q contract.StatsQuery) (contract.ReviewStats, error) {
	tail, args := bound(q, "t.project_id", "r.created_at")
	var rs contract.ReviewStats
	err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*), COALESCE(SUM(defects=0),0), COALESCE(SUM(defects>0),0) FROM (
		SELECT r.task_id, MAX(r.verdict='defects_found') AS defects FROM task_reviews r JOIN tasks t ON t.task_id=r.task_id WHERE 1=1`+tail+` GROUP BY r.task_id)`, args...).
		Scan(&rs.ReviewedTasks, &rs.FirstPassTasks, &rs.RemediatedTasks)
	if err != nil {
		return rs, err
	}
	if rs.ReviewedTasks > 0 {
		rs.FirstPassRate = float64(rs.FirstPassTasks) / float64(rs.ReviewedTasks)
	}
	return rs, nil
}

func (t *tc) taskStats(q contract.StatsQuery) (contract.TaskStats, error) {
	ts := contract.TaskStats{ByStatus: map[string]int{}}
	tail, args := bound(q, "project_id", "created_at")
	rows, err := t.tx.QueryContext(t.ctx, `SELECT status, COUNT(*) FROM tasks WHERE 1=1`+tail+` GROUP BY status`, args...)
	if err != nil {
		return ts, err
	}
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			rows.Close()
			return ts, err
		}
		ts.ByStatus[status] = n
		ts.Total += n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return ts, err
	}
	ts.Completed = ts.ByStatus["done"]
	// Creation to acceptance, for the tasks that are done now. The latest
	// task.completed event is the acceptance a reopened task ended with.
	tail, args = bound(q, "t.project_id", "t.created_at")
	rows, err = t.tx.QueryContext(t.ctx, `SELECT MAX(e.at) - t.created_at FROM tasks t JOIN events e ON e.task_id=t.task_id AND e.kind='task.completed'
		WHERE t.status='done'`+tail+` GROUP BY t.task_id`, args...)
	if err != nil {
		return ts, err
	}
	defer rows.Close()
	var durations []int64
	for rows.Next() {
		var d int64
		if err := rows.Scan(&d); err != nil {
			return ts, err
		}
		durations = append(durations, max(d, 0))
	}
	ts.CompletionTime = durationStats(durations)
	return ts, rows.Err()
}

// durationStats summarises ds (milliseconds). P50 is the nearest-rank median: the
// ceil(n/2)-th smallest, always one of the observed values.
func durationStats(ds []int64) contract.DurationStats {
	if len(ds) == 0 {
		return contract.DurationStats{}
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
	var sum int64
	for _, d := range ds {
		sum += d
	}
	return contract.DurationStats{Count: len(ds), MeanMS: sum / int64(len(ds)), P50MS: ds[(len(ds)+1)/2-1], MaxMS: ds[len(ds)-1]}
}
