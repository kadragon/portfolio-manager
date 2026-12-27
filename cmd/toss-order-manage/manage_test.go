package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/toss"
)

// captureStdout must not run in a parallel test: it swaps os.Stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = stdout }()
	fn()
	_ = w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestRunManageOrder(t *testing.T) {
	const (
		getOrder       = "GET /api/v1/orders/O1 "
		getConditional = "GET /api/v1/conditional-orders/C1 "
	)
	first := toss.ConditionRequest{OrderSide: "SELL", TriggerPrice: "100", OrderPrice: "99"}
	second := &toss.ConditionRequest{OrderSide: "SELL", TriggerPrice: "90", OrderPrice: "89"}

	for _, tt := range []struct {
		action      string
		flags       orderFlags
		lookup      string // request that fetches the current order; empty if none
		mutation    string // request sent only with -yes
		wantPreview []string
		wantResult  string
		lookupErr   string
		unknownErr  string
	}{
		{
			action:      "modify",
			flags:       orderFlags{orderID: "O1", orderType: " limit ", quantity: " 5 ", price: " 101.5 "},
			lookup:      getOrder,
			mutation:    `POST /api/v1/orders/O1/modify {"orderType":"LIMIT","quantity":"5","price":"101.5"}`,
			wantPreview: []string{`"currentOrder"`, `"quantity": "50"`, `"proposedChange"`, `"quantity": "5"`},
			wantResult:  "{\n  \"orderId\": \"NEW\"\n}\n",
			lookupErr:   "look up current order before modify: ",
			unknownErr:  "modify order: ",
		},
		{
			action:      "modify",
			flags:       orderFlags{orderID: "O1", orderType: " limit ", quantity: " 5 ", price: " 101.5 ", confirmHighValueOrder: true},
			lookup:      getOrder,
			mutation:    `POST /api/v1/orders/O1/modify {"orderType":"LIMIT","quantity":"5","price":"101.5","confirmHighValueOrder":true}`,
			wantPreview: []string{`"currentOrder"`, `"quantity": "50"`, `"proposedChange"`, `"quantity": "5"`, `"confirmHighValueOrder": true`},
			wantResult:  "{\n  \"orderId\": \"NEW\"\n}\n",
			lookupErr:   "look up current order before modify: ",
			unknownErr:  "modify order: ",
		},
		{
			action:      "cancel",
			flags:       orderFlags{orderID: "O1"},
			lookup:      getOrder,
			mutation:    `POST /api/v1/orders/O1/cancel {}`,
			wantPreview: []string{`"currentOrder"`, `"quantity": "50"`},
			wantResult:  "{\n  \"orderId\": \"NEW\"\n}\n",
			lookupErr:   "look up current order before cancel: ",
			unknownErr:  "cancel order: ",
		},
		{
			action:      "create-conditional",
			flags:       orderFlags{symbol: " abc ", condType: "oco", quantity: " 5 ", orderType: "limit", expireDate: " 2030-01-01 ", clientOrderID: " k ", first: first, second: second, confirmHighValueOrder: true},
			mutation:    `POST /api/v1/conditional-orders {"symbol":"ABC","type":"OCO","quantity":"5","orderType":"LIMIT","clientOrderId":"k","expireDate":"2030-01-01","first":{"orderSide":"SELL","triggerPrice":"100","orderPrice":"99"},"second":{"orderSide":"SELL","triggerPrice":"90","orderPrice":"89"},"confirmHighValueOrder":true}`,
			wantPreview: []string{`"request"`, `"symbol": "ABC"`, `"triggerPrice": "90"`},
			wantResult:  "{\n  \"conditionalOrderId\": \"NEW\",\n  \"clientOrderId\": null\n}\n",
			unknownErr:  "create conditional order: ",
		},
		{
			action:      "modify-conditional",
			flags:       orderFlags{conditionalOrderID: "C1", condType: "single", quantity: " 5 ", orderType: "limit", expireDate: " 2030-01-01 ", first: first},
			lookup:      getConditional,
			mutation:    `POST /api/v1/conditional-orders/C1/modify {"type":"SINGLE","quantity":"5","orderType":"LIMIT","expireDate":"2030-01-01","first":{"orderSide":"SELL","triggerPrice":"100","orderPrice":"99"}}`,
			wantPreview: []string{`"currentConditionalOrder"`, `"quantity": "50"`, `"proposedChange"`, `"quantity": "5"`},
			wantResult:  "{\n  \"conditionalOrderId\": \"NEW\"\n}\n",
			lookupErr:   "look up current conditional order before modify: ",
			unknownErr:  "modify conditional order: ",
		},
		{
			action:      "modify-conditional",
			flags:       orderFlags{conditionalOrderID: "C1", condType: "OCO", quantity: "5", orderType: "LIMIT", expireDate: "2030-01-01", first: first, second: second},
			lookup:      getConditional,
			mutation:    `POST /api/v1/conditional-orders/C1/modify {"type":"OCO","quantity":"5","orderType":"LIMIT","expireDate":"2030-01-01","first":{"orderSide":"SELL","triggerPrice":"100","orderPrice":"99"},"second":{"orderSide":"SELL","triggerPrice":"90","orderPrice":"89"}}`,
			wantPreview: []string{`"proposedChange"`, `"second"`, `"triggerPrice": "90"`, `"orderPrice": "89"`},
			wantResult:  "{\n  \"conditionalOrderId\": \"NEW\"\n}\n",
			lookupErr:   "look up current conditional order before modify: ",
			unknownErr:  "modify conditional order: ",
		},
		{
			action:      "cancel-conditional",
			flags:       orderFlags{conditionalOrderID: "C1"},
			lookup:      getConditional,
			mutation:    "DELETE /api/v1/conditional-orders/C1 ",
			wantPreview: []string{`"currentConditionalOrder"`, `"quantity": "50"`},
			wantResult:  "conditional order C1 canceled\n",
			lookupErr:   "look up current conditional order before cancel: ",
			unknownErr:  "cancel conditional order: ",
		},
	} {
		const validLookup = `{"result":{"orderId":"O1","conditionalOrderId":"C1","symbol":"ABC","quantity":"50"}}`
		// run drives the action against a fake server that answers lookups and
		// mutations with the given statuses; status 0 drops the reply.
		run := func(t *testing.T, yes bool, lookupStatus, mutationStatus int, lookupBody string) (calls []string, stdout string, err error) {
			t.Helper()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/oauth2/token" {
					fmt.Fprint(w, `{"access_token":"test","token_type":"Bearer","expires_in":3600}`)
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read body: %v", err)
				}
				calls = append(calls, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(body)))
				if got := r.Header.Get("X-Tossinvest-Account"); got != "7" {
					t.Errorf("account header on %s = %q, want 7", r.URL.Path, got)
				}
				switch {
				case r.Method == http.MethodGet:
					w.WriteHeader(lookupStatus)
					fmt.Fprint(w, lookupBody)
				case mutationStatus == 0:
					panic(http.ErrAbortHandler)
				case r.Method == http.MethodDelete && mutationStatus == http.StatusOK:
					w.WriteHeader(http.StatusNoContent)
				default:
					w.WriteHeader(mutationStatus)
					fmt.Fprint(w, `{"result":{"orderId":"NEW","conditionalOrderId":"NEW"}}`)
				}
			}))
			defer server.Close()
			client := toss.NewClient(server.Client(), server.URL, "test", "test")
			f := tt.flags
			f.yes = yes
			stdout = captureStdout(t, func() {
				err = runManageOrder(t.Context(), client, tt.action, "TOSS", "7", f)
			})
			return calls, stdout, err
		}
		checkCalls := func(t *testing.T, got []string, want ...string) {
			t.Helper()
			var expected []string
			for _, call := range want {
				if call != "" {
					expected = append(expected, strings.TrimSpace(call))
				}
			}
			if !slices.Equal(got, expected) {
				t.Errorf("calls = %q, want %q", got, expected)
			}
		}

		t.Run(tt.action+" preview", func(t *testing.T) {
			calls, stdout, err := run(t, false, http.StatusOK, http.StatusOK, validLookup)
			if err != nil {
				t.Fatal(err)
			}
			checkCalls(t, calls, tt.lookup)
			for _, want := range append(tt.wantPreview, "[DRY RUN] action="+tt.action+" account=TOSS accountSeq=7\n") {
				if !strings.Contains(stdout, want) {
					t.Errorf("preview lacks %q:\n%s", want, stdout)
				}
			}
		})
		t.Run(tt.action+" confirmed", func(t *testing.T) {
			calls, stdout, err := run(t, true, http.StatusOK, http.StatusOK, validLookup)
			if err != nil {
				t.Fatal(err)
			}
			checkCalls(t, calls, tt.lookup, tt.mutation)
			if stdout != tt.wantResult {
				t.Errorf("stdout = %q, want %q", stdout, tt.wantResult)
			}
		})
		t.Run(tt.action+" unknown outcome", func(t *testing.T) {
			calls, stdout, err := run(t, true, http.StatusOK, 0, validLookup)
			guidance := "; check Toss order history before retrying"
			if strings.HasSuffix(tt.action, "-conditional") {
				guidance = "; check the Toss conditional order list and order history before retrying"
			}
			if err == nil || !strings.HasPrefix(err.Error(), tt.unknownErr) || !strings.HasSuffix(err.Error(), guidance) {
				t.Errorf("error = %v, want prefix %q and suffix %q", err, tt.unknownErr, guidance)
			}
			checkCalls(t, calls, tt.lookup, tt.mutation)
			if stdout != "" {
				t.Errorf("stdout = %q, want none", stdout)
			}
		})
		if tt.lookup == "" {
			continue
		}
		for _, yes := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s failed lookup yes=%t", tt.action, yes), func(t *testing.T) {
				calls, stdout, err := run(t, yes, http.StatusNotFound, http.StatusOK, validLookup)
				if err == nil || !strings.HasPrefix(err.Error(), tt.lookupErr) {
					t.Errorf("error = %v, want prefix %q", err, tt.lookupErr)
				}
				checkCalls(t, calls, tt.lookup)
				if stdout != "" {
					t.Errorf("stdout = %q, want none", stdout)
				}
			})
			for _, lookupBody := range []string{`{"result":null}`, `{"result":{"orderId":"other","conditionalOrderId":"other"}}`} {
				t.Run(fmt.Sprintf("%s invalid lookup yes=%t", tt.action, yes), func(t *testing.T) {
					calls, stdout, err := run(t, yes, http.StatusOK, http.StatusOK, lookupBody)
					if err == nil || !strings.HasPrefix(err.Error(), tt.lookupErr) || stdout != "" {
						t.Errorf("got err %v, stdout %q, want lookup failure for %s", err, stdout, lookupBody)
					}
					checkCalls(t, calls, tt.lookup)
				})
			}
		}
	}
}
