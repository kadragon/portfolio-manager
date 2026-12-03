package services

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/toss"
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
				{"symbol":"NOFX","marketCountry":"US","currency":"USD","quantity":"1","lastPrice":"100"},
				{"symbol":"BROKEN","marketCountry":"US","currency":"USD","quantity":"1","lastPrice":"100"},
				{"symbol":"AAA","marketCountry":"US","currency":"USD","quantity":"3.25","lastPrice":"100"},
				{"symbol":"AAA","marketCountry":"US","currency":"USD","quantity":"1.75","lastPrice":"100"}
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
	report, err := EstimateTaxHarvest(ctx, client, eximClient, "TOSS", "123", 180000, 0)
	if err != nil {
		t.Fatal(err)
	}
	if report.Account != "TOSS" || report.HeadroomKRW != 180000 || report.USDKRW.String() != "1000" || len(report.Symbols) != 6 {
		t.Fatalf("unexpected report: %+v", report)
	}
	aaa := report.Symbols[0]
	if aaa.Symbol != "AAA" || aaa.Status != "estimated" || aaa.HistoryQuantity == nil || aaa.HistoryQuantity.String() != "5" ||
		aaa.FIFO == nil || aaa.MovingAverage == nil {
		t.Fatalf("AAA lacked estimates: %+v", report)
	}
	if aaa.FIFO.Quantity.String() != "4" || aaa.FIFO.GainKRW.String() != "177300" ||
		aaa.FIFO.GrossProceedsUSD.String() != "400" || aaa.FIFO.NetProceedsKRW.String() != "399600" ||
		aaa.FIFO.CostBasisKRW.String() != "222300" || aaa.FIFO.UnusedHeadroomKRW.String() != "2700" ||
		aaa.MovingAverage.Quantity.String() != "3" || aaa.MovingAverage.GainKRW.String() != "167550" {
		t.Fatalf("wrong estimates: %+v", report)
	}
	for i, status := range []string{"invalid_holding", "history_unavailable", "basis_unavailable", "history_mismatch", "invalid_history"} {
		pos := report.Symbols[i+1]
		if pos.Status != status || pos.Reason == "" || pos.FIFO != nil || pos.MovingAverage != nil {
			t.Fatalf("unexpected %s result: %+v", status, pos)
		}
	}
}
