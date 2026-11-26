package store

import (
	"strings"
	"testing"
)

func TestConfigMigrationFreshDatabase(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if v, _ := st.SchemaVersion(bg); v < 4 {
		t.Fatalf("version %d, want >= 4", v)
	}
	db := st.DB()
	wantCols(t, db, "config_state", "resource", "resource_key", "config_rev", "body", "updated_by", "updated_at")
	wantCols(t, db, "config_revisions", "resource", "resource_key", "config_rev", "body", "direction", "status", "principal_id", "reason", "created_at")
	wantCols(t, db, "config_pending", "resource", "resource_key", "config_rev", "body", "direction", "principal_id", "created_at")

	// configRev is independent per (resource, resource_key).
	mustExec(t, db, `INSERT INTO config_state(resource,resource_key,config_rev,body,updated_by,updated_at) VALUES ('routing','default',1,'{}','p',1)`)
	mustExec(t, db, `INSERT INTO config_state(resource,resource_key,config_rev,body,updated_by,updated_at) VALUES ('connections','c1',1,'{}','p',1)`)
	mustExec(t, db, `INSERT INTO config_state(resource,resource_key,config_rev,body,updated_by,updated_at) VALUES ('connections','c2',7,'{}','p',1)`)
	if _, err := db.Exec(`INSERT INTO config_state(resource,resource_key,config_rev,body,updated_by,updated_at) VALUES ('routing','default',2,'{}','p',1)`); err == nil {
		t.Fatal("one config_state row per (resource, resource_key)")
	}
}

func TestConfigMigrationConstraints(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db := st.DB()

	// closed resource set
	if _, err := db.Exec(`INSERT INTO config_state(resource,resource_key,config_rev,body,updated_by,updated_at) VALUES ('secrets','default',1,'{}','p',1)`); err == nil {
		t.Fatal("unknown resource must be refused")
	}
	// revisions start at 1 and keys are non-empty
	if _, err := db.Exec(`INSERT INTO config_state(resource,resource_key,config_rev,body,updated_by,updated_at) VALUES ('policy','default',0,'{}','p',1)`); err == nil {
		t.Fatal("config_rev 0 is the absent state, not a stored revision")
	}
	if _, err := db.Exec(`INSERT INTO config_state(resource,resource_key,config_rev,body,updated_by,updated_at) VALUES ('policy','',1,'{}','p',1)`); err == nil {
		t.Fatal("empty resource_key must be refused")
	}
	// closed direction / status sets
	rev := func(direction, status string, n int) error {
		_, err := db.Exec(`INSERT INTO config_revisions(resource,resource_key,config_rev,body,direction,status,principal_id,created_at) VALUES ('policy','default',?,'{}',?,?,'p',1)`, n, direction, status)
		return err
	}
	if err := rev("sideways", "effective", 1); err == nil {
		t.Fatal("unknown direction must be refused")
	}
	if err := rev("tighten", "applied", 1); err == nil {
		t.Fatal("unknown status must be refused")
	}
	if err := rev("tighten", "effective", 1); err != nil {
		t.Fatal(err)
	}
	if err := rev("tighten", "effective", 1); err == nil {
		t.Fatal("a revision number is recorded once per key")
	}
	if err := rev("loosen", "accepted_next_boundary", 2); err != nil {
		t.Fatal(err)
	}

	// pending: only lateral/loosen wait, and only for a recorded revision
	pend := func(direction string, n int) error {
		_, err := db.Exec(`INSERT INTO config_pending(resource,resource_key,config_rev,body,direction,principal_id,created_at) VALUES ('policy','default',?,'{}',?,'p',1)`, n, direction)
		return err
	}
	if err := pend("tighten", 2); err == nil {
		t.Fatal("a tighten is effective immediately and never pending")
	}
	if err := pend("loosen", 9); err == nil {
		t.Fatal("pending must reference a recorded revision")
	}
	if err := pend("loosen", 2); err != nil {
		t.Fatal(err)
	}
}

// 0004 is purely additive: it creates the config tables and touches nothing else.
func TestConfigMigrationIsAdditive(t *testing.T) {
	ms, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) < 4 || ms[3].version != 4 {
		t.Fatalf("migration 4 missing: %d migrations", len(ms))
	}
	for _, bad := range []string{"ALTER TABLE", "DROP ", "DELETE FROM", "UPDATE "} {
		if strings.Contains(strings.ToUpper(ms[3].sql), bad) {
			t.Fatalf("0004 must only create tables, found %q", bad)
		}
	}
}
