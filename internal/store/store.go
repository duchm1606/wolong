// Package store owns the durable SQLite ledger: a single-writer connection
// pool (SetMaxOpenConns(1)), WAL, and forward-only embedded migrations.
// Core opens the database exactly once; every ledger transition is one
// transaction on that one connection, so commit order is total.
package store

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	_ "modernc.org/sqlite"

	"github.com/duchoang/wolong/internal/contract"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Store wraps the single-connection ledger database.
type Store struct {
	db *sql.DB
}

// migration takes the database from version-1 to version.
type migration struct {
	version int
	sql     string
}

func loadMigrations() ([]migration, error) {
	ents, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range ents {
		name := e.Name()
		var v int
		if _, err := fmt.Sscanf(name, "%04d_", &v); err != nil {
			return nil, fmt.Errorf("store: bad migration name %q", name)
		}
		b, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: v, sql: string(b)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	for i, m := range out {
		if m.version != i+1 {
			return nil, fmt.Errorf("store: migrations must be contiguous from 1, got %d at index %d", m.version, i)
		}
	}
	return out, nil
}

// Open opens (creating if needed) the ledger at path with mode 0600.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	return open("file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
}

// OpenMemory opens a private in-memory ledger (tests).
func OpenMemory() (*Store, error) {
	return open("file::memory:?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
}

func open(dsn string) (*Store, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection: every transaction is serialized, so ledger commit order
	// is total and an in-memory database is never split across connections.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)
	ms, err := loadMigrations()
	if err != nil {
		db.Close()
		return nil, err
	}
	if err := migrate(context.Background(), db, ms); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// migrate applies every migration above the stored version, each in its own
// transaction. A database newer than this binary is refused (forward-only).
func migrate(ctx context.Context, db *sql.DB, ms []migration) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP)`); err != nil {
		return err
	}
	var cur int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&cur); err != nil {
		return err
	}
	if cur > len(ms) {
		return fmt.Errorf("store: database schema version %d is newer than this binary (%d)", cur, len(ms))
	}
	for _, m := range ms[cur:] {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			tx.Rollback()
			return fmt.Errorf("store: migration %d: %w", m.version, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version) VALUES (?)`, m.version); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// DB exposes the pool. Callers must not hold a transaction while issuing
// queries on the pool itself: there is one connection and that deadlocks.
func (s *Store) DB() *sql.DB { return s.db }

// SchemaVersion returns the applied schema version.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var v int
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&v)
	return v, err
}

// InTx runs fn in one transaction; commit on nil, rollback otherwise.
func (s *Store) InTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// PutPrincipal creates or updates a principal (administrative bootstrap; the
// guarded, audited paths live in Core).
func (s *Store) PutPrincipal(ctx context.Context, id string, kind contract.PrincipalKind, displayName string) error {
	if !kind.Valid() {
		return fmt.Errorf("store: invalid principal kind %q", kind)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO principals(principal_id, kind, display_name) VALUES (?,?,?)
		ON CONFLICT(principal_id) DO UPDATE SET kind=excluded.kind, display_name=excluded.display_name`, id, string(kind), displayName)
	return err
}

// PutGrant sets the tiers a principal may rule on within a project.
func (s *Store) PutGrant(ctx context.Context, principalID, projectID string, tiers ...contract.AuthorityTier) error {
	parts := make([]string, 0, len(tiers))
	for _, t := range tiers {
		if !t.Valid() {
			return fmt.Errorf("store: invalid tier %q", t)
		}
		parts = append(parts, string(t))
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO principal_grants(principal_id, project_id, tiers) VALUES (?,?,?)
		ON CONFLICT(principal_id, project_id) DO UPDATE SET tiers=excluded.tiers`, principalID, projectID, strings.Join(parts, ","))
	return err
}
