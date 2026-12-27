package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/services"
)

func TestTossTaxHarvest(t *testing.T) {
	ctx := context.Background()
	c := newTossContainer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("non-read broker request: %s %s", r.Method, r.URL.Path)
		}
		switch r.URL.Path {
		case "/api/v1/holdings":
			if r.Header.Get("X-Tossinvest-Account") != "123" {
				t.Error("holdings requested for wrong account")
			}
			fmt.Fprint(w, `{"result":{"items":[
				{"symbol":"QQQ","marketCountry":"US","currency":"USD","quantity":"4.4",
				 "lastPrice":"665.86","averagePurchasePrice":"391.434591"}
			]}}`)
		case "/api/v1/exchange-rate":
			fmt.Fprint(w, `{"result":{"baseCurrency":"USD","quoteCurrency":"KRW","rate":"1324.62"}}`)
		default:
			t.Errorf("unexpected broker endpoint: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	c.EximClient = nil
	acc, err := c.Accounts.Create(ctx, "TOSS", numeric.Zero)
	if err != nil {
		t.Fatal(err)
	}
	if err := runAccount(ctx, c, []string{"update", "-id", acc.ID.String(), "-toss-account-seq", "123"}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name          string
		headroom      string
		args          []string
		wantTolerance string
		wantKRW       int64
		wantUnused    string
	}{
		{"default", "2119802", nil, "0.01", 2119802, "524241.55529593"},
		{"padded", "02000000", nil, "0.01", 2000000, "404439.55529593"},
		{"strict", "2119802", []string{"-history-tolerance", "0"}, "0", 2119802, "524241.55529593"},
		{"custom", "02119802", []string{"-history-tolerance", "0.001"}, "0.001", 2119802, "524241.55529593"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := captureDashboardOutput(t, func() error {
				args := []string{"tax-harvest", "-account", "TOSS", "-headroom-krw", tc.headroom, "-quantity-decimals", "03"}
				return runToss(ctx, c, append(args, tc.args...))
			})
			var report services.HarvestReport
			if err := json.Unmarshal(output, &report); err != nil {
				t.Fatal(err)
			}
			if report.Account != "TOSS" || report.HeadroomKRW != tc.wantKRW || report.QuantityDecimals != 3 ||
				report.HistoryTolerance.String() != tc.wantTolerance || report.USDKRW.String() != "1324.62" ||
				report.RecommendedMethod != "toss_average" || !strings.Contains(report.EstimateNotice, "may diverge") ||
				!strings.Contains(report.EstimateNotice, "Actual settlement gains") || len(report.Symbols) != 1 ||
				!strings.Contains(string(output), `"toss_average":`) {
				t.Fatalf("unexpected report: %s", output)
			}
			pos := report.Symbols[0]
			if pos.Symbol != "QQQ" || pos.Status != "estimated" || pos.HistoryStatus != "basis_unavailable" ||
				!strings.Contains(pos.HistoryReason, "EXIM_AUTH_KEY") || pos.FIFO != nil || pos.MovingAverage != nil ||
				pos.TossAverage == nil {
				t.Fatalf("unexpected QQQ position: %s", output)
			}
			// The 0.1% fee estimates net USD 2,926.854216 vs. the observed USD 2,926.81.
			estimate := pos.TossAverage
			if estimate.Quantity.String() != "4.4" || estimate.NetProceedsUSD.String() != "2926.854216" ||
				estimate.CostBasisKRW.String() != "2281409.18689385" || estimate.GainKRW.String() != "1595560.44470407" ||
				estimate.UnusedHeadroomKRW.String() != tc.wantUnused {
				t.Fatalf("unexpected QQQ estimate: %+v", estimate)
			}
		})
	}
}

func TestTossTaxHarvestInput(t *testing.T) {
	c := newTossContainer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request before input validation: %s", r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	for _, args := range [][]string{
		{"-headroom-krw", "1"},
		{"-account", "TOSS"},
		{"-account", "TOSS", "-headroom-krw", "-1"},
		{"-account", "TOSS", "-headroom-krw", "1", "-quantity-decimals", "7"},
	} {
		if err := runToss(context.Background(), c, append([]string{"tax-harvest"}, args...)); err == nil || !strings.Contains(err.Error(), "positive -headroom") {
			t.Errorf("args %v: got %v, want validation error", args, err)
		}
	}
	for _, raw := range []string{"0", "000", "0x10", "0o10", "0b10", "1_000", "1.5", "1e3", "9223372036854775808"} {
		args := []string{"tax-harvest", "-account", "TOSS", "-headroom-krw", raw}
		if err := runToss(t.Context(), c, args); err == nil || !strings.Contains(err.Error(), "headroom-krw") {
			t.Errorf("headroom %q: got %v, want -headroom-krw error", raw, err)
		}
	}
	args := []string{"tax-harvest", "-account", "TOSS", "-headroom-krw", "1", "-quantity-decimals", "0x3"}
	if err := runToss(t.Context(), c, args); err == nil || !strings.Contains(err.Error(), "quantity-decimals") {
		t.Errorf("got %v, want decimal precision error", err)
	}
	for _, tolerance := range []string{"-0.001", "NaN", "Inf", "1e2147483647"} {
		args := []string{"tax-harvest", "-account", "TOSS", "-headroom-krw", "1", "-history-tolerance", tolerance}
		if err := runToss(context.Background(), c, args); err == nil || !strings.Contains(err.Error(), "-history-tolerance") {
			t.Errorf("tolerance %q: got %v, want validation error", tolerance, err)
		}
	}
}
