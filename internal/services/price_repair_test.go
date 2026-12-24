package services_test

import (
	"context"
	"database/sql"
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

// witness stores a second ticker whose window covers newYear without a row under it,
// so its response can confirm a closure without being reported itself.
func (f repairFixture) witness(t *testing.T, ticker, currency string) {
	t.Helper()
	f.seed(t, ticker, currency, datex.New(2026, 1, 2), "10", kst(2, 1, 12, 0))
}

// repair runs a dry run and, with confirm, a second run approved by its code.
func (f repairFixture) repair(t *testing.T, confirm bool) services.RepairResult {
	t.Helper()
	result, err := f.svc.RepairNonTradingCloses(context.Background(), "")
	if err == nil && confirm {
		result, err = f.svc.RepairNonTradingCloses(context.Background(), result.Approval)
	}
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
	f.witness(t, "069500", "KRW")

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
			f.witness(t, "SPY", "USD")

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
			f := newRepairFixture(t, rangeFuncClient{&trackingClient{}, func(ticker string) ([]services.HistoricalPricePoint, error) {
				if ticker == "SPY" {
					return sessions(before, after), nil
				}
				return tt.points, tt.err
			}})
			f.seed(t, "VYM", "USD", newYear, "150", kst(2, 1, 12, 0))
			f.witness(t, "SPY", "USD")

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

// One ticker's missing session may be a halt or a data hole, so a second ticker of
// the same currency has to show the closure too.
func TestRepairNeedsSecondTickerOfSameCurrency(t *testing.T) {
	before, after := datex.New(2025, 12, 31), datex.New(2026, 1, 2)
	tests := []struct {
		name     string
		currency string
		points   []services.HistoricalPricePoint
		err      error
		corrupt  bool
	}{
		{"second ticker shows the closure", "USD", sessions(before, after), nil, true},
		{"second ticker traded", "USD", sessions(before, newYear, after), nil, false},
		{"second ticker failed", "USD", nil, errors.New("simulated outage"), false},
		{"second ticker does not cover the date", "USD", sessions(after), nil, false},
		{"only another currency", "KRW", sessions(before, after), nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newRepairFixture(t, rangeFuncClient{&trackingClient{}, func(ticker string) ([]services.HistoricalPricePoint, error) {
				if ticker == "VYM" {
					return sessions(before, after), nil
				}
				return tt.points, tt.err
			}})
			f.seed(t, "VYM", "USD", newYear, "150", kst(2, 1, 12, 0))
			f.witness(t, "OTHER", tt.currency)

			result := f.repair(t, false)
			if got := suspectKeys(result.Corrupt) == "VYM@2026-01-01"; got != tt.corrupt {
				t.Errorf("corrupt = %+v, want corrupt %v", result.Corrupt, tt.corrupt)
			}
			if got := strings.Contains(suspectKeys(result.Undetermined), "VYM@2026-01-01"); got == tt.corrupt {
				t.Errorf("undetermined = %+v, want VYM listed %v", result.Undetermined, !tt.corrupt)
			}
		})
	}
}

// Windows of one ticker overlap, so a session missing from one response may be
// listed by the next, even when a second ticker lacks it as well.
func TestRepairHonorsSessionListedByOverlappingWindow(t *testing.T) {
	day := datex.New(2026, 3, 4)
	before, after := datex.New(2026, 3, 3), datex.New(2026, 3, 5)
	vymCalls := 0
	f := newRepairFixture(t, rangeFuncClient{&trackingClient{}, func(ticker string) ([]services.HistoricalPricePoint, error) {
		if ticker == "VYM" {
			if vymCalls++; vymCalls == 2 {
				return sessions(before, day, after), nil
			}
		}
		return sessions(before, after), nil
	}})
	created := kst(6, 1, 12, 0)
	// 62 days share one window; the 63rd opens the next, which reaches back over day.
	for _, d := range []datex.Date{newYear, day, after} {
		f.seed(t, "VYM", "USD", d, "150", created)
	}
	f.seed(t, "SPY", "USD", before, "500", created)

	result := f.repair(t, false)
	if vymCalls != 2 {
		t.Fatalf("VYM requests = %d, want 2 windows", vymCalls)
	}
	if len(result.Corrupt) != 0 {
		t.Errorf("corrupt = %+v, want none", result.Corrupt)
	}
}

// A ticker whose request failed in the dry run may turn corrupt in the next run.
// The user has not seen that row, so nothing may be deleted.
func TestRepairDeletesNothingWhenRowsDifferFromApproval(t *testing.T) {
	ctx := context.Background()
	failing := true
	f := newRepairFixture(t, rangeFuncClient{&trackingClient{}, func(ticker string) ([]services.HistoricalPricePoint, error) {
		if ticker == "VYM" && failing {
			return nil, errors.New("simulated outage")
		}
		return sessions(datex.New(2025, 12, 31), datex.New(2026, 1, 2)), nil
	}})
	for _, ticker := range []string{"QQQ", "SPY", "VYM"} {
		f.seed(t, ticker, "USD", newYear, "150", kst(2, 1, 12, 0))
	}
	dry := f.repair(t, false)
	if got := suspectKeys(dry.Corrupt); got != "QQQ@2026-01-01 SPY@2026-01-01" {
		t.Fatalf("dry run corrupt = %q", got)
	}

	failing = false
	result, err := f.svc.RepairNonTradingCloses(ctx, dry.Approval)
	if !errors.Is(err, services.ErrRepairNotApproved) {
		t.Fatalf("err = %v, want ErrRepairNotApproved", err)
	}
	if len(result.Corrupt) != 3 {
		t.Errorf("corrupt = %+v, want the new list for review", result.Corrupt)
	}
	for _, ticker := range []string{"QQQ", "SPY", "VYM"} {
		if !hasClose(t, f.prices, ticker, newYear) {
			t.Errorf("%s was deleted without approval", ticker)
		}
	}
}

// A run holds the rows it read for as long as the broker calls take, so another
// terminal can correct one of them before the deletes start.
func TestRepairKeepsRowEditedDuringRun(t *testing.T) {
	ctx := context.Background()
	corrected, err := numeric.FromString("151")
	if err != nil {
		t.Fatalf("parse price: %v", err)
	}
	var edit func()
	f := newRepairFixture(t, rangeFuncClient{&trackingClient{}, func(string) ([]services.HistoricalPricePoint, error) {
		if edit != nil {
			edit()
		}
		return sessions(datex.New(2025, 12, 31), datex.New(2026, 1, 2)), nil
	}})
	for _, ticker := range []string{"QQQ", "SPY", "VYM"} {
		f.seed(t, ticker, "USD", newYear, "150", kst(2, 1, 12, 0))
	}
	dry := f.repair(t, false)

	edit = func() {
		edit = nil
		if _, err := f.prices.Save(ctx, "SPY", newYear, corrected, "USD", "", sql.NullString{}); err != nil {
			t.Fatalf("edit during run: %v", err)
		}
	}
	result, err := f.svc.RepairNonTradingCloses(ctx, dry.Approval)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	if got := suspectKeys(result.Corrupt); got != suspectKeys(dry.Corrupt) {
		t.Fatalf("corrupt = %q, want the approved rows", got)
	}
	for _, row := range result.Corrupt {
		edited := row.Ticker == "SPY"
		if row.Deleted == edited || strings.Contains(row.Reason, "during the run") != edited {
			t.Errorf("row = %+v, want only the edited row reported as kept", row)
		}
		if got := hasClose(t, f.prices, row.Ticker, newYear); got != edited {
			t.Errorf("%s stored = %v, want %v", row.Ticker, got, edited)
		}
	}
	kept, err := f.prices.GetByTickerAndDate(ctx, "SPY", newYear)
	if err != nil {
		t.Fatalf("get kept row: %v", err)
	}
	if kept != nil && !kept.Price.Equal(corrected.Decimal) {
		t.Errorf("kept price = %s, want the edit", kept.Price)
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
	f.seed(t, "SPY", "USD", next, "500", time.Now())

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

	mustSyncOnce(t, ctx, f.svc)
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
	if _, err := f.svc.RepairNonTradingCloses(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if !hasClose(t, f.prices, "T0", newYear) {
		t.Error("a canceled run lost a row")
	}
}
