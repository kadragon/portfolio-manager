package kis

import (
	"context"
	"fmt"

	"github.com/kadragon/portfolio-manager/internal/models"
)

const defaultOrderExchange = "NASD"

// UnifiedOrderClient routes orders to domestic or overseas KIS clients.
type UnifiedOrderClient struct {
	Domestic *DomesticOrderClient
	Overseas *OverseasOrderClient
}

// PlaceOrder routes to domestic or overseas client based on ticker length.
// exchange may be the long (NASD/NYSE/AMEX) or short (NAS/NYS/AMS) code.
// price is the limit price (empty = market order); see the underlying clients.
func (c *UnifiedOrderClient) PlaceOrder(ctx context.Context, ticker, side string, quantity int, exchange string, price string) (map[string]any, error) {
	if IsDomesticTicker(ticker) {
		if c.Domestic == nil {
			return nil, fmt.Errorf("domestic order client not configured")
		}
		return c.Domestic.PlaceOrder(ctx, ticker, side, quantity, "", price)
	}
	if c.Overseas == nil {
		return nil, fmt.Errorf("overseas order client not configured")
	}
	ex := normalizeOrderExchange(exchange)
	return c.Overseas.PlaceOrder(ctx, ticker, side, quantity, ex, price)
}

func normalizeOrderExchange(exchange string) string {
	if exchange == "" {
		return defaultOrderExchange
	}
	return models.LongExchangeCode(exchange)
}
