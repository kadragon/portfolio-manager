package services_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/db"
	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/repositories"
	"github.com/kadragon/portfolio-manager/internal/services"
)

// trackingClient records which tickers were fetched.
type trackingClient struct {
	lastExchange      string
	mu                sync.Mutex
	priceCalls        []string
	histCalls         []string
	histKeys          []string // "TICKER@YYYY-MM-DD", one per GetHistoricalClose call
	rangeCalls        []string
	quotesByTicker    map[string]services.PriceQuote
	quoteErrTickers   map[string]bool // tickers whose GetPrice always fails
	histPriceByTicker map[string]float64
	// histEmptyDates marks ISO dates with no close (a market holiday), so a
	// GetHistoricalClose for one returns 0 the way KIS does.
	histEmptyDates map[string]bool
	// histErrDates marks ISO dates whose fetch fails outright — a transport or
	// rate-limit failure, which is not evidence the market was shut.
	histErrDates  map[string]bool
	rangeByTicker map[string][]services.HistoricalPricePoint
	// rangeKeys records "TICKER@START..END", one per GetHistoricalRange call.
	rangeKeys []string
	// synthesizeRange makes GetHistoricalRange answer from the same holiday and
	// price maps GetHistoricalClose uses, so a batched fetch can be tested against
	// the same closures. Off by default: the backfill tests drive the fake from
	// rangeByTicker instead.
	synthesizeRange bool
}

// rangeKeysFor returns the "TICKER@START..END" spans requested for one ticker.
func (c *trackingClient) rangeKeysFor(ticker string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var keys []string
	for _, k := range c.rangeKeys {
		if strings.HasPrefix(k, ticker+"@") {
			keys = append(keys, k)
		}
	}
	return keys
}

// rangeCallCount counts GetHistoricalRange calls made for one ticker.
func (c *trackingClient) rangeCallCount(ticker string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, t := range c.rangeCalls {
		if t == ticker {
			n++
		}
	}
	return n
}

// histKeyCount counts GetHistoricalClose calls made for SPY on one date.
func (c *trackingClient) histKeyCount(date datex.Date) int {
	return c.histKeyCountFor("SPY", date)
}

// histKeyCountFor counts GetHistoricalClose calls made for one ticker and date.
func (c *trackingClient) histKeyCountFor(ticker string, date datex.Date) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	want := ticker + "@" + date.ISO()
	n := 0
	for _, k := range c.histKeys {
		if k == want {
			n++
		}
	}
	return n
}

func (c *trackingClient) GetPrice(ticker, exchange string) (services.PriceQuote, error) {
	c.mu.Lock()
	c.lastExchange = exchange
	defer c.mu.Unlock()
	c.priceCalls = append(c.priceCalls, ticker)
	if c.quoteErrTickers[ticker] {
		return services.PriceQuote{}, errors.New("simulated quote failure")
	}
	if q, ok := c.quotesByTicker[ticker]; ok {
		return q, nil
	}
	if slices.Contains(timingMatchedTickers, ticker) {
		return services.PriceQuote{Symbol: ticker, Currency: "KRW", Price: 100.0}, nil
	}
	return services.PriceQuote{Symbol: ticker, Currency: "USD", Price: 100.0}, nil
}

func (c *trackingClient) GetHistoricalClose(ticker string, date datex.Date, _ string) (float64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.histCalls = append(c.histCalls, ticker)
	c.histKeys = append(c.histKeys, ticker+"@"+date.ISO())
	if c.histErrDates[date.ISO()] {
		return 0, errors.New("simulated fetch failure")
	}
	if c.histEmptyDates[date.ISO()] {
		return 0, nil
	}
	if p, ok := c.histPriceByTicker[ticker]; ok {
		return p, nil
	}
	return 50.0, nil
}

func (c *trackingClient) GetHistoricalRange(ticker string, start, end datex.Date, _ string) ([]services.HistoricalPricePoint, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rangeCalls = append(c.rangeCalls, ticker)
	c.rangeKeys = append(c.rangeKeys, ticker+"@"+start.ISO()+".."+end.ISO())
	if !c.synthesizeRange {
		return c.rangeByTicker[ticker], nil
	}
	price := 50.0
	if p, ok := c.histPriceByTicker[ticker]; ok {
		price = p
	}
	var points []services.HistoricalPricePoint
	for d := start.Time; !d.After(end.Time); d = d.AddDate(0, 0, 1) {
		day := datex.FromTime(d)
		if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
			continue
		}
		if c.histEmptyDates[day.ISO()] {
			continue
		}
		points = append(points, services.HistoricalPricePoint{Date: day, Price: price})
	}
	return points, nil
}

func newSyncRepos(t *testing.T) (*repositories.StockPriceRepository, *repositories.StockRepository, *repositories.GroupRepository, *repositories.DepositRepository) {
	t.Helper()
	_, prices, stocks, groups, deposits := newSyncReposWithDB(t)
	return prices, stocks, groups, deposits
}

// newSyncReposWithDB also hands out the raw database, for tests that need a row
// saved at a particular moment: the repository always stamps the current time.
func newSyncReposWithDB(t *testing.T) (*sql.DB, *repositories.StockPriceRepository, *repositories.StockRepository, *repositories.GroupRepository, *repositories.DepositRepository) {
	t.Helper()
	// Nothing here talks to KIS, so the rate-limit pacing is pure wall clock.
	services.SetSyncCallDelayForTest(t, 0)
	sqlDB, q, err := db.OpenMemory()
	if err != nil {
		t.Fatalf("open memory: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return sqlDB,
		repositories.NewStockPriceRepository(q),
		repositories.NewStockRepository(q),
		repositories.NewGroupRepository(q),
		repositories.NewDepositRepository(q)
}

// mustSyncOnce runs one sync pass and fails the test when the pass reports an error.
func mustSyncOnce(t *testing.T, ctx context.Context, svc *services.PriceSyncService) services.SyncResult {
	t.Helper()
	result, err := svc.SyncOnce(ctx)
	if err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	return result
}

// mustCreateDeposit fails the test on a rejected insert. deposit_date carries a
// unique index, so a discarded error silently leaves the sync with fewer deposits
// than the test believes it set up — and the assertions then pass vacuously.
func mustCreateDeposit(t *testing.T, ctx context.Context, repo *repositories.DepositRepository, date datex.Date) {
	t.Helper()
	if _, err := repo.Create(ctx, numeric.FromInt(100), date, sql.NullString{}); err != nil {
		t.Fatalf("create deposit %s: %v", date.ISO(), err)
	}
}

func TestPriceSyncServiceSavesCurrentPrice(t *testing.T) {
	priceRepo, stockRepo, groupRepo, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	g, err := groupRepo.Create(ctx, "test", 0)
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	_, err = stockRepo.Create(ctx, "AAPL", g.ID)
	if err != nil {
		t.Fatalf("create stock: %v", err)
	}

	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"AAPL": {Symbol: "AAPL", Price: 200.0, Currency: "USD", Exchange: "NASD"},
		},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	sp, err := priceRepo.GetOnOrBeforeDate(ctx, "AAPL", datex.FromTime(ktime.NowKST()))
	if err != nil {
		t.Fatalf("get latest: %v", err)
	}
	if sp == nil {
		t.Fatal("want saved price, got nil")
	}
	if !sp.Price.IsPositive() {
		t.Errorf("want positive price, got %v", sp.Price)
	}
}

func TestPriceSyncServiceSyncsBenchmarksWithoutStockRows(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"SPY":    {Symbol: "SPY", Price: 500.0, Currency: "USD", Exchange: "AMEX"},
			"QQQ":    {Symbol: "QQQ", Price: 450.0, Currency: "USD", Exchange: "NASD"},
			"226490": {Symbol: "226490", Price: 30000.0, Currency: "KRW"},
		},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	for _, ticker := range []string{"SPY", "QQQ", "226490"} {
		sp, err := priceRepo.GetOnOrBeforeDate(ctx, ticker, datex.FromTime(ktime.NowKST()))
		if err != nil {
			t.Fatalf("get latest %s: %v", ticker, err)
		}
		if sp == nil {
			t.Fatalf("benchmark %s was not saved", ticker)
		}
	}
}

func TestPriceSyncServiceFetchesFirstDepositDateForBenchmarks(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	firstDepositDate := datex.New(2026, time.January, 15)
	mustCreateDeposit(t, ctx, depositRepo, firstDepositDate)

	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"SPY":    {Symbol: "SPY", Price: 500.0, Currency: "USD", Exchange: "AMEX"},
			"QQQ":    {Symbol: "QQQ", Price: 450.0, Currency: "USD", Exchange: "NASD"},
			"226490": {Symbol: "226490", Price: 30000.0, Currency: "KRW"},
		},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	for _, ticker := range []string{"SPY", "QQQ", "226490"} {
		sp, err := priceRepo.GetByTickerAndDate(ctx, ticker, firstDepositDate)
		if err != nil {
			t.Fatalf("get first deposit price %s: %v", ticker, err)
		}
		if sp == nil {
			t.Fatalf("first deposit date price for %s was not saved", ticker)
		}
	}
}

// The first-deposit date is a benchmark-only checkpoint (needed for the
// benchmark-vs-portfolio comparison); held stocks must not fetch it.
func TestPriceSyncServiceSkipsFirstDepositDateForHeldStocks(t *testing.T) {
	priceRepo, stockRepo, groupRepo, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	g, _ := groupRepo.Create(ctx, "test", 0)
	_, _ = stockRepo.Create(ctx, "VYM", g.ID) // held stock, not a benchmark

	firstDepositDate := datex.New(2026, time.January, 15)
	mustCreateDeposit(t, ctx, depositRepo, firstDepositDate)

	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"VYM":    {Symbol: "VYM", Price: 118.0, Currency: "USD", Exchange: "AMEX"},
			"SPY":    {Symbol: "SPY", Price: 500.0, Currency: "USD", Exchange: "AMEX"},
			"QQQ":    {Symbol: "QQQ", Price: 450.0, Currency: "USD", Exchange: "NASD"},
			"226490": {Symbol: "226490", Price: 30000.0, Currency: "KRW"},
		},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	// Precondition: a benchmark did fetch the first-deposit date (guards against a
	// wall-clock run where firstDepositDate collides with a base checkpoint).
	spy, err := priceRepo.GetByTickerAndDate(ctx, "SPY", firstDepositDate)
	if err != nil {
		t.Fatalf("get SPY first-deposit price: %v", err)
	}
	if spy == nil {
		t.Skip("first-deposit date coincides with a base checkpoint this run; test is inconclusive")
	}

	// The held stock must NOT have fetched the first-deposit-date price.
	vym, err := priceRepo.GetByTickerAndDate(ctx, "VYM", firstDepositDate)
	if err != nil {
		t.Fatalf("get VYM first-deposit price: %v", err)
	}
	if vym != nil {
		t.Errorf("held stock VYM fetched first-deposit-date price %v, want none (benchmark-only date)", vym.Price)
	}
}

// Timing-matched benchmarks price EVERY deposit at its own date, so price-sync
// must checkpoint all of them — not just the first.
func TestPriceSyncServiceHeldBenchmark(t *testing.T) {
	priceRepo, stocks, groups, deposits := newSyncRepos(t)
	ctx := context.Background()
	group, err := groups.Create(ctx, "test", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stocks.Create(ctx, "226490", group.ID); err != nil {
		t.Fatal(err)
	}
	first := datex.New(2024, time.March, 12)
	second := datex.New(2025, time.July, 8)
	mustCreateDeposit(t, ctx, deposits, first)
	mustCreateDeposit(t, ctx, deposits, second)
	client := &trackingClient{}
	mustSyncOnce(t, ctx, services.NewPriceSyncService(client, priceRepo, stocks, deposits))
	if !slices.Equal(client.priceCalls, []string{"226490", "SPY", "QQQ", "360750", "368590"}) {
		t.Fatalf("unexpected quote sequence: %v", client.priceCalls)
	}
	for _, d := range []datex.Date{first, second} {
		if got := client.histKeyCountFor("226490", d); got != 1 {
			t.Errorf("226490 on %s: got %d historical calls, want 1", d.ISO(), got)
		}
	}
}

func TestPriceSyncServiceFetchesEveryDepositDateForBenchmarks(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	depositDates := []datex.Date{
		datex.New(2024, time.March, 12),
		datex.New(2025, time.July, 8),
		datex.New(2026, time.January, 15),
	}
	for _, d := range depositDates {
		mustCreateDeposit(t, ctx, depositRepo, d)
	}

	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"SPY":    {Symbol: "SPY", Price: 500.0, Currency: "USD", Exchange: "AMEX"},
			"QQQ":    {Symbol: "QQQ", Price: 450.0, Currency: "USD", Exchange: "NASD"},
			"226490": {Symbol: "226490", Price: 30000.0, Currency: "KRW"},
		},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	// The timing-matched proxies are the ones that replay every deposit; the
	// dashboard-only benchmarks are covered by their own test below.
	for _, ticker := range []string{"226490", "360750", "368590"} {
		for _, d := range depositDates {
			sp, err := priceRepo.GetByTickerAndDate(ctx, ticker, d)
			if err != nil {
				t.Fatalf("get deposit-date price %s %s: %v", ticker, d.ISO(), err)
			}
			if sp == nil {
				t.Errorf("deposit-date price for %s on %s was not saved", ticker, d.ISO())
			}
		}
	}
}

// deposit_date carries a unique index, so two deposits never share a raw date.
// They collide only after prev-business-day adjustment: a Saturday and a Sunday
// deposit both resolve to the same Friday. That adjusted date is one checkpoint,
// so KIS must not be called twice for it.
func TestPriceSyncServiceFetchesAdjustedDuplicateDepositDateOnce(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	saturday := datex.New(2025, time.July, 5)
	sunday := datex.New(2025, time.July, 6)
	friday := datex.New(2025, time.July, 4) // what both adjust to

	for _, d := range []datex.Date{saturday, sunday} {
		mustCreateDeposit(t, ctx, depositRepo, d)
	}

	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"SPY": {Symbol: "SPY", Price: 500.0, Currency: "USD", Exchange: "AMEX"},
		},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	if got := client.histKeyCount(friday); got != 1 {
		t.Errorf("GetHistoricalClose for SPY on %s called %d times, want 1", friday.ISO(), got)
	}
	for _, d := range []datex.Date{saturday, sunday} {
		if got := client.histKeyCount(d); got != 0 {
			t.Errorf("fetched the unadjusted weekend date %s %d times, want 0", d.ISO(), got)
		}
	}
}

// Deposit dates are a benchmark-only checkpoint set; held stocks sync the base
// 1y/6m/1m/1d checkpoints only.
func TestPriceSyncServiceSkipsDepositDatesForHeldStocks(t *testing.T) {
	priceRepo, stockRepo, groupRepo, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	g, _ := groupRepo.Create(ctx, "test", 0)
	_, _ = stockRepo.Create(ctx, "VYM", g.ID) // held stock, not a benchmark

	depositDates := []datex.Date{
		datex.New(2024, time.March, 12),
		datex.New(2025, time.July, 8),
	}
	for _, d := range depositDates {
		mustCreateDeposit(t, ctx, depositRepo, d)
	}

	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"VYM": {Symbol: "VYM", Price: 118.0, Currency: "USD", Exchange: "AMEX"},
			"SPY": {Symbol: "SPY", Price: 500.0, Currency: "USD", Exchange: "AMEX"},
		},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	for _, d := range depositDates {
		// Precondition: the benchmark did take this checkpoint (guards against a
		// wall-clock run where a deposit date collides with a base checkpoint).
		spy, err := priceRepo.GetByTickerAndDate(ctx, "SPY", d)
		if err != nil {
			t.Fatalf("get SPY deposit-date price %s: %v", d.ISO(), err)
		}
		if spy == nil {
			continue
		}
		vym, err := priceRepo.GetByTickerAndDate(ctx, "VYM", d)
		if err != nil {
			t.Fatalf("get VYM deposit-date price %s: %v", d.ISO(), err)
		}
		if vym != nil {
			t.Errorf("held stock VYM fetched deposit-date price on %s (%v), want none", d.ISO(), vym.Price)
		}
	}
}

// prevBizDay only skips weekends, so a deposit on a market holiday lands on a day
// with no close. The sync walks back to the nearest earlier day that has one; the
// close is stored under that day, never mislabelled as the deposit date.
func TestPriceSyncServiceWalksBackFromHolidayDepositDate(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	// 2025-01-01 (Wed) is a holiday; 2024-12-31 (Tue) is the nearest open day.
	holiday := datex.New(2025, time.January, 1)
	fallback := datex.New(2024, time.December, 31)
	mustCreateDeposit(t, ctx, depositRepo, holiday)

	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"SPY": {Symbol: "SPY", Price: 500.0, Currency: "USD", Exchange: "AMEX"},
		},
		histEmptyDates: map[string]bool{holiday.ISO(): true},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	if sp, err := priceRepo.GetByTickerAndDate(ctx, "SPY", holiday); err != nil {
		t.Fatalf("get SPY holiday price: %v", err)
	} else if sp != nil {
		t.Errorf("holiday %s saved price %v, want none (no close exists that day)", holiday.ISO(), sp.Price)
	}

	sp, err := priceRepo.GetByTickerAndDate(ctx, "SPY", fallback)
	if err != nil {
		t.Fatalf("get SPY fallback price: %v", err)
	}
	if sp == nil {
		t.Fatalf("fallback date %s has no price; the walk-back did not run", fallback.ISO())
	}
}

// The walk-back is bounded by a window, not an attempt count: a date with no
// close anywhere in it leaves no row rather than reaching back arbitrarily far.
func TestPriceSyncServiceBoundsHolidayWalkBack(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	depositDate := datex.New(2025, time.July, 8)
	mustCreateDeposit(t, ctx, depositRepo, depositDate)

	// Every day in and well beyond the walk-back window is empty.
	empty := map[string]bool{}
	for i := 0; i < 90; i++ {
		empty[datex.FromTime(depositDate.Time.AddDate(0, 0, -i)).ISO()] = true
	}
	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"SPY": {Symbol: "SPY", Price: 500.0, Currency: "USD", Exchange: "AMEX"},
		},
		histEmptyDates: empty,
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	for i := 0; i < 90; i++ {
		d := datex.FromTime(depositDate.Time.AddDate(0, 0, -i))
		if sp, err := priceRepo.GetByTickerAndDate(ctx, "SPY", d); err == nil && sp != nil {
			t.Fatalf("saved a price for %s despite no close being available", d.ISO())
		}
	}
	// The window is 14 days back from the deposit date; nothing older is touched.
	for i := 15; i < 90; i++ {
		d := datex.FromTime(depositDate.Time.AddDate(0, 0, -i))
		if got := client.histKeyCount(d); got != 0 {
			t.Errorf("walked back to %s (%d days), past the lookback window", d.ISO(), i)
		}
	}
}

// Korean closures cluster: KRX was shut 2025-10-03 (개천절) through 2025-10-09
// (한글날), five sessions. A deposit at the end of that run must still resolve, or
// every KRW benchmark proxy reports nil.
func TestPriceSyncServiceWalksBackOverHolidayCluster(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	depositDate := datex.New(2025, time.October, 9) // Thu, 한글날
	lastOpen := datex.New(2025, time.October, 2)    // Thu, the session before the run
	mustCreateDeposit(t, ctx, depositRepo, depositDate)

	empty := map[string]bool{}
	for _, d := range []datex.Date{
		datex.New(2025, time.October, 9),
		datex.New(2025, time.October, 8),
		datex.New(2025, time.October, 7),
		datex.New(2025, time.October, 6),
		datex.New(2025, time.October, 3),
	} {
		empty[d.ISO()] = true
	}
	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"360750": {Symbol: "360750", Price: 20000.0, Currency: "KRW"},
		},
		histEmptyDates: empty,
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	sp, err := priceRepo.GetByTickerAndDate(ctx, "360750", lastOpen)
	if err != nil {
		t.Fatalf("get 360750 price on %s: %v", lastOpen.ISO(), err)
	}
	if sp == nil {
		t.Fatalf("deposit on %s did not resolve back to %s; the cluster exhausted the walk-back",
			depositDate.ISO(), lastOpen.ISO())
	}
}

// A holiday deposit date never gets a row of its own, and only asking tells it
// from a session whose close is still missing. So each sync asks for that one date
// again, and the walk-back then stops at the cached close without a call.
func TestPriceSyncServiceAsksForHolidayDepositDateOncePerSync(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	holiday := datex.New(2025, time.January, 1)
	prior := datex.New(2024, time.December, 31)
	mustCreateDeposit(t, ctx, depositRepo, holiday)

	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"SPY": {Symbol: "SPY", Price: 500.0, Currency: "USD", Exchange: "AMEX"},
		},
		histEmptyDates: map[string]bool{holiday.ISO(): true},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	for pass := 1; pass <= 2; pass++ {
		if got := mustSyncOnce(t, ctx, svc).UnpricedBenchmarkDates; got != 0 {
			t.Errorf("sync %d: UnpricedBenchmarkDates = %d, want 0", pass, got)
		}
		if got := client.histKeyCount(holiday); got != pass {
			t.Errorf("sync %d: %d calls so far for the holiday, want %d", pass, got, pass)
		}
		if got := client.histKeyCount(prior); got != 1 {
			t.Errorf("sync %d: %d calls so far for %s, want 1", pass, got, prior.ISO())
		}
		for i := 2; i <= 14; i++ {
			d := datex.FromTime(holiday.Time.AddDate(0, 0, -i))
			if got := client.histKeyCount(d); got != 0 {
				t.Errorf("sync %d: %d calls for %s, want 0", pass, got, d.ISO())
			}
		}
	}
}

// An older close inside the lookback window must not hide a session that was never
// fetched (#235): price-sync runs on demand, so such gaps are ordinary.
func TestPriceSyncServiceFetchesDepositCloseDespiteOlderCachedClose(t *testing.T) {
	sqlDB, repo, stocks, _, deposits := newSyncReposWithDB(t)
	ctx := context.Background()
	deposit := datex.New(2025, time.July, 9)
	older := datex.New(2025, time.July, 8)
	mustCreateDeposit(t, ctx, deposits, deposit)
	tickers := []string{"SPY", "226490"}
	for _, ticker := range tickers {
		seedQuote(t, sqlDB, repo, ticker, older)
	}
	confirmHistoricalRows(t, sqlDB)

	client := &trackingClient{}
	mustSyncOnce(t, ctx, services.NewPriceSyncService(client, repo, stocks, deposits))

	for _, ticker := range tickers {
		wantPrice(t, repo, ticker, deposit, 50)
		wantPrice(t, repo, ticker, older, quotePrice)
	}
}

// The same gap on the batched path: the dates stay in the range request instead of
// being dropped as covered.
func TestDepositPrefetchIgnoresOlderCachedCloses(t *testing.T) {
	sqlDB, repo, stocks, _, deposits := newSyncReposWithDB(t)
	ctx := context.Background()
	for _, d := range clusteredDepositDates() {
		mustCreateDeposit(t, ctx, deposits, d)
		for _, ticker := range timingMatchedTickers {
			seedQuote(t, sqlDB, repo, ticker, services.PrevBizDayForTest(d))
		}
	}
	confirmHistoricalRows(t, sqlDB)

	client := newClusteredDepositClient()
	mustSyncOnce(t, ctx, services.NewPriceSyncService(client, repo, stocks, deposits))

	for _, ticker := range timingMatchedTickers {
		if got := client.rangeCallCount(ticker); got != 2 {
			t.Errorf("%s: %d range calls, want 2 (one per window)", ticker, got)
		}
		for _, d := range clusteredDepositDates() {
			if got := client.histKeyCountFor(ticker, d); got != 0 {
				t.Errorf("%s: %d single-date calls for %s, want 0", ticker, got, d.ISO())
			}
			wantPrice(t, repo, ticker, d, 50)
		}
	}
}

// A failed call is not evidence the market was shut. Walking back on it would
// multiply calls against an API already failing.
func TestPriceSyncServiceDoesNotWalkBackOnFetchError(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	depositDate := datex.New(2025, time.July, 8)
	mustCreateDeposit(t, ctx, depositRepo, depositDate)

	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"SPY": {Symbol: "SPY", Price: 500.0, Currency: "USD", Exchange: "AMEX"},
		},
		histErrDates: map[string]bool{depositDate.ISO(): true},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	for i := 1; i <= 14; i++ {
		d := datex.FromTime(depositDate.Time.AddDate(0, 0, -i))
		if got := client.histKeyCount(d); got != 0 {
			t.Errorf("walked back to %s after a fetch error, want no walk-back", d.ISO())
		}
	}
}

// Only the timing-matched proxies replay every deposit. The dashboard-only
// benchmarks are measured from the first deposit alone, so fetching the rest for
// them would be pure cost against a rate-limited API.
func TestPriceSyncServiceFetchesOnlyFirstDepositForDashboardBenchmarks(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	first := datex.New(2024, time.March, 12)
	later := datex.New(2025, time.July, 8)
	for _, d := range []datex.Date{first, later} {
		mustCreateDeposit(t, ctx, depositRepo, d)
	}

	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"SPY":    {Symbol: "SPY", Price: 500.0, Currency: "USD", Exchange: "AMEX"},
			"360750": {Symbol: "360750", Price: 20000.0, Currency: "KRW"},
		},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	// SPY is dashboard-only: first deposit yes, later deposit no.
	if sp, _ := priceRepo.GetByTickerAndDate(ctx, "SPY", first); sp == nil {
		t.Errorf("SPY missing the first-deposit checkpoint %s", first.ISO())
	}
	if sp, _ := priceRepo.GetByTickerAndDate(ctx, "SPY", later); sp != nil {
		t.Errorf("SPY fetched the later deposit date %s; dashboard-only benchmarks need only the first", later.ISO())
	}
	// 360750 is a timing-matched proxy: both dates.
	for _, d := range []datex.Date{first, later} {
		if sp, _ := priceRepo.GetByTickerAndDate(ctx, "360750", d); sp == nil {
			t.Errorf("timing-matched proxy 360750 missing checkpoint %s", d.ISO())
		}
	}
}

func TestPriceSyncServiceSkipsHistoricalWhenPresent(t *testing.T) {
	sqlDB, priceRepo, stockRepo, groupRepo, depositRepo := newSyncReposWithDB(t)
	ctx := context.Background()

	g, _ := groupRepo.Create(ctx, "test", 0)
	_, _ = stockRepo.Create(ctx, "VYM", g.ID)

	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"VYM": {Symbol: "VYM", Price: 160.0, Currency: "USD"},
		},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)

	// First sync: fills current price + all 4 historical periods.
	mustSyncOnce(t, ctx, svc)
	client.mu.Lock()
	firstHistCalls := len(client.histCalls)
	client.mu.Unlock()
	confirmHistoricalRows(t, sqlDB)

	// Second sync: all historical dates now in DB → zero new hist calls.
	client.mu.Lock()
	client.histCalls = nil
	client.mu.Unlock()
	mustSyncOnce(t, ctx, svc)

	client.mu.Lock()
	secondHistCalls := len(client.histCalls)
	client.mu.Unlock()

	if firstHistCalls == 0 {
		t.Error("want hist calls on first sync, got 0")
	}
	if secondHistCalls != 0 {
		t.Errorf("want 0 hist calls on second sync (all cached), got %d", secondHistCalls)
	}
}

func TestPriceSyncServiceSkipsZeroPrice(t *testing.T) {
	priceRepo, stockRepo, groupRepo, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	g, _ := groupRepo.Create(ctx, "test", 0)
	_, _ = stockRepo.Create(ctx, "ZERO", g.ID)

	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"ZERO": {Symbol: "ZERO", Price: 0, Currency: "USD"},
		},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	sp, _ := priceRepo.GetOnOrBeforeDate(ctx, "ZERO", datex.FromTime(ktime.NowKST()))
	if sp != nil {
		t.Errorf("want no saved price for zero-price ticker, got %v", sp.Price)
	}
}

// flakyClient fails the first GetPrice call for each ticker, then returns a real quote.
type flakyClient struct {
	mu       sync.Mutex
	failed   map[string]bool
	callsFor map[string]int
	quote    services.PriceQuote
}

func (c *flakyClient) GetPrice(ticker, _ string) (services.PriceQuote, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failed == nil {
		c.failed = map[string]bool{}
		c.callsFor = map[string]int{}
	}
	c.callsFor[ticker]++
	if !c.failed[ticker] {
		c.failed[ticker] = true
		return services.PriceQuote{}, sql.ErrNoRows
	}
	return c.quote, nil
}

func (c *flakyClient) GetHistoricalClose(_ string, _ datex.Date, _ string) (float64, error) {
	return 50.0, nil
}

func (c *flakyClient) GetHistoricalRange(_ string, _, _ datex.Date, _ string) ([]services.HistoricalPricePoint, error) {
	return nil, nil
}

func TestPriceSyncServiceRetriesTransientFailure(t *testing.T) {
	priceRepo, stockRepo, groupRepo, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	g, _ := groupRepo.Create(ctx, "test", 0)
	_, _ = stockRepo.Create(ctx, "VYM", g.ID)

	client := &flakyClient{quote: services.PriceQuote{Symbol: "VYM", Price: 118.5, Currency: "USD", Exchange: "AMEX"}}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	client.mu.Lock()
	vymCalls := client.callsFor["VYM"]
	client.mu.Unlock()
	if vymCalls != 2 {
		t.Errorf("GetPrice(VYM) calls = %d, want 2 (initial failure + one retry)", vymCalls)
	}
	sp, err := priceRepo.GetOnOrBeforeDate(ctx, "VYM", datex.FromTime(ktime.NowKST()))
	if err != nil {
		t.Fatalf("get latest: %v", err)
	}
	if sp == nil || !sp.Price.IsPositive() {
		t.Fatalf("want saved price after retry, got %v", sp)
	}
}

func TestPriceSyncServiceEmptyStockListStillSyncsBenchmarks(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	client := &trackingClient{}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	client.mu.Lock()
	called := make(map[string]bool, len(client.priceCalls))
	for _, ticker := range client.priceCalls {
		called[ticker] = true
	}
	calls := len(client.priceCalls)
	client.mu.Unlock()
	// Both benchmark sets must be synced, not just the lump-sum one: a
	// timing-matched proxy with no cached price reports a nil return on an
	// otherwise healthy DB, and its current price would never refresh.
	for _, ticker := range []string{"SPY", "QQQ", "226490", "360750", "368590"} {
		if !called[ticker] {
			t.Errorf("benchmark %s not synced with empty stock list (calls: %v)", ticker, client.priceCalls)
		}
	}
	if calls != 5 {
		t.Errorf("want 5 benchmark calls with empty stock list, got %d", calls)
	}
}

func TestPriceSyncServiceBackfillRangeSavesEveryPoint(t *testing.T) {
	priceRepo, stockRepo, groupRepo, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	g, _ := groupRepo.Create(ctx, "test", 0)
	_, _ = stockRepo.Create(ctx, "005930", g.ID)

	start := datex.New(2026, 6, 1)
	end := datex.New(2026, 6, 3)
	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"005930": {Symbol: "005930", Currency: "KRW", Price: 70000},
		},
		rangeByTicker: map[string][]services.HistoricalPricePoint{
			"005930": {
				{Date: datex.New(2026, 6, 1), Price: 69000},
				{Date: datex.New(2026, 6, 2), Price: 69500},
				{Date: datex.New(2026, 6, 3), Price: 70000},
			},
		},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)

	result, err := svc.BackfillRange(ctx, "005930", start, end)
	if err != nil {
		t.Fatalf("BackfillRange: %v", err)
	}
	if result.Saved != 3 {
		t.Errorf("Saved = %d, want 3", result.Saved)
	}

	for _, d := range []datex.Date{start, datex.New(2026, 6, 2), end} {
		sp, err := priceRepo.GetByTickerAndDate(ctx, "005930", d)
		if err != nil || sp == nil {
			t.Fatalf("expected saved price for %s, got %v (err %v)", d.ISO(), sp, err)
		}
	}
}

func TestPriceSyncServiceBackfillRangeSkipsAlreadyCached(t *testing.T) {
	priceRepo, stockRepo, groupRepo, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	g, _ := groupRepo.Create(ctx, "test", 0)
	_, _ = stockRepo.Create(ctx, "005930", g.ID)

	day := datex.New(2026, 6, 1)
	price, _ := numeric.FromString("69000")
	if _, err := priceRepo.Save(ctx, "005930", day, price, "KRW", "Samsung", sql.NullString{}); err != nil {
		t.Fatalf("seed price: %v", err)
	}

	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"005930": {Symbol: "005930", Currency: "KRW", Price: 70000},
		},
		rangeByTicker: map[string][]services.HistoricalPricePoint{
			"005930": {{Date: day, Price: 69000}},
		},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)

	result, err := svc.BackfillRange(ctx, "005930", day, day)
	if err != nil {
		t.Fatalf("BackfillRange: %v", err)
	}
	if result.Saved != 0 || result.Skipped != 1 {
		t.Errorf("Saved/Skipped = %d/%d, want 0/1", result.Saved, result.Skipped)
	}
}

func TestPriceSyncServiceBackfillRangeRejectsInvertedRange(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	client := &trackingClient{}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)

	_, err := svc.BackfillRange(ctx, "005930", datex.New(2026, 6, 3), datex.New(2026, 6, 1))
	if err == nil {
		t.Fatal("want error for end before start")
	}
}

func TestPriceSyncServiceBackfillRangeChunksLongSpans(t *testing.T) {
	priceRepo, stockRepo, groupRepo, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	g, _ := groupRepo.Create(ctx, "test", 0)
	_, _ = stockRepo.Create(ctx, "005930", g.ID)

	start := datex.New(2026, 1, 1)
	end := datex.New(2026, 6, 1) // > 90 days, forces a second window
	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"005930": {Symbol: "005930", Currency: "KRW", Price: 70000},
		},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)

	if _, err := svc.BackfillRange(ctx, "005930", start, end); err != nil {
		t.Fatalf("BackfillRange: %v", err)
	}

	client.mu.Lock()
	rangeCalls := len(client.rangeCalls)
	client.mu.Unlock()
	if rangeCalls < 2 {
		t.Errorf("rangeCalls = %d, want >= 2 for a >90-day span", rangeCalls)
	}
}

// A deposit date left unpriced blanks the whole timing-matched comparison, so
// SyncOnce reports the count rather than letting price-sync claim plain success.
func TestPriceSyncServiceReportsUnpricedBenchmarkDates(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	depositDate := datex.New(2025, time.July, 8)
	mustCreateDeposit(t, ctx, depositRepo, depositDate)

	// Nothing in the walk-back window has a close.
	empty := map[string]bool{}
	for i := 0; i < 40; i++ {
		empty[datex.FromTime(depositDate.Time.AddDate(0, 0, -i)).ISO()] = true
	}
	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"SPY": {Symbol: "SPY", Price: 500.0, Currency: "USD", Exchange: "AMEX"},
		},
		histEmptyDates: empty,
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)

	if got := mustSyncOnce(t, ctx, svc).UnpricedBenchmarkDates; got == 0 {
		t.Error("UnpricedBenchmarkDates = 0 with no close available, want a non-zero count")
	}
}

// Without the stock or deposit list the pass does not know what to refresh, so it
// must fail before spending any KIS call instead of reading as a complete run (#241).
func TestPriceSyncServiceReturnsErrorWhenListingFails(t *testing.T) {
	tests := []struct {
		name    string
		breakDB func(*sql.DB) error
		want    string
	}{
		{"stocks", func(d *sql.DB) error { return d.Close() }, "list stocks"},
		{"deposits", func(d *sql.DB) error {
			_, err := d.Exec("DROP TABLE deposits")
			return err
		}, "list deposits"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sqlDB, priceRepo, stockRepo, _, depositRepo := newSyncReposWithDB(t)
			if err := tt.breakDB(sqlDB); err != nil {
				t.Fatalf("break database: %v", err)
			}
			client := &trackingClient{}
			svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)

			_, err := svc.SyncOnce(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("SyncOnce error = %v, want one naming %q", err, tt.want)
			}
			if len(client.priceCalls) != 0 {
				t.Errorf("priceCalls = %v, want none", client.priceCalls)
			}
		})
	}
}

// An interrupted pass left tickers unrefreshed, so it is not a complete run either,
// even when the interruption hits the last ticker and no further loop check runs.
func TestPriceSyncServiceReturnsErrorWhenInterrupted(t *testing.T) {
	tickers := []string{"SPY", "QQQ", "226490", "360750", "368590"} // sync order without stocks
	for _, cancelAt := range []string{tickers[0], tickers[len(tickers)-1]} {
		t.Run(cancelAt, func(t *testing.T) {
			priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			client := &trackingClient{quoteErrTickers: map[string]bool{cancelAt: true}}
			svc := services.NewPriceSyncService(cancelingClient{client, cancelAt, cancel}, priceRepo, stockRepo, depositRepo)

			if _, err := svc.SyncOnce(ctx); !errors.Is(err, context.Canceled) {
				t.Errorf("SyncOnce error = %v, want context.Canceled", err)
			}
			if got := client.priceCalls[len(client.priceCalls)-1]; got != cancelAt {
				t.Errorf("last quote = %s, want %s", got, cancelAt)
			}
		})
	}
}

// cancelingClient ends the caller's context during the quote for cancelAt.
type cancelingClient struct {
	*trackingClient
	cancelAt string
	cancel   context.CancelFunc
}

func (c cancelingClient) GetPrice(ticker, exchange string) (services.PriceQuote, error) {
	if ticker == c.cancelAt {
		c.cancel()
	}
	return c.trackingClient.GetPrice(ticker, exchange)
}

// A clean run reports nothing outstanding.
func TestPriceSyncServiceReportsNoUnpricedDatesOnCleanRun(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	mustCreateDeposit(t, ctx, depositRepo, datex.New(2025, time.July, 8))

	client := &trackingClient{
		quotesByTicker: map[string]services.PriceQuote{
			"SPY": {Symbol: "SPY", Price: 500.0, Currency: "USD", Exchange: "AMEX"},
		},
	}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)

	if got := mustSyncOnce(t, ctx, svc).UnpricedBenchmarkDates; got != 0 {
		t.Errorf("UnpricedBenchmarkDates = %d on a clean run, want 0", got)
	}
}

// A benchmark whose quote never arrives has its deposit dates skipped with it, so
// the uncached ones still have to be reported.
func TestPriceSyncServiceCountsDepositDatesWhenQuoteFails(t *testing.T) {
	const ticker = "226490" // timing-matched, so it replays every deposit
	tests := []struct {
		name   string
		client *trackingClient
	}{
		{"quote error", &trackingClient{quoteErrTickers: map[string]bool{ticker: true}}},
		{"zero quote", &trackingClient{quotesByTicker: map[string]services.PriceQuote{
			ticker: {Symbol: ticker, Currency: "KRW"},
		}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
			ctx := context.Background()
			mustCreateDeposit(t, ctx, depositRepo, datex.New(2025, time.July, 8))
			mustCreateDeposit(t, ctx, depositRepo, datex.New(2025, time.August, 12))
			svc := services.NewPriceSyncService(tt.client, priceRepo, stockRepo, depositRepo)

			if got := mustSyncOnce(t, ctx, svc).UnpricedBenchmarkDates; got != 2 {
				t.Errorf("UnpricedBenchmarkDates = %d, want 2", got)
			}
		})
	}
}

// Losing the quote costs nothing for a date whose close is already on record.
func TestPriceSyncServiceSkipsConfirmedDepositDatesWhenQuoteFails(t *testing.T) {
	const ticker = "226490"
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	mustCreateDeposit(t, ctx, depositRepo, datex.New(2025, time.July, 8))
	client := &trackingClient{}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	if got := mustSyncOnce(t, ctx, svc).UnpricedBenchmarkDates; got != 0 {
		t.Fatalf("UnpricedBenchmarkDates = %d on the priming run, want 0", got)
	}

	mustCreateDeposit(t, ctx, depositRepo, datex.New(2025, time.August, 12))
	client.quoteErrTickers = map[string]bool{ticker: true}
	if got := mustSyncOnce(t, ctx, svc).UnpricedBenchmarkDates; got != 1 {
		t.Errorf("UnpricedBenchmarkDates = %d, want 1 (only the uncached date)", got)
	}
}

// An ordinary stock has no deposit dates to price, so its failed quote is not a
// benchmark gap.
func TestPriceSyncServiceIgnoresFailedStockQuoteInUnpricedCount(t *testing.T) {
	priceRepo, stockRepo, groupRepo, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	g, err := groupRepo.Create(ctx, "test", 0)
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	if _, err := stockRepo.Create(ctx, "AAPL", g.ID); err != nil {
		t.Fatalf("create stock: %v", err)
	}
	mustCreateDeposit(t, ctx, depositRepo, datex.New(2025, time.July, 8))
	client := &trackingClient{quoteErrTickers: map[string]bool{"AAPL": true}}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)

	if got := mustSyncOnce(t, ctx, svc).UnpricedBenchmarkDates; got != 0 {
		t.Errorf("UnpricedBenchmarkDates = %d, want 0", got)
	}
}

// timingMatchedTickers are the benchmarks that replay every deposit date, so they
// are the ones the batched prefetch is meant to spare from per-date calls.
var timingMatchedTickers = []string{"226490", "360750", "368590"}

// clusteredDepositDates are six monthly deposits that fall into exactly two
// 90-day windows: 2024-01-15 opens one that reaches 2024-04-14, 2024-05-15 opens
// the next.
func clusteredDepositDates() []datex.Date {
	return []datex.Date{
		datex.New(2024, time.January, 15),
		datex.New(2024, time.February, 15),
		datex.New(2024, time.March, 15),
		datex.New(2024, time.May, 15),
		datex.New(2024, time.June, 17),
		datex.New(2024, time.July, 15),
	}
}

func newClusteredDepositClient() *trackingClient {
	return &trackingClient{
		synthesizeRange: true,
		quotesByTicker: map[string]services.PriceQuote{
			"SPY":    {Symbol: "SPY", Price: 500.0, Currency: "USD", Exchange: "AMEX"},
			"QQQ":    {Symbol: "QQQ", Price: 450.0, Currency: "USD", Exchange: "NASD"},
			"226490": {Symbol: "226490", Price: 30000.0, Currency: "KRW"},
			"360750": {Symbol: "360750", Price: 20000.0, Currency: "KRW"},
			"368590": {Symbol: "368590", Price: 15000.0, Currency: "KRW"},
		},
	}
}

// Deposit dates clustered inside a 90-day window are what makes a long history
// slow: one GetHistoricalClose each, every one paying syncCallDelay. A single
// GetHistoricalRange covers the whole cluster.
func TestPriceSyncServiceBatchesClusteredDepositDates(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	depositDates := clusteredDepositDates()
	for _, d := range depositDates {
		mustCreateDeposit(t, ctx, depositRepo, d)
	}

	client := newClusteredDepositClient()
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	for _, ticker := range timingMatchedTickers {
		if got := client.rangeCallCount(ticker); got != 2 {
			t.Errorf("GetHistoricalRange for %s called %d times, want 2 (one per window)", ticker, got)
		}
		for _, d := range depositDates {
			if got := client.histKeyCountFor(ticker, d); got != 0 {
				t.Errorf("GetHistoricalClose for %s on %s called %d times, want 0 (batched)", ticker, d.ISO(), got)
			}
			sp, err := priceRepo.GetByTickerAndDate(ctx, ticker, d)
			if err != nil {
				t.Fatalf("get deposit-date price %s %s: %v", ticker, d.ISO(), err)
			}
			if sp == nil {
				t.Errorf("deposit-date price for %s on %s was not saved", ticker, d.ISO())
			}
		}
	}
}

// The batched span reaches back benchmarkDepositLookback before the first missing
// date, so a deposit that landed in a market closure has the preceding sessions in
// the same response: the date itself is asked once, and the walk-back needs no call.
func TestPriceSyncServiceBatchCoversHolidayDepositDate(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	depositDates := clusteredDepositDates()
	for _, d := range depositDates {
		mustCreateDeposit(t, ctx, depositRepo, d)
	}
	holiday := datex.New(2024, time.February, 15)
	prior := datex.New(2024, time.February, 14)

	client := newClusteredDepositClient()
	client.histEmptyDates = map[string]bool{holiday.ISO(): true}
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	for _, ticker := range timingMatchedTickers {
		if got := client.histKeyCountFor(ticker, holiday); got != 1 {
			t.Errorf("GetHistoricalClose for %s on holiday %s called %d times, want 1", ticker, holiday.ISO(), got)
		}
		if got := client.histKeyCountFor(ticker, prior); got != 0 {
			t.Errorf("GetHistoricalClose for %s on %s called %d times, want 0 (batched)", ticker, prior.ISO(), got)
		}
		sp, err := priceRepo.GetOnOrBeforeDate(ctx, ticker, holiday)
		if err != nil {
			t.Fatalf("get on-or-before %s %s: %v", ticker, holiday.ISO(), err)
		}
		if sp == nil || !sp.Price.IsPositive() {
			t.Errorf("holiday deposit date %s for %s left unpriced", holiday.ISO(), ticker)
		}
	}
}

// A second pass over unchanged data must not re-request the ranges: every deposit
// date has its own close on record, so no window has two missing dates left to batch.
func TestPriceSyncServiceDoesNotRefetchBatchedDepositRanges(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	for _, d := range clusteredDepositDates() {
		mustCreateDeposit(t, ctx, depositRepo, d)
	}

	client := newClusteredDepositClient()
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)
	before := len(client.rangeCalls)
	mustSyncOnce(t, ctx, svc)

	if got := len(client.rangeCalls) - before; got != 0 {
		t.Errorf("second sync issued %d GetHistoricalRange calls, want 0", got)
	}
}

// Scattered deposits are the case the windowing rule exists to reject: a range
// call covering dates months apart would fetch a year of daily closes to reach a
// handful of them, so each stays on the single-date path.
func TestPriceSyncServiceDoesNotBatchScatteredDepositDates(t *testing.T) {
	priceRepo, stockRepo, groupRepo, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	g, err := groupRepo.Create(ctx, "test", 0)
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	if _, err := stockRepo.Create(ctx, "VYM", g.ID); err != nil {
		t.Fatalf("create stock: %v", err)
	}

	depositDates := []datex.Date{
		datex.New(2024, time.March, 12),
		datex.New(2025, time.July, 8),
		datex.New(2026, time.January, 15),
	}
	for _, d := range depositDates {
		mustCreateDeposit(t, ctx, depositRepo, d)
	}

	client := newClusteredDepositClient()
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	for _, ticker := range append(timingMatchedTickers, "VYM") {
		if got := client.rangeCallCount(ticker); got != 0 {
			t.Errorf("GetHistoricalRange for %s called %d times, want 0", ticker, got)
		}
	}
	for _, ticker := range timingMatchedTickers {
		for _, d := range depositDates {
			if got := client.histKeyCountFor(ticker, d); got != 1 {
				t.Errorf("GetHistoricalClose for %s on %s called %d times, want 1", ticker, d.ISO(), got)
			}
		}
	}
}

// Deposit dates are a benchmark-only checkpoint set, so the batching must not
// start pulling ranges for held stocks either.
func TestPriceSyncServiceDoesNotBatchDepositRangesForHeldStocks(t *testing.T) {
	priceRepo, stockRepo, groupRepo, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	g, err := groupRepo.Create(ctx, "test", 0)
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	if _, err := stockRepo.Create(ctx, "VYM", g.ID); err != nil {
		t.Fatalf("create stock: %v", err)
	}
	for _, d := range clusteredDepositDates() {
		mustCreateDeposit(t, ctx, depositRepo, d)
	}

	client := newClusteredDepositClient()
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	if got := client.rangeCallCount("VYM"); got != 0 {
		t.Errorf("GetHistoricalRange for held stock VYM called %d times, want 0", got)
	}
	// SPY and QQQ are dashboard-only proxies: one deposit date each, never a cluster.
	for _, ticker := range []string{"SPY", "QQQ"} {
		if got := client.rangeCallCount(ticker); got != 0 {
			t.Errorf("GetHistoricalRange for dashboard-only %s called %d times, want 0", ticker, got)
		}
	}
}

// The request reaches benchmarkDepositLookback (14d) before the first missing
// date, and depositPrefetchWindows only clusters dates within
// backfillWindowDays - 14 of each other. Their sum is the row-cap budget
// backfillWindowDays stands for, so no span may exceed it — a truncated response
// would silently drop the earliest rows.
func TestPriceSyncServiceBatchedDepositRangeStaysWithinRowBudget(t *testing.T) {
	priceRepo, stockRepo, _, depositRepo := newSyncRepos(t)
	ctx := context.Background()

	for _, d := range clusteredDepositDates() {
		mustCreateDeposit(t, ctx, depositRepo, d)
	}

	client := newClusteredDepositClient()
	svc := services.NewPriceSyncService(client, priceRepo, stockRepo, depositRepo)
	mustSyncOnce(t, ctx, svc)

	const maxSpanDays = 90
	keys := client.rangeKeysFor("226490")
	if len(keys) == 0 {
		t.Fatal("no GetHistoricalRange call recorded for 226490")
	}
	for _, k := range keys {
		span := strings.TrimPrefix(k, "226490@")
		bounds := strings.Split(span, "..")
		if len(bounds) != 2 {
			t.Fatalf("malformed range key %q", k)
		}
		start, err := datex.ParseDate(bounds[0])
		if err != nil {
			t.Fatalf("parse range start %q: %v", bounds[0], err)
		}
		end, err := datex.ParseDate(bounds[1])
		if err != nil {
			t.Fatalf("parse range end %q: %v", bounds[1], err)
		}
		days := int(end.Time.Sub(start.Time).Hours() / 24)
		if days > maxSpanDays {
			t.Errorf("range %s spans %d days, want at most %d", span, days, maxSpanDays)
		}
	}
}

// A current price that was fetched but not saved is lost, so the pass has to say so
// rather than leave it to a log line (#245).
func TestPriceSyncServiceCountsUnsavedCurrentPrices(t *testing.T) {
	sqlDB, repo, stocks, _, deposits := newSyncReposWithDB(t)
	svc := services.NewPriceSyncService(&trackingClient{}, repo, stocks, deposits)
	ctx := context.Background()

	if got := mustSyncOnce(t, ctx, svc).UnsavedPrices; got != 0 {
		t.Fatalf("UnsavedPrices = %d on a clean run, want 0", got)
	}
	if _, err := sqlDB.ExecContext(ctx, `CREATE TRIGGER reject_spy BEFORE INSERT ON stock_prices
		WHEN NEW.ticker = 'SPY' BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if got := mustSyncOnce(t, ctx, svc).UnsavedPrices; got != 1 {
		t.Errorf("UnsavedPrices = %d, want 1", got)
	}
}

func TestBackfillRangeSharedTicker(t *testing.T) {
	for _, tc := range []struct{ second, want string }{{"NAS", "NAS"}, {"NYS", ""}} {
		t.Run(tc.second, func(t *testing.T) {
			prices, stocks, groups, deposits := newSyncRepos(t)
			ctx := context.Background()
			for name, exchange := range map[string]string{"one": "NAS", "two": tc.second} {
				g, err := groups.Create(ctx, name, 0)
				if err != nil {
					t.Fatal(err)
				}
				s, err := stocks.Create(ctx, "AAPL", g.ID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := stocks.UpdateExchange(ctx, s.ID, exchange); err != nil {
					t.Fatal(err)
				}
			}
			day := datex.New(2026, 6, 1)
			client := &trackingClient{
				quotesByTicker: map[string]services.PriceQuote{"AAPL": {Symbol: "AAPL", Currency: "USD", Price: 200}},
				rangeByTicker:  map[string][]services.HistoricalPricePoint{"AAPL": {{Date: day, Price: 190}}},
			}
			svc := services.NewPriceSyncService(client, prices, stocks, deposits)
			result, err := svc.BackfillRange(ctx, "AAPL", day, day)
			if err != nil || result.Saved != 1 || client.lastExchange != tc.want {
				t.Fatalf("saved=%d, exchange=%q (want %q), err=%v", result.Saved, client.lastExchange, tc.want, err)
			}
		})
	}
}

// A bad timestamp prevents scanning an otherwise valid price. An upsert would
// replace both the price and timestamp, hiding the read failure.
func seedUnreadablePrice(t *testing.T, sqlDB *sql.DB, repo *repositories.StockPriceRepository, ticker string, day datex.Date) {
	t.Helper()
	seedQuote(t, sqlDB, repo, ticker, day)
	if _, err := sqlDB.Exec("UPDATE stock_prices SET updated_at = 'invalid' WHERE ticker = ? AND price_date = ?", ticker, day); err != nil {
		t.Fatal(err)
	}
}

func wantOriginalPrice(t *testing.T, sqlDB *sql.DB, ticker string, day datex.Date) {
	t.Helper()
	var price int
	if err := sqlDB.QueryRow("SELECT price FROM stock_prices WHERE ticker = ? AND price_date = ?", ticker, day).Scan(&price); err != nil {
		t.Fatal(err)
	}
	if price != quotePrice {
		t.Errorf("%s on %s overwritten with %d, want %d", ticker, day.ISO(), price, quotePrice)
	}
}

func TestBackfillRangeDatabaseErrors(t *testing.T) {
	const ticker = "SPY"
	day := datex.New(2025, 7, 8)
	for _, failure := range []string{"read", "write"} {
		t.Run(failure, func(t *testing.T) {
			sqlDB, repo, stocks, _, deposits := newSyncReposWithDB(t)
			if failure == "read" {
				seedUnreadablePrice(t, sqlDB, repo, ticker, day)
			} else if _, err := sqlDB.Exec(`CREATE TRIGGER reject_price BEFORE INSERT ON stock_prices
				BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END`); err != nil {
				t.Fatal(err)
			}
			client := &trackingClient{synthesizeRange: true}
			svc := services.NewPriceSyncService(client, repo, stocks, deposits)
			result, err := svc.BackfillRange(context.Background(), ticker, day, day)
			if err == nil || !strings.Contains(err.Error(), ticker) || !strings.Contains(err.Error(), day.ISO()) {
				t.Errorf("expected dated %s error for %s, got %v", failure, ticker, err)
			}
			if result.Saved != 0 || result.Skipped != 0 {
				t.Errorf("failed point counted as saved or skipped: %+v", result)
			}
			if failure == "read" {
				wantOriginalPrice(t, sqlDB, ticker, day)
			}
		})
	}
}

func TestPriceSyncUnreadablePrices(t *testing.T) {
	sqlDB, repo, stocks, _, deposits := newSyncReposWithDB(t)
	ctx := context.Background()
	today := datex.New(2025, 8, 20)
	day := datex.New(2025, 7, 8)
	seedUnreadablePrice(t, sqlDB, repo, "SPY", today)
	seedUnreadablePrice(t, sqlDB, repo, "226490", day)
	// The range prefetch spans the unreadable deposit, then sync retries each date.
	for _, d := range []datex.Date{datex.New(2025, 7, 7), day, datex.New(2025, 7, 9)} {
		mustCreateDeposit(t, ctx, deposits, d)
	}
	svc := services.NewPriceSyncService(&trackingClient{synthesizeRange: true}, repo, stocks, deposits)
	svc.SetNowForTest(today.Time.Add(12 * time.Hour))
	result := mustSyncOnce(t, ctx, svc)
	if result.UnsavedPrices != 1 || result.UnpricedBenchmarkDates != 1 {
		t.Errorf("expected one unsaved quote and one unpriced deposit date, got %+v", result)
	}
	wantOriginalPrice(t, sqlDB, "SPY", today)
	wantOriginalPrice(t, sqlDB, "226490", day)
	wantPrice(t, repo, "QQQ", today, 100)
}

func TestPriceSyncSharedTickerCountsEachGapOnce(t *testing.T) {
	prices, stocks, groups, deposits := newSyncRepos(t)
	ctx := t.Context()
	for _, name := range []string{"first", "second"} {
		g, err := groups.Create(ctx, name, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stocks.Create(ctx, "SPY", g.ID); err != nil {
			t.Fatal(err)
		}
	}
	mustCreateDeposit(t, ctx, deposits, datex.New(2024, time.March, 12))
	client := &trackingClient{quoteErrTickers: map[string]bool{"SPY": true}}
	svc := services.NewPriceSyncService(client, prices, stocks, deposits)
	result := mustSyncOnce(t, ctx, svc)
	if result.UnpricedBenchmarkDates != 1 {
		t.Errorf("one missing deposit close counted %d times", result.UnpricedBenchmarkDates)
	}
	client.priceCalls = nil
	client.quoteErrTickers = nil
	client.quotesByTicker = map[string]services.PriceQuote{"SPY": {Currency: "USD", Price: 500, Exchange: "AMEX"}}
	mustSyncOnce(t, ctx, svc)
	if !slices.Equal(client.priceCalls, []string{"SPY", "QQQ", "226490", "360750", "368590"}) {
		t.Errorf("expected one quote per ticker, got %v", client.priceCalls)
	}
	all, err := stocks.ListAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range all {
		if st.Exchange == nil || *st.Exchange != "AMEX" {
			t.Errorf("exchange not updated on %v", st)
		}
	}
}

func TestPriceSyncReportsIncompatibleBenchmarkClose(t *testing.T) {
	services.SetSyncCallDelayForTest(t, 0)
	c := newPortfolioContainer(t)
	ctx := t.Context()
	deposit := datex.New(2024, time.March, 12)
	today := datex.New(2026, time.June, 1)
	mustCreateDeposit(t, ctx, c.Deposits, deposit)
	const ticker = "360750"
	// A manual USD close cannot price a KRW deposit. Keep it for correction.
	if _, err := c.StockPrices.Save(ctx, ticker, deposit, numeric.FromInt(10), "USD", "", sql.NullString{}); err != nil {
		t.Fatal(err)
	}
	client := newClusteredDepositClient()
	svc := services.NewPriceSyncService(client, c.StockPrices, c.Stocks, c.Deposits)
	svc.SetNowForTest(today.Add(12 * time.Hour))
	// Compare a cold cache, a successful refresh, and a failure with a cached current price.
	for _, failQuote := range []bool{true, false, true} {
		client.quoteErrTickers = map[string]bool{ticker: failQuote}
		result := mustSyncOnce(t, ctx, svc)
		rates := benchmarkRates(t, c, today, services.BenchmarkModeTimingMatched)
		if rates[ticker] != "nil" || result.UnpricedBenchmarkDates != 1 {
			t.Errorf("quote failed=%t: rate=%s, unpriced=%d, want nil and one gap", failQuote, rates[ticker], result.UnpricedBenchmarkDates)
		}
	}
	row, err := c.StockPrices.GetByTickerAndDate(ctx, ticker, deposit)
	if err != nil || row == nil || row.Currency != "USD" || row.Price.String() != "10" {
		t.Fatalf("manual close changed: %+v, %v", row, err)
	}

	// The mismatch can also be on today's retained manual close.
	saveClose(t, c.StockPrices, ticker, deposit, 100)
	if _, err := c.StockPrices.SaveAt(ctx, ticker, today, numeric.FromInt(10), "USD", "", sql.NullString{}, ktime.New(today.Add(32*time.Hour))); err != nil {
		t.Fatal(err)
	}
	client.quoteErrTickers = nil
	if got := mustSyncOnce(t, ctx, svc).UnpricedBenchmarkDates; got != 1 {
		t.Errorf("retained USD current price: got %d gaps, want 1", got)
	}
}

type exchangeProbe struct {
	trackingClient
	hints []string
}

func (p *exchangeProbe) GetPrice(ticker, exchange string) (services.PriceQuote, error) {
	if ticker == "ABC" {
		p.hints = append(p.hints, models.LongExchangeCode(exchange))
	}
	return p.trackingClient.GetPrice(ticker, exchange)
}

func TestSharedTickerExchangeAliases(t *testing.T) {
	for _, tc := range []struct {
		codes []string
		want  string
	}{
		{[]string{"NYS", "NYSE"}, "NYSE"},
		{[]string{"NYS", "NYSE", "NASD"}, ""},
	} {
		prices, stocks, groups, deposits := newSyncRepos(t)
		ctx := t.Context()
		for _, code := range tc.codes {
			group, err := groups.Create(ctx, code, 0)
			if err != nil {
				t.Fatal(err)
			}
			st, err := stocks.Create(ctx, "ABC", group.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := stocks.UpdateExchange(ctx, st.ID, code); err != nil {
				t.Fatal(err)
			}
		}
		client := &exchangeProbe{}
		svc := services.NewPriceSyncService(client, prices, stocks, deposits)
		day := datex.New(2024, time.March, 12)
		if _, err := svc.BackfillRange(ctx, "ABC", day, day); err != nil {
			t.Fatal(err)
		}
		mustSyncOnce(t, ctx, svc)
		if len(client.hints) != 2 {
			t.Fatalf("expected one quote per operation for %v, got %v", tc.codes, client.hints)
		}
		if client.hints[0] != tc.want {
			t.Errorf("backfill with %v: got %q, want %q", tc.codes, client.hints[0], tc.want)
		}
		if client.hints[1] != tc.want {
			t.Errorf("sync with %v: got %q, want %q", tc.codes, client.hints[1], tc.want)
		}
	}
}
