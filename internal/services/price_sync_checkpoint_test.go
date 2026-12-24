package services_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/repositories"
	"github.com/kadragon/portfolio-manager/internal/services"
)

// checkpointTickers are an overseas and a domestic held stock plus one benchmark
// of each market. No deposits exist here, so only the fixed checkpoints run.
var checkpointTickers = []string{"VYM", "005930", "SPY", "226490"}

func newCheckpointSync(t *testing.T, client *trackingClient) (*services.PriceSyncService, *repositories.StockPriceRepository) {
	t.Helper()
	priceRepo, stockRepo, groupRepo, depositRepo := newSyncRepos(t)
	ctx := context.Background()
	g, err := groupRepo.Create(ctx, "test", 0)
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	for _, ticker := range []string{"VYM", "005930"} {
		if _, err := stockRepo.Create(ctx, ticker, g.ID); err != nil {
			t.Fatalf("create stock %s: %v", ticker, err)
		}
	}
	return services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo), priceRepo
}

func hasClose(t *testing.T, repo *repositories.StockPriceRepository, ticker string, d datex.Date) bool {
	t.Helper()
	sp, err := repo.GetByTickerAndDate(context.Background(), ticker, d)
	if err != nil {
		t.Fatalf("get %s %s: %v", ticker, d.ISO(), err)
	}
	return sp != nil
}

// A checkpoint on a market holiday resolves to the last earlier close, stored
// under the day it traded on and never under the holiday (#227).
func TestCheckpointHolidayStoresPriorCloseUnderItsOwnDate(t *testing.T) {
	for label, holiday := range services.CheckpointDatesForTest() {
		t.Run(label, func(t *testing.T) {
			client := &trackingClient{histEmptyDates: map[string]bool{holiday.ISO(): true}}
			svc, repo := newCheckpointSync(t, client)
			mustSyncOnce(t, context.Background(), svc)

			prior := services.PrevBizDayForTest(holiday)
			for _, ticker := range checkpointTickers {
				if hasClose(t, repo, ticker, holiday) {
					t.Errorf("%s has a close stored under the holiday %s", ticker, holiday.ISO())
				}
				if !hasClose(t, repo, ticker, prior) {
					t.Errorf("%s has no close under %s, the last session before %s", ticker, prior.ISO(), holiday.ISO())
				}
			}
		})
	}
}

// An older cached close must not stand in for a checkpoint that may have traded,
// or a 1d change would silently span several sessions.
func TestCheckpointFetchesExactDateDespiteOlderCachedClose(t *testing.T) {
	target := services.CheckpointDatesForTest()["1d"]
	prior := services.PrevBizDayForTest(target)
	client := &trackingClient{}
	svc, repo := newCheckpointSync(t, client)
	ctx := context.Background()
	for _, ticker := range checkpointTickers {
		if _, err := repo.Save(ctx, ticker, prior, numeric.FromInt(40), "USD", "", sql.NullString{}); err != nil {
			t.Fatalf("seed %s: %v", ticker, err)
		}
	}
	mustSyncOnce(t, ctx, svc)

	for _, ticker := range checkpointTickers {
		if !hasClose(t, repo, ticker, target) {
			t.Errorf("%s: exact checkpoint %s was not fetched", ticker, target.ISO())
		}
	}
}

// A failed fetch is not evidence the market was shut (#175).
func TestCheckpointDoesNotWalkBackOnFetchError(t *testing.T) {
	target := services.CheckpointDatesForTest()["6m"]
	prior := services.PrevBizDayForTest(target)
	client := &trackingClient{histErrDates: map[string]bool{target.ISO(): true}}
	svc, _ := newCheckpointSync(t, client)
	mustSyncOnce(t, context.Background(), svc)

	for _, ticker := range checkpointTickers {
		if got := client.histKeyCountFor(ticker, prior); got != 0 {
			t.Errorf("%s walked back to %s after a fetch error", ticker, prior.ISO())
		}
	}
}

// A ticker with no close near the checkpoint (listed later, say) stops at the
// lookback window instead of walking back indefinitely.
func TestCheckpointWalkBackIsBounded(t *testing.T) {
	target := services.CheckpointDatesForTest()["1y"]
	empty := map[string]bool{}
	for i := 0; i < 40; i++ {
		empty[datex.FromTime(target.Time.AddDate(0, 0, -i)).ISO()] = true
	}
	client := &trackingClient{histEmptyDates: empty}
	svc, _ := newCheckpointSync(t, client)
	mustSyncOnce(t, context.Background(), svc)

	for _, ticker := range checkpointTickers {
		if got := client.histKeyCountFor(ticker, services.PrevBizDayForTest(target)); got != 1 {
			t.Errorf("%s: %d calls for the session before %s, want 1", ticker, got, target.ISO())
		}
		for i := 15; i < 45; i++ {
			d := datex.FromTime(target.Time.AddDate(0, 0, -i))
			if got := client.histKeyCountFor(ticker, d); got != 0 {
				t.Errorf("%s walked back to %s (%d days), past the lookback window", ticker, d.ISO(), i)
			}
		}
	}
}
