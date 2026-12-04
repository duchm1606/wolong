package store

import (
	"database/sql"
	"testing"
)

func wantAllExecutionColumns(t *testing.T, db *sql.DB) {
	t.Helper()
	wantCols(t, db, "tasks", "topology_shape", "evidence_floor_rule_id", "evidence_floor_status", "required_reviewers")
	wantCols(t, db, "task_facts", "fact_id", "task_id", "lease_epoch", "seat_id", "branch", "commit_sha", "changed_paths_json", "markers_json", "verify_cmd", "verify_exit_code", "verify_output_digest", "created_at")
	wantCols(t, db, "task_cycles", "cycle_id", "task_id", "lease_epoch", "phase", "family_key", "outcome", "summary", "created_at")
	wantCols(t, db, "task_reviews", "review_id", "task_id", "lease_epoch", "commit_sha", "seat_id", "driver_id", "model", "verdict", "summary", "created_at")
}

// 0005 applies cleanly on a fresh database with its documented defaults and constraints.
func TestExecutionMigrationFreshDatabase(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if v, _ := st.SchemaVersion(bg); v != 10 {
		t.Fatalf("version %d", v)
	}
	db := st.DB()
	wantAllExecutionColumns(t, db)

	mustExec(t, db, `INSERT INTO connections(connection_id, connector_type, project_id, external_tenant_id, created_at) VALUES ('c','t','p','x',1)`)
	mustExec(t, db, `INSERT INTO tasks(task_id, project_id, origin_connection_id, ref_kind, ref_id, status, lifecycle_tier, created_at, updated_at) VALUES ('t1','p','c','issue','1','active','ACTIVE',1,1)`)
	var shape, rule, status string
	var reviewers int
	if err := db.QueryRow(`SELECT topology_shape, evidence_floor_rule_id, evidence_floor_status, required_reviewers FROM tasks WHERE task_id='t1'`).Scan(&shape, &rule, &status, &reviewers); err != nil {
		t.Fatal(err)
	}
	if shape != "" || rule != "" || status != "" || reviewers != 0 {
		t.Fatalf("defaults %q %q %q %d", shape, rule, status, reviewers)
	}

	// closed evidence-floor status set
	for _, ok := range []string{"", "pending_before_acceptance", "satisfied"} {
		mustExec(t, db, `UPDATE tasks SET evidence_floor_status=? WHERE task_id='t1'`, ok)
	}
	if _, err := db.Exec(`UPDATE tasks SET evidence_floor_status='accepted' WHERE task_id='t1'`); err == nil {
		t.Fatal("unknown evidence_floor_status must be refused")
	}
	if _, err := db.Exec(`UPDATE tasks SET required_reviewers=-1 WHERE task_id='t1'`); err == nil {
		t.Fatal("negative required_reviewers must be refused")
	}

	// the new tables are keyed, defaulted and constrained
	mustExec(t, db, `INSERT INTO task_facts(fact_id, task_id, lease_epoch, commit_sha, verify_exit_code, created_at) VALUES ('f1','t1',1,'abc',0,1)`)
	var paths, markers string
	if err := db.QueryRow(`SELECT changed_paths_json, markers_json FROM task_facts WHERE fact_id='f1'`).Scan(&paths, &markers); err != nil || paths != "[]" || markers != "[]" {
		t.Fatalf("fact defaults %q %q %v", paths, markers, err)
	}
	if _, err := db.Exec(`INSERT INTO task_facts(fact_id, task_id, lease_epoch, commit_sha, verify_exit_code, created_at) VALUES ('f2','nope',1,'abc',0,1)`); err == nil {
		t.Fatal("a fact must reference an existing task")
	}
	mustExec(t, db, `INSERT INTO task_cycles(cycle_id, task_id, lease_epoch, outcome, created_at) VALUES ('c1','t1',1,'failed',1)`)
	if _, err := db.Exec(`INSERT INTO task_cycles(cycle_id, task_id, lease_epoch, outcome, created_at) VALUES ('c2','t1',1,'meh',1)`); err == nil {
		t.Fatal("unknown cycle outcome must be refused")
	}
	mustExec(t, db, `INSERT INTO task_reviews(review_id, task_id, lease_epoch, commit_sha, seat_id, verdict, created_at) VALUES ('r1','t1',1,'abc','verifier','clean',1)`)
	if _, err := db.Exec(`INSERT INTO task_reviews(review_id, task_id, lease_epoch, commit_sha, seat_id, verdict, created_at) VALUES ('r2','t1',1,'abc','verifier','maybe',1)`); err == nil {
		t.Fatal("unknown review verdict must be refused")
	}
	if _, err := db.Exec(`INSERT INTO task_reviews(review_id, task_id, lease_epoch, commit_sha, seat_id, verdict, created_at) VALUES ('r1','t1',1,'abc','v2','clean',1)`); err == nil {
		t.Fatal("review_id is the primary key")
	}
}

// 0005 applies on a populated v4 database: existing tasks keep every column and
// get the empty execution defaults.
func TestExecutionMigrationPopulatedV4Database(t *testing.T) {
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
	if err := migrate(bg, db, ms[:4]); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `INSERT INTO hosts(host_id,label,status,last_heartbeat_at,harnesses,quota_limit,open_tasks_limit) VALUES ('host_local','local','online',1,'[]',4,8)`)
	mustExec(t, db, `INSERT INTO connections(connection_id, connector_type, project_id, external_tenant_id, enabled, primary_decision_channel, created_at) VALUES ('conn','typeX','proj','tenant',1,1,1)`)
	for _, id := range []string{"t_a", "t_b"} {
		mustExec(t, db, `INSERT INTO tasks(task_id, project_id, origin_connection_id, ref_kind, ref_id, status, lifecycle_tier, write_authority, lease_epoch, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,5,7)`,
			id, "proj", "conn", "issue", id, "active", "ACTIVE", 1, 2)
	}
	mustExec(t, db, `INSERT INTO events(at, task_id, project_id, kind, summary, principal_id, principal_kind, surface, channel, outcome, detail) VALUES (1,'t_a','proj','task.created','x','','','core','core','ok','{}')`)

	if err := migrate(bg, db, ms); err != nil {
		t.Fatalf("0005 on a populated v4 database: %v", err)
	}
	var v int
	_ = db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v)
	if v != 10 {
		t.Fatalf("version %d", v)
	}
	wantAllExecutionColumns(t, db)
	var shape, status string
	var reviewers, epoch int
	if err := db.QueryRow(`SELECT topology_shape, evidence_floor_status, required_reviewers, lease_epoch FROM tasks WHERE task_id='t_a'`).Scan(&shape, &status, &reviewers, &epoch); err != nil {
		t.Fatal(err)
	}
	if shape != "" || status != "" || reviewers != 0 || epoch != 2 {
		t.Fatalf("migrated task %q %q %d %d", shape, status, reviewers, epoch)
	}
	for _, tbl := range []string{"task_facts", "task_cycles", "task_reviews"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s starts empty: %d %v", tbl, n, err)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("events untouched: %d %v", n, err)
	}
}
