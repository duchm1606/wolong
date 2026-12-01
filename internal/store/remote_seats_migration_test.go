package store

import (
	"database/sql"
	"testing"
)

func wantAllRemoteSeatColumns(t *testing.T, db *sql.DB) {
	t.Helper()
	wantCols(t, db, "seat_dispatches", "slot_id", "task_id", "host_id", "role", "model", "thinking", "lease_epoch", "review_index", "review_total", "base_commit", "created_at")
}

func seedHostAndSlot(t *testing.T, db *sql.DB, slot string) {
	t.Helper()
	mustExec(t, db, `INSERT OR IGNORE INTO hosts(host_id,label,status,last_heartbeat_at,harnesses,quota_limit,open_tasks_limit) VALUES ('host_b','b','online',1,'[]',4,8)`)
	mustExec(t, db, `INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, driver_id, read_only, lease_epoch, snapshot_ref, state, started_at) VALUES (?,'t1','host_b','verifier','d',1,1,'abc','active',2)`, slot)
}

// 0007 applies on a fresh database: a dispatch row is keyed by an existing slot,
// every metadata column defaults to neutral, and the table refuses rows that
// would misdescribe a review team or point at nothing.
func TestRemoteSeatsMigrationFreshDatabase(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if v, _ := st.SchemaVersion(bg); v != 10 {
		t.Fatalf("version %d", v)
	}
	db := st.DB()
	wantAllRemoteSeatColumns(t, db)
	seedTask(t, db, "t1")
	seedHostAndSlot(t, db, "slot_1")

	mustExec(t, db, `INSERT INTO seat_dispatches(slot_id, task_id, host_id, created_at) VALUES ('slot_1','t1','host_b',3)`)
	var role, model, thinking, base string
	var epoch, idx, total int
	if err := db.QueryRow(`SELECT role, model, thinking, lease_epoch, review_index, review_total, base_commit FROM seat_dispatches WHERE slot_id='slot_1'`).Scan(&role, &model, &thinking, &epoch, &idx, &total, &base); err != nil {
		t.Fatal(err)
	}
	if role != "" || model != "" || thinking != "" || epoch != 0 || idx != 0 || total != 0 || base != "" {
		t.Fatalf("defaults: %q %q %q %d %d %d %q", role, model, thinking, epoch, idx, total, base)
	}
	seedHostAndSlot(t, db, "slot_2")
	seedHostAndSlot(t, db, "slot_3")
	seedHostAndSlot(t, db, "slot_4")
	for name, q := range map[string]string{
		"second dispatch row for one slot": `INSERT INTO seat_dispatches(slot_id, task_id, host_id, created_at) VALUES ('slot_1','t1','host_b',4)`,
		"unknown slot":                     `INSERT INTO seat_dispatches(slot_id, task_id, host_id, created_at) VALUES ('slot_nope','t1','host_b',4)`,
		"unknown task":                     `INSERT INTO seat_dispatches(slot_id, task_id, host_id, created_at) VALUES ('slot_2','nope','host_b',4)`,
		"unknown host":                     `INSERT INTO seat_dispatches(slot_id, task_id, host_id, created_at) VALUES ('slot_3','t1','host_nope',4)`,
		"review index above total":         `INSERT INTO seat_dispatches(slot_id, task_id, host_id, review_index, review_total, created_at) VALUES ('slot_4','t1','host_b',3,2,4)`,
		"negative epoch":                   `INSERT INTO seat_dispatches(slot_id, task_id, host_id, lease_epoch, created_at) VALUES ('slot_4','t1','host_b',-1,4)`,
	} {
		if _, err := db.Exec(q); err == nil {
			t.Errorf("%s: insert must be refused", name)
		}
	}
	mustExec(t, db, `INSERT INTO seat_dispatches(slot_id, task_id, host_id, review_index, review_total, created_at) VALUES ('slot_4','t1','host_b',2,2,4)`)
}

// 0007 applies on a populated v6 database: existing slots (dispatched before
// the table existed) survive untouched with no dispatch row, and the table
// starts empty.
func TestRemoteSeatsMigrationPopulatedV6Database(t *testing.T) {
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
	if ms[6].version != 7 {
		t.Fatalf("seventh migration is version %d", ms[6].version)
	}
	if err := migrate(bg, db, ms[:6]); err != nil {
		t.Fatal(err)
	}
	seedTask(t, db, "t1")
	seedHostAndSlot(t, db, "slot_old")

	if err := migrate(bg, db, ms); err != nil {
		t.Fatalf("0007 on a populated v6 database: %v", err)
	}
	var v int
	_ = db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v)
	if v != 10 {
		t.Fatalf("version %d", v)
	}
	wantAllRemoteSeatColumns(t, db)
	var state, snap string
	if err := db.QueryRow(`SELECT state, snapshot_ref FROM seat_slots WHERE slot_id='slot_old'`).Scan(&state, &snap); err != nil || state != "active" || snap != "abc" {
		t.Fatalf("migrated slot: %q %q %v", state, snap, err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM seat_dispatches`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("seat_dispatches starts with %d rows (%v)", n, err)
	}
	if err := migrate(bg, db, ms); err != nil {
		t.Fatal(err)
	}
}
