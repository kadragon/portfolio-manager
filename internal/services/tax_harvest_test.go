package services

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/toss"
	"github.com/shopspring/decimal"
)

func TestEstimateTaxHarvest(t *testing.T) {
	ctx := context.Background()
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			fmt.Fprint(w, `{"access_token":"fixture","token_type":"Bearer","expires_in":3600}`)
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("non-read broker request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		switch r.URL.Path {
		case "/api/v1/holdings":
			if r.Header.Get("X-Tossinvest-Account") != "123" {
				t.Error("holdings requested for wrong account")
			}
			fmt.Fprint(w, `{"result":{"items":[
				{"symbol":"KR","marketCountry":"KR","currency":"KRW","quantity":"1","lastPrice":"10"},
				{"symbol":"ZERO","marketCountry":"US","currency":"USD","quantity":"0","lastPrice":"100"},
				{"symbol":"BADPRICE","marketCountry":"US","currency":"USD","quantity":"1","lastPrice":"0"},
				{"symbol":"SPLIT","marketCountry":"US","currency":"USD","quantity":"2","lastPrice":"100"},
				{"symbol":"TIED","marketCountry":"US","currency":"USD","quantity":"1","lastPrice":"100"},
				{"symbol":"NOFX","marketCountry":"US","currency":"USD","quantity":"1","lastPrice":"100","averagePurchasePrice":"40"},
				{"symbol":"BROKEN","marketCountry":"US","currency":"USD","quantity":"1","lastPrice":"100","averagePurchasePrice":"40"},
				{"symbol":"AAA","marketCountry":"US","currency":"USD","quantity":"3.25","lastPrice":"100","averagePurchasePrice":"40"},
				{"symbol":"AAA","marketCountry":"US","currency":"USD","quantity":"1.75","lastPrice":"100","averagePurchasePrice":"60"}
			]}}`)
		case "/api/v1/exchange-rate":
			if q.Get("dateTime") != "" || q.Get("baseCurrency") != "USD" || q.Get("quoteCurrency") != "KRW" {
				t.Errorf("unexpected current rate query: %v", q)
			}
			fmt.Fprint(w, `{"result":{"baseCurrency":"USD","quoteCurrency":"KRW","rate":"1000"}}`)
		case "/api/v1/orders":
			if r.Header.Get("X-Tossinvest-Account") != "123" || q.Get("status") != "CLOSED" {
				t.Error("orders requested without account or CLOSED status")
			}
			switch q.Get("symbol") {
			case "AAA":
				if q.Get("cursor") == "" {
					fmt.Fprint(w, `{"result":{"orders":[
						{"orderId":"sell","symbol":"AAA","side":"SELL","status":"CANCELED","currency":"USD",
						 "execution":{"filledQuantity":"3","filledAt":"2026-01-06T09:00:00+09:00"}},
						{"orderId":"buy2","symbol":"AAA","side":"BUY","currency":"USD",
						 "execution":{"filledQuantity":"4","filledAmount":"240","commission":"4","filledAt":"2026-01-05T09:00:00+09:00"}}
					],"hasNext":true,"nextCursor":"older"}}`)
				} else if q.Get("cursor") == "older" {
					fmt.Fprint(w, `{"result":{"orders":[
						{"orderId":"closed-buy","symbol":"AAA","side":"BUY","currency":"USD",
						 "execution":{"filledQuantity":"2","filledAmount":"10","commission":"0","filledAt":"2025-12-29T12:00:00Z"}},
						{"orderId":"closed-sell","symbol":"AAA","side":"SELL","currency":"USD",
						 "execution":{"filledQuantity":"2","filledAt":"2025-12-30T12:00:00Z"}},
						{"orderId":"no-fill","symbol":"AAA","side":"BUY","execution":{"filledQuantity":"0"}},
						{"orderId":"buy1","symbol":"AAA","side":"BUY","currency":"USD",
						 "execution":{"filledQuantity":"4","filledAmount":"80","commission":"4","filledAt":"2026-01-02T16:00:00Z"}}
					],"hasNext":false}}`)
				} else {
					t.Errorf("unexpected cursor %s", q.Get("cursor"))
					w.WriteHeader(http.StatusBadRequest)
				}
			case "SPLIT", "NOFX":
				fmt.Fprintf(w, `{"result":{"orders":[{"orderId":"buy","symbol":%q,"side":"BUY","currency":"USD",
					"execution":{"filledQuantity":"1","filledAmount":"10","commission":"0","filledAt":"2026-02-01T12:00:00Z"}}],"hasNext":false}}`, q.Get("symbol"))
			case "TIED":
				fmt.Fprint(w, `{"result":{"orders":[
					{"orderId":"buy","symbol":"TIED","side":"BUY","currency":"USD","orderedAt":"2026-01-05T09:00:00Z",
					 "execution":{"filledQuantity":"2","filledAmount":"10","commission":"0","filledAt":"2026-01-05T11:00:00Z"}},
					{"orderId":"sell","symbol":"TIED","side":"SELL","currency":"USD","orderedAt":"2026-01-05T10:00:00Z",
					 "execution":{"filledQuantity":"1","filledAt":"2026-01-05T11:00:00Z"}}
				],"hasNext":false}}`)
			case "BROKEN":
				fmt.Fprint(w, `{"result":{"orders":[],"hasNext":true,"nextCursor":"repeat"}}`)
			default:
				t.Errorf("unexpected order symbol %s", q.Get("symbol"))
				w.WriteHeader(http.StatusBadRequest)
			}
		default:
			t.Errorf("unexpected broker endpoint: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(broker.Close)
	exim := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/site/program/financial/exchangeJSON" ||
			q.Get("data") != "AP01" || q.Get("authkey") != "fixture" {
			t.Errorf("unexpected EXIM request: %s %s", r.Method, r.URL)
		}
		switch q.Get("searchdate") {
		case "20260103":
			fmt.Fprint(w, `[]`)
		case "20260102":
			fmt.Fprint(w, `[{"result":1,"cur_unit":"USD","deal_bas_r":"1,000"}]`)
		case "20260105":
			fmt.Fprint(w, `[{"result":1,"cur_unit":"USD","deal_bas_r":"1,100"}]`)
		case "20260201":
			fmt.Fprint(w, `[{"result":4}]`)
		default:
			t.Errorf("unexpected EXIM rate date: %s", q.Get("searchdate"))
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(exim.Close)
	client := toss.NewClient(broker.Client(), broker.URL, "client", "fixture")
	eximClient := &EximClient{HTTPClient: exim.Client(), BaseURL: exim.URL, AuthKey: "fixture"}
	report, err := EstimateTaxHarvest(ctx, client, eximClient, "TOSS", "123", 180000, 0, decimal.New(1, -2))
	if err != nil {
		t.Fatal(err)
	}
	if report.Account != "TOSS" || report.HeadroomKRW != 180000 || report.USDKRW.String() != "1000" || len(report.Symbols) != 6 {
		t.Fatalf("unexpected report: %+v", report)
	}
	aaa := report.Symbols[0]
	if aaa.Symbol != "AAA" || aaa.Status != "estimated" || aaa.HistoryStatus != "estimated" ||
		aaa.HistoryQuantity == nil || aaa.HistoryQuantity.String() != "5" ||
		aaa.FIFO == nil || aaa.MovingAverage == nil || aaa.Warning != "" || aaa.UnknownBasisQuantity != nil {
		t.Fatalf("AAA lacked estimates: %+v", aaa)
	}
	if aaa.TossAverage == nil || aaa.TossAverage.Quantity.String() != "3" ||
		aaa.TossAverage.CostBasisKRW.String() != "141000" || aaa.TossAverage.GainKRW.String() != "158700" {
		t.Fatalf("AAA did not size by the quantity-weighted Toss average: %+v", aaa.TossAverage)
	}
	if aaa.FIFO.Quantity.String() != "4" || aaa.FIFO.GainKRW.String() != "177300" ||
		aaa.FIFO.GrossProceedsUSD.String() != "400" || aaa.FIFO.NetProceedsKRW.String() != "399600" ||
		aaa.FIFO.CostBasisKRW.String() != "222300" || aaa.FIFO.UnusedHeadroomKRW.String() != "2700" ||
		aaa.MovingAverage.Quantity.String() != "3" || aaa.MovingAverage.GainKRW.String() != "167550" {
		t.Fatalf("wrong estimates: %+v", report)
	}
	invalid := report.Symbols[1]
	if invalid.Status != "invalid_holding" || invalid.Reason == "" || invalid.TossAverage != nil || invalid.HistoryStatus != "" {
		t.Fatalf("unexpected invalid holding result: %+v", invalid)
	}
	for i, want := range []struct {
		historyStatus string
		hasTossBasis  bool
	}{
		{"history_unavailable", true},
		{"basis_unavailable", true},
		{"history_mismatch", false},
		{"invalid_history", false},
	} {
		pos := report.Symbols[i+2]
		if pos.HistoryStatus != want.historyStatus || pos.HistoryReason == "" || pos.FIFO != nil || pos.MovingAverage != nil {
			t.Fatalf("unexpected %s result: %+v", want.historyStatus, pos)
		}
		if want.hasTossBasis {
			if pos.Status != "estimated" || pos.TossAverage == nil || pos.TossAverage.GainKRW.String() != "59900" {
				t.Errorf("expected Toss average despite failed %s: %+v", want.historyStatus, pos)
			}
		} else if pos.Status != "basis_unavailable" || pos.Reason == "" || pos.TossAverage != nil {
			t.Errorf("expected missing Toss basis: %+v", pos)
		}
	}
}

func TestEstimateTaxHarvestMismatch(t *testing.T) {
	fixtures := map[string]struct {
		held, history, excluded string
	}{
		"QQQ":      {"33.693167", "33.692333", "0.000834"},
		"SPY":      {"6.546644", "6.540773", "0.005871"},
		"BOUNDARY": {"1.01", "1", "0.01"},
		"SCHD":     {"1.010001", "1", ""},
		"EXCESS":   {"1", "1.000001", ""},
		"VYM":      {"58", "1", ""},
		"NOLOTS":   {"0.001", "0", ""},
		"OVERSOLD": {"1.001", "1", ""},
	}
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			fmt.Fprint(w, `{"access_token":"fixture","token_type":"Bearer","expires_in":3600}`)
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("non-read broker request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/api/v1/holdings":
			fmt.Fprint(w, `{"result":{"items":[`)
			separator := ""
			for symbol, fixture := range fixtures {
				fmt.Fprintf(w, `%s{"symbol":%q,"marketCountry":"US","currency":"USD","quantity":%q,"lastPrice":"100","averagePurchasePrice":"40"}`,
					separator, symbol, fixture.held)
				separator = ","
			}
			fmt.Fprint(w, `]}}`)
		case "/api/v1/exchange-rate":
			fmt.Fprint(w, `{"result":{"baseCurrency":"USD","quoteCurrency":"KRW","rate":"1000"}}`)
		case "/api/v1/orders":
			symbol := r.URL.Query().Get("symbol")
			switch symbol {
			case "NOLOTS":
				fmt.Fprint(w, `{"result":{"orders":[]}}`)
			case "OVERSOLD":
				fmt.Fprint(w, `{"result":{"orders":[
					{"orderId":"sell","symbol":"OVERSOLD","side":"SELL","currency":"USD",
					 "execution":{"filledQuantity":"1","filledAt":"2026-01-02T09:00:00+09:00"}},
					{"orderId":"buy","symbol":"OVERSOLD","side":"BUY","currency":"USD",
					 "execution":{"filledQuantity":"2","filledAmount":"10","commission":"0","filledAt":"2026-01-05T09:00:00+09:00"}}
				]}}`)
			default:
				fmt.Fprintf(w, `{"result":{"orders":[{"orderId":"buy","symbol":%q,"side":"BUY","currency":"USD",
					"execution":{"filledQuantity":%q,"filledAmount":"10","commission":"0","filledAt":"2026-01-05T09:00:00+09:00"}}]}}`,
					symbol, fixtures[symbol].history)
			}
		default:
			t.Errorf("unexpected broker endpoint: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(broker.Close)
	exim := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"result":1,"cur_unit":"USD","deal_bas_r":"1000"}]`)
	}))
	t.Cleanup(exim.Close)
	client := toss.NewClient(broker.Client(), broker.URL, "client", "fixture")
	eximClient := &EximClient{HTTPClient: exim.Client(), BaseURL: exim.URL, AuthKey: "fixture"}
	for _, tc := range []struct {
		name      string
		tolerance decimal.Decimal
		estimated string
	}{
		{"default", decimal.New(1, -2), "BOUNDARY,QQQ,SPY"},
		{"strict", decimal.Zero, ""},
		{"custom", decimal.New(1, -3), "QQQ"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := EstimateTaxHarvest(context.Background(), client, eximClient, "TOSS", "123", 5000000, 6, tc.tolerance)
			if err != nil {
				t.Fatal(err)
			}
			if len(report.Symbols) != len(fixtures) {
				t.Fatalf("got %d symbols, want %d", len(report.Symbols), len(fixtures))
			}
			var estimated []string
			for _, pos := range report.Symbols {
				fixture := fixtures[pos.Symbol]
				if pos.HistoryQuantity == nil || pos.HistoryQuantity.String() != fixture.history {
					t.Errorf("%s: unexpected history quantity: %v", pos.Symbol, pos.HistoryQuantity)
				}
				if len(pos.AppliedSplits) != 0 {
					t.Errorf("%s: unexpected split adjustments: %v", pos.Symbol, pos.AppliedSplits)
				}
				if pos.Symbol == "VYM" && (pos.Status != "estimated" || pos.TossAverage == nil ||
					pos.TossAverage.Quantity.String() != "58" || pos.TossAverage.GainKRW.String() != "3474200") {
					t.Errorf("VYM should size from all held shares regardless of history: %+v", pos)
				}
				if pos.HistoryStatus == "estimated" {
					estimated = append(estimated, pos.Symbol)
					if pos.Warning == "" || pos.UnknownBasisQuantity == nil ||
						pos.UnknownBasisQuantity.String() != fixture.excluded {
						t.Errorf("%s: want a warning and %s unknown shares, got %+v", pos.Symbol, fixture.excluded, pos)
					}
					if pos.FIFO == nil || pos.MovingAverage == nil ||
						pos.FIFO.Quantity.String() != fixture.history || pos.MovingAverage.Quantity.String() != fixture.history ||
						pos.FIFO.CostBasisKRW.String() != "10000" || pos.MovingAverage.CostBasisKRW.String() != "10000" {
						t.Errorf("%s: want both estimates limited to %s known shares, got %+v", pos.Symbol, fixture.history, pos)
					}
				} else if pos.HistoryStatus != "history_mismatch" || pos.HistoryReason == "" || pos.FIFO != nil ||
					pos.MovingAverage != nil || pos.Warning != "" || pos.UnknownBasisQuantity != nil {
					t.Errorf("%s: want history_mismatch without estimates, got %+v", pos.Symbol, pos)
				}
			}
			if got := strings.Join(estimated, ","); got != tc.estimated {
				t.Errorf("estimated %q, want %q", got, tc.estimated)
			}
		})
	}
}

func TestEstimateTaxHarvestStockSplit(t *testing.T) {
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			fmt.Fprint(w, `{"access_token":"fixture","token_type":"Bearer","expires_in":3600}`)
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("non-read broker request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/api/v1/holdings":
			fmt.Fprint(w, `{"result":{"items":[
				{"symbol":"SCHD","marketCountry":"US","currency":"USD","quantity":"344.125203","lastPrice":"100"}
			]}}`)
		case "/api/v1/exchange-rate":
			fmt.Fprint(w, `{"result":{"baseCurrency":"USD","quoteCurrency":"KRW","rate":"1000"}}`)
		case "/api/v1/orders":
			q := r.URL.Query()
			if q.Get("symbol") != "SCHD" || q.Get("status") != "CLOSED" {
				t.Errorf("unexpected orders query: %v", q)
			}
			// The pre-split sale is October 10 in New York and October 11 in UTC.
			fmt.Fprint(w, `{"result":{"orders":[
				{"orderId":"post-buy","symbol":"SCHD","side":"BUY","currency":"USD","orderedAt":"2024-10-10T15:00:00Z",
				 "execution":{"filledQuantity":"63.758709","filledAmount":"1274.17418","commission":"1","filledAt":"2024-10-11T04:00:00Z"}},
				{"orderId":"pre-sell","symbol":"SCHD","side":"SELL","currency":"USD",
				 "execution":{"filledQuantity":"1","filledAt":"2024-10-11T01:00:00Z"}},
				{"orderId":"pre-buy","symbol":"SCHD","side":"BUY","currency":"USD",
				 "execution":{"filledQuantity":"94.455498","filledAmount":"2832.66494","commission":"1","filledAt":"2024-10-10T14:00:00Z"}}
			]}}`)
		default:
			t.Errorf("unexpected broker endpoint: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(broker.Close)
	exim := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("searchdate") {
		case "20241010":
			fmt.Fprint(w, `[{"result":1,"cur_unit":"USD","deal_bas_r":"1000"}]`)
		case "20241011":
			fmt.Fprint(w, `[{"result":1,"cur_unit":"USD","deal_bas_r":"1200"}]`)
		default:
			t.Errorf("expected buy date in Korea, got %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(exim.Close)
	client := toss.NewClient(broker.Client(), broker.URL, "client", "fixture")
	eximClient := &EximClient{HTTPClient: exim.Client(), BaseURL: exim.URL, AuthKey: "fixture"}
	report, err := EstimateTaxHarvest(context.Background(), client, eximClient, "TOSS", "123", 50000000, 6, decimal.Zero)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Symbols) != 1 {
		t.Fatalf("unexpected positions: %+v", report.Symbols)
	}
	pos := report.Symbols[0]
	if pos.HistoryStatus != "estimated" || pos.HistoryQuantity == nil || pos.HistoryQuantity.String() != "344.125203" ||
		pos.UnknownBasisQuantity != nil || pos.Status != "basis_unavailable" || pos.TossAverage != nil {
		t.Fatalf("SCHD did not reconcile exactly: %+v", pos)
	}
	for _, estimate := range []*HarvestEstimate{pos.FIFO, pos.MovingAverage} {
		// 93.455498 * $30 * 1000 + 63.758709 * $20 * 1200.
		if estimate == nil || estimate.Quantity.String() != "344.125203" || estimate.CostBasisKRW.String() != "4333873.956" {
			t.Errorf("SCHD quantity or basis changed: %+v", estimate)
		}
	}
	output, err := json.Marshal(pos)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), `"applied_splits":[{"effective_at":"2024-10-11T04:00:00Z","ratio":"3"}]`) {
		t.Errorf("SCHD split missing from output: %s", output)
	}
}
