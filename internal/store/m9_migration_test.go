package store

import (
	"database/sql"
	"strings"
	"testing"
)

func wantAllSeatUsageColumns(t *testing.T, db *sql.DB) {
	t.Helper()
	wantCols(t, db, "seat_usage", "usage_id", "dedup_key", "task_id", "project_id", "host_id", "seat_id", "role", "driver_id", "model", "lease_epoch",
		"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens", "cost_usd", "usage_source", "duration_ms", "recorded_at")
}

func seedUsageHost(t *testing.T, db *sql.DB) {
	t.Helper()
	mustExec(t, db, `INSERT OR IGNORE INTO hosts(host_id,label,status,last_heartbeat_at,harnesses,quota_limit,open_tasks_limit) VALUES ('host_b','b','online',1,'[]',4,8)`)
}

// 0008 applies on a fresh database: a usage row defaults to zero figures, keeps
// an unknown cost NULL (not 0), is unique on its dedup key, refuses figures it
// cannot honour, and can never be rewritten or deleted.
func TestM9MigrationFreshDatabase(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if v, _ := st.SchemaVersion(bg); v != 10 {
		t.Fatalf("version %d", v)
	}
	db := st.DB()
	wantAllSeatUsageColumns(t, db)
	seedTask(t, db, "t1")
	seedUsageHost(t, db)

	mustExec(t, db, `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, usage_source, recorded_at) VALUES ('k1','t1','p','host_b','lead','reported',5)`)
	var in, out, cr, cw, dur, epoch int64
	var cost sql.NullFloat64
	var role, drv, model string
	if err := db.QueryRow(`SELECT input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, duration_ms, lease_epoch, cost_usd, role, driver_id, model FROM seat_usage WHERE dedup_key='k1'`).
		Scan(&in, &out, &cr, &cw, &dur, &epoch, &cost, &role, &drv, &model); err != nil {
		t.Fatal(err)
	}
	if in != 0 || out != 0 || cr != 0 || cw != 0 || dur != 0 || epoch != 0 || cost.Valid || role != "" || drv != "" || model != "" {
		t.Fatalf("defaults: %d %d %d %d %d %d cost=%v %q %q %q", in, out, cr, cw, dur, epoch, cost, role, drv, model)
	}
	// A real zero cost is distinguishable from an unknown one.
	mustExec(t, db, `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, cost_usd, usage_source, recorded_at) VALUES ('k2','t1','p','host_b','lead',0.0,'reported',5)`)
	var withCost, unknown int
	_ = db.QueryRow(`SELECT COUNT(cost_usd), COUNT(*) - COUNT(cost_usd) FROM seat_usage`).Scan(&withCost, &unknown)
	if withCost != 1 || unknown != 1 {
		t.Fatalf("cost 0.0 must be a value and absence must be NULL: %d known, %d unknown", withCost, unknown)
	}
	// Unavailable usage with no figures is fine.
	mustExec(t, db, `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, usage_source, recorded_at) VALUES ('k3','t1','p','host_b','verifier','unavailable',5)`)

	for name, q := range map[string]string{
		"duplicate dedup key":          `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, usage_source, recorded_at) VALUES ('k1','t1','p','host_b','lead','reported',6)`,
		"empty dedup key":              `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, usage_source, recorded_at) VALUES ('','t1','p','host_b','lead','reported',6)`,
		"unknown source":               `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, usage_source, recorded_at) VALUES ('k4','t1','p','host_b','lead','estimated',6)`,
		"missing source":               `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, recorded_at) VALUES ('k4','t1','p','host_b','lead',6)`,
		"unknown task":                 `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, usage_source, recorded_at) VALUES ('k4','nope','p','host_b','lead','reported',6)`,
		"unknown host":                 `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, usage_source, recorded_at) VALUES ('k4','t1','p','host_nope','lead','reported',6)`,
		"negative input tokens":        `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, input_tokens, usage_source, recorded_at) VALUES ('k4','t1','p','host_b','lead',-1,'reported',6)`,
		"negative output tokens":       `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, output_tokens, usage_source, recorded_at) VALUES ('k4','t1','p','host_b','lead',-1,'reported',6)`,
		"negative cache tokens":        `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, cache_read_tokens, usage_source, recorded_at) VALUES ('k4','t1','p','host_b','lead',-1,'reported',6)`,
		"negative cost":                `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, cost_usd, usage_source, recorded_at) VALUES ('k4','t1','p','host_b','lead',-0.5,'reported',6)`,
		"negative duration":            `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, duration_ms, usage_source, recorded_at) VALUES ('k4','t1','p','host_b','lead',-1,'reported',6)`,
		"negative epoch":               `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, lease_epoch, usage_source, recorded_at) VALUES ('k4','t1','p','host_b','lead',-1,'reported',6)`,
		"unavailable with tokens":      `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, input_tokens, usage_source, recorded_at) VALUES ('k4','t1','p','host_b','lead',5,'unavailable',6)`,
		"unavailable with cache write": `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, cache_write_tokens, usage_source, recorded_at) VALUES ('k4','t1','p','host_b','lead',5,'unavailable',6)`,
		"unavailable with a zero cost": `INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, cost_usd, usage_source, recorded_at) VALUES ('k4','t1','p','host_b','lead',0.0,'unavailable',6)`,
	} {
		if _, err := db.Exec(q); err == nil {
			t.Errorf("%s: insert must be refused", name)
		}
	}
	// INSERT OR IGNORE is how Core records idempotently: the duplicate adds nothing.
	r, err := db.Exec(`INSERT INTO seat_usage(dedup_key, task_id, project_id, host_id, seat_id, usage_source, recorded_at) VALUES ('k1','t1','p','host_b','lead','reported',9) ON CONFLICT(dedup_key) DO NOTHING`)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := r.RowsAffected(); n != 0 {
		t.Fatalf("a repeat of a dedup key wrote %d rows", n)
	}

	for _, q := range []string{`UPDATE seat_usage SET input_tokens=9`, `UPDATE seat_usage SET cost_usd=1.0 WHERE dedup_key='k1'`, `DELETE FROM seat_usage WHERE dedup_key='k1'`, `DELETE FROM seat_usage`} {
		if _, err := db.Exec(q); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s must be refused as append-only, got %v", q, err)
		}
	}
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM seat_usage`).Scan(&n)
	if n != 3 {
		t.Fatalf("%d rows survive", n)
	}
}

// 0008 applies on a populated v7 database: everything already in it survives
// untouched and the new table starts empty.
func TestM9MigrationPopulatedV7Database(t *testing.T) {
	db, err := sql.Open("sqlite", "file::memory:?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	ms, err := loadMigrations()
	if err != nil || len(ms) != 10 {
		t.Fatal(err, len(ms))
	}
	if ms[7].version != 8 || !strings.Contains(ms[7].sql, "seat_usage") {
		t.Fatalf("eighth migration is version %d", ms[7].version)
	}
	if err := migrate(bg, db, ms[:7]); err != nil {
		t.Fatal(err)
	}
	seedTask(t, db, "t1")
	seedHostAndSlot(t, db, "slot_old")
	mustExec(t, db, `INSERT INTO seat_dispatches(slot_id, task_id, host_id, role, created_at) VALUES ('slot_old','t1','host_b','verifier',3)`)

	if err := migrate(bg, db, ms); err != nil {
		t.Fatalf("0008 on a populated v7 database: %v", err)
	}
	var v int
	_ = db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v)
	if v != 10 {
		t.Fatalf("version %d", v)
	}
	wantAllSeatUsageColumns(t, db)
	var role string
	if err := db.QueryRow(`SELECT role FROM seat_dispatches WHERE slot_id='slot_old'`).Scan(&role); err != nil || role != "verifier" {
		t.Fatalf("migrated dispatch: %q %v", role, err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM seat_usage`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("seat_usage starts with %d rows (%v)", n, err)
	}
	// The migration is recorded once and is forward-only: running again changes nothing.
	if err := migrate(bg, db, ms); err != nil {
		t.Fatal(err)
	}
	_ = db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&n)
	if n != 10 {
		t.Fatalf("%d migrations recorded", n)
	}
}
