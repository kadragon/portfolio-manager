package main

import (
	"context"
	"fmt"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/services"
)

// runPriceSync replaces the removed 15-minute background ticker: it runs one
// price-sync pass on demand. The command fails when the pass could not list what
// to refresh or was interrupted; per-ticker failures do not fail it. The
// reported status distinguishes a complete run from one that could not store a
// fetched current price, or that left benchmark deposit dates unpriced, which
// silently blanks the timing-matched dashboard comparison.
func runPriceSync(ctx context.Context, c *container.Container, _ []string) error {
	if c.PriceSync == nil {
		return fmt.Errorf("KIS price sync service not configured (.env KIS_APP_KEY/KIS_APP_SECRET)")
	}
	result, err := c.PriceSync.SyncOnce(ctx)
	if err != nil {
		return fmt.Errorf("price sync: %w", err)
	}
	return printJSON(priceSyncReport(result))
}

// priceSyncReport is the JSON a finished pass prints.
func priceSyncReport(result services.SyncResult) map[string]any {
	status := "synced"
	if result.UnpricedBenchmarkDates > 0 || result.UnsavedPrices > 0 {
		status = "synced_incomplete"
	}
	return map[string]any{
		"status":                   status,
		"unpriced_benchmark_dates": result.UnpricedBenchmarkDates,
		"unsaved_prices":           result.UnsavedPrices,
	}
}
