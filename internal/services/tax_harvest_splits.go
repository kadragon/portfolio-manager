package services

import (
	"time"

	"github.com/shopspring/decimal"
)

type HarvestSplit struct {
	EffectiveAt time.Time       `json:"effective_at"`
	Ratio       decimal.Decimal `json:"ratio"`
}

// Use midnight US Eastern on the first day of post-split trading as the cutoff.
var harvestSplits = map[string][]HarvestSplit{
	// https://www.schwabassetmanagement.com/products/schd
	"SCHD": {{EffectiveAt: time.Date(2024, time.October, 11, 4, 0, 0, 0, time.UTC), Ratio: decimal.NewFromInt(3)}},
}

func adjustHarvestSplits(symbol string, fills []harvestFill) []HarvestSplit {
	var applied []HarvestSplit
	for _, split := range harvestSplits[symbol] {
		if len(fills) == 0 || !fills[0].at.Before(split.EffectiveAt) {
			continue
		}
		// Fills are sorted by execution time. Keep the buy amount, commission,
		// and FX date so the lot's unit cost falls by the same ratio.
		for i := range fills {
			if !fills[i].at.Before(split.EffectiveAt) {
				break
			}
			fills[i].quantity = fills[i].quantity.Mul(split.Ratio)
		}
		applied = append(applied, split)
	}
	return applied
}
