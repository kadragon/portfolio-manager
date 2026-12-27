package services

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/repositories"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

// PortfolioService aggregates portfolio data across groups, stocks, and holdings.
type PortfolioService struct {
	groups       *repositories.GroupRepository
	stocks       *repositories.StockRepository
	holdings     *repositories.HoldingRepository
	accounts     *repositories.AccountRepository
	deposits     *repositories.DepositRepository
	priceService *PriceService
	exchangeRate *ExchangeRateService
}

// NewPortfolioService builds a PortfolioService.
// exchangeRate may be nil; USD holdings are then valued at zero KRW.
func NewPortfolioService(
	groups *repositories.GroupRepository,
	stocks *repositories.StockRepository,
	holdings *repositories.HoldingRepository,
	accounts *repositories.AccountRepository,
	deposits *repositories.DepositRepository,
	priceService *PriceService,
	exchangeRate *ExchangeRateService,
) *PortfolioService {
	return &PortfolioService{
		groups:       groups,
		stocks:       stocks,
		holdings:     holdings,
		accounts:     accounts,
		deposits:     deposits,
		priceService: priceService,
		exchangeRate: exchangeRate,
	}
}

// GetPortfolioSummary computes a full portfolio summary using DB-cached prices.
// Pass includeChangeRates=false to skip per-stock historical price lookups. An
// unknown benchmark mode is rejected rather than defaulted, so a typo cannot
// silently return lump-sum numbers under a timing-matched label.
func (s *PortfolioService) GetPortfolioSummary(ctx context.Context, includeChangeRates bool, mode BenchmarkMode) (*models.PortfolioSummary, error) {
	if mode != BenchmarkModeLumpSum && mode != BenchmarkModeTimingMatched {
		return nil, fmt.Errorf("unknown benchmark mode %q", mode)
	}

	groups, err := s.groups.ListAll(ctx)
	if err != nil {
		return nil, err
	}

	allStocks, err := s.stocks.ListAll(ctx)
	if err != nil {
		return nil, err
	}

	aggregated, err := s.holdings.GetAggregatedByStock(ctx)
	if err != nil {
		return nil, err
	}

	stocksByGroup := make(map[uuidx.UUID][]models.Stock)
	for _, stock := range allStocks {
		stocksByGroup[stock.GroupID] = append(stocksByGroup[stock.GroupID], stock)
	}

	// usdKRW is fetched lazily on the first USD holding so KRW-only portfolios
	// avoid a cold EXIM lookup. Result (incl. nil) is memoized across the loop.
	var usdKRW *numeric.Decimal
	usdKRWFetched := false
	resolveUSDKRW := func() *numeric.Decimal {
		if !usdKRWFetched {
			usdKRWFetched = true
			if s.exchangeRate != nil {
				if r := s.exchangeRate.GetUSDKRW(); r.IsPositive() {
					usdKRW = &r
				}
			}
		}
		return usdKRW
	}
	pairs := make([]models.GroupHoldingPair, 0)
	totalStockValue := numeric.Zero

	for _, group := range groups {
		for _, stock := range stocksByGroup[group.ID] {
			qty, ok := aggregated[stock.ID]
			if !ok || qty.IsZero() {
				continue
			}
			latest, err := s.priceService.LatestPrice(ctx, stock.Ticker)
			if err != nil {
				return nil, fmt.Errorf("read price for %s: %w", stock.Ticker, err)
			}
			price, currency, name := priceFields(latest)
			if name == "" {
				name = stock.Name
			}
			holdingValue := numeric.Wrap(qty.Mul(price.Decimal))

			var valueKRW *numeric.Decimal
			if currency == "USD" {
				rate := resolveUSDKRW()
				if rate == nil {
					v := numeric.Zero
					valueKRW = &v
				} else {
					v := numeric.Wrap(holdingValue.Mul(rate.Decimal))
					valueKRW = &v
				}
			} else {
				v := holdingValue
				valueKRW = &v
			}

			totalStockValue = numeric.Wrap(totalStockValue.Add(valueKRW.Decimal))

			var changeRates map[string]numeric.Decimal
			if includeChangeRates {
				changeRates = s.priceService.GetStockChangeRates(
					ctx, stock.Ticker,
					[]string{"1y", "6m", "1m", "1d"},
				)
			}

			pairs = append(pairs, models.GroupHoldingPair{
				Group: group,
				Holding: models.StockHoldingWithPrice{
					Stock:       stock,
					Quantity:    qty,
					Price:       price,
					Currency:    currency,
					Name:        name,
					ValueKRW:    valueKRW,
					ChangeRates: changeRates,
				},
			})
		}
	}

	sort.Slice(pairs, func(i, j int) bool {
		vi, vj := numeric.Zero, numeric.Zero
		if pairs[i].Holding.ValueKRW != nil {
			vi = *pairs[i].Holding.ValueKRW
		}
		if pairs[j].Holding.ValueKRW != nil {
			vj = *pairs[j].Holding.ValueKRW
		}
		return vi.GreaterThan(vj.Decimal)
	})

	totalCash := numeric.Zero
	accs, err := s.accounts.ListAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("list accounts: %w", err)
	}
	for _, a := range accs {
		totalCash = numeric.Wrap(totalCash.Add(a.CashBalance.Decimal))
	}

	totalInvested := numeric.Zero
	deposits, err := s.deposits.ListAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("list deposits: %w", err)
	}
	// Only cash flows effective as of today belong in either return calculation.
	today := datex.FromTime(ktime.NowKST())
	deposits = slices.DeleteFunc(deposits, func(d models.Deposit) bool {
		return d.DepositDate.ISO() > today.ISO()
	})
	for _, d := range deposits {
		totalInvested = numeric.Wrap(totalInvested.Add(d.Amount.Decimal))
	}
	firstDate, err := s.deposits.GetFirstDepositDate(ctx)
	if err != nil {
		return nil, fmt.Errorf("get first deposit date: %w", err)
	}

	if len(deposits) == 0 {
		firstDate = nil
	}

	totalAssets := numeric.Wrap(totalStockValue.Add(totalCash.Decimal))

	var returnRate *numeric.Decimal
	var annualizedReturn *numeric.Decimal
	if totalInvested.IsPositive() {
		r := numeric.Wrap(totalAssets.Sub(totalInvested.Decimal).Div(totalInvested.Decimal).Mul(hundred.Decimal))
		returnRate = &r

		if firstDate != nil {
			daysElapsed := datex.DaysBetween(*firstDate, today)
			if daysElapsed > 0 {
				ratio, _ := totalAssets.Div(totalInvested.Decimal).Float64()
				annualizedRatio := math.Pow(ratio, 365.0/float64(daysElapsed))
				// A short history can overflow the annualized percentage. Only a flat return should report zero.
				if ar, err := numeric.FromString(fmt.Sprintf("%.10f", (annualizedRatio-1)*100)); err == nil {
					annualizedReturn = &ar
				}
			}
		}
	}

	var benchmarkReturns []models.BenchmarkReturn
	if mode == BenchmarkModeTimingMatched {
		benchmarkReturns = s.computeTimingMatchedBenchmarkReturns(ctx, returnRate, deposits)
	} else {
		benchmarkReturns = s.computeBenchmarkReturns(ctx, returnRate, firstDate)
	}
	benchmarkAverage, benchmarkAverageDiff := computeBenchmarkAverage(returnRate, benchmarkReturns)
	benchmarkAvailable := 0
	for _, b := range benchmarkReturns {
		if b.ReturnRate != nil {
			benchmarkAvailable++
		}
	}

	return &models.PortfolioSummary{
		Holdings:                pairs,
		TotalValue:              totalStockValue,
		TotalStockValue:         totalStockValue,
		TotalCashBalance:        totalCash,
		TotalAssets:             totalAssets,
		TotalInvested:           totalInvested,
		ReturnRate:              returnRate,
		FirstDepositDate:        firstDate,
		AnnualizedReturnRate:    annualizedReturn,
		USDKRWRate:              usdKRW,
		BenchmarkReturns:        benchmarkReturns,
		BenchmarkAverageReturn:  benchmarkAverage,
		BenchmarkAverageDiff:    benchmarkAverageDiff,
		BenchmarkAvailableCount: benchmarkAvailable,
		BenchmarkMode:           string(mode),
	}, nil
}

// computeTimingMatchedBenchmarkReturns replays every deposit into each benchmark
// at that deposit's own date and values the accumulated units at the current
// price, yielding a money-weighted return comparable with the portfolio's
// (totalAssets − totalInvested) / totalInvested.
//
// A benchmark reports nil unless EVERY deposit could be priced: skipping the
// deposits with no cached close that far back would shrink the invested base and
// silently overstate the benchmark.
func (s *PortfolioService) computeTimingMatchedBenchmarkReturns(ctx context.Context, portfolioReturn *numeric.Decimal, deposits []models.Deposit) []models.BenchmarkReturn {
	results := make([]models.BenchmarkReturn, 0, len(timingMatchedBenchmarks))
	for _, b := range timingMatchedBenchmarks {
		var rate *numeric.Decimal
		if len(deposits) > 0 {
			rate = s.timingMatchedReturn(ctx, b.ticker, deposits)
		}
		var diff *numeric.Decimal
		if rate != nil && portfolioReturn != nil {
			d := numeric.Wrap(portfolioReturn.Sub(rate.Decimal))
			diff = &d
		}
		results = append(results, models.BenchmarkReturn{
			Label:      b.label,
			Ticker:     b.ticker,
			ReturnRate: rate,
			Difference: diff,
		})
	}
	return results
}

// timingMatchedReturn is the per-benchmark simulation behind
// computeTimingMatchedBenchmarkReturns; nil means "not fully priceable".
func (s *PortfolioService) timingMatchedReturn(ctx context.Context, ticker string, deposits []models.Deposit) *numeric.Decimal {
	currentPrice, currency, _ := s.priceService.GetStockPrice(ctx, ticker)
	if currency != "KRW" || !currentPrice.IsPositive() {
		return nil
	}

	units := numeric.Zero
	invested := numeric.Zero
	for _, d := range deposits {
		invested = numeric.Wrap(invested.Add(d.Amount.Decimal))
		if d.Amount.IsZero() {
			// Nothing to replay, and no price lookup to risk failing on.
			continue
		}
		close := s.priceService.getOnOrBefore(ctx, ticker, d.DepositDate)
		if close == nil || close.Currency != currency || staleBenchmarkPrice(close.PriceDate, d.DepositDate) {
			return nil
		}
		// A negative amount (withdrawal/correction) sells units at that date's
		// price rather than only shrinking the base: keeping the units while the
		// denominator drops would fabricate benchmark return out of a withdrawal.
		units = numeric.Wrap(units.Add(d.Amount.Div(close.Price.Decimal)))
	}
	if !invested.IsPositive() {
		return nil
	}

	finalValue := numeric.Wrap(units.Mul(currentPrice.Decimal))
	rate := numeric.Wrap(finalValue.Sub(invested.Decimal).Div(invested.Decimal).Mul(hundred.Decimal))
	return &rate
}

// maxBenchmarkPriceGap bounds how far before a deposit date a cached close may
// sit and still stand in for it. Price history is stored as sparse checkpoints
// (1y/6m/1m/1d, plus each deposit date for the benchmarks), not a daily series,
// so an unbounded on-or-before lookup can price a deposit off a close years
// earlier and still report the result as timing-matched. A month of slack
// tolerates ordinary checkpoint spacing — including a deposit-date close pushed
// back a few days by a market holiday — while rejecting the multi-year holes a
// DB synced before deposit-date checkpoints existed still carries.
const maxBenchmarkPriceGap = 31 * 24 * time.Hour

// staleBenchmarkPrice reports whether the close found for depositDate sits too
// far in the past to represent it. A zero priceDate is treated as stale: an
// unknown gap is not a small one.
func staleBenchmarkPrice(priceDate, depositDate datex.Date) bool {
	if priceDate.Time.IsZero() {
		return true
	}
	return depositDate.Time.Sub(priceDate.Time) > maxBenchmarkPriceGap
}

func (s *PortfolioService) computeBenchmarkReturns(ctx context.Context, portfolioReturn *numeric.Decimal, startDate *datex.Date) []models.BenchmarkReturn {
	results := make([]models.BenchmarkReturn, 0, len(dashboardBenchmarks))
	// Benchmark ReturnRate only needs a start date; the
	// portfolio-vs-benchmark Difference additionally needs the portfolio return.
	// So show benchmark rates even when portfolioReturn is nil (e.g. deposits net
	// to zero), just without the diff column.
	if startDate == nil {
		for _, b := range dashboardBenchmarks {
			results = append(results, models.BenchmarkReturn{Label: b.label, Ticker: b.ticker})
		}
		return results
	}
	for _, b := range dashboardBenchmarks {
		benchmarkReturn := s.priceService.GetStockChangeSince(ctx, b.ticker, *startDate)
		var diff *numeric.Decimal
		if benchmarkReturn != nil && portfolioReturn != nil {
			d := numeric.Wrap(portfolioReturn.Sub(benchmarkReturn.Decimal))
			diff = &d
		}
		results = append(results, models.BenchmarkReturn{
			Label:      b.label,
			Ticker:     b.ticker,
			ReturnRate: benchmarkReturn,
			Difference: diff,
		})
	}
	return results
}

func computeBenchmarkAverage(portfolioReturn *numeric.Decimal, benchmarks []models.BenchmarkReturn) (*numeric.Decimal, *numeric.Decimal) {
	if portfolioReturn == nil {
		return nil, nil
	}
	sum := numeric.Zero
	count := int64(0)
	for _, b := range benchmarks {
		if b.ReturnRate == nil {
			continue
		}
		sum = numeric.Wrap(sum.Add(b.ReturnRate.Decimal))
		count++
	}
	if count == 0 {
		return nil, nil
	}
	divisor := numeric.FromInt(count)
	avg := numeric.Wrap(sum.Div(divisor.Decimal))
	diff := numeric.Wrap(portfolioReturn.Sub(avg.Decimal))
	return &avg, &diff
}

var hundred, _ = numeric.FromString("100")
