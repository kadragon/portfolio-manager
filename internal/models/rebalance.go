package models

import (
	"errors"

	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

// GroupDiagnostic holds current/target/band status for one rebalance group.
// Produced by the band-alert service; plan generation itself lives in the
// rebalance-plan agent skill, not in the app.
type GroupDiagnostic struct {
	RebalanceGroupName string
	TargetPct          numeric.Decimal
	BandPct            numeric.Decimal
	LowerPct           numeric.Decimal
	UpperPct           numeric.Decimal
	CurrentPct         numeric.Decimal
	CurrentValueKRW    numeric.Decimal
	IsUpperBreached    bool
	IsLowerBreached    bool
}

// OrderIntent is a standardized order request before sending to KIS.
type OrderIntent struct {
	Ticker      string
	Side        string // "buy" or "sell"
	Quantity    int
	Currency    string
	Exchange    string // overseas exchange code; "" for domestic
	StockName   string
	AccountID   uuidx.UUID
	AccountName string
	Amount      numeric.Decimal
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
