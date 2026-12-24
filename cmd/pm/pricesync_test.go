package main

import (
	"context"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/services"
)

// A sync that cannot read its work list refreshed nothing, so the command must fail
// rather than print a status that reads as a finished run.
func TestPriceSyncFailsWhenDatabaseReadFails(t *testing.T) {
	c := newStockContainer(t)
	c.PriceSync = services.NewPriceSyncService(closedDayClient{}, c.StockPrices, c.Stocks, c.Deposits)
	if err := c.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}

	var err error
	printed := captureStdout(t, func() { err = runPriceSync(context.Background(), c, nil) })
	if err == nil {
		t.Error("runPriceSync error = nil with an unreadable database, want an error")
	}
	if printed != "" {
		t.Errorf("printed %q, want no status", printed)
	}
}

func TestPriceSyncReport(t *testing.T) {
	tests := []struct {
		name   string
		result services.SyncResult
		want   string
	}{
		{"complete", services.SyncResult{}, "synced"},
		{"unpriced benchmark date", services.SyncResult{UnpricedBenchmarkDates: 1}, "synced_incomplete"},
		{"unsaved current price", services.SyncResult{UnsavedPrices: 2}, "synced_incomplete"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := priceSyncReport(tt.result)
			if got["status"] != tt.want {
				t.Errorf("status = %v, want %s", got["status"], tt.want)
			}
			if got["unsaved_prices"] != tt.result.UnsavedPrices {
				t.Errorf("unsaved_prices = %v, want %d", got["unsaved_prices"], tt.result.UnsavedPrices)
			}
		})
	}
}
