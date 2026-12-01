package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

var bg = context.Background()

func TestOpenSetsWALPragmasAndSingleWriter(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "sub", "l.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if st.DB().Stats().MaxOpenConnections != 1 {
		t.Fatalf("MaxOpenConnections=%d, want 1", st.DB().Stats().MaxOpenConnections)
	}
	var mode string
	var timeout, fk int
	if err := st.DB().QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode=%q %v", mode, err)
	}
	if err := st.DB().QueryRow(`PRAGMA busy_timeout`).Scan(&timeout); err != nil || timeout != 5000 {
		t.Fatalf("busy_timeout=%d %v", timeout, err)
	}
	if err := st.DB().QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys=%d %v", fk, err)
	}
	if v, _ := st.SchemaVersion(bg); v != 10 {
		t.Fatalf("schema version %d", v)
	}
}

func TestMemoryStoreSurvivesIdleOnOneConnection(t *testing.T) {
	st, err := OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.PutPrincipal(bg, "p", "human", "P"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM principals`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("memory db lost its data: %d %v", n, err)
	}
	if err := st.PutPrincipal(bg, "q", "robot", ""); err == nil {
		t.Fatal("invalid principal kind must be rejected")
	}
	if err := st.PutGrant(bg, "p", "proj", "supreme"); err == nil {
		t.Fatal("invalid tier must be rejected")
	}
}

func TestMigrationsAreForwardOnlyAndIncremental(t *testing.T) {
	db, err := sql.Open("sqlite", "file::memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	m1 := migration{1, `CREATE TABLE t(a TEXT); INSERT INTO t VALUES ('kept');`}
	m2 := migration{2, `ALTER TABLE t ADD COLUMN b INTEGER NOT NULL DEFAULT 7;`}
	if err := migrate(bg, db, []migration{m1}); err != nil {
		t.Fatal(err)
	}
	// Re-running is a no-op; adding m2 applies only m2 and keeps data.
	if err := migrate(bg, db, []migration{m1}); err != nil {
		t.Fatal(err)
	}
	if err := migrate(bg, db, []migration{m1, m2}); err != nil {
		t.Fatal(err)
	}
	var a string
	var b int
	if err := db.QueryRow(`SELECT a, b FROM t`).Scan(&a, &b); err != nil || a != "kept" || b != 7 {
		t.Fatalf("%q %d %v", a, b, err)
	}
	// A database newer than the binary is refused, not downgraded.
	if err := migrate(bg, db, []migration{m1}); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("downgrade must be refused, got %v", err)
	}
	// A failing migration rolls back entirely and is not recorded.
	bad := migration{3, `CREATE TABLE ok_then_boom(x); INSERT INTO nope VALUES (1);`}
	if err := migrate(bg, db, []migration{m1, m2, bad}); err == nil {
		t.Fatal("bad migration must fail")
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='ok_then_boom'`).Scan(&b); err != nil || b != 0 {
		t.Fatal("failed migration was not rolled back")
	}
	var v int
	_ = db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&v)
	if v != 2 {
		t.Fatalf("version %d", v)
	}
}

func TestEmbeddedMigrationsContiguous(t *testing.T) {
	ms, err := loadMigrations()
	if err != nil || len(ms) == 0 {
		t.Fatal(ms, err)
	}
}

func TestEventsAreImmutable(t *testing.T) {
	st, _ := OpenMemory()
	defer st.Close()
	if _, err := st.DB().Exec(`INSERT INTO events(at, kind, summary, outcome) VALUES (1,'k','s','ok')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE events SET summary='tampered'`); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("update must be refused: %v", err)
	}
	if _, err := st.DB().Exec(`DELETE FROM events`); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("delete must be refused: %v", err)
	}
}

func TestPersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l.db")
	st, _ := Open(path)
	if err := st.PutPrincipal(bg, "p", "human", ""); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var n int
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM principals`).Scan(&n)
	if n != 1 {
		t.Fatal("data lost across reopen")
	}
}
