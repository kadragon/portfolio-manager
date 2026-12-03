package services

import (
	"math/big"
	"testing"

	"github.com/shopspring/decimal"
)

func TestSizeHarvest(t *testing.T) {
	// At a $10 price and FX of 100, each share yields 999 KRW net.
	for _, tc := range []struct {
		name      string
		lots      []harvestLot
		cap       int64
		scale     int32
		qty, gain string
	}{
		{"larger gain after descending to cap", []harvestLot{testHarvestLot("2", 899), testHarvestLot("2", 1029)}, 175, 0, "3", "170"},
		{"profits after an initial loss", []harvestLot{testHarvestLot("1", 1149), testHarvestLot("2", 799)}, 100, 0, "2", "50"},
		{"fractional lot boundary", []harvestLot{testHarvestLot("0.25", 899), testHarvestLot("1", 949)}, 50, 0, "0", "0"},
		{"fractional target", []harvestLot{testHarvestLot("0.25", 899), testHarvestLot("1", 949)}, 50, 2, "0.75", "50"},
		{"fractional rounding under cap", []harvestLot{testHarvestLot("1", 699)}, 100, 2, "0.33", "99"},
		{"no positive gain", []harvestLot{testHarvestLot("2", 1099)}, 150, 0, "0", "0"},
		{"smallest quantity for tied gain", []harvestLot{testHarvestLot("1", 899), testHarvestLot("2", 999)}, 200, 0, "1", "100"},
		{"cap above holding", []harvestLot{testHarvestLot("2", 899)}, 500, 0, "2", "200"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := sizeHarvest(tc.lots, decimal.NewFromInt(10), decimal.NewFromInt(100), decimal.NewFromInt(tc.cap), tc.scale)
			if got.Quantity.String() != tc.qty || got.GainKRW.String() != tc.gain {
				t.Fatalf("got quantity %s gain %s, want quantity %s gain %s", got.Quantity, got.GainKRW, tc.qty, tc.gain)
			}
		})
	}
}

func testHarvestLot(qty string, unitCost int64) harvestLot {
	return harvestLot{quantity: decimal.RequireFromString(qty), unitCost: big.NewRat(unitCost, 1)}
}

func TestReconcileHarvestFillsDetectsEarlierShortfall(t *testing.T) {
	qty, oversold, _ := reconcileHarvestFills([]harvestFill{
		{quantity: decimal.NewFromInt(2)},
		{buy: true, quantity: decimal.NewFromInt(3)},
	})
	if qty.String() != "1" || !oversold {
		t.Fatalf("got quantity %s and oversold=%v", qty, oversold)
	}
}
