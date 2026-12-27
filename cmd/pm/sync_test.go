package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kadragon/portfolio-manager/internal/kis"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/services"
)

func TestRunSyncRejectsAccountWithoutBrokerLink(t *testing.T) {
	ctx := context.Background()
	c := newAccountContainer(t)
	c.KisCano = "12345678"
	c.KisAcntPrdtCd = "01"

	if _, err := c.Accounts.Create(ctx, "manual pension", numeric.Zero); err != nil {
		t.Fatalf("Create: %v", err)
	}

	err := runSync(ctx, c, []string{"-account", "manual pension"})
	if err == nil || !strings.Contains(err.Error(), "is not linked to KIS or Toss") {
		t.Fatalf("runSync error = %v; want missing broker link error", err)
	}
}

func TestRejectUnparsedConfirmation(t *testing.T) {
	c := newAccountContainer(t)
	err := runSync(t.Context(), c, []string{"-account", "test", "-confirm-empty", "false"})
	if err == nil || !strings.Contains(err.Error(), `unexpected argument "false"`) {
		t.Fatalf("expected argument error before account lookup, got %v", err)
	}
	err = runSync(t.Context(), c, []string{"-account", "test", "-confirm-empty=false"})
	if err == nil || !strings.Contains(err.Error(), "no account matches") {
		t.Fatalf("expected account lookup for explicit false, got %v", err)
	}
}

func TestSyncReportsWhetherBrokerSuppliedCash(t *testing.T) {
	ctx := t.Context()
	c := newAccountContainer(t)
	account, err := c.Accounts.Create(ctx, "test", numeric.FromInt(100))
	if err != nil {
		t.Fatal(err)
	}
	number := "12345678-01"
	account.KisAccountNo = &number
	if _, err := c.Accounts.Update(ctx, account); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		body, cash string
		updated    bool
	}{
		{`{"output1":[]}`, "100", false},
		{`{"output1":[],"output2":[{"dnca_tot_amt":"100"}]}`, "100", true},
		{`{"output1":[],"output2":[{"dnca_tot_amt":"0"}]}`, "0", true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, tc.body)
		}))
		t.Cleanup(srv.Close)
		store := &kis.MemoryTokenStore{}
		if err := store.Save("test", time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		client := &kis.DomesticBalanceClient{Session: &kis.Session{
			HTTP: srv.Client(), BaseURL: srv.URL, Env: "demo", Manager: kis.NewTokenManager(store, nil, 0),
		}}
		c.AccountSync = services.NewKisAccountSyncService(c.Accounts, c.Holdings, c.Stocks, c.Groups, client, "")
		out := captureDashboardOutput(t, func() error {
			return runSync(ctx, c, []string{"-account", "test"})
		})
		var got struct {
			CashBalance        string
			CashBalanceUpdated *bool
		}
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatal(err)
		}
		if got.CashBalance != tc.cash || got.CashBalanceUpdated == nil || *got.CashBalanceUpdated != tc.updated {
			t.Errorf("reply %s: got cash %q, updated %v, want %q, %t", tc.body, got.CashBalance, got.CashBalanceUpdated, tc.cash, tc.updated)
		}
	}
}
