package services

import (
	"context"
	"fmt"
	"strings"

	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
	"github.com/shopspring/decimal"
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
	Create(
		ctx context.Context,
		ticker, side string,
		quantity int,
		currency, status, message string,
		exchange string,
		orderType string,
		price *numeric.Decimal,
		rawResponse map[string]any,
	) (models.OrderExecutionRecord, error)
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

// PlaceOrder finds the account by name, routes the order to its linked broker,
// and always persists an OrderExecutionRecord — even on failure — so the
// attempt is auditable. The returned error is non-nil only for problems that
// prevented an order attempt (unknown account, no broker link, bad input);
// a broker-side rejection is reported via record.Status == "failed" (or
// "unconfirmed" for a KIS reply with no readable result code) instead.
func (s *OrderExecutionService) PlaceOrder(
	ctx context.Context,
	accountName, ticker, side string,
	quantity int,
	exchange, currency, price string,
) (models.OrderExecutionRecord, error) {
	side = strings.ToLower(strings.TrimSpace(side))
	if side != "buy" && side != "sell" {
		return models.OrderExecutionRecord{}, fmt.Errorf("side must be buy or sell, got %q", side)
	}
	ticker = strings.ToUpper(strings.TrimSpace(ticker))
	if quantity <= 0 {
		return models.OrderExecutionRecord{}, fmt.Errorf("quantity must be positive, got %d", quantity)
	}
	// A non-empty price makes this a limit order; reject a malformed or
	// non-positive value here rather than passing the raw string to the broker,
	// where a typo would be spent as a live order attempt and surface only as a
	// broker rejection. An empty price keeps the market-order path unchanged.
	price = strings.TrimSpace(price)
	orderType := "market"
	var priceDec *numeric.Decimal
	if price != "" {
		p, perr := decimal.NewFromString(price)
		if perr != nil {
			return models.OrderExecutionRecord{}, fmt.Errorf("price must be a valid number, got %q", price)
		}
		if !p.IsPositive() {
			return models.OrderExecutionRecord{}, fmt.Errorf("price must be positive, got %q", price)
		}
		orderType = "limit"
		d := numeric.Wrap(p)
		priceDec = &d
	}

	account, err := s.findAccount(ctx, accountName)
	if err != nil {
		return models.OrderExecutionRecord{}, err
	}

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
			Ticker: ticker, Side: side, Quantity: quantity, Currency: currency,
			AccountID: account.ID, AccountName: account.Name, LimitPrice: price,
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
		raw, placeErr = client.PlaceOrder(ctx, ticker, side, quantity, exchange, price)

	default:
		return models.OrderExecutionRecord{}, account.NotLinkedError()
	}

	status, message := classifyOrderResult(account.Broker(), raw, placeErr)
	record, cerr := s.executions.Create(ctx, ticker, side, quantity, currency, status, message, exchange, orderType, priceDec, raw)
	if cerr != nil {
		// The order attempt itself (status/message) already happened and must not
		// be lost or mistaken for "never attempted" — a caller that saw a bare
		// error here could retry and double-submit an order that actually
		// succeeded. Surface the real outcome with a synthetic, unpersisted
		// record instead, and no error, so it's reported exactly like any other
		// result.
		return models.OrderExecutionRecord{
			ID: uuidx.New(), Ticker: ticker, Side: side, Quantity: quantity,
			Currency: currency, Exchange: exchange, Status: status,
			OrderType:   orderType,
			Price:       priceDec,
			Message:     fmt.Sprintf("%s (WARNING: execution record was NOT persisted: %v)", message, cerr),
			RawResponse: raw,
		}, nil
	}
	return record, nil
}

// findAccount resolves an account by exact (case-insensitive) name match, or
// falls back to a unique case-insensitive substring match — erroring if the
// name matches zero or more than one account.
func (s *OrderExecutionService) findAccount(ctx context.Context, name string) (models.Account, error) {
	accounts, err := s.accounts.ListAll(ctx)
	if err != nil {
		return models.Account{}, err
	}

	name = strings.TrimSpace(name)
	if name == "" {
		return models.Account{}, fmt.Errorf("account name must not be empty")
	}
	account, ambiguous := models.MatchAccountName(accounts, name, strings.EqualFold)
	if len(ambiguous) > 0 {
		return models.Account{}, fmt.Errorf("account name %q is ambiguous, matches: %s", name, strings.Join(ambiguous, ", "))
	}
	if account == nil {
		return models.Account{}, fmt.Errorf("no account found matching %q", name)
	}
	return *account, nil
}

// classifyOrderResult reports the outcome of an order attempt as a persistable
// status. A transport/client error is "failed". On KIS, only the string rt_cd
// "0" is a success: the client accepts any decodable HTTP 200, so a missing or
// non-string rt_cd is "unconfirmed" — the broker may still have accepted the
// order, so it must not be retried like a rejection before the account is
// synced (the raw response is persisted alongside). Toss's client already errors on a
// missing orderId, so any non-error Toss response is a success.
func classifyOrderResult(broker models.Broker, raw map[string]any, err error) (status, message string) {
	if err != nil {
		return "failed", err.Error()
	}
	if broker != models.BrokerKIS {
		return "success", ""
	}
	rtCode, ok := raw["rt_cd"].(string)
	if !ok {
		return "unconfirmed", "KIS order response has no string rt_cd; sync the account before retrying"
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
