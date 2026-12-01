package store

import (
	"database/sql"
	"testing"
)

func wantAllLeaseColumns(t *testing.T, db *sql.DB) {
	t.Helper()
	wantCols(t, db, "hosts", "capabilities", "draining", "partitioned_at", "declared_dead_at", "declared_dead_by", "declared_dead_reason")
	wantCols(t, db, "tasks", "home_host_id", "stop_state", "stop_epoch", "frozen_from_status", "wait_deadline_at", "ever_started", "queued_at", "waiting_reason",
		"archive_grace_until", "archive_claimed_at", "archived_at", "purge_after", "checkpoint_ref", "wip_branch", "native_session_id")
	wantCols(t, db, "task_leases", "task_id", "lease_epoch", "host_id", "state", "granted_at", "ended_at", "ended_reason")
	wantCols(t, db, "seat_slots", "slot_id", "task_id", "host_id", "seat_id", "driver_id", "read_only", "lease_epoch", "snapshot_ref", "state", "started_at", "released_at")
	wantCols(t, db, "task_checkpoints", "checkpoint_id", "task_id", "lease_epoch", "wip_branch", "native_session_id", "workspace_path", "summary", "created_at")
	wantCols(t, db, "outbox", "lease_epoch")
}

// 0003 applies cleanly on a fresh database with its documented defaults and constraints.
func TestLeasesMigrationFreshDatabase(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if v, _ := st.SchemaVersion(bg); v != 10 {
		t.Fatalf("version %d", v)
	}
	db := st.DB()
	wantAllLeaseColumns(t, db)
	mustExec(t, db, `INSERT INTO hosts(host_id,label,status,last_heartbeat_at,harnesses,quota_limit) VALUES ('h','h','online',1,'[]',2)`)
	var caps string
	var draining int
	if err := db.QueryRow(`SELECT capabilities, draining FROM hosts WHERE host_id='h'`).Scan(&caps, &draining); err != nil || caps != "{}" || draining != 0 {
		t.Fatalf("host defaults %q %d %v", caps, draining, err)
	}
	mustExec(t, db, `INSERT INTO tasks(task_id, project_id, origin_connection_id, ref_kind, ref_id, status, lifecycle_tier, created_at, updated_at) VALUES ('t','p','c','issue','1','active','ACTIVE',1,1)`)
	var home, reason string
	var stop, queued sql.NullString
	var ever int
	if err := db.QueryRow(`SELECT home_host_id, stop_state, ever_started, queued_at, waiting_reason FROM tasks WHERE task_id='t'`).Scan(&home, &stop, &ever, &queued, &reason); err != nil {
		t.Fatal(err)
	}
	if home != "" || stop.Valid || ever != 0 || queued.Valid || reason != "" {
		t.Fatalf("task defaults %q %v %d %v %q", home, stop, ever, queued, reason)
	}
	// stop_state is a closed set that cannot say "killed"
	for _, bad := range []string{"killed", "stopped", ""} {
		if _, err := db.Exec(`UPDATE tasks SET stop_state=? WHERE task_id='t'`, bad); err == nil {
			t.Fatalf("stop_state %q must be refused", bad)
		}
	}
	for _, ok := range []string{"stop_requested", "host_confirmed_stopped", "lease_revoked_unconfirmed"} {
		mustExec(t, db, `UPDATE tasks SET stop_state=? WHERE task_id='t'`, ok)
	}
	mustExec(t, db, `INSERT INTO outbox(delivery_key, connection_id, intent_type, delivery_role, payload, created_at) VALUES ('k','c','DecisionDelivery','primary','{}',1)`)
	var le int
	if err := db.QueryRow(`SELECT lease_epoch FROM outbox WHERE delivery_key='k'`).Scan(&le); err != nil || le != 0 {
		t.Fatalf("outbox lease_epoch default %d %v", le, err)
	}
	// seat slot ceiling and the single-Lead index live in the schema
	mustExec(t, db, `INSERT INTO seat_slots(slot_id,task_id,host_id,seat_id,state,started_at) VALUES ('s1','t','h','lead','active',1)`)
	mustExec(t, db, `INSERT INTO seat_slots(slot_id,task_id,host_id,seat_id,read_only,snapshot_ref,state,started_at) VALUES ('s2','t','h','scout',1,'abc','active',1)`)
	if _, err := db.Exec(`INSERT INTO seat_slots(slot_id,task_id,host_id,seat_id,read_only,snapshot_ref,state,started_at) VALUES ('s3','t','h','scout2',1,'abc','active',1)`); err == nil {
		t.Fatal("quota 2 host accepted a third active slot")
	}
	mustExec(t, db, `UPDATE seat_slots SET state='released', released_at=2 WHERE slot_id='s2'`)
	mustExec(t, db, `INSERT INTO seat_slots(slot_id,task_id,host_id,seat_id,read_only,snapshot_ref,state,started_at) VALUES ('s3','t','h','scout2',1,'abc','active',1)`)
	mustExec(t, db, `UPDATE seat_slots SET state='released' WHERE slot_id='s3'`)
	if _, err := db.Exec(`INSERT INTO seat_slots(slot_id,task_id,host_id,seat_id,state,started_at) VALUES ('s4','t','h','lead','active',1)`); err == nil {
		t.Fatal("a second active Lead slot for one task must be refused")
	}
	if _, err := db.Exec(`INSERT INTO seat_slots(slot_id,task_id,host_id,seat_id,state,started_at) VALUES ('s5','t','nohost','x','active',1)`); err == nil {
		t.Fatal("a slot on an unknown host must be refused")
	}
	mustExec(t, db, `INSERT INTO task_leases(task_id,lease_epoch,host_id,state,granted_at) VALUES ('t',1,'h','active',1)`)
	if _, err := db.Exec(`INSERT INTO task_leases(task_id,lease_epoch,host_id,state,granted_at) VALUES ('t',1,'h2','active',1)`); err == nil {
		t.Fatal("one lease row per (task, epoch)")
	}
}

func mustExec(t *testing.T, db *sql.DB, q string, a ...any) {
	t.Helper()
	if _, err := db.Exec(q, a...); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}

// 0003 applies on a populated v2 database: write-authority tasks are homed on
// host_local, running ones keep a Lead slot and a lease row, others are untouched.
func TestLeasesMigrationFromVersion2WithExistingData(t *testing.T) {
	db, err := sql.Open("sqlite", "file::memory:?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	ms, err := loadMigrations()
	if err != nil || len(ms) < 3 {
		t.Fatal(err, len(ms))
	}
	if err := migrate(bg, db, ms[:2]); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `INSERT INTO hosts(host_id,label,status,last_heartbeat_at,harnesses,quota_limit,open_tasks_limit) VALUES ('host_local','local','online',1,'["claude-code"]',4,8)`)
	mustExec(t, db, `INSERT INTO connections(connection_id, connector_type, project_id, external_tenant_id, enabled, primary_decision_channel, created_at) VALUES ('conn','typeX','proj','tenant',1,1,1)`)
	task := func(id, status, tier string, wa, epoch int) {
		mustExec(t, db, `INSERT INTO tasks(task_id, project_id, origin_connection_id, ref_kind, ref_id, status, lifecycle_tier, write_authority, lease_epoch, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,5,7)`,
			id, "proj", "conn", "issue", id, status, tier, wa, epoch)
	}
	task("t_active_w", "active", "ACTIVE", 1, 1)
	task("t_parked_w", "parked_needs_decision", "PARKED", 1, 3)
	task("t_active_ro", "active", "ACTIVE", 0, 0)
	task("t_parked_ro", "parked_needs_decision", "PARKED", 0, 0)
	mustExec(t, db, `INSERT INTO outbox(delivery_key, connection_id, intent_type, delivery_role, payload, created_at) VALUES ('old','conn','ExternalWriteback','writeback','{}',1)`)

	if err := migrate(bg, db, ms); err != nil {
		t.Fatalf("0003 on a populated v2 database: %v", err)
	}
	var v int
	_ = db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v)
	if v != len(ms) || v != 10 {
		t.Fatalf("version %d", v)
	}
	wantAllLeaseColumns(t, db)

	count := func(q string, a ...any) int {
		t.Helper()
		var n int
		if err := db.QueryRow(q, a...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	home := func(id string) string {
		var h string
		if err := db.QueryRow(`SELECT home_host_id FROM tasks WHERE task_id=?`, id).Scan(&h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	if home("t_active_w") != "host_local" || home("t_parked_w") != "host_local" || home("t_active_ro") != "" || home("t_parked_ro") != "" {
		t.Fatal("home_host_id backfill must cover exactly the write-authority tasks")
	}
	if count(`SELECT COUNT(*) FROM tasks WHERE stop_state IS NOT NULL OR queued_at IS NOT NULL OR archive_grace_until IS NOT NULL`) != 0 {
		t.Fatal("no task may start with stop/queue/archive state")
	}
	if count(`SELECT ever_started FROM tasks WHERE task_id='t_active_w'`) != 1 || count(`SELECT ever_started FROM tasks WHERE task_id='t_parked_w'`) != 0 {
		t.Fatal("ever_started backfill: a running task has started")
	}
	// leases: one per write-authority task, at its epoch
	if count(`SELECT COUNT(*) FROM task_leases WHERE state='active' AND host_id='host_local'`) != 2 ||
		count(`SELECT COUNT(*) FROM task_leases WHERE task_id='t_parked_w' AND lease_epoch=3`) != 1 {
		t.Fatal("lease backfill")
	}
	// the running write task keeps its compute accounted; nothing else does
	if count(`SELECT COUNT(*) FROM seat_slots WHERE state='active' AND host_id='host_local' AND seat_id='lead'`) != 1 ||
		count(`SELECT COUNT(*) FROM seat_slots WHERE task_id='t_active_w' AND lease_epoch=1`) != 1 {
		t.Fatal("slot backfill")
	}
	if count(`SELECT lease_epoch FROM outbox WHERE delivery_key='old'`) != 0 {
		t.Fatal("pre-existing outbox rows are unfenced")
	}
	// the migrated ledger enforces the quota from here on: 1 of 4 used
	for i := 0; i < 3; i++ {
		mustExec(t, db, `INSERT INTO seat_slots(slot_id,task_id,host_id,seat_id,read_only,snapshot_ref,state,started_at) VALUES (?,'t_active_ro','host_local',?,1,'abc','active',1)`, "n"+string(rune('a'+i)), "s"+string(rune('a'+i)))
	}
	if _, err := db.Exec(`INSERT INTO seat_slots(slot_id,task_id,host_id,seat_id,state,started_at) VALUES ('over','t_active_ro','host_local','x','active',1)`); err == nil {
		t.Fatal("quota must hold after migration")
	}
}

// Without a host_local row the slot backfill is skipped (no dangling host) but the rest still applies.
func TestLeasesMigrationFromVersion2WithoutLocalHost(t *testing.T) {
	db, err := sql.Open("sqlite", "file::memory:?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	ms, _ := loadMigrations()
	if err := migrate(bg, db, ms[:2]); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `INSERT INTO tasks(task_id, project_id, origin_connection_id, ref_kind, ref_id, status, lifecycle_tier, write_authority, lease_epoch, created_at, updated_at) VALUES ('t','p','c','issue','1','active','ACTIVE',1,1,1,1)`)
	if err := migrate(bg, db, ms); err != nil {
		t.Fatalf("0003: %v", err)
	}
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM seat_slots`).Scan(&n)
	var home string
	_ = db.QueryRow(`SELECT home_host_id FROM tasks`).Scan(&home)
	if n != 0 || home != "host_local" {
		t.Fatalf("slots=%d home=%q", n, home)
	}
}

// A v2 ledger can hold more running write tasks than host_local's quota. The
// slot backfill must not exceed the hard ceiling: the oldest quota_limit tasks
// (ties by task_id) keep their Lead slot, the rest are quarantined in the queue.
func TestLeasesMigrationFromVersion2RespectsHostQuota(t *testing.T) {
	db, err := sql.Open("sqlite", "file::memory:?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	ms, _ := loadMigrations()
	if err := migrate(bg, db, ms[:2]); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `INSERT INTO hosts(host_id,label,status,last_heartbeat_at,harnesses,quota_limit,open_tasks_limit) VALUES ('host_local','local','online',1,'[]',4,8)`)
	mustExec(t, db, `INSERT INTO connections(connection_id, connector_type, project_id, external_tenant_id, enabled, primary_decision_channel, created_at) VALUES ('conn','typeX','proj','tenant',1,1,1)`)
	// created_at, task_id order: a(1) b(2) c(2) d(3) | e(4) f(5)
	for _, r := range []struct {
		id string
		at int
	}{{"t_f", 5}, {"t_c", 2}, {"t_a", 1}, {"t_e", 4}, {"t_d", 3}, {"t_b", 2}} {
		mustExec(t, db, `INSERT INTO tasks(task_id, project_id, origin_connection_id, ref_kind, ref_id, status, lifecycle_tier, write_authority, lease_epoch, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
			r.id, "proj", "conn", "issue", r.id, "active", "ACTIVE", 1, 1, r.at, 9)
	}
	if err := migrate(bg, db, ms); err != nil {
		t.Fatalf("0003 on an over-quota v2 database: %v", err)
	}
	count := func(q string, a ...any) int {
		t.Helper()
		var n int
		if err := db.QueryRow(q, a...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT COUNT(*) FROM seat_slots WHERE host_id='host_local' AND state='active'`); n != 4 {
		t.Fatalf("active slots = %d, want exactly the quota (4)", n)
	}
	for _, id := range []string{"t_a", "t_b", "t_c", "t_d"} {
		if count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND state='active'`, id) != 1 ||
			count(`SELECT COUNT(*) FROM tasks WHERE task_id=? AND status='active' AND lifecycle_tier='ACTIVE' AND queued_at IS NULL`, id) != 1 {
			t.Fatalf("%s must keep its slot and stay active", id)
		}
	}
	for id, created := range map[string]int{"t_e": 4, "t_f": 5} {
		if count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=?`, id) != 0 {
			t.Fatalf("%s is over the quota and must hold no slot", id)
		}
		if count(`SELECT COUNT(*) FROM tasks WHERE task_id=? AND status='parked_waiting' AND lifecycle_tier='PARKED' AND waiting_reason='host_quota_exhausted' AND ever_started=1 AND queued_at=? AND home_host_id='host_local'`, id, created) != 1 {
			t.Fatalf("%s must be quarantined into the queue", id)
		}
	}
}
