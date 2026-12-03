package services

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/toss"
	"github.com/shopspring/decimal"
)

var harvestSellFee = decimal.New(1, -3)

type HarvestReport struct {
	Account          string            `json:"account"`
	HeadroomKRW      int64             `json:"headroom_krw"`
	USDKRW           numeric.Decimal   `json:"usd_krw"`
	SellFeeRate      decimal.Decimal   `json:"sell_fee_rate"`
	QuantityDecimals int32             `json:"quantity_decimals"`
	HistoryTolerance decimal.Decimal   `json:"history_tolerance"`
	EstimateNotice   string            `json:"estimate_notice"`
	Symbols          []HarvestPosition `json:"symbols"`
}

type HarvestPosition struct {
	Symbol               string           `json:"symbol"`
	HeldQuantity         *decimal.Decimal `json:"held_quantity,omitempty"`
	HistoryQuantity      *decimal.Decimal `json:"history_quantity,omitempty"`
	AppliedSplits        []HarvestSplit   `json:"applied_splits,omitempty"`
	UnknownBasisQuantity *decimal.Decimal `json:"unknown_basis_quantity,omitempty"`
	LastPriceUSD         *decimal.Decimal `json:"last_price_usd,omitempty"`
	Status               string           `json:"status"`
	Reason               string           `json:"reason,omitempty"`
	Warning              string           `json:"warning,omitempty"`
	FIFO                 *HarvestEstimate `json:"fifo,omitempty"`
	MovingAverage        *HarvestEstimate `json:"moving_average,omitempty"`
}

type HarvestEstimate struct {
	Quantity          decimal.Decimal `json:"quantity"`
	GrossProceedsUSD  decimal.Decimal `json:"gross_proceeds_usd"`
	GrossProceedsKRW  decimal.Decimal `json:"gross_proceeds_krw"`
	NetProceedsUSD    decimal.Decimal `json:"net_proceeds_usd"`
	NetProceedsKRW    decimal.Decimal `json:"net_proceeds_krw"`
	CostBasisKRW      decimal.Decimal `json:"cost_basis_krw"`
	GainKRW           decimal.Decimal `json:"gain_krw"`
	UnusedHeadroomKRW decimal.Decimal `json:"unused_headroom_krw"`
}

type harvestFill struct {
	at       time.Time
	ordered  time.Time
	id       string
	quantity decimal.Decimal
	buy      bool
	costUSD  decimal.Decimal
}

// EstimateTaxHarvest uses the same independent headroom for each US symbol.
func EstimateTaxHarvest(ctx context.Context, broker *toss.Client, exim *EximClient, account, seq string, headroom int64, quantityDecimals int32, historyTolerance decimal.Decimal) (HarvestReport, error) {
	holdings, err := broker.GetHoldings(ctx, seq, "")
	if err != nil {
		return HarvestReport{}, fmt.Errorf("read holdings: %w", err)
	}
	rate, err := broker.GetUSDKRWRate(ctx)
	if err != nil {
		return HarvestReport{}, fmt.Errorf("read current USD/KRW: %w", err)
	}

	report := HarvestReport{
		Account: account, HeadroomKRW: headroom, USDKRW: rate,
		SellFeeRate: harvestSellFee, QuantityDecimals: quantityDecimals, HistoryTolerance: historyTolerance,
		EstimateNotice: "Estimates use buy fill-date FX, the latest Toss quote and USD/KRW, and an assumed sell commission. Actual settlement gains can exceed the supplied headroom.",
		Symbols:        []HarvestPosition{},
	}
	positions := harvestHoldings(holdings.Items)
	symbols := make([]string, 0, len(positions))
	for symbol := range positions {
		symbols = append(symbols, symbol)
	}
	slices.Sort(symbols)
	history := harvestRates{exim: exim, published: map[string]numeric.Decimal{}}
	for _, symbol := range symbols {
		if err := ctx.Err(); err != nil {
			return HarvestReport{}, fmt.Errorf("estimate tax harvest: %w", err)
		}
		position := positions[symbol]
		if position.Status == "" {
			estimateHarvestPosition(ctx, broker, seq, &history, &position, rate.Decimal, decimal.NewFromInt(headroom), quantityDecimals, historyTolerance)
		}
		report.Symbols = append(report.Symbols, position)
	}
	if err := ctx.Err(); err != nil {
		return HarvestReport{}, fmt.Errorf("estimate tax harvest: %w", err)
	}
	return report, nil
}

func harvestHoldings(holdings []toss.HoldingsItem) map[string]HarvestPosition {
	positions := map[string]HarvestPosition{}
	for _, holding := range holdings {
		if !strings.EqualFold(holding.MarketCountry, "US") {
			continue
		}
		symbol := strings.ToUpper(strings.TrimSpace(holding.Symbol))
		position := positions[symbol]
		if position.Status != "" {
			continue
		}
		position.Symbol = symbol
		qty, qtyErr := decimal.NewFromString(holding.Quantity)
		price, priceErr := decimal.NewFromString(holding.LastPrice)
		switch {
		case qtyErr == nil && qty.IsZero():
			continue
		case qtyErr != nil || qty.IsNegative() || symbol == "" || !strings.EqualFold(holding.Currency, "USD"):
			position.Status, position.Reason = "invalid_holding", "expected a US symbol with a positive quantity and USD currency"
		default:
			if position.HeldQuantity != nil {
				qty = position.HeldQuantity.Add(qty)
			}
			position.HeldQuantity = &qty
			if priceErr != nil || !price.IsPositive() || (position.LastPriceUSD != nil && !price.Equal(*position.LastPriceUSD)) {
				position.Status, position.Reason = "invalid_holding", "missing or inconsistent USD last price"
			} else {
				position.LastPriceUSD = &price
			}
		}
		positions[symbol] = position
	}
	return positions
}

func estimateHarvestPosition(ctx context.Context, broker *toss.Client, seq string, history *harvestRates, pos *HarvestPosition, rate, headroom decimal.Decimal, quantityDecimals int32, historyTolerance decimal.Decimal) {
	orders, err := broker.GetClosedOrders(ctx, seq, pos.Symbol)
	if err != nil {
		pos.Status, pos.Reason = "history_unavailable", err.Error()
		return
	}
	fills, err := harvestOrderFills(orders, pos.Symbol)
	if err != nil {
		pos.Status, pos.Reason = "invalid_history", err.Error()
		return
	}
	pos.AppliedSplits = adjustHarvestSplits(pos.Symbol, fills)
	qty, oversold, start := reconcileHarvestFills(fills)
	pos.HistoryQuantity = &qty
	excess := pos.HeldQuantity.Sub(qty)
	if oversold || !qty.IsPositive() || excess.IsNegative() || excess.GreaterThan(historyTolerance) {
		pos.Status = "history_mismatch"
		pos.Reason = "closed orders do not reconcile with holdings; history may omit fills, transfers or corporate actions"
		return
	}

	fifo, average, err := harvestBasis(ctx, history, fills[start:])
	if err != nil {
		pos.Status, pos.Reason = "basis_unavailable", err.Error()
		return
	}
	if excess.IsPositive() {
		pos.UnknownBasisQuantity = &excess
		pos.Warning = "Unexplained holding quantity has unknown basis and is excluded from both estimates. Its actual FIFO order may differ."
	}
	pos.Status = "estimated"
	pos.FIFO = sizeHarvest(fifo, *pos.LastPriceUSD, rate, headroom, quantityDecimals)
	pos.MovingAverage = sizeHarvest([]harvestLot{average}, *pos.LastPriceUSD, rate, headroom, quantityDecimals)
}

func harvestOrderFills(orders []toss.Order, symbol string) ([]harvestFill, error) {
	fills := make([]harvestFill, 0, len(orders))
	seen := make(map[string]bool)
	for _, order := range orders {
		execution := order.Execution
		quantity, err := decimal.NewFromString(execution.FilledQuantity)
		if err != nil || quantity.IsNegative() {
			return nil, fmt.Errorf("order has invalid filled quantity")
		}
		if quantity.IsZero() {
			continue
		}
		if order.OrderID == "" || seen[order.OrderID] || !strings.EqualFold(order.Symbol, symbol) ||
			!strings.EqualFold(order.Currency, "USD") || execution.FilledAt == nil || execution.FilledAt.IsZero() {
			return nil, fmt.Errorf("filled order has a duplicate or missing ID, incorrect symbol/currency, or missing fill time")
		}
		seen[order.OrderID] = true
		fill := harvestFill{at: *execution.FilledAt, ordered: order.OrderedAt, id: order.OrderID, quantity: quantity}
		switch order.Side {
		case "BUY":
			fill.buy = true
			amount, amountOK := harvestAmount(execution.FilledAmount)
			commission, commissionOK := harvestAmount(execution.Commission)
			if !amountOK || !amount.IsPositive() || !commissionOK {
				return nil, fmt.Errorf("buy fill lacks a valid USD amount or commission")
			}
			fill.costUSD = amount.Add(commission)
		case "SELL":
			// Only the sold quantity affects the remaining cost basis.
		default:
			return nil, fmt.Errorf("filled order has unknown side %q", order.Side)
		}
		fills = append(fills, fill)
	}
	slices.SortFunc(fills, func(a, b harvestFill) int {
		if cmp := a.at.Compare(b.at); cmp != 0 {
			return cmp
		}
		if cmp := a.ordered.Compare(b.ordered); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.id, b.id)
	})
	for i := 1; i < len(fills); i++ {
		previous, current := fills[i-1], fills[i]
		if current.at.Equal(previous.at) && current.buy != previous.buy {
			return nil, fmt.Errorf("buy and sell share a fill timestamp; their basis depends on the unavailable execution order")
		}
	}
	return fills, nil
}

func harvestAmount(raw *string) (decimal.Decimal, bool) {
	if raw == nil {
		return decimal.Zero, false
	}
	amount, err := decimal.NewFromString(*raw)
	return amount, err == nil && !amount.IsNegative()
}

func reconcileHarvestFills(fills []harvestFill) (quantity decimal.Decimal, oversold bool, start int) {
	quantity = decimal.Zero
	for i, fill := range fills {
		if fill.buy {
			quantity = quantity.Add(fill.quantity)
		} else {
			quantity = quantity.Sub(fill.quantity)
			oversold = oversold || quantity.IsNegative()
			if quantity.IsZero() {
				start = i + 1
			}
		}
	}
	return quantity, oversold, start
}

type harvestRates struct {
	exim      *EximClient
	published map[string]numeric.Decimal
}

func (h *harvestRates) forFill(ctx context.Context, at time.Time) (decimal.Decimal, error) {
	date := at.In(ktime.KST)
	for offset := 0; offset < 7; offset++ {
		key := date.AddDate(0, 0, -offset).Format("20060102")
		rate, ok := h.published[key]
		if !ok {
			var err error
			rate, err = h.exim.FetchPublishedUSDRate(ctx, key)
			if err != nil {
				return decimal.Zero, fmt.Errorf("get historical buy rate: %w", err)
			}
			h.published[key] = rate
		}
		if rate.IsPositive() {
			return rate.Decimal, nil
		}
	}
	return decimal.Zero, fmt.Errorf("no EXIM USD/KRW publication in the seven days through %s KST", date.Format(time.DateOnly))
}
