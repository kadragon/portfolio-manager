package models

import (
	"errors"

	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

// OrderIntent is a standardized order request before sending to a broker.
type OrderIntent struct {
	Ticker      string
	Side        string // "buy" or "sell"
	Quantity    int
	Currency    string
	AccountID   uuidx.UUID
	AccountName string
	// LimitPrice is the limit price for a limit order; empty means market.
	LimitPrice string
}

// ErrOrderOutcomeUnknown indicates the broker may have received the order.
var ErrOrderOutcomeUnknown = errors.New("order submission outcome unknown")

// OrderExecutionRecord is the persisted order outcome. Legacy rows have no account identity.
type OrderExecutionRecord struct {
	AccountID   *uuidx.UUID
	AccountName string
	ID          uuidx.UUID
	Ticker      string
	Side        string
	Quantity    int
	Currency    string
	Exchange    string
	Status      string
	Message     string
	OrderType   string
	Price       *numeric.Decimal
	RawResponse map[string]any
	CreatedAt   ktime.Time
}
