package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

type fakeAccountLister struct {
	accounts []models.Account
	err      error
}

func (f *fakeAccountLister) ListAll(ctx context.Context) ([]models.Account, error) {
	return f.accounts, f.err
}

type fakeExecutionRecorder struct {
	calls []models.OrderExecutionRecord
	err   error
}

func (f *fakeExecutionRecorder) Create(_ context.Context, record models.OrderExecutionRecord) (models.OrderExecutionRecord, error) {
	if f.err != nil {
		return models.OrderExecutionRecord{}, f.err
	}
	f.calls = append(f.calls, record)
	record.ID = uuidx.New()
	return record, nil
}

type fakeKISOrderClient struct {
	resp        map[string]any
	err         error
	calledPrice string
}

func (f *fakeKISOrderClient) PlaceOrder(ctx context.Context, ticker, side string, quantity int, exchange, price string) (map[string]any, error) {
	f.calledPrice = price
	return f.resp, f.err
}

type fakeTossOrderClient struct {
	calledSeq    string
	calledIntent models.OrderIntent
	resp         map[string]any
	err          error
}

func (f *fakeTossOrderClient) PlaceOrder(ctx context.Context, accountSeq string, intent models.OrderIntent) (map[string]any, error) {
	f.calledSeq = accountSeq
	f.calledIntent = intent
	return f.resp, f.err
}

func ptrInt64OES(v int64) *int64 { return &v }
func ptrStr(v string) *string    { return &v }

func kisAccount(name string, keyID *int64) models.Account {
	return models.Account{ID: uuidx.New(), Name: name, KisAccountNo: ptrStr("12345678-01"), KisAPIKeyID: keyID}
}

func tossAccount(name string, seq int64) models.Account {
	return models.Account{ID: uuidx.New(), Name: name, TossAccountSeq: &seq}
}

func TestOrderExecutionService_PlaceOrder_RoutesKISWithParsedCANO(t *testing.T) {
	acct := kisAccount("ISA", ptrInt64OES(2))
	accounts := &fakeAccountLister{accounts: []models.Account{acct}}
	executions := &fakeExecutionRecorder{}

	var gotKeyID *int64
	var gotCano, gotAcntPrdtCd string
	kisClient := &fakeKISOrderClient{resp: map[string]any{"rt_cd": "0"}}
	factory := func(keyID *int64, cano, acntPrdtCd string) (KISOrderClient, error) {
		gotKeyID, gotCano, gotAcntPrdtCd = keyID, cano, acntPrdtCd
		return kisClient, nil
	}

	svc := NewOrderExecutionService(accounts, executions, factory, nil)
	record, err := svc.PlaceOrder(context.Background(), "ISA", "069500", "buy", 10, "", "KRW", "")
	if err != nil {
		t.Fatalf("PlaceOrder returned error: %v", err)
	}
	if gotKeyID == nil || *gotKeyID != 2 {
		t.Errorf("factory keyID = %v, want 2", gotKeyID)
	}
	if gotCano != "12345678" || gotAcntPrdtCd != "01" {
		t.Errorf("factory cano/acntPrdtCd = %q/%q, want 12345678/01", gotCano, gotAcntPrdtCd)
	}
	if record.Status != "success" {
		t.Errorf("record.Status = %q, want success", record.Status)
	}
	if len(executions.calls) != 1 {
		t.Fatalf("expected 1 execution recorded, got %d", len(executions.calls))
	}
}

func TestOrderExecutionService_PlaceOrder_RoutesToss(t *testing.T) {
	acct := tossAccount("TOSS", 42)
	accounts := &fakeAccountLister{accounts: []models.Account{acct}}
	executions := &fakeExecutionRecorder{}
	toss := &fakeTossOrderClient{resp: map[string]any{"result": map[string]any{"orderId": "abc"}}}

	svc := NewOrderExecutionService(accounts, executions, nil, toss)
	record, err := svc.PlaceOrder(context.Background(), "TOSS", "AAPL", "sell", 3, "", "USD", "")
	if err != nil {
		t.Fatalf("PlaceOrder returned error: %v", err)
	}
	if toss.calledSeq != "42" {
		t.Errorf("toss called with accountSeq = %q, want 42", toss.calledSeq)
	}
	if toss.calledIntent.Ticker != "AAPL" || toss.calledIntent.Side != "sell" || toss.calledIntent.Quantity != 3 {
		t.Errorf("toss intent = %+v, unexpected", toss.calledIntent)
	}
	if record.Status != "success" {
		t.Errorf("record.Status = %q, want success", record.Status)
	}
}

func TestOrderExecutionService_PlaceOrder_NormalizesTickerCase(t *testing.T) {
	acct := tossAccount("TOSS", 42)
	accounts := &fakeAccountLister{accounts: []models.Account{acct}}
	executions := &fakeExecutionRecorder{}
	toss := &fakeTossOrderClient{resp: map[string]any{"result": map[string]any{"orderId": "abc"}}}

	svc := NewOrderExecutionService(accounts, executions, nil, toss)
	if _, err := svc.PlaceOrder(context.Background(), "TOSS", " aapl ", "sell", 3, "", "USD", ""); err != nil {
		t.Fatalf("PlaceOrder returned error: %v", err)
	}
	if toss.calledIntent.Ticker != "AAPL" {
		t.Errorf("toss intent ticker = %q, want AAPL", toss.calledIntent.Ticker)
	}
	if len(executions.calls) != 1 || executions.calls[0].Ticker != "AAPL" {
		t.Fatalf("recorded execution ticker not normalized: %+v", executions.calls)
	}
}

func TestOrderExecutionService_PlaceOrder_BlankTicker(t *testing.T) {
	accounts := &fakeAccountLister{accounts: []models.Account{tossAccount("TOSS", 42)}}
	executions := &fakeExecutionRecorder{}
	toss := &fakeTossOrderClient{}
	svc := NewOrderExecutionService(accounts, executions, nil, toss)
	_, err := svc.PlaceOrder(t.Context(), "TOSS", "   ", "sell", 3, "", "USD", "")
	if err == nil || toss.calledSeq != "" || len(executions.calls) != 0 {
		t.Fatalf("blank ticker: err=%v, broker account=%q, executions=%v", err, toss.calledSeq, executions.calls)
	}
}

func TestOrderExecutionService_PlaceOrder_UnknownAccount(t *testing.T) {
	accounts := &fakeAccountLister{accounts: []models.Account{kisAccount("ISA", nil)}}
	svc := NewOrderExecutionService(accounts, &fakeExecutionRecorder{}, nil, nil)
	_, err := svc.PlaceOrder(context.Background(), "NOPE", "069500", "buy", 1, "", "KRW", "")
	if err == nil {
		t.Fatal("expected error for unknown account, got nil")
	}
}

func TestOrderExecutionService_PlaceOrder_AmbiguousAccount(t *testing.T) {
	accounts := &fakeAccountLister{accounts: []models.Account{
		kisAccount("ISA 연금", nil),
		kisAccount("ISA 중개형", nil),
	}}
	svc := NewOrderExecutionService(accounts, &fakeExecutionRecorder{}, nil, nil)
	_, err := svc.PlaceOrder(context.Background(), "ISA", "069500", "buy", 1, "", "KRW", "")
	if err == nil {
		t.Fatal("expected ambiguous-match error, got nil")
	}
}

func TestOrderExecutionService_PlaceOrder_NoBrokerLinked(t *testing.T) {
	accounts := &fakeAccountLister{accounts: []models.Account{{ID: uuidx.New(), Name: "연금저축"}}}
	svc := NewOrderExecutionService(accounts, &fakeExecutionRecorder{}, nil, nil)
	_, err := svc.PlaceOrder(context.Background(), "연금저축", "069500", "buy", 1, "", "KRW", "")
	if err == nil {
		t.Fatal("expected error for account with no broker link, got nil")
	}
}

func TestOrderExecutionService_PlaceOrder_RejectsWhitespaceCollision(t *testing.T) {
	for _, tc := range []struct{ kisName, tossName, query string }{
		{"ISA", "ISA ", "ISA "},
		{"isa", " ISA ", "ISA"},
		{"ISA", "isa ", "ISA"},
	} {
		t.Run(tc.kisName+"/"+tc.tossName, func(t *testing.T) {
			accounts := &fakeAccountLister{accounts: []models.Account{
				kisAccount(tc.kisName, nil),
				tossAccount(tc.tossName, 43),
			}}
			executions := &fakeExecutionRecorder{}
			factory := func(_ *int64, _, _ string) (KISOrderClient, error) {
				return &fakeKISOrderClient{resp: map[string]any{"rt_cd": "0"}}, nil
			}
			toss := &fakeTossOrderClient{}
			svc := NewOrderExecutionService(accounts, executions, factory, toss)

			_, err := svc.PlaceOrder(context.Background(), tc.query, "069500", "buy", 1, "", "KRW", "")
			if err == nil || !strings.Contains(err.Error(), "is ambiguous") {
				t.Errorf("want ambiguity error, got %v", err)
			}
			if len(executions.calls) != 0 || toss.calledSeq != "" {
				t.Fatal("an ambiguous account must be rejected before placing an order")
			}
		})
	}
}

func TestOrderExecutionService_PlaceOrder_KISFailureStillRecorded(t *testing.T) {
	acct := kisAccount("ISA", nil)
	accounts := &fakeAccountLister{accounts: []models.Account{acct}}
	executions := &fakeExecutionRecorder{}
	kisClient := &fakeKISOrderClient{resp: map[string]any{"rt_cd": "1", "msg1": "잔고부족"}}
	factory := func(keyID *int64, cano, acntPrdtCd string) (KISOrderClient, error) { return kisClient, nil }

	svc := NewOrderExecutionService(accounts, executions, factory, nil)
	record, err := svc.PlaceOrder(context.Background(), "ISA", "069500", "buy", 10, "", "KRW", "")
	if err != nil {
		t.Fatalf("PlaceOrder returned error: %v", err)
	}
	if record.Status != "failed" || record.Message != "잔고부족" {
		t.Errorf("record = %+v, want status=failed message=잔고부족", record)
	}
}

func TestOrderExecutionService_PlaceOrder_TransportErrorStillRecorded(t *testing.T) {
	acct := kisAccount("ISA", nil)
	accounts := &fakeAccountLister{accounts: []models.Account{acct}}
	executions := &fakeExecutionRecorder{}
	kisClient := &fakeKISOrderClient{err: errors.New("network timeout")}
	factory := func(keyID *int64, cano, acntPrdtCd string) (KISOrderClient, error) { return kisClient, nil }

	svc := NewOrderExecutionService(accounts, executions, factory, nil)
	record, err := svc.PlaceOrder(context.Background(), "ISA", "069500", "buy", 10, "", "KRW", "")
	if err != nil {
		t.Fatalf("PlaceOrder returned error: %v", err)
	}
	if record.Status != "failed" || record.Message != "network timeout" {
		t.Errorf("record = %+v, want status=failed message=network timeout", record)
	}
}

func TestOrderExecutionService_PlaceOrder_InvalidSideOrQuantity(t *testing.T) {
	accounts := &fakeAccountLister{accounts: []models.Account{kisAccount("ISA", nil)}}
	svc := NewOrderExecutionService(accounts, &fakeExecutionRecorder{}, nil, nil)
	if _, err := svc.PlaceOrder(context.Background(), "ISA", "069500", "hold", 1, "", "KRW", ""); err == nil || !strings.Contains(err.Error(), "side must be buy or sell") {
		t.Errorf("expected invalid side error, got %v", err)
	}
	if _, err := svc.PlaceOrder(context.Background(), "ISA", "069500", "buy", 0, "", "KRW", ""); err == nil || !strings.Contains(err.Error(), "quantity must be positive") {
		t.Errorf("expected non-positive quantity error, got %v", err)
	}
}

func TestOrderExecutionService_PlaceOrder_EmptyAccountNameRejected(t *testing.T) {
	// An empty account name must never resolve — substring matching would
	// otherwise treat every account name as "containing" "" and pick one
	// (or error ambiguous) essentially at random.
	accounts := &fakeAccountLister{accounts: []models.Account{kisAccount("ISA", nil)}}
	svc := NewOrderExecutionService(accounts, &fakeExecutionRecorder{}, nil, nil)
	if _, err := svc.PlaceOrder(context.Background(), "   ", "069500", "buy", 1, "", "KRW", ""); err == nil {
		t.Fatal("expected error for blank account name, got nil")
	}
}

func TestOrderExecutionService_PlaceOrder_UnlinkedAccountNeverRoutesToKIS(t *testing.T) {
	// Regression guard: an account with neither TossAccountSeq nor
	// KisAccountNo must always hit the "not linked" error, never a KIS
	// client — there is no "default account" fallback to silently route
	// through. A nil kisFactory here means any accidental KIS-branch call
	// panics instead of passing quietly.
	accounts := &fakeAccountLister{accounts: []models.Account{{ID: uuidx.New(), Name: "연금저축", KisAPIKeyID: ptrInt64OES(1)}}}
	svc := NewOrderExecutionService(accounts, &fakeExecutionRecorder{}, nil, nil)
	_, err := svc.PlaceOrder(context.Background(), "연금저축", "069500", "buy", 1, "", "KRW", "")
	if err == nil {
		t.Fatal("expected 'not linked to KIS or Toss' error, got nil")
	}
}

func TestOrderExecutionService_PlaceOrder_PersistFailureStillReportsOutcome(t *testing.T) {
	acct := kisAccount("ISA", nil)
	accounts := &fakeAccountLister{accounts: []models.Account{acct}}
	executions := &fakeExecutionRecorder{err: errors.New("db locked")}
	kisClient := &fakeKISOrderClient{resp: map[string]any{"rt_cd": "0"}}
	factory := func(keyID *int64, cano, acntPrdtCd string) (KISOrderClient, error) { return kisClient, nil }

	svc := NewOrderExecutionService(accounts, executions, factory, nil)
	record, err := svc.PlaceOrder(context.Background(), "ISA", "069500", "buy", 10, "", "KRW", "")
	if err != nil {
		t.Fatalf("PlaceOrder returned error: %v (order succeeded — losing that fact risks a duplicate resubmission)", err)
	}
	if record.Status != "success" {
		t.Errorf("record.Status = %q, want success (the order itself succeeded)", record.Status)
	}
	if !strings.Contains(record.Message, "db locked") {
		t.Errorf("record.Message = %q, want it to mention the persist failure", record.Message)
	}
}

func TestOrderExecutionService_UnconfirmedOrderWhenAuditWriteFails(t *testing.T) {
	accounts := &fakeAccountLister{accounts: []models.Account{tossAccount("TOSS", 42)}}
	executions := &fakeExecutionRecorder{err: errors.New("db locked")}
	toss := &fakeTossOrderClient{err: models.ErrOrderOutcomeUnknown}
	svc := NewOrderExecutionService(accounts, executions, nil, toss)
	record, err := svc.PlaceOrder(t.Context(), "TOSS", "AAPL", "sell", 3, "", "USD", "")
	if record.CreatedAt.IsZero() {
		t.Fatal("unpersisted result lost the time needed to reconcile the order")
	}
	if err != nil || record.Status != "unconfirmed" || !strings.Contains(record.Message, "Toss order history before retrying") || !strings.Contains(record.Message, "db locked") {
		t.Fatalf("expected reconciliation advice and audit warning, got %+v, %v", record, err)
	}
}

func TestOrderExecutionService_PlaceOrder_LimitPriceReachesKIS(t *testing.T) {
	acct := kisAccount("ISA", nil)
	accounts := &fakeAccountLister{accounts: []models.Account{acct}}
	kisClient := &fakeKISOrderClient{resp: map[string]any{"rt_cd": "0"}}
	factory := func(keyID *int64, cano, acntPrdtCd string) (KISOrderClient, error) { return kisClient, nil }

	executions := &fakeExecutionRecorder{}
	svc := NewOrderExecutionService(accounts, executions, factory, nil)
	record, err := svc.PlaceOrder(context.Background(), "ISA", "069500", "buy", 10, "", "KRW", "27470")
	if err != nil {
		t.Fatalf("PlaceOrder returned error: %v", err)
	}
	if kisClient.calledPrice != "27470" {
		t.Errorf("KIS client received price = %q, want 27470", kisClient.calledPrice)
	}
	// A -price order must be persisted as a limit order carrying its price, so
	// it is distinguishable from a market order after the fact.
	if len(executions.calls) != 1 {
		t.Fatalf("expected 1 execution recorded, got %d", len(executions.calls))
	}
	call := executions.calls[0]
	if call.OrderType != "limit" {
		t.Errorf("recorded order_type = %q, want limit", call.OrderType)
	}
	if call.Price == nil || call.Price.String() != "27470" {
		t.Errorf("recorded price = %v, want 27470", call.Price)
	}
	if record.OrderType != "limit" || record.Price == nil {
		t.Errorf("returned record order_type/price = %q/%v, want limit/27470", record.OrderType, record.Price)
	}
}

func TestOrderExecutionService_PlaceOrder_MarketOrderPersistsType(t *testing.T) {
	acct := kisAccount("ISA", nil)
	accounts := &fakeAccountLister{accounts: []models.Account{acct}}
	kisClient := &fakeKISOrderClient{resp: map[string]any{"rt_cd": "0"}}
	factory := func(keyID *int64, cano, acntPrdtCd string) (KISOrderClient, error) { return kisClient, nil }

	executions := &fakeExecutionRecorder{}
	svc := NewOrderExecutionService(accounts, executions, factory, nil)
	record, err := svc.PlaceOrder(context.Background(), "ISA", "069500", "buy", 10, "", "KRW", "")
	if err != nil {
		t.Fatalf("PlaceOrder returned error: %v", err)
	}
	if len(executions.calls) != 1 {
		t.Fatalf("expected 1 execution recorded, got %d", len(executions.calls))
	}
	call := executions.calls[0]
	if call.OrderType != "market" {
		t.Errorf("recorded order_type = %q, want market", call.OrderType)
	}
	if call.Price != nil {
		t.Errorf("recorded price = %v, want nil for market order", call.Price)
	}
	if record.OrderType != "market" || record.Price != nil {
		t.Errorf("returned record order_type/price = %q/%v, want market/nil", record.OrderType, record.Price)
	}
}

func TestOrderExecutionService_PlaceOrder_InvalidLimitPriceRejected(t *testing.T) {
	// A malformed or non-positive -price must be rejected before any broker
	// call, so a typo can't be spent as a live order attempt. A nil kisFactory
	// means any accidental broker-branch call would panic instead of passing.
	acct := kisAccount("ISA", nil)
	accounts := &fakeAccountLister{accounts: []models.Account{acct}}
	svc := NewOrderExecutionService(accounts, &fakeExecutionRecorder{}, nil, nil)
	for _, bad := range []string{"abc", "0", "-5", "1O0"} {
		if _, err := svc.PlaceOrder(context.Background(), "ISA", "069500", "buy", 10, "", "KRW", bad); err == nil {
			t.Errorf("expected error for invalid price %q, got nil", bad)
		}
	}
}

func TestOrderExecutionService_PlaceOrder_TossPassesLimitPrice(t *testing.T) {
	acct := tossAccount("TOSS", 42)
	accounts := &fakeAccountLister{accounts: []models.Account{acct}}
	executions := &fakeExecutionRecorder{}
	toss := &fakeTossOrderClient{resp: map[string]any{"result": map[string]any{"orderId": "abc"}}}

	svc := NewOrderExecutionService(accounts, executions, nil, toss)
	record, err := svc.PlaceOrder(context.Background(), "TOSS", "310970", "buy", 3, "", "KRW", "34760")
	if err != nil {
		t.Fatalf("PlaceOrder returned error: %v", err)
	}
	if toss.calledIntent.LimitPrice != "34760" {
		t.Errorf("toss intent LimitPrice = %q, want 34760", toss.calledIntent.LimitPrice)
	}
	if record.OrderType != "limit" {
		t.Errorf("record.OrderType = %q, want limit", record.OrderType)
	}
}

func TestOrderAccountNameCase(t *testing.T) {
	svc := NewOrderExecutionService(&fakeAccountLister{accounts: []models.Account{{Name: "ISA-2"}, {Name: " ISA\t"}}}, &fakeExecutionRecorder{}, nil, nil)
	ctx := context.Background()
	if got, err := svc.ResolveAccount(ctx, " isa "); err != nil || got.Name != " ISA\t" {
		t.Fatalf("got %q, %v", got.Name, err)
	}
	if _, err := svc.ResolveAccount(ctx, "sa"); err == nil || err.Error() != "account name \"sa\" is ambiguous, matches: ISA-2,  ISA\t" {
		t.Fatalf("unexpected ambiguity: %v", err)
	}
}

func TestOrderAccountNameCaseVariantsAmbiguous(t *testing.T) {
	svc := NewOrderExecutionService(&fakeAccountLister{accounts: []models.Account{{Name: "ISA"}, {Name: "isa"}}}, &fakeExecutionRecorder{}, nil, nil)
	if _, err := svc.ResolveAccount(context.Background(), "Isa"); err == nil || err.Error() != `account name "Isa" is ambiguous, matches: ISA, isa` {
		t.Fatalf("want ambiguity error, got %v", err)
	}
}

func TestClassifyOrderResult(t *testing.T) {
	for _, tc := range []struct {
		name   string
		broker models.Broker
		raw    map[string]any
		err    error
		status string
	}{
		{"kis ok", models.BrokerKIS, map[string]any{"rt_cd": "0"}, nil, "success"},
		{"kis business error", models.BrokerKIS, map[string]any{"rt_cd": "1", "msg1": "잔고부족"}, nil, "failed"},
		{"kis empty body", models.BrokerKIS, map[string]any{}, nil, "unconfirmed"},
		{"kis nil body", models.BrokerKIS, nil, nil, "unconfirmed"},
		{"kis numeric rt_cd", models.BrokerKIS, map[string]any{"rt_cd": float64(0)}, nil, "unconfirmed"},
		{"kis pre-submission timeout", models.BrokerKIS, nil, context.DeadlineExceeded, "failed"},
		{"toss ok without rt_cd", models.BrokerToss, map[string]any{"orderId": "x"}, nil, "success"},
		{"toss error", models.BrokerToss, nil, errors.New("boom"), "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, msg := classifyOrderResult(tc.broker, tc.raw, tc.err)
			if status != tc.status {
				t.Fatalf("status = %q (%q), want %q", status, msg, tc.status)
			}
			if status != "success" && msg == "" {
				t.Fatalf("%s result has empty message", status)
			}
		})
	}
}

func TestOrderExecutionService_PlaceOrder_AccountUUID(t *testing.T) {
	first := tossAccount("ISA", 123)
	second := tossAccount("ISA", 456)
	accounts := &fakeAccountLister{accounts: []models.Account{first, second}}
	client := &fakeTossOrderClient{resp: map[string]any{"orderId": "test"}}
	svc := NewOrderExecutionService(accounts, &fakeExecutionRecorder{}, nil, client)
	if _, err := svc.PlaceOrder(context.Background(), second.ID.String(), "QQQ", "buy", 1, "", "USD", ""); err != nil {
		t.Fatal(err)
	}
	if client.calledSeq != "456" || client.calledIntent.AccountID != second.ID {
		t.Fatalf("order routed to seq %q and account %s", client.calledSeq, client.calledIntent.AccountID)
	}
}

func TestOrderExecutionService_PlaceOrder_RejectsUUIDNameCollision(t *testing.T) {
	idMatch := tossAccount("TOSS", 123)
	nameMatch := tossAccount(idMatch.ID.String(), 456)
	accounts := &fakeAccountLister{accounts: []models.Account{idMatch, nameMatch}}
	client := &fakeTossOrderClient{}
	svc := NewOrderExecutionService(accounts, &fakeExecutionRecorder{}, nil, client)

	_, err := svc.PlaceOrder(context.Background(), nameMatch.Name, "QQQ", "buy", 1, "", "USD", "")
	if err == nil || !strings.Contains(err.Error(), "ambiguous") || client.calledSeq != "" {
		t.Fatalf("expected ambiguity without placing an order, got seq %q and error %v", client.calledSeq, err)
	}
	if _, err := svc.PlaceOrder(context.Background(), idMatch.ID.Hex(), "QQQ", "buy", 1, "", "USD", ""); err != nil || client.calledSeq != "123" {
		t.Fatalf("expected explicit selection via hex UUID, got seq %q and error %v", client.calledSeq, err)
	}
}
