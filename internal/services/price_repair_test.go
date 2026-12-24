package services_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/db"
	"github.com/kadragon/portfolio-manager/internal/db/sqlc"
	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/repositories"
	"github.com/kadragon/portfolio-manager/internal/services"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

// newYear is a Thursday on which neither market trades.
var newYear = datex.New(2026, 1, 1)

type repairFixture struct {
	client *trackingClient
	svc    *services.PriceSyncService
	prices *repositories.StockPriceRepository
	stocks *repositories.StockRepository
	groups *repositories.GroupRepository
	q      *sqlc.Queries
}

func newRepairFixture(t *testing.T, client services.PriceClient) repairFixture {
	t.Helper()
	services.SetSyncCallDelayForTest(t, 0)
	sqlDB, q, err := db.OpenMemory()
	if err != nil {
		t.Fatalf("open memory: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	f := repairFixture{
		prices: repositories.NewStockPriceRepository(q),
		stocks: repositories.NewStockRepository(q),
		groups: repositories.NewGroupRepository(q),
		q:      q,
	}
	f.client, _ = client.(*trackingClient)
	f.svc = services.NewPriceSyncService(client, f.prices, f.stocks, repositories.NewDepositRepository(q))
	return f
}

// seed stores a row with an explicit created_at, which the repository always sets to now.
func (f repairFixture) seed(t *testing.T, ticker, currency string, date datex.Date, price string, created time.Time) {
	t.Helper()
	p, err := numeric.FromString(price)
	if err != nil {
		t.Fatalf("parse price: %v", err)
	}
	if _, err := f.q.UpsertStockPrice(context.Background(), sqlc.UpsertStockPriceParams{
		ID: uuidx.New(), Ticker: ticker, Price: p, Currency: currency, Name: ticker + " name",
		PriceDate: date, CreatedAt: ktime.New(created), UpdatedAt: ktime.New(created),
	}); err != nil {
		t.Fatalf("seed %s %s: %v", ticker, date.ISO(), err)
	}
}

func (f repairFixture) repair(t *testing.T, confirm bool) services.RepairResult {
	t.Helper()
	result, err := f.svc.RepairNonTradingCloses(context.Background(), confirm)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	return result
}

// kst builds a KST time in 2026.
func kst(month time.Month, day, hour, minute int) time.Time {
	return time.Date(2026, month, day, hour, minute, 0, 0, ktime.KST)
}

func holidayClient(holidays ...datex.Date) *trackingClient {
	c := &trackingClient{synthesizeRange: true, histEmptyDates: map[string]bool{}}
	for _, h := range holidays {
		c.histEmptyDates[h.ISO()] = true
	}
	return c
}

func suspectKeys(rows []services.SuspectClose) string {
	keys := make([]string, 0, len(rows))
	for _, r := range rows {
		keys = append(keys, r.Ticker+"@"+r.Date)
	}
	return strings.Join(keys, " ")
}

func TestRepairReportsHistoricalRowOnHolidayWithoutWriting(t *testing.T) {
	f := newRepairFixture(t, holidayClient(newYear))
	created := kst(2, 1, 12, 0)
	f.seed(t, "005930", "KRW", newYear, "70000", created)
	f.seed(t, "005930", "KRW", datex.New(2026, 1, 2), "71000", created)

	result := f.repair(t, false)
	if got := suspectKeys(result.Corrupt); got != "005930@2026-01-01" {
		t.Fatalf("corrupt = %q, want only the holiday row", got)
	}
	row := result.Corrupt[0]
	if row.Price != "70000" || row.Currency != "KRW" || row.Name != "005930 name" || row.Deleted {
		t.Errorf("row = %+v, want the stored values, not deleted", row)
	}
	if !strings.Contains(row.Reason, "2025-12-31") || !strings.Contains(row.Reason, "2026-01-02") {
		t.Errorf("reason = %q, want the sessions around the closure", row.Reason)
	}
	if len(result.Undetermined) != 0 {
		t.Errorf("undetermined = %+v, want none", result.Undetermined)
	}
	if !hasClose(t, f.prices, "005930", newYear) {
		t.Error("dry run deleted the row")
	}
}

func TestRepairIgnoresCurrentQuoteSavedOnHoliday(t *testing.T) {
	f := newRepairFixture(t, holidayClient(newYear))
	f.seed(t, "VYM", "USD", newYear, "150", kst(1, 1, 23, 59))
	// A weekend quote stored with a UTC offset, as the oldest rows are.
	f.seed(t, "VYM", "USD", datex.New(2026, 1, 3), "150", time.Date(2026, 1, 2, 16, 0, 0, 0, time.UTC))

	result := f.repair(t, true)
	if len(result.Corrupt) != 0 || len(result.Undetermined) != 0 {
		t.Errorf("result = %+v, want current quotes left out", result)
	}
	if len(f.client.rangeCalls) != 0 {
		t.Errorf("range calls = %v, want none", f.client.rangeCalls)
	}
}

// A quote dated by a UTC clock, or by a sync that started before KST midnight, is
// created on the KST day after its price_date.
func TestRepairLeavesQuoteCreatedEarlyNextDayUndetermined(t *testing.T) {
	tests := []struct {
		name    string
		created time.Time
		corrupt bool
	}{
		{"just after KST midnight", kst(1, 2, 0, 1), false},
		{"last minute of the UTC day", kst(1, 2, 8, 59), false},
		{"next UTC day", kst(1, 2, 9, 0), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newRepairFixture(t, holidayClient(newYear))
			f.seed(t, "VYM", "USD", newYear, "150", tt.created)

			result := f.repair(t, true)
			if got := len(result.Corrupt) == 1; got != tt.corrupt {
				t.Errorf("corrupt = %+v, want corrupt %v", result.Corrupt, tt.corrupt)
			}
			if got := len(result.Undetermined) == 1; got == tt.corrupt {
				t.Errorf("undetermined = %+v, want undetermined %v", result.Undetermined, !tt.corrupt)
			}
			if got := hasClose(t, f.prices, "VYM", newYear); got == tt.corrupt {
				t.Errorf("row stored = %v after confirm, want %v", got, !tt.corrupt)
			}
		})
	}
}

// rangeFuncClient answers GetHistoricalRange from a function.
type rangeFuncClient struct {
	*trackingClient
	ranged func(ticker string) ([]services.HistoricalPricePoint, error)
}

func (c rangeFuncClient) GetHistoricalRange(ticker string, _, _ datex.Date, _ string) ([]services.HistoricalPricePoint, error) {
	return c.ranged(ticker)
}

func sessions(dates ...datex.Date) []services.HistoricalPricePoint {
	points := make([]services.HistoricalPricePoint, 0, len(dates))
	for _, d := range dates {
		points = append(points, services.HistoricalPricePoint{Date: d, Price: 10})
	}
	return points
}

func TestRepairIncompleteResponseMarksNothingCorrupt(t *testing.T) {
	before, after := datex.New(2025, 12, 31), datex.New(2026, 1, 2)
	tests := []struct {
		name   string
		points []services.HistoricalPricePoint
		err    error
	}{
		{"failed", sessions(before, after), errors.New("simulated outage")},
		{"empty", nil, nil},
		{"truncated before the date", sessions(after, datex.New(2026, 1, 5)), nil},
		{"truncated after the date", sessions(before, datex.New(2025, 12, 30)), nil},
		{"hole longer than any closure", sessions(datex.New(2025, 12, 20), datex.New(2026, 1, 5)), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newRepairFixture(t, rangeFuncClient{&trackingClient{}, func(string) ([]services.HistoricalPricePoint, error) {
				return tt.points, tt.err
			}})
			f.seed(t, "VYM", "USD", newYear, "150", kst(2, 1, 12, 0))

			result := f.repair(t, true)
			if len(result.Corrupt) != 0 {
				t.Errorf("corrupt = %+v, want none", result.Corrupt)
			}
			if got := suspectKeys(result.Undetermined); got != "VYM@2026-01-01" {
				t.Errorf("undetermined = %q, want the unchecked row", got)
			}
			if !hasClose(t, f.prices, "VYM", newYear) {
				t.Error("row was deleted without evidence")
			}
		})
	}
}

func TestRepairListedDateWithoutCloseIsNotAClosure(t *testing.T) {
	points := sessions(datex.New(2025, 12, 31), newYear, datex.New(2026, 1, 2))
	points[1].Price = 0
	f := newRepairFixture(t, rangeFuncClient{&trackingClient{}, func(string) ([]services.HistoricalPricePoint, error) {
		return points, nil
	}})
	f.seed(t, "VYM", "USD", newYear, "150", kst(2, 1, 12, 0))

	if result := f.repair(t, true); len(result.Corrupt) != 0 || len(result.Undetermined) != 0 {
		t.Errorf("result = %+v, want nothing reported", result)
	}
}

// One ticker's missing session is a halt or a data hole when its market traded,
// but another market trading that day says nothing.
func TestRepairComparesTickersOfTheSameMarket(t *testing.T) {
	before, after := datex.New(2025, 12, 31), datex.New(2026, 1, 2)
	f := newRepairFixture(t, rangeFuncClient{&trackingClient{}, func(ticker string) ([]services.HistoricalPricePoint, error) {
		if ticker == "SPY" {
			return sessions(before, newYear, after), nil
		}
		return sessions(before, after), nil
	}})
	for ticker, currency := range map[string]string{"005930": "KRW", "SPY": "USD", "VYM": "USD"} {
		f.seed(t, ticker, currency, newYear, "150", kst(2, 1, 12, 0))
	}

	result := f.repair(t, false)
	if got := suspectKeys(result.Corrupt); got != "005930@2026-01-01" {
		t.Errorf("corrupt = %q, want only the KRW row", got)
	}
	if got := suspectKeys(result.Undetermined); got != "VYM@2026-01-01" {
		t.Errorf("undetermined = %q, want VYM", got)
	}
}

func TestRepairRequestsBoundedWindows(t *testing.T) {
	f := newRepairFixture(t, holidayClient())
	created := kst(6, 1, 12, 0)
	// 62 days fit in one request with 14 days of margin on both sides; 63 do not.
	first := datex.New(2026, 1, 1)
	for _, offset := range []int{0, 62, 63} {
		f.seed(t, "VYM", "USD", datex.FromTime(first.Time.AddDate(0, 0, offset)), "150", created)
	}
	f.repair(t, false)

	want := "VYM@2025-12-18..2026-03-18 VYM@2026-02-19..2026-03-19"
	if got := strings.Join(f.client.rangeKeysFor("VYM"), " "); got != want {
		t.Errorf("requests = %q, want %q", got, want)
	}
}

func TestRepairConfirmedThenSyncStoresPriorClose(t *testing.T) {
	ctx := context.Background()
	// The 1m checkpoint is the holiday, so the next sync asks for it again.
	holiday := services.CheckpointDatesForTest()["1m"]
	prior := services.PrevBizDayForTest(holiday)
	f := newRepairFixture(t, holidayClient(holiday))
	g, err := f.groups.Create(ctx, "test", 0)
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	if _, err := f.stocks.Create(ctx, "VYM", g.ID); err != nil {
		t.Fatalf("create stock: %v", err)
	}
	next := datex.FromTime(holiday.Time.AddDate(0, 0, 1))
	for next.Time.Weekday() == time.Saturday || next.Time.Weekday() == time.Sunday {
		next = datex.FromTime(next.Time.AddDate(0, 0, 1))
	}
	f.seed(t, "VYM", "USD", holiday, "999", time.Now())
	f.seed(t, "VYM", "USD", next, "151", time.Now())

	reported := suspectKeys(f.repair(t, false).Corrupt)
	result := f.repair(t, true)
	if got, want := suspectKeys(result.Corrupt), "VYM@"+holiday.ISO(); got != want || got != reported {
		t.Fatalf("confirmed run changed %q, dry run reported %q, want %q", got, reported, want)
	}
	if row := result.Corrupt[0]; !row.Deleted || row.Price != "999" {
		t.Errorf("row = %+v, want it deleted with its old price", row)
	}
	if hasClose(t, f.prices, "VYM", holiday) {
		t.Error("a close remains under the holiday")
	}
	if !hasClose(t, f.prices, "VYM", next) {
		t.Error("a traded date's close was deleted")
	}

	f.svc.SyncOnce(ctx)
	if hasClose(t, f.prices, "VYM", holiday) {
		t.Error("sync stored a close under the holiday again")
	}
	if !hasClose(t, f.prices, "VYM", prior) {
		t.Errorf("sync did not store the prior close under %s", prior.ISO())
	}
}

func TestRepairStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := newRepairFixture(t, rangeFuncClient{&trackingClient{}, func(string) ([]services.HistoricalPricePoint, error) {
		cancel()
		return sessions(datex.New(2025, 12, 31), datex.New(2026, 1, 2)), nil
	}})
	for i := range 2 {
		f.seed(t, fmt.Sprintf("T%d", i), "USD", newYear, "150", kst(2, 1, 12, 0))
	}
	if _, err := f.svc.RepairNonTradingCloses(ctx, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if !hasClose(t, f.prices, "T0", newYear) {
		t.Error("a canceled run deleted a row")
	}
}
