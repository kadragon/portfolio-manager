package services_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kadragon/portfolio-manager/internal/kis"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/services"
)

type orderRoundTripper func(*http.Request) (*http.Response, error)

func (f orderRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestOrderExecutionService_PlaceOrder_KISTimeoutAfterSubmission(t *testing.T) {
	assertKISUnconfirmedSubmission(t, context.DeadlineExceeded)
}

func TestOrderExecutionService_PlaceOrder_KISConnectionLostAfterSubmission(t *testing.T) {
	assertKISUnconfirmedSubmission(t, io.ErrUnexpectedEOF)
}

func assertKISUnconfirmedSubmission(t *testing.T, transportErr error) {
	t.Helper()
	ctx := context.Background()
	c := newPortfolioContainer(t)
	account, err := c.Accounts.Create(ctx, "ISA", numeric.Zero)
	if err != nil {
		t.Fatal(err)
	}
	accountNo := "12345678-01"
	account.KisAccountNo = &accountNo
	if _, err := c.Accounts.Update(ctx, account); err != nil {
		t.Fatal(err)
	}
	store := &kis.MemoryTokenStore{}
	if err := store.Save("test", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	submissions := 0
	client := &kis.DomesticOrderClient{
		HTTP: &http.Client{Transport: orderRoundTripper(func(r *http.Request) (*http.Response, error) {
			defer func() { _ = r.Body.Close() }()
			body, err := io.ReadAll(r.Body)
			if err != nil || r.Method != http.MethodPost || !strings.Contains(string(body), `"PDNO":"069500"`) {
				t.Fatalf("unexpected order request: %s %s, %v", r.Method, body, err)
			}
			submissions++
			return nil, transportErr
		})},
		BaseURL: "https://kis.example",
		Env:     "demo",
		Manager: kis.NewTokenManager(store, nil, 0),
	}
	factory := func(*int64, string, string) (services.KISOrderClient, error) { return client, nil }

	record, err := services.NewOrderExecutionService(c.Accounts, c.OrderExecutions, factory, nil).
		PlaceOrder(ctx, "ISA", "069500", "buy", 10, "", "KRW", "")
	if err != nil || record.Status != "unconfirmed" || !strings.Contains(record.Message, "before retrying") {
		t.Fatalf("expected an unconfirmed order requiring verification, got %+v, %v", record, err)
	}
	records, err := c.OrderExecutions.ListRecent(ctx, 2)
	if err != nil || submissions != 1 || len(records) != 1 || records[0].ID != record.ID || records[0].Status != "unconfirmed" || records[0].AccountID == nil || *records[0].AccountID != account.ID || records[0].AccountName != account.Name {
		t.Fatalf("expected one unconfirmed recorded submission, got %d submissions and %+v, %v", submissions, records, err)
	}
}
