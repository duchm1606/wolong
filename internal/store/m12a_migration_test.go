package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func expectFail(t *testing.T, db *sql.DB, why, q string, a ...any) {
	t.Helper()
	if _, err := db.Exec(q, a...); err == nil {
		t.Fatalf("%s: statement succeeded but must be refused\n%s", why, q)
	}
}

// 0010 upgrades a populated v9 database in place: every existing task is a
// 'pipeline' task, every existing host reports pipeline only, existing rows are
// untouched, and the new constraints bind from then on.
func TestM12aMigrationPopulatedV9Database(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "v9.db")+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	ms, err := loadMigrations()
	if err != nil || len(ms) != 10 {
		t.Fatal(err, len(ms))
	}
	if ms[9].version != 10 || !strings.Contains(ms[9].sql, "task_seats") || !strings.Contains(ms[9].sql, "lead_capabilities") {
		t.Fatalf("tenth migration is version %d", ms[9].version)
	}
	if err := migrate(bg, db, ms[:9]); err != nil {
		t.Fatal(err)
	}
	// A populated v9 ledger: two tasks, a host, a running Lead slot and a read-only seat slot.
	seedTask(t, db, "t_old1")
	seedTask(t, db, "t_old2")
	mustExec(t, db, `INSERT INTO hosts(host_id,label,status,last_heartbeat_at,harnesses,quota_limit,open_tasks_limit) VALUES ('host_b','b','online',1,'[]',8,8)`)
	mustExec(t, db, `INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, read_only, lease_epoch, state, started_at) VALUES ('slot_lead','t_old1','host_b','lead',0,1,'active',2)`)
	mustExec(t, db, `INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, read_only, lease_epoch, snapshot_ref, state, started_at) VALUES ('slot_ro','t_old1','host_b','verifier',1,1,'abc','active',2)`)

	if err := migrate(bg, db, ms); err != nil {
		t.Fatalf("0010 on a populated v9 database: %v", err)
	}
	var v int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v); err != nil || v != 10 {
		t.Fatalf("version %d %v", v, err)
	}
	for _, id := range []string{"t_old1", "t_old2"} {
		var kind string
		if err := db.QueryRow(`SELECT runner_kind FROM tasks WHERE task_id=?`, id).Scan(&kind); err != nil || kind != "pipeline" {
			t.Fatalf("task %s runner_kind=%q (%v), want pipeline", id, kind, err)
		}
	}
	var kinds string
	if err := db.QueryRow(`SELECT runner_kinds FROM hosts WHERE host_id='host_b'`).Scan(&kinds); err != nil || kinds != `["pipeline"]` {
		t.Fatalf("legacy host runner_kinds=%q (%v)", kinds, err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM seat_slots WHERE state='active'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("existing slots changed: %d %v", n, err)
	}

	// runner_kind: closed set, immutable.
	expectFail(t, db, "invalid runner_kind", `UPDATE tasks SET runner_kind='bogus' WHERE task_id='t_old2'`)
	expectFail(t, db, "mutating runner_kind", `UPDATE tasks SET runner_kind='slp' WHERE task_id='t_old2'`)
	expectFail(t, db, "creating with an invalid runner_kind", `INSERT INTO tasks(task_id, project_id, origin_connection_id, ref_kind, ref_id, status, lifecycle_tier, runner_kind, created_at, updated_at)
		VALUES ('t_bad','p','c','issue','bad','active','ACTIVE','nope',1,1)`)
	mustExec(t, db, `INSERT INTO tasks(task_id, project_id, origin_connection_id, ref_kind, ref_id, status, lifecycle_tier, runner_kind, created_at, updated_at)
		VALUES ('t_slp','p','c','issue','slp','active','ACTIVE','slp',1,1)`)
	mustExec(t, db, `UPDATE tasks SET runner_kind='slp', title='same value is not a mutation' WHERE task_id='t_slp'`)
	expectFail(t, db, "flipping an slp task back", `UPDATE tasks SET runner_kind='pipeline' WHERE task_id='t_slp'`)

	// Single writer: one active write slot per task, read-only slots unconstrained.
	expectFail(t, db, "a second active write slot", `INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, read_only, lease_epoch, state, started_at) VALUES ('slot_w2','t_old1','host_b','eng',0,1,'active',3)`)
	mustExec(t, db, `INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, read_only, lease_epoch, snapshot_ref, state, started_at) VALUES ('slot_ro2','t_old1','host_b','rev',1,1,'abc','active',3)`)
	mustExec(t, db, `UPDATE seat_slots SET state='released', released_at=4 WHERE slot_id='slot_lead'`)
	mustExec(t, db, `INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, read_only, lease_epoch, state, started_at) VALUES ('slot_w2','t_old1','host_b','eng',0,1,'active',5)`)

	// Squad: one Lead seat per task, a Lead is a coordinator with no parent, a peer has a parent.
	mustExec(t, db, `INSERT INTO task_seats(seat_id, task_id, parent_seat_id, role, disposition, status, created_at, updated_at) VALUES ('seat_l','t_slp',NULL,'lead','coordinator','idle',1,1)`)
	expectFail(t, db, "a second Lead seat", `INSERT INTO task_seats(seat_id, task_id, parent_seat_id, role, disposition, status, created_at, updated_at) VALUES ('seat_l2','t_slp',NULL,'lead','coordinator','idle',1,1)`)
	expectFail(t, db, "a peer without a parent", `INSERT INTO task_seats(seat_id, task_id, parent_seat_id, role, disposition, status, created_at, updated_at) VALUES ('seat_p0','t_slp',NULL,'peer','engineer','idle',1,1)`)
	expectFail(t, db, "a Lead that is not a coordinator", `INSERT INTO task_seats(seat_id, task_id, parent_seat_id, role, disposition, status, created_at, updated_at) VALUES ('seat_l3','t_old2',NULL,'lead','engineer','idle',1,1)`)
	mustExec(t, db, `INSERT INTO task_seats(seat_id, task_id, parent_seat_id, role, disposition, status, created_at, updated_at) VALUES ('seat_e','t_slp','seat_l','peer','engineer','idle',1,1)`)

	// Turns: at most one live Lead turn per task and one live turn per seat.
	mustExec(t, db, `INSERT INTO seat_turns(turn_id, task_id, seat_id, role, lease_epoch, state, queued_at) VALUES ('turn_l1','t_slp','seat_l','lead',1,'queued',1)`)
	expectFail(t, db, "a second live Lead turn", `INSERT INTO seat_turns(turn_id, task_id, seat_id, role, lease_epoch, state, queued_at) VALUES ('turn_l2','t_slp','seat_l','lead',1,'queued',2)`)
	mustExec(t, db, `UPDATE seat_turns SET state='completed', ended_at=3, started_at=2, result_kind='lead_exit' WHERE turn_id='turn_l1'`)
	mustExec(t, db, `INSERT INTO seat_turns(turn_id, task_id, seat_id, role, lease_epoch, state, queued_at) VALUES ('turn_l2','t_slp','seat_l','lead',1,'queued',4)`)
	expectFail(t, db, "an ended turn without ended_at", `UPDATE seat_turns SET state='failed' WHERE turn_id='turn_l2'`)

	// Wake intents: at most one pending per task.
	mustExec(t, db, `INSERT INTO lead_wake_intents(intent_id, task_id, lease_epoch, reason, state, created_at) VALUES ('w1','t_slp',1,'handback','pending',1)`)
	expectFail(t, db, "a second pending wake", `INSERT INTO lead_wake_intents(intent_id, task_id, lease_epoch, reason, state, created_at) VALUES ('w2','t_slp',1,'handback','pending',2)`)
	mustExec(t, db, `UPDATE lead_wake_intents SET state='consumed', resolved_at=3 WHERE intent_id='w1'`)
	mustExec(t, db, `INSERT INTO lead_wake_intents(intent_id, task_id, lease_epoch, reason, state, created_at) VALUES ('w2','t_slp',1,'handback','pending',4)`)

	// Capabilities: hashed tokens only, positive epoch, bound to a turn.
	good := strings.Repeat("a", 64)
	expectFail(t, db, "a plaintext-length token", `INSERT INTO lead_capabilities(capability_id, token_hash, task_id, home_host_id, lease_epoch, lead_seat_id, turn_id, allowed_ops, issued_at) VALUES ('c1','short','t_slp','host_b',1,'seat_l','turn_l2','[]',1)`)
	expectFail(t, db, "epoch zero", `INSERT INTO lead_capabilities(capability_id, token_hash, task_id, home_host_id, lease_epoch, lead_seat_id, turn_id, allowed_ops, issued_at) VALUES ('c1',?,'t_slp','host_b',0,'seat_l','turn_l2','[]',1)`, good)
	expectFail(t, db, "no home host", `INSERT INTO lead_capabilities(capability_id, token_hash, task_id, home_host_id, lease_epoch, lead_seat_id, turn_id, allowed_ops, issued_at) VALUES ('c1',?,'t_slp','',1,'seat_l','turn_l2','[]',1)`, good)
	mustExec(t, db, `INSERT INTO lead_capabilities(capability_id, token_hash, task_id, home_host_id, lease_epoch, lead_seat_id, turn_id, allowed_ops, issued_at) VALUES ('c1',?,'t_slp','host_b',1,'seat_l','turn_l2','[]',1)`, good)
	expectFail(t, db, "a second capability for one turn", `INSERT INTO lead_capabilities(capability_id, token_hash, task_id, home_host_id, lease_epoch, lead_seat_id, turn_id, allowed_ops, issued_at) VALUES ('c2',?,'t_slp','host_b',1,'seat_l','turn_l2','[]',1)`, strings.Repeat("b", 64))

	// The migration is recorded once and is forward-only.
	if err := migrate(bg, db, ms); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&n); err != nil || n != 10 {
		t.Fatalf("%d migrations recorded (%v)", n, err)
	}
}
