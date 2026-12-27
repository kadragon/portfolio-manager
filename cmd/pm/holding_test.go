package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/db"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

func newHoldingContainer(t *testing.T) *container.Container {
	t.Helper()
	sqlDB, q, err := db.OpenMemory()
	if err != nil {
		t.Fatalf("OpenMemory: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return container.NewWithQueries(sqlDB, q)
}

func holdingFixtures(t *testing.T, ctx context.Context, c *container.Container) (models.Account, models.Stock) {
	t.Helper()
	acc, err := c.Accounts.Create(ctx, "ISA", numeric.Zero)
	if err != nil {
		t.Fatalf("Accounts.Create: %v", err)
	}
	g, err := c.Groups.Create(ctx, "성장주", 100.0)
	if err != nil {
		t.Fatalf("Groups.Create: %v", err)
	}
	stock, err := c.Stocks.Create(ctx, "AAPL", g.ID)
	if err != nil {
		t.Fatalf("Stocks.Create: %v", err)
	}
	return acc, stock
}

func mustDecimal(t *testing.T, s string) numeric.Decimal {
	t.Helper()
	d, err := numeric.FromString(s)
	if err != nil {
		t.Fatalf("FromString(%q): %v", s, err)
	}
	return d
}

func TestHoldingListEmptyAndAfterAdd(t *testing.T) {
	ctx := context.Background()
	c := newHoldingContainer(t)
	acc, stock := holdingFixtures(t, ctx, c)

	if err := runHolding(ctx, c, []string{"list", "-account", "ISA"}); err != nil {
		t.Fatalf("holding list (empty): %v", err)
	}
	holdings, err := c.Holdings.ListByAccount(ctx, acc.ID)
	if err != nil {
		t.Fatalf("ListByAccount: %v", err)
	}
	if len(holdings) != 0 {
		t.Fatalf("expected empty, got %d", len(holdings))
	}

	if _, err := c.Holdings.Create(ctx, acc.ID, stock.ID, mustDecimal(t, "10")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := runHolding(ctx, c, []string{"list", "-account", "ISA"}); err != nil {
		t.Fatalf("holding list: %v", err)
	}
	holdings, err = c.Holdings.ListByAccount(ctx, acc.ID)
	if err != nil {
		t.Fatalf("ListByAccount: %v", err)
	}
	if len(holdings) != 1 {
		t.Fatalf("expected 1 holding, got %d", len(holdings))
	}
}

func TestHoldingListAllAndGet(t *testing.T) {
	ctx := context.Background()
	c := newHoldingContainer(t)
	acc, stock := holdingFixtures(t, ctx, c)
	h, err := c.Holdings.Create(ctx, acc.ID, stock.ID, mustDecimal(t, "2"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := runHolding(ctx, c, []string{"list"}); err != nil {
		t.Fatalf("holding list all: %v", err)
	}
	if err := runHolding(ctx, c, []string{"get", "-id", h.ID.String()}); err != nil {
		t.Fatalf("holding get: %v", err)
	}
	output, err := enrichHoldings(ctx, c, []models.Holding{h})
	if err != nil {
		t.Fatalf("enrich holdings: %v", err)
	}
	if len(output) != 1 || output[0].AccountName != "ISA" || output[0].Ticker != "AAPL" || output[0].GroupName != "성장주" {
		t.Fatalf("unexpected enriched output: %+v", output)
	}
	if err := runHolding(ctx, c, []string{"get", "-id", uuidx.New().String()}); err == nil {
		t.Fatal("expected error for unknown id")
	}
}

func TestHoldingAdd(t *testing.T) {
	ctx := context.Background()
	c := newHoldingContainer(t)
	acc, stock := holdingFixtures(t, ctx, c)

	if err := runHolding(ctx, c, []string{"add", "-account", "ISA", "-stock", stock.ID.String(), "-qty", "12.5"}); err != nil {
		t.Fatalf("holding add: %v", err)
	}
	holdings, err := c.Holdings.ListByAccount(ctx, acc.ID)
	if err != nil {
		t.Fatalf("ListByAccount: %v", err)
	}
	if len(holdings) != 1 {
		t.Fatalf("expected 1 holding, got %d", len(holdings))
	}
	if holdings[0].StockID != stock.ID || !holdings[0].Quantity.Equal(mustDecimal(t, "12.5").Decimal) {
		t.Fatalf("unexpected holding: %+v", holdings[0])
	}
}

func TestHoldingAddInvalidStock(t *testing.T) {
	ctx := context.Background()
	c := newHoldingContainer(t)
	holdingFixtures(t, ctx, c)

	if err := runHolding(ctx, c, []string{"add", "-account", "ISA", "-stock", "not-a-uuid", "-qty", "1"}); err == nil {
		t.Fatal("expected error for invalid -stock")
	}
}

func TestHoldingAddByTickerExisting(t *testing.T) {
	ctx := context.Background()
	c := newHoldingContainer(t)
	acc, stock := holdingFixtures(t, ctx, c)

	// lowercase ticker exercises normalization to uppercase.
	if err := runHolding(ctx, c, []string{"add-by-ticker", "-account", "ISA", "-ticker", "aapl", "-qty", "3"}); err != nil {
		t.Fatalf("holding add-by-ticker: %v", err)
	}
	holdings, err := c.Holdings.ListByAccount(ctx, acc.ID)
	if err != nil {
		t.Fatalf("ListByAccount: %v", err)
	}
	if len(holdings) != 1 {
		t.Fatalf("expected 1 holding, got %d", len(holdings))
	}
	if holdings[0].StockID != stock.ID {
		t.Fatalf("expected stock %s, got %s", stock.ID, holdings[0].StockID)
	}
}

func TestHoldingAddByTickerNonexistent(t *testing.T) {
	ctx := context.Background()
	c := newHoldingContainer(t)
	acc, _ := holdingFixtures(t, ctx, c)

	if err := runHolding(ctx, c, []string{"add-by-ticker", "-account", "ISA", "-ticker", "NVDA", "-qty", "1"}); err == nil {
		t.Fatal("expected error for nonexistent ticker")
	}
	holdings, err := c.Holdings.ListByAccount(ctx, acc.ID)
	if err != nil {
		t.Fatalf("ListByAccount: %v", err)
	}
	if len(holdings) != 0 {
		t.Fatalf("expected no holding created, got %d", len(holdings))
	}
}

func TestHoldingBulk(t *testing.T) {
	ctx := context.Background()
	c := newHoldingContainer(t)
	acc, stock := holdingFixtures(t, ctx, c)

	g2, err := c.Groups.Create(ctx, "가치주", 0.0)
	if err != nil {
		t.Fatalf("Groups.Create: %v", err)
	}
	stock2, err := c.Stocks.Create(ctx, "MSFT", g2.ID)
	if err != nil {
		t.Fatalf("Stocks.Create: %v", err)
	}

	h1, err := c.Holdings.Create(ctx, acc.ID, stock.ID, mustDecimal(t, "1"))
	if err != nil {
		t.Fatalf("Create h1: %v", err)
	}
	h2, err := c.Holdings.Create(ctx, acc.ID, stock2.ID, mustDecimal(t, "2"))
	if err != nil {
		t.Fatalf("Create h2: %v", err)
	}

	updates := h1.ID.String() + ":10," + h2.ID.String() + ":20"
	if err := runHolding(ctx, c, []string{"bulk", "-account", "ISA", "-updates", updates}); err != nil {
		t.Fatalf("holding bulk: %v", err)
	}

	other, err := c.Accounts.Create(ctx, "Other", numeric.Zero)
	if err != nil {
		t.Fatal(err)
	}
	h3, err := c.Holdings.Create(ctx, other.ID, stock.ID, mustDecimal(t, "3"))
	if err != nil {
		t.Fatal(err)
	}
	mixed := h1.ID.String() + ":99," + h3.ID.String() + ":88"
	if err := runHolding(ctx, c, []string{"bulk", "-account", "ISA", "-updates", mixed}); err == nil {
		t.Fatal("expected mixed-account batch to fail")
	}
	got3, err := c.Holdings.GetByID(ctx, h3.ID)
	if err != nil || got3 == nil || !got3.Quantity.Equal(h3.Quantity.Decimal) {
		t.Fatalf("other account holding after rejected batch = %+v, %v", got3, err)
	}

	got1, err := c.Holdings.GetByID(ctx, h1.ID)
	if err != nil {
		t.Fatalf("GetByID h1: %v", err)
	}
	got2, err := c.Holdings.GetByID(ctx, h2.ID)
	if err != nil {
		t.Fatalf("GetByID h2: %v", err)
	}
	if !got1.Quantity.Equal(mustDecimal(t, "10").Decimal) || !got2.Quantity.Equal(mustDecimal(t, "20").Decimal) {
		t.Fatalf("bulk update not applied: h1=%s h2=%s", got1.Quantity, got2.Quantity)
	}
}

func TestHoldingBulkMalformed(t *testing.T) {
	ctx := context.Background()
	c := newHoldingContainer(t)
	holdingFixtures(t, ctx, c)

	cases := [][]string{
		{"bulk", "-account", "ISA", "-updates", ""},
		{"bulk", "-account", "ISA", "-updates", "no-colon-here"},
		{"bulk", "-account", "ISA", "-updates", "not-a-uuid:10"},
		{"bulk", "-account", "ISA", "-updates", uuidx.New().String() + ":not-a-number"},
	}
	for _, args := range cases {
		if err := runHolding(ctx, c, args); err == nil {
			t.Fatalf("expected error for args %v", args)
		}
	}
}

func TestHoldingUpdate(t *testing.T) {
	ctx := context.Background()
	c := newHoldingContainer(t)
	acc, stock := holdingFixtures(t, ctx, c)

	h, err := c.Holdings.Create(ctx, acc.ID, stock.ID, mustDecimal(t, "1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := runHolding(ctx, c, []string{"update", "-id", h.ID.String(), "-qty", "99"}); err != nil {
		t.Fatalf("holding update: %v", err)
	}
	got, err := c.Holdings.GetByID(ctx, h.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if !got.Quantity.Equal(mustDecimal(t, "99").Decimal) {
		t.Fatalf("expected qty 99, got %s", got.Quantity)
	}
}

func TestHoldingUpdateUnknownID(t *testing.T) {
	ctx := context.Background()
	c := newHoldingContainer(t)
	holdingFixtures(t, ctx, c)

	if err := runHolding(ctx, c, []string{"update", "-id", uuidx.New().String(), "-qty", "1"}); err == nil {
		t.Fatal("expected error for unknown id")
	}
}

func TestHoldingDelete(t *testing.T) {
	ctx := context.Background()
	c := newHoldingContainer(t)
	acc, stock := holdingFixtures(t, ctx, c)

	h, err := c.Holdings.Create(ctx, acc.ID, stock.ID, mustDecimal(t, "1"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := runHolding(ctx, c, []string{"delete", "-id", h.ID.String()}); err != nil {
		t.Fatalf("holding delete: %v", err)
	}
	got, err := c.Holdings.GetByID(ctx, h.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got != nil {
		t.Fatalf("expected holding deleted, got %+v", got)
	}
}

func TestHoldingDeleteUnknownID(t *testing.T) {
	ctx := context.Background()
	c := newHoldingContainer(t)
	holdingFixtures(t, ctx, c)

	if err := runHolding(ctx, c, []string{"delete", "-id", uuidx.New().String()}); err == nil {
		t.Fatal("expected error for unknown id")
	}
}

func TestHoldingUnknownVerb(t *testing.T) {
	ctx := context.Background()
	c := newHoldingContainer(t)

	if err := runHolding(ctx, c, []string{"frobnicate"}); err == nil {
		t.Fatal("expected error for unknown verb")
	}
	if err := runHolding(ctx, c, nil); err == nil {
		t.Fatal("expected error for no args")
	}
}

func TestHoldingListTickerFilterAndBrief(t *testing.T) {
	ctx := context.Background()
	c := newHoldingContainer(t)
	acc, aapl := holdingFixtures(t, ctx, c)
	other, err := c.Accounts.Create(ctx, "연금저축", numeric.Zero)
	if err != nil {
		t.Fatalf("Accounts.Create: %v", err)
	}
	msft, err := c.Stocks.Create(ctx, "MSFT", aapl.GroupID)
	if err != nil {
		t.Fatalf("Stocks.Create: %v", err)
	}
	for _, h := range []struct {
		account uuidx.UUID
		stock   uuidx.UUID
		qty     string
	}{{acc.ID, msft.ID, "3"}, {acc.ID, aapl.ID, "10"}, {other.ID, aapl.ID, "16"}} {
		if _, err := c.Holdings.Create(ctx, h.account, h.stock, mustDecimal(t, h.qty)); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"brief sorted by ticker", []string{"list", "-account", "ISA", "-brief"}, "AAPL\t\t10\nMSFT\t\t3\n"},
		{"ticker filter with account", []string{"list", "-account", "연금저축", "-ticker", "aapl", "-brief"}, "AAPL\t\t16\n"},
		{"ticker filter across accounts", []string{"list", "-ticker", "AAPL", "-brief"}, "AAPL\t\t10\tISA\nAAPL\t\t16\t연금저축\n"},
		{"unknown ticker", []string{"list", "-ticker", "NVDA", "-brief"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := captureDashboardOutput(t, func() error { return runHolding(ctx, c, tc.args) })
			if string(got) != tc.want {
				t.Fatalf("output = %q, want %q", got, tc.want)
			}
		})
	}

	got := captureDashboardOutput(t, func() error {
		return runHolding(ctx, c, []string{"list", "-account", "ISA", "-ticker", "MSFT"})
	})
	var rows []holdingOutput
	if err := json.Unmarshal(got, &rows); err != nil {
		t.Fatalf("unmarshal %q: %v", got, err)
	}
	if len(rows) != 1 || rows[0].Ticker != "MSFT" {
		t.Fatalf("JSON rows = %+v, want only MSFT", rows)
	}
}

func TestHoldingAmbiguousTicker(t *testing.T) {
	ctx := context.Background()
	c := newHoldingContainer(t)
	acc, first := holdingFixtures(t, ctx, c)
	second, err := c.Stocks.Create(ctx, first.Ticker, mustGroup(t, ctx, c, "other").ID)
	if err != nil {
		t.Fatal(err)
	}
	err = runHolding(ctx, c, []string{"add-by-ticker", "-account", acc.Name, "-ticker", "aapl", "-qty", "1"})
	if err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("want ambiguous ticker error, got %v", err)
	}
	if err := runHolding(ctx, c, []string{"add", "-account", acc.Name, "-stock", second.ID.String(), "-qty", "1"}); err != nil {
		t.Fatal(err)
	}
	if rows, err := c.Holdings.ListAll(ctx); err != nil || len(rows) != 1 || rows[0].StockID != second.ID {
		t.Fatalf("want only the explicit stock: %v, %v", rows, err)
	}
}
