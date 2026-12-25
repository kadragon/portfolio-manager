package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"testing"
	"time"

	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/services"
)

func TestPriceListRequiresTicker(t *testing.T) {
	ctx := context.Background()
	c := newStockContainer(t)

	if err := runPrice(ctx, c, []string{"list"}); err == nil {
		t.Fatal("expected error when -ticker is omitted")
	}
}

func TestPriceListReturnsCachedRows(t *testing.T) {
	ctx := context.Background()
	c := newStockContainer(t)

	for _, ds := range []string{"2026-01-10", "2026-01-15", "2026-01-20"} {
		d, _ := datex.ParseDate(ds)
		p, _ := numeric.FromString("100")
		if _, err := c.StockPrices.Save(ctx, "005930", d, p, "KRW", "삼성전자", sql.NullString{}); err != nil {
			t.Fatalf("seed price %s: %v", ds, err)
		}
	}

	if err := runPrice(ctx, c, []string{"list", "-ticker", "005930", "-limit", "2"}); err != nil {
		t.Fatalf("price list: %v", err)
	}

	from, _ := datex.ParseDate("1900-01-01")
	to, _ := datex.ParseDate("2026-12-31")
	got, err := c.StockPrices.ListByTickerRange(ctx, "005930", from, to, 2)
	if err != nil {
		t.Fatalf("list by range: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected limit=2 to cap result, got %d rows", len(got))
	}
	if got[0].PriceDate.Format("2006-01-02") != "2026-01-20" {
		t.Errorf("row 0 date = %v, want newest-first 2026-01-20", got[0].PriceDate)
	}
}

func TestPriceSetCreatesAndUpdatesCachedRow(t *testing.T) {
	ctx := context.Background()
	c := newStockContainer(t)

	if err := runPrice(ctx, c, []string{
		"set", "-ticker", "aapl", "-date", "2026-01-20", "-price", "100",
		"-currency", "USD", "-name", "Apple Inc.", "-exchange", "NASD",
	}); err != nil {
		t.Fatalf("price set create: %v", err)
	}
	d, _ := datex.ParseDate("2026-01-20")
	got, err := c.StockPrices.GetByTickerAndDate(ctx, "AAPL", d)
	if err != nil || got == nil {
		t.Fatalf("get created price: got=%v err=%v", got, err)
	}
	if got.Price.String() != "100" || got.Currency != "USD" || got.Name != "Apple Inc." {
		t.Fatalf("unexpected created price: %+v", got)
	}

	if err := runPrice(ctx, c, []string{
		"set", "-ticker", "AAPL", "-date", "2026-01-20", "-price", "105",
	}); err != nil {
		t.Fatalf("price set update: %v", err)
	}
	got, err = c.StockPrices.GetByTickerAndDate(ctx, "AAPL", d)
	if err != nil || got == nil {
		t.Fatalf("get updated price: got=%v err=%v", got, err)
	}
	if got.Price.String() != "105" || got.Currency != "USD" || got.Name != "Apple Inc." {
		t.Fatalf("existing metadata not preserved: %+v", got)
	}
}

func TestPriceSetRejectsUnsupportedCurrencyOnUpdate(t *testing.T) {
	ctx := context.Background()
	c := newStockContainer(t)
	d, _ := datex.ParseDate("2026-01-20")
	p, _ := numeric.FromString("100")
	if _, err := c.StockPrices.Save(ctx, "AAPL", d, p, "USD", "Apple Inc.", sql.NullString{}); err != nil {
		t.Fatalf("seed price: %v", err)
	}

	if err := runPrice(ctx, c, []string{
		"set", "-ticker", "AAPL", "-date", "2026-01-20", "-price", "105", "-currency", "",
	}); err == nil {
		t.Fatal("expected error when -currency is empty")
	}
	if err := runPrice(ctx, c, []string{
		"set", "-ticker", "AAPL", "-date", "2026-01-20", "-price", "105", "-currency", "EUR",
	}); err == nil {
		t.Fatal("expected error for unsupported currency")
	}

	got, err := c.StockPrices.GetByTickerAndDate(ctx, "AAPL", d)
	if err != nil || got == nil {
		t.Fatalf("get price: got=%v err=%v", got, err)
	}
	if got.Currency != "USD" {
		t.Fatalf("currency was corrupted by rejected update: %+v", got)
	}
}

func TestPriceSetNewRowRequiresMetadata(t *testing.T) {
	ctx := context.Background()
	c := newStockContainer(t)
	if err := runPrice(ctx, c, []string{
		"set", "-ticker", "AAPL", "-date", "2026-01-20", "-price", "100",
	}); err == nil {
		t.Fatal("expected new cached price to require currency and name")
	}
}

func TestPriceSetUpdatesExistingRowWithEmptyName(t *testing.T) {
	ctx := context.Background()
	c := newStockContainer(t)
	d, _ := datex.ParseDate("2026-01-20")
	p, _ := numeric.FromString("100")
	if _, err := c.StockPrices.Save(ctx, "AAPL", d, p, "USD", "", sql.NullString{}); err != nil {
		t.Fatalf("seed price: %v", err)
	}
	if err := runPrice(ctx, c, []string{
		"set", "-ticker", "AAPL", "-date", "2026-01-20", "-price", "105",
	}); err != nil {
		t.Fatalf("update existing empty-name row: %v", err)
	}
}

func TestPriceDelete(t *testing.T) {
	ctx := context.Background()
	c := newStockContainer(t)
	d, _ := datex.ParseDate("2026-01-20")
	p, _ := numeric.FromString("100")
	if _, err := c.StockPrices.Save(ctx, "AAPL", d, p, "USD", "Apple Inc.", sql.NullString{}); err != nil {
		t.Fatalf("seed price: %v", err)
	}
	if err := runPrice(ctx, c, []string{"delete", "-ticker", "AAPL", "-date", "2026-01-20"}); err != nil {
		t.Fatalf("price delete: %v", err)
	}
	got, err := c.StockPrices.GetByTickerAndDate(ctx, "AAPL", d)
	if err != nil {
		t.Fatalf("get deleted price: %v", err)
	}
	if got != nil {
		t.Fatalf("expected deleted price, got %+v", got)
	}
	if err := runPrice(ctx, c, []string{"delete", "-ticker", "AAPL", "-date", "2026-01-20"}); err == nil {
		t.Fatal("expected error for missing cached price")
	}
}

func TestPriceListUnknownVerb(t *testing.T) {
	ctx := context.Background()
	c := newStockContainer(t)

	if err := runPrice(ctx, c, []string{"frobnicate"}); err == nil {
		t.Fatal("expected error for unknown verb")
	}
}

func TestPriceListRejectsFromAfterTo(t *testing.T) {
	ctx := context.Background()
	c := newStockContainer(t)

	err := runPrice(ctx, c, []string{"list", "-ticker", "005930", "-from", "2026-02-01", "-to", "2026-01-01"})
	if err == nil {
		t.Fatal("expected error when -from is after -to")
	}
}

// captureStdout returns what fn prints. The output must fit the pipe buffer.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer func() { _ = reader.Close() }()
	stdout := os.Stdout
	os.Stdout = writer
	defer func() { os.Stdout = stdout }()
	fn()
	_ = writer.Close()
	out, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	return string(out)
}

// closedDayClient lists sessions on 2025-12-31 and 2026-01-02 only.
type closedDayClient struct{ services.PriceClient }

func (closedDayClient) GetHistoricalRange(string, datex.Date, datex.Date, string) ([]services.HistoricalPricePoint, error) {
	return []services.HistoricalPricePoint{
		{Date: datex.New(2025, 12, 31), Price: 10},
		{Date: datex.New(2026, 1, 2), Price: 10},
	}, nil
}

func TestPriceRepairDeletesOnlyWithConfirm(t *testing.T) {
	ctx := context.Background()
	c := newStockContainer(t)
	c.PriceSync = services.NewPriceSyncService(closedDayClient{}, c.StockPrices, c.Stocks, c.Deposits)
	holiday := datex.New(2026, 1, 1)
	p, _ := numeric.FromString("100")
	if _, err := c.StockPrices.Save(ctx, "AAPL", holiday, p, "USD", "Apple Inc.", sql.NullString{}); err != nil {
		t.Fatalf("seed price: %v", err)
	}

	// A second ticker's response has to confirm the closure.
	if _, err := c.StockPrices.Save(ctx, "SPY", datex.New(2026, 1, 2), p, "USD", "SPY", sql.NullString{}); err != nil {
		t.Fatalf("seed second ticker: %v", err)
	}

	type output struct {
		Status   string
		Approval string
		Corrupt  []services.SuspectClose
	}
	repair := func(wantErr bool, args ...string) output {
		t.Helper()
		printed := captureStdout(t, func() {
			if err := runPrice(ctx, c, append([]string{"repair"}, args...)); (err != nil) != wantErr {
				t.Fatalf("price repair %v: err = %v, want error %v", args, err, wantErr)
			}
		})
		var got output
		if err := json.Unmarshal([]byte(printed), &got); err != nil {
			t.Fatalf("decode %q: %v", printed, err)
		}
		return got
	}
	check := func(got output, status string, deleted bool) {
		t.Helper()
		if got.Status != status || len(got.Corrupt) != 1 {
			t.Fatalf("output = %+v, want status %s with one row", got, status)
		}
		row := got.Corrupt[0]
		if row.Ticker != "AAPL" || row.Date != "2026-01-01" || row.Price != "100" || row.Reason == "" || row.Deleted != deleted {
			t.Errorf("row = %+v, want AAPL 2026-01-01 at 100, deleted %v", row, deleted)
		}
		stored, err := c.StockPrices.GetByTickerAndDate(ctx, "AAPL", holiday)
		if err != nil {
			t.Fatalf("get price: %v", err)
		}
		if (stored == nil) != deleted {
			t.Errorf("row stored = %v, want deleted %v", stored != nil, deleted)
		}
	}

	dry := repair(false)
	check(dry, "dry_run", false)
	check(repair(true, "-confirm", "wrong"), "failed", false)
	check(repair(false, "-confirm", dry.Approval), "repaired", true)
}

func TestPriceRepairRejectsBadInvocation(t *testing.T) {
	ctx := context.Background()
	c := newStockContainer(t)
	if err := runPrice(ctx, c, []string{"repair"}); err == nil {
		t.Error("expected error when KIS is not configured")
	}
	if err := runPrice(ctx, c, []string{"repair", "confirm"}); err == nil {
		t.Error("expected error for a stray argument")
	}
}

// A future date would keep the typed price current until it passes (#251).
func TestPriceSetRejectsFutureDate(t *testing.T) {
	ctx := context.Background()
	c := newStockContainer(t)
	today := datex.FromTime(ktime.NowKST())
	tomorrow := datex.FromTime(today.AddDate(0, 0, 1))
	set := func(d datex.Date) error {
		return runPrice(ctx, c, []string{
			"set", "-ticker", "VOO", "-date", d.ISO(), "-price", "1", "-currency", "USD", "-name", "VOO",
		})
	}

	if err := set(tomorrow); err == nil {
		t.Error("expected error for a date after today")
	}
	stored, err := c.StockPrices.GetByTickerAndDate(ctx, "VOO", tomorrow)
	if err != nil {
		t.Fatalf("get price: %v", err)
	}
	if stored != nil {
		t.Errorf("rejected price was stored: %+v", stored)
	}
	if err := set(today); err != nil {
		t.Errorf("price set for today: %v", err)
	}
}

// A Korean close entered the same evening is stored as confirmed, one entered while
// the session is open is not (#254).
func TestPriceSetConfirmsCloseAfterSession(t *testing.T) {
	t.Cleanup(func() { nowKST = ktime.NowKST })
	ctx := context.Background()
	c := newStockContainer(t)
	tuesday := datex.New(2026, 12, 15)
	for _, tc := range []struct{ entered, savedAt string }{
		{"2026-12-15 11:00", "2026-12-15 11:00"},
		{"2026-12-15 18:00", "2026-12-16 02:30"}, // midnight plus the 2h30m since the close
	} {
		entered, err := time.ParseInLocation("2006-01-02 15:04", tc.entered, ktime.KST)
		if err != nil {
			t.Fatal(err)
		}
		nowKST = func() time.Time { return entered }
		if err := runPrice(ctx, c, []string{
			"set", "-ticker", "005930", "-date", tuesday.ISO(), "-price", "100", "-currency", "KRW", "-name", "삼성전자",
		}); err != nil {
			t.Fatalf("price set: %v", err)
		}
		sp, err := c.StockPrices.GetByTickerAndDate(ctx, "005930", tuesday)
		if err != nil || sp == nil {
			t.Fatalf("get price: %v, %v", sp, err)
		}
		if got := sp.UpdatedAt.In(ktime.KST).Format("2006-01-02 15:04"); got != tc.savedAt {
			t.Errorf("entered %s: updated_at = %s, want %s", tc.entered, got, tc.savedAt)
		}
	}
}
