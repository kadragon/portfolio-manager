package services

import (
	"context"
	"fmt"
	"time"

	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/repositories"
)

// supportedPeriods is the set of valid change-rate period labels.
var supportedPeriods = map[string]bool{"1d": true, "1m": true, "6m": true, "1y": true}

// PriceService resolves stock prices from the DB cache only.
// PriceSyncService owns live API access and keeps the DB up to date.
type PriceService struct {
	stockPrices   *repositories.StockPriceRepository
	todayProvider func() time.Time
}

// NewPriceService creates a DB-only PriceService. Use PriceSyncService for live fetching.
func NewPriceService(stockPrices *repositories.StockPriceRepository) *PriceService {
	return &PriceService{
		stockPrices:   stockPrices,
		todayProvider: func() time.Time { return ktime.Now().Time },
	}
}

// WithTodayProvider overrides the service's date source. Use in tests to fix today's date.
func (s *PriceService) WithTodayProvider(fn func() time.Time) *PriceService {
	s.todayProvider = fn
	return s
}

// GetStockPrice returns (price, currency, name) for ticker from DB.
// Returns today's price if available, otherwise the most recent cached price; the
// stored close of the session a quote was saved in replaces it (closeOfQuotedSession).
// Returns zero when no data exists.
func (s *PriceService) GetStockPrice(ctx context.Context, ticker string) (numeric.Decimal, string, string) {
	today := datex.FromTime(s.todayProvider())
	if sp := s.loadCached(ctx, ticker, today); sp != nil {
		return sp.Price, sp.Currency, sp.Name
	}
	return numeric.Zero, "KRW", ""
}

// loadCached returns today's price or, if absent, the most-recent stored price (stale fallback).
// Use getExact when the fallback would give misleading results (e.g. change-rate history).
func (s *PriceService) loadCached(ctx context.Context, ticker string, date datex.Date) *models.StockPrice {
	if s.stockPrices == nil {
		return nil
	}
	sp, _ := s.stockPrices.GetByTickerAndDate(ctx, ticker, date)
	if sp != nil && sp.Price.IsPositive() {
		sp, _ = s.closeOfQuotedSession(ctx, sp)
		return sp
	}
	// Fall back to most-recent available price (handles weekends and holidays).
	sp, _ = s.LatestPrice(ctx, ticker)
	if sp != nil && sp.Price.IsPositive() {
		return sp
	}
	return nil
}

// LatestPrice returns the most recent price stored for ticker up to today, or nil
// if absent. A row dated in the future is not a current price.
// A US quote dated after its session gives way to that session's stored close.
func (s *PriceService) LatestPrice(ctx context.Context, ticker string) (*models.StockPrice, error) {
	sp, err := s.stockPrices.GetOnOrBeforeDate(ctx, ticker, datex.FromTime(s.todayProvider()))
	if err != nil {
		return nil, fmt.Errorf("latest stored price: %w", err)
	}
	if sp == nil {
		return nil, nil
	}
	return s.closeOfQuotedSession(ctx, sp)
}

// closeOfQuotedSession returns the stored close of the session sp was quoted in when
// sp carries the date after it, and sp itself otherwise. A US quote saved between KST
// midnight and sessionsClosedHour does: New York is still on the previous day's
// session. On a lookup error sp is returned along with it.
func (s *PriceService) closeOfQuotedSession(ctx context.Context, sp *models.StockPrice) (*models.StockPrice, error) {
	y, m, d := sp.PriceDate.Date()
	if sp.Currency == "KRW" || !sp.UpdatedAt.Before(time.Date(y, m, d, sessionsClosedHour, 0, 0, 0, ktime.KST)) {
		return sp, nil
	}
	session := datex.FromTime(prevBizDay(sp.PriceDate.AddDate(0, 0, -1)))
	stored, err := s.stockPrices.GetByTickerAndDate(ctx, sp.Ticker, session)
	if err != nil {
		return sp, fmt.Errorf("close of %s: %w", session.ISO(), err)
	}
	if standsAsClose(stored, s.todayProvider()) {
		return stored, nil
	}
	return sp, nil
}

// getOnOrBefore returns the most recent stored close at or before the given date,
// or nil. Unlike loadCached it never jumps forward to the latest price, so a
// non-business target date resolves to the nearest prior trading day rather than
// today's value — correct for historical change-rate lookups. A quote that no real
// close replaced is passed over as if it were absent (see isProvisionalQuote), and
// today's own quote is read as loadCached reads it, so both sides of a rate agree.
func (s *PriceService) getOnOrBefore(ctx context.Context, ticker string, date datex.Date) *models.StockPrice {
	if s.stockPrices == nil {
		return nil
	}
	now := s.todayProvider()
	for {
		sp, _ := s.stockPrices.GetOnOrBeforeDate(ctx, ticker, date)
		if sp == nil {
			return nil
		}
		if standsAsClose(sp, now) {
			sp, _ = s.closeOfQuotedSession(ctx, sp)
			return sp
		}
		date = datex.FromTime(sp.PriceDate.AddDate(0, 0, -1))
	}
}

// GetStockChangeRates returns rate-of-change (%) for each period from DB.
// A period key is present only when a cached close was found at most
// benchmarkDepositLookback before its target date; an absent key means "no data
// near that date", so a stored 0 is a genuine flat return. The map is non-nil but empty when no requested period has history —
// distinct from the nil returned when no current price is available or no valid
// periods were requested, so callers must not read nil as "no data".
func (s *PriceService) GetStockChangeRates(ctx context.Context, ticker string, periods []string) map[string]numeric.Decimal {
	if s.stockPrices == nil {
		return nil
	}

	normalized := make([]string, 0, len(periods))
	seen := map[string]bool{}
	for _, p := range periods {
		if supportedPeriods[p] && !seen[p] {
			normalized = append(normalized, p)
			seen[p] = true
		}
	}
	if len(normalized) == 0 {
		return nil
	}

	currentPrice, _, _ := s.GetStockPrice(ctx, ticker)
	if currentPrice.IsZero() {
		return nil
	}

	today := datex.FromTime(s.todayProvider())
	targetDates := computeTargetDates(today.Time)
	result := make(map[string]numeric.Decimal, len(normalized))

	for _, label := range normalized {
		target := targetDates[label]
		targetDate := datex.FromTime(target)

		// PriceSyncService walks back no further than this from the same target, so
		// an older close belongs to another checkpoint. Compared as ISO dates: a
		// scanned date is not at KST midnight.
		oldest := datex.FromTime(target.Add(-benchmarkDepositLookback))
		cached := s.getOnOrBefore(ctx, ticker, targetDate)
		if cached == nil || cached.PriceDate.ISO() < oldest.ISO() {
			// No close near the target — omit the key rather than report a
			// misleading 0, which callers cannot tell from a flat return.
			continue
		}
		pastClose := cached.Price
		rate := numeric.Wrap(
			currentPrice.Sub(pastClose.Decimal).Div(pastClose.Decimal).Mul(hundred.Decimal),
		)
		result[label] = rate
	}
	return result
}

// GetStockChangeSince returns rate-of-change (%) from the nearest cached close
// at or before startDate to the current cached price, or nil when that close is
// too old to stand for startDate.
func (s *PriceService) GetStockChangeSince(ctx context.Context, ticker string, startDate datex.Date) *numeric.Decimal {
	if s.stockPrices == nil || startDate.Time.IsZero() {
		return nil
	}
	currentPrice, _, _ := s.GetStockPrice(ctx, ticker)
	if currentPrice.IsZero() {
		return nil
	}
	start := s.getOnOrBefore(ctx, ticker, startDate)
	if start == nil || staleBenchmarkPrice(start.PriceDate, startDate) {
		return nil
	}
	rate := numeric.Wrap(
		currentPrice.Sub(start.Price.Decimal).Div(start.Price.Decimal).Mul(hundred.Decimal),
	)
	return &rate
}

// computeTargetDates builds the historical reference date for each period.
func computeTargetDates(today time.Time) map[string]time.Time {
	return map[string]time.Time{
		"1y": prevBizDay(shiftYears(today, 1)),
		"6m": prevBizDay(shiftMonths(today, 6)),
		"1m": prevBizDay(shiftMonths(today, 1)),
		"1d": prevBizDay(today.AddDate(0, 0, -1)),
	}
}

// shiftYears moves t back by years, anchored on the first of the month so
// AddDate cannot overflow into the following month before the day is clamped
// (2024-02-29 minus one year would otherwise normalize to 2023-03-01).
func shiftYears(t time.Time, years int) time.Time {
	return clampDayOfMonth(firstOfMonth(t).AddDate(-years, 0, 0), t.Day())
}

// shiftMonths moves t back by months, anchored on the first of the month so
// AddDate cannot overflow into the following month before the day is clamped
// (2026-07-31 minus one month would otherwise normalize to 2026-07-01, putting
// the target back in July).
func shiftMonths(t time.Time, months int) time.Time {
	return clampDayOfMonth(firstOfMonth(t).AddDate(0, -months, 0), t.Day())
}

func firstOfMonth(t time.Time) time.Time {
	y, m, _ := t.Date()
	return time.Date(y, m, 1, 0, 0, 0, 0, t.Location())
}

// clampDayOfMonth rebuilds t's month with the given day, capped at that month's
// last day.
func clampDayOfMonth(t time.Time, day int) time.Time {
	y, m, _ := t.Date()
	if last := lastDayOfMonth(y, m); day > last {
		day = last
	}
	return time.Date(y, m, day, 0, 0, 0, 0, t.Location())
}

func lastDayOfMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func prevBizDay(t time.Time) time.Time {
	switch t.Weekday() {
	case time.Saturday:
		return t.AddDate(0, 0, -1)
	case time.Sunday:
		return t.AddDate(0, 0, -2)
	default:
		return t
	}
}

// GetPriceOnOrBefore returns the most recent cached close at or before date
// together with the date that close was actually recorded on, or nil when no
// such close is stored. Unlike GetStockPrice it never falls forward to the
// latest price, so callers replaying historical purchases cannot silently buy at
// today's quote. The returned date matters because price history is stored as
// sparse checkpoints, not a daily series: callers must decide for themselves how
// far back a close may sit before it stops standing in for the requested date.
func (s *PriceService) GetPriceOnOrBefore(ctx context.Context, ticker string, date datex.Date) (*numeric.Decimal, datex.Date) {
	sp := s.getOnOrBefore(ctx, ticker, date)
	if sp == nil || !sp.Price.IsPositive() {
		return nil, datex.Date{}
	}
	price := sp.Price
	return &price, sp.PriceDate
}
