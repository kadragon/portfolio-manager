package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/db"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/toss"
)

func TestApplyCreateConditionalDefaults(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 15, 23, 30, 0, 0, time.FixedZone("KST", 9*60*60))
	tests := []struct {
		name           string
		action         string
		condType       string
		orderType      string
		expireDate     string
		wantOrderType  string
		wantExpireDate string
	}{
		{
			name:           "defaults conditional create for SINGLE",
			action:         "create-conditional",
			condType:       "SINGLE",
			wantOrderType:  "MARKET",
			wantExpireDate: "2026-07-16",
		},
		{
			name:           "defaults conditional create for OCO to LIMIT",
			action:         "create-conditional",
			condType:       "OCO",
			wantOrderType:  "LIMIT",
			wantExpireDate: "2026-07-16",
		},
		{
			name:           "defaults conditional create for OTO to LIMIT",
			action:         "create-conditional",
			condType:       "OTO",
			wantOrderType:  "LIMIT",
			wantExpireDate: "2026-07-16",
		},
		{
			name:           "preserves explicit create values",
			action:         "create-conditional",
			condType:       "SINGLE",
			orderType:      "LIMIT",
			expireDate:     "2026-07-31",
			wantOrderType:  "LIMIT",
			wantExpireDate: "2026-07-31",
		},
		{
			name:           "does not default conditional modify",
			action:         "modify-conditional",
			condType:       "SINGLE",
			wantOrderType:  "",
			wantExpireDate: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			gotOrderType, gotExpireDate := applyCreateConditionalDefaults(
				tt.action,
				tt.condType,
				tt.orderType,
				tt.expireDate,
				now,
			)
			if gotOrderType != tt.wantOrderType {
				t.Errorf("orderType = %q, want %q", gotOrderType, tt.wantOrderType)
			}
			if gotExpireDate != tt.wantExpireDate {
				t.Errorf("expireDate = %q, want %q", gotExpireDate, tt.wantExpireDate)
			}
		})
	}
}

func TestBuildAmountOrderRequest(t *testing.T) {
	t.Parallel()

	req, err := buildMarketOrderRequest("create-amount", toss.OrderCreateRequest{Symbol: " schd ", Side: " buy ", OrderAmount: "23.30", Quantity: "99", ClientOrderID: "amount-1"})
	if err != nil {
		t.Fatalf("buildMarketOrderRequest: %v", err)
	}
	if req.Symbol != "SCHD" || req.Side != "BUY" || req.OrderType != "MARKET" {
		t.Fatalf("request routing fields = %+v", req)
	}
	if req.OrderAmount != "23.30" || req.Quantity != "" || req.Price != "" {
		t.Fatalf("request amount fields = %+v", req)
	}
	if req.ClientOrderID != "amount-1" {
		t.Errorf("clientOrderId = %q, want amount-1", req.ClientOrderID)
	}
}

func TestBuildAmountOrderRequestRejectsInvalidInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		symbol  string
		side    string
		amount  string
		wantErr string
	}{
		{name: "missing symbol", side: "BUY", amount: "10", wantErr: "-symbol is required"},
		{name: "invalid side", symbol: "SCHD", side: "hold", amount: "10", wantErr: "-side must be BUY or SELL"},
		{name: "missing amount", symbol: "SCHD", side: "BUY", wantErr: "-order-amount is required"},
		{name: "negative amount", symbol: "SCHD", side: "BUY", amount: "-1", wantErr: "positive decimal"},
		{name: "zero amount", symbol: "SCHD", side: "BUY", amount: "0", wantErr: "greater than zero"},
		{name: "exponent amount", symbol: "SCHD", side: "BUY", amount: "1e2", wantErr: "positive decimal"},
		{name: "too long", symbol: "SCHD", side: "BUY", amount: strings.Repeat("1", 31), wantErr: "at most 30 characters"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := buildMarketOrderRequest("create-amount", toss.OrderCreateRequest{Symbol: tt.symbol, Side: tt.side, OrderAmount: tt.amount})
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateAmountOrderStock(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		symbol  string
		stocks  []toss.StockInfo
		wantErr string
	}{
		{
			name:   "active USD stock",
			symbol: "SCHD",
			stocks: []toss.StockInfo{
				{Symbol: "SCHD", Currency: "USD", Market: "AMEX", Status: "ACTIVE"},
			},
		},
		{
			name:   "domestic stock",
			symbol: "0052D0",
			stocks: []toss.StockInfo{
				{Symbol: "0052D0", Currency: "KRW", Market: "KOSPI", Status: "ACTIVE"},
			},
			wantErr: "USD stock",
		},
		{
			name:   "inactive stock",
			symbol: "SCHD",
			stocks: []toss.StockInfo{
				{Symbol: "SCHD", Currency: "USD", Market: "AMEX", Status: "DELISTED"},
			},
			wantErr: "not active",
		},
		{name: "missing stock", symbol: "SCHD", wantErr: "did not return"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := validateAmountOrderStock(tt.stocks, tt.symbol)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("validateAmountOrderStock: %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestBuildFractionalSellRequest(t *testing.T) {
	t.Parallel()

	req, err := buildMarketOrderRequest("create-fractional-sell", toss.OrderCreateRequest{Symbol: " vxus ", Side: "BUY", Quantity: "210.90595", OrderAmount: "99", ClientOrderID: "frac-1"})
	if err != nil {
		t.Fatalf("buildMarketOrderRequest: %v", err)
	}
	if req.Symbol != "VXUS" || req.Side != "SELL" || req.OrderType != "MARKET" {
		t.Fatalf("request routing fields = %+v", req)
	}
	if req.Quantity != "210.90595" || req.OrderAmount != "" || req.Price != "" {
		t.Fatalf("request quantity fields = %+v", req)
	}
	if req.ClientOrderID != "frac-1" {
		t.Errorf("clientOrderId = %q, want frac-1", req.ClientOrderID)
	}
}

func TestBuildFractionalSellRequestRejectsInvalidInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		symbol   string
		quantity string
		wantErr  string
	}{
		{name: "missing symbol", quantity: "1.5", wantErr: "-symbol is required"},
		{name: "missing quantity", symbol: "VXUS", wantErr: "-quantity is required"},
		{name: "negative quantity", symbol: "VXUS", quantity: "-1", wantErr: "positive decimal"},
		{name: "zero quantity", symbol: "VXUS", quantity: "0", wantErr: "greater than zero"},
		{name: "exponent quantity", symbol: "VXUS", quantity: "1e2", wantErr: "positive decimal"},
		{name: "too long", symbol: "VXUS", quantity: strings.Repeat("1", 31), wantErr: "at most 30 characters"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := buildMarketOrderRequest("create-fractional-sell", toss.OrderCreateRequest{Symbol: tt.symbol, Quantity: tt.quantity})
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestCheckSellableQuantity(t *testing.T) {
	t.Parallel()

	if err := checkSellableQuantity("210.90595", "210.90595"); err != nil {
		t.Errorf("equal quantity: %v", err)
	}
	if err := checkSellableQuantity("0.5", "210.90595"); err != nil {
		t.Errorf("partial quantity: %v", err)
	}
	if err := checkSellableQuantity("210.9060", "210.90595"); err == nil || !strings.Contains(err.Error(), "exceeds sellable") {
		t.Errorf("over-sell error = %v, want exceeds sellable", err)
	}
}

func TestResolveTossAccountNameCase(t *testing.T) {
	conn, queries, err := db.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	c := container.NewWithQueries(conn, queries)
	ctx := context.Background()
	for _, name := range []string{"ISA", "ISA-2", "Pension", "pension"} {
		if _, err := c.Accounts.Create(ctx, name, numeric.Zero); err != nil {
			t.Fatal(err)
		}
	}
	for query, want := range map[string]string{
		" isa ":   `toss account: account "ISA" is not linked to a Toss accountSeq`,
		"sa":      `ambiguous account name "sa" matches multiple accounts: ISA, ISA-2`,
		"PENSION": `ambiguous account name "PENSION" matches multiple accounts: Pension, pension`,
	} {
		if _, err := resolveTossAccountSeq(ctx, c, query); err == nil || err.Error() != want {
			t.Errorf("%q: got %v, want %s", query, err, want)
		}
	}
}

func TestResolveTossAccountSeqUUID(t *testing.T) {
	conn, queries, err := db.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	c := container.NewWithQueries(conn, queries)
	ctx := context.Background()
	if _, err := c.Accounts.Create(ctx, "TOSS", numeric.Zero); err != nil {
		t.Fatal(err)
	}
	selected, err := c.Accounts.Create(ctx, "TOSS", numeric.Zero)
	if err != nil {
		t.Fatal(err)
	}
	seq := int64(42)
	selected.TossAccountSeq = &seq
	if _, err := c.Accounts.Update(ctx, selected); err != nil {
		t.Fatal(err)
	}
	got, err := resolveTossAccountSeq(ctx, c, selected.ID.String())
	if err != nil || got != "42" {
		t.Fatalf("resolve account: got %q, %v", got, err)
	}
}

func TestOrderError(t *testing.T) {
	lost := fmt.Errorf("response: %w", models.ErrOrderOutcomeUnknown)
	for action, want := range map[string]string{"create-conditional": "conditional order list", "cancel": "Toss order history"} {
		got := orderError(action, lost).Error()
		if !strings.Contains(got, want) || !strings.Contains(got, "before retrying") {
			t.Fatal(got)
		}
		if got := orderError(action, context.Canceled); got.Error() != context.Canceled.Error() {
			t.Fatal(got)
		}
	}
}

func TestBuildModifyRequest(t *testing.T) {
	limit, err := buildModifyRequest(" limit ", " 3 ", " 101.5 ", true)
	if err != nil {
		t.Fatalf("LIMIT with price: %v", err)
	}
	if limit.OrderType != "LIMIT" || limit.Quantity != "3" || limit.Price != "101.5" || !limit.ConfirmHighValueOrder {
		t.Fatalf("LIMIT request = %+v", limit)
	}
	market, err := buildModifyRequest("MARKET", "2", "", false)
	if err != nil {
		t.Fatalf("MARKET without price: %v", err)
	}
	if market.OrderType != "MARKET" || market.Price != "" {
		t.Fatalf("MARKET request = %+v", market)
	}
}

// The dry-run preview used to show a proposed change that only failed
// validation after -yes; it must reject the same price rule up front.
func TestBuildModifyRequestRejectsInvalidPrice(t *testing.T) {
	cases := []struct{ name, orderType, price string }{
		{"LIMIT without price", "LIMIT", ""},
		{"LIMIT with blank price", "LIMIT", "  "},
		{"MARKET with price", "MARKET", "100"},
	}
	for _, tc := range cases {
		if _, err := buildModifyRequest(tc.orderType, "1", tc.price, false); err == nil {
			t.Errorf("%s: expected error", tc.name)
		}
	}
}

func TestRunMarketOrder(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name, quantity, currency string
		yes                      bool
		wantCalls, wantErr       string
	}{
		{"amount preview", "", "USD", false, "stocks", ""},
		{"amount sell", "", "USD", true, "stocks orders", ""},
		{"fractional preview", "0.5", "USD", false, "stocks sellable-quantity", ""},
		{"sell all", "1.25", "USD", true, "stocks sellable-quantity orders", ""},
		{"excess preview", "1.251", "USD", false, "stocks sellable-quantity", "exceeds sellable"},
		{"excess confirmed", "1.251", "USD", true, "stocks sellable-quantity", "exceeds sellable"},
		{"non-USD", "1", "KRW", true, "stocks", "USD stock"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := toss.OrderCreateRequest{Symbol: "VXUS", Side: "SELL", OrderType: "MARKET", Quantity: tt.quantity, ConfirmHighValueOrder: true}
			if tt.quantity == "" {
				req.OrderAmount = "23.30"
			}
			var calls []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/oauth2/token" {
					fmt.Fprint(w, `{"access_token":"test","token_type":"Bearer","expires_in":3600}`)
					return
				}
				calls = append(calls, strings.TrimPrefix(r.URL.Path, "/api/v1/"))
				if r.URL.Path != "/api/v1/stocks" && r.Header.Get("X-Tossinvest-Account") != "7" {
					t.Errorf("missing account on %s", r.URL.Path)
				}
				switch r.Method + " " + r.URL.RequestURI() {
				case "GET /api/v1/stocks?symbols=VXUS":
					fmt.Fprintf(w, `{"result":[{"symbol":"VXUS","currency":%q,"status":"ACTIVE"}]}`, tt.currency)
				case "GET /api/v1/sellable-quantity?symbol=VXUS":
					fmt.Fprint(w, `{"result":{"sellableQuantity":"1.25"}}`)
				case "POST /api/v1/orders":
					var got toss.OrderCreateRequest
					if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got != req {
						t.Errorf("submitted %+v, want %+v, error %v", got, req, err)
					}
					fmt.Fprint(w, `{"result":{"orderId":"test"}}`)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			client := toss.NewClient(server.Client(), server.URL, "test", "test")
			err := runMarketOrder(t.Context(), client, "test", "7", req, tt.yes)
			server.Close()
			if (err == nil) != (tt.wantErr == "") || err != nil && !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want %q", err, tt.wantErr)
			}
			if got := strings.Join(calls, " "); got != tt.wantCalls {
				t.Errorf("calls = %q, want %q", got, tt.wantCalls)
			}
		})
	}
}

func TestConditionalPreviewLegs(t *testing.T) {
	for _, action := range []string{"create-conditional", "modify-conditional"} {
		t.Run(action, func(t *testing.T) {
			first := toss.ConditionRequest{OrderSide: "SELL", TriggerPrice: "100"}
			validate := func(group string, second *toss.ConditionRequest) error {
				return validateAction(action, "", "id", " limit ", "1", "ABC", group, "2030-01-01", first, second)
			}
			err := validate("SINGLE", nil)
			if err == nil || !strings.Contains(err.Error(), "first.orderPrice") {
				t.Fatalf("missing limit price: got %v", err)
			}
			first.OrderPrice = "99"
			if err := validate("SINGLE", nil); err != nil {
				t.Fatal(err)
			}
			second := &toss.ConditionRequest{OrderSide: "SELL", TriggerPrice: "90"}
			if err := validate("OCO", second); err == nil || !strings.Contains(err.Error(), "second.orderPrice") {
				t.Fatalf("missing second limit price: got %v", err)
			}
			second.OrderPrice = "89"
			if err := validate("OCO", second); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRejectUnparsedConfirmation(t *testing.T) {
	if os.Getenv("CONFIRMATION_CHILD") == "1" {
		flag.CommandLine = flag.NewFlagSet("order", flag.ExitOnError)
		os.Args = []string{"order", "-account", "test", "-action", "cancel", "-order-id", "test", "-yes", "false"}
		main()
		return
	}
	// No credentials, and opening the database directory as a file must fail.
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRejectUnparsedConfirmation$")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"CONFIRMATION_CHILD=1", "PORTFOLIO_DB_PATH=."}
	out, err := cmd.CombinedOutput()
	if err == nil || cmd.ProcessState.ExitCode() != 2 || !strings.Contains(string(out), `unexpected argument "false"`) {
		t.Fatalf("expected usage error before account lookup, got %v: %s", err, out)
	}
}

func TestConditionalPreviewRejectsInvalidSingleLeg(t *testing.T) {
	for _, action := range []string{"create-conditional", "modify-conditional"} {
		for _, first := range []toss.ConditionRequest{
			{OrderSide: "HOLD", TriggerPrice: "100"},
			{OrderSide: "BUY", TriggerPrice: "100", OrderPrice: "99"},
		} {
			err := validateAction(action, "", "id", "MARKET", "1", "ABC", "SINGLE", "2030-01-01", first, nil)
			if err == nil {
				t.Errorf("%s accepted invalid SINGLE market leg %+v", action, first)
			}
		}
	}
}

func TestRejectInvalidOrderNumbers(t *testing.T) {
	for _, bad := range []string{"0", "-1", "oops"} {
		if _, err := buildModifyRequest("LIMIT", "1", bad, false); err == nil {
			t.Errorf("modify accepted price %q", bad)
		}
		if _, err := buildModifyRequest("MARKET", bad, "", false); err == nil {
			t.Errorf("modify accepted quantity %q", bad)
		}
		for _, action := range []string{"create-conditional", "modify-conditional"} {
			for i := range 5 {
				values := []string{"1", "100", "99", "90", "89"}
				values[i] = bad
				first := toss.ConditionRequest{OrderSide: "SELL", TriggerPrice: values[1], OrderPrice: values[2]}
				second := buildSecondLeg("SELL", values[3], values[4])
				if err := validateAction(action, "", "id", "LIMIT", values[0], "ABC", "OCO", "2030-01-01", first, second); err == nil {
					t.Errorf("%s accepted invalid quantity or prices %q", action, values)
				}
			}
		}
	}
}

func TestConditionalPreviewRejectsInvalidExpiration(t *testing.T) {
	first := toss.ConditionRequest{OrderSide: "SELL", TriggerPrice: "100"}
	for _, action := range []string{"create-conditional", "modify-conditional"} {
		for _, date := range []string{"2030-02-29", "2030-01-01extra"} {
			err := validateAction(action, "", "id", "MARKET", "1", "ABC", "SINGLE", date, first, nil)
			if err == nil || !strings.Contains(err.Error(), "-expire-date") {
				t.Errorf("%s expiry %q: got %v, want date error", action, date, err)
			}
		}
	}
}
