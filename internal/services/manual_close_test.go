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
	"github.com/kadragon/portfolio-manager/internal/services"
)

func TestManualCloseSavedAt(t *testing.T) {
	at := func(month time.Month, day, hour, minute int) time.Time {
		return time.Date(2026, month, day, hour, minute, 0, 0, ktime.KST)
	}
	later := at(time.December, 28, 12, 0)
	cases := []struct {
		name      string
		currency  string
		date      datex.Date
		entered   time.Time
		wantClose bool
	}{
		{"KRW during the session", "KRW", datex.New(2026, 12, 16), at(12, 16, 15, 29), false},
		{"KRW at the closing bell", "KRW", datex.New(2026, 12, 16), at(12, 16, 15, 30), true},
		{"KRW in the evening", "KRW", datex.New(2026, 12, 16), at(12, 16, 18, 0), true},
		{"KRW the day after", "KRW", datex.New(2026, 12, 16), at(12, 17, 9, 0), true},
		{"US on its own KST date", "USD", datex.New(2026, 12, 16), at(12, 16, 18, 0), false},
		{"US winter before the close", "USD", datex.New(2026, 12, 16), at(12, 17, 5, 59), false},
		{"US winter after the close", "USD", datex.New(2026, 12, 16), at(12, 17, 6, 0), true},
		{"US summer before the close", "USD", datex.New(2026, 7, 15), at(7, 16, 4, 59), false},
		{"US summer after the close", "USD", datex.New(2026, 7, 15), at(7, 16, 5, 0), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			saved := services.ManualCloseSavedAt(tc.currency, tc.date, tc.entered)
			sp := &models.StockPrice{Currency: tc.currency, PriceDate: tc.date, UpdatedAt: ktime.New(saved)}
			if got := !services.IsProvisionalQuoteForTest(sp, later); got != tc.wantClose {
				t.Errorf("stands as a close = %v, want %v (saved at %s)", got, tc.wantClose, saved)
			}
			if !tc.wantClose && !saved.Equal(tc.entered) {
				t.Errorf("saved at %s, want the real time %s", saved, tc.entered)
			}
			// `pm price repair` tells an edited row from the one it judged by this time.
			if next := services.ManualCloseSavedAt(tc.currency, tc.date, tc.entered.Add(time.Second)); !next.After(saved) {
				t.Errorf("an entry a second later is saved at %s, want after %s", next, saved)
			}
		})
	}
}

// A price entered while a sync is already running is newer than the sync's start, but
// it is still an intraday price, so the sync's quote replaces it.
func TestSyncReplacesIntradayEntryMadeDuringSync(t *testing.T) {
	const ticker = "226490"
	tuesday := datex.New(2026, 12, 15)
	started := tuesday.Add(10 * time.Hour)
	ctx := context.Background()
	_, repo, stocks, _, deposits := newSyncReposWithDB(t)
	client := &trackingClient{quotesByTicker: map[string]services.PriceQuote{
		ticker: {Symbol: ticker, Currency: "KRW", Price: 100},
	}}
	savedAt := ktime.New(services.ManualCloseSavedAt("KRW", tuesday, started.Add(time.Minute)))
	if _, err := repo.SaveAt(ctx, ticker, tuesday, numeric.FromInt(quotePrice), "KRW", "", sql.NullString{}, savedAt); err != nil {
		t.Fatalf("save: %v", err)
	}
	svc := services.NewPriceSyncService(client, repo, stocks, deposits)
	svc.SetNowForTest(started)
	mustSyncOnce(t, ctx, svc)
	wantPrice(t, repo, ticker, tuesday, 100)
}

// Tuesday's Korean close corrected at 18:00 is Tuesday's close from then on: a sync
// that evening or the next day keeps it, and Wednesday's 1d rate reads it (#254).
func TestManualCloseSurvivesSyncAndBacksChangeRate(t *testing.T) {
	const ticker = "226490" // a dashboard benchmark, so every sync covers it
	tuesday := datex.New(2026, 12, 15)
	evening := tuesday.Add(18 * time.Hour)
	nextDay := datex.New(2026, 12, 16).Add(10 * time.Hour)
	ctx := context.Background()

	cases := []struct {
		name     string
		savedAt  time.Time
		sameDay  int64 // Tuesday's price after a sync at 19:00
		nextDay  int64 // and after a sync on Wednesday
		wantRate string
	}{
		{"entered by hand", services.ManualCloseSavedAt("KRW", tuesday, evening), quotePrice, quotePrice, "29.87"},
		{"same-day sync quote", evening, 100, 50, "100.00"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, repo, stocks, _, deposits := newSyncReposWithDB(t)
			client := &trackingClient{quotesByTicker: map[string]services.PriceQuote{
				ticker: {Symbol: ticker, Currency: "KRW", Price: 100},
			}}
			svc := services.NewPriceSyncService(client, repo, stocks, deposits)
			save := func(savedAt time.Time) {
				t.Helper()
				if _, err := repo.SaveAt(ctx, ticker, tuesday, numeric.FromInt(quotePrice), "KRW", "", sql.NullString{}, ktime.New(savedAt)); err != nil {
					t.Fatalf("save: %v", err)
				}
			}

			save(tc.savedAt)
			svc.SetNowForTest(tuesday.Add(19 * time.Hour))
			mustSyncOnce(t, ctx, svc)
			wantPrice(t, repo, ticker, tuesday, tc.sameDay)

			save(tc.savedAt)
			svc.SetNowForTest(nextDay)
			mustSyncOnce(t, ctx, svc)
			wantPrice(t, repo, ticker, tuesday, tc.nextDay)

			prices := services.NewPriceService(repo).WithTodayProvider(func() time.Time { return nextDay })
			rate := prices.GetStockChangeRates(ctx, ticker, []string{"1d"})["1d"]
			if got := rate.StringFixed(2); got != tc.wantRate {
				t.Errorf("1d rate = %s, want %s", got, tc.wantRate)
			}
		})
	}
}
