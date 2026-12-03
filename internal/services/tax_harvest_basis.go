package services

import (
	"context"
	"fmt"
	"math/big"

	"github.com/shopspring/decimal"
)

type harvestLot struct {
	quantity decimal.Decimal
	unitCost *big.Rat
}

func harvestBasis(ctx context.Context, history *harvestRates, fills []harvestFill) ([]harvestLot, harvestLot, error) {
	var lots []harvestLot
	avg := harvestLot{quantity: decimal.Zero, unitCost: new(big.Rat)}
	for _, fill := range fills {
		if fill.buy {
			rate, err := history.forFill(ctx, fill.at)
			if err != nil {
				return nil, harvestLot{}, fmt.Errorf("value buy fill: %w", err)
			}
			cost := fill.costUSD.Mul(rate).Rat()
			unit := new(big.Rat).Quo(cost, fill.quantity.Rat())
			lots = append(lots, harvestLot{quantity: fill.quantity, unitCost: unit})

			priorCost := new(big.Rat).Mul(avg.unitCost, avg.quantity.Rat())
			avg.quantity = avg.quantity.Add(fill.quantity)
			avg.unitCost.Add(priorCost, cost).Quo(avg.unitCost, avg.quantity.Rat())
		} else {
			avg.quantity = avg.quantity.Sub(fill.quantity)
			remaining := fill.quantity
			for remaining.IsPositive() {
				consumed := decimal.Min(remaining, lots[0].quantity)
				lots[0].quantity = lots[0].quantity.Sub(consumed)
				if lots[0].quantity.IsZero() {
					lots = lots[1:]
				}
				remaining = remaining.Sub(consumed)
			}
		}
	}
	return lots, avg, nil
}

// sizeHarvest finds the greatest positive gain under the cap on the allowed
// quantity grid. Gain is linear within each lot, but it can fall across
// higher-cost lots, so each segment must be checked.
func sizeHarvest(lots []harvestLot, price, fx, capKRW decimal.Decimal, scale int32) *HarvestEstimate {
	netUSD := price.Mul(decimal.NewFromInt(1).Sub(harvestSellFee))
	netKRW := netUSD.Mul(fx)
	capRat := capKRW.Rat()
	start, bestQty := decimal.Zero, decimal.Zero
	gainAtStart, bestGain := new(big.Rat), new(big.Rat)

	for _, lot := range lots {
		end := start.Add(lot.quantity)
		slope := new(big.Rat).Sub(netKRW.Rat(), lot.unitCost)
		qty, exists := harvestSegmentQuantity(start, end, gainAtStart, slope, capRat, scale)
		if exists {
			gain := new(big.Rat).Mul(slope, qty.Sub(start).Rat())
			gain.Add(gain, gainAtStart)
			if gain.Cmp(bestGain) > 0 && gain.Cmp(capRat) <= 0 {
				bestQty, bestGain = qty, gain
			}
		}
		gainAtStart.Add(gainAtStart, new(big.Rat).Mul(slope, lot.quantity.Rat()))
		start = end
	}

	net := bestQty.Mul(netKRW)
	cost := new(big.Rat).Sub(net.Rat(), bestGain)
	const moneyPrecision = 8
	return &HarvestEstimate{
		Quantity:          bestQty,
		GrossProceedsUSD:  bestQty.Mul(price).Round(moneyPrecision),
		GrossProceedsKRW:  bestQty.Mul(price).Mul(fx).Round(moneyPrecision),
		NetProceedsUSD:    bestQty.Mul(netUSD).Round(moneyPrecision),
		NetProceedsKRW:    net.Round(moneyPrecision),
		CostBasisKRW:      decimal.NewFromBigRat(cost, moneyPrecision),
		GainKRW:           decimal.NewFromBigRat(bestGain, moneyPrecision),
		UnusedHeadroomKRW: decimal.NewFromBigRat(new(big.Rat).Sub(capRat, bestGain), moneyPrecision),
	}
}

func harvestSegmentQuantity(start, end decimal.Decimal, startGain, slope, capKRW *big.Rat, scale int32) (decimal.Decimal, bool) {
	// Include both segment endpoints if they lie on the quantity grid.
	factor := decimal.New(1, scale)
	low := start.Mul(factor).Ceil()
	high := end.Mul(factor).Floor()
	if low.GreaterThan(high) {
		return decimal.Zero, false
	}
	if slope.Sign() == 0 {
		return low.Shift(-scale), true
	}

	// Intersection with the cap, expressed in quantity-grid units.
	cross := new(big.Rat).Sub(capKRW, startGain)
	cross.Quo(cross, slope).Add(cross, start.Rat()).Mul(cross, factor.Rat())
	if slope.Sign() > 0 {
		floor := new(big.Int).Div(cross.Num(), cross.Denom())
		qty := decimal.Min(high, decimal.NewFromBigInt(floor, 0))
		return qty.Shift(-scale), qty.GreaterThanOrEqual(low)
	}

	// For a falling segment, the first quantity below the cap gives its
	// greatest admissible gain. Ceiling(x) = -floor(-x).
	ceil := new(big.Int).Neg(cross.Num())
	ceil.Div(ceil, cross.Denom()).Neg(ceil)
	qty := decimal.Max(low, decimal.NewFromBigInt(ceil, 0))
	return qty.Shift(-scale), qty.LessThanOrEqual(high)
}
