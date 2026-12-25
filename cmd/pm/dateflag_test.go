package main

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/services"
)

// One digit too many must not select the date its first ten characters spell (#253).
func TestDateFlagsRejectExtraCharacters(t *testing.T) {
	ctx := context.Background()
	c := newStockContainer(t)
	c.PriceSync = services.NewPriceSyncService(nil, c.StockPrices, c.Stocks, c.Deposits)
	day := datex.New(2026, 1, 20)
	if _, err := c.StockPrices.Save(ctx, "AAPL", day, mustDec(t, "100"), "USD", "Apple", sql.NullString{}); err != nil {
		t.Fatalf("seed price: %v", err)
	}
	deposit, err := c.Deposits.Create(ctx, mustDec(t, "1000"), day, sql.NullString{})
	if err != nil {
		t.Fatalf("seed deposit: %v", err)
	}

	const bad = "2026-01-201"
	cases := []struct {
		name string
		run  func(context.Context, *container.Container, []string) error
		args []string
	}{
		{"price list from", runPrice, []string{"list", "-ticker", "AAPL", "-from", bad}},
		{"price list to", runPrice, []string{"list", "-ticker", "AAPL", "-to", bad}},
		{"price set", runPrice, []string{"set", "-ticker", "AAPL", "-price", "105", "-date", bad}},
		{"price delete", runPrice, []string{"delete", "-ticker", "AAPL", "-date", bad}},
		{"deposit add", runDeposit, []string{"add", "-amount", "500", "-date", bad}},
		{"deposit update", runDeposit, []string{"update", "-id", deposit.ID.String(), "-amount", "7", "-date", bad}},
		// The end precedes the start, so a value cut to a valid date fails before any broker call.
		{"backfill from", runPriceBackfill, []string{"-ticker", "AAPL", "-from", bad, "-to", "2026-01-01"}},
		{"backfill to", runPriceBackfill, []string{"-ticker", "AAPL", "-from", "2026-02-01", "-to", bad}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.run(ctx, c, tc.args); err == nil || !strings.Contains(err.Error(), "cannot parse date") {
				t.Errorf("err = %v, want a date parse error", err)
			}
		})
	}

	sp, err := c.StockPrices.GetByTickerAndDate(ctx, "AAPL", day)
	if err != nil || sp == nil || sp.Price.String() != "100" {
		t.Errorf("close = %+v (err %v), want it unchanged at 100", sp, err)
	}
	if d, err := c.Deposits.GetByID(ctx, deposit.ID); err != nil || d == nil || d.Amount.String() != "1000" {
		t.Errorf("deposit = %+v (err %v), want it unchanged at 1000", d, err)
	}
}
