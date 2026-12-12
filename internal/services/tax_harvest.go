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
	Account           string            `json:"account"`
	HeadroomKRW       int64             `json:"headroom_krw"`
	USDKRW            numeric.Decimal   `json:"usd_krw"`
	SellFeeRate       decimal.Decimal   `json:"sell_fee_rate"`
	QuantityDecimals  int32             `json:"quantity_decimals"`
	HistoryTolerance  decimal.Decimal   `json:"history_tolerance"`
	RecommendedMethod string            `json:"recommended_method"`
	EstimateNotice    string            `json:"estimate_notice"`
	Symbols           []HarvestPosition `json:"symbols"`
}

type HarvestPosition struct {
	Symbol               string           `json:"symbol"`
	HeldQuantity         *decimal.Decimal `json:"held_quantity,omitempty"`
	LastPriceUSD         *decimal.Decimal `json:"last_price_usd,omitempty"`
	Status               string           `json:"status"`
	Reason               string           `json:"reason,omitempty"`
	TossAverage          *HarvestEstimate `json:"toss_average,omitempty"`
	HistoryStatus        string           `json:"history_status,omitempty"`
	HistoryReason        string           `json:"history_reason,omitempty"`
	HistoryQuantity      *decimal.Decimal `json:"history_quantity,omitempty"`
	AppliedSplits        []HarvestSplit   `json:"applied_splits,omitempty"`
	UnknownBasisQuantity *decimal.Decimal `json:"unknown_basis_quantity,omitempty"`
	Warning              string           `json:"warning,omitempty"`
	FIFO                 *HarvestEstimate `json:"fifo,omitempty"`
	MovingAverage        *HarvestEstimate `json:"moving_average,omitempty"`

	tossCostUSD *decimal.Decimal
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
		RecommendedMethod: "toss_average",
		EstimateNotice:    "Toss average uses the holdings' USD average purchase price at the current Toss USD/KRW rate. FIFO and moving average use buy fill-date FX and may diverge from Toss's displayed gain. All methods use the latest Toss quote and an assumed sell commission. Actual settlement gains can exceed the supplied headroom.",
		Symbols:           []HarvestPosition{},
	}
	positions := harvestHoldings(holdings.Items)
	symbols := make([]string, 0, len(positions))
	for symbol := range positions {
		symbols = append(symbols, symbol)
	}
	slices.Sort(symbols)
	history := harvestRates{exim: exim, published: map[string]numeric.Decimal{}}
	capKRW := decimal.NewFromInt(headroom)
	for _, symbol := range symbols {
		if err := ctx.Err(); err != nil {
			return HarvestReport{}, fmt.Errorf("estimate tax harvest: %w", err)
		}
		position := positions[symbol]
		if position.Status == "" {
			position.estimateTossAverage(rate.Decimal, capKRW, quantityDecimals)
			estimateHarvestHistory(ctx, broker, seq, &history, &position, rate.Decimal, capKRW, quantityDecimals, historyTolerance)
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
			average, err := decimal.NewFromString(holding.AveragePurchasePrice)
			switch {
			case err != nil || !average.IsPositive():
				position.tossCostUSD = nil
			case position.HeldQuantity == nil:
				cost := qty.Mul(average)
				position.tossCostUSD = &cost
			case position.tossCostUSD != nil:
				cost := position.tossCostUSD.Add(qty.Mul(average))
				position.tossCostUSD = &cost
			}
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

func (pos *HarvestPosition) estimateTossAverage(rate, headroom decimal.Decimal, quantityDecimals int32) {
	if pos.tossCostUSD == nil {
		pos.Status, pos.Reason = "basis_unavailable", "missing or invalid USD average purchase price in Toss holdings"
		return
	}
	costKRW := pos.tossCostUSD.Mul(rate).Rat()
	lot := harvestLot{quantity: *pos.HeldQuantity, unitCost: costKRW.Quo(costKRW, pos.HeldQuantity.Rat())}
	pos.TossAverage = sizeHarvest([]harvestLot{lot}, *pos.LastPriceUSD, rate, headroom, quantityDecimals)
	pos.Status = "estimated"
}

func estimateHarvestHistory(ctx context.Context, broker *toss.Client, seq string, history *harvestRates, pos *HarvestPosition, rate, headroom decimal.Decimal, quantityDecimals int32, historyTolerance decimal.Decimal) {
	if history.exim == nil {
		pos.HistoryStatus, pos.HistoryReason = "basis_unavailable", "EXIM_AUTH_KEY is required for historical USD/KRW comparisons"
		return
	}
	orders, err := broker.GetClosedOrders(ctx, seq, pos.Symbol)
	if err != nil {
		pos.HistoryStatus, pos.HistoryReason = "history_unavailable", err.Error()
		return
	}
	fills, excess := pos.reconcileOrders(orders, historyTolerance)
	if len(fills) == 0 {
		return
	}
	fifo, average, err := harvestBasis(ctx, history, fills)
	if err != nil {
		pos.HistoryStatus, pos.HistoryReason = "basis_unavailable", err.Error()
		return
	}
	if excess.IsPositive() {
		pos.UnknownBasisQuantity = &excess
		pos.Warning = "Unexplained holding quantity has unknown historical basis and is excluded from the FIFO and moving-average estimates. Its actual FIFO order may differ."
	}
	pos.HistoryStatus = "estimated"
	pos.FIFO = sizeHarvest(fifo, *pos.LastPriceUSD, rate, headroom, quantityDecimals)
	pos.MovingAverage = sizeHarvest([]harvestLot{average}, *pos.LastPriceUSD, rate, headroom, quantityDecimals)
}

// reconcileOrders returns only the open position's fills, so historical FX
// is never requested for closed positions or inconsistent histories.
func (pos *HarvestPosition) reconcileOrders(orders []toss.Order, historyTolerance decimal.Decimal) ([]harvestFill, decimal.Decimal) {
	fills, err := harvestOrderFills(orders, pos.Symbol)
	if err != nil {
		pos.HistoryStatus, pos.HistoryReason = "invalid_history", err.Error()
		return nil, decimal.Zero
	}
	pos.AppliedSplits = adjustHarvestSplits(pos.Symbol, fills)
	qty, oversold, start := reconcileHarvestFills(fills)
	pos.HistoryQuantity = &qty
	excess := pos.HeldQuantity.Sub(qty)
	if oversold || !qty.IsPositive() || excess.IsNegative() || excess.GreaterThan(historyTolerance) {
		pos.HistoryStatus = "history_mismatch"
		pos.HistoryReason = "closed orders do not reconcile with holdings; history may omit fills, transfers or corporate actions"
		return nil, decimal.Zero
	}
	return fills[start:], excess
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
