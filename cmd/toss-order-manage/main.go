// Command toss-order-manage creates USD amount-based US stock orders and
// fractional-quantity US market sells,
// modifies or cancels an existing Toss order, and creates/modifies/cancels
// Toss conditional orders (SINGLE/OCO/OTO).
//
// Conditional orders are a deliberate, scoped exception to this codebase's
// "no unattended/scheduled execution" guarantee: once created, Toss's
// servers watch the trigger price and fire the order on their own, later,
// with no human present, bounded only by the order's expireDate. Per
// docs/adr/0001-account-type-aware-tax-optimal-rebalancing.md's 2026-07-14
// revision, this is the only such exception in this codebase, and only for
// Toss-linked accounts (KIS has no conditional-order support to parallel
// it). The mitigation is the same dry-run-by-default + explicit -yes gate as
// cmd/rebalance-order, plus (for conditional orders) a full preview of the
// exact trigger/expire conditions before the human confirms — the
// unattended window is bounded to what they explicitly approved and for how
// long they approved it, never open-ended.
//
// This binary intentionally stays out of cmd/pm (the read/mutate-DB data
// CLI) and does not touch cmd/rebalance-order (kept single-purpose: place
// one market order).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/toss"
)

const usage = `usage:
  toss-order-manage -account NAME_OR_UUID -action create-amount -symbol US_TICKER -side BUY|SELL -order-amount USD_AMOUNT [-client-order-id ID] [-confirm-high-value-order] [-yes]
  toss-order-manage -account NAME_OR_UUID -action create-fractional-sell -symbol US_TICKER -quantity N [-client-order-id ID] [-confirm-high-value-order] [-yes]
  toss-order-manage -account NAME_OR_UUID -action modify -order-id ID -order-type LIMIT|MARKET [-quantity N] [-price P] [-confirm-high-value-order] [-yes]
  toss-order-manage -account NAME_OR_UUID -action cancel -order-id ID [-yes]
  toss-order-manage -account NAME_OR_UUID -action create-conditional -symbol T -type SINGLE|OCO|OTO -quantity N [-order-type LIMIT|MARKET] [-expire-date YYYY-MM-DD] -first-side BUY|SELL -first-trigger-price P [-first-order-price P] [-second-side BUY|SELL] [-second-trigger-price P] [-second-order-price P] [-client-order-id ID] [-confirm-high-value-order] [-yes]
  toss-order-manage -account NAME_OR_UUID -action modify-conditional -conditional-order-id ID -type SINGLE|OCO|OTO -quantity N -order-type LIMIT|MARKET -expire-date YYYY-MM-DD -first-side BUY|SELL -first-trigger-price P [-first-order-price P] [-second-side BUY|SELL] [-second-trigger-price P] [-second-order-price P] [-confirm-high-value-order] [-yes]
  toss-order-manage -account NAME_OR_UUID -action cancel-conditional -conditional-order-id ID [-yes]

create-amount: US market orders only; accepted during US regular market hours only
create-fractional-sell: US MARKET SELL by (possibly fractional) share quantity; accepted from US regular open until 1 hour before close
create-conditional defaults: order-type=MARKET (SINGLE) or LIMIT (OCO/OTO), expire-date=tomorrow in KST
`

var koreaStandardTime = time.FixedZone("KST", 9*60*60)

var decimalAmountPattern = regexp.MustCompile(`^\d+(\.\d+)?$`)

func main() {
	account := flag.String("account", "", "account UUID, exact name, or unique name substring; must be linked to a Toss accountSeq")
	action := flag.String("action", "", "create-amount|create-fractional-sell|modify|cancel|create-conditional|modify-conditional|cancel-conditional")
	orderID := flag.String("order-id", "", "existing order ID (modify/cancel)")
	conditionalOrderID := flag.String("conditional-order-id", "", "existing conditional order ID (modify-conditional/cancel-conditional)")
	orderType := flag.String("order-type", "", "LIMIT or MARKET (create-conditional default: MARKET for SINGLE, LIMIT for OCO/OTO)")
	quantity := flag.String("quantity", "", "share quantity")
	price := flag.String("price", "", "limit price (modify only)")
	confirmHighValueOrder := flag.Bool("confirm-high-value-order", false, "acknowledge Toss's high-value-order confirmation requirement")
	symbol := flag.String("symbol", "", "ticker symbol (create-amount/create-conditional)")
	side := flag.String("side", "", "BUY or SELL (create-amount)")
	orderAmount := flag.String("order-amount", "", "USD amount (create-amount, US MARKET only)")
	condType := flag.String("type", "", "SINGLE|OCO|OTO (conditional orders)")
	expireDate := flag.String("expire-date", "", "YYYY-MM-DD (create-conditional default: tomorrow in KST)")
	clientOrderID := flag.String("client-order-id", "", "optional client-supplied order ID (create-amount/create-conditional)")
	firstSide := flag.String("first-side", "", "BUY|SELL (conditional orders, first leg)")
	firstTriggerPrice := flag.String("first-trigger-price", "", "trigger price for the first leg")
	firstOrderPrice := flag.String("first-order-price", "", "order price for the first leg (required iff order-type LIMIT)")
	secondSide := flag.String("second-side", "", "BUY|SELL (OCO/OTO second leg)")
	secondTriggerPrice := flag.String("second-trigger-price", "", "trigger price for the second leg (OCO/OTO)")
	secondOrderPrice := flag.String("second-order-price", "", "order price for the second leg (OCO/OTO, required iff order-type LIMIT)")
	yes := flag.Bool("yes", false, "actually call the Toss API; without this flag, only prints a dry-run preview")
	flag.Parse()
	if flag.NArg() > 0 {
		fail(fmt.Sprintf("unexpected argument %q", flag.Arg(0)))
	}

	*action = strings.ToLower(strings.TrimSpace(*action))
	switch *action {
	case "create-amount", "create-fractional-sell", "modify", "cancel", "create-conditional", "modify-conditional", "cancel-conditional":
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	*orderType, *expireDate = applyCreateConditionalDefaults(*action, *condType, *orderType, *expireDate, time.Now())

	if strings.TrimSpace(*account) == "" {
		fail("-account is required")
	}

	first := toss.ConditionRequest{
		OrderSide:    strings.ToUpper(strings.TrimSpace(*firstSide)),
		TriggerPrice: strings.TrimSpace(*firstTriggerPrice),
		OrderPrice:   strings.TrimSpace(*firstOrderPrice),
	}
	second := buildSecondLeg(*secondSide, *secondTriggerPrice, *secondOrderPrice)
	var marketReq toss.OrderCreateRequest
	var validationErr error
	switch *action {
	case "create-amount", "create-fractional-sell":
		marketReq, validationErr = buildMarketOrderRequest(*action, toss.OrderCreateRequest{
			Symbol: *symbol, Side: *side, OrderAmount: *orderAmount, Quantity: *quantity,
			ClientOrderID: *clientOrderID, ConfirmHighValueOrder: *confirmHighValueOrder,
		})
	default:
		validationErr = validateAction(*action, *orderID, *conditionalOrderID, *orderType, *quantity, *symbol, *condType,
			*expireDate, first, second)
	}
	if validationErr != nil {
		fmt.Fprintln(os.Stderr, validationErr)
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}

	c, err := container.New("")
	if err != nil {
		log.Fatalf("init container: %v", err)
	}
	defer func() { _ = c.Close() }()

	if c.TossClient == nil {
		log.Fatalf("Toss is not configured (.env TOSS_CLIENT_ID/TOSS_CLIENT_SECRET)")
	}
	fmt.Fprintf(os.Stderr, "Toss base URL=%q — this places a LIVE order-management action against real money\n", c.TossClient.BaseURL)

	ctx := context.Background()
	accountSeq, err := resolveTossAccountSeq(ctx, c, *account)
	if err != nil {
		log.Fatalf("resolve account: %v", err)
	}

	switch *action {
	case "create-amount", "create-fractional-sell":
		if err := runMarketOrder(ctx, c.TossClient, *account, accountSeq, marketReq, *yes); err != nil {
			log.Fatal(err)
		}

	default:
		if err := runManageOrder(ctx, c.TossClient, *action, *account, accountSeq, orderFlags{
			orderID: *orderID, conditionalOrderID: *conditionalOrderID,
			orderType: *orderType, quantity: *quantity, price: *price,
			symbol: *symbol, condType: *condType,
			expireDate: *expireDate, clientOrderID: *clientOrderID,
			first: first, second: second,
			confirmHighValueOrder: *confirmHighValueOrder, yes: *yes,
		}); err != nil {
			log.Fatal(err)
		}
	}
}

func orderError(action string, err error) error {
	if !errors.Is(err, models.ErrOrderOutcomeUnknown) {
		return err
	}
	if strings.HasSuffix(action, "-conditional") {
		return fmt.Errorf("%w; check the Toss conditional order list and order history before retrying", err)
	}
	return fmt.Errorf("%w; check Toss order history before retrying", err)
}

// buildModifyRequest normalizes the modify flags and applies the same price
// rule ModifyOrder enforces, so the dry-run preview rejects the same
// LIMIT/MARKET price combinations that -yes would.
func buildModifyRequest(orderType, quantity, price string, confirmHighValueOrder bool) (toss.OrderModifyRequest, error) {
	req := toss.OrderModifyRequest{
		OrderType:             strings.ToUpper(strings.TrimSpace(orderType)),
		Quantity:              strings.TrimSpace(quantity),
		Price:                 strings.TrimSpace(price),
		ConfirmHighValueOrder: confirmHighValueOrder,
	}
	if err := req.Validate(); err != nil {
		return toss.OrderModifyRequest{}, fmt.Errorf("check -order-type and -price: %w", err)
	}
	if req.Quantity != "" {
		if err := validatePositiveDecimal("-quantity", req.Quantity); err != nil {
			return toss.OrderModifyRequest{}, err
		}
	}
	if req.Price != "" {
		if err := validatePositiveDecimal("-price", req.Price); err != nil {
			return toss.OrderModifyRequest{}, err
		}
	}
	return req, nil
}

// Validate local flags before opening the container. Only the selected action's
// amount or quantity may reach Toss, even if both flags were supplied.
func buildMarketOrderRequest(action string, flags toss.OrderCreateRequest) (toss.OrderCreateRequest, error) {
	req := toss.OrderCreateRequest{
		Symbol:                strings.ToUpper(strings.TrimSpace(flags.Symbol)),
		OrderType:             "MARKET",
		ClientOrderID:         strings.TrimSpace(flags.ClientOrderID),
		ConfirmHighValueOrder: flags.ConfirmHighValueOrder,
	}
	if req.Symbol == "" {
		return toss.OrderCreateRequest{}, fmt.Errorf("-symbol is required for -action %s", action)
	}

	var name, value string
	switch action {
	case "create-amount":
		req.Side = strings.ToUpper(strings.TrimSpace(flags.Side))
		if req.Side != "BUY" && req.Side != "SELL" {
			return toss.OrderCreateRequest{}, fmt.Errorf("-side must be BUY or SELL, got %q", req.Side)
		}
		req.OrderAmount = strings.TrimSpace(flags.OrderAmount)
		name, value = "-order-amount", req.OrderAmount
	case "create-fractional-sell":
		req.Side = "SELL"
		req.Quantity = strings.TrimSpace(flags.Quantity)
		name, value = "-quantity", req.Quantity
	default:
		return toss.OrderCreateRequest{}, fmt.Errorf("unsupported market order action %q", action)
	}
	if value == "" {
		return toss.OrderCreateRequest{}, fmt.Errorf("%s is required for -action %s", name, action)
	}
	if len(value) > 30 {
		return toss.OrderCreateRequest{}, fmt.Errorf("%s must be at most 30 characters", name)
	}
	if err := validatePositiveDecimal(name, value); err != nil {
		return toss.OrderCreateRequest{}, err
	}
	return req, nil
}

func validatePositiveDecimal(name, value string) error {
	if !decimalAmountPattern.MatchString(value) {
		return fmt.Errorf("%s must be a positive decimal, got %q", name, value)
	}
	amount, err := numeric.FromString(value)
	if err != nil {
		return fmt.Errorf("parse %s: %w", name, err)
	}
	if !amount.IsPositive() {
		return fmt.Errorf("%s must be greater than zero", name)
	}
	return nil
}

// Both preview and submission must pass the same broker checks.
func runMarketOrder(ctx context.Context, client *toss.Client, account, accountSeq string, req toss.OrderCreateRequest, yes bool) error {
	stocks, err := client.GetStocks(ctx, []string{req.Symbol})
	if err != nil {
		return fmt.Errorf("look up amount-order stock: %w", err)
	}
	if err := validateAmountOrderStock(stocks, req.Symbol); err != nil {
		return fmt.Errorf("validate amount-order stock: %w", err)
	}

	action, label := "create-amount", "amount"
	preview := map[string]any{"request": req, "constraint": "US regular market hours only"}
	if req.Quantity != "" {
		sellable, err := client.GetSellableQuantity(ctx, accountSeq, req.Symbol)
		if err != nil {
			return fmt.Errorf("look up sellable quantity: %w", err)
		}
		if err := checkSellableQuantity(req.Quantity, sellable.SellableQuantity); err != nil {
			return fmt.Errorf("validate fractional sell: %w", err)
		}
		action, label = "create-fractional-sell", "fractional sell"
		preview["sellableQuantity"] = sellable.SellableQuantity
		preview["constraint"] = "US regular market open until 1 hour before close"
	}
	if !yes {
		printDryRun(action, account, accountSeq, preview)
		return nil
	}
	resp, err := client.CreateOrder(ctx, accountSeq, req)
	if err != nil {
		return fmt.Errorf("create %s order: %w", label, orderError(action, err))
	}
	printJSON(resp)
	return nil
}

// checkSellableQuantity rejects a sell larger than the broker-reported
// sellable quantity.
func checkSellableQuantity(quantity, sellable string) error {
	qty, err := numeric.FromString(quantity)
	if err != nil {
		return fmt.Errorf("parse quantity: %w", err)
	}
	limit, err := numeric.FromString(sellable)
	if err != nil {
		return fmt.Errorf("parse sellable quantity %q: %w", sellable, err)
	}
	if qty.GreaterThan(limit.Decimal) {
		return fmt.Errorf("quantity %s exceeds sellable quantity %s", quantity, sellable)
	}
	return nil
}

func validateAmountOrderStock(stocks []toss.StockInfo, symbol string) error {
	for _, stock := range stocks {
		if !strings.EqualFold(stock.Symbol, symbol) {
			continue
		}
		if !strings.EqualFold(stock.Currency, "USD") {
			return fmt.Errorf("symbol %q must be a USD stock for amount orders, got currency %q", symbol, stock.Currency)
		}
		if !strings.EqualFold(stock.Status, "ACTIVE") {
			return fmt.Errorf("symbol %q is not active, got status %q", symbol, stock.Status)
		}
		return nil
	}
	return fmt.Errorf("toss stock lookup did not return symbol %q", symbol)
}

func applyCreateConditionalDefaults(action, condType, orderType, expireDate string, now time.Time) (string, string) {
	if action != "create-conditional" {
		return orderType, expireDate
	}
	if strings.TrimSpace(orderType) == "" {
		switch strings.ToUpper(strings.TrimSpace(condType)) {
		case "OCO", "OTO":
			// ValidateConditionalOrderLegs requires LIMIT for OCO/OTO groups.
			orderType = "LIMIT"
		default:
			orderType = "MARKET"
		}
	}
	if strings.TrimSpace(expireDate) == "" {
		expireDate = now.In(koreaStandardTime).AddDate(0, 0, 1).Format(time.DateOnly)
	}
	return orderType, expireDate
}

// buildSecondLeg builds the second ConditionRequest leg from flags, or
// returns nil if none of the second-leg flags were set (SINGLE orders have
// no second leg).
func buildSecondLeg(side, triggerPrice, orderPrice string) *toss.ConditionRequest {
	if strings.TrimSpace(side) == "" && strings.TrimSpace(triggerPrice) == "" && strings.TrimSpace(orderPrice) == "" {
		return nil
	}
	return &toss.ConditionRequest{
		OrderSide:    strings.ToUpper(strings.TrimSpace(side)),
		TriggerPrice: strings.TrimSpace(triggerPrice),
		OrderPrice:   strings.TrimSpace(orderPrice),
	}
}

// validateAction checks flags and conditional legs before any account lookup.
func validateAction(
	action, orderID, conditionalOrderID, orderType, quantity, symbol, condType,
	expireDate string, first toss.ConditionRequest, second *toss.ConditionRequest,
) error {
	switch action {
	case "modify":
		if strings.TrimSpace(orderID) == "" {
			return fmt.Errorf("-order-id is required for -action modify")
		}
		if !isOrderType(orderType) {
			return fmt.Errorf("-order-type must be LIMIT or MARKET, got %q", orderType)
		}
	case "cancel":
		if strings.TrimSpace(orderID) == "" {
			return fmt.Errorf("-order-id is required for -action cancel")
		}
	case "create-conditional", "modify-conditional":
		if action == "create-conditional" && strings.TrimSpace(symbol) == "" {
			return fmt.Errorf("-symbol is required for -action create-conditional")
		}
		if action == "modify-conditional" && strings.TrimSpace(conditionalOrderID) == "" {
			return fmt.Errorf("-conditional-order-id is required for -action modify-conditional")
		}
		normType := strings.ToUpper(strings.TrimSpace(condType))
		if normType != "SINGLE" && normType != "OCO" && normType != "OTO" {
			return fmt.Errorf("-type must be SINGLE, OCO, or OTO, got %q", condType)
		}
		if strings.TrimSpace(quantity) == "" {
			return fmt.Errorf("-quantity is required")
		}
		if !isOrderType(orderType) {
			return fmt.Errorf("-order-type must be LIMIT or MARKET, got %q", orderType)
		}
		if strings.TrimSpace(expireDate) == "" {
			return fmt.Errorf("-expire-date is required")
		}
		if _, err := datex.ParseDate(strings.TrimSpace(expireDate)); err != nil {
			return fmt.Errorf("invalid -expire-date: %w", err)
		}
		if first.OrderSide == "" {
			return fmt.Errorf("-first-side is required")
		}
		if first.TriggerPrice == "" {
			return fmt.Errorf("-first-trigger-price is required")
		}
		if err := toss.ValidateConditionalOrderLegs(normType, strings.ToUpper(strings.TrimSpace(orderType)), first, second); err != nil {
			return fmt.Errorf("%s: %w", action, err)
		}
		if err := validatePositiveDecimal("-quantity", strings.TrimSpace(quantity)); err != nil {
			return err
		}
		if err := validateLegPrices("first", first); err != nil {
			return err
		}
		if second != nil {
			return validateLegPrices("second", *second)
		}
	case "cancel-conditional":
		if strings.TrimSpace(conditionalOrderID) == "" {
			return fmt.Errorf("-conditional-order-id is required for -action cancel-conditional")
		}
	}
	return nil
}

func validateLegPrices(leg string, condition toss.ConditionRequest) error {
	if err := validatePositiveDecimal("-"+leg+"-trigger-price", condition.TriggerPrice); err != nil {
		return err
	}
	if condition.OrderPrice != "" {
		return validatePositiveDecimal("-"+leg+"-order-price", condition.OrderPrice)
	}
	return nil
}

func isOrderType(s string) bool {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "LIMIT", "MARKET":
		return true
	default:
		return false
	}
}

func resolveTossAccountSeq(ctx context.Context, c *container.Container, name string) (string, error) {
	name = strings.TrimSpace(name)
	accounts, err := c.Accounts.ListAll(ctx)
	if err != nil {
		return "", fmt.Errorf("list accounts: %w", err)
	}

	account, ambiguous := models.MatchOrderAccountRef(accounts, name)
	if len(ambiguous) > 0 {
		return "", fmt.Errorf("ambiguous account name %q matches multiple accounts: %s", name, strings.Join(ambiguous, ", "))
	}
	if account == nil {
		return "", fmt.Errorf("no account matches %q", name)
	}
	seq, err := account.TossAccountSeqString()
	if err != nil {
		return "", fmt.Errorf("toss account: %w", err)
	}
	return seq, nil
}

func printDryRun(action, account, accountSeq string, fields map[string]any) {
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		log.Fatalf("marshal dry-run preview: %v", err)
	}
	fmt.Printf("[DRY RUN] action=%s account=%s accountSeq=%s\n%s\n(rerun with -yes to actually call the Toss API)\n", action, account, accountSeq, out)
}

func printJSON(v any) {
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		log.Fatalf("marshal result: %v", err)
	}
	fmt.Println(string(out))
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	fmt.Fprint(os.Stderr, usage)
	os.Exit(2)
}
