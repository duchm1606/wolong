package store

import (
	"database/sql"
	"testing"
)

func wantAllAssumptionColumns(t *testing.T, db *sql.DB) {
	t.Helper()
	wantCols(t, db, "task_assumptions", "assumption_id", "task_id", "project_id", "lease_epoch", "dedup_key", "text", "status", "opened_at", "opened_by", "closed_at", "closed_by", "close_reason")
	wantCols(t, db, "task_host_decisions", "task_id", "lease_epoch", "dedup_key", "decision_id", "created_at")
}

func seedTask(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	mustExec(t, db, `INSERT OR IGNORE INTO connections(connection_id, connector_type, project_id, external_tenant_id, created_at) VALUES ('c','t','p','x',1)`)
	mustExec(t, db, `INSERT INTO tasks(task_id, project_id, origin_connection_id, ref_kind, ref_id, status, lifecycle_tier, created_at, updated_at) VALUES (?,'p','c','issue',?,'active','ACTIVE',1,1)`, id, id)
}

// 0006 applies on a fresh database with its documented defaults and constraints.
func TestAssumptionsMigrationFreshDatabase(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if v, _ := st.SchemaVersion(bg); v != 10 {
		t.Fatalf("version %d", v)
	}
	db := st.DB()
	wantAllAssumptionColumns(t, db)
	seedTask(t, db, "t1")

	mustExec(t, db, `INSERT INTO task_assumptions(assumption_id, task_id, project_id, lease_epoch, dedup_key, text, opened_at) VALUES ('asm_1','t1','p',0,'k','use snake_case',5)`)
	var status string
	var closedAt sql.NullInt64
	if err := db.QueryRow(`SELECT status, closed_at FROM task_assumptions WHERE assumption_id='asm_1'`).Scan(&status, &closedAt); err != nil {
		t.Fatal(err)
	}
	if status != "open" || closedAt.Valid {
		t.Fatalf("defaults: status %q closed_at %v", status, closedAt)
	}
	for name, q := range map[string]string{
		"duplicate dedup key": `INSERT INTO task_assumptions(assumption_id, task_id, project_id, lease_epoch, dedup_key, text, opened_at) VALUES ('asm_2','t1','p',0,'k','again',5)`,
		"bad status":          `INSERT INTO task_assumptions(assumption_id, task_id, project_id, lease_epoch, dedup_key, text, status, opened_at) VALUES ('asm_3','t1','p',0,'k3','x','weird',5)`,
		"blank text":          `INSERT INTO task_assumptions(assumption_id, task_id, project_id, lease_epoch, dedup_key, text, opened_at) VALUES ('asm_4','t1','p',0,'k4','   ',5)`,
		"empty dedup key":     `INSERT INTO task_assumptions(assumption_id, task_id, project_id, lease_epoch, dedup_key, text, opened_at) VALUES ('asm_5','t1','p',0,'','x',5)`,
		"negative epoch":      `INSERT INTO task_assumptions(assumption_id, task_id, project_id, lease_epoch, dedup_key, text, opened_at) VALUES ('asm_6','t1','p',-1,'k6','x',5)`,
		"unknown task":        `INSERT INTO task_assumptions(assumption_id, task_id, project_id, lease_epoch, dedup_key, text, opened_at) VALUES ('asm_7','nope','p',0,'k7','x',5)`,
	} {
		if _, err := db.Exec(q); err == nil {
			t.Errorf("%s: insert must be refused", name)
		}
	}
	// The same key at another epoch is a different assumption.
	mustExec(t, db, `INSERT INTO task_assumptions(assumption_id, task_id, project_id, lease_epoch, dedup_key, text, opened_at) VALUES ('asm_8','t1','p',1,'k','same key, later epoch',6)`)

	mustExec(t, db, `INSERT INTO decisions(decision_id, task_id, project_id, escalation_kind, authority_tier, purpose, status, revision, created_at) VALUES ('dec_1','t1','p','needs_decision','routine','generic','open',1,1)`)
	mustExec(t, db, `INSERT INTO task_host_decisions(task_id, lease_epoch, dedup_key, decision_id, created_at) VALUES ('t1',0,'k','dec_1',1)`)
	if _, err := db.Exec(`INSERT INTO task_host_decisions(task_id, lease_epoch, dedup_key, decision_id, created_at) VALUES ('t1',0,'k','dec_1',2)`); err == nil {
		t.Error("a repeated (task, epoch, dedupKey) decision mapping must be refused")
	}
	if _, err := db.Exec(`INSERT INTO task_host_decisions(task_id, lease_epoch, dedup_key, decision_id, created_at) VALUES ('t1',0,'k2','dec_missing',2)`); err == nil {
		t.Error("a mapping to an unknown decision must be refused")
	}
}

// 0006 applies on a populated v5 database: existing rows survive untouched and
// the new tables start empty.
func TestAssumptionsMigrationPopulatedV5Database(t *testing.T) {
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
	if ms[5].version != 6 {
		t.Fatalf("sixth migration is version %d", ms[5].version)
	}
	if err := migrate(bg, db, ms[:5]); err != nil {
		t.Fatal(err)
	}
	seedTask(t, db, "t_old")
	mustExec(t, db, `UPDATE tasks SET write_authority=1, lease_epoch=3 WHERE task_id='t_old'`)

	if err := migrate(bg, db, ms); err != nil {
		t.Fatalf("0006 on a populated v5 database: %v", err)
	}
	var v int
	_ = db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v)
	if v != 10 {
		t.Fatalf("version %d", v)
	}
	wantAllAssumptionColumns(t, db)
	var wa, epoch int
	if err := db.QueryRow(`SELECT write_authority, lease_epoch FROM tasks WHERE task_id='t_old'`).Scan(&wa, &epoch); err != nil || wa != 1 || epoch != 3 {
		t.Fatalf("migrated task: %d %d %v", wa, epoch, err)
	}
	for _, tbl := range []string{"task_assumptions", "task_host_decisions"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s starts with %d rows (%v)", tbl, n, err)
		}
	}
	// Re-running is a no-op (forward-only: nothing above the stored version).
	if err := migrate(bg, db, ms); err != nil {
		t.Fatal(err)
	}
}
