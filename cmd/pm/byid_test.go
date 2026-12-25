package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

type runResource func(context.Context, *container.Container, []string) error

func TestVerbsByIDRejectBadAndUnknownID(t *testing.T) {
	c := newAccountContainer(t)
	const unknown = "00000000000000000000000000000001"
	for _, tc := range []struct {
		kind  string
		run   runResource
		verbs [][]string // verb and its other flags
	}{
		{"account", runAccount, [][]string{{"get"}, {"delete"}, {"update", "-name", "x"}, {"set-cash", "-cash", "1"}}},
		{"group", runGroup, [][]string{{"get"}, {"delete"}}},
		{"stock", runStock, [][]string{{"get"}, {"delete"}}},
		{"deposit", runDeposit, [][]string{{"get"}, {"delete"}, {"update", "-amount", "1"}}},
		{"holding", runHolding, [][]string{{"get"}, {"delete"}}},
	} {
		for _, verb := range tc.verbs {
			t.Run(tc.kind+" "+verb[0], func(t *testing.T) {
				_, parseErr := uuidx.Parse("nope")
				for id, want := range map[string]string{
					"nope":  "invalid -id: " + parseErr.Error(),
					unknown: tc.kind + " " + unknown + " not found",
				} {
					err := tc.run(context.Background(), c, append(verb[:len(verb):len(verb)], "-id", id))
					if err == nil || err.Error() != want {
						t.Errorf("-id %s: error = %v, want %q", id, err, want)
					}
				}
			})
		}
	}
}

func TestDeleteByIDRemovesRowAndReportsIt(t *testing.T) {
	ctx := context.Background()
	c := newAccountContainer(t)
	group, err := c.Groups.Create(ctx, "g", 100)
	if err != nil {
		t.Fatal(err)
	}
	stock, err := c.Stocks.Create(ctx, "005930", group.ID)
	if err != nil {
		t.Fatal(err)
	}
	account, err := c.Accounts.Create(ctx, "a", numeric.Zero)
	if err != nil {
		t.Fatal(err)
	}
	holding, err := c.Holdings.Create(ctx, account.ID, stock.ID, numeric.FromInt(1))
	if err != nil {
		t.Fatal(err)
	}
	deposit, err := c.Deposits.Create(ctx, numeric.FromInt(1), datex.New(2026, 1, 2), sql.NullString{})
	if err != nil {
		t.Fatal(err)
	}

	// Children first: foreign keys keep a stock or group that is still in use.
	for _, tc := range []struct {
		kind string
		run  runResource
		id   uuidx.UUID
	}{
		{"holding", runHolding, holding.ID},
		{"stock", runStock, stock.ID},
		{"group", runGroup, group.ID},
		{"account", runAccount, account.ID},
		{"deposit", runDeposit, deposit.ID},
	} {
		out := captureDashboardOutput(t, func() error {
			return tc.run(ctx, c, []string{"delete", "-id", tc.id.String()})
		})
		var got map[string]string
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("%s: decode %q: %v", tc.kind, out, err)
		}
		if len(got) != 2 || got["status"] != "deleted" || got["id"] != tc.id.String() {
			t.Errorf("%s delete output = %v", tc.kind, got)
		}
		if err := tc.run(ctx, c, []string{"get", "-id", tc.id.String()}); err == nil {
			t.Errorf("%s still found after delete", tc.kind)
		}
	}
}
