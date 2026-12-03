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
			fmt.Fprint(w, holdingsOverviewJSON)
		case "/api/v1/exchange-rate":
			fmt.Fprint(w, `{"result":{"baseCurrency":"USD","quoteCurrency":"KRW","rate":"1000"}}`)
		default:
			t.Errorf("unexpected broker endpoint: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	c.EximClient = &services.EximClient{}
	acc, err := c.Accounts.Create(ctx, "TOSS", numeric.Zero)
	if err != nil {
		t.Fatal(err)
	}
	if err := runAccount(ctx, c, []string{"update", "-id", acc.ID.String(), "-toss-account-seq", "123"}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"default", nil, "0.01"},
		{"strict", []string{"-history-tolerance", "0"}, "0"},
		{"custom", []string{"-history-tolerance", "0.001"}, "0.001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := captureDashboardOutput(t, func() error {
				args := []string{"tax-harvest", "-account", "TOSS", "-headroom-krw", "180000", "-quantity-decimals", "3"}
				return runToss(ctx, c, append(args, tc.args...))
			})
			var report services.HarvestReport
			if err := json.Unmarshal(output, &report); err != nil {
				t.Fatal(err)
			}
			if report.Account != "TOSS" || report.HeadroomKRW != 180000 || report.QuantityDecimals != 3 ||
				report.HistoryTolerance.String() != tc.want || report.USDKRW.String() != "1000" ||
				!strings.Contains(report.EstimateNotice, "Actual settlement gains") || report.Symbols == nil || len(report.Symbols) != 0 {
				t.Fatalf("unexpected report: %s", output)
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
	for _, tolerance := range []string{"-0.001", "NaN", "Inf", "1e2147483647"} {
		args := []string{"tax-harvest", "-account", "TOSS", "-headroom-krw", "1", "-history-tolerance", tolerance}
		if err := runToss(context.Background(), c, args); err == nil || !strings.Contains(err.Error(), "-history-tolerance") {
			t.Errorf("tolerance %q: got %v, want validation error", tolerance, err)
		}
	}
}
