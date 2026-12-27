package kis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kadragon/portfolio-manager/internal/models"
)

// retryServer returns an httptest server that answers the auth refresh endpoint
// and fails the first resource call with EGW00123, then succeeds. okBody is the
// JSON returned on the successful retry.
func retryServer(t *testing.T, okBody string) (*httptest.Server, *TokenManager) {
	t.Helper()
	call := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/oauth2/token") {
			fmt.Fprintf(w, `{"access_token":"refreshed","expires_in":86400}`)
			return
		}
		call++
		if call == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintf(w, `{"msg_cd":"EGW00123","msg1":"token expired"}`)
			return
		}
		fmt.Fprint(w, okBody)
	}))
	t.Cleanup(srv.Close)

	store := &MemoryTokenStore{}
	_ = store.Save("old_token", time.Now().Add(24*time.Hour))
	auth := &AuthClient{HTTPClient: srv.Client(), BaseURL: srv.URL, AppKey: "k", AppSecret: "s"}
	return srv, NewTokenManager(store, auth, time.Minute)
}

func TestSessionPostRefreshesExpiredToken(t *testing.T) {
	srv, mgr := retryServer(t, `{"rt_cd":"0","result":"posted"}`)
	result, err := testSession(srv.Client(), srv.URL, "real", mgr).
		post(context.Background(), "/order", "TRID", map[string]string{"PDNO": "005930"})
	if err != nil {
		t.Fatalf("post retry: %v", err)
	}
	if result["result"] != "posted" {
		t.Errorf("result = %v, want 'posted' after retry", result)
	}
}

// An order must never be repeated beyond the one re-send that follows an
// expired-token rejection: not on a second expiry, and not on a rate limit.
func TestSessionPostResendLimit(t *testing.T) {
	for _, tc := range []struct {
		msgCd string
		want  int
	}{
		{"EGW00123", 2},
		{"EGW00201", 1},
	} {
		t.Run(tc.msgCd, func(t *testing.T) {
			calls := 0
			client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprintf(w, `{"rt_cd":"1","msg_cd":%q}`, tc.msgCd)
			}))
			_, err := testSession(client, baseURL, "real", makeManager(t, "tok")).
				post(context.Background(), "/order", "TRID", map[string]string{"x": "1"})
			if err == nil || !strings.Contains(err.Error(), tc.msgCd) {
				t.Errorf("err = %v, want %s", err, tc.msgCd)
			}
			if calls != tc.want {
				t.Errorf("order sent %d times, want %d", calls, tc.want)
			}
		})
	}
}

func TestSessionPostHTTP400(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"bad request"}`)
	}))
	_, err := testSession(client, baseURL, "real", makeManager(t, "tok")).
		post(context.Background(), "/order", "TRID", map[string]string{"x": "1"})
	if err == nil {
		t.Fatal("expected error on HTTP 400")
	}
}

// The order service interprets rt_cd itself, so a rejected order comes back as
// the raw reply, not as an error.
func TestSessionPostReturnsRawBusinessError(t *testing.T) {
	var gotHeader http.Header
	var gotBody map[string]string
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		fmt.Fprint(w, `{"rt_cd":"1","msg_cd":"ERR01"}`)
	}))
	result, err := testSession(client, baseURL, "real", makeManager(t, "tok")).
		post(context.Background(), "/order", "TRID", map[string]string{"PDNO": "005930"})
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	if result["rt_cd"] != "1" || result["msg_cd"] != "ERR01" {
		t.Errorf("result = %v, want the raw rejection", result)
	}
	if gotBody["PDNO"] != "005930" {
		t.Errorf("sent PDNO = %q, want 005930", gotBody["PDNO"])
	}
	if got := gotHeader.Get("content-type"); got != "application/json; charset=utf-8" {
		t.Errorf("content-type = %q", got)
	}
}

func TestSessionGetRefreshesExpiredToken(t *testing.T) {
	srv, mgr := retryServer(t, `{"result":"after_retry"}`)
	resp, err := testSession(srv.Client(), srv.URL, "real", mgr).get("/price", "TRID", nil, nil)
	if err != nil {
		t.Fatalf("get retry: %v", err)
	}
	if resp.data["result"] != "after_retry" {
		t.Errorf("data = %v, want 'after_retry'", resp.data)
	}
	if token, _ := mgr.GetToken(); token != "refreshed" {
		t.Errorf("cached token = %q, want refreshed", token)
	}
}

func TestSessionGetSendsHeadersAndParams(t *testing.T) {
	var got *http.Request
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("tr_cont", "M")
		fmt.Fprint(w, `{"rt_cd":"0"}`)
	}))
	resp, err := testSession(client, baseURL, "real", makeManager(t, "mytok")).
		get("/balance", "MYTRID", map[string]string{"q": "1"}, map[string]string{"tr_cont": "N"})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	for k, want := range map[string]string{
		"authorization": "Bearer mytok",
		"appkey":        "k",
		"appsecret":     "s",
		"tr_id":         "MYTRID",
		"custtype":      "P",
		"content-type":  "application/json",
		"tr_cont":       "N",
	} {
		if v := got.Header.Get(k); v != want {
			t.Errorf("header %q = %q, want %q", k, v, want)
		}
	}
	if q := got.URL.Query().Get("q"); q != "1" {
		t.Errorf("query q = %q, want 1", q)
	}
	if v := resp.header.Get("tr_cont"); v != "M" {
		t.Errorf("response tr_cont = %q, want M", v)
	}
}

func TestSessionGetReplyStatus(t *testing.T) {
	for _, tc := range []struct {
		name    string
		code    int
		body    string
		wantErr string // empty = accepted
	}{
		{"success", 200, `{"rt_cd":"0"}`, ""},
		{"absent rt_cd", 200, `{"output":{}}`, ""},
		{"empty rt_cd", 200, `{"rt_cd":""}`, ""},
		{"business error", 200, `{"rt_cd":"1","msg_cd":"ERR01","msg1":"rejected"}`, "KIS API error ERR01: rejected"},
		{"malformed", 200, `{`, "json unmarshal"},
		{"HTTP 400", 400, `{"error":"bad"}`, "KIS HTTP 400"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.code)
				fmt.Fprint(w, tc.body)
			}))
			_, err := testSession(client, baseURL, "real", makeManager(t, "tok")).get("/x", "TRID", nil, nil)
			if tc.wantErr == "" {
				if err != nil {
					t.Errorf("err = %v, want accepted", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

// rateLimitServer fails the first `failures` resource calls with EGW00201
// (per-second request limit exceeded), then answers okBody.
func rateLimitServer(t *testing.T, failures int, okBody string) (*httptest.Server, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls <= failures {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"rt_cd":"1","msg_cd":"EGW00201","msg1":"초당 거래건수를 초과하였습니다."}`)
			return
		}
		fmt.Fprint(w, okBody)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func shortenRateLimitBackoff(t *testing.T) {
	t.Helper()
	orig := rateLimitBackoff
	rateLimitBackoff = time.Millisecond
	t.Cleanup(func() { rateLimitBackoff = orig })
}

func TestSessionGetRateLimitRecovers(t *testing.T) {
	shortenRateLimitBackoff(t)
	srv, calls := rateLimitServer(t, 2, `{"result":"ok"}`)
	resp, err := testSession(srv.Client(), srv.URL, "real", makeManager(t, "tok")).get("/price", "TRID", nil, nil)
	if err != nil {
		t.Fatalf("get after rate limit: %v", err)
	}
	if resp.data["result"] != "ok" {
		t.Errorf("data = %v, want 'ok'", resp.data)
	}
	if *calls != 3 {
		t.Errorf("calls = %d, want 3", *calls)
	}
}

func TestSessionGetRateLimitGivesUp(t *testing.T) {
	shortenRateLimitBackoff(t)
	srv, calls := rateLimitServer(t, 100, `{"result":"ok"}`)
	_, err := testSession(srv.Client(), srv.URL, "real", makeManager(t, "tok")).get("/price", "TRID", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "EGW00201") {
		t.Fatalf("err = %v, want EGW00201 error after retries exhausted", err)
	}
	if want := rateLimitMaxRetries + 1; *calls != want {
		t.Errorf("calls = %d, want %d", *calls, want)
	}
}

// A token that expires between balance pages must not turn the continuation
// request back into a first-page request.
func TestBalancePaginationKeepsContinuationAcrossTokenRefresh(t *testing.T) {
	var trConts []string
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trConts = append(trConts, r.Header.Get("tr_cont"))
		switch len(trConts) {
		case 1:
			w.Header().Set("tr_cont", "M")
			fmt.Fprint(w, `{"rt_cd":"0","output1":[],"ctx_area_fk100":"fk","ctx_area_nk100":"nk"}`)
			return
		case 2:
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"msg_cd":"EGW00123"}`)
			return
		}
		fmt.Fprint(w, `{"rt_cd":"0","output1":[]}`)
	}))
	bc := &DomesticBalanceClient{Session: testSession(client, baseURL, "real", makeManager(t, "tok"))}
	if _, err := bc.FetchAccountSnapshot("12345678", "01"); err != nil {
		t.Fatalf("FetchAccountSnapshot: %v", err)
	}
	if want := []string{"", "N", "N"}; !slices.Equal(trConts, want) {
		t.Errorf("tr_cont per request = %q, want %q", trConts, want)
	}
}

func TestSessionPostDoesNotReplayRedirect(t *testing.T) {
	calls := 0
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			http.Redirect(w, r, "/next", http.StatusTemporaryRedirect)
			return
		}
		fmt.Fprint(w, `{"rt_cd":"0"}`)
	}))
	_, err := testSession(client, baseURL, "real", makeManager(t, "tok")).
		post(t.Context(), "/order", "TRID", map[string]string{"PDNO": "005930"})
	if calls != 1 || !errors.Is(err, models.ErrOrderOutcomeUnknown) {
		t.Fatalf("got %d requests, err %v, want one request and unknown outcome", calls, err)
	}
}
