package services

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"slices"
	"sort"
	"time"

	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/repositories"
)

// syncCallDelay paces calls against KIS's rate limits. A var, not a const, so the
// tests can shorten it — the pacing is what makes a full sync slow, and paying it
// in unit tests buys nothing.
var syncCallDelay = 200 * time.Millisecond

// benchmarkDepositLookback bounds the walk-back when a deposit-date or fixed
// checkpoint close comes back empty. prevBizDay only skips weekends, so either
// date can still land on a market closure with no close of its own; without a
// fallback an unpriced deposit makes the whole timing-matched benchmark report
// nil. The bound is a window rather than an attempt count because Korean closures
// cluster: KRX was shut 2025-10-03 (개천절) through 2025-10-09 (한글날), five
// sessions, and the KRW benchmark proxies trade there. Two weeks clears the
// longest such run while staying inside maxBenchmarkPriceGap, so a close found
// inside it still legitimately stands in for the deposit.
const benchmarkDepositLookback = 14 * 24 * time.Hour

// sessionsClosedHour is the KST hour by which every session dated the day before
// has closed. The US one is last: 16:00 New York is 05:00 or 06:00 KST the next
// day, plus an hour for the closing auction to be published. Korean sessions end
// before midnight KST, so a KRW price needs no such margin.
const sessionsClosedHour = 7

// isProvisionalQuote reports whether sp is a price for a past date that was saved
// before that date's session was certainly closed: a same-day quote from SyncOnce,
// or a US daily bar fetched after KST midnight while New York was still trading.
// Such a row must not stand as the date's close; fetching the real one moves
// updated_at past the cutoff, so a confirmed close is not fetched again. A weekend
// row holds Friday's price, so it is judged by when Friday's session closed. Today's
// own row is the current quote and does not count.
func isProvisionalQuote(sp *models.StockPrice, now time.Time) bool {
	if sp.PriceDate.ISO() >= datex.FromTime(now).ISO() {
		return false
	}
	return sp.UpdatedAt.Before(confirmedFrom(sp.Currency, sp.PriceDate))
}

// confirmedFrom returns the time from which a price saved for date is its close.
func confirmedFrom(currency string, date datex.Date) time.Time {
	closedHour := sessionsClosedHour
	if currency == "KRW" {
		closedHour = 0
	}
	y, m, d := prevBizDay(date.Time).Date()
	return time.Date(y, m, d+1, closedHour, 0, 0, 0, ktime.KST)
}

// ManualCloseSavedAt returns the updated_at for a price the user enters for date at
// now. A broker quote counts as a close only from confirmedFrom on, but what the user
// enters once the regular session has ended (15:30 in Seoul, 16:00 in New York) is
// the close already, so it is stamped past that time, which may lie some hours ahead.
// The time since the session's end is added so that two entries do not share a stamp:
// DeleteUnchanged relies on that to notice an edit.
func ManualCloseSavedAt(currency string, date datex.Date, now time.Time) time.Time {
	y, m, d := prevBizDay(date.Time).Date()
	sessionEnd := time.Date(y, m, d, 16, 0, 0, 0, ktime.NewYork)
	if currency == "KRW" {
		sessionEnd = time.Date(y, m, d, 15, 30, 0, 0, ktime.KST)
	}
	confirmed := confirmedFrom(currency, date)
	if now.Before(sessionEnd) || !now.Before(confirmed) {
		return now
	}
	return confirmed.Add(now.Sub(sessionEnd))
}

// standsAsClose reports whether a cached row can be used as a historical close
// without asking the market again.
func standsAsClose(sp *models.StockPrice, now time.Time) bool {
	return sp != nil && sp.Price.IsPositive() && !isProvisionalQuote(sp, now)
}

// PriceSyncService fetches prices for all stocks and saves them to DB, one
// pass per SyncOnce call (invoked on demand via `pm price-sync`, not on a
// background schedule). It is the only component that calls PriceClient.
// PriceService reads from DB only.
type PriceSyncService struct {
	client      PriceClient
	stockPrices *repositories.StockPriceRepository
	stocks      *repositories.StockRepository
	deposits    *repositories.DepositRepository
	now         func() time.Time
}

// NewPriceSyncService constructs the service. All deps are required.
func NewPriceSyncService(
	client PriceClient,
	stockPrices *repositories.StockPriceRepository,
	stocks *repositories.StockRepository,
	deposits *repositories.DepositRepository,
) *PriceSyncService {
	return &PriceSyncService{
		client:      client,
		stockPrices: stockPrices,
		stocks:      stocks,
		deposits:    deposits,
		now:         ktime.NowKST,
	}
}

// SyncResult reports the gaps one SyncOnce pass left that are worth surfacing.
//
// UnpricedBenchmarkDates counts benchmark deposit dates without a close:
// timing-matched returns are all-or-nothing per benchmark, so a single unpriced
// deposit blanks the whole comparison. A date whose provisional quote could not be
// replaced counts too, and so does one skipped because the benchmark's current
// quote failed. A close in a different currency from the current price also
// leaves a gap, even when the row itself is confirmed.
//
// UnsavedPrices counts current prices that were fetched but could not be stored;
// those tickers keep their previous price.
type SyncResult struct {
	UnpricedBenchmarkDates int
	UnsavedPrices          int
}

// SyncOnce fetches current prices for all stocks, then fills any missing
// historical closes: the 1y/6m/1m/1d checkpoints for every target, plus each
// deposit date for the dashboard benchmarks. A confirmed close is never
// re-fetched — past data is immutable — but a provisional quote is replaced (see
// isProvisionalQuote). It returns an error, before any price is fetched, when the
// stocks or deposits cannot be listed, and one when ctx ends mid-pass; per-ticker
// failures are logged, and SyncResult counts the ones worth surfacing.
func (s *PriceSyncService) SyncOnce(ctx context.Context) (SyncResult, error) {
	var result SyncResult
	allStocks, err := s.stocks.ListAll(ctx)
	if err != nil {
		return result, fmt.Errorf("list stocks: %w", err)
	}

	started := s.now()
	depositDates, err := s.benchmarkDepositDates(ctx, datex.FromTime(started))
	if err != nil {
		return result, err
	}
	targets := syncTargets(allStocks, depositDates)

	for idx, target := range targets {
		if ctx.Err() != nil {
			return result, fmt.Errorf("interrupted: %w", ctx.Err())
		}

		preferredExchange := target.preferredExchange

		if idx > 0 {
			delay(ctx)
		}
		quote, price, ok := s.currentQuote(ctx, target.ticker, preferredExchange)
		if !ok {
			// The historical closes are skipped along with the quote. A deposit date
			// that fell on a market holiday counts even when an earlier close is
			// cached: this pass could not confirm the market was shut.
			if len(target.depositDates) == 0 {
				continue
			}
			// The dashboard falls back to the cached current price on a quote failure.
			current, err := NewPriceService(s.stockPrices).WithTodayProvider(s.now).LatestPrice(ctx, target.ticker)
			if err != nil {
				log.Printf("price sync: %v", err)
			}
			requiresKRW := slices.ContainsFunc(timingMatchedBenchmarks, func(b benchmarkSpec) bool {
				return b.ticker == target.ticker
			})
			for _, depositDate := range target.depositDates {
				confirmed, err := s.confirmedClose(ctx, target.ticker, depositDate)
				if err != nil {
					log.Printf("price sync: %v", err)
				}
				if confirmed == nil || current == nil || confirmed.Currency != current.Currency || (requiresKRW && current.Currency != "KRW") {
					result.UnpricedBenchmarkDates++
				}
			}
			continue
		}
		// A pass can cross midnight KST, so each quote is dated by the time it arrived
		// and not by the start of the pass. Stamping the row with that same time keeps a
		// quote from before midnight provisional even when it is saved after.
		fetched := s.now()
		today := datex.FromTime(fetched)

		exc := sql.NullString{}
		if quote.Exchange != "" {
			exc = sql.NullString{String: models.ShortExchangeCode(quote.Exchange), Valid: true}
		}
		// Only ManualCloseSavedAt stamps a row ahead of the clock and past the time that
		// confirms it: today's close is already entered by hand, and the quote must not
		// replace it. A row merely saved since this pass started is not that far ahead.
		keptDifferentCurrency := false
		cached, err := s.stockPrices.GetByTickerAndDate(ctx, target.ticker, today)
		if err != nil {
			log.Printf("price sync: read %s %s: %v", target.ticker, today.ISO(), err)
			result.UnsavedPrices++
		} else if cached != nil && cached.UpdatedAt.After(started) && !cached.UpdatedAt.Before(confirmedFrom(cached.Currency, today)) {
			keptDifferentCurrency = cached.Currency != quote.Currency
			log.Printf("price sync: %s: kept today's close entered by hand", target.ticker)
		} else if _, err := s.stockPrices.SaveAt(ctx, target.ticker, today, price, quote.Currency, quote.Name, exc, ktime.New(fetched)); err != nil {
			log.Printf("price sync: save %s: %v", target.ticker, err)
			result.UnsavedPrices++
		}

		// Persist resolved exchange (long form) to stock when it differs from the stored value.
		// canonical is the long code (NASD/NYSE/AMEX), the form stocks.exchange holds.
		if len(target.stocks) > 0 && quote.Exchange != "" {
			preferredExchange = quote.Exchange
			for _, st := range target.stocks {
				if st.Exchange == nil || *st.Exchange != preferredExchange {
					if _, err := s.stocks.UpdateExchange(ctx, st.ID, preferredExchange); err != nil {
						log.Printf("price sync: update exchange %s: %v", target.ticker, err)
					}
				}
			}
		}

		// Fetch any missing historical closes (fetch-once: immutable past data).
		for _, targetDate := range s.syncHistoricalDates(today) {
			if _, canceled := s.syncCloseOnOrBefore(ctx, target.ticker, targetDate, preferredExchange, quote, exc); canceled {
				return result, fmt.Errorf("interrupted: %w", ctx.Err())
			}
		}
		if len(target.depositDates) > 1 {
			if canceled := s.prefetchBenchmarkDepositRanges(ctx, target.ticker, target.depositDates, preferredExchange, quote, exc); canceled {
				return result, fmt.Errorf("interrupted: %w", ctx.Err())
			}
		}
		for _, depositDate := range target.depositDates {
			priced, canceled := s.syncCloseOnOrBefore(ctx, target.ticker, depositDate, preferredExchange, quote, exc)
			if canceled {
				return result, fmt.Errorf("interrupted: %w", ctx.Err())
			}
			if !priced || keptDifferentCurrency {
				result.UnpricedBenchmarkDates++
			}
		}
	}

	// A cancellation during the last target's calls passes no further loop check.
	if ctx.Err() != nil {
		return result, fmt.Errorf("interrupted: %w", ctx.Err())
	}
	return result, nil
}

// currentQuote fetches ticker's current quote, retrying once: a single transient
// failure or empty response would otherwise leave the ticker stuck on its last
// saved price for the whole sync pass. ok is false when no usable price came back.
func (s *PriceSyncService) currentQuote(ctx context.Context, ticker, preferredExchange string) (quote PriceQuote, price numeric.Decimal, ok bool) {
	quote, err := s.client.GetPrice(ticker, preferredExchange)
	if (err != nil || quote.Price <= 0) && ctx.Err() == nil {
		delay(ctx)
		quote, err = s.client.GetPrice(ticker, preferredExchange)
	}
	if err != nil {
		log.Printf("price sync: get price %s: %v", ticker, err)
		return PriceQuote{}, numeric.Decimal{}, false
	}
	price, err = numeric.FromString(fmt.Sprintf("%g", quote.Price))
	if err != nil || !price.IsPositive() {
		log.Printf("price sync: get price %s: no usable price (%g)", ticker, quote.Price)
		return PriceQuote{}, numeric.Decimal{}, false
	}
	return quote, price, true
}

// backfillWindowDays keeps a single GetHistoricalRange call under KIS's ~100-row
// period-endpoint cap; larger requested ranges are chunked into successive calls.
const backfillWindowDays = 90

// BackfillRangeResult reports what a BackfillRange call did for one ticker.
type BackfillRangeResult struct {
	Ticker    string
	Requested int
	Saved     int
	Skipped   int
}

// BackfillRange fetches and stores every daily close available for ticker within
// [start, end] that isn't already cached. Unlike SyncOnce's fixed 1y/6m/1m/1d
// checkpoints, this is for on-demand arbitrary-range backfills (e.g. "every day
// this month"). Confirmed closes are never overwritten (past data is immutable).
func (s *PriceSyncService) BackfillRange(ctx context.Context, ticker string, start, end datex.Date) (BackfillRangeResult, error) {
	result := BackfillRangeResult{Ticker: ticker}
	if end.ISO() < start.ISO() {
		return result, fmt.Errorf("backfill range: end %s before start %s", end.ISO(), start.ISO())
	}

	preferredExchange, err := s.stocks.ExchangeHint(ctx, ticker)
	if err != nil {
		return result, err
	}

	quote, err := s.client.GetPrice(ticker, preferredExchange)
	if err != nil {
		return result, fmt.Errorf("get current quote for %s: %w", ticker, err)
	}
	exc := sql.NullString{}
	if quote.Exchange != "" {
		exc = sql.NullString{String: models.ShortExchangeCode(quote.Exchange), Valid: true}
		preferredExchange = quote.Exchange
	}

	windowStart := start
	for windowStart.ISO() <= end.ISO() {
		delay(ctx)
		if ctx.Err() != nil {
			return result, ctx.Err()
		}

		windowEnd := datex.FromTime(windowStart.Time.AddDate(0, 0, backfillWindowDays))
		if windowEnd.ISO() > end.ISO() {
			windowEnd = end
		}

		points, rangeErr := s.client.GetHistoricalRange(ticker, windowStart, windowEnd, preferredExchange)
		if rangeErr != nil {
			return result, fmt.Errorf("backfill range %s %s..%s: %w", ticker, windowStart.ISO(), windowEnd.ISO(), rangeErr)
		}
		result.Requested += len(points)

		for _, p := range points {
			if p.Date.ISO() < start.ISO() || p.Date.ISO() > end.ISO() {
				continue
			}
			saved, skipped, err := s.saveHistoricalPoint(ctx, ticker, p, quote, exc)
			if err != nil {
				return result, err
			}
			switch {
			case saved:
				result.Saved++
			case skipped:
				result.Skipped++
			}
		}

		windowStart = datex.FromTime(windowEnd.Time.AddDate(0, 0, 1))
	}

	return result, nil
}

// saveHistoricalPoint stores one fetched close under its own date unless a
// confirmed close or today's quote is already on record there. saved reports a
// row added or a provisional quote replaced; skipped reports that a cached close
// already stood for the date. Neither is true when the point itself is unusable.
func (s *PriceSyncService) saveHistoricalPoint(
	ctx context.Context,
	ticker string,
	p HistoricalPricePoint,
	quote PriceQuote,
	exc sql.NullString,
) (saved, skipped bool, err error) {
	confirmed, err := s.confirmedClose(ctx, ticker, p.Date)
	if err != nil || confirmed != nil {
		return false, confirmed != nil, err
	}
	price, parseErr := numeric.FromString(fmt.Sprintf("%g", p.Price))
	if parseErr == nil && price.IsPositive() {
		if _, err := s.stockPrices.Save(ctx, ticker, p.Date, price, quote.Currency, quote.Name, exc); err != nil {
			return false, false, fmt.Errorf("save historical %s %s: %w", ticker, p.Date.ISO(), err)
		}
		return true, false, nil
	}
	return false, false, nil
}

// depositPrefetchSpanDays bounds how far apart two deposit dates may sit and
// still share one request. The request itself reaches benchmarkDepositLookback
// further back than its first date (see prefetchBenchmarkDepositRanges), so the
// spacing budget is backfillWindowDays minus that prefix — which is what keeps
// the fetched span inside the row cap backfillWindowDays stands for. Widening
// the lookback narrows this automatically instead of silently truncating the
// earliest rows of the response.
const depositPrefetchSpanDays = backfillWindowDays - int(benchmarkDepositLookback/(24*time.Hour))

// depositPrefetchWindows groups sorted deposit dates into spans a single
// GetHistoricalRange call can cover. A window opens at the first ungrouped date
// and takes every later date within depositPrefetchSpanDays of it; windows
// holding a lone date are dropped, since one range call for one date saves
// nothing and the per-date path already handles it. This is what keeps the
// batching from degenerating into fetching years of daily closes for a handful
// of scattered dates: only dates that genuinely cluster share a request.
func depositPrefetchWindows(dates []datex.Date) [][]datex.Date {
	var windows [][]datex.Date
	for i := 0; i < len(dates); {
		limit := dates[i].Time.AddDate(0, 0, depositPrefetchSpanDays)
		j := i + 1
		for j < len(dates) && !dates[j].Time.After(limit) {
			j++
		}
		if j-i >= 2 {
			windows = append(windows, dates[i:j])
		}
		i = j
	}
	return windows
}

// prefetchBenchmarkDepositRanges fills clustered deposit dates with one
// GetHistoricalRange call per cluster instead of one GetHistoricalClose per date.
// Monthly deposits put ~3 dates in every 90-day window, and each saved call is a
// syncCallDelay the whole sync no longer pays. Dates with their own close on record
// are excluded first, so only holidays are requested again by a later sync.
//
// The fetched span reaches back benchmarkDepositLookback before the first missing
// date so a deposit that landed in a market closure has its walk-back candidates
// in the same response — syncCloseOnOrBefore then asks for that date alone and
// resolves the walk-back from cache.
// That prefix plus depositPrefetchSpanDays is exactly backfillWindowDays, so the
// request stays inside the row cap that constant stands for.
// The pass is an optimization, not a requirement: a failed range is logged and
// the per-date path still runs.
func (s *PriceSyncService) prefetchBenchmarkDepositRanges(
	ctx context.Context,
	ticker string,
	dates []datex.Date,
	preferredExchange string,
	quote PriceQuote,
	exc sql.NullString,
) (canceled bool) {
	for _, window := range depositPrefetchWindows(dates) {
		missing := make([]datex.Date, 0, len(window))
		for _, d := range window {
			confirmed, err := s.confirmedClose(ctx, ticker, d)
			if err != nil {
				log.Printf("price sync: %v", err)
				continue
			}
			if confirmed == nil {
				missing = append(missing, d)
			}
		}
		if len(missing) < 2 {
			continue
		}

		delay(ctx)
		if ctx.Err() != nil {
			return true
		}

		start := datex.FromTime(missing[0].Time.Add(-benchmarkDepositLookback))
		end := missing[len(missing)-1]
		points, err := s.client.GetHistoricalRange(ticker, start, end, preferredExchange)
		if err != nil {
			log.Printf("price sync: benchmark deposit range %s %s..%s: %v", ticker, start.ISO(), end.ISO(), err)
			continue
		}
		if ctx.Err() != nil {
			// The client takes no ctx, so a cancellation during the call lands here.
			// Saving now would fail once per row and log a burst of noise.
			return true
		}
		for _, p := range points {
			if _, _, err := s.saveHistoricalPoint(ctx, ticker, p, quote, exc); err != nil {
				log.Printf("price sync: %v", err)
			}
		}
	}
	return false
}

// confirmedClose returns the confirmed close for this exact date, if any. An older close
// never counts: only asking for the exact date tells a market holiday from a session
// that was never fetched, so a holiday costs one call on every sync.
func (s *PriceSyncService) confirmedClose(ctx context.Context, ticker string, date datex.Date) (*models.StockPrice, error) {
	cached, err := s.stockPrices.GetByTickerAndDate(ctx, ticker, date)
	if err != nil {
		return nil, fmt.Errorf("read historical %s %s: %w", ticker, date.ISO(), err)
	}
	if !standsAsClose(cached, s.now()) {
		return nil, nil
	}
	return cached, nil
}

// syncHistoricalDates returns the fixed 1y/6m/1m/1d checkpoints synced for every
// target (held stocks and benchmarks alike).
func (s *PriceSyncService) syncHistoricalDates(today datex.Date) []datex.Date {
	targetDates := computeTargetDates(today.Time)
	dates := make([]datex.Date, 0, len(targetDates))
	for _, label := range []string{"1y", "6m", "1m", "1d"} {
		dates = append(dates, datex.FromTime(targetDates[label]))
	}
	return dates
}

// benchmarkDepositDates returns every deposit date (prev-business-day adjusted),
// ascending — checkpoints only the dashboard benchmarks need. The first backs
// GetStockChangeSince's benchmark-vs-portfolio comparison; the rest back the
// timing-matched mode, which prices each deposit at its own date and reports nil
// unless every one of them is priceable, so the sparse 1y/6m/1m/1d checkpoints
// leave multi-year holes that maxBenchmarkPriceGap rejects. Held stocks need none
// of these, so they stay out of the base set.
//
// Dates are deduped against each other but deliberately NOT against the base
// checkpoints: SyncOnce counts unpriced dates from this list alone, and the cache
// check downstream makes the overlap free unless the date is a market holiday.
func (s *PriceSyncService) benchmarkDepositDates(ctx context.Context, today datex.Date) ([]datex.Date, error) {
	if s.deposits == nil {
		return nil, nil
	}
	deposits, err := s.deposits.ListAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("list deposits: %w", err)
	}

	seen := make(map[string]bool, len(deposits))
	dates := make([]datex.Date, 0, len(deposits))
	for _, d := range deposits {
		if d.DepositDate.Time.IsZero() || d.DepositDate.ISO() >= today.ISO() {
			continue
		}
		adjusted := datex.FromTime(prevBizDay(d.DepositDate.Time))
		if seen[adjusted.ISO()] {
			continue
		}
		seen[adjusted.ISO()] = true
		dates = append(dates, adjusted)
	}
	if len(dates) == 0 {
		return nil, nil
	}
	sort.Slice(dates, func(i, j int) bool { return dates[i].ISO() < dates[j].ISO() })
	return dates, nil
}

// syncCloseOnOrBefore puts the close for targetDate on record or, when the market
// was shut that day or is still trading, the last earlier close within benchmarkDepositLookback,
// stored under the date it traded on. priced reports whether a close now stands
// for the date; canceled reports that ctx ended. A close that cannot be found is
// logged and left absent, since an unpriced date is preferable to a price stored
// under a date the market never traded on.
func (s *PriceSyncService) syncCloseOnOrBefore(
	ctx context.Context,
	ticker string,
	targetDate datex.Date,
	preferredExchange string,
	quote PriceQuote,
	exc sql.NullString,
) (priced, canceled bool) {
	floor := targetDate.Time.Add(-benchmarkDepositLookback)
	for candidate := targetDate; !candidate.Time.Before(floor); candidate = datex.FromTime(prevBizDay(candidate.Time.AddDate(0, 0, -1))) {
		ok, canceled, fetchFailed := s.syncHistoricalClose(ctx, ticker, candidate, preferredExchange, quote, exc)
		if canceled {
			return false, true
		}
		if ok {
			return true, false
		}
		if fetchFailed {
			// A transport or storage failure is not evidence the market was shut.
			// Walking back on it would multiply calls against an API already
			// failing, so stop and let the next sync retry from the top.
			log.Printf("price sync: historical close %s %s: fetch failed, left unpriced", ticker, targetDate.ISO())
			return false, false
		}
	}

	log.Printf("price sync: historical close %s %s: no close within %d days, left unpriced",
		ticker, targetDate.ISO(), int(benchmarkDepositLookback.Hours()/24))
	return false, false
}

// syncHistoricalClose ensures one (ticker, date) close is on record: a date
// already confirmed is left alone (past data is immutable), otherwise the close is
// fetched and saved. A provisional quote stays in place when no close comes back.
// ok reports whether a close now stands for that exact date.
// canceled reports that ctx ended mid-call and the whole pass should stop.
// fetchFailed separates "the call or the save failed" from "the market has no
// close for that day" — it was shut, or its session is still open — which is the
// only outcome a walk-back should act on.
func (s *PriceSyncService) syncHistoricalClose(
	ctx context.Context,
	ticker string,
	targetDate datex.Date,
	preferredExchange string,
	quote PriceQuote,
	exc sql.NullString,
) (ok, canceled, fetchFailed bool) {
	confirmed, err := s.confirmedClose(ctx, ticker, targetDate)
	if err != nil {
		log.Printf("price sync: %v", err)
		return false, false, true
	}
	if confirmed != nil {
		// Preserve manual closes. An incompatible currency is not a holiday,
		// so an earlier price cannot make this date usable by the dashboard.
		if confirmed.Currency != quote.Currency {
			log.Printf("price sync: %s %s: cached %s close differs from %s quote", ticker, targetDate.ISO(), confirmed.Currency, quote.Currency)
			return false, false, true
		}
		return true, false, false
	}
	delay(ctx)
	if ctx.Err() != nil {
		return false, true, false
	}
	raw, histErr := s.client.GetHistoricalClose(ticker, targetDate, preferredExchange)
	if histErr != nil {
		return false, false, true
	}
	if raw <= 0 {
		// The market was shut that day (or KIS has no row for it) — the one case
		// worth walking back from.
		return false, false, false
	}
	pastClose, parseErr := numeric.FromString(fmt.Sprintf("%g", raw))
	if parseErr != nil || !pastClose.IsPositive() {
		return false, false, true
	}
	saved, err := s.stockPrices.Save(ctx, ticker, targetDate, pastClose, quote.Currency, quote.Name, exc)
	if err != nil {
		log.Printf("price sync: save historical %s: %v", ticker, err)
		return false, false, true
	}
	// While New York is still trading, the daily bar for that date is not a close yet.
	return standsAsClose(&saved, s.now()), false, false
}

type priceSyncTarget struct {
	ticker            string
	preferredExchange string
	stocks            []models.Stock
	depositDates      []datex.Date
}

func syncTargets(stocks []models.Stock, deposits []datex.Date) []priceSyncTarget {
	// Timing-matched dates take precedence for shared tickers, even when held.
	dates := make(map[string][]datex.Date)
	for _, b := range dashboardBenchmarks {
		dates[b.ticker] = deposits[:min(1, len(deposits))]
	}
	for _, b := range timingMatchedBenchmarks {
		dates[b.ticker] = deposits
	}

	benchmarks := slices.Concat(dashboardBenchmarks, timingMatchedBenchmarks)
	targets := make([]priceSyncTarget, 0, len(stocks)+len(benchmarks))
	// Prices are keyed by ticker even when multiple groups hold the stock.
	byTicker := make(map[string][]models.Stock, len(stocks))
	for _, st := range stocks {
		if _, seen := byTicker[st.Ticker]; !seen {
			targets = append(targets, priceSyncTarget{ticker: st.Ticker, depositDates: dates[st.Ticker]})
		}
		byTicker[st.Ticker] = append(byTicker[st.Ticker], st)
	}
	for i := range targets {
		target := &targets[i]
		target.stocks = byTicker[target.ticker]
		for _, st := range target.stocks {
			if st.Exchange == nil || *st.Exchange == "" {
				continue
			}
			exchange := models.LongExchangeCode(*st.Exchange)
			if target.preferredExchange != "" && target.preferredExchange != exchange {
				target.preferredExchange = "" // Conflicting hints: let the client resolve it.
				break
			}
			target.preferredExchange = exchange
		}
	}
	for _, b := range benchmarks {
		if _, seen := byTicker[b.ticker]; seen {
			continue
		}
		targets = append(targets, priceSyncTarget{
			ticker:            b.ticker,
			depositDates:      dates[b.ticker],
			preferredExchange: b.preferredExchange,
		})
		byTicker[b.ticker] = nil
	}
	return targets
}

func delay(ctx context.Context) {
	select {
	case <-time.After(syncCallDelay):
	case <-ctx.Done():
	}
}
