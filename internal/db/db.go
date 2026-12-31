// Package db opens and initializes the SQLite database, mirroring the behavior
// of services/database.py: WAL journal mode, foreign-key enforcement, the
// PORTFOLIO_DB_PATH override, and the default .data/portfolio.db location.
package db

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/kadragon/portfolio-manager/internal/db/sqlc"
)

//go:embed schema.sql
var schemaSQL string

// Schema returns the embedded DDL (used by tests and tooling).
func Schema() string { return schemaSQL }

// addedColumns are columns introduced by the Go layer after the original
// Peewee schema. On a fresh database schema.sql already creates them; on an
// existing production database the CREATE TABLE IF NOT EXISTS is a no-op, so
// migrate() appends them with ALTER TABLE. Always nullable (SQLite forbids
// ALTER ADD COLUMN NOT NULL without a default on a non-empty table).
var addedColumns = []struct{ table, column, columnType string }{
	{"stocks", "asset_class", "TEXT"},
	{"accounts", "account_type", "TEXT"},
	{"stocks", "security_group", "TEXT"},
	{"accounts", "toss_account_seq", "INTEGER"},
	{"accounts", "cash_balance_krw", "DECIMAL(10, 10)"},
	{"accounts", "cash_balance_usd", "DECIMAL(10, 10)"},
	{"order_executions", "order_type", "TEXT"},
	{"order_executions", "price", "DECIMAL(10, 10)"},
	{"order_executions", "account_id", "TEXT"},
	{"order_executions", "account_name", "TEXT"},
}

// Pin the connection so only migration can use BEGIN DEFERRED. Normal BeginTx
// calls still reserve the writer immediately via the DSN.
func migrate(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("db: migration connection: %w", err)
	}
	defer func() { _ = conn.Close() }()

	// A current schema needs only a read snapshot, even with another WAL writer.
	err = runMigration(ctx, conn, "BEGIN DEFERRED")
	if e, ok := errors.AsType[*sqlite.Error](err); ok && e.Code()&0xff == sqlite3.SQLITE_BUSY {
		// An actual schema change may fail to upgrade a stale snapshot. Wait
		// for the writer under busy_timeout, then recheck from a fresh snapshot.
		return runMigration(ctx, conn, "BEGIN IMMEDIATE")
	}
	return err
}

func runMigration(ctx context.Context, conn *sql.Conn, begin string) error {
	if _, err := conn.ExecContext(ctx, begin); err != nil {
		return fmt.Errorf("db: begin migration: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	if _, err := conn.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("db: create tables: %w", err)
	}
	for _, ac := range addedColumns {
		has, err := hasColumn(ctx, conn, ac.table, ac.column)
		if err != nil {
			return err
		}
		if has {
			continue
		}
		stmt := fmt.Sprintf("ALTER TABLE %q ADD COLUMN %q %s", ac.table, ac.column, ac.columnType)
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("db: add column %s.%s: %w", ac.table, ac.column, err)
		}
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("db: commit migration: %w", err)
	}
	committed = true
	return nil
}

// Match SQLite's ASCII case-insensitive identifier comparison.
func hasColumn(ctx context.Context, db sqlc.DBTX, table, column string) (bool, error) {
	var exists bool
	err := db.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM pragma_table_info(?) WHERE name = ? COLLATE NOCASE)",
		table, column,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("db: table_info(%s): %w", table, err)
	}
	return exists, nil
}

// DefaultPath resolves the database path the same way the Python app does:
// PORTFOLIO_DB_PATH if set, otherwise <projectRoot>/.data/portfolio.db.
func DefaultPath() (string, error) {
	if env := os.Getenv("PORTFOLIO_DB_PATH"); env != "" {
		return filepath.Abs(env)
	}
	root, err := projectRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, ".data", "portfolio.db"), nil
}

// projectRoot walks up from the working directory looking for go.mod.
func projectRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("db: cannot locate project root (go.mod); set PORTFOLIO_DB_PATH")
		}
		dir = parent
	}
}

// Reserve the writer at BeginTx so read-modify-write operations can wait
// under busy_timeout instead of failing to upgrade a stale WAL snapshot.
func dsn(path string) string {
	return "file:" + path + "?_txlock=immediate&_pragma=journal_mode(wal)&_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)"
}

func readOnlyDSN(path string) string {
	return "file:" + path + "?mode=ro&_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)"
}

// Open opens the database at path (or the default if empty), creates tables if
// needed, and returns the *sql.DB together with the sqlc Queries handle.
func Open(path string) (*sql.DB, *sqlc.Queries, error) {
	if path == "" {
		var err error
		path, err = DefaultPath()
		if err != nil {
			return nil, nil, err
		}
	}
	if path != ":memory:" {
		// path is operator-controlled config (PORTFOLIO_DB_PATH or the computed
		// project-local default), never untrusted request input.
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return nil, nil, fmt.Errorf("db: mkdir: %w", err)
		}
	}
	sqlDB, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, nil, fmt.Errorf("db: open: %w", err)
	}
	// SQLite with WAL tolerates one writer; a single connection avoids
	// "database is locked" under concurrent writes from the web layer.
	sqlDB.SetMaxOpenConns(1)
	if err := migrate(context.Background(), sqlDB); err != nil {
		_ = sqlDB.Close()
		return nil, nil, err
	}
	return sqlDB, sqlc.New(sqlDB), nil
}

// OpenReadOnly opens an existing database without creating tables or applying
// migrations. The initial ping forces SQLite to reject a missing path before
// the caller receives a handle.
func OpenReadOnly(path string) (*sql.DB, *sqlc.Queries, error) {
	if path == "" {
		var err error
		path, err = DefaultPath()
		if err != nil {
			return nil, nil, err
		}
	}
	sqlDB, err := sql.Open("sqlite", readOnlyDSN(path))
	if err != nil {
		return nil, nil, fmt.Errorf("db: open read-only: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := sqlDB.PingContext(context.Background()); err != nil {
		_ = sqlDB.Close()
		return nil, nil, fmt.Errorf("db: open read-only: %w", err)
	}
	return sqlDB, sqlc.New(sqlDB), nil
}

// OpenMemory opens a fresh in-memory database with the schema applied, for tests.
func OpenMemory() (*sql.DB, *sqlc.Queries, error) {
	sqlDB, err := sql.Open("sqlite", "file::memory:?_pragma=foreign_keys(1)&cache=shared")
	if err != nil {
		return nil, nil, err
	}
	sqlDB.SetMaxOpenConns(1)
	if err := migrate(context.Background(), sqlDB); err != nil {
		_ = sqlDB.Close()
		return nil, nil, err
	}
	return sqlDB, sqlc.New(sqlDB), nil
}
