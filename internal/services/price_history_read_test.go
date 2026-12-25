package services_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/db"
	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/repositories"
	"github.com/kadragon/portfolio-manager/internal/services"
)

func saveClose(t *testing.T, repo *repositories.StockPriceRepository, ticker string, d datex.Date, price int64) {
	t.Helper()
	if _, err := repo.Save(context.Background(), ticker, d, numeric.FromInt(price), "KRW", "", sql.NullString{}); err != nil {
		t.Fatalf("save %s %s: %v", ticker, d.ISO(), err)
	}
}

// benchmarkRates returns each benchmark's rate by ticker, "nil" when the benchmark is not priceable.
func benchmarkRates(t *testing.T, c *container.Container, today datex.Date, mode services.BenchmarkMode) map[string]string {
	t.Helper()
	prices := services.NewPriceService(c.StockPrices).WithTodayProvider(func() time.Time { return today.Time })
	svc := services.NewPortfolioService(c.Groups, c.Stocks, c.Holdings, c.Accounts, c.Deposits, prices, nil)
	summary, err := svc.GetPortfolioSummaryWithBenchmarkMode(context.Background(), false, mode)
	if err != nil {
		t.Fatalf("GetPortfolioSummaryWithBenchmarkMode: %v", err)
	}
	rates := map[string]string{}
	for _, b := range summary.BenchmarkReturns {
		rates[b.Ticker] = "nil"
		if b.ReturnRate != nil {
			rates[b.Ticker] = b.ReturnRate.StringFixed(1)
		}
	}
	return rates
}

// An intraday quote whose real close never arrived must not price the deposit in
// either benchmark mode (#243). It counts as absent: an earlier confirmed close
// near the date stands in, as it does for a market holiday, and without one the
// benchmark reports nothing.
func TestBenchmarksIgnoreProvisionalQuoteOnDepositDate(t *testing.T) {
	deposit := datex.New(2026, time.March, 4) // Wednesday
	today := datex.New(2026, time.June, 1)
	cases := []struct {
		name  string
		prior datex.Date // zero: no earlier close
		want  string
	}{
		{"no earlier close", datex.Date{}, "nil"},
		{"close of the session before", datex.New(2026, time.March, 3), "100.0"},
		{"only a close far before the deposit", datex.New(2025, time.March, 3), "nil"},
	}
	modes := []services.BenchmarkMode{services.BenchmarkModeTimingMatched, services.BenchmarkModeLumpSum}
	for _, tc := range cases {
		for _, mode := range modes {
			t.Run(tc.name+"/"+string(mode), func(t *testing.T) {
				sqlDB, q, err := db.OpenMemory()
				if err != nil {
					t.Fatalf("open memory: %v", err)
				}
				t.Cleanup(func() { _ = sqlDB.Close() })
				c := container.NewWithQueries(sqlDB, q)
				repo := c.StockPrices
				mustCreateDeposit(t, context.Background(), c.Deposits, deposit)
				const ticker = "226490" // in both benchmark sets
				seedQuote(t, sqlDB, repo, ticker, deposit)
				saveClose(t, repo, ticker, today, 100)
				if !tc.prior.Time.IsZero() {
					saveClose(t, repo, ticker, tc.prior, 50)
				}
				if got := benchmarkRates(t, c, today, mode)[ticker]; got != tc.want {
					t.Errorf("rate = %s, want %s", got, tc.want)
				}
			})
		}
	}
}

// Several syncs without a later close leave a run of provisional rows; the lookup
// passes all of them.
func TestChangeRateSkipsRunOfProvisionalQuotes(t *testing.T) {
	sqlDB, repo, _, _, _ := newSyncReposWithDB(t)
	today := datex.New(2026, time.June, 5) // Friday
	saveClose(t, repo, "005930", today, 100)
	seedQuote(t, sqlDB, repo, "005930", datex.New(2026, time.June, 4))
	seedQuote(t, sqlDB, repo, "005930", datex.New(2026, time.June, 3))
	saveClose(t, repo, "005930", datex.New(2026, time.June, 2), 80)

	svc := services.NewPriceService(repo).WithTodayProvider(func() time.Time { return today.Time })
	rate, ok := svc.GetStockChangeRates(context.Background(), "005930", []string{"1d"})["1d"]
	if !ok || rate.StringFixed(1) != "25.0" {
		t.Errorf("1d = %v (present %v), want 25.0 from the 06-02 close", rate, ok)
	}
}

// A close may stand in for a period's target date only as far back as price-sync
// itself walks (#244). Today is Friday 2026-06-05, so the 1d target is 06-04.
func TestChangeRateOmitsPeriodWhenCloseIsTooOld(t *testing.T) {
	today := datex.New(2026, time.June, 5)
	cases := []struct {
		name   string
		close  datex.Date
		period string
		want   bool
	}{
		{"one-month-old close as 1d", datex.New(2026, time.May, 5), "1d", false},
		{"one-month-old close as 1m", datex.New(2026, time.May, 5), "1m", true},
		{"14 days before the 1d target", datex.New(2026, time.May, 21), "1d", true},
		{"15 days before the 1d target", datex.New(2026, time.May, 20), "1d", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := newPriceRepo(t)
			saveClose(t, repo, "005930", today, 100)
			saveClose(t, repo, "005930", tc.close, 80)
			svc := services.NewPriceService(repo).WithTodayProvider(func() time.Time { return today.Time })
			if _, got := svc.GetStockChangeRates(context.Background(), "005930", []string{tc.period})[tc.period]; got != tc.want {
				t.Errorf("%s present = %v, want %v", tc.period, got, tc.want)
			}
		})
	}
}

// A price-sync at 01:00 KST on a Saturday saves Friday's still-moving US price under
// Saturday's date. Once Friday's close is stored, that close prices a weekend deposit
// and a period whose target is a Monday holiday (#247).
func TestWeekendIntradayQuoteDoesNotStandAsClose(t *testing.T) {
	ctx := context.Background()
	sqlDB, repo, _, _, _ := newSyncReposWithDB(t)
	friday := datex.New(2026, time.February, 13)
	saturday := datex.New(2026, time.February, 14)
	today := datex.New(2026, time.February, 17) // the 1d target, Monday 02-16, is Presidents' Day
	save := func(d datex.Date, price int64, savedAt time.Time) {
		t.Helper()
		if _, err := repo.Save(ctx, "SPY", d, numeric.FromInt(price), "USD", "", sql.NullString{}); err != nil {
			t.Fatalf("save %s: %v", d.ISO(), err)
		}
		if _, err := sqlDB.ExecContext(ctx, "UPDATE stock_prices SET updated_at = ? WHERE price_date = ?",
			ktime.New(savedAt), d); err != nil {
			t.Fatalf("backdate %s: %v", d.ISO(), err)
		}
	}
	save(friday, 80, today.Add(9*time.Hour))
	save(saturday, 50, saturday.Add(time.Hour))
	save(today, 100, today.Add(9*time.Hour))

	svc := services.NewPriceService(repo).WithTodayProvider(func() time.Time { return today.Add(10 * time.Hour) })
	if rate := svc.GetStockChangeSince(ctx, "SPY", saturday); rate == nil || rate.StringFixed(1) != "25.0" {
		t.Errorf("change since the Saturday deposit = %v, want 25.0 from Friday's close", rate)
	}
	if price, date := svc.GetPriceOnOrBefore(ctx, "SPY", saturday); price == nil || date.ISO() != friday.ISO() {
		t.Errorf("deposit priced on %s, want Friday %s", date.ISO(), friday.ISO())
	}
	if rate, ok := svc.GetStockChangeRates(ctx, "SPY", []string{"1d"})["1d"]; !ok || rate.StringFixed(1) != "25.0" {
		t.Errorf("1d = %v (present %v), want 25.0 from Friday's close", rate, ok)
	}
}

// A US quote saved between KST midnight and New York's close is dated one day after
// the session it belongs to. Once that session's close is stored it is the current
// price, whichever date the row carries (#249).
func TestCurrentPriceUsesCloseOfQuotedSession(t *testing.T) {
	friday := datex.New(2026, time.February, 13)
	saturday := datex.New(2026, time.February, 14)
	sunday := datex.New(2026, time.February, 15)
	tuesday := datex.New(2026, time.February, 17)
	wednesday := datex.New(2026, time.February, 18)
	thursday := datex.New(2026, time.February, 19)
	cases := []struct {
		name       string
		currency   string
		quoteDate  datex.Date
		quotedAt   time.Duration // after KST midnight of quoteDate
		closeDate  datex.Date    // zero: no close stored
		closeSaved time.Time
		today      datex.Date
		want       string
	}{
		{"Friday close backfilled, read on Sunday", "USD", saturday, time.Hour, friday, sunday.Add(9 * time.Hour), sunday, "80"},
		{"Friday close backfilled, read the same Saturday", "USD", saturday, time.Hour, friday, saturday.Add(9 * time.Hour), saturday, "80"},
		{"weekday session", "USD", wednesday, time.Hour, tuesday, wednesday.Add(9 * time.Hour), thursday, "80"},
		{"no close stored", "USD", saturday, time.Hour, datex.Date{}, time.Time{}, sunday, "50"},
		{"only an older session's close stored", "USD", wednesday, time.Hour, friday, wednesday.Add(9 * time.Hour), thursday, "50"},
		{"session row is intraday too", "USD", saturday, time.Hour, friday, saturday.Add(time.Hour), sunday, "50"},
		{"quote saved during its own date's session", "USD", wednesday, 23*time.Hour + 50*time.Minute, tuesday, wednesday.Add(9 * time.Hour), thursday, "50"},
		{"KRW quote saved after midnight", "KRW", wednesday, time.Hour, tuesday, wednesday.Add(9 * time.Hour), thursday, "50"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			sqlDB, repo, _, _, _ := newSyncReposWithDB(t)
			save := func(d datex.Date, price int64, savedAt time.Time) {
				t.Helper()
				if _, err := repo.Save(ctx, "SPY", d, numeric.FromInt(price), tc.currency, "", sql.NullString{}); err != nil {
					t.Fatalf("save %s: %v", d.ISO(), err)
				}
				if _, err := sqlDB.ExecContext(ctx, "UPDATE stock_prices SET updated_at = ? WHERE price_date = ?",
					ktime.New(savedAt), d); err != nil {
					t.Fatalf("backdate %s: %v", d.ISO(), err)
				}
			}
			save(tc.quoteDate, 50, tc.quoteDate.Add(tc.quotedAt))
			if !tc.closeDate.Time.IsZero() {
				save(tc.closeDate, 80, tc.closeSaved)
			}
			svc := services.NewPriceService(repo).WithTodayProvider(func() time.Time { return tc.today.Add(10 * time.Hour) })
			if price, _, _ := svc.GetStockPrice(ctx, "SPY"); price.String() != tc.want {
				t.Errorf("current price = %s, want %s", price, tc.want)
			}
			if tc.closeDate.ISO() == friday.ISO() && tc.want == "80" {
				if rate, ok := svc.GetStockChangeRates(ctx, "SPY", []string{"1d"})["1d"]; !ok || !rate.IsZero() {
					t.Errorf("1d = %v (present %v), want 0", rate, ok)
				}
			}
		})
	}
}

// A deposit made today is priced by the same rule as the current price, so its
// benchmark starts at 0% rather than at the gap between the quote and the close.
func TestBenchmarksPriceTodaysDepositAtQuotedSessionClose(t *testing.T) {
	ctx := context.Background()
	sqlDB, repo, _, _, _ := newSyncReposWithDB(t)
	today := datex.New(2026, time.February, 18) // Wednesday
	for _, row := range []struct {
		date    datex.Date
		price   int64
		savedAt time.Time
	}{
		{today, 50, today.Add(time.Hour)},
		{datex.New(2026, time.February, 17), 80, today.Add(9 * time.Hour)},
	} {
		if _, err := repo.Save(ctx, "SPY", row.date, numeric.FromInt(row.price), "USD", "", sql.NullString{}); err != nil {
			t.Fatalf("save %s: %v", row.date.ISO(), err)
		}
		if _, err := sqlDB.ExecContext(ctx, "UPDATE stock_prices SET updated_at = ? WHERE price_date = ?",
			ktime.New(row.savedAt), row.date); err != nil {
			t.Fatalf("backdate %s: %v", row.date.ISO(), err)
		}
	}
	svc := services.NewPriceService(repo).WithTodayProvider(func() time.Time { return today.Add(10 * time.Hour) })
	if rate := svc.GetStockChangeSince(ctx, "SPY", today); rate == nil || !rate.IsZero() {
		t.Errorf("change since today's deposit = %v, want 0", rate)
	}
	if price, _ := svc.GetPriceOnOrBefore(ctx, "SPY", today); price == nil || price.String() != "80" {
		t.Errorf("today's deposit priced at %v, want 80", price)
	}
}
