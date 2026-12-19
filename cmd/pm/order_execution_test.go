package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

func TestOrderExecutionList(t *testing.T) {
	ctx := context.Background()
	c := newAccountContainer(t)
	id := uuidx.New()
	if _, err := c.OrderExecutions.Create(ctx, models.OrderExecutionRecord{
		AccountID: &id, AccountName: "Savings", Ticker: "AAPL", Side: "buy",
		Quantity: 1, Currency: "USD", Status: "filled", Message: "ok",
		Exchange: "NASD", OrderType: "market",
	}); err != nil {
		t.Fatalf("Create filled: %v", err)
	}
	limitPrice := numeric.FromInt(70000)
	if _, err := c.OrderExecutions.Create(ctx, models.OrderExecutionRecord{
		AccountID: &id, AccountName: "Savings", Ticker: "005930", Side: "sell",
		Quantity: 2, Currency: "KRW", Status: "failed", Message: "rejected",
		Exchange: "KRX", OrderType: "limit", Price: &limitPrice, RawResponse: map[string]any{"account": "sensitive"},
	}); err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	if err := runOrderExecution(ctx, c, []string{"list", "-limit", "10"}); err != nil {
		t.Fatalf("order-execution list: %v", err)
	}
	if err := runOrderExecution(ctx, c, []string{"list", "-status", "failed", "-ticker", "005930"}); err != nil {
		t.Fatalf("order-execution filtered list: %v", err)
	}
	records, err := c.OrderExecutions.List(ctx, "005930", "failed", 20)
	if err != nil {
		t.Fatalf("List filtered records: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("filtered record count = %d, want 1", len(records))
	}
	if records[0].AccountID == nil || *records[0].AccountID != id || records[0].AccountName != "Savings" {
		t.Fatalf("wrong account: %+v", records[0])
	}
	encoded, err := json.Marshal(toOrderExecutionOutputs(records))
	if err != nil {
		t.Fatalf("marshal output: %v", err)
	}
	if strings.Contains(string(encoded), "RawResponse") || strings.Contains(string(encoded), "sensitive") {
		t.Fatalf("order execution output exposed raw response: %s", encoded)
	}
	if !strings.Contains(string(encoded), `"AccountID":"`+id.String()+`"`) || !strings.Contains(string(encoded), `"AccountName":"Savings"`) {
		t.Fatalf("missing account: %s", encoded)
	}
	// The limit order's type and price must be recoverable from the output.
	if !strings.Contains(string(encoded), `"OrderType":"limit"`) {
		t.Fatalf("order execution output missing limit order type: %s", encoded)
	}
	if !strings.Contains(string(encoded), `"Price":"70000"`) {
		t.Fatalf("order execution output missing limit price: %s", encoded)
	}
}

func TestOrderExecutionListRejectsInvalidLimit(t *testing.T) {
	ctx := context.Background()
	c := newAccountContainer(t)
	if err := runOrderExecution(ctx, c, []string{"list", "-limit", "0"}); err == nil {
		t.Fatal("expected error for non-positive limit")
	}
}
