package services_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/db"
	"github.com/kadragon/portfolio-manager/internal/db/sqlc"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/repositories"
	"github.com/kadragon/portfolio-manager/internal/services"
)

func newPortfolioContainer(t *testing.T) *container.Container {
	t.Helper()
	sqlDB, q, err := db.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return container.NewWithQueries(sqlDB, q)
}

func TestGetPortfolioSummaryWithDBPrices(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := context.Background()

	priceService := services.NewPriceService(c.StockPrices)
	ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, priceService, nil)

	summary, err := ps.GetPortfolioSummary(ctx, false, services.BenchmarkModeLumpSum)
	if err != nil {
		t.Fatalf("GetPortfolioSummary: %v", err)
	}
	if summary == nil {
		t.Fatal("summary is nil")
	}
}

func TestGetPortfolioSummaryWithData(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := context.Background()

	g, _ := c.Groups.Create(ctx, "성장주", 50.0)
	s, _ := c.Stocks.Create(ctx, "005930", g.ID)
	acc, _ := c.Accounts.Create(ctx, "내 계좌", numeric.FromInt(1000000))
	_, _ = c.Holdings.Create(ctx, acc.ID, s.ID, numeric.FromInt(10))

	// Seed price into DB (PriceService is DB-only).
	today, _ := datex.ParseDate("2026-06-01")
	p, _ := numeric.FromString("74000")
	_, _ = c.StockPrices.Save(ctx, "005930", today, p, "KRW", "삼성전자", sql.NullString{})

	priceService := services.NewPriceService(c.StockPrices)
	ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, priceService, nil)

	summary, err := ps.GetPortfolioSummary(ctx, false, services.BenchmarkModeLumpSum)
	if err != nil {
		t.Fatalf("GetPortfolioSummary with data: %v", err)
	}
	if summary == nil {
		t.Fatal("summary is nil")
	}
	if len(summary.Holdings) != 1 || summary.TotalStockValue.String() != "740000" {
		t.Errorf("holdings=%d stock value=%s, want 1 holding worth 740000", len(summary.Holdings), summary.TotalStockValue)
	}
}

func TestGetPortfolioSummaryBenchmarkReturns(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := context.Background()

	g, _ := c.Groups.Create(ctx, "성장주", 100.0)
	s, _ := c.Stocks.Create(ctx, "005930", g.ID)
	acc, _ := c.Accounts.Create(ctx, "내 계좌", numeric.Zero)
	_, _ = c.Holdings.Create(ctx, acc.ID, s.ID, numeric.FromInt(120))

	start := datex.New(2026, time.January, 1)
	today := datex.New(2026, time.June, 1)
	_, _ = c.Deposits.Create(ctx, numeric.FromInt(100), start, sql.NullString{})

	savePrice := func(ticker, price, currency, name, exchange string, d datex.Date) {
		t.Helper()
		p, _ := numeric.FromString(price)
		ex := sql.NullString{}
		if exchange != "" {
			ex = sql.NullString{String: exchange, Valid: true}
		}
		if _, err := c.StockPrices.Save(ctx, ticker, d, p, currency, name, ex); err != nil {
			t.Fatalf("save price %s %s: %v", ticker, d.ISO(), err)
		}
	}

	savePrice("005930", "1", "KRW", "삼성전자", "", today)
	savePrice("SPY", "100", "USD", "SPDR S&P 500 ETF", "AMEX", start)
	savePrice("SPY", "110", "USD", "SPDR S&P 500 ETF", "AMEX", today)
	savePrice("QQQ", "100", "USD", "Invesco QQQ Trust", "NASD", start)
	savePrice("QQQ", "130", "USD", "Invesco QQQ Trust", "NASD", today)
	savePrice("226490", "100", "KRW", "KODEX KOSPI", "", start)
	savePrice("226490", "90", "KRW", "KODEX KOSPI", "", today)

	priceService := services.NewPriceService(c.StockPrices).WithTodayProvider(func() time.Time { return today.Time })
	ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, priceService, nil)

	summary, err := ps.GetPortfolioSummary(ctx, true, services.BenchmarkModeLumpSum)
	if err != nil {
		t.Fatalf("GetPortfolioSummary: %v", err)
	}
	if len(summary.BenchmarkReturns) != 3 {
		t.Fatalf("BenchmarkReturns len = %d, want 3", len(summary.BenchmarkReturns))
	}
	if summary.BenchmarkAverageReturn == nil {
		t.Fatal("BenchmarkAverageReturn is nil")
	}
	if got, want := summary.BenchmarkAverageReturn.StringFixed(1), "10.0"; got != want {
		t.Errorf("BenchmarkAverageReturn = %s, want %s", got, want)
	}
	if summary.BenchmarkAverageDiff == nil {
		t.Fatal("BenchmarkAverageDiff is nil")
	}
	if got, want := summary.BenchmarkAverageDiff.StringFixed(1), "10.0"; got != want {
		t.Errorf("BenchmarkAverageDiff = %s, want %s", got, want)
	}
}

// When the portfolio return is nil (e.g. deposits net to zero) but a first
// deposit date exists, benchmark return rates are still shown — only the
// per-benchmark Difference column is omitted.
func TestGetPortfolioSummaryBenchmarkReturnsWithoutPortfolioReturn(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := context.Background()

	g, _ := c.Groups.Create(ctx, "성장주", 100.0)
	s, _ := c.Stocks.Create(ctx, "005930", g.ID)
	acc, _ := c.Accounts.Create(ctx, "내 계좌", numeric.Zero)
	_, _ = c.Holdings.Create(ctx, acc.ID, s.ID, numeric.FromInt(120))

	start := datex.New(2026, time.January, 1)
	today := datex.New(2026, time.June, 1)
	// Net-zero deposits: first-deposit date is set but totalInvested is 0, so the
	// portfolio return rate is nil.
	_, _ = c.Deposits.Create(ctx, numeric.FromInt(100), start, sql.NullString{})
	_, _ = c.Deposits.Create(ctx, numeric.FromInt(-100), datex.New(2026, time.March, 1), sql.NullString{})

	savePrice := func(ticker, price, currency, name, exchange string, d datex.Date) {
		t.Helper()
		p, _ := numeric.FromString(price)
		ex := sql.NullString{}
		if exchange != "" {
			ex = sql.NullString{String: exchange, Valid: true}
		}
		if _, err := c.StockPrices.Save(ctx, ticker, d, p, currency, name, ex); err != nil {
			t.Fatalf("save price %s %s: %v", ticker, d.ISO(), err)
		}
	}

	savePrice("005930", "1", "KRW", "삼성전자", "", today)
	savePrice("SPY", "100", "USD", "SPDR S&P 500 ETF", "AMEX", start)
	savePrice("SPY", "110", "USD", "SPDR S&P 500 ETF", "AMEX", today)
	savePrice("QQQ", "100", "USD", "Invesco QQQ Trust", "NASD", start)
	savePrice("QQQ", "130", "USD", "Invesco QQQ Trust", "NASD", today)
	savePrice("226490", "100", "KRW", "KODEX KOSPI", "", start)
	savePrice("226490", "90", "KRW", "KODEX KOSPI", "", today)

	priceService := services.NewPriceService(c.StockPrices).WithTodayProvider(func() time.Time { return today.Time })
	ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, priceService, nil)

	summary, err := ps.GetPortfolioSummary(ctx, true, services.BenchmarkModeLumpSum)
	if err != nil {
		t.Fatalf("GetPortfolioSummary: %v", err)
	}
	if summary.ReturnRate != nil {
		t.Fatalf("ReturnRate = %v, want nil (net-zero deposits)", summary.ReturnRate)
	}
	if len(summary.BenchmarkReturns) != 3 {
		t.Fatalf("BenchmarkReturns len = %d, want 3", len(summary.BenchmarkReturns))
	}
	for _, b := range summary.BenchmarkReturns {
		if b.ReturnRate == nil {
			t.Errorf("benchmark %s: ReturnRate is nil, want a rate", b.Ticker)
		}
		if b.Difference != nil {
			t.Errorf("benchmark %s: Difference = %v, want nil (no portfolio return)", b.Ticker, b.Difference)
		}
	}
	if summary.BenchmarkAvailableCount != 3 {
		t.Errorf("BenchmarkAvailableCount = %d, want 3", summary.BenchmarkAvailableCount)
	}
}

// BenchmarkAvailableCount reflects how many benchmarks have a usable return rate,
// so a partial-coverage average can be distinguished from full coverage.
func TestGetPortfolioSummaryBenchmarkAvailableCountPartial(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := context.Background()

	g, _ := c.Groups.Create(ctx, "성장주", 100.0)
	s, _ := c.Stocks.Create(ctx, "005930", g.ID)
	acc, _ := c.Accounts.Create(ctx, "내 계좌", numeric.Zero)
	_, _ = c.Holdings.Create(ctx, acc.ID, s.ID, numeric.FromInt(120))

	start := datex.New(2026, time.January, 1)
	today := datex.New(2026, time.June, 1)
	_, _ = c.Deposits.Create(ctx, numeric.FromInt(100), start, sql.NullString{})

	savePrice := func(ticker, price, currency, name, exchange string, d datex.Date) {
		t.Helper()
		p, _ := numeric.FromString(price)
		ex := sql.NullString{}
		if exchange != "" {
			ex = sql.NullString{String: exchange, Valid: true}
		}
		if _, err := c.StockPrices.Save(ctx, ticker, d, p, currency, name, ex); err != nil {
			t.Fatalf("save price %s %s: %v", ticker, d.ISO(), err)
		}
	}

	savePrice("005930", "1", "KRW", "삼성전자", "", today)
	// Only SPY has both start and current prices; QQQ and 226490 have none, so
	// their change-since-start is nil.
	savePrice("SPY", "100", "USD", "SPDR S&P 500 ETF", "AMEX", start)
	savePrice("SPY", "110", "USD", "SPDR S&P 500 ETF", "AMEX", today)

	priceService := services.NewPriceService(c.StockPrices).WithTodayProvider(func() time.Time { return today.Time })
	ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, priceService, nil)

	summary, err := ps.GetPortfolioSummary(ctx, true, services.BenchmarkModeLumpSum)
	if err != nil {
		t.Fatalf("GetPortfolioSummary: %v", err)
	}
	if len(summary.BenchmarkReturns) != 3 {
		t.Fatalf("BenchmarkReturns len = %d, want 3", len(summary.BenchmarkReturns))
	}
	if summary.BenchmarkAvailableCount != 1 {
		t.Errorf("BenchmarkAvailableCount = %d, want 1 (only SPY priced)", summary.BenchmarkAvailableCount)
	}
}

func TestGetPortfolioSummaryUSDStock(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := context.Background()

	g, _ := c.Groups.Create(ctx, "해외주", 50.0)
	exchange := "NASD"
	s, _ := c.Stocks.Create(ctx, "AAPL", g.ID)
	_, _ = c.Stocks.UpdateExchange(ctx, s.ID, exchange)
	s.Exchange = &exchange
	acc, _ := c.Accounts.Create(ctx, "해외계좌", numeric.Zero)
	_, _ = c.Holdings.Create(ctx, acc.ID, s.ID, numeric.FromInt(5))

	// Seed USD price into DB.
	today, _ := datex.ParseDate("2026-06-01")
	p, _ := numeric.FromString("195.89")
	_, _ = c.StockPrices.Save(ctx, "AAPL", today, p, "USD", "Apple Inc.", sql.NullString{String: "NASD", Valid: true})

	rate, _ := numeric.FromString("1300")
	exchangeRate := services.NewFixedExchangeRateService(rate)
	priceService := services.NewPriceService(c.StockPrices)
	ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, priceService, exchangeRate)

	summary, err := ps.GetPortfolioSummary(ctx, false, services.BenchmarkModeLumpSum)
	if err != nil {
		t.Fatalf("GetPortfolioSummary USD: %v", err)
	}
	if summary == nil {
		t.Fatal("summary is nil")
	}
}

type countingEximClient struct {
	calls int
	rate  float64
}

func (c *countingEximClient) FetchUSDRate(searchDate string) (float64, error) {
	c.calls++
	return c.rate, nil
}

func TestGetPortfolioSummaryKRWOnlyNoRateFetch(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := context.Background()

	g, _ := c.Groups.Create(ctx, "국내주", 100.0)
	s, _ := c.Stocks.Create(ctx, "005930", g.ID)
	acc, _ := c.Accounts.Create(ctx, "내 계좌", numeric.Zero)
	_, _ = c.Holdings.Create(ctx, acc.ID, s.ID, numeric.FromInt(10))

	today, _ := datex.ParseDate("2026-06-01")
	p, _ := numeric.FromString("74000")
	_, _ = c.StockPrices.Save(ctx, "005930", today, p, "KRW", "삼성전자", sql.NullString{})

	exim := &countingEximClient{rate: 1300}
	exchangeRate := services.NewEximExchangeRateService(exim)
	priceService := services.NewPriceService(c.StockPrices)
	ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, priceService, exchangeRate)

	if _, err := ps.GetPortfolioSummary(ctx, false, services.BenchmarkModeLumpSum); err != nil {
		t.Fatalf("GetPortfolioSummary KRW-only: %v", err)
	}
	if exim.calls != 0 {
		t.Errorf("KRW-only portfolio fetched USD rate %d time(s), want 0", exim.calls)
	}
}

func TestGetPortfolioSummaryUSDFetchesRate(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := context.Background()

	g, _ := c.Groups.Create(ctx, "해외주", 100.0)
	exchange := "NASD"
	acc, _ := c.Accounts.Create(ctx, "해외계좌", numeric.Zero)
	today, _ := datex.ParseDate("2026-06-01")

	// Two USD holdings: proves the rate is fetched once per portfolio (memoized),
	// not once per holding.
	for _, tk := range []struct {
		ticker, name, price string
	}{
		{"AAPL", "Apple Inc.", "195.89"},
		{"MSFT", "Microsoft Corp.", "430.50"},
	} {
		s, _ := c.Stocks.Create(ctx, tk.ticker, g.ID)
		_, _ = c.Stocks.UpdateExchange(ctx, s.ID, exchange)
		_, _ = c.Holdings.Create(ctx, acc.ID, s.ID, numeric.FromInt(5))
		p, _ := numeric.FromString(tk.price)
		_, _ = c.StockPrices.Save(ctx, tk.ticker, today, p, "USD", tk.name, sql.NullString{String: "NASD", Valid: true})
	}

	exim := &countingEximClient{rate: 1300}
	exchangeRate := services.NewEximExchangeRateService(exim)
	priceService := services.NewPriceService(c.StockPrices)
	ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, priceService, exchangeRate)

	summary, err := ps.GetPortfolioSummary(ctx, false, services.BenchmarkModeLumpSum)
	if err != nil {
		t.Fatalf("GetPortfolioSummary USD: %v", err)
	}
	if exim.calls != 1 {
		t.Errorf("USD portfolio fetched USD rate %d time(s) for 2 USD holdings, want exactly 1 (memoized)", exim.calls)
	}
	if summary.USDKRWRate == nil {
		t.Error("USDKRWRate is nil for USD portfolio, want populated")
	}
}

// Timing-matched mode replays each deposit at its own date, so a later deposit
// made after the benchmark already ran up earns only the remaining move — the
// whole point of the mode versus lump-sum.
func TestGetPortfolioSummaryTimingMatchedBenchmarks(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := context.Background()

	g, _ := c.Groups.Create(ctx, "성장주", 100.0)
	s, _ := c.Stocks.Create(ctx, "005930", g.ID)
	acc, _ := c.Accounts.Create(ctx, "내 계좌", numeric.Zero)
	_, _ = c.Holdings.Create(ctx, acc.ID, s.ID, numeric.FromInt(300))

	start := datex.New(2026, time.January, 1)
	mid := datex.New(2026, time.March, 1)
	today := datex.New(2026, time.June, 1)
	_, _ = c.Deposits.Create(ctx, numeric.FromInt(100), start, sql.NullString{})
	_, _ = c.Deposits.Create(ctx, numeric.FromInt(100), mid, sql.NullString{})

	savePrice := func(ticker, price string, d datex.Date) {
		t.Helper()
		p, _ := numeric.FromString(price)
		if _, err := c.StockPrices.Save(ctx, ticker, d, p, "KRW", ticker, sql.NullString{}); err != nil {
			t.Fatalf("save price %s %s: %v", ticker, d.ISO(), err)
		}
	}

	savePrice("005930", "1", today)
	// 100 at 100 → 1 unit; 100 at 200 → 0.5 unit; 1.5 units × 200 = 300 on 200 invested = +50%.
	savePrice("360750", "100", start)
	savePrice("360750", "200", mid)
	savePrice("360750", "200", today)
	// 100 at 100 → 1 unit; 100 at 100 → 1 unit; 2 units × 100 = 200 on 200 = 0%.
	savePrice("368590", "100", start)
	savePrice("368590", "100", mid)
	savePrice("368590", "100", today)
	savePrice("226490", "100", start)
	savePrice("226490", "50", mid)
	savePrice("226490", "50", today)

	priceService := services.NewPriceService(c.StockPrices).WithTodayProvider(func() time.Time { return today.Time })
	ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, priceService, nil)

	summary, err := ps.GetPortfolioSummary(ctx, false, services.BenchmarkModeTimingMatched)
	if err != nil {
		t.Fatalf("GetPortfolioSummary: %v", err)
	}
	if summary.BenchmarkMode != string(services.BenchmarkModeTimingMatched) {
		t.Errorf("BenchmarkMode = %q, want timing-matched", summary.BenchmarkMode)
	}
	want := map[string]string{"360750": "50.0", "368590": "0.0", "226490": "-25.0"}
	if len(summary.BenchmarkReturns) != len(want) {
		t.Fatalf("BenchmarkReturns len = %d, want %d", len(summary.BenchmarkReturns), len(want))
	}
	for _, b := range summary.BenchmarkReturns {
		exp, ok := want[b.Ticker]
		if !ok {
			t.Errorf("unexpected benchmark ticker %q", b.Ticker)
			continue
		}
		if b.ReturnRate == nil {
			t.Errorf("%s ReturnRate is nil", b.Ticker)
			continue
		}
		if got := b.ReturnRate.StringFixed(1); got != exp {
			t.Errorf("%s ReturnRate = %s, want %s", b.Ticker, got, exp)
		}
	}
	// Portfolio: 300 assets on 200 invested = +50%, so the diff vs 360750 is 0.
	if summary.ReturnRate == nil || summary.ReturnRate.StringFixed(1) != "50.0" {
		t.Fatalf("ReturnRate = %v, want 50.0", summary.ReturnRate)
	}
	for _, b := range summary.BenchmarkReturns {
		if b.Ticker == "360750" {
			if b.Difference == nil || b.Difference.StringFixed(1) != "0.0" {
				t.Errorf("360750 Difference = %v, want 0.0", b.Difference)
			}
		}
	}
}

// A deposit predating every cached close makes the whole simulation unusable:
// dropping that deposit would shrink the invested base and overstate the
// benchmark, so the benchmark reports nil instead.
func TestGetPortfolioSummaryTimingMatchedSkipsUnpriceableBenchmark(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := context.Background()

	g, _ := c.Groups.Create(ctx, "성장주", 100.0)
	s, _ := c.Stocks.Create(ctx, "005930", g.ID)
	acc, _ := c.Accounts.Create(ctx, "내 계좌", numeric.Zero)
	_, _ = c.Holdings.Create(ctx, acc.ID, s.ID, numeric.FromInt(300))

	early := datex.New(2020, time.January, 1)
	start := datex.New(2026, time.January, 1)
	today := datex.New(2026, time.June, 1)
	_, _ = c.Deposits.Create(ctx, numeric.FromInt(100), early, sql.NullString{})
	_, _ = c.Deposits.Create(ctx, numeric.FromInt(100), start, sql.NullString{})

	savePrice := func(ticker, price string, d datex.Date) {
		t.Helper()
		p, _ := numeric.FromString(price)
		if _, err := c.StockPrices.Save(ctx, ticker, d, p, "KRW", ticker, sql.NullString{}); err != nil {
			t.Fatalf("save price %s %s: %v", ticker, d.ISO(), err)
		}
	}

	savePrice("005930", "1", today)
	// Only 360750 reaches back before the 2020 deposit.
	savePrice("360750", "100", early)
	savePrice("360750", "100", start)
	savePrice("360750", "150", today)
	savePrice("368590", "100", start)
	savePrice("368590", "150", today)
	savePrice("226490", "100", start)
	savePrice("226490", "150", today)

	priceService := services.NewPriceService(c.StockPrices).WithTodayProvider(func() time.Time { return today.Time })
	ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, priceService, nil)

	summary, err := ps.GetPortfolioSummary(ctx, false, services.BenchmarkModeTimingMatched)
	if err != nil {
		t.Fatalf("GetPortfolioSummary: %v", err)
	}
	if summary.BenchmarkAvailableCount != 1 {
		t.Errorf("BenchmarkAvailableCount = %d, want 1 (only 360750 covers every deposit)", summary.BenchmarkAvailableCount)
	}
	for _, b := range summary.BenchmarkReturns {
		if b.Ticker == "360750" {
			if b.ReturnRate == nil || b.ReturnRate.StringFixed(1) != "50.0" {
				t.Errorf("360750 ReturnRate = %v, want 50.0", b.ReturnRate)
			}
			continue
		}
		if b.ReturnRate != nil {
			t.Errorf("%s ReturnRate = %v, want nil", b.Ticker, b.ReturnRate)
		}
	}
}

// The default path must keep reporting lump-sum numbers under a lump-sum label.
func TestGetPortfolioSummaryDefaultsToLumpSumMode(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := context.Background()

	priceService := services.NewPriceService(c.StockPrices)
	ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, priceService, nil)

	summary, err := ps.GetPortfolioSummary(ctx, false, services.BenchmarkModeLumpSum)
	if err != nil {
		t.Fatalf("GetPortfolioSummary: %v", err)
	}
	if summary.BenchmarkMode != string(services.BenchmarkModeLumpSum) {
		t.Errorf("BenchmarkMode = %q, want lump-sum", summary.BenchmarkMode)
	}
}

func TestGetPortfolioSummaryRejectsUnknownBenchmarkMode(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := context.Background()

	priceService := services.NewPriceService(c.StockPrices)
	ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, priceService, nil)

	if _, err := ps.GetPortfolioSummary(ctx, false, services.BenchmarkMode("dollar-cost")); err == nil {
		t.Fatal("expected error for unknown benchmark mode, got nil")
	}
}

// A withdrawal must sell benchmark units, not merely shrink the invested base:
// keeping the units while the denominator drops fabricates benchmark return out
// of a correction. 100 buys 1 unit at 100; -50 sells 0.25 unit at 200; the
// remaining 0.75 unit is worth 150 on 50 invested = +200%, not the +300% that
// an unsold-units simulation would report.
func TestGetPortfolioSummaryTimingMatchedSellsUnitsForNegativeDeposit(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := context.Background()

	g, _ := c.Groups.Create(ctx, "성장주", 100.0)
	s, _ := c.Stocks.Create(ctx, "005930", g.ID)
	acc, _ := c.Accounts.Create(ctx, "내 계좌", numeric.Zero)
	_, _ = c.Holdings.Create(ctx, acc.ID, s.ID, numeric.FromInt(100))

	start := datex.New(2026, time.January, 1)
	mid := datex.New(2026, time.March, 1)
	today := datex.New(2026, time.March, 20)
	_, _ = c.Deposits.Create(ctx, numeric.FromInt(100), start, sql.NullString{})
	_, _ = c.Deposits.Create(ctx, numeric.FromInt(-50), mid, sql.NullString{})

	savePrice := func(ticker, price string, d datex.Date) {
		t.Helper()
		p, _ := numeric.FromString(price)
		if _, err := c.StockPrices.Save(ctx, ticker, d, p, "KRW", ticker, sql.NullString{}); err != nil {
			t.Fatalf("save price %s %s: %v", ticker, d.ISO(), err)
		}
	}

	savePrice("005930", "1", today)
	for _, ticker := range []string{"360750", "368590", "226490"} {
		savePrice(ticker, "100", start)
		savePrice(ticker, "200", mid)
		savePrice(ticker, "200", today)
	}

	priceService := services.NewPriceService(c.StockPrices).WithTodayProvider(func() time.Time { return today.Time })
	ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, priceService, nil)

	summary, err := ps.GetPortfolioSummary(ctx, false, services.BenchmarkModeTimingMatched)
	if err != nil {
		t.Fatalf("GetPortfolioSummary: %v", err)
	}
	for _, b := range summary.BenchmarkReturns {
		if b.ReturnRate == nil {
			t.Fatalf("%s ReturnRate is nil", b.Ticker)
		}
		if got := b.ReturnRate.StringFixed(1); got != "200.0" {
			t.Errorf("%s ReturnRate = %s, want 200.0 (withdrawal sells units)", b.Ticker, got)
		}
	}
}

// Price history is sparse checkpoints, so an on-or-before lookup can resolve a
// deposit to a close from years earlier. Pricing the deposit off that close
// while labelling the result timing-matched is worse than reporting nothing.
func TestGetPortfolioSummaryTimingMatchedRejectsStaleDepositPrice(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := context.Background()

	g, _ := c.Groups.Create(ctx, "성장주", 100.0)
	s, _ := c.Stocks.Create(ctx, "005930", g.ID)
	acc, _ := c.Accounts.Create(ctx, "내 계좌", numeric.Zero)
	_, _ = c.Holdings.Create(ctx, acc.ID, s.ID, numeric.FromInt(100))

	old := datex.New(2021, time.January, 6)
	deposit := datex.New(2023, time.June, 1)
	today := datex.New(2026, time.June, 1)
	_, _ = c.Deposits.Create(ctx, numeric.FromInt(100), deposit, sql.NullString{})

	savePrice := func(ticker, price string, d datex.Date) {
		t.Helper()
		p, _ := numeric.FromString(price)
		if _, err := c.StockPrices.Save(ctx, ticker, d, p, "KRW", ticker, sql.NullString{}); err != nil {
			t.Fatalf("save price %s %s: %v", ticker, d.ISO(), err)
		}
	}

	savePrice("005930", "1", today)
	// A 2021 close and a current close, with the 2023 deposit falling in the hole
	// between them — exactly the shape `pm price-sync` leaves behind.
	for _, ticker := range []string{"360750", "368590", "226490"} {
		savePrice(ticker, "100", old)
		savePrice(ticker, "200", today)
	}

	priceService := services.NewPriceService(c.StockPrices).WithTodayProvider(func() time.Time { return today.Time })
	ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, priceService, nil)

	summary, err := ps.GetPortfolioSummary(ctx, false, services.BenchmarkModeTimingMatched)
	if err != nil {
		t.Fatalf("GetPortfolioSummary: %v", err)
	}
	if summary.BenchmarkAvailableCount != 0 {
		t.Errorf("BenchmarkAvailableCount = %d, want 0 (every deposit price is stale)", summary.BenchmarkAvailableCount)
	}
	for _, b := range summary.BenchmarkReturns {
		if b.ReturnRate != nil {
			t.Errorf("%s ReturnRate = %v, want nil (priced off a 2021 close)", b.Ticker, b.ReturnRate)
		}
	}
}

// Fail the single-row date lookup while allowing the deposit list query.
type failedDepositDateDB struct{ *sql.DB }

func (db failedDepositDateDB) QueryRowContext(ctx context.Context, _ string, _ ...any) *sql.Row {
	return db.DB.QueryRowContext(ctx, "SELECT * FROM missing_deposit_date")
}

func TestGetPortfolioSummaryReadErrors(t *testing.T) {
	for _, tc := range []struct{ read, ddl string }{
		{"list accounts", "ALTER TABLE accounts DROP COLUMN cash_balance_krw"},
		{"list deposits", "DROP TABLE deposits"},
		{"get first deposit date", ""},
	} {
		t.Run(tc.read, func(t *testing.T) {
			c := newPortfolioContainer(t)
			if tc.ddl != "" {
				if _, err := c.DB.ExecContext(t.Context(), tc.ddl); err != nil {
					t.Fatal(err)
				}
			} else {
				c.Deposits = repositories.NewDepositRepository(sqlc.New(failedDepositDateDB{c.DB}))
			}
			ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, services.NewPriceService(c.StockPrices), nil)
			summary, err := ps.GetPortfolioSummary(t.Context(), false, services.BenchmarkModeLumpSum)
			if summary != nil || err == nil || !strings.Contains(err.Error(), tc.read+":") {
				t.Fatalf("got summary=%v, err=%v, want no summary and %q error", summary != nil, err, tc.read)
			}
		})
	}
}

func TestPortfolioHoldingPriceRead(t *testing.T) {
	ctx := t.Context()
	c := newPortfolioContainer(t)
	group, err := c.Groups.Create(ctx, "Equities", 100)
	if err != nil {
		t.Fatal(err)
	}
	stock, err := c.Stocks.Create(ctx, "005930", group.ID)
	if err != nil {
		t.Fatal(err)
	}
	account, err := c.Accounts.Create(ctx, "Brokerage", numeric.Zero)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Holdings.Create(ctx, account.ID, stock.ID, numeric.FromInt(10)); err != nil {
		t.Fatal(err)
	}
	ps := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, services.NewPriceService(c.StockPrices), nil)
	summary, err := ps.GetPortfolioSummary(ctx, false, services.BenchmarkModeLumpSum)
	if err != nil || summary == nil || len(summary.Holdings) != 1 || !summary.TotalStockValue.IsZero() {
		t.Fatalf("missing price: got summary=%v err=%v, want one unpriced holding", summary, err)
	}

	if _, err := c.DB.ExecContext(ctx, "DROP TABLE stock_prices"); err != nil {
		t.Fatal(err)
	}
	summary, err = ps.GetPortfolioSummary(ctx, false, services.BenchmarkModeLumpSum)
	if summary != nil || err == nil || !strings.Contains(err.Error(), stock.Ticker) || !strings.Contains(err.Error(), "stock_prices") {
		t.Fatalf("failed price read: got summary=%v err=%v, want no summary and ticker with database error", summary != nil, err)
	}
}

func TestPortfolioAnnualizationKST(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newPortfolioContainer(t)
		ctx := context.Background()
		if _, err := c.Accounts.Create(ctx, "cash", numeric.FromInt(105)); err != nil {
			t.Fatal(err)
		}
		first := datex.FromTime(time.Now())
		if _, err := c.Deposits.Create(ctx, numeric.FromInt(100), first, sql.NullString{}); err != nil {
			t.Fatal(err)
		}
		summary := func() *numeric.Decimal {
			t.Helper()
			s, err := c.Portfolio.GetPortfolioSummary(ctx, false, services.BenchmarkModeLumpSum)
			if err != nil {
				t.Fatal(err)
			}
			if s.ReturnRate == nil || s.ReturnRate.String() != "5" {
				t.Fatalf("return = %v, want 5", s.ReturnRate)
			}
			return s.AnnualizedReturnRate
		}
		if got := summary(); got != nil {
			t.Fatalf("deposit day: annualized = %v, want nil", got)
		}
		// Advance the fake clock to KST midnight, then to UTC midnight on the same date.
		anniversary := first.AddDate(0, 0, 365)
		for _, hour := range []int{0, 9} {
			time.Sleep(time.Until(anniversary.Add(time.Duration(hour) * time.Hour)))
			if got := summary(); got == nil || got.String() != "5" {
				t.Errorf("%02d:00 KST: annualized = %v, want 5", hour, got)
			}
		}
	})
}

func TestPortfolioAnnualizationOverflow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newPortfolioContainer(t)
		ctx := context.Background()
		yesterday := datex.FromTime(time.Now().AddDate(0, 0, -1))
		if _, err := c.Deposits.Create(ctx, numeric.FromInt(100), yesterday, sql.NullString{}); err != nil {
			t.Fatal(err)
		}
		account, err := c.Accounts.Create(ctx, "cash", numeric.FromInt(1000))
		if err != nil {
			t.Fatal(err)
		}
		summary, err := c.Portfolio.GetPortfolioSummary(ctx, false, services.BenchmarkModeLumpSum)
		if err != nil {
			t.Fatal(err)
		}
		if summary.ReturnRate == nil || summary.ReturnRate.String() != "900" || summary.AnnualizedReturnRate != nil {
			t.Errorf("one-day tenfold gain: return = %v, annualized = %v, want 900 and nil", summary.ReturnRate, summary.AnnualizedReturnRate)
		}

		if _, err := c.Accounts.UpdateNameCash(ctx, account.ID, account.Name, numeric.FromInt(100)); err != nil {
			t.Fatal(err)
		}
		summary, err = c.Portfolio.GetPortfolioSummary(ctx, false, services.BenchmarkModeLumpSum)
		if err != nil {
			t.Fatal(err)
		}
		if summary.AnnualizedReturnRate == nil || !summary.AnnualizedReturnRate.IsZero() {
			t.Errorf("flat return: annualized = %v, want 0", summary.AnnualizedReturnRate)
		}
	})
}

func TestPortfolioExcludesFutureDepositsUntilKSTMidnight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newPortfolioContainer(t)
		ctx := t.Context()
		today := datex.FromTime(time.Now())
		tomorrow := datex.FromTime(today.AddDate(0, 0, 1))
		if _, err := c.Accounts.Create(ctx, "cash", numeric.FromInt(120)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Deposits.Create(ctx, numeric.FromInt(100), tomorrow, sql.NullString{}); err != nil {
			t.Fatal(err)
		}
		summary, err := c.Portfolio.GetPortfolioSummary(ctx, false, services.BenchmarkModeLumpSum)
		if err != nil {
			t.Fatal(err)
		}
		if !summary.TotalInvested.IsZero() || summary.FirstDepositDate != nil || summary.ReturnRate != nil {
			t.Errorf("future-only deposits: invested=%v first=%v return=%v", summary.TotalInvested, summary.FirstDepositDate, summary.ReturnRate)
		}
		yesterday := datex.FromTime(today.AddDate(0, 0, -1))
		if _, err := c.StockPrices.Save(ctx, "360750", yesterday, numeric.FromInt(5), "KRW", "", sql.NullString{}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Deposits.Create(ctx, numeric.FromInt(100), yesterday, sql.NullString{}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.StockPrices.Save(ctx, "360750", today, numeric.FromInt(10), "KRW", "", sql.NullString{}); err != nil {
			t.Fatal(err)
		}
		// Tomorrow's deposit must not be replayed against today's benchmark.
		for _, tc := range []struct {
			at                        time.Time
			invested, rate, benchmark string
		}{
			{tomorrow.Add(-time.Second), "100", "20", "100"},
			{tomorrow.Time, "200", "-40", "50"},
		} {
			time.Sleep(time.Until(tc.at))
			summary, err := c.Portfolio.GetPortfolioSummary(ctx, false, services.BenchmarkModeTimingMatched)
			if err != nil {
				t.Fatal(err)
			}
			if got := summary.BenchmarkReturns[0].ReturnRate; got == nil || got.String() != tc.benchmark {
				t.Errorf("at %v: benchmark=%v, want %s", tc.at, got, tc.benchmark)
			}
			if summary.TotalInvested.String() != tc.invested || summary.ReturnRate == nil || summary.ReturnRate.String() != tc.rate {
				t.Errorf("at %v: invested=%v return=%v", tc.at, summary.TotalInvested, summary.ReturnRate)
			}
		}
	})
}

func TestDashboardSkipsIncompatiblePriceCurrencies(t *testing.T) {
	ctx := t.Context()
	c := newPortfolioContainer(t)
	start, today := datex.New(2026, 5, 29), datex.New(2026, 6, 1)
	c.Prices.WithTodayProvider(func() time.Time { return today.Time })
	if _, err := c.Deposits.Create(ctx, numeric.FromInt(100), start, sql.NullString{}); err != nil {
		t.Fatal(err)
	}
	// pm price set can change the currency on one date without changing the series.
	for _, row := range []struct{ ticker, past, current string }{
		{"226490", "USD", "KRW"}, {"360750", "KRW", "USD"},
	} {
		if _, err := c.StockPrices.Save(ctx, row.ticker, start, numeric.FromInt(10), row.past, "", sql.NullString{}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.StockPrices.Save(ctx, row.ticker, today, numeric.FromInt(14000), row.current, "", sql.NullString{}); err != nil {
			t.Fatal(err)
		}
		if rate, ok := c.Prices.GetStockChangeRates(ctx, row.ticker, []string{"1d"})["1d"]; ok {
			t.Errorf("%s: change across currencies = %v", row.ticker, rate)
		}
	}
	for _, mode := range []services.BenchmarkMode{services.BenchmarkModeLumpSum, services.BenchmarkModeTimingMatched} {
		summary, err := c.Portfolio.GetPortfolioSummary(ctx, false, mode)
		if err != nil {
			t.Fatal(err)
		}
		if summary.BenchmarkAvailableCount != 0 {
			t.Errorf("%s: mixed currency benchmarks = %+v", mode, summary.BenchmarkReturns)
		}
	}
}
