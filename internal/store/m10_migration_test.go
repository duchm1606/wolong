package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// 0009 is additive: on a populated v8 database every existing fact and dispatch
// keeps its row, the new columns read as their neutral defaults (” and 0), and
// the seat timeout refuses a negative budget.
func TestM10MigrationPopulatedV8Database(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "v8.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	ms, err := loadMigrations()
	if err != nil || len(ms) != 10 {
		t.Fatal(err, len(ms))
	}
	if ms[8].version != 9 || !strings.Contains(ms[8].sql, "builder_driver_id") || !strings.Contains(ms[8].sql, "seat_timeout_ms") {
		t.Fatalf("ninth migration is version %d", ms[8].version)
	}
	if err := migrate(bg, db, ms[:8]); err != nil {
		t.Fatal(err)
	}
	seedTask(t, db, "t1")
	seedHostAndSlot(t, db, "slot_old")
	mustExec(t, db, `INSERT INTO seat_dispatches(slot_id, task_id, host_id, role, created_at) VALUES ('slot_old','t1','host_b','verifier',3)`)
	mustExec(t, db, `INSERT INTO task_facts(fact_id, task_id, lease_epoch, seat_id, branch, commit_sha, changed_paths_json, markers_json, verify_cmd, verify_exit_code, verify_output_digest, created_at)
		VALUES ('fact_old','t1',1,'lead','b','abc','[]','[]','true',0,'',4)`)

	if err := migrate(bg, db, ms); err != nil {
		t.Fatalf("0009 on a populated v8 database: %v", err)
	}
	var driver, model, thinking string
	if err := db.QueryRow(`SELECT builder_driver_id, builder_model, builder_thinking FROM task_facts WHERE fact_id='fact_old'`).Scan(&driver, &model, &thinking); err != nil || driver != "" || model != "" || thinking != "" {
		t.Fatalf("migrated fact: %q %q %q %v", driver, model, thinking, err)
	}
	var budget int64
	if err := db.QueryRow(`SELECT seat_timeout_ms FROM seat_dispatches WHERE slot_id='slot_old'`).Scan(&budget); err != nil || budget != 0 {
		t.Fatalf("migrated dispatch budget: %d %v", budget, err)
	}
	if _, err := db.Exec(`UPDATE seat_dispatches SET seat_timeout_ms=-1 WHERE slot_id='slot_old'`); err == nil {
		t.Fatal("a negative seat budget was stored")
	}
}
