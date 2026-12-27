package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

// KISOrderClient places a single order through KIS (domestic or overseas).
// price is the limit price: empty places a market order, a non-empty value
// places a limit order at that price.
type KISOrderClient interface {
	PlaceOrder(ctx context.Context, ticker, side string, quantity int, exchange, price string) (map[string]any, error)
}

// TossOrderClient places a single market or limit order through Toss.
type TossOrderClient interface {
	PlaceOrder(ctx context.Context, accountSeq string, intent models.OrderIntent) (map[string]any, error)
}

// KISOrderClientFactory builds a KISOrderClient scoped to one account's CANO,
// since KIS bakes the account number into the client rather than taking it
// per-call. keyID selects which KIS API key set to authenticate with (nil or
// unknown falls back to key 1).
type KISOrderClientFactory func(keyID *int64, cano, acntPrdtCd string) (KISOrderClient, error)

type orderAccountLister interface {
	ListAll(ctx context.Context) ([]models.Account, error)
}

type orderExecutionRecorder interface {
	Create(ctx context.Context, record models.OrderExecutionRecord) (models.OrderExecutionRecord, error)
}

// OrderExecutionService places a rebalance order for a named account, routing
// to KIS or Toss depending on how the account is linked, and persists the
// outcome (success or failure) as an audit trail via OrderExecutionRepository.
//
// This re-wires the KIS/Toss order clients and OrderExecutionRepository that
// ADR-0001 deliberately left unreferenced after removing in-app automated
// execution — this service is the "future execution path" it anticipated,
// invoked from the execute-rebalance-plan skill rather than a web handler.
type OrderExecutionService struct {
	accounts   orderAccountLister
	executions orderExecutionRecorder
	kisFactory KISOrderClientFactory
	toss       TossOrderClient
}

// NewOrderExecutionService builds the service. toss may be nil if Toss isn't
// configured. There is deliberately no "default account" fallback: an account
// with neither KisAccountNo nor TossAccountSeq set always errors rather than
// silently routing through some other KIS account, since models.Account has
// no way to distinguish "unlinked" from "meant to use a shared default".
func NewOrderExecutionService(
	accounts orderAccountLister,
	executions orderExecutionRecorder,
	kisFactory KISOrderClientFactory,
	toss TossOrderClient,
) *OrderExecutionService {
	return &OrderExecutionService{
		accounts:   accounts,
		executions: executions,
		kisFactory: kisFactory,
		toss:       toss,
	}
}

// PlaceOrder finds the account by UUID or name, routes the order to its linked broker,
// and always persists an OrderExecutionRecord — even on failure — so the
// attempt is auditable. The returned error is non-nil only for problems that
// prevented an order attempt (unknown account, no broker link, bad input);
// a broker-side rejection is recorded as "failed". A KIS order with an
// unknown outcome is recorded as "unconfirmed".
func (s *OrderExecutionService) PlaceOrder(
	ctx context.Context,
	accountName, ticker, side string,
	quantity int,
	exchange, currency, price string,
) (models.OrderExecutionRecord, error) {
	account, err := s.ResolveAccount(ctx, accountName)
	if err != nil {
		return models.OrderExecutionRecord{}, err
	}

	order, err := PrepareOrder(ticker, side, quantity, exchange, currency, price)
	if err != nil {
		return models.OrderExecutionRecord{}, err
	}
	return s.PlaceResolvedOrder(ctx, account, order)
}

// ValidateOrderSideAndQuantity also supports CLI usage checks before account lookup.
func ValidateOrderSideAndQuantity(side string, quantity int) (string, error) {
	side = strings.ToLower(strings.TrimSpace(side))
	if side != "buy" && side != "sell" {
		return "", fmt.Errorf("side must be buy or sell, got %q", side)
	}
	if quantity <= 0 {
		return "", fmt.Errorf("quantity must be positive, got %d", quantity)
	}
	return side, nil
}

// PreparedOrder keeps the original price precision for preview and submission.
type PreparedOrder struct {
	record     models.OrderExecutionRecord
	limitPrice string
}

// PrepareOrder validates the same inputs for preview and execution without broker I/O.
func PrepareOrder(ticker, side string, quantity int, exchange, currency, price string) (PreparedOrder, error) {
	side, err := ValidateOrderSideAndQuantity(side, quantity)
	if err != nil {
		return PreparedOrder{}, err
	}
	record := models.OrderExecutionRecord{
		Ticker: strings.ToUpper(strings.TrimSpace(ticker)), Side: side, Quantity: quantity,
		Currency: currency, Exchange: exchange, OrderType: "market",
	}
	if record.Ticker == "" {
		return PreparedOrder{}, fmt.Errorf("ticker must not be empty")
	}
	if price != "" {
		price = strings.TrimSpace(price)
		value, err := numeric.FromString(price)
		if err != nil {
			return PreparedOrder{}, fmt.Errorf("price must be a valid number, got %q", price)
		}
		if !value.IsPositive() {
			return PreparedOrder{}, fmt.Errorf("price must be positive, got %q", price)
		}
		record.OrderType, record.Price = "limit", &value
	}
	return PreparedOrder{record: record, limitPrice: price}, nil
}

// Ticker returns the symbol used for submission and the audit record.
func (o PreparedOrder) Ticker() string { return o.record.Ticker }

// PreviewType includes the submitted limit price when present.
func (o PreparedOrder) PreviewType() string {
	if o.record.Price != nil {
		return o.record.OrderType + " @ " + o.limitPrice
	}
	return o.record.OrderType
}

// PlaceResolvedOrder executes against the same account shown in the CLI banner.
func (s *OrderExecutionService) PlaceResolvedOrder(ctx context.Context, account models.Account, order PreparedOrder) (models.OrderExecutionRecord, error) {
	record := order.record
	record.AccountID, record.AccountName = &account.ID, account.Name
	var raw map[string]any
	var placeErr error

	switch account.Broker() {
	case models.BrokerToss:
		if s.toss == nil {
			return models.OrderExecutionRecord{}, fmt.Errorf("account %q is Toss-linked but no Toss client is configured", account.Name)
		}
		seq, serr := account.TossAccountSeqString()
		if serr != nil {
			return models.OrderExecutionRecord{}, serr
		}
		raw, placeErr = s.toss.PlaceOrder(ctx, seq, models.OrderIntent{
			Ticker: record.Ticker, Side: record.Side, Quantity: record.Quantity, Currency: record.Currency,
			AccountID: account.ID, AccountName: account.Name, LimitPrice: order.limitPrice,
		})

	case models.BrokerKIS:
		link, lerr := account.KISLink()
		if lerr != nil {
			return models.OrderExecutionRecord{}, lerr
		}
		client, ferr := s.kisFactory(link.KeyID, link.CANO, link.AcntPrdtCd)
		if ferr != nil {
			return models.OrderExecutionRecord{}, ferr
		}
		raw, placeErr = client.PlaceOrder(ctx, record.Ticker, record.Side, record.Quantity, record.Exchange, order.limitPrice)

	default:
		return models.OrderExecutionRecord{}, account.NotLinkedError()
	}

	status, message := classifyOrderResult(account.Broker(), raw, placeErr)
	if status == "unconfirmed" && ctx.Err() != nil {
		// The order deadline may expire before the audit write can start.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
	}
	record.Status, record.Message, record.RawResponse = status, message, raw
	record.CreatedAt = ktime.Now() // Keep the outcome time even if the audit write stalls or fails.
	saved, cerr := s.executions.Create(ctx, record)
	if cerr != nil {
		// The order attempt itself (status/message) already happened and must not
		// be lost or mistaken for "never attempted" — a caller that saw a bare
		// error here could retry and double-submit an order that actually
		// succeeded. Surface the real outcome with a synthetic, unpersisted
		// record instead, and no error, so it's reported exactly like any other
		// result.
		record.ID = uuidx.New()
		record.Message = fmt.Sprintf("%s (WARNING: execution record was NOT persisted: %v)", message, cerr)
		return record, nil
	}
	return saved, nil
}

// ResolveAccount rejects ambiguous UUID and name matches.
func (s *OrderExecutionService) ResolveAccount(ctx context.Context, name string) (models.Account, error) {
	accounts, err := s.accounts.ListAll(ctx)
	if err != nil {
		return models.Account{}, err
	}

	name = strings.TrimSpace(name)
	if name == "" {
		return models.Account{}, fmt.Errorf("account name must not be empty")
	}
	account, ambiguous := models.MatchOrderAccountRef(accounts, name)
	if len(ambiguous) > 0 {
		return models.Account{}, fmt.Errorf("account name %q is ambiguous, matches: %s", name, strings.Join(ambiguous, ", "))
	}
	if account == nil {
		return models.Account{}, fmt.Errorf("no account found matching %q", name)
	}
	return *account, nil
}

func classifyOrderResult(broker models.Broker, raw map[string]any, err error) (status, message string) {
	if err != nil {
		if errors.Is(err, models.ErrOrderOutcomeUnknown) {
			if broker == models.BrokerToss {
				return "unconfirmed", fmt.Sprintf("%v; check Toss order history before retrying", err)
			}
			return "unconfirmed", fmt.Sprintf("%v; check KIS order history before retrying", err)
		}
		return "failed", err.Error()
	}
	if broker != models.BrokerKIS {
		return "success", ""
	}
	rtCode, ok := raw["rt_cd"].(string)
	// Only an exact result code can establish acceptance or rejection.
	if !ok || len(rtCode) != 1 || rtCode[0] < '0' || rtCode[0] > '9' {
		return "unconfirmed", "KIS order response has no readable rt_cd; check KIS order history before retrying"
	}
	if rtCode != "0" {
		msg, _ := raw["msg1"].(string)
		if msg == "" {
			msg = "KIS order rejected: rt_cd=" + rtCode
		}
		return "failed", msg
	}
	return "success", ""
}
