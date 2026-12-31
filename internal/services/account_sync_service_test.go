package services_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/services"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

// --- mock balance client ---

type mockBalanceClient struct {
	snapshot models.KisAccountSnapshot
	err      error
	calls    int
}

func (m *mockBalanceClient) FetchAccountSnapshot(_, _ string) (models.KisAccountSnapshot, error) {
	m.calls++
	return m.snapshot, m.err
}

// --- mock repos ---

type mockSyncAccountRepo struct {
	updated []mockAccountUpdate
}
type mockAccountUpdate struct {
	id      uuidx.UUID
	name    string
	cash    numeric.Decimal
	krwCash numeric.Decimal
	usdCash numeric.Decimal
}

func (r *mockSyncAccountRepo) UpdateCashBalances(
	_ context.Context,
	id uuidx.UUID,
	name string,
	cash, krwCash, usdCash numeric.Decimal,
) (models.Account, error) {
	r.updated = append(r.updated, mockAccountUpdate{id, name, cash, krwCash, usdCash})
	return models.Account{ID: id, Name: name, CashBalance: cash}, nil
}

type mockSyncHoldingRepo struct {
	existing []models.Holding
	created  []mockHoldingCreate
	updated  []mockHoldingUpdate
	deleted  []uuidx.UUID
}
type mockHoldingCreate struct {
	accountID, stockID uuidx.UUID
	quantity           numeric.Decimal
}
type mockHoldingUpdate struct {
	id       uuidx.UUID
	quantity numeric.Decimal
}

func (r *mockSyncHoldingRepo) ListByAccount(_ context.Context, _ uuidx.UUID) ([]models.Holding, error) {
	return r.existing, nil
}
func (r *mockSyncHoldingRepo) Create(_ context.Context, accountID, stockID uuidx.UUID, qty numeric.Decimal) (models.Holding, error) {
	r.created = append(r.created, mockHoldingCreate{accountID, stockID, qty})
	return models.Holding{ID: newTestUUID(), AccountID: accountID, StockID: stockID, Quantity: qty}, nil
}
func (r *mockSyncHoldingRepo) Update(_ context.Context, id uuidx.UUID, qty numeric.Decimal) (models.Holding, error) {
	r.updated = append(r.updated, mockHoldingUpdate{id, qty})
	return models.Holding{ID: id, Quantity: qty}, nil
}
func (r *mockSyncHoldingRepo) Delete(_ context.Context, id uuidx.UUID) error {
	r.deleted = append(r.deleted, id)
	return nil
}

type mockSyncStockRepo struct {
	all        []models.Stock
	created    []models.Stock
	named      []mockStockNameUpdate
	classified []mockStockAssetClassUpdate
	secGrouped []mockStockSecurityGroupUpdate
}
type mockStockNameUpdate struct {
	id   uuidx.UUID
	name string
}
type mockStockAssetClassUpdate struct {
	id         uuidx.UUID
	assetClass string
}
type mockStockSecurityGroupUpdate struct {
	id            uuidx.UUID
	securityGroup string
}

func (r *mockSyncStockRepo) ListAll(_ context.Context) ([]models.Stock, error) {
	return r.all, nil
}
func (r *mockSyncStockRepo) Create(_ context.Context, ticker string, groupID uuidx.UUID) (models.Stock, error) {
	st := models.Stock{ID: newTestUUID(), Ticker: ticker, GroupID: groupID}
	r.all = append(r.all, st)
	r.created = append(r.created, st)
	return st, nil
}
func (r *mockSyncStockRepo) UpdateName(_ context.Context, id uuidx.UUID, name string) (models.Stock, error) {
	r.named = append(r.named, mockStockNameUpdate{id, name})
	for i, st := range r.all {
		if st.ID == id {
			r.all[i].Name = name
			return r.all[i], nil
		}
	}
	return models.Stock{}, errors.New("stock not found")
}
func (r *mockSyncStockRepo) UpdateAssetClass(_ context.Context, id uuidx.UUID, assetClass string) (models.Stock, error) {
	r.classified = append(r.classified, mockStockAssetClassUpdate{id, assetClass})
	for i, st := range r.all {
		if st.ID == id {
			if assetClass == "" {
				r.all[i].AssetClass = nil
			} else {
				ac := assetClass
				r.all[i].AssetClass = &ac
			}
			return r.all[i], nil
		}
	}
	return models.Stock{}, errors.New("stock not found")
}
func (r *mockSyncStockRepo) UpdateSecurityGroup(_ context.Context, id uuidx.UUID, securityGroup string) (models.Stock, error) {
	r.secGrouped = append(r.secGrouped, mockStockSecurityGroupUpdate{id, securityGroup})
	for i, st := range r.all {
		if st.ID == id {
			if securityGroup == "" {
				r.all[i].SecurityGroup = nil
			} else {
				sg := securityGroup
				r.all[i].SecurityGroup = &sg
			}
			return r.all[i], nil
		}
	}
	return models.Stock{}, errors.New("stock not found")
}

// fakeAssetClassifier is a deterministic AssetClassifier for tests. byTicker
// maps a ticker to its asset class; bySecGroup (optional) to its KIS
// security-group code.
type fakeAssetClassifier struct {
	byTicker   map[string]string
	bySecGroup map[string]string
	err        error
	calls      int
}

func (f *fakeAssetClassifier) Classify(ticker, _ string) (string, string, error) {
	f.calls++
	if f.err != nil {
		return "", "", f.err
	}
	return f.byTicker[ticker], f.bySecGroup[ticker], nil
}

type mockSyncGroupRepo struct {
	all     []models.Group
	created []models.Group
}

func (r *mockSyncGroupRepo) ListAll(_ context.Context) ([]models.Group, error) {
	return r.all, nil
}
func (r *mockSyncGroupRepo) Create(_ context.Context, name string, _ float64) (models.Group, error) {
	g := models.Group{ID: newTestUUID(), Name: name}
	r.all = append(r.all, g)
	r.created = append(r.created, g)
	return g, nil
}

// --- helpers ---

func newTestUUID() uuidx.UUID {
	return uuidx.New()
}

func mustDecimal(s string) numeric.Decimal {
	d, err := numeric.FromString(s)
	if err != nil {
		panic(s)
	}
	return d
}

func decimalPtr(value numeric.Decimal) *numeric.Decimal { return &value }

func makeTestAccount() models.Account {
	return models.Account{
		ID:          newTestUUID(),
		Name:        "테스트 계좌",
		CashBalance: mustDecimal("1000000"),
	}
}

func makeSyncSvc(
	bc *mockBalanceClient,
	accts *mockSyncAccountRepo,
	hlds *mockSyncHoldingRepo,
	stocks *mockSyncStockRepo,
	groups *mockSyncGroupRepo,
) *services.KisAccountSyncService {
	return services.NewKisAccountSyncService(accts, hlds, stocks, groups, bc, "")
}

// --- tests ---

func TestSyncAccount_EmptySnapshotGuard(t *testing.T) {
	account := makeTestAccount()
	stockID := newTestUUID()
	holdingID := newTestUUID()

	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{}} // empty
	hlds := &mockSyncHoldingRepo{
		existing: []models.Holding{{ID: holdingID, AccountID: account.ID, StockID: stockID, Quantity: mustDecimal("10")}},
	}
	svc := makeSyncSvc(bc, &mockSyncAccountRepo{}, hlds, &mockSyncStockRepo{}, &mockSyncGroupRepo{})

	_, err := svc.SyncAccount(context.Background(), account, "12345678", "01", false)
	if err == nil {
		t.Fatal("want KisEmptySnapshotError, got nil")
	}
	if !services.IsKisEmptySnapshotError(err) {
		t.Errorf("want KisEmptySnapshotError, got %T: %v", err, err)
	}
}

func TestSyncAccount_ClassifiesUnclassifiedStock(t *testing.T) {
	account := makeTestAccount()
	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{
		CashBalance: mustDecimal("0"),
		Holdings: []models.KisHoldingPosition{
			{Ticker: "0052D0", Name: "국내배당ETF", Quantity: mustDecimal("10")},
		},
	}}
	stockID := newTestUUID()
	stocks := &mockSyncStockRepo{all: []models.Stock{{ID: stockID, Ticker: "0052D0"}}} // unclassified
	svc := makeSyncSvc(bc, &mockSyncAccountRepo{}, &mockSyncHoldingRepo{}, stocks, &mockSyncGroupRepo{})
	classifier := &fakeAssetClassifier{byTicker: map[string]string{"0052D0": "etf"}}
	svc.SetClassifier(classifier)

	if _, err := svc.SyncAccount(context.Background(), account, "12345678", "01", false); err != nil {
		t.Fatalf("SyncAccount: %v", err)
	}
	if len(stocks.classified) != 1 {
		t.Fatalf("asset class updates = %d, want 1 (%+v)", len(stocks.classified), stocks.classified)
	}
	if stocks.classified[0].id != stockID || stocks.classified[0].assetClass != "etf" {
		t.Errorf("classification = %+v, want {%v etf}", stocks.classified[0], stockID)
	}
}

func TestSyncAccount_SkipsAlreadyClassifiedStock(t *testing.T) {
	account := makeTestAccount()
	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{
		CashBalance: mustDecimal("0"),
		Holdings: []models.KisHoldingPosition{
			{Ticker: "0052D0", Name: "국내배당ETF", Quantity: mustDecimal("10")},
		},
	}}
	etf := "etf"
	efGroup := "EF"
	stockID := newTestUUID()
	// Fully classified: both asset_class and security_group set.
	stocks := &mockSyncStockRepo{all: []models.Stock{{ID: stockID, Ticker: "0052D0", AssetClass: &etf, SecurityGroup: &efGroup}}}
	svc := makeSyncSvc(bc, &mockSyncAccountRepo{}, &mockSyncHoldingRepo{}, stocks, &mockSyncGroupRepo{})
	classifier := &fakeAssetClassifier{byTicker: map[string]string{"0052D0": "etf"}}
	svc.SetClassifier(classifier)

	if _, err := svc.SyncAccount(context.Background(), account, "12345678", "01", false); err != nil {
		t.Fatalf("SyncAccount: %v", err)
	}
	if classifier.calls != 0 {
		t.Errorf("classifier called %d times, want 0 (already classified)", classifier.calls)
	}
	if len(stocks.classified) != 0 {
		t.Errorf("asset class updates = %d, want 0", len(stocks.classified))
	}
}

func TestSyncAccount_SkipsSentinelStock(t *testing.T) {
	account := makeTestAccount()
	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{
		CashBalance: mustDecimal("0"),
		Holdings: []models.KisHoldingPosition{
			{Ticker: "BADTICK", Name: "분류 실패 종목", Quantity: mustDecimal("10")},
		},
	}}
	unknown := models.AssetClassUnknown
	stockID := newTestUUID()
	// asset_class sentinel, security_group still nil — must NOT be re-queried.
	stocks := &mockSyncStockRepo{all: []models.Stock{{ID: stockID, Ticker: "BADTICK", AssetClass: &unknown}}}
	svc := makeSyncSvc(bc, &mockSyncAccountRepo{}, &mockSyncHoldingRepo{}, stocks, &mockSyncGroupRepo{})
	classifier := &fakeAssetClassifier{byTicker: map[string]string{"BADTICK": "etf"}}
	svc.SetClassifier(classifier)

	if _, err := svc.SyncAccount(context.Background(), account, "12345678", "01", false); err != nil {
		t.Fatalf("SyncAccount: %v", err)
	}
	if classifier.calls != 0 {
		t.Errorf("classifier called %d times, want 0 (sentinel skipped)", classifier.calls)
	}
}

func TestSyncAccount_EmptySnapshotAllowed(t *testing.T) {
	account := makeTestAccount()
	stockID := newTestUUID()
	holdingID := newTestUUID()

	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{}}
	hlds := &mockSyncHoldingRepo{
		existing: []models.Holding{{ID: holdingID, AccountID: account.ID, StockID: stockID, Quantity: mustDecimal("5")}},
	}
	stocks := &mockSyncStockRepo{all: []models.Stock{{ID: stockID, Ticker: "005930"}}}
	svc := makeSyncSvc(bc, &mockSyncAccountRepo{}, hlds, stocks, &mockSyncGroupRepo{})

	result, err := svc.SyncAccount(context.Background(), account, "12345678", "01", true)
	if err != nil {
		t.Fatalf("want nil error, got %v", err)
	}
	if len(hlds.deleted) != 1 || hlds.deleted[0] != holdingID {
		t.Errorf("want holding deleted, deleted=%v", hlds.deleted)
	}
	if len(result.HoldingChanges) != 1 || result.HoldingChanges[0].Action != "deleted" {
		t.Errorf("want deleted change, got %v", result.HoldingChanges)
	}
	if result.HoldingCount != 0 {
		t.Errorf("want HoldingCount=0, got %d", result.HoldingCount)
	}
}

func TestSyncAccount_CreateHolding(t *testing.T) {
	account := makeTestAccount()
	stockID := newTestUUID()

	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{
		Holdings: []models.KisHoldingPosition{{Ticker: "005930", Quantity: mustDecimal("10")}},
	}}
	stocks := &mockSyncStockRepo{all: []models.Stock{{ID: stockID, Ticker: "005930"}}}
	hlds := &mockSyncHoldingRepo{}
	svc := makeSyncSvc(bc, &mockSyncAccountRepo{}, hlds, stocks, &mockSyncGroupRepo{})

	result, err := svc.SyncAccount(context.Background(), account, "12345678", "01", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(hlds.created) != 1 {
		t.Fatalf("want 1 holding created, got %d", len(hlds.created))
	}
	if !hlds.created[0].quantity.Equal(mustDecimal("10").Decimal) {
		t.Errorf("created qty: want 10, got %v", hlds.created[0].quantity)
	}
	if len(result.HoldingChanges) != 1 || result.HoldingChanges[0].Action != "created" {
		t.Errorf("want created change, got %v", result.HoldingChanges)
	}
	if result.HoldingCount != 1 {
		t.Errorf("want HoldingCount=1, got %d", result.HoldingCount)
	}
}

func TestSyncAccount_UpdateHolding(t *testing.T) {
	account := makeTestAccount()
	stockID := newTestUUID()
	holdingID := newTestUUID()

	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{
		Holdings: []models.KisHoldingPosition{{Ticker: "005930", Quantity: mustDecimal("15")}},
	}}
	stocks := &mockSyncStockRepo{all: []models.Stock{{ID: stockID, Ticker: "005930"}}}
	hlds := &mockSyncHoldingRepo{
		existing: []models.Holding{{ID: holdingID, AccountID: account.ID, StockID: stockID, Quantity: mustDecimal("10")}},
	}
	svc := makeSyncSvc(bc, &mockSyncAccountRepo{}, hlds, stocks, &mockSyncGroupRepo{})

	_, err := svc.SyncAccount(context.Background(), account, "12345678", "01", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(hlds.updated) != 1 {
		t.Fatalf("want 1 holding updated, got %d", len(hlds.updated))
	}
	if !hlds.updated[0].quantity.Equal(mustDecimal("15").Decimal) {
		t.Errorf("updated qty: want 15, got %v", hlds.updated[0].quantity)
	}
}

func TestSyncAccount_NoChangeHolding(t *testing.T) {
	account := makeTestAccount()
	stockID := newTestUUID()
	holdingID := newTestUUID()

	// Different decimal representations of the same value — must not trigger update.
	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{
		Holdings: []models.KisHoldingPosition{{Ticker: "005930", Quantity: mustDecimal("10.0")}},
	}}
	stocks := &mockSyncStockRepo{all: []models.Stock{{ID: stockID, Ticker: "005930"}}}
	hlds := &mockSyncHoldingRepo{
		existing: []models.Holding{{ID: holdingID, AccountID: account.ID, StockID: stockID, Quantity: numeric.FromInt(10)}},
	}
	svc := makeSyncSvc(bc, &mockSyncAccountRepo{}, hlds, stocks, &mockSyncGroupRepo{})

	result, err := svc.SyncAccount(context.Background(), account, "12345678", "01", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(hlds.updated) != 0 {
		t.Errorf("want 0 updates (no-change), got %d updates", len(hlds.updated))
	}
	if len(result.HoldingChanges) != 0 {
		t.Errorf("want 0 changes, got %v", result.HoldingChanges)
	}
}

func TestSyncAccount_DeleteHolding(t *testing.T) {
	account := makeTestAccount()
	stockID := newTestUUID()
	holdingID := newTestUUID()

	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{}} // empty — no holdings
	stocks := &mockSyncStockRepo{all: []models.Stock{{ID: stockID, Ticker: "005930"}}}
	hlds := &mockSyncHoldingRepo{
		existing: []models.Holding{{ID: holdingID, AccountID: account.ID, StockID: stockID, Quantity: mustDecimal("5")}},
	}
	svc := makeSyncSvc(bc, &mockSyncAccountRepo{}, hlds, stocks, &mockSyncGroupRepo{})

	result, err := svc.SyncAccount(context.Background(), account, "12345678", "01", true) // allow_empty
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(hlds.deleted) != 1 || hlds.deleted[0] != holdingID {
		t.Errorf("want holding deleted, deleted=%v", hlds.deleted)
	}
	if len(result.HoldingChanges) != 1 || result.HoldingChanges[0].Action != "deleted" {
		t.Errorf("want deleted change")
	}
}

func TestSyncAccount_CreateNewStock(t *testing.T) {
	account := makeTestAccount()

	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{
		Holdings: []models.KisHoldingPosition{{Ticker: "AAPL", Quantity: mustDecimal("3"), Name: "Apple Inc."}},
	}}
	stocks := &mockSyncStockRepo{all: []models.Stock{}} // ticker unknown
	hlds := &mockSyncHoldingRepo{}
	groups := &mockSyncGroupRepo{}
	svc := makeSyncSvc(bc, &mockSyncAccountRepo{}, hlds, stocks, groups)

	result, err := svc.SyncAccount(context.Background(), account, "12345678", "01", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stocks.created) != 1 || stocks.created[0].Ticker != "AAPL" {
		t.Errorf("want AAPL stock created, got %v", stocks.created)
	}
	if len(groups.created) != 1 {
		t.Errorf("want sync group created, got %d groups", len(groups.created))
	}
	if groups.created[0].Name != "KIS 자동동기화" {
		t.Errorf("want default group name, got %q", groups.created[0].Name)
	}
	if len(hlds.created) != 1 {
		t.Errorf("want 1 holding created, got %d", len(hlds.created))
	}
	if result.CreatedStockCount != 1 {
		t.Errorf("want CreatedStockCount=1, got %d", result.CreatedStockCount)
	}
}

func TestSyncAccount_UpdateStockName(t *testing.T) {
	account := makeTestAccount()
	stockID := newTestUUID()

	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{
		Holdings: []models.KisHoldingPosition{{Ticker: "005930", Quantity: mustDecimal("1"), Name: "삼성전자"}},
	}}
	stocks := &mockSyncStockRepo{all: []models.Stock{{ID: stockID, Ticker: "005930", Name: ""}}} // no name
	hlds := &mockSyncHoldingRepo{}
	svc := makeSyncSvc(bc, &mockSyncAccountRepo{}, hlds, stocks, &mockSyncGroupRepo{})

	_, err := svc.SyncAccount(context.Background(), account, "12345678", "01", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stocks.named) != 1 {
		t.Errorf("want stock name updated, got %d updates", len(stocks.named))
	}
	if stocks.named[0].name != "삼성전자" {
		t.Errorf("want name '삼성전자', got %q", stocks.named[0].name)
	}
}

func TestSyncAccount_DeduplicateHoldings(t *testing.T) {
	account := makeTestAccount()
	stockID := newTestUUID()
	h1ID := newTestUUID()
	h2ID := newTestUUID()

	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{
		Holdings: []models.KisHoldingPosition{{Ticker: "005930", Quantity: mustDecimal("8")}},
	}}
	stocks := &mockSyncStockRepo{all: []models.Stock{{ID: stockID, Ticker: "005930"}}}
	hlds := &mockSyncHoldingRepo{
		existing: []models.Holding{
			{ID: h1ID, AccountID: account.ID, StockID: stockID, Quantity: mustDecimal("5")},
			{ID: h2ID, AccountID: account.ID, StockID: stockID, Quantity: mustDecimal("3")},
		},
	}
	logPath := filepath.Join(t.TempDir(), "sync.log")
	svc := services.NewKisAccountSyncService(&mockSyncAccountRepo{}, hlds, stocks, &mockSyncGroupRepo{}, bc, logPath)

	result, err := svc.SyncAccount(context.Background(), account, "12345678", "01", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// h1 should be updated to 8; h2 should be deleted
	if len(hlds.updated) != 1 || hlds.updated[0].id != h1ID || !hlds.updated[0].quantity.Equal(mustDecimal("8").Decimal) {
		t.Errorf("want h1 updated, updated=%v", hlds.updated)
	}
	if len(hlds.deleted) != 1 || hlds.deleted[0] != h2ID {
		t.Errorf("want h2 deleted, deleted=%v", hlds.deleted)
	}
	// Reporting only the primary update would imply a gain of three shares.
	changes := result.HoldingChanges
	if len(changes) != 2 || changes[0].Action != "updated" || changes[1].Action != "deleted" ||
		changes[1].Ticker != "005930" || changes[1].OldQuantity == nil ||
		!changes[1].OldQuantity.Equal(mustDecimal("3").Decimal) || changes[1].NewQuantity != nil {
		t.Fatalf("want update and deletion of 3 shares, got %+v", changes)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var event struct {
		Changes []map[string]string `json:"holding_changes"`
	}
	if err := json.Unmarshal(data, &event); err != nil {
		t.Fatal(err)
	}
	if len(event.Changes) != 2 || event.Changes[1]["action"] != "deleted" ||
		event.Changes[1]["ticker"] != "005930" || event.Changes[1]["old_quantity"] != "3" {
		t.Errorf("missing duplicate deletion in sync log: %s", data)
	}
}

func TestSyncAccount_UpdatesCashBalance(t *testing.T) {
	account := makeTestAccount()

	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{
		CashBalance:    mustDecimal("2000000"),
		CashBalanceKRW: decimalPtr(mustDecimal("1500000")),
		CashBalanceUSD: decimalPtr(mustDecimal("350")),
	}}
	accts := &mockSyncAccountRepo{}
	hlds := &mockSyncHoldingRepo{}
	svc := makeSyncSvc(bc, accts, hlds, &mockSyncStockRepo{}, &mockSyncGroupRepo{})

	result, err := svc.SyncAccount(context.Background(), account, "12345678", "01", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(accts.updated) != 1 {
		t.Fatalf("want 1 account update, got %d", len(accts.updated))
	}
	if !accts.updated[0].cash.Equal(mustDecimal("2000000").Decimal) {
		t.Errorf("want cash=2000000, got %v", accts.updated[0].cash)
	}
	if !accts.updated[0].krwCash.Equal(mustDecimal("1500000").Decimal) ||
		!accts.updated[0].usdCash.Equal(mustDecimal("350").Decimal) {
		t.Errorf("currency cash = KRW %v USD %v", accts.updated[0].krwCash, accts.updated[0].usdCash)
	}
	if !result.CashBalance.Equal(mustDecimal("2000000").Decimal) {
		t.Errorf("result.CashBalance: want 2000000, got %v", result.CashBalance)
	}
	if !result.OldCashBalance.Equal(mustDecimal("1000000").Decimal) {
		t.Errorf("result.OldCashBalance: want 1000000, got %v", result.OldCashBalance)
	}
	if result.CashBalanceKRW == nil || !result.CashBalanceKRW.Equal(mustDecimal("1500000").Decimal) ||
		result.CashBalanceUSD == nil || !result.CashBalanceUSD.Equal(mustDecimal("350").Decimal) {
		t.Errorf("result currency cash = KRW %v USD %v", result.CashBalanceKRW, result.CashBalanceUSD)
	}
}

func TestSyncAccount_PreservesCashBreakdown(t *testing.T) {
	account := makeTestAccount()
	account.CashBalanceKRW = decimalPtr(mustDecimal("700000"))
	account.CashBalanceUSD = decimalPtr(mustDecimal("200"))
	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{
		CashBalance:         mustDecimal("0"),
		PreserveCashBalance: true,
	}}
	accts := &mockSyncAccountRepo{}
	svc := makeSyncSvc(bc, accts, &mockSyncHoldingRepo{}, &mockSyncStockRepo{}, &mockSyncGroupRepo{})

	result, err := svc.SyncAccount(context.Background(), account, "12345678", "01", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(accts.updated) != 0 {
		t.Fatalf("preserved cash should not be written, got %d updates", len(accts.updated))
	}
	if result.CashBalance.String() != "1000000" || result.CashBalanceKRW == nil ||
		result.CashBalanceKRW.String() != "700000" || result.CashBalanceUSD == nil ||
		result.CashBalanceUSD.String() != "200" {
		t.Fatalf("preserved cash = total %s KRW %v USD %v",
			result.CashBalance.String(), result.CashBalanceKRW, result.CashBalanceUSD)
	}
}

func TestSyncAccount_SnapshotErrorPropagated(t *testing.T) {
	account := makeTestAccount()
	bc := &mockBalanceClient{err: errors.New("KIS API down")}
	svc := makeSyncSvc(bc, &mockSyncAccountRepo{}, &mockSyncHoldingRepo{}, &mockSyncStockRepo{}, &mockSyncGroupRepo{})

	_, err := svc.SyncAccount(context.Background(), account, "12345678", "01", false)
	if err == nil || err.Error() != "KIS API down" {
		t.Errorf("want 'KIS API down', got %v", err)
	}
}

func TestKisEmptySnapshotError_Error(t *testing.T) {
	// Obtain a populated KisEmptySnapshotError via the guard path (msg is unexported).
	account := makeTestAccount()
	stockID := newTestUUID()
	holdingID := newTestUUID()

	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{}}
	hlds := &mockSyncHoldingRepo{
		existing: []models.Holding{{ID: holdingID, AccountID: account.ID, StockID: stockID, Quantity: mustDecimal("5")}},
	}
	svc := makeSyncSvc(bc, &mockSyncAccountRepo{}, hlds, &mockSyncStockRepo{}, &mockSyncGroupRepo{})

	_, err := svc.SyncAccount(context.Background(), account, "12345678", "01", false)
	if err == nil {
		t.Fatal("want KisEmptySnapshotError, got nil")
	}
	if !services.IsKisEmptySnapshotError(err) {
		t.Errorf("want IsKisEmptySnapshotError=true, got false for %T: %v", err, err)
	}
	if err.Error() == "" {
		t.Error("want non-empty Error() string")
	}
}

func TestLogEvent_WritesFile(t *testing.T) {
	logPath := t.TempDir() + "/sync.log"
	account := makeTestAccount()

	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{}}
	svc := services.NewKisAccountSyncService(
		&mockSyncAccountRepo{},
		&mockSyncHoldingRepo{},
		&mockSyncStockRepo{},
		&mockSyncGroupRepo{},
		bc,
		logPath,
	)

	_, err := svc.SyncAccount(context.Background(), account, "12345678", "01", true)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}

	data, readErr := os.ReadFile(logPath)
	if readErr != nil {
		t.Fatalf("log file not written: %v", readErr)
	}
	var entry struct {
		AccountID string `json:"account_id"`
		Event     string `json:"event"`
	}
	if err := json.Unmarshal(data, &entry); err != nil {
		t.Fatalf("decode sync log: %v", err)
	}
	if entry.AccountID != account.ID.String() || entry.Event != "sync_success" {
		t.Errorf("want sync_success for account %s, got %+v", account.ID.String(), entry)
	}
}

func TestSyncAccount_AmbiguousReference(t *testing.T) {
	for _, ref := range []string{"ticker", "group"} {
		t.Run(ref, func(t *testing.T) {
			account := makeTestAccount()
			accts := &mockSyncAccountRepo{}
			hlds := &mockSyncHoldingRepo{}
			stocks := &mockSyncStockRepo{}
			groups := &mockSyncGroupRepo{}
			if ref == "ticker" {
				id := newTestUUID()
				stocks.all = []models.Stock{{ID: id, Ticker: "TEST"}, {ID: newTestUUID(), Ticker: "TEST"}}
				hlds.existing = []models.Holding{{ID: newTestUUID(), AccountID: account.ID, StockID: id, Quantity: mustDecimal("1")}}
			} else {
				groups.all = []models.Group{{ID: newTestUUID(), Name: "sync"}, {ID: newTestUUID(), Name: "sync"}}
			}
			bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{
				Holdings: []models.KisHoldingPosition{{Ticker: "TEST", Quantity: mustDecimal("2")}},
			}}
			svc := makeSyncSvc(bc, accts, hlds, stocks, groups)
			svc.SetDefaultGroupName("sync")
			if _, err := svc.SyncAccount(context.Background(), account, "12345678", "01", false); err == nil || !strings.Contains(err.Error(), "ambiguous") {
				t.Errorf("want ambiguity error, got %v", err)
			}
			if len(accts.updated)+len(hlds.updated)+len(hlds.created)+len(hlds.deleted)+len(stocks.created)+len(groups.created) != 0 {
				t.Error("ambiguous sync wrote to repositories")
			}
		})
	}
}

func TestSyncAccount_RepeatedPositions(t *testing.T) {
	stocks := &mockSyncStockRepo{all: []models.Stock{
		{ID: newTestUUID(), Ticker: "OTHER"}, {ID: newTestUUID(), Ticker: "OTHER"}, {ID: newTestUUID(), Ticker: "TEST"},
	}}
	bc := &mockBalanceClient{snapshot: models.KisAccountSnapshot{Holdings: []models.KisHoldingPosition{
		{Ticker: "TEST", Quantity: mustDecimal("1")}, {Ticker: "TEST", Quantity: mustDecimal("2")},
	}}}
	hlds := &mockSyncHoldingRepo{}
	svc := makeSyncSvc(bc, &mockSyncAccountRepo{}, hlds, stocks, &mockSyncGroupRepo{})
	if _, err := svc.SyncAccount(context.Background(), makeTestAccount(), "12345678", "01", false); err != nil {
		t.Fatal(err)
	}
	if len(hlds.created) != 1 || hlds.created[0].stockID != stocks.all[2].ID || hlds.created[0].quantity.String() != "3" {
		t.Fatalf("expected one holding with quantity 3, got %v", hlds.created)
	}
}

func TestSyncAccountRollsBackHoldingsOnCashFailure(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := t.Context()
	account, err := c.Accounts.Create(ctx, "sync", numeric.FromInt(100))
	if err != nil {
		t.Fatal(err)
	}
	group, err := c.Groups.Create(ctx, "fund", 100)
	if err != nil {
		t.Fatal(err)
	}
	stock, err := c.Stocks.Create(ctx, "OLD", group.ID)
	if err != nil {
		t.Fatal(err)
	}
	old, err := c.Holdings.Create(ctx, account.ID, stock.ID, numeric.FromInt(5))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.DB.ExecContext(ctx, `CREATE TRIGGER reject_cash BEFORE UPDATE OF cash_balance ON accounts
		BEGIN SELECT RAISE(ABORT, 'cash write failed'); END`); err != nil {
		t.Fatal(err)
	}
	client := &mockBalanceClient{snapshot: models.KisAccountSnapshot{
		CashBalance: numeric.FromInt(200),
		Holdings:    []models.KisHoldingPosition{{Ticker: "NEW", Quantity: numeric.FromInt(3)}},
	}}
	svc := services.NewKisAccountSyncService(c.Accounts, c.Holdings, c.Stocks, c.Groups, client, "")
	if _, err := svc.SyncAccount(ctx, account, "", "", false); err == nil || !strings.Contains(err.Error(), "cash write failed") {
		t.Fatalf("expected cash failure, got %v", err)
	}
	got, err := c.Holdings.ListByAccount(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != old.ID || !got[0].Quantity.Equal(old.Quantity.Decimal) {
		t.Fatalf("failed sync replaced original holding %s with %+v", old.ID, got)
	}

	if _, err := c.DB.ExecContext(ctx, "DROP TRIGGER reject_cash"); err != nil {
		t.Fatal(err)
	}
	// A second lot of the sold stock must also disappear on reconciliation.
	if _, err := c.Holdings.Create(ctx, account.ID, stock.ID, numeric.FromInt(2)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SyncAccount(ctx, account, "", "", false); err != nil {
		t.Fatal(err)
	}
	got, err = c.Holdings.ListByAccount(ctx, account.ID)
	if err != nil || len(got) != 1 || got[0].StockID == stock.ID || got[0].Quantity.String() != "3" {
		t.Fatalf("holdings after retry = %+v, err = %v", got, err)
	}
	updated, err := c.Accounts.GetByID(ctx, account.ID)
	if err != nil || updated == nil || updated.CashBalance.String() != "200" {
		t.Fatalf("account after retry = %+v, err = %v", updated, err)
	}
}

func TestSyncAccountRejectsSnapshotAfterAccountChange(t *testing.T) {
	c := newPortfolioContainer(t)
	ctx := t.Context()
	before, err := c.Accounts.Create(ctx, "original", numeric.FromInt(100))
	if err != nil {
		t.Fatal(err)
	}
	seq := int64(1)
	before.TossAccountSeq = &seq
	before, err = c.Accounts.Update(ctx, before)
	if err != nil {
		t.Fatal(err)
	}

	// Another command relinks the account while the first broker request is pending.
	changed := before
	other := int64(2)
	changed.TossAccountSeq = &other
	changed.Name = "replacement"
	if _, err := c.Accounts.Update(ctx, changed); err != nil {
		t.Fatal(err)
	}
	client := &mockBalanceClient{snapshot: models.KisAccountSnapshot{CashBalance: numeric.FromInt(500)}}
	svc := services.NewKisAccountSyncService(c.Accounts, c.Holdings, c.Stocks, c.Groups, client, "")
	if _, err := svc.SyncAccount(ctx, before, "1", "", false); err == nil {
		t.Error("accepted snapshot for the old account")
	}
	got, err := c.Accounts.GetByID(ctx, before.ID)
	if err != nil || got == nil || got.Name != changed.Name || got.CashBalance.String() != "100" {
		t.Fatalf("stale snapshot overwrote replacement account: %+v, %v", got, err)
	}
}

type duringClassification func()

func (f duringClassification) Classify(_, _ string) (string, string, error) {
	f()
	return "stock", "", nil
}

func TestSyncAccountProtectsNewerHoldingsDuringClassification(t *testing.T) {
	ctx := t.Context()
	c := newPortfolioContainer(t)
	account, err := c.Accounts.Create(ctx, "test", numeric.FromInt(100))
	if err != nil {
		t.Fatal(err)
	}
	group, err := c.Groups.Create(ctx, "test", 100)
	if err != nil {
		t.Fatal(err)
	}
	stock, err := c.Stocks.Create(ctx, "ABC", group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Holdings.Create(ctx, account.ID, stock.ID, numeric.FromInt(5)); err != nil {
		t.Fatal(err)
	}

	syncer := func(qty int64) *services.KisAccountSyncService {
		client := &mockBalanceClient{snapshot: models.KisAccountSnapshot{
			PreserveCashBalance: true,
			Holdings:            []models.KisHoldingPosition{{Ticker: stock.Ticker, Quantity: numeric.FromInt(qty)}},
		}}
		return services.NewKisAccountSyncService(c.Accounts, c.Holdings, c.Stocks, c.Groups, client, "")
	}
	older := syncer(5)
	older.SetClassifier(duringClassification(func() {
		// A newer sync finishes while the older one waits on the classifier.
		// Neither snapshot reports cash, so the account timestamp stays unchanged.
		if _, err := syncer(7).SyncAccount(ctx, account, "", "", false); err != nil {
			t.Fatal(err)
		}
	}))
	_, err = older.SyncAccount(ctx, account, "", "", false)
	if err == nil || !strings.Contains(err.Error(), "holdings changed") {
		t.Errorf("expected a stale snapshot error, got %v", err)
	}
	got, err := c.Holdings.ListByAccount(ctx, account.ID)
	if err != nil || len(got) != 1 || got[0].Quantity.String() != "7" {
		t.Fatalf("newer holding lost: got %+v, err %v", got, err)
	}
}
