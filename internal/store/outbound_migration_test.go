package store

import (
	"database/sql"
	"strings"
	"testing"
)

func cols(t *testing.T, db *sql.DB, table string) map[string]bool {
	t.Helper()
	rs, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	m := map[string]bool{}
	for rs.Next() {
		var n string
		if err := rs.Scan(&n); err != nil {
			t.Fatal(err)
		}
		m[n] = true
	}
	return m
}

func wantCols(t *testing.T, db *sql.DB, table string, names ...string) {
	t.Helper()
	have := cols(t, db, table)
	for _, n := range names {
		if !have[n] {
			t.Fatalf("%s lacks column %s", table, n)
		}
	}
}

func wantAllOutboundColumns(t *testing.T, db *sql.DB) {
	wantCols(t, db, "connections", "target_channel_id", "target_thread_id", "rate_limit_rpm", "rate_burst", "cb_consecutive_failures", "cb_cooldown_sec", "circuit_state", "circuit_changed_at", "consecutive_failures")
	wantCols(t, db, "outbox", "attempt_count", "claimed_at", "claim_owner", "claim_expires_at", "next_attempt_at", "task_id", "terminal")
	wantCols(t, db, "tasks", "writeback_seq")
	wantCols(t, db, "ingress_denials", "connection_id", "source_event_id")
}

// 0002 applies cleanly on a fresh database and carries the documented defaults.
func TestOutboundMigrationFreshDatabase(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if v, _ := st.SchemaVersion(bg); v != 10 {
		t.Fatalf("version %d", v)
	}
	wantAllOutboundColumns(t, st.DB())
	db := st.DB()
	if _, err := db.Exec(`INSERT INTO connections(connection_id, connector_type, project_id, external_tenant_id, created_at) VALUES ('c','t','p','x',1)`); err != nil {
		t.Fatal(err)
	}
	var rpm, burst, cbf, cool, chg, cons int
	var state, tch, tth string
	if err := db.QueryRow(`SELECT rate_limit_rpm, rate_burst, cb_consecutive_failures, cb_cooldown_sec, circuit_state, circuit_changed_at, consecutive_failures, target_channel_id, target_thread_id FROM connections`).
		Scan(&rpm, &burst, &cbf, &cool, &state, &chg, &cons, &tch, &tth); err != nil {
		t.Fatal(err)
	}
	if rpm != 60 || burst != 10 || cbf != 5 || cool != 120 || state != "closed" || chg != 0 || cons != 0 || tch != "" || tth != "" {
		t.Fatalf("defaults: %d %d %d %d %s %d %d %q %q", rpm, burst, cbf, cool, state, chg, cons, tch, tth)
	}
	if _, err := db.Exec(`UPDATE connections SET circuit_state='ajar'`); err == nil {
		t.Fatal("circuit_state must be a closed set")
	}
	for _, s := range []string{"open", "half_open", "closed"} {
		if _, err := db.Exec(`UPDATE connections SET circuit_state=?`, s); err != nil {
			t.Fatal(s, err)
		}
	}
	// The identity trigger still guards identity columns only.
	if _, err := db.Exec(`UPDATE connections SET project_id='q'`); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("identity trigger lost: %v", err)
	}
	// The receipt unique index makes a repeated attempt a no-op.
	if _, err := db.Exec(`INSERT INTO outbox(delivery_key, connection_id, intent_type, delivery_role, payload, created_at) VALUES ('k','c','DecisionDelivery','primary','{}',1)`); err != nil {
		t.Fatal(err)
	}
	ins := `INSERT OR IGNORE INTO delivery_receipts(delivery_key, connection_id, status, attempted_at, recorded_at) VALUES ('k','c','delivered',5,6)`
	for i := 0; i < 3; i++ {
		if _, err := db.Exec(ins); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM delivery_receipts`).Scan(&n)
	if n != 1 {
		t.Fatalf("receipts=%d", n)
	}
	if _, err := db.Exec(`INSERT INTO delivery_receipts(delivery_key, connection_id, status, attempted_at, recorded_at) VALUES ('k','c','delivered',5,7)`); err == nil {
		t.Fatal("a plain duplicate insert must violate the unique index")
	}
}

// 0002 applies on a database that lived through 0001 with data, including
// duplicate receipts, and derives the new outbox state from it.
func TestOutboundMigrationFromVersion1WithExistingData(t *testing.T) {
	db, err := sql.Open("sqlite", "file::memory:?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	ms, err := loadMigrations()
	if err != nil || len(ms) < 2 {
		t.Fatal(err, len(ms))
	}
	if err := migrate(bg, db, ms[:1]); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := db.Exec(q, a...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`INSERT INTO connections(connection_id, connector_type, project_id, external_tenant_id, enabled, primary_decision_channel, created_at) VALUES ('conn','typeX','proj','tenant',1,1,1)`)
	exec(`INSERT INTO tasks(task_id, project_id, origin_connection_id, ref_kind, ref_id, status, lifecycle_tier, created_at, updated_at) VALUES ('task_1','proj','conn','issue','I-1','active','ACTIVE',1,1)`)
	exec(`INSERT INTO decisions(decision_id, task_id, project_id, escalation_kind, authority_tier, status, revision, created_at) VALUES ('dec_1','task_1','proj','needs_decision','routine','open',1,1)`)
	for _, k := range []string{"k_delivered", "k_permanent", "k_retry", "k_untouched"} {
		exec(`INSERT INTO outbox(delivery_key, connection_id, intent_type, delivery_role, decision_id, decision_revision, payload, created_at) VALUES (?,?,?,?,?,?,?,?)`, k, "conn", "DecisionDelivery", "primary", "dec_1", 1, "{}", 1)
	}
	rc := func(key, status string, attempted int64) {
		exec(`INSERT INTO delivery_receipts(delivery_key, connection_id, status, external_message_id, attempted_at, recorded_at) VALUES (?,?,?,?,?,?)`, key, "conn", status, "", attempted, attempted+1)
	}
	rc("k_delivered", "retryable_error", 10)
	rc("k_delivered", "delivered", 20)
	rc("k_delivered", "delivered", 20) // duplicate from a connector re-post under 0001
	rc("k_delivered", "delivered", 20) // and another
	rc("k_permanent", "permanent_error", 30)
	rc("k_retry", "retryable_error", 40)
	rc("k_retry", "retryable_error", 50)

	if err := migrate(bg, db, ms); err != nil {
		t.Fatalf("0002 on a populated 0001 database: %v", err)
	}
	var v int
	_ = db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v)
	if v != len(ms) || v != 10 {
		t.Fatalf("version %d", v)
	}
	wantAllOutboundColumns(t, db)

	count := func(q string, a ...any) int {
		t.Helper()
		var n int
		if err := db.QueryRow(q, a...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT COUNT(*) FROM delivery_receipts`); n != 5 {
		t.Fatalf("receipts after dedup = %d, want 5 (3 duplicates collapsed to 1)", n)
	}
	if n := count(`SELECT COUNT(*) FROM delivery_receipts WHERE delivery_key='k_delivered' AND status='delivered'`); n != 1 {
		t.Fatalf("delivered duplicates left: %d", n)
	}
	// Backfilled from the ledger.
	for _, tc := range []struct {
		key      string
		attempts int
		terminal int
	}{{"k_delivered", 2, 1}, {"k_permanent", 1, 1}, {"k_retry", 2, 0}, {"k_untouched", 0, 0}} {
		if got := count(`SELECT attempt_count FROM outbox WHERE delivery_key=?`, tc.key); got != tc.attempts {
			t.Errorf("%s attempt_count=%d want %d", tc.key, got, tc.attempts)
		}
		if got := count(`SELECT terminal FROM outbox WHERE delivery_key=?`, tc.key); got != tc.terminal {
			t.Errorf("%s terminal=%d want %d", tc.key, got, tc.terminal)
		}
		if got := count(`SELECT COUNT(*) FROM outbox WHERE delivery_key=? AND task_id='task_1' AND claimed_at IS NULL AND next_attempt_at=0`, tc.key); got != 1 {
			t.Errorf("%s task_id/claim state not backfilled", tc.key)
		}
	}
	// Existing rows keep their old behavior: M1 connection routing is unchanged.
	if n := count(`SELECT COUNT(*) FROM connections WHERE connection_id='conn' AND target_channel_id='' AND rate_limit_rpm=60 AND circuit_state='closed'`); n != 1 {
		t.Fatal("existing connection not defaulted")
	}
	if n := count(`SELECT writeback_seq FROM tasks WHERE task_id='task_1'`); n != 0 {
		t.Fatal("writeback_seq default")
	}
	// The index is live on migrated data too.
	if _, err := db.Exec(`INSERT INTO delivery_receipts(delivery_key, connection_id, status, attempted_at, recorded_at) VALUES ('k_delivered','conn','delivered',20,99)`); err == nil {
		t.Fatal("unique index missing after migration")
	}
	// Re-running is a no-op.
	if err := migrate(bg, db, ms); err != nil {
		t.Fatal(err)
	}
}
