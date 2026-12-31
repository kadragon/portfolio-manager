package db

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

func TestOpenReadOnlyMissingPathDoesNotCreateDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "portfolio.db")
	if _, _, err := OpenReadOnly(path); err == nil {
		t.Fatal("OpenReadOnly missing path returned nil error")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing database stat error = %v, want os.ErrNotExist", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing database parent stat error = %v, want os.ErrNotExist", err)
	}
}

func TestOpenReadOnlyDoesNotApplySchemaOrAllowWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "portfolio.db")
	seed, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("seed open: %v", err)
	}
	seed.SetMaxOpenConns(1)
	if _, err := seed.ExecContext(context.Background(), `CREATE TABLE accounts (id TEXT PRIMARY KEY)`); err != nil {
		_ = seed.Close()
		t.Fatalf("seed schema: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed: %v", err)
	}

	readOnly, _, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer readOnly.Close()

	if _, err := readOnly.ExecContext(context.Background(), `CREATE TABLE should_not_exist (id TEXT)`); err == nil {
		t.Fatal("read-only database accepted a schema write")
	}
	if has, err := hasColumn(context.Background(), readOnly, "accounts", "account_type"); err != nil {
		t.Fatalf("check migrated column: %v", err)
	} else if has {
		t.Fatal("read-only database applied migration")
	}
}

// TestScanProductionFormats inserts rows using the exact literal forms found in
// the production database (hex32 UUID, integer-stored decimal, datetime with
// offset and microseconds) and verifies the custom types scan them.
func TestScanProductionFormats(t *testing.T) {
	sqlDB, _, err := OpenMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sqlDB.Close()
	ctx := context.Background()

	_, err = sqlDB.ExecContext(ctx,
		`INSERT INTO accounts (id, name, cash_balance, kis_account_no, kis_api_key_id, created_at, updated_at)
		 VALUES (?,?,?,?,?,?,?)`,
		"5aa9c13b1ac74c0dabe2a9ee715b0f84", "주식계좌", 968616, nil, nil,
		"2026-01-03 13:21:44.873677+00:00", "2026-01-03 13:21:44.873677+00:00",
	)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}

	var (
		id   uuidx.UUID
		name string
		cash numeric.Decimal
		kis  sql.NullString
		ca   ktime.Time
	)
	row := sqlDB.QueryRowContext(ctx,
		`SELECT id, name, cash_balance, kis_account_no, created_at FROM accounts WHERE id = ?`,
		"5aa9c13b1ac74c0dabe2a9ee715b0f84")
	if err := row.Scan(&id, &name, &cash, &kis, &ca); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if id.Hex() != "5aa9c13b1ac74c0dabe2a9ee715b0f84" {
		t.Errorf("id = %q", id.Hex())
	}
	if cash.String() != "968616" {
		t.Errorf("cash = %q, want 968616", cash.String())
	}
	if kis.Valid {
		t.Errorf("kis_account_no should be NULL, got %q", kis.String)
	}
	if ca.Year() != 2026 || ca.Nanosecond() != 873677000 {
		t.Errorf("created_at = %v", ca.Time)
	}
}

// TestDecimalValuerRoundTrip verifies fractional decimals survive a write via
// the Valuer and a read via the Scanner.
func TestDecimalValuerRoundTrip(t *testing.T) {
	sqlDB, _, err := OpenMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sqlDB.Close()
	ctx := context.Background()

	frac, err := numeric.FromString("12.677005")
	if err != nil {
		t.Fatalf("from string: %v", err)
	}
	now := ktime.Now()
	id := uuidx.New()
	_, err = sqlDB.ExecContext(ctx,
		`INSERT INTO accounts (id, name, cash_balance, created_at, updated_at) VALUES (?,?,?,?,?)`,
		id, "frac", frac, now, now,
	)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}

	var back numeric.Decimal
	if err := sqlDB.QueryRowContext(ctx, `SELECT cash_balance FROM accounts WHERE id = ?`, id).Scan(&back); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if back.String() != "12.677005" {
		t.Fatalf("round trip = %q, want 12.677005", back.String())
	}
}

// TestForeignKeysEnforced confirms the FK pragma is active.
func TestForeignKeysEnforced(t *testing.T) {
	sqlDB, _, err := OpenMemory()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sqlDB.Close()
	now := ktime.Now()
	// stocks.group_id references a non-existent group -> must fail.
	_, err = sqlDB.ExecContext(context.Background(),
		`INSERT INTO stocks (id, ticker, name, group_id, created_at, updated_at) VALUES (?,?,?,?,?,?)`,
		uuidx.New(), "005930", "", uuidx.New(), now, now,
	)
	if err == nil {
		t.Fatal("expected foreign key violation, got nil")
	}
}

// A deferred read transaction in WAL mode cannot upgrade its snapshot after a
// different writer commits, even with busy_timeout set.
func TestWriteTransactionReservesWriterBeforeReading(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "cash.db")
	first, _, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, _, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if _, err := second.ExecContext(ctx, "PRAGMA busy_timeout = 0"); err != nil {
		t.Fatal(err)
	}
	tx, err := first.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM deposits").Scan(&count); err != nil {
		t.Fatal(err)
	}
	const add = `INSERT INTO deposits(id,amount,deposit_date,created_at,updated_at) VALUES(?, 100, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`
	if _, err := second.ExecContext(ctx, add, uuidx.New(), "2026-01-01"); err == nil {
		t.Error("another writer committed between the transaction's read and write")
	}
	if _, err := tx.ExecContext(ctx, add, uuidx.New(), "2026-01-02"); err != nil {
		t.Fatalf("write after reading deposits: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := second.ExecContext(ctx, add, uuidx.New(), "2026-01-01"); err != nil {
		t.Fatalf("competing write after commit: %v", err)
	}
}

func TestOpenCurrentSchemaDuringWrite(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "current.db")
	first, _, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	writer, err := first.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.ExecContext(ctx, `INSERT INTO deposits(id, amount, deposit_date, created_at, updated_at)
		VALUES ('pending', 100, '2000-01-01', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	second, _, err := Open(path)
	if err != nil {
		t.Fatalf("open during write: %v", err)
	}
	defer second.Close()
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("open took %v while another writer held the WAL lock", elapsed)
	}
	var count int
	if err := second.QueryRowContext(ctx, "SELECT COUNT(*) FROM deposits").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("saw %d uncommitted deposits", count)
	}
}

func TestOpenWaitsForWriterWhenColumnMissing(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy.db")
	first, _, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if _, err := first.ExecContext(ctx, "ALTER TABLE accounts DROP COLUMN account_type"); err != nil {
		t.Fatal(err)
	}
	writer, err := first.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	// A deferred snapshot cannot upgrade while another writer is active.
	// Open must wait for the writer and retry the migration.
	released := make(chan error, 1)
	time.AfterFunc(100*time.Millisecond, func() { released <- writer.Rollback() })
	second, _, err := Open(path)
	releaseErr := <-released
	if err != nil {
		t.Fatalf("open with missing column: %v", err)
	}
	defer second.Close()
	if releaseErr != nil {
		t.Fatal(releaseErr)
	}
	if n := countCol(columnNames(t, second, "accounts"), "account_type"); n != 1 {
		t.Fatalf("account_type count = %d, want 1", n)
	}
}
