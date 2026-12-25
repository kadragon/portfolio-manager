package services_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/repositories"
	"github.com/kadragon/portfolio-manager/internal/services"
)

// quotePrice is what the seeded same-day quotes hold; trackingClient answers 50
// for every real close.
const quotePrice = 77

// seedQuote stores a row for d the way a price-sync at 13:52 KST on d leaves it.
func seedQuote(t *testing.T, sqlDB *sql.DB, repo *repositories.StockPriceRepository, ticker string, d datex.Date) {
	t.Helper()
	ctx := context.Background()
	if _, err := repo.Save(ctx, ticker, d, numeric.FromInt(quotePrice), "KRW", "", sql.NullString{}); err != nil {
		t.Fatalf("seed %s %s: %v", ticker, d.ISO(), err)
	}
	savedAt := ktime.New(d.Time.Add(13*time.Hour + 52*time.Minute))
	if _, err := sqlDB.ExecContext(ctx,
		"UPDATE stock_prices SET created_at = ?, updated_at = ? WHERE ticker = ? AND price_date = ?",
		savedAt, savedAt, ticker, d); err != nil {
		t.Fatalf("backdate %s %s: %v", ticker, d.ISO(), err)
	}
}

// confirmHistoricalRows stamps every row before today as saved well after its
// session. A run between midnight and the US close leaves yesterday's row
// provisional by design, which would make call counts depend on the wall clock.
func confirmHistoricalRows(t *testing.T, sqlDB *sql.DB) {
	t.Helper()
	now := ktime.NowKST()
	if _, err := sqlDB.ExecContext(context.Background(),
		"UPDATE stock_prices SET updated_at = ? WHERE price_date < ?",
		ktime.New(now.AddDate(0, 0, 2)), datex.FromTime(now)); err != nil {
		t.Fatalf("confirm rows: %v", err)
	}
}

func wantPrice(t *testing.T, repo *repositories.StockPriceRepository, ticker string, d datex.Date, want int64) {
	t.Helper()
	sp, err := repo.GetByTickerAndDate(context.Background(), ticker, d)
	if err != nil {
		t.Fatalf("get %s %s: %v", ticker, d.ISO(), err)
	}
	if sp == nil {
		t.Errorf("%s has no row for %s, want %d", ticker, d.ISO(), want)
		return
	}
	if !sp.Price.Equal(numeric.FromInt(want).Decimal) {
		t.Errorf("%s on %s = %s, want %d", ticker, d.ISO(), sp.Price, want)
	}
}

func TestIsProvisionalQuote(t *testing.T) {
	at := func(day, hour, minute int) time.Time {
		return time.Date(2026, time.December, day, hour, minute, 0, 0, ktime.KST)
	}
	wed := datex.New(2026, time.December, 16)
	sat := datex.New(2026, time.December, 19)
	sun := datex.New(2026, time.December, 20)
	later := at(28, 12, 0)

	cases := []struct {
		name     string
		currency string
		date     datex.Date
		updated  time.Time
		now      time.Time
		want     bool
	}{
		{"quote saved the same day", "USD", wed, at(16, 13, 52), later, true},
		{"same day in a legacy UTC timestamp", "USD", wed, at(16, 13, 52).UTC(), later, true},
		{"UTC date still the price date, KST morning after", "USD", wed, at(17, 8, 30).UTC(), later, false},
		{"next day while the US session is open", "USD", wed, at(17, 1, 0), later, true},
		{"next morning after the US close", "USD", wed, at(17, 9, 0), later, false},
		{"weeks later", "USD", wed, at(27, 9, 0), later, false},
		{"today's own row", "USD", wed, at(16, 13, 52), at(16, 15, 0), false},
		{"Saturday row saved while Friday's US session is open", "USD", sat, at(19, 1, 0), later, true},
		{"Saturday row saved after Friday's US close", "USD", sat, at(19, 7, 0), later, false},
		{"Sunday row saved just after midnight", "USD", sun, at(20, 0, 30), later, false},
		{"KRW Saturday row saved after midnight", "KRW", sat, at(19, 1, 0), later, false},
		{"KRW quote saved the same day", "KRW", wed, at(16, 13, 52), later, true},
		{"KRW close fetched after midnight", "KRW", wed, at(17, 1, 0), later, false},
		{"unknown currency after midnight", "", wed, at(17, 1, 0), later, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp := &models.StockPrice{Currency: tc.currency, PriceDate: tc.date, UpdatedAt: ktime.New(tc.updated)}
			if got := services.IsProvisionalQuoteForTest(sp, tc.now); got != tc.want {
				t.Errorf("isProvisionalQuote = %v, want %v", got, tc.want)
			}
		})
	}
}

// A price-sync during market hours leaves an intraday price under that date; when
// the date becomes a checkpoint or a deposit date, the real close replaces it (#231).
func TestProvisionalQuoteReplacedByRealClose(t *testing.T) {
	client := &trackingClient{}
	sqlDB, repo, stocks, _, deposits := newSyncReposWithDB(t)
	svc := services.NewPriceSyncService(client, repo, stocks, deposits)
	ctx := context.Background()
	deposit := datex.New(2025, time.July, 8)
	mustCreateDeposit(t, ctx, deposits, deposit)

	dates := []datex.Date{deposit}
	for _, d := range services.CheckpointDatesForTest() {
		dates = append(dates, d)
	}
	tickers := []string{"SPY", "226490"}
	for _, ticker := range tickers {
		for _, d := range dates {
			seedQuote(t, sqlDB, repo, ticker, d)
		}
	}
	mustSyncOnce(t, ctx, svc)

	for _, ticker := range tickers {
		for _, d := range dates {
			wantPrice(t, repo, ticker, d, 50)
		}
		wantPrice(t, repo, ticker, datex.FromTime(ktime.NowKST()), 100)
	}
}

func TestConfirmedCloseFetchedOnlyOnce(t *testing.T) {
	client := &trackingClient{}
	sqlDB, repo, stocks, _, deposits := newSyncReposWithDB(t)
	svc := services.NewPriceSyncService(client, repo, stocks, deposits)
	target := services.CheckpointDatesForTest()["1m"]
	tickers := []string{"SPY", "226490"}
	for _, ticker := range tickers {
		seedQuote(t, sqlDB, repo, ticker, target)
	}
	mustSyncOnce(t, context.Background(), svc)
	mustSyncOnce(t, context.Background(), svc)

	for _, ticker := range tickers {
		if got := client.histKeyCountFor(ticker, target); got != 1 {
			t.Errorf("%s close for %s fetched %d times over two syncs, want 1", ticker, target.ISO(), got)
		}
	}
}

func TestProvisionalQuoteKeptWithoutRealClose(t *testing.T) {
	target := services.CheckpointDatesForTest()["6m"]
	prior := services.PrevBizDayForTest(target)
	dates := map[string]bool{target.ISO(): true}
	cases := []struct {
		name       string
		client     *trackingClient
		priorCalls int
	}{
		{"fetch failure", &trackingClient{histErrDates: dates}, 0},
		{"market holiday", &trackingClient{histEmptyDates: dates}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sqlDB, repo, stocks, _, deposits := newSyncReposWithDB(t)
			svc := services.NewPriceSyncService(tc.client, repo, stocks, deposits)
			tickers := []string{"SPY", "226490"}
			for _, ticker := range tickers {
				seedQuote(t, sqlDB, repo, ticker, target)
			}
			mustSyncOnce(t, context.Background(), svc)

			for _, ticker := range tickers {
				if got := tc.client.histKeyCountFor(ticker, target); got != 1 {
					t.Errorf("%s: %d calls for %s, want 1", ticker, got, target.ISO())
				}
				if got := tc.client.histKeyCountFor(ticker, prior); got != tc.priorCalls {
					t.Errorf("%s: %d calls for the session before, want %d", ticker, got, tc.priorCalls)
				}
				wantPrice(t, repo, ticker, target, quotePrice)
			}
		})
	}
}

func TestDepositPrefetchReplacesProvisionalQuotes(t *testing.T) {
	sqlDB, repo, stocks, _, deposits := newSyncReposWithDB(t)
	ctx := context.Background()
	client := newClusteredDepositClient()
	for _, d := range clusteredDepositDates() {
		mustCreateDeposit(t, ctx, deposits, d)
		for _, ticker := range timingMatchedTickers {
			seedQuote(t, sqlDB, repo, ticker, d)
		}
	}
	mustSyncOnce(t, ctx, services.NewPriceSyncService(client, repo, stocks, deposits))

	for _, ticker := range timingMatchedTickers {
		if got := client.rangeCallCount(ticker); got != 2 {
			t.Errorf("%s: %d range calls, want 2 (one per window)", ticker, got)
		}
		for _, d := range clusteredDepositDates() {
			if got := client.histKeyCountFor(ticker, d); got != 0 {
				t.Errorf("%s: %d single-date calls for %s, want 0", ticker, got, d.ISO())
			}
			wantPrice(t, repo, ticker, d, 50)
		}
	}
}

func TestBackfillReplacesProvisionalQuoteButNotToday(t *testing.T) {
	past := datex.New(2026, time.June, 1)
	today := datex.FromTime(ktime.NowKST())
	for _, ticker := range []string{"SPY", "005930"} {
		t.Run(ticker, func(t *testing.T) {
			sqlDB, repo, stocks, _, deposits := newSyncReposWithDB(t)
			client := &trackingClient{rangeByTicker: map[string][]services.HistoricalPricePoint{
				ticker: {{Date: past, Price: 50}, {Date: today, Price: 50}},
			}}
			seedQuote(t, sqlDB, repo, ticker, past)
			seedQuote(t, sqlDB, repo, ticker, today)
			svc := services.NewPriceSyncService(client, repo, stocks, deposits)

			for _, d := range []datex.Date{past, today} {
				if _, err := svc.BackfillRange(context.Background(), ticker, d, d); err != nil {
					t.Fatalf("backfill %s: %v", d.ISO(), err)
				}
			}
			wantPrice(t, repo, ticker, past, 50)
			wantPrice(t, repo, ticker, today, quotePrice)
		})
	}
}

// Deposit on a Monday holiday, price-sync run on the Sunday before: the Sunday
// quote is not Monday's close, so Monday is asked for and the walk-back stores the
// last session's close.
func TestWeekendQuoteDoesNotCoverMondayDeposit(t *testing.T) {
	sqlDB, repo, stocks, _, deposits := newSyncReposWithDB(t)
	ctx := context.Background()
	holiday := datex.New(2025, time.October, 6)
	mustCreateDeposit(t, ctx, deposits, holiday)
	client := &trackingClient{histEmptyDates: map[string]bool{holiday.ISO(): true}}
	for _, ticker := range []string{"SPY", "226490"} {
		seedQuote(t, sqlDB, repo, ticker, datex.New(2025, time.October, 5))
	}
	mustSyncOnce(t, ctx, services.NewPriceSyncService(client, repo, stocks, deposits))

	for _, ticker := range []string{"SPY", "226490"} {
		if got := client.histKeyCountFor(ticker, holiday); got != 1 {
			t.Errorf("%s: %d calls for %s, want 1", ticker, got, holiday.ISO())
		}
		wantPrice(t, repo, ticker, datex.New(2025, time.October, 3), 50)
	}
}

// A US daily bar fetched while New York is still trading is saved but is not a
// close, and the dashboard passes over it. The sync has to judge it the same way:
// store the close of the session before, or count the deposit date as unpriced.
func TestSyncDoesNotCountOpenSessionBarAsClose(t *testing.T) {
	// The repository stamps the real time, so the session is today or the next
	// weekday and the sync's clock stands at 01:00 on the day after.
	session := datex.FromTime(ktime.NowKST())
	for session.Weekday() == time.Saturday || session.Weekday() == time.Sunday {
		session = datex.FromTime(session.AddDate(0, 0, 1))
	}
	now := session.AddDate(0, 0, 1).Add(time.Hour)

	noEarlierClose := map[string]bool{} // past the 31 days a close may stand in
	for i := 1; i <= 40; i++ {
		noEarlierClose[datex.FromTime(session.AddDate(0, 0, -i)).ISO()] = true
	}
	cases := []struct {
		name         string
		client       *trackingClient
		wantUnpriced int
	}{
		{"earlier close available", &trackingClient{}, 0},
		{"no earlier close", &trackingClient{histEmptyDates: noEarlierClose}, 5}, // one per benchmark ticker
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, repo, stocks, _, deposits := newSyncReposWithDB(t)
			ctx := context.Background()
			mustCreateDeposit(t, ctx, deposits, session)
			svc := services.NewPriceSyncService(tc.client, repo, stocks, deposits)
			svc.SetNowForTest(now)
			if got := mustSyncOnce(t, ctx, svc).UnpricedBenchmarkDates; got != tc.wantUnpriced {
				t.Errorf("UnpricedBenchmarkDates = %d, want %d", got, tc.wantUnpriced)
			}

			prices := services.NewPriceService(repo).WithTodayProvider(func() time.Time { return now })
			wantRate := tc.wantUnpriced == 0
			if got := prices.GetStockChangeSince(ctx, "SPY", session) != nil; got != wantRate {
				t.Errorf("SPY rate present = %v, want %v", got, wantRate)
			}
			if _, got := prices.GetStockChangeRates(ctx, "SPY", []string{"1d"})["1d"]; got != wantRate {
				t.Errorf("SPY 1d present = %v, want %v", got, wantRate)
			}
		})
	}
}

// midnightClient moves the sync's clock past midnight while it answers the quote for
// crossAt, the way a slow pass or a laptop that slept does.
type midnightClient struct {
	*trackingClient
	crossAt string
	cross   func()
}

func (c midnightClient) GetPrice(ticker, preferredExchange string) (services.PriceQuote, error) {
	if ticker == c.crossAt {
		c.cross()
	}
	return c.trackingClient.GetPrice(ticker, preferredExchange)
}

// A pass started at 23:59 on Tuesday reads the later tickers on Wednesday. Those
// quotes are Wednesday's, and Tuesday gets its real close; a quote read before
// midnight stays provisional, so the next sync replaces it (#256).
func TestSyncCrossingMidnightDatesQuotesByFetchTime(t *testing.T) {
	const before, after = "005930", "035720" // held stocks sync in ticker order
	tuesday := datex.New(2026, time.December, 15)
	wednesday := datex.New(2026, time.December, 16)
	ctx := context.Background()
	_, repo, stocks, groups, deposits := newSyncReposWithDB(t)
	group, err := groups.Create(ctx, "KR", 0)
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	quotes := map[string]services.PriceQuote{}
	for _, ticker := range []string{before, after} {
		if _, err := stocks.Create(ctx, ticker, group.ID); err != nil {
			t.Fatalf("create %s: %v", ticker, err)
		}
		quotes[ticker] = services.PriceQuote{Symbol: ticker, Currency: "KRW", Price: 100}
	}
	client := &trackingClient{quotesByTicker: quotes}
	var svc *services.PriceSyncService
	svc = services.NewPriceSyncService(midnightClient{client, after, func() {
		svc.SetNowForTest(wednesday.Add(10 * time.Hour))
	}}, repo, stocks, deposits)
	svc.SetNowForTest(tuesday.Add(23*time.Hour + 59*time.Minute))

	mustSyncOnce(t, ctx, svc)
	wantPrice(t, repo, before, tuesday, 100)
	wantPrice(t, repo, after, tuesday, 50)
	wantPrice(t, repo, after, wednesday, 100)

	mustSyncOnce(t, ctx, svc)
	for _, ticker := range []string{before, after} {
		wantPrice(t, repo, ticker, tuesday, 50)
		wantPrice(t, repo, ticker, wednesday, 100)
	}
}
