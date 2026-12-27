package toss

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// OrderListParams filters GetOrders. Status is required (OPEN or CLOSED); the
// rest are optional.
type OrderListParams struct {
	Status string // required: OPEN or CLOSED
	Symbol string
	From   string // YYYY-MM-DD
	To     string
	Cursor string
	Limit  int
}

// OrderExecution is the fill result embedded in an Order. Nullable fields are
// null until (or unless) a fill occurs.
type OrderExecution struct {
	FilledQuantity     string     `json:"filledQuantity"`
	AverageFilledPrice *string    `json:"averageFilledPrice"`
	FilledAmount       *string    `json:"filledAmount"`
	Commission         *string    `json:"commission"`
	Tax                *string    `json:"tax"`
	FilledAt           *time.Time `json:"filledAt"`
	SettlementDate     *string    `json:"settlementDate"`
}

// Order is a single order as returned by GetOrders/GetOrder.
type Order struct {
	OrderID     string         `json:"orderId"`
	Symbol      string         `json:"symbol"`
	Side        string         `json:"side"`
	OrderType   string         `json:"orderType"`
	TimeInForce string         `json:"timeInForce"` // DAY/CLS/OPG
	Status      string         `json:"status"`      // PENDING/PENDING_CANCEL/PENDING_REPLACE/PARTIAL_FILLED/FILLED/CANCELED/REJECTED/CANCEL_REJECTED/REPLACE_REJECTED/REPLACED — open string, clients must tolerate unknown future values
	Price       *string        `json:"price"`
	Quantity    string         `json:"quantity"`
	OrderAmount *string        `json:"orderAmount"`
	Currency    string         `json:"currency"`
	OrderedAt   time.Time      `json:"orderedAt"`
	CanceledAt  *time.Time     `json:"canceledAt"`
	Execution   OrderExecution `json:"execution"`
}

// PaginatedOrderResponse is the result of GetOrders.
type PaginatedOrderResponse struct {
	Orders     []Order `json:"orders"`
	NextCursor *string `json:"nextCursor"`
	HasNext    bool    `json:"hasNext"`
}

// GetOrders lists orders for accountSeq filtered by params.Status (required).
//
// Status OPEN returns open orders and CLOSED supports cursor pagination.
func (c *Client) GetOrders(ctx context.Context, accountSeq string, params OrderListParams) (PaginatedOrderResponse, error) {
	query := map[string]string{
		"status": params.Status,
		"symbol": params.Symbol,
		"from":   params.From,
		"to":     params.To,
		"cursor": params.Cursor,
	}
	if params.Limit > 0 {
		query["limit"] = strconv.Itoa(params.Limit)
	}
	headers := map[string]string{"X-Tossinvest-Account": accountSeq}
	return doGet[PaginatedOrderResponse](ctx, c, "toss orders", "/api/v1/orders", query, headers)
}

// GetClosedOrders returns all pages for a symbol. A malformed cursor fails
// the lookup so callers cannot mistake a partial history for a complete one.
func (c *Client) GetClosedOrders(ctx context.Context, accountSeq, symbol string) ([]Order, error) {
	params := OrderListParams{Status: "CLOSED", Symbol: symbol, Limit: 100}
	seen := make(map[string]bool)
	var orders []Order
	for {
		page, err := c.getClosedOrderPage(ctx, accountSeq, params)
		if err != nil {
			return nil, fmt.Errorf("closed orders for %s: %w", symbol, err)
		}
		if page.Orders == nil {
			return nil, fmt.Errorf("closed orders for %s: response omitted the orders array", symbol)
		}
		orders = append(orders, page.Orders...)
		if !page.HasNext {
			return orders, nil
		}
		if page.NextCursor == nil || strings.TrimSpace(*page.NextCursor) == "" || seen[*page.NextCursor] {
			return nil, fmt.Errorf("closed orders for %s: missing or repeated page cursor", symbol)
		}
		params.Cursor = *page.NextCursor
		seen[params.Cursor] = true
	}
}

func (c *Client) getClosedOrderPage(ctx context.Context, accountSeq string, params OrderListParams) (PaginatedOrderResponse, error) {
	const maxRetries = 3
	for attempt := 0; ; attempt++ {
		page, err := c.GetOrders(ctx, accountSeq, params)
		var limited *rateLimitError
		if attempt == maxRetries || !errors.As(err, &limited) {
			if err != nil {
				return PaginatedOrderResponse{}, fmt.Errorf("read order page: %w", err)
			}
			return page, nil
		}
		retryAfter, _ := time.ParseDuration(limited.retryAfter + "s")
		if retryAfter > 30*time.Second {
			return PaginatedOrderResponse{}, fmt.Errorf("order history retry delay exceeds 30 seconds: %w", err)
		}
		timer := time.NewTimer(max(time.Second<<attempt, retryAfter))
		select {
		case <-ctx.Done():
			timer.Stop()
			return PaginatedOrderResponse{}, fmt.Errorf("retry order page: %w", ctx.Err())
		case <-timer.C:
		}
	}
}

// GetOrder returns the detail of a single order for accountSeq. orderId is an
// opaque server-issued token; it is URL-escaped defensively even though it is
// documented to only contain URL-safe characters.
func (c *Client) GetOrder(ctx context.Context, accountSeq, orderID string) (Order, error) {
	headers := map[string]string{"X-Tossinvest-Account": accountSeq}
	path := "/api/v1/orders/" + url.PathEscape(orderID)
	order, err := doGet[Order](ctx, c, "toss order", path, nil, headers)
	if err != nil {
		return Order{}, err
	}
	if order.OrderID == "" || order.OrderID != orderID {
		return Order{}, fmt.Errorf("toss: missing or mismatched orderId in order detail")
	}
	return order, nil
}
