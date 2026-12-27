package kis

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kadragon/portfolio-manager/internal/datex"
)

// ---------- helpers ----------

func makeManager(t *testing.T, token string) *TokenManager {
	t.Helper()
	store := &MemoryTokenStore{}
	_ = store.Save(token, time.Now().Add(24*time.Hour))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"access_token":"refreshed","expires_in":86400}`)
	}))
	t.Cleanup(srv.Close)
	auth := &AuthClient{HTTPClient: srv.Client(), BaseURL: srv.URL, AppKey: "k", AppSecret: "s"}
	return NewTokenManager(store, auth, time.Minute)
}

func makeClient(t *testing.T, handler http.Handler) (*http.Client, string) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv.Client(), srv.URL
}

func testSession(client *http.Client, baseURL, env string, mgr *TokenManager) *Session {
	return &Session{
		HTTP: client, BaseURL: baseURL,
		AppKey: "k", AppSecret: "s", CustType: "P", Env: env,
		Manager: mgr,
	}
}

func TestIsDomesticTicker(t *testing.T) {
	cases := []struct {
		ticker   string
		domestic bool
	}{
		{"005930", true}, // Samsung Electronics
		{"0052D0", true}, // 6-char domestic ETF
		{"AAPL", false},
		{"TSLA", false},
		{"VOO", false},
		{"", false},
		{"1234567", false}, // 7 chars
	}
	for _, tc := range cases {
		if got := IsDomesticTicker(tc.ticker); got != tc.domestic {
			t.Errorf("IsDomesticTicker(%q) = %v, want %v", tc.ticker, got, tc.domestic)
		}
	}
}

func TestIsTokenExpiredError(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   bool
	}{
		{500, `{"msg_cd":"EGW00123","msg1":"token expired"}`, true},
		{500, `{"msg_cd":"OTHER","msg1":"other error"}`, false},
		{200, `{"msg_cd":"EGW00123"}`, false}, // must be 500
		{500, `not json`, false},
	}
	for _, tc := range cases {
		got := IsTokenExpiredError(tc.status, []byte(tc.body))
		if got != tc.want {
			t.Errorf("IsTokenExpiredError(%d, %q) = %v, want %v", tc.status, tc.body, got, tc.want)
		}
	}
}

func TestIsRateLimitError(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   bool
	}{
		{500, `{"rt_cd":"1","msg_cd":"EGW00201","msg1":"초당 거래건수를 초과하였습니다."}`, true},
		{500, `{"msg_cd":"EGW00123"}`, false},
		{200, `{"msg_cd":"EGW00201"}`, false}, // must be 500
		{500, `not json`, false},
	}
	for _, tc := range cases {
		if got := IsRateLimitError(tc.status, []byte(tc.body)); got != tc.want {
			t.Errorf("IsRateLimitError(%d, %q) = %v, want %v", tc.status, tc.body, got, tc.want)
		}
	}
}

func TestParseKoreaPrice(t *testing.T) {
	data := []byte(`{
		"output": {
			"stck_code": "005930",
			"hts_kor_isnm": "삼성전자",
			"stck_prpr": "74000"
		}
	}`)
	q := ParseKoreaPrice(data, "005930")
	if q.Symbol != "005930" {
		t.Errorf("Symbol = %q, want 005930", q.Symbol)
	}
	if q.Name != "삼성전자" {
		t.Errorf("Name = %q, want 삼성전자", q.Name)
	}
	if q.Price != 74000 {
		t.Errorf("Price = %v, want 74000", q.Price)
	}
	if q.Currency != "KRW" {
		t.Errorf("Currency = %q, want KRW", q.Currency)
	}
}

func TestParseKoreaPriceArrayOutput(t *testing.T) {
	// KIS sometimes returns output as an array
	data := []byte(`{"output":[{"stck_code":"005930","hts_kor_isnm":"삼성전자","stck_prpr":"74000"}]}`)
	q := ParseKoreaPrice(data, "005930")
	if q.Price != 74000 {
		t.Errorf("Price from array output = %v, want 74000", q.Price)
	}
}

func TestParseKoreaPriceFallbackSymbol(t *testing.T) {
	// stck_code absent → use fallback symbol
	data := []byte(`{"output":{"hts_kor_isnm":"삼성전자","stck_prpr":"74000"}}`)
	q := ParseKoreaPrice(data, "FALLBACK")
	if q.Symbol != "FALLBACK" {
		t.Errorf("Symbol fallback = %q, want FALLBACK", q.Symbol)
	}
}

func TestParseUSPrice(t *testing.T) {
	data := []byte(`{
		"output": {
			"symbol": "AAPL",
			"name": "Apple Inc.",
			"last": "195.89"
		}
	}`)
	q := ParseUSPrice(data, "AAPL", "NASD")
	if q.Symbol != "AAPL" {
		t.Errorf("Symbol = %q, want AAPL", q.Symbol)
	}
	if q.Name != "Apple Inc." {
		t.Errorf("Name = %q, want Apple Inc.", q.Name)
	}
	if q.Price != 195.89 {
		t.Errorf("Price = %v, want 195.89", q.Price)
	}
	if q.Currency != "USD" {
		t.Errorf("Currency = %q, want USD", q.Currency)
	}
	if q.Exchange != "NASD" {
		t.Errorf("Exchange = %q, want NASD", q.Exchange)
	}
}

func TestParseUSPriceNameFallback(t *testing.T) {
	// name key absent, falls back through the key list
	data := []byte(`{"output":{"symbol":"TSLA","prdt_name":"Tesla Inc","last":"250.00"}}`)
	q := ParseUSPrice(data, "TSLA", "NASD")
	if q.Name != "Tesla Inc" {
		t.Errorf("Name fallback = %q, want Tesla Inc", q.Name)
	}
}

func TestParseUSPriceSymbolFallbacks(t *testing.T) {
	// symbol → symb → rsym → fallback
	data := []byte(`{"output":{"symb":"VOO","last":"420.00"}}`)
	q := ParseUSPrice(data, "VOO", "NYSE")
	if q.Symbol != "VOO" {
		t.Errorf("Symbol from symb = %q, want VOO", q.Symbol)
	}

	data2 := []byte(`{"output":{"rsym":"VTI","last":"200.00"}}`)
	q2 := ParseUSPrice(data2, "VTI", "NYSE")
	if q2.Symbol != "VTI" {
		t.Errorf("Symbol from rsym = %q, want VTI", q2.Symbol)
	}
}

func TestTrIDForEnv(t *testing.T) {
	cases := []struct {
		env    string
		wantID string
		wantOK bool
	}{
		{"real", "REAL_ID", true},
		{"prod", "REAL_ID", true},
		{"REAL", "REAL_ID", true},
		{"real/extra", "REAL_ID", true},
		{"demo", "DEMO_ID", true},
		{"vps", "DEMO_ID", true},
		{"paper", "DEMO_ID", true},
		{"unknown", "", false},
	}
	for _, tc := range cases {
		got, err := TrIDForEnv(tc.env, "REAL_ID", "DEMO_ID")
		if tc.wantOK && err != nil {
			t.Errorf("TrIDForEnv(%q) unexpected error: %v", tc.env, err)
		}
		if !tc.wantOK && err == nil {
			t.Errorf("TrIDForEnv(%q) expected error, got %q", tc.env, got)
		}
		if tc.wantOK && got != tc.wantID {
			t.Errorf("TrIDForEnv(%q) = %q, want %q", tc.env, got, tc.wantID)
		}
	}
}

func TestPrioritizedExchanges(t *testing.T) {
	cases := []struct {
		preferred string
		wantFirst string
	}{
		{"NASD", "NASD"},
		{"NYSE", "NYSE"},
		{"AMEX", "AMEX"},
		{"", "NASD"},
		{"UNKNOWN", "NASD"}, // fallback to default order
		// Legacy short-form codes (pre-migration stocks.exchange values) must normalize
		// to canonical before matching, not fall through to the NASD default.
		{"AMS", "AMEX"},
		{"NAS", "NASD"},
		{"NYS", "NYSE"},
	}
	for _, tc := range cases {
		got := prioritizedExchanges(tc.preferred)
		if len(got) == 0 || got[0] != tc.wantFirst {
			t.Errorf("prioritizedExchanges(%q)[0] = %q, want %q (full=%v)", tc.preferred, got[0], tc.wantFirst, got)
		}
	}
}

// ---------- token.go ----------

func TestMemoryTokenStoreSaveLoad(t *testing.T) {
	store := &MemoryTokenStore{}

	// empty store returns nil
	got, err := store.Load()
	if err != nil || got != nil {
		t.Fatalf("empty Load() = %v, %v; want nil, nil", got, err)
	}

	expiry := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := store.Save("tok123", expiry); err != nil {
		t.Fatalf("Save: %v", err)
	}
	td, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if td.Token != "tok123" {
		t.Errorf("Token = %q, want tok123", td.Token)
	}
	if !td.ExpiresAt.Equal(expiry) {
		t.Errorf("ExpiresAt = %v, want %v", td.ExpiresAt, expiry)
	}
}

func TestFileTokenStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token.json")
	store := NewFileTokenStore(path)

	// nonexistent → nil
	got, err := store.Load()
	if err != nil || got != nil {
		t.Fatalf("nonexistent Load() = %v, %v; want nil, nil", got, err)
	}

	expiry := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	if err := store.Save("file_tok", expiry); err != nil {
		t.Fatalf("Save: %v", err)
	}

	td, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if td.Token != "file_tok" {
		t.Errorf("Token = %q, want file_tok", td.Token)
	}
	// Round-trip through KST; compare Unix second
	if td.ExpiresAt.Unix() != expiry.Unix() {
		t.Errorf("ExpiresAt unix = %d, want %d", td.ExpiresAt.Unix(), expiry.Unix())
	}
}

func TestFileTokenStoreLoadPythonFormat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "py_token.json")
	// Python-style naive datetime string
	raw := `{"token":"pytok","expires_at":"2026-01-03 13:21:44"}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewFileTokenStore(path)
	td, err := store.Load()
	if err != nil {
		t.Fatalf("Load python format: %v", err)
	}
	if td.Token != "pytok" {
		t.Errorf("Token = %q, want pytok", td.Token)
	}
}

func TestParseTokenTime(t *testing.T) {
	cases := []struct {
		input   string
		wantErr bool
	}{
		{"2026-01-03T13:21:44+09:00", false}, // RFC3339 with offset
		{"2026-01-03T13:21:44Z", false},      // RFC3339 UTC
		{"2026-01-03T13:21:44", false},       // naive ISO
		{"2026-01-03 13:21:44", false},       // Python naive
		{"not-a-date", true},
	}
	for _, tc := range cases {
		_, err := parseTokenTime(tc.input)
		if tc.wantErr && err == nil {
			t.Errorf("parseTokenTime(%q) expected error", tc.input)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("parseTokenTime(%q) unexpected error: %v", tc.input, err)
		}
	}
}

// ---------- auth.go ----------

func TestAuthClientRequestAccessTokenHappy(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth2/tokenP" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		fmt.Fprintf(w, `{"access_token":"tok123","expires_in":86400}`)
	}))
	auth := &AuthClient{HTTPClient: client, BaseURL: baseURL, AppKey: "k", AppSecret: "s"}
	td, err := auth.RequestAccessToken()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if td.Token != "tok123" {
		t.Errorf("Token = %q, want tok123", td.Token)
	}
	if td.ExpiresAt.IsZero() {
		t.Error("ExpiresAt should not be zero")
	}
}

func TestAuthClientRequestAccessTokenHTTP400(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":"bad request"}`)
	}))
	auth := &AuthClient{HTTPClient: client, BaseURL: baseURL, AppKey: "k", AppSecret: "s"}
	_, err := auth.RequestAccessToken()
	if err == nil {
		t.Fatal("expected error for HTTP 400")
	}
}

func TestAuthClientRequestAccessTokenExpiredField(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"access_token":"tok_exp","access_token_token_expired":"2026-01-03 13:21:44"}`)
	}))
	auth := &AuthClient{HTTPClient: client, BaseURL: baseURL, AppKey: "k", AppSecret: "s"}
	td, err := auth.RequestAccessToken()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if td.Token != "tok_exp" {
		t.Errorf("Token = %q, want tok_exp", td.Token)
	}
	if td.ExpiresAt.IsZero() {
		t.Error("ExpiresAt should not be zero when expires field provided")
	}
}

func TestAuthClientRequestAccessTokenInvalidJSON(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `not json`)
	}))
	auth := &AuthClient{HTTPClient: client, BaseURL: baseURL, AppKey: "k", AppSecret: "s"}
	_, err := auth.RequestAccessToken()
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

// ---------- token_manager.go ----------

func TestTokenManagerGetTokenCacheEmpty(t *testing.T) {
	callCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		fmt.Fprintf(w, `{"access_token":"fresh_tok","expires_in":86400}`)
	}))
	t.Cleanup(srv.Close)

	store := &MemoryTokenStore{}
	auth := &AuthClient{HTTPClient: srv.Client(), BaseURL: srv.URL, AppKey: "k", AppSecret: "s"}
	mgr := NewTokenManager(store, auth, time.Minute)

	tok, err := mgr.GetToken()
	if err != nil {
		t.Fatalf("GetToken: %v", err)
	}
	if tok != "fresh_tok" {
		t.Errorf("token = %q, want fresh_tok", tok)
	}
	if callCount != 1 {
		t.Errorf("auth calls = %d, want 1", callCount)
	}
}

func TestTokenManagerGetTokenCacheHit(t *testing.T) {
	callCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		fmt.Fprintf(w, `{"access_token":"refreshed","expires_in":86400}`)
	}))
	t.Cleanup(srv.Close)

	store := &MemoryTokenStore{}
	_ = store.Save("cached_tok", time.Now().Add(24*time.Hour))
	auth := &AuthClient{HTTPClient: srv.Client(), BaseURL: srv.URL, AppKey: "k", AppSecret: "s"}
	mgr := NewTokenManager(store, auth, time.Minute)

	tok, err := mgr.GetToken()
	if err != nil {
		t.Fatalf("GetToken: %v", err)
	}
	if tok != "cached_tok" {
		t.Errorf("token = %q, want cached_tok", tok)
	}
	if callCount != 0 {
		t.Errorf("auth calls = %d, want 0 (should use cache)", callCount)
	}
}

func TestTokenManagerGetTokenWithinSkew(t *testing.T) {
	callCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		fmt.Fprintf(w, `{"access_token":"new_tok","expires_in":86400}`)
	}))
	t.Cleanup(srv.Close)

	store := &MemoryTokenStore{}
	// Token expires in 30 seconds, skew is 1 minute → should refresh
	_ = store.Save("expiring_tok", time.Now().Add(30*time.Second))
	auth := &AuthClient{HTTPClient: srv.Client(), BaseURL: srv.URL, AppKey: "k", AppSecret: "s"}
	mgr := NewTokenManager(store, auth, time.Minute)

	tok, err := mgr.GetToken()
	if err != nil {
		t.Fatalf("GetToken: %v", err)
	}
	if tok != "new_tok" {
		t.Errorf("token = %q, want new_tok", tok)
	}
	if callCount != 1 {
		t.Errorf("auth calls = %d, want 1 (should refresh within skew)", callCount)
	}
}

func TestTokenManagerRefreshToken(t *testing.T) {
	callCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		fmt.Fprintf(w, `{"access_token":"forced_refresh","expires_in":86400}`)
	}))
	t.Cleanup(srv.Close)

	store := &MemoryTokenStore{}
	_ = store.Save("valid_tok", time.Now().Add(24*time.Hour))
	auth := &AuthClient{HTTPClient: srv.Client(), BaseURL: srv.URL, AppKey: "k", AppSecret: "s"}
	mgr := NewTokenManager(store, auth, time.Minute)

	tok, err := mgr.RefreshToken()
	if err != nil {
		t.Fatalf("RefreshToken: %v", err)
	}
	if tok != "forced_refresh" {
		t.Errorf("token = %q, want forced_refresh", tok)
	}
	if callCount != 1 {
		t.Errorf("auth calls = %d, want 1", callCount)
	}
}

// ---------- domestic_price.go ----------

func TestDomesticPriceClientFetchCurrentPrice(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output":{"stck_code":"005930","hts_kor_isnm":"삼성전자","stck_prpr":"74000"}}`)
	}))
	mgr := makeManager(t, "test_tok")
	pc := &DomesticPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	q, err := pc.FetchCurrentPrice("J", "005930")
	if err != nil {
		t.Fatalf("FetchCurrentPrice: %v", err)
	}
	if q.Symbol != "005930" {
		t.Errorf("Symbol = %q, want 005930", q.Symbol)
	}
	if q.Price != 74000 {
		t.Errorf("Price = %v, want 74000", q.Price)
	}
}

func TestDomesticPriceClientFetchHistoricalClose(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output2":[{"stck_bsop_date":"20240101","stck_clpr":"73000"}]}`)
	}))
	mgr := makeManager(t, "test_tok")
	pc := &DomesticPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	price, err := pc.FetchHistoricalClose("005930", datex.New(2024, 1, 1))
	if err != nil {
		t.Fatalf("FetchHistoricalClose: %v", err)
	}
	if price != 73000.0 {
		t.Errorf("price = %v, want 73000.0", price)
	}
}

func TestParseDomesticHistoricalExactMatch(t *testing.T) {
	data := []byte(`{"output2":[{"stck_bsop_date":"20240101","stck_clpr":"73000"},{"stck_bsop_date":"20231231","stck_clpr":"72000"}]}`)
	price := parseDomesticHistorical(data, "20240101")
	if price != 73000.0 {
		t.Errorf("price = %v, want 73000.0", price)
	}
}

// A date the market did not trade on has no row of its own. Answering with another
// day's close would make price sync store it under the holiday (#227).
func TestParseDomesticHistoricalNoMatchReturnsZero(t *testing.T) {
	cases := map[string]string{
		"earlier rows only": `{"output2":[{"stck_bsop_date":"20231229","stck_clpr":"72000"},{"stck_bsop_date":"20231228","stck_clpr":"71000"}]}`,
		"output key":        `{"output":[{"stck_bsop_date":"20231229","stck_clpr":"72000"}]}`,
		"single object":     `{"output2":{"stck_bsop_date":"20231229","stck_clpr":"72000"}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if price := parseDomesticHistorical([]byte(body), "20240101"); price != 0 {
				t.Errorf("price = %v, want 0", price)
			}
		})
	}
}

func TestParseDomesticHistoricalSingleObjectMatch(t *testing.T) {
	data := []byte(`{"output2":{"stck_bsop_date":"20240102","stck_clpr":"73000"}}`)
	if price := parseDomesticHistorical(data, "20240102"); price != 73000.0 {
		t.Errorf("price = %v, want 73000.0", price)
	}
}

func TestParseDomesticHistoricalEmpty(t *testing.T) {
	data := []byte(`{"output2":[]}`)
	price := parseDomesticHistorical(data, "20240101")
	if price != 0 {
		t.Errorf("price = %v, want 0", price)
	}
}

func TestParseDomesticHistoricalRange(t *testing.T) {
	data := []byte(`{"output2":[{"stck_bsop_date":"20240103","stck_clpr":"75000"},{"stck_bsop_date":"20240102","stck_clpr":"74500"},{"stck_bsop_date":"20240101","stck_clpr":"74000"}]}`)
	points := parseDomesticHistoricalRange(data)
	if len(points) != 3 {
		t.Fatalf("len(points) = %d, want 3", len(points))
	}
	if points[0].Date.ISO() != "2024-01-03" || points[0].Price != 75000 {
		t.Errorf("points[0] = %+v, want date 2024-01-03 price 75000", points[0])
	}
}

func TestParseDomesticHistoricalRangeFallsBackToOutput(t *testing.T) {
	data := []byte(`{"output":[{"stck_bsop_date":"20240101","stck_clpr":"74000"}]}`)
	points := parseDomesticHistoricalRange(data)
	if len(points) != 1 || points[0].Price != 74000 {
		t.Errorf("points = %+v, want single 74000 point", points)
	}
}

// A dated row without a usable close must stay visible: dropping it would make the
// session look like a market closure.
func TestParseHistoricalRangeKeepsDatedRowWithoutClose(t *testing.T) {
	for name, points := range map[string][]HistoricalPoint{
		"domestic": parseDomesticHistoricalRange([]byte(`{"output2":[{"stck_bsop_date":"20240102","stck_clpr":""},{"stck_bsop_date":"","stck_clpr":"1"}]}`)),
		"overseas": parseOverseasHistoricalRange([]byte(`{"output2":[{"xymd":"20240102","clos":""},{"xymd":"","clos":"1"}]}`)),
	} {
		if len(points) != 1 || points[0].Date.ISO() != "2024-01-02" || points[0].Price != 0 {
			t.Errorf("%s points = %+v, want only 2024-01-02 with price 0", name, points)
		}
	}
}

func TestParseDomesticHistoricalRangeEmpty(t *testing.T) {
	data := []byte(`{"output2":[]}`)
	points := parseDomesticHistoricalRange(data)
	if len(points) != 0 {
		t.Errorf("len(points) = %d, want 0", len(points))
	}
}

func TestDomesticPriceClientFetchHistoricalRange(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output2":[{"stck_bsop_date":"20240102","stck_clpr":"74500"},{"stck_bsop_date":"20240101","stck_clpr":"74000"}]}`)
	}))
	mgr := makeManager(t, "test_tok")
	pc := &DomesticPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	points, err := pc.FetchHistoricalRange("005930", datex.New(2024, 1, 1), datex.New(2024, 1, 2))
	if err != nil {
		t.Fatalf("FetchHistoricalRange: %v", err)
	}
	if len(points) != 2 {
		t.Fatalf("len(points) = %d, want 2", len(points))
	}
}

func TestDomesticPriceClientFetchHistoricalRangeReturnsErrorOnRtCdNonZero(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"rt_cd":"1","msg_cd":"ERR01","msg1":"invalid ticker"}`)
	}))
	mgr := makeManager(t, "test_tok")
	pc := &DomesticPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	_, err := pc.FetchHistoricalRange("BADTICKER", datex.New(2024, 1, 1), datex.New(2024, 1, 2))
	if err == nil {
		t.Fatal("FetchHistoricalRange: want error on rt_cd != 0, got nil")
	}
}

// ---------- domestic_balance.go ----------

func TestRaiseBizError(t *testing.T) {
	errData := map[string]any{"rt_cd": "1", "msg_cd": "ERR01", "msg1": "error message"}
	if err := raiseBizError(errData); err == nil {
		t.Error("expected error for rt_cd=1")
	}

	okData := map[string]any{"rt_cd": "0", "msg_cd": "OK", "msg1": "success"}
	if err := raiseBizError(okData); err != nil {
		t.Errorf("expected nil for rt_cd=0, got: %v", err)
	}

	emptyData := map[string]any{}
	if err := raiseBizError(emptyData); err != nil {
		t.Errorf("expected nil for empty data, got: %v", err)
	}
}

func TestParseCashBalance(t *testing.T) {
	mustParse := func(row map[string]any) string {
		t.Helper()
		balance, _, err := parseCashBalance(row)
		if err != nil {
			t.Fatal(err)
		}
		return balance.String()
	}

	// prvs_rcdl_excc_amt (D+2) wins over all other keys
	row0 := map[string]any{"prvs_rcdl_excc_amt": "400000", "dnca_tot_amt": "500000", "ord_psbl_cash": "300000"}
	got0 := mustParse(row0)
	if got0 != "400000" {
		t.Errorf("prvs_rcdl_excc_amt key: got %v, want 400000", got0)
	}

	// prvs_rcdl_excc_amt = "0" → returns 0 (real zero balance, terminates chain)
	row0b := map[string]any{"prvs_rcdl_excc_amt": "0", "dnca_tot_amt": "500000"}
	got0b := mustParse(row0b)
	if got0b != "0" {
		t.Errorf("prvs_rcdl_excc_amt=0 key: got %v, want 0", got0b)
	}

	// prvs_rcdl_excc_amt = "" → skips, falls through to dnca_tot_amt
	rowEmptyStr := map[string]any{"prvs_rcdl_excc_amt": "", "dnca_tot_amt": "500000"}
	gotEmptyStr := mustParse(rowEmptyStr)
	if gotEmptyStr != "500000" {
		t.Errorf("prvs_rcdl_excc_amt empty string: got %v, want 500000", gotEmptyStr)
	}

	// prvs_rcdl_excc_amt = nil → skips, falls through to dnca_tot_amt
	rowNil := map[string]any{"prvs_rcdl_excc_amt": nil, "dnca_tot_amt": "500000"}
	gotNil := mustParse(rowNil)
	if gotNil != "500000" {
		t.Errorf("prvs_rcdl_excc_amt nil: got %v, want 500000", gotNil)
	}

	// prvs_rcdl_excc_amt absent → falls back to dnca_tot_amt
	row := map[string]any{"dnca_tot_amt": "500000", "ord_psbl_cash": "300000"}
	got := mustParse(row)
	if got != "500000" {
		t.Errorf("dnca_tot_amt fallback: got %v, want 500000", got)
	}

	// dnca_tot_amt = "0" → returns 0 (key-existence wins)
	row2 := map[string]any{"dnca_tot_amt": "0", "ord_psbl_cash": "300000"}
	got2 := mustParse(row2)
	if got2 != "0" {
		t.Errorf("dnca_tot_amt=0 key: got %v, want 0", got2)
	}

	// ord_psbl_cash fallback
	row3 := map[string]any{"ord_psbl_cash": "200000"}
	got3 := mustParse(row3)
	if got3 != "200000" {
		t.Errorf("ord_psbl_cash fallback: got %v, want 200000", got3)
	}

	// tot_dnca_amt fallback
	row4 := map[string]any{"tot_dnca_amt": "100000"}
	got4 := mustParse(row4)
	if got4 != "100000" {
		t.Errorf("tot_dnca_amt fallback: got %v, want 100000", got4)
	}

	// No key → zero
	row5 := map[string]any{"other_key": "999"}
	got5 := mustParse(row5)
	if got5 != "0" {
		t.Errorf("no key: got %v, want 0", got5)
	}
}

func TestFetchAccountSnapshotRejectsMalformedNumbers(t *testing.T) {
	for _, tc := range []struct{ field, qty, cash string }{
		{"hldg_qty", "unknown", "100"},
		{"hldg_qty", "", "100"},
		{"prvs_rcdl_excc_amt", "5", "unknown"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"rt_cd":"0",
					"output1":[{"pdno":"005930","hldg_qty":"10"},{"pdno":"000660","hldg_qty":%q}],
					"output2":[{"prvs_rcdl_excc_amt":%q,"dnca_tot_amt":"500"}]}`, tc.qty, tc.cash)
			}))
			bc := &DomesticBalanceClient{Session: testSession(client, baseURL, "real", makeManager(t, "tok"))}
			snap, err := bc.FetchAccountSnapshot("12345678", "01")
			if err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("want %s error, got %v with %d holdings and cash %s", tc.field, err, len(snap.Holdings), snap.CashBalance)
			}
		})
	}
}

func TestFetchAccountSnapshotSinglePage(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// tr_cont header absent → single page
		fmt.Fprintf(w, `{
			"rt_cd":"0",
			"output1":[
				{"pdno":"005930","hldg_qty":"10","prdt_name":"삼성전자"},
				{"pdno":"000660","hldg_qty":"5","prdt_name":"SK하이닉스"}
			],
			"output2":[{"dnca_tot_amt":"1000000"}]
		}`)
	}))
	mgr := makeManager(t, "tok")
	bc := &DomesticBalanceClient{Session: testSession(client, baseURL, "real", mgr)}
	snap, err := bc.FetchAccountSnapshot("12345678", "01")
	if err != nil {
		t.Fatalf("FetchAccountSnapshot: %v", err)
	}
	if snap.CashBalance.String() != "1000000" {
		t.Errorf("CashBalance = %v, want 1000000", snap.CashBalance)
	}
	if snap.CashBalanceKRW == nil || snap.CashBalanceKRW.String() != "1000000" ||
		snap.CashBalanceUSD == nil || !snap.CashBalanceUSD.IsZero() {
		t.Errorf("currency cash = KRW %v USD %v, want KRW 1000000 USD 0",
			snap.CashBalanceKRW, snap.CashBalanceUSD)
	}
	if len(snap.Holdings) != 2 {
		t.Fatalf("holdings count = %d, want 2", len(snap.Holdings))
	}
	// sorted by ticker
	if snap.Holdings[0].Ticker != "000660" {
		t.Errorf("Holdings[0].Ticker = %q, want 000660", snap.Holdings[0].Ticker)
	}
}

func TestFetchAccountSnapshotPaginated(t *testing.T) {
	callCount := 0
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		if callCount == 1 {
			w.Header().Set("tr_cont", "M")
			fmt.Fprintf(w, `{
				"rt_cd":"0",
				"output1":[{"pdno":"005930","hldg_qty":"10","prdt_name":"삼성전자"}],
				"output2":[{"dnca_tot_amt":"500000"}],
				"ctx_area_fk100":"fk_value",
				"ctx_area_nk100":"nk_value"
			}`)
			return
		}
		// second page: no tr_cont header
		fmt.Fprintf(w, `{
			"rt_cd":"0",
			"output1":[{"pdno":"000660","hldg_qty":"5","prdt_name":"SK하이닉스"}],
			"output2":[{"dnca_tot_amt":"1000000"}]
		}`)
	}))
	mgr := makeManager(t, "tok")
	bc := &DomesticBalanceClient{Session: testSession(client, baseURL, "real", mgr)}
	snap, err := bc.FetchAccountSnapshot("12345678", "01")
	if err != nil {
		t.Fatalf("FetchAccountSnapshot paginated: %v", err)
	}
	if len(snap.Holdings) != 2 {
		t.Fatalf("holdings count = %d, want 2", len(snap.Holdings))
	}
	if callCount != 2 {
		t.Errorf("page calls = %d, want 2", callCount)
	}
}

func TestFetchAccountSnapshotFollowsFirstAndMiddle(t *testing.T) {
	pages := []struct{ header, ticker, qty string }{
		{"F", "005930", "10"},
		{"M", "000660", "5"},
		{"E", "005930", "2"},
	}
	calls := 0
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls >= len(pages) {
			t.Error("requested a page after the final response")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if calls > 0 {
			q := r.URL.Query()
			if r.Header.Get("tr_cont") != "N" || q.Get("CTX_AREA_FK100") != "fk" || q.Get("CTX_AREA_NK100") != fmt.Sprint(calls) {
				t.Errorf("page %d: missing continuation header or wrong cursor", calls+1)
			}
		}
		page := pages[calls]
		calls++
		w.Header().Set("tr_cont", page.header)
		fmt.Fprintf(w, `{"rt_cd":"0","output1":[{"pdno":%q,"hldg_qty":%q}],
			"ctx_area_fk100":"fk","ctx_area_nk100":"%d"}`, page.ticker, page.qty, calls)
	}))
	bc := &DomesticBalanceClient{Session: testSession(client, baseURL, "real", makeManager(t, "tok"))}
	snap, err := bc.FetchAccountSnapshot("12345678", "01")
	if err != nil {
		t.Fatal(err)
	}
	h := snap.Holdings
	if calls != 3 || len(h) != 2 || h[0].Ticker != "000660" || h[0].Quantity.String() != "5" ||
		h[1].Ticker != "005930" || h[1].Quantity.String() != "12" {
		t.Fatalf("got %d pages and holdings %+v, want all three pages aggregated", calls, h)
	}
}

func TestFetchAccountSnapshotRejectsRepeatedCursor(t *testing.T) {
	calls := 0
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls <= 2 {
			w.Header().Set("tr_cont", "M")
		}
		fmt.Fprint(w, `{"rt_cd":"0","output1":[{"pdno":"005930","hldg_qty":"1"}],
			"ctx_area_fk100":"fk","ctx_area_nk100":"nk"}`)
	}))
	bc := &DomesticBalanceClient{Session: testSession(client, baseURL, "real", makeManager(t, "tok"))}
	snap, err := bc.FetchAccountSnapshot("12345678", "01")
	if err == nil || calls != 2 || len(snap.Holdings) != 0 {
		t.Fatalf("got %d pages, holdings %+v, err %v, want failure before repeating a request", calls, snap.Holdings, err)
	}
}

func TestFetchAccountSnapshotStopsWhenHeaderIsFinal(t *testing.T) {
	callCount := 0
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("tr_cont", "E")
		fmt.Fprintf(w, `{
			"rt_cd":"0",
			"output1":[{"pdno":"005930","hldg_qty":"10","prdt_name":"삼성전자"}],
			"output2":[{"dnca_tot_amt":"500000"}],
			"ctx_area_fk100":"fk_value",
			"ctx_area_nk100":"nk_value"
		}`)
	}))
	mgr := makeManager(t, "tok")
	bc := &DomesticBalanceClient{Session: testSession(client, baseURL, "real", mgr)}
	if _, err := bc.FetchAccountSnapshot("12345678", "01"); err != nil {
		t.Fatalf("FetchAccountSnapshot: %v", err)
	}
	if callCount != 1 {
		t.Fatalf("page calls = %d, want 1", callCount)
	}
}

// ---------- domestic_info.go ----------

func TestExtractOutputObject(t *testing.T) {
	// object form
	raw := map[string]json.RawMessage{"output": json.RawMessage(`{"pdno":"005930","prdt_name":"삼성전자","prdt_type_cd":"300"}`)}
	obj, err := extractOutputObject(raw)
	if err != nil {
		t.Fatalf("extractOutputObject object: %v", err)
	}
	if obj["pdno"] != "005930" {
		t.Errorf("pdno = %q, want 005930", obj["pdno"])
	}

	// array form
	raw2 := map[string]json.RawMessage{"output": json.RawMessage(`[{"pdno":"005930","prdt_name":"삼성전자"}]`)}
	obj2, err := extractOutputObject(raw2)
	if err != nil {
		t.Fatalf("extractOutputObject array: %v", err)
	}
	if obj2["pdno"] != "005930" {
		t.Errorf("pdno from array = %q, want 005930", obj2["pdno"])
	}

	// missing output field → error
	raw3 := map[string]json.RawMessage{"other": json.RawMessage(`{}`)}
	_, err = extractOutputObject(raw3)
	if err == nil {
		t.Error("expected error for missing output field")
	}
}

func TestDomesticInfoClientFetchBasicInfo(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output":{"pdno":"005930","prdt_name":"삼성전자","prdt_type_cd":"300"}}`)
	}))
	mgr := makeManager(t, "tok")
	ic := &DomesticInfoClient{
		Session: testSession(client, baseURL, "real", mgr),
		TrID:    "CTPF1002R",
	}
	info, err := ic.FetchBasicInfo("300", "005930")
	if err != nil {
		t.Fatalf("FetchBasicInfo: %v", err)
	}
	if info.Name != "삼성전자" {
		t.Errorf("Name = %q, want 삼성전자", info.Name)
	}
	if info.Pdno != "005930" {
		t.Errorf("Pdno = %q, want 005930", info.Pdno)
	}
}

func TestDomesticInfoClientFetchBasicInfoArrayOutput(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output":[{"pdno":"005930","prdt_name":"삼성전자"}]}`)
	}))
	mgr := makeManager(t, "tok")
	ic := &DomesticInfoClient{
		Session: testSession(client, baseURL, "real", mgr),
		TrID:    "CTPF1002R",
	}
	info, err := ic.FetchBasicInfo("300", "005930")
	if err != nil {
		t.Fatalf("FetchBasicInfo array: %v", err)
	}
	if info.Name != "삼성전자" {
		t.Errorf("Name = %q, want 삼성전자", info.Name)
	}
}

func TestDomesticInfoClientNameFallbacks(t *testing.T) {
	// prdt_name absent, prdt_name120 present
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output":{"pdno":"005930","prdt_name120":"삼성전자120","prdt_type_cd":"300"}}`)
	}))
	mgr := makeManager(t, "tok")
	ic := &DomesticInfoClient{
		Session: testSession(client, baseURL, "real", mgr),
		TrID:    "CTPF1002R",
	}
	info, err := ic.FetchBasicInfo("300", "005930")
	if err != nil {
		t.Fatalf("FetchBasicInfo name120: %v", err)
	}
	if info.Name != "삼성전자120" {
		t.Errorf("Name fallback prdt_name120 = %q, want 삼성전자120", info.Name)
	}
}

func TestClassifyDomesticAssetClass(t *testing.T) {
	cases := []struct {
		sctyGrp string
		etfDvsn string
		want    string
	}{
		{"EF", "", "etf"},    // domestic ETF
		{"ef", "", "etf"},    // case-insensitive
		{"FE", "", "etf"},    // overseas-ETF variant
		{"ST", "", "stock"},  // 주권
		{"ST", "0", "stock"}, // etf_dvsn_cd "0" ≠ ETF
		{"", "1", "etf"},     // only etf_dvsn_cd present
		{"EN", "", "stock"},  // ETN treated as non-ETF
		{"EN", "1", "stock"}, // ETN remains non-ETF despite etf_dvsn_cd
		{"", "", "stock"},    // unknown → stock
	}
	for _, tc := range cases {
		if got := ClassifyDomesticAssetClass(tc.sctyGrp, tc.etfDvsn); got != tc.want {
			t.Errorf("ClassifyDomesticAssetClass(%q,%q) = %q, want %q", tc.sctyGrp, tc.etfDvsn, got, tc.want)
		}
	}
}

func TestDomesticInfoClientClassifyAssetClass(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output":{"pdno":"0052D0","prdt_name":"국내배당ETF","prdt_type_cd":"300","scty_grp_id_cd":"EF","etf_dvsn_cd":"1"}}`)
	}))
	mgr := makeManager(t, "tok")
	ic := &DomesticInfoClient{
		Session: testSession(client, baseURL, "real", mgr),
		TrID:    "CTPF1002R",
	}
	ac, err := ic.ClassifyAssetClass("0052D0")
	if err != nil {
		t.Fatalf("ClassifyAssetClass: %v", err)
	}
	if ac != "etf" {
		t.Errorf("asset class = %q, want etf", ac)
	}
}

func TestDomesticInfoClientClassifySecurity(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output":{"pdno":"0052D0","prdt_name":"국내배당ETF","prdt_type_cd":"300","scty_grp_id_cd":"EF","etf_dvsn_cd":"1"}}`)
	}))
	mgr := makeManager(t, "tok")
	ic := &DomesticInfoClient{
		Session: testSession(client, baseURL, "real", mgr),
		TrID:    "CTPF1002R",
	}
	ac, sg, err := ic.ClassifySecurity("0052D0")
	if err != nil {
		t.Fatalf("ClassifySecurity: %v", err)
	}
	if ac != "etf" || sg != "EF" {
		t.Errorf("ClassifySecurity = (%q,%q), want (etf,EF)", ac, sg)
	}
}

func TestNormalizeSecurityGroup(t *testing.T) {
	cases := []struct{ in, want string }{
		{"EF", "EF"},
		{" ef ", "EF"},
		{"st", "ST"},
		{"", ""},
		{"  ", ""},
	}
	for _, tc := range cases {
		if got := NormalizeSecurityGroup(tc.in); got != tc.want {
			t.Errorf("NormalizeSecurityGroup(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestOverseasSecurityGroup(t *testing.T) {
	cases := []struct{ in, want string }{
		{"etf", "FE"},
		{"stock", "FS"},
		{"", ""},
		{"bogus", ""},
	}
	for _, tc := range cases {
		if got := OverseasSecurityGroup(tc.in); got != tc.want {
			t.Errorf("OverseasSecurityGroup(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestClassifyOverseasAssetClass(t *testing.T) {
	cases := []struct {
		clsfName string
		riskCd   string
		trackMul string
		want     string
	}{
		{"ETF", "", "", "etf"},
		{"US ETF", "", "", "etf"},
		{"", "01", "", "etf"}, // risk code present
		{"", "", "2", "etf"},  // tracking multiple present
		{"COMMON STOCK", "", "0", "stock"},
		{"", "", "", "stock"},
	}
	for _, tc := range cases {
		if got := ClassifyOverseasAssetClass(tc.clsfName, tc.riskCd, tc.trackMul); got != tc.want {
			t.Errorf("ClassifyOverseasAssetClass(%q,%q,%q) = %q, want %q", tc.clsfName, tc.riskCd, tc.trackMul, got, tc.want)
		}
	}
}

func TestOverseasInfoClientClassifyAssetClass(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"rt_cd":"0","output":{"pdno":"SCHD","prdt_name":"Schwab US Dividend ETF","prdt_clsf_name":"ETF","etp_chas_erng_rt_dbnb":"1"}}`)
	}))
	mgr := makeManager(t, "tok")
	ic := &OverseasInfoClient{
		Session: testSession(client, baseURL, "real", mgr),
		TrID:    "CTPF1702R",
	}
	ac, err := ic.ClassifyAssetClass("NAS", "SCHD")
	if err != nil {
		t.Fatalf("ClassifyAssetClass: %v", err)
	}
	if ac != "etf" {
		t.Errorf("asset class = %q, want etf", ac)
	}
}

// ---------- domestic_order.go ----------

func TestDomesticOrderTrID(t *testing.T) {
	cases := []struct {
		side string
		demo bool
		want string
	}{
		{"buy", false, "TTTC0012U"},
		{"buy", true, "VTTC0012U"},
		{"sell", false, "TTTC0011U"},
		{"sell", true, "VTTC0011U"},
	}
	for _, tc := range cases {
		got := domesticOrderTrID(tc.side, tc.demo)
		if got != tc.want {
			t.Errorf("domesticOrderTrID(%q, %v) = %q, want %q", tc.side, tc.demo, got, tc.want)
		}
	}
}

func TestDomesticOrderClientPlaceOrderBuy(t *testing.T) {
	var received map[string]string
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("decode body: %v", err)
		}
		fmt.Fprintf(w, `{"rt_cd":"0","output":{"ORD_NO":"12345"}}`)
	}))
	mgr := makeManager(t, "tok")
	oc := &DomesticOrderClient{
		Session:    testSession(client, baseURL, "real", mgr),
		CANO:       "12345678",
		AcntPrdtCd: "01",
	}
	result, err := oc.PlaceOrder(context.Background(), "005930", "buy", 5, "", "")
	if err != nil {
		t.Fatalf("PlaceOrder buy: %v", err)
	}
	if result["rt_cd"] != "0" {
		t.Errorf("rt_cd = %v, want 0", result["rt_cd"])
	}
	if received["PDNO"] != "005930" {
		t.Errorf("PDNO = %q, want 005930", received["PDNO"])
	}
	if received["ORD_DVSN"] != "01" {
		t.Errorf("ORD_DVSN = %q, want 01", received["ORD_DVSN"])
	}
	if received["ORD_UNPR"] != "0" {
		t.Errorf("ORD_UNPR = %q, want 0", received["ORD_UNPR"])
	}
}

func TestDomesticOrderClientPlaceOrderLimit(t *testing.T) {
	var received map[string]string
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("decode body: %v", err)
		}
		fmt.Fprintf(w, `{"rt_cd":"0","output":{"ORD_NO":"12345"}}`)
	}))
	mgr := makeManager(t, "tok")
	oc := &DomesticOrderClient{
		Session:    testSession(client, baseURL, "real", mgr),
		CANO:       "12345678",
		AcntPrdtCd: "01",
	}
	if _, err := oc.PlaceOrder(context.Background(), "360750", "buy", 642, "", "27470"); err != nil {
		t.Fatalf("PlaceOrder limit: %v", err)
	}
	if received["ORD_QTY"] != "642" {
		t.Errorf("ORD_QTY = %q, want 642", received["ORD_QTY"])
	}
	if received["ORD_DVSN"] != "00" {
		t.Errorf("ORD_DVSN = %q, want 00 (limit)", received["ORD_DVSN"])
	}
	if received["ORD_UNPR"] != "27470" {
		t.Errorf("ORD_UNPR = %q, want 27470", received["ORD_UNPR"])
	}
}

func TestDomesticOrderClientPlaceOrderSell(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("tr_id"); got != "TTTC0011U" {
			t.Errorf("sell tr_id = %q, want TTTC0011U", got)
		}
		fmt.Fprintf(w, `{"rt_cd":"0"}`)
	}))
	mgr := makeManager(t, "tok")
	oc := &DomesticOrderClient{
		Session:    testSession(client, baseURL, "real", mgr),
		CANO:       "12345678",
		AcntPrdtCd: "01",
	}
	result, err := oc.PlaceOrder(context.Background(), "005930", "sell", 3, "", "")
	if err != nil {
		t.Fatalf("PlaceOrder sell: %v", err)
	}
	if result["rt_cd"] != "0" {
		t.Errorf("rt_cd = %v, want 0", result["rt_cd"])
	}
}

func TestDomesticOrderClientHTTPError(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, `{"error":"server error"}`)
	}))
	mgr := makeManager(t, "tok")
	oc := &DomesticOrderClient{
		Session:    testSession(client, baseURL, "real", mgr),
		CANO:       "12345678",
		AcntPrdtCd: "01",
	}
	_, err := oc.PlaceOrder(context.Background(), "005930", "buy", 1, "", "")
	if err == nil {
		t.Fatal("expected error for HTTP 500")
	}
}

// ---------- overseas_price.go ----------

func TestOverseasPriceClientFetchCurrentPrice(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output":{"symbol":"AAPL","name":"Apple Inc.","last":"195.89"}}`)
	}))
	mgr := makeManager(t, "tok")
	pc := &OverseasPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	q, err := pc.FetchCurrentPrice("NASD", "AAPL")
	if err != nil {
		t.Fatalf("FetchCurrentPrice: %v", err)
	}
	if q.Symbol != "AAPL" {
		t.Errorf("Symbol = %q, want AAPL", q.Symbol)
	}
	if q.Price != 195.89 {
		t.Errorf("Price = %v, want 195.89", q.Price)
	}
	if q.Currency != "USD" {
		t.Errorf("Currency = %q, want USD", q.Currency)
	}
}

func TestOverseasPriceClientFetchHistoricalClose(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output2":[{"xymd":"20240101","clos":"195.00"}]}`)
	}))
	mgr := makeManager(t, "tok")
	pc := &OverseasPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	price, err := pc.FetchHistoricalClose("NASD", "AAPL", datex.New(2024, 1, 1))
	if err != nil {
		t.Fatalf("FetchHistoricalClose: %v", err)
	}
	if price != 195.0 {
		t.Errorf("price = %v, want 195.0", price)
	}
}

func TestParseOverseasHistoricalExactMatch(t *testing.T) {
	data := []byte(`{"output2":[{"xymd":"20240101","clos":"195.00"},{"xymd":"20231231","clos":"194.00"}]}`)
	price := parseOverseasHistorical(data, "20240101")
	if price != 195.0 {
		t.Errorf("price = %v, want 195.0", price)
	}
}

// The request anchors a week past the target, so on a holiday the first row is a
// close from after the requested date (#227).
func TestParseOverseasHistoricalNoMatchReturnsZero(t *testing.T) {
	cases := map[string]string{
		"rows around the date": `{"output2":[{"xymd":"20240108","clos":"199.00"},{"xymd":"20240102","clos":"195.00"},{"xymd":"20231229","clos":"194.00"}]}`,
		"single object":        `{"output2":{"xymd":"20240108","clos":"199.00"}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if price := parseOverseasHistorical([]byte(body), "20240101"); price != 0 {
				t.Errorf("price = %v, want 0", price)
			}
		})
	}
}

func TestParseOverseasHistoricalSingleObjectMatch(t *testing.T) {
	data := []byte(`{"output2":{"xymd":"20240102","clos":"195.00"}}`)
	if price := parseOverseasHistorical(data, "20240102"); price != 195.0 {
		t.Errorf("price = %v, want 195.0", price)
	}
}

func TestParseOverseasHistoricalEmpty(t *testing.T) {
	data := []byte(`{"output2":[]}`)
	price := parseOverseasHistorical(data, "20240101")
	if price != 0 {
		t.Errorf("price = %v, want 0", price)
	}
}

func TestParseOverseasHistoricalRange(t *testing.T) {
	data := []byte(`{"output2":[{"xymd":"20240103","clos":"196.00"},{"xymd":"20240102","clos":"195.50"},{"xymd":"20240101","clos":"195.00"}]}`)
	points := parseOverseasHistoricalRange(data)
	if len(points) != 3 {
		t.Fatalf("len(points) = %d, want 3", len(points))
	}
	if points[0].Date.ISO() != "2024-01-03" || points[0].Price != 196.0 {
		t.Errorf("points[0] = %+v, want date 2024-01-03 price 196.0", points[0])
	}
}

func TestParseOverseasHistoricalRangeEmpty(t *testing.T) {
	data := []byte(`{"output2":[]}`)
	points := parseOverseasHistoricalRange(data)
	if len(points) != 0 {
		t.Errorf("len(points) = %d, want 0", len(points))
	}
}

// TestOverseasPriceClientFetchHistoricalRangeBuffersBYMDAndFilters verifies FetchHistoricalRange
// requests BYMD past endDate (same buffer FetchHistoricalClose uses, so endDate itself is included
// in the walk-backward response) and then filters the response back down to [startDate, endDate].
func TestOverseasPriceClientFetchHistoricalRangeBuffersBYMDAndFilters(t *testing.T) {
	var gotBYMD string
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBYMD = r.URL.Query().Get("BYMD")
		fmt.Fprintf(w, `{"output2":[
			{"xymd":"20240108","clos":"199.00"},
			{"xymd":"20240102","clos":"195.50"},
			{"xymd":"20240101","clos":"195.00"},
			{"xymd":"20231231","clos":"194.00"}
		]}`)
	}))
	mgr := makeManager(t, "tok")
	pc := &OverseasPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	start, end := datex.New(2024, 1, 1), datex.New(2024, 1, 2)
	points, err := pc.FetchHistoricalRange("NASD", "AAPL", start, end)
	if err != nil {
		t.Fatalf("FetchHistoricalRange: %v", err)
	}

	wantBYMD := end.Time.AddDate(0, 0, overseasDateBufferDays).Format("20060102")
	if gotBYMD != wantBYMD {
		t.Errorf("BYMD = %q, want %q (endDate + overseasDateBufferDays)", gotBYMD, wantBYMD)
	}

	// Response includes rows before startDate (2023-12-31) and after endDate (2024-01-08,
	// from the buffer) — both must be filtered out, leaving only 01-01 and 01-02.
	if len(points) != 2 {
		t.Fatalf("len(points) = %d, want 2 (rows outside [start,end] filtered): %+v", len(points), points)
	}
	for _, p := range points {
		if p.Date.ISO() < start.ISO() || p.Date.ISO() > end.ISO() {
			t.Errorf("point %+v outside requested range [%s, %s]", p, start.ISO(), end.ISO())
		}
	}
}

func TestOverseasPriceClientFetchHistoricalRangeReturnsErrorOnRtCdNonZero(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"rt_cd":"1","msg_cd":"ERR01","msg1":"invalid ticker"}`)
	}))
	mgr := makeManager(t, "tok")
	pc := &OverseasPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	_, err := pc.FetchHistoricalRange("NASD", "BADTICKER", datex.New(2024, 1, 1), datex.New(2024, 1, 2))
	if err == nil {
		t.Fatal("FetchHistoricalRange: want error on rt_cd != 0, got nil")
	}
}

// TestOverseasPriceClientFetchCurrentPriceUsesShortEXCD verifies that FetchCurrentPrice
// sends the short KIS price-endpoint code (NAS/NYS/AMS) over the wire, even when the
// caller passes the canonical long code (NASD/NYSE/AMEX).
// The KIS price endpoint HHDFS00000300 requires NAS/NYS/AMS; the order endpoint uses NASD/NYSE/AMEX.
func TestOverseasPriceClientFetchCurrentPriceUsesShortEXCD(t *testing.T) {
	var gotEXCD string
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotEXCD = r.URL.Query().Get("EXCD")
		fmt.Fprintf(w, `{"output":{"symbol":"AAPL","name":"Apple Inc.","last":"195.89"}}`)
	}))
	mgr := makeManager(t, "tok")
	pc := &OverseasPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	_, err := pc.FetchCurrentPrice("NASD", "AAPL")
	if err != nil {
		t.Fatalf("FetchCurrentPrice: %v", err)
	}
	if gotEXCD != "NAS" {
		t.Errorf("EXCD sent to price endpoint = %q, want NAS (price endpoint requires short codes)", gotEXCD)
	}
}

// TestOverseasPriceClientFetchHistoricalCloseUsesShortEXCD verifies that FetchHistoricalClose
// sends NAS/NYS/AMS (not NASD/NYSE/AMEX) to the KIS dailyprice endpoint HHDFS76240000.
func TestOverseasPriceClientFetchHistoricalCloseUsesShortEXCD(t *testing.T) {
	var gotEXCD string
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotEXCD = r.URL.Query().Get("EXCD")
		fmt.Fprintf(w, `{"output2":[{"xymd":"20240101","clos":"195.00"}]}`)
	}))
	mgr := makeManager(t, "tok")
	pc := &OverseasPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	_, err := pc.FetchHistoricalClose("NASD", "AAPL", datex.New(2024, 1, 1))
	if err != nil {
		t.Fatalf("FetchHistoricalClose: %v", err)
	}
	if gotEXCD != "NAS" {
		t.Errorf("EXCD sent to dailyprice endpoint = %q, want NAS (price endpoint requires short codes)", gotEXCD)
	}
}

// ---------- overseas_info.go ----------

func TestOverseasInfoClientFetchBasicInfo(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"rt_cd":"0","output":{"pdno":"AAPL","prdt_name":"Apple Inc."}}`)
	}))
	mgr := makeManager(t, "tok")
	ic := &OverseasInfoClient{
		Session: testSession(client, baseURL, "real", mgr),
		TrID:    "CTPF1702R",
	}
	info, err := ic.FetchBasicInfo("NAS", "AAPL")
	if err != nil {
		t.Fatalf("FetchBasicInfo: %v", err)
	}
	if info.Name != "Apple Inc." {
		t.Errorf("Name = %q, want Apple Inc.", info.Name)
	}
	if info.Pdno != "AAPL" {
		t.Errorf("Pdno = %q, want AAPL", info.Pdno)
	}
}

func TestOverseasInfoClientFetchBasicInfoBusinessError(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"rt_cd":"1","msg_cd":"ERR01","msg1":"ticker not found","output":{}}`)
	}))
	mgr := makeManager(t, "tok")
	ic := &OverseasInfoClient{
		Session: testSession(client, baseURL, "real", mgr),
		TrID:    "CTPF1702R",
	}
	_, err := ic.FetchBasicInfo("NAS", "AAPL")
	if err == nil {
		t.Fatal("expected business error for rt_cd=1")
	}
}

func TestOverseasInfoClientNameFallbacks(t *testing.T) {
	// prdt_name absent, prdt_eng_name present
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"rt_cd":"0","output":{"pdno":"AAPL","prdt_eng_name":"Apple Incorporated"}}`)
	}))
	mgr := makeManager(t, "tok")
	ic := &OverseasInfoClient{
		Session: testSession(client, baseURL, "real", mgr),
		TrID:    "CTPF1702R",
	}
	info, err := ic.FetchBasicInfo("NAS", "AAPL")
	if err != nil {
		t.Fatalf("FetchBasicInfo eng_name: %v", err)
	}
	if info.Name != "Apple Incorporated" {
		t.Errorf("Name fallback prdt_eng_name = %q, want Apple Incorporated", info.Name)
	}
}

// ---------- overseas_order.go ----------

func TestOverseasOrderTrID(t *testing.T) {
	cases := []struct {
		side string
		demo bool
		want string
	}{
		{"buy", false, "TTTT1002U"},
		{"buy", true, "VTTT1002U"},
		{"sell", false, "TTTT1006U"},
		{"sell", true, "VTTT1006U"},
	}
	for _, tc := range cases {
		got := overseasOrderTrID(tc.side, tc.demo)
		if got != tc.want {
			t.Errorf("overseasOrderTrID(%q, %v) = %q, want %q", tc.side, tc.demo, got, tc.want)
		}
	}
}

func TestOverseasOrderClientPlaceOrderBuy(t *testing.T) {
	var received map[string]string
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("decode body: %v", err)
		}
		fmt.Fprintf(w, `{"rt_cd":"0"}`)
	}))
	mgr := makeManager(t, "tok")
	oc := &OverseasOrderClient{Session: testSession(client, baseURL, "real", mgr)}
	result, err := oc.PlaceOrder(context.Background(), "AAPL", "buy", 2, "NASD", "")
	if err != nil {
		t.Fatalf("PlaceOrder buy: %v", err)
	}
	if result["rt_cd"] != "0" {
		t.Errorf("rt_cd = %v, want 0", result["rt_cd"])
	}
	if received["PDNO"] != "AAPL" {
		t.Errorf("PDNO = %q, want AAPL", received["PDNO"])
	}
	if received["OVRS_EXCG_CD"] != "NASD" {
		t.Errorf("OVRS_EXCG_CD = %q, want NASD", received["OVRS_EXCG_CD"])
	}
	if received["ORD_DVSN"] != "01" {
		t.Errorf("ORD_DVSN = %q, want 01", received["ORD_DVSN"])
	}
	if received["OVRS_ORD_UNPR"] != "0" {
		t.Errorf("OVRS_ORD_UNPR = %q, want 0", received["OVRS_ORD_UNPR"])
	}
}

func TestOverseasOrderClientPlaceOrderSell(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("tr_id"); got != "TTTT1006U" {
			t.Errorf("sell tr_id = %q, want TTTT1006U", got)
		}
		fmt.Fprintf(w, `{"rt_cd":"0"}`)
	}))
	mgr := makeManager(t, "tok")
	oc := &OverseasOrderClient{Session: testSession(client, baseURL, "real", mgr)}
	result, err := oc.PlaceOrder(context.Background(), "AAPL", "sell", 1, "NYSE", "")
	if err != nil {
		t.Fatalf("PlaceOrder sell: %v", err)
	}
	if result["rt_cd"] != "0" {
		t.Errorf("rt_cd = %v, want 0", result["rt_cd"])
	}
}

// ---------- unified_price.go ----------

func makeDomesticPriceHandler(body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, body)
	})
}

func TestUnifiedPriceClientGetPriceDomestic(t *testing.T) {
	client, baseURL := makeClient(t, makeDomesticPriceHandler(
		`{"output":{"stck_code":"005930","hts_kor_isnm":"삼성전자","stck_prpr":"74000"}}`,
	))
	mgr := makeManager(t, "tok")
	domestic := &DomesticPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	upc := &UnifiedPriceClient{Domestic: domestic}
	q, err := upc.GetPrice("005930", "")
	if err != nil {
		t.Fatalf("GetPrice domestic: %v", err)
	}
	if q.Symbol != "005930" {
		t.Errorf("Symbol = %q, want 005930", q.Symbol)
	}
	if q.Price != 74000 {
		t.Errorf("Price = %v, want 74000", q.Price)
	}
}

func TestUnifiedPriceClientGetPriceOverseas(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output":{"symbol":"AAPL","name":"Apple Inc.","last":"195.89"}}`)
	}))
	mgr := makeManager(t, "tok")
	overseas := &OverseasPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	upc := &UnifiedPriceClient{Overseas: overseas}
	q, err := upc.GetPrice("AAPL", "NASD")
	if err != nil {
		t.Fatalf("GetPrice overseas: %v", err)
	}
	if q.Price != 195.89 {
		t.Errorf("Price = %v, want 195.89", q.Price)
	}
}

func TestUnifiedPriceClientGetHistoricalCloseDomestic(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output2":[{"stck_bsop_date":"20240101","stck_clpr":"73000"}]}`)
	}))
	mgr := makeManager(t, "tok")
	domestic := &DomesticPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	upc := &UnifiedPriceClient{Domestic: domestic}
	price, err := upc.GetHistoricalClose("005930", datex.New(2024, 1, 1), "")
	if err != nil {
		t.Fatalf("GetHistoricalClose domestic: %v", err)
	}
	if price != 73000.0 {
		t.Errorf("price = %v, want 73000.0", price)
	}
}

func TestUnifiedPriceClientGetHistoricalCloseOverseas(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output2":[{"xymd":"20240101","clos":"195.00"}]}`)
	}))
	mgr := makeManager(t, "tok")
	overseas := &OverseasPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	upc := &UnifiedPriceClient{Overseas: overseas}
	price, err := upc.GetHistoricalClose("AAPL", datex.New(2024, 1, 1), "NASD")
	if err != nil {
		t.Fatalf("GetHistoricalClose overseas: %v", err)
	}
	if price != 195.0 {
		t.Errorf("price = %v, want 195.0", price)
	}
}

func TestUnifiedPriceClientHistoricalRangeSingleObject(t *testing.T) {
	date := datex.New(2024, 1, 2)
	for _, tc := range []struct {
		name, ticker, body string
		price              float64
	}{
		{"domestic", "005930", `{"output2":{"stck_bsop_date":"20240102","stck_clpr":"73000"}}`, 73000},
		{"empty output2", "005930", `{"output2":{},"output":[{"stck_bsop_date":"20240102","stck_clpr":"73000"}]}`, 73000},
		{"undated output2", "005930", `{"output2":{"stck_bsop_date":""},"output":{"stck_bsop_date":"20240102","stck_clpr":"73000"}}`, 73000},
		{"domestic fallback", "005930", `{"output":{"stck_bsop_date":"20240102","stck_prpr":"73000"}}`, 73000},
		{"overseas", "AAPL", `{"output2":{"xymd":"20240102","clos":"195.00"}}`, 195},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, url := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, tc.body)
			}))
			session := testSession(client, url, "real", makeManager(t, "tok"))
			upc := &UnifiedPriceClient{
				Domestic: &DomesticPriceClient{Session: session},
				Overseas: &OverseasPriceClient{Session: session},
			}
			points, err := upc.GetHistoricalRange(tc.ticker, date, date, "")
			if err != nil {
				t.Fatal(err)
			}
			if len(points) != 1 || points[0].Date.ISO() != date.ISO() || points[0].Price != tc.price {
				t.Errorf("points = %+v, want one close of %v on %s", points, tc.price, date.ISO())
			}
		})
	}
}

func TestUnifiedPriceClientGetHistoricalRangeDomestic(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output2":[{"stck_bsop_date":"20240102","stck_clpr":"74500"},{"stck_bsop_date":"20240101","stck_clpr":"74000"}]}`)
	}))
	mgr := makeManager(t, "tok")
	domestic := &DomesticPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	upc := &UnifiedPriceClient{Domestic: domestic}
	points, err := upc.GetHistoricalRange("005930", datex.New(2024, 1, 1), datex.New(2024, 1, 2), "")
	if err != nil {
		t.Fatalf("GetHistoricalRange domestic: %v", err)
	}
	if len(points) != 2 {
		t.Fatalf("len(points) = %d, want 2", len(points))
	}
}

func TestUnifiedPriceClientGetHistoricalRangeDomesticPropagatesError(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"rt_cd":"1","msg_cd":"ERR01","msg1":"invalid ticker"}`)
	}))
	mgr := makeManager(t, "tok")
	domestic := &DomesticPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	upc := &UnifiedPriceClient{Domestic: domestic}
	_, err := upc.GetHistoricalRange("000000", datex.New(2024, 1, 1), datex.New(2024, 1, 2), "")
	if err == nil {
		t.Fatal("GetHistoricalRange domestic: want error, got nil")
	}
}

func TestUnifiedPriceClientGetHistoricalRangeOverseas(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"output2":[{"xymd":"20240102","clos":"195.50"},{"xymd":"20240101","clos":"195.00"}]}`)
	}))
	mgr := makeManager(t, "tok")
	overseas := &OverseasPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	upc := &UnifiedPriceClient{Overseas: overseas}
	points, err := upc.GetHistoricalRange("AAPL", datex.New(2024, 1, 1), datex.New(2024, 1, 2), "NASD")
	if err != nil {
		t.Fatalf("GetHistoricalRange overseas: %v", err)
	}
	if len(points) != 2 {
		t.Fatalf("len(points) = %d, want 2", len(points))
	}
}

// TestUnifiedPriceClientGetHistoricalRangeOverseasFallsThroughOnEmpty verifies
// getOverseasHistoricalRange tries the next exchange when the preferred one returns
// no points (not an error), and only returns an error once every exchange has failed.
func TestUnifiedPriceClientGetHistoricalRangeOverseasFallsThroughOnEmpty(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("EXCD") == "NAS" {
			fmt.Fprintf(w, `{"output2":[]}`)
			return
		}
		fmt.Fprintf(w, `{"output2":[{"xymd":"20240101","clos":"10.00"}]}`)
	}))
	mgr := makeManager(t, "tok")
	overseas := &OverseasPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	upc := &UnifiedPriceClient{Overseas: overseas}
	points, err := upc.GetHistoricalRange("SPY", datex.New(2024, 1, 1), datex.New(2024, 1, 1), "NASD")
	if err != nil {
		t.Fatalf("GetHistoricalRange overseas fall-through: %v", err)
	}
	if len(points) != 1 {
		t.Fatalf("len(points) = %d, want 1 (from fallback exchange)", len(points))
	}
}

func TestUnifiedPriceClientGetHistoricalRangeOverseasPropagatesErrorWhenAllExchangesFail(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"rt_cd":"1","msg_cd":"ERR01","msg1":"invalid ticker"}`)
	}))
	mgr := makeManager(t, "tok")
	overseas := &OverseasPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	upc := &UnifiedPriceClient{Overseas: overseas}
	_, err := upc.GetHistoricalRange("BADTICKER", datex.New(2024, 1, 1), datex.New(2024, 1, 1), "NASD")
	if err == nil {
		t.Fatal("GetHistoricalRange overseas: want error when every exchange fails, got nil")
	}
}

func TestUnifiedPriceClientGetDomesticPriceNameEnrichment(t *testing.T) {
	// price endpoint returns no name, info endpoint provides it
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "search-stock-info") {
			fmt.Fprintf(w, `{"output":{"pdno":"005930","prdt_name":"삼성전자","prdt_type_cd":"300"}}`)
			return
		}
		// inquire-price: no name
		fmt.Fprintf(w, `{"output":{"stck_code":"005930","hts_kor_isnm":"","stck_prpr":"74000"}}`)
	}))
	t.Cleanup(srv.Close)

	mgr := makeManager(t, "tok")
	domestic := &DomesticPriceClient{Session: testSession(srv.Client(), srv.URL, "real", mgr)}
	info := &DomesticInfoClient{
		Session: testSession(srv.Client(), srv.URL, "real", mgr),
		TrID:    "CTPF1002R",
	}
	upc := &UnifiedPriceClient{Domestic: domestic, DomesticInfo: info, PrdtTypeCd: "300"}
	q, err := upc.GetPrice("005930", "")
	if err != nil {
		t.Fatalf("GetPrice with enrichment: %v", err)
	}
	if q.Name != "삼성전자" {
		t.Errorf("Name enriched = %q, want 삼성전자", q.Name)
	}
}

func TestUnifiedPriceClientGetOverseasPriceNoValidResponse(t *testing.T) {
	// All exchanges return HTTP 400 → fallback
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":"not found"}`)
	}))
	mgr := makeManager(t, "tok")
	overseas := &OverseasPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	upc := &UnifiedPriceClient{Overseas: overseas}
	q, err := upc.GetPrice("AAPL", "")
	if err != nil {
		t.Fatalf("GetPrice fallback: %v", err)
	}
	if q.Symbol != "AAPL" {
		t.Errorf("Symbol = %q, want AAPL", q.Symbol)
	}
	if q.Currency != "USD" {
		t.Errorf("Currency = %q, want USD", q.Currency)
	}
}

// TestUnifiedPriceClientGetOverseasPriceFallsBackWhenPreferredExchangeEmpty reproduces the
// VYM bug: a preferred exchange that responds successfully (rt_cd=0) but with no listing data
// for the ticker must fall through to the other exchanges instead of being accepted as final.
func TestUnifiedPriceClientGetOverseasPriceFallsBackWhenPreferredExchangeEmpty(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("EXCD") == "NAS" {
			fmt.Fprintf(w, `{"output":{}}`) // success, but ticker not listed on this exchange
			return
		}
		fmt.Fprintf(w, `{"output":{"symbol":"VYM","name":"Vanguard High Dividend Yield","last":"118.50"}}`)
	}))
	mgr := makeManager(t, "tok")
	overseas := &OverseasPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	upc := &UnifiedPriceClient{Overseas: overseas}
	q, err := upc.GetPrice("VYM", "NASD")
	if err != nil {
		t.Fatalf("GetPrice: %v", err)
	}
	if q.Price != 118.50 {
		t.Errorf("Price = %v, want 118.50 (should fall back past the empty preferred-exchange response)", q.Price)
	}
}

// ---------- unified_order.go ----------

func TestNormalizeOrderExchange(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"NAS", "NASD"},
		{"NYS", "NYSE"},
		{"AMS", "AMEX"},
		{"", "NASD"},
		{"UNKNOWN", "UNKNOWN"},
		{"NASD", "NASD"}, // already normalized → passthrough
	}
	for _, tc := range cases {
		got := normalizeOrderExchange(tc.in)
		if got != tc.want {
			t.Errorf("normalizeOrderExchange(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestUnifiedOrderClientPlaceOrderDomestic(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"rt_cd":"0"}`)
	}))
	mgr := makeManager(t, "tok")
	domestic := &DomesticOrderClient{
		Session:    testSession(client, baseURL, "real", mgr),
		CANO:       "12345678",
		AcntPrdtCd: "01",
	}
	uc := &UnifiedOrderClient{Domestic: domestic}
	result, err := uc.PlaceOrder(context.Background(), "005930", "buy", 5, "", "")
	if err != nil {
		t.Fatalf("PlaceOrder domestic: %v", err)
	}
	if result["rt_cd"] != "0" {
		t.Errorf("rt_cd = %v, want 0", result["rt_cd"])
	}
}

func TestUnifiedOrderClientPlaceOrderOverseas(t *testing.T) {
	var received map[string]string
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("decode body: %v", err)
		}
		fmt.Fprintf(w, `{"rt_cd":"0"}`)
	}))
	mgr := makeManager(t, "tok")
	overseas := &OverseasOrderClient{Session: testSession(client, baseURL, "real", mgr)}
	uc := &UnifiedOrderClient{Overseas: overseas}
	result, err := uc.PlaceOrder(context.Background(), "AAPL", "buy", 2, "NAS", "")
	if err != nil {
		t.Fatalf("PlaceOrder overseas: %v", err)
	}
	if result["rt_cd"] != "0" {
		t.Errorf("rt_cd = %v, want 0", result["rt_cd"])
	}
	// NAS → normalized to NASD
	if received["OVRS_EXCG_CD"] != "NASD" {
		t.Errorf("OVRS_EXCG_CD = %q, want NASD", received["OVRS_EXCG_CD"])
	}
}

func TestUnifiedOrderClientPlaceOrderNilDomestic(t *testing.T) {
	uc := &UnifiedOrderClient{Domestic: nil}
	_, err := uc.PlaceOrder(context.Background(), "005930", "buy", 1, "", "")
	if err == nil {
		t.Fatal("expected error for nil domestic client")
	}
}

func TestUnifiedOrderClientPlaceOrderNilOverseas(t *testing.T) {
	uc := &UnifiedOrderClient{Overseas: nil}
	_, err := uc.PlaceOrder(context.Background(), "AAPL", "buy", 1, "NASD", "")
	if err == nil {
		t.Fatal("expected error for nil overseas client")
	}
}

// ---------- errors.go ----------

func TestKisAPIBusinessError(t *testing.T) {
	e := &KisAPIBusinessError{Code: "EBZ12345", Message: "some error"}
	want := "EBZ12345: some error"
	if got := e.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

// ---------- ParseUSPrice base fallback ----------

// TestParseUSPriceBaseWhenLastZero verifies that ParseUSPrice falls back to the
// "base" (previous close) field when "last" is "0" (market closed) or absent.
// KIS price endpoint returns last="0" outside trading hours; base holds the prior close.
func TestParseUSPriceBaseWhenLastZero(t *testing.T) {
	cases := []struct {
		name string
		body string
		want float64
	}{
		{
			name: "last=0, base has value",
			body: `{"output":{"last":"0","base":"195.00"}}`,
			want: 195.00,
		},
		{
			name: "decimal zero, base has value",
			body: `{"output":{"last":"0.0000","base":"195.00"}}`,
			want: 195.00,
		},
		{
			name: "last empty, base has value",
			body: `{"output":{"last":"","base":"195.00"}}`,
			want: 195.00,
		},
		{
			name: "last absent, base has value",
			body: `{"output":{"base":"195.00"}}`,
			want: 195.00,
		},
		{
			name: "last positive (normal trading hours)",
			body: `{"output":{"last":"196.50","base":"195.00"}}`,
			want: 196.50,
		},
		{
			name: "both absent → 0",
			body: `{"output":{}}`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := ParseUSPrice([]byte(tc.body), "AAPL", "NASD")
			if q.Price != tc.want {
				t.Errorf("Price = %v, want %v (body=%s)", q.Price, tc.want, tc.body)
			}
		})
	}
}

// ---------- FetchCurrentPrice rt_cd error ----------

// TestOverseasPriceClientFetchCurrentPriceReturnsErrorOnRtCdNonZero verifies that
// FetchCurrentPrice returns an error when KIS responds with rt_cd != "0".
// Without this, a 200-OK with rt_cd=1 (e.g. permission error, rate-limit) is
// silently swallowed as price=0 → (0,KRW) fallback, with no log visibility.
func TestOverseasPriceClientFetchCurrentPriceReturnsErrorOnRtCdNonZero(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"rt_cd":"1","msg_cd":"EGW00201","msg1":"초당 거래건수를 초과하였습니다.","output":{}}`)
	}))
	mgr := makeManager(t, "tok")
	pc := &OverseasPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	_, err := pc.FetchCurrentPrice("NASD", "QQQ")
	if err == nil {
		t.Fatal("expected error for rt_cd=1, got nil")
	}
}

// TestOverseasPriceClientFetchHistoricalCloseReturnsErrorOnRtCdNonZero is the
// same gate for the dailyprice endpoint.
func TestOverseasPriceClientFetchHistoricalCloseReturnsErrorOnRtCdNonZero(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"rt_cd":"1","msg_cd":"EGW00201","msg1":"초당 거래건수를 초과하였습니다.","output2":[]}`)
	}))
	mgr := makeManager(t, "tok")
	pc := &OverseasPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	_, err := pc.FetchHistoricalClose("NASD", "QQQ", datex.New(2024, 1, 1))
	if err == nil {
		t.Fatal("expected error for rt_cd=1, got nil")
	}
}

func TestBalanceRejectsIncompleteHoldingsPage(t *testing.T) {
	for _, last := range []string{
		`{"rt_cd":"0"}`,
		`{"output1":null}`,
		`{"output1":[{"pdno":"000660","hldg_qty":"5"},null]}`,
		`{"output1":[{}]}`,
		`{"output1":[{"pdno":"000660","hldg_qty":"5"},{}]}`,
		`{"output1":[{"pdno":"000660","hldg_qty":"5"},{"hldg_qty":"3"}]}`,
		`{"output1":[{"pdno":"  ","hldg_qty":"3"}]}`,
		`{"output1":[{"pdno":5930,"hldg_qty":"3"}]}`,
	} {
		t.Run(last, func(t *testing.T) {
			client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("tr_cont") == "N" {
					fmt.Fprint(w, last)
					return
				}
				w.Header().Set("tr_cont", "F")
				fmt.Fprint(w, `{"output1":[{"pdno":"005930","hldg_qty":"1"}],"ctx_area_nk100":"next","output2":[{"dnca_tot_amt":"100"}]}`)
			}))
			bc := &DomesticBalanceClient{Session: testSession(client, baseURL, "real", makeManager(t, "tok"))}
			snap, err := bc.FetchAccountSnapshot("12345678", "01")
			if err == nil || len(snap.Holdings) != 0 {
				t.Fatalf("got partial holdings %+v, error %v", snap.Holdings, err)
			}
		})
	}
}

func TestBalancePreservesCashUnlessReported(t *testing.T) {
	for _, tc := range []struct {
		first, last, want string
		preserve          bool
	}{
		{`[]`, `[]`, "0", true},
		{`[]`, `[{"dnca_tot_amt":""}]`, "0", true},
		{`[{"dnca_tot_amt":"500"}]`, `[{}]`, "500", false},
		{`[{"dnca_tot_amt":"500"}]`, `[{"dnca_tot_amt":"0"}]`, "0", false},
	} {
		t.Run(tc.last, func(t *testing.T) {
			client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("tr_cont") == "N" {
					fmt.Fprintf(w, `{"output1":[],"output2":%s}`, tc.last)
					return
				}
				w.Header().Set("tr_cont", "F")
				fmt.Fprintf(w, `{"output1":[{"pdno":"005930","hldg_qty":"1"}],"ctx_area_nk100":"next","output2":%s}`, tc.first)
			}))
			bc := &DomesticBalanceClient{Session: testSession(client, baseURL, "real", makeManager(t, "tok"))}
			snap, err := bc.FetchAccountSnapshot("12345678", "01")
			if err != nil || snap.PreserveCashBalance != tc.preserve || snap.CashBalance.String() != tc.want {
				t.Fatalf("cash %s, preserve %t, error %v; want %s, preserve %t", snap.CashBalance, snap.PreserveCashBalance, err, tc.want, tc.preserve)
			}
		})
	}
}

func TestOverseasQuotePrefersUsablePriceOverName(t *testing.T) {
	for _, tc := range []struct{ preferred, listed, want string }{
		{"NASD", "NYS", "NYSE"},
		{"", "NAS", "NASD"},
	} {
		t.Run(tc.listed, func(t *testing.T) {
			client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("EXCD") == tc.listed {
					fmt.Fprint(w, `{"output":{"last":"42.50"}}`)
					return
				}
				fmt.Fprint(w, `{"output":{"name":"Example","last":"0"}}`)
			}))
			session := testSession(client, baseURL, "real", makeManager(t, "tok"))
			upc := UnifiedPriceClient{Overseas: &OverseasPriceClient{Session: session}}
			q, err := upc.GetPrice("ABC", tc.preferred)
			if err != nil || q.Price != 42.5 || q.Exchange != tc.want {
				t.Fatalf("got %+v, err %v, want 42.5 on %s", q, err, tc.want)
			}
		})
	}
}
