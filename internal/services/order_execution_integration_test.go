package services_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/kadragon/portfolio-manager/internal/kis"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/services"
	"github.com/kadragon/portfolio-manager/internal/toss"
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
	client := &kis.DomesticOrderClient{Session: &kis.Session{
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
	}}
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

func TestOrderExecutionBrokerReplies(t *testing.T) {
	for _, tc := range []struct {
		name, broker, ticker string
		code                 int
		body, want           string
	}{
		{"bad gateway", "Toss", "069500", 502, "Bad Gateway", "unconfirmed"},
		{"timeout", "Toss", "069500", 504, "Gateway Timeout", "unconfirmed"},
		{"domestic gateway", "KIS", "069500", 502, "Bad Gateway", "unconfirmed"},
		{"overseas timeout", "KIS", "AAPL", 504, "Gateway Timeout", "unconfirmed"},
		{"lost", "Toss", "069500", 0, "", "unconfirmed"},
		{"truncated", "Toss", "069500", 200, "", "unconfirmed"},
		{"truncated rejection", "Toss", "069500", 403, "", "failed"},
		{"malformed", "Toss", "069500", 200, "{", "unconfirmed"},
		{"missing ID", "Toss", "069500", 200, `{"result":{}}`, "unconfirmed"},
		{"rejected", "Toss", "069500", 400, `{"error":{"code":"INVALID"}}`, "failed"},
		{"domestic", "KIS", "069500", 200, "{", "unconfirmed"},
		{"overseas", "KIS", "AAPL", 200, "{", "unconfirmed"},
		{"blank code", "KIS", "069500", 200, `{"rt_cd":" "}`, "unconfirmed"},
		{"padded success code", "KIS", "069500", 200, `{"rt_cd":" 0 "}`, "unconfirmed"},
		{"non-numeric code", "KIS", "069500", 200, `{"rt_cd":"OK"}`, "unconfirmed"},
		{"business error", "KIS", "069500", 200, `{"rt_cd":"1"}`, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			c := newPortfolioContainer(t)
			account, err := c.Accounts.Create(ctx, tc.broker, numeric.Zero)
			if err != nil {
				t.Fatal(err)
			}
			if tc.broker == "Toss" {
				seq := int64(123)
				account.TossAccountSeq = &seq
			} else {
				no := "12345678-01"
				account.KisAccountNo = &no
			}
			if _, err := c.Accounts.Update(ctx, account); err != nil {
				t.Fatal(err)
			}
			submissions := 0
			client := &http.Client{Transport: orderRoundTripper(func(r *http.Request) (*http.Response, error) {
				defer func() { _ = r.Body.Close() }()
				if r.URL.Path == "/oauth2/token" {
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"access_token":"test","token_type":"Bearer","expires_in":3600}`))}, nil
				}
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					t.Fatal(err)
				}
				submissions++
				if tc.code == 0 {
					return nil, io.ErrUnexpectedEOF
				}
				var body io.Reader = strings.NewReader(tc.body)
				if tc.body == "" {
					body = iotest.ErrReader(io.ErrUnexpectedEOF)
				}
				return &http.Response{StatusCode: tc.code, Body: io.NopCloser(body)}, nil
			})}
			store := &kis.MemoryTokenStore{}
			if err := store.Save("test", time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			session := &kis.Session{HTTP: client, BaseURL: "https://kis.example", Env: "demo", Manager: kis.NewTokenManager(store, nil, 0)}
			factory := func(*int64, string, string) (services.KISOrderClient, error) {
				return &kis.UnifiedOrderClient{
					Domestic: &kis.DomesticOrderClient{Session: session},
					Overseas: &kis.OverseasOrderClient{Session: session},
				}, nil
			}
			currency := "KRW"
			if tc.ticker == "AAPL" {
				currency = "USD"
			}
			svc := services.NewOrderExecutionService(c.Accounts, c.OrderExecutions, factory, toss.NewClient(client, "https://toss.example", "test", "test"))
			record, err := svc.PlaceOrder(ctx, account.Name, tc.ticker, "buy", 1, "", currency, "")
			if err != nil {
				t.Fatal(err)
			}
			rows, err := c.OrderExecutions.ListRecent(ctx, 2)
			if err != nil || submissions != 1 || len(rows) != 1 || rows[0].ID != record.ID || rows[0].Status != tc.want || record.Status != tc.want {
				t.Fatalf("want one %s order, got %d submissions, %+v, %v", tc.want, submissions, rows, err)
			}
			if tc.want == "unconfirmed" && !strings.Contains(rows[0].Message, tc.broker+" order history before retrying") {
				t.Fatal(rows[0].Message)
			}
		})
	}
}
