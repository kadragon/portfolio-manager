package kis

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/models"
)

const overseasDateBufferDays = 7

// OverseasPriceClient fetches current and historical prices for overseas stocks.
type OverseasPriceClient struct {
	Session *Session
}

// FetchCurrentPrice calls HHDFS00000300 (overseas-price inquire) for ticker on excd exchange.
// excd is the long code (e.g. "NASD", "NYSE", "AMEX"); the request sends its short form.
func (c *OverseasPriceClient) FetchCurrentPrice(excd, ticker string) (KisPriceQuote, error) {
	trID, err := TrIDForEnv(c.Session.Env, "HHDFS00000300", "HHDFS00000300")
	if err != nil {
		return KisPriceQuote{}, err
	}
	resp, err := c.Session.get("/uapi/overseas-price/v1/quotations/price", trID, map[string]string{
		"AUTH": "",
		"EXCD": models.ShortExchangeCode(excd),
		"SYMB": ticker,
	}, nil)
	if err != nil {
		return KisPriceQuote{}, fmt.Errorf("KIS price [%s@%s]: %w", ticker, excd, err)
	}
	return ParseUSPrice(resp.body, ticker, excd), nil
}

// FetchHistoricalClose calls HHDFS76240000 (overseas dailyprice) for a past date.
// It returns 0 when KIS has no row for that exact date.
func (c *OverseasPriceClient) FetchHistoricalClose(excd, ticker string, targetDate datex.Date) (float64, error) {
	body, err := c.fetchDaily(excd, ticker, targetDate)
	if err != nil {
		return 0, err
	}
	return parseOverseasHistorical(body, targetDate.Time.Format("20060102")), nil
}

// FetchHistoricalRange calls HHDFS76240000 (overseas dailyprice) and returns every daily
// close KIS reports at or after startDate, up to endDate. This endpoint only takes a single
// end-anchor date (BYMD) and walks backward, so results after endDate are filtered client-side
// and results are capped at whatever row count KIS returns per call (~100).
func (c *OverseasPriceClient) FetchHistoricalRange(excd, ticker string, startDate, endDate datex.Date) ([]HistoricalPoint, error) {
	body, err := c.fetchDaily(excd, ticker, endDate)
	if err != nil {
		return nil, err
	}
	points := parseOverseasHistoricalRange(body)
	filtered := make([]HistoricalPoint, 0, len(points))
	for _, p := range points {
		if p.Date.ISO() < startDate.ISO() || p.Date.ISO() > endDate.ISO() {
			continue
		}
		filtered = append(filtered, p)
	}
	return filtered, nil
}

// fetchDaily returns the raw daily prices for ticker on excd, anchored so that
// lastDate itself falls within the returned range.
func (c *OverseasPriceClient) fetchDaily(excd, ticker string, lastDate datex.Date) ([]byte, error) {
	trID, err := TrIDForEnv(c.Session.Env, "HHDFS76240000", "HHDFS76240000")
	if err != nil {
		return nil, err
	}
	resp, err := c.Session.get("/uapi/overseas-price/v1/quotations/dailyprice", trID, map[string]string{
		"AUTH": "",
		"EXCD": models.ShortExchangeCode(excd),
		"SYMB": ticker,
		"GUBN": "0",
		"BYMD": lastDate.Time.AddDate(0, 0, overseasDateBufferDays).Format("20060102"),
		"MODP": "0",
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("KIS dailyprice [%s@%s]: %w", ticker, excd, err)
	}
	return resp.body, nil
}

// parseOverseasHistoricalRange keeps a dated row whose close is unusable, with
// Price 0: dropping it would make a session look like a market closure.
func parseOverseasHistoricalRange(data []byte) []HistoricalPoint {
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return nil
	}

	var items []map[string]string
	if blob, ok := raw["output2"]; ok {
		_ = json.Unmarshal(blob, &items)
	}

	points := make([]HistoricalPoint, 0, len(items))
	for _, item := range items {
		d, err := parseKISDate(item["xymd"])
		if err != nil {
			continue
		}
		points = append(points, HistoricalPoint{Date: d, Price: parseFloat(strings.TrimSpace(item["clos"]))})
	}
	return points
}

func parseOverseasHistorical(data []byte, targetStr string) float64 {
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return 0
	}

	var items []map[string]string
	if blob, ok := raw["output2"]; ok {
		if json.Unmarshal(blob, &items) != nil || len(items) == 0 {
			// Single object fallback
			var single map[string]string
			if json.Unmarshal(blob, &single) == nil {
				items = []map[string]string{single}
			}
		}
	}

	for _, item := range items {
		if item["xymd"] == targetStr {
			return parseFloat(strings.TrimSpace(item["clos"]))
		}
	}
	// No row for the date: the market was shut. Another row's close belongs to
	// another day, so the caller decides whether to walk back.
	return 0
}
