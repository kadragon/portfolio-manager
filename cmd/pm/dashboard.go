package main

import (
	"context"
	"flag"
	"fmt"
	"sort"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/services"
)

// sortableDashboardKeys are the -sort values accepted by runDashboard, mapped
// to how each row's sort key is read off a GroupHoldingPair.
var sortableDashboardKeys = map[string]bool{"value": true, "1d": true, "1m": true, "6m": true, "1y": true}

// runDashboard prints the portfolio summary.
func runDashboard(ctx context.Context, c *container.Container, args []string) error {
	fs := flag.NewFlagSet("pm dashboard", flag.ExitOnError)
	noChangeRates := fs.Bool("no-change-rates", false, "skip benchmark change-rate computation (faster)")
	sortKey := fs.String("sort", "", "sort holdings by {value,1d,1m,6m,1y}, best first (default: unsorted)")
	asc := fs.Bool("asc", false, "with -sort, order ascending (worst first) instead of descending")
	benchmarkMode := fs.String("benchmark-mode", string(services.BenchmarkModeLumpSum),
		"benchmark basis: lump-sum (price return since first deposit) or timing-matched (money-weighted over every deposit, KRW-listed proxies)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	mode := services.BenchmarkMode(*benchmarkMode)
	if mode != services.BenchmarkModeLumpSum && mode != services.BenchmarkModeTimingMatched {
		return fmt.Errorf("invalid -benchmark-mode %q: must be lump-sum or timing-matched", *benchmarkMode)
	}
	if *sortKey != "" && !sortableDashboardKeys[*sortKey] {
		return fmt.Errorf("invalid -sort %q: must be one of value, 1d, 1m, 6m, 1y", *sortKey)
	}
	if *sortKey != "" && *sortKey != "value" && *noChangeRates {
		return fmt.Errorf("-sort %q requires change rates: drop -no-change-rates", *sortKey)
	}
	if *asc && *sortKey == "" {
		return fmt.Errorf("-asc requires -sort to be specified")
	}

	summary, err := c.Portfolio.GetPortfolioSummary(ctx, !*noChangeRates, mode)
	if err != nil {
		return fmt.Errorf("portfolio summary: %w", err)
	}
	if *sortKey != "" {
		sortDashboardHoldings(summary.Holdings, *sortKey, *asc)
	}
	return printJSON(summary)
}

// sortDashboardHoldings orders holdings in place by sortKey, best-first unless
// asc is set. Rows missing the requested value (nil ValueKRW, absent change-rate
// period) sort last regardless of direction — GetStockChangeRates omits a period
// key entirely when no cached price reaches that far back, so a ticker held less
// than a year sorts last under -sort 1y rather than as a flat 0.
func sortDashboardHoldings(holdings []models.GroupHoldingPair, sortKey string, asc bool) {
	keyOf := func(h models.GroupHoldingPair) (numeric.Decimal, bool) {
		if sortKey == "value" {
			if h.Holding.ValueKRW == nil {
				return numeric.Zero, false
			}
			return *h.Holding.ValueKRW, true
		}
		rate, ok := h.Holding.ChangeRates[sortKey]
		return rate, ok
	}

	sort.SliceStable(holdings, func(i, j int) bool {
		vi, oki := keyOf(holdings[i])
		vj, okj := keyOf(holdings[j])
		if oki != okj {
			return oki // present values sort before missing ones
		}
		if !oki {
			return false
		}
		if asc {
			return vi.Cmp(vj.Decimal) < 0
		}
		return vi.Cmp(vj.Decimal) > 0
	})
}
