package kis

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/datex"
)

// Historical closes must survive a server-side token expiry the same way the
// other GETs do: refresh once, re-send, and return the retried answer.
func TestHistoricalPriceCallsRefreshExpiredToken(t *testing.T) {
	const domesticBody = `{"rt_cd":"0","output2":[{"stck_bsop_date":"20250708","stck_clpr":"100"}]}`
	const overseasBody = `{"rt_cd":"0","output2":[{"xymd":"20250708","clos":"100"}]}`
	day := datex.New(2025, 7, 8)

	domestic := func(srvClient *http.Client, url string, mgr *TokenManager) *DomesticPriceClient {
		return &DomesticPriceClient{Session: testSession(srvClient, url, "real", mgr)}
	}
	overseas := func(srvClient *http.Client, url string, mgr *TokenManager) *OverseasPriceClient {
		return &OverseasPriceClient{Session: testSession(srvClient, url, "real", mgr)}
	}
	first := func(points []HistoricalPoint, err error) (float64, error) {
		if err != nil || len(points) == 0 {
			return 0, err
		}
		return points[0].Price, nil
	}

	for _, tc := range []struct {
		name, body string
		fetch      func(c *http.Client, url string, mgr *TokenManager) (float64, error)
	}{
		{"domestic close", domesticBody, func(c *http.Client, url string, mgr *TokenManager) (float64, error) {
			return domestic(c, url, mgr).FetchHistoricalClose("005930", day)
		}},
		{"domestic range", domesticBody, func(c *http.Client, url string, mgr *TokenManager) (float64, error) {
			return first(domestic(c, url, mgr).FetchHistoricalRange("005930", day, day))
		}},
		{"overseas close", overseasBody, func(c *http.Client, url string, mgr *TokenManager) (float64, error) {
			return overseas(c, url, mgr).FetchHistoricalClose("NASD", "QQQ", day)
		}},
		{"overseas range", overseasBody, func(c *http.Client, url string, mgr *TokenManager) (float64, error) {
			return first(overseas(c, url, mgr).FetchHistoricalRange("NASD", "QQQ", day, day))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, mgr := retryServer(t, tc.body)
			price, err := tc.fetch(srv.Client(), srv.URL, mgr)
			if err != nil {
				t.Fatalf("expired token was not refreshed: %v", err)
			}
			if price != 100 {
				t.Errorf("price = %v, want 100 from the retried request", price)
			}
		})
	}
}

// KIS reports business failures as HTTP 200 with a non-zero rt_cd. The domestic
// price calls must surface it instead of parsing the empty output as price 0.
func TestDomesticPriceCallsReportBusinessError(t *testing.T) {
	client, baseURL := makeClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"rt_cd":"1","msg_cd":"ERR01","msg1":"invalid request","output":{},"output2":[]}`)
	}))
	mgr := makeManager(t, "tok")
	pc := &DomesticPriceClient{Session: testSession(client, baseURL, "real", mgr)}
	day := datex.New(2025, 7, 8)

	for _, tc := range []struct {
		name  string
		fetch func() error
	}{
		{"current price", func() error { _, err := pc.FetchCurrentPrice("J", "005930"); return err }},
		{"historical close", func() error { _, err := pc.FetchHistoricalClose("005930", day); return err }},
		{"unified historical close", func() error {
			_, err := (&UnifiedPriceClient{Domestic: pc}).GetHistoricalClose("005930", day, "")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.fetch(); err == nil || !strings.Contains(err.Error(), "ERR01") {
				t.Errorf("err = %v, want the KIS business error ERR01", err)
			}
		})
	}
}
