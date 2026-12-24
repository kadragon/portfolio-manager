package kis

import (
	"encoding/json"
	"strings"

	"github.com/kadragon/portfolio-manager/internal/datex"
)

const domesticDateBufferDays = 7

// DomesticPriceClient fetches current and historical prices for KOSPI/KOSDAQ stocks.
type DomesticPriceClient struct {
	Session *Session
}

// FetchCurrentPrice calls FHKST01010100 (inquire-price) for a domestic ticker.
// fidCondMrktDivCode is typically "J" for KOSPI/KOSDAQ.
func (c *DomesticPriceClient) FetchCurrentPrice(fidCondMrktDivCode, ticker string) (KisPriceQuote, error) {
	trID, err := TrIDForEnv(c.Session.Env, "FHKST01010100", "FHKST01010100")
	if err != nil {
		return KisPriceQuote{}, err
	}
	resp, err := c.Session.get("/uapi/domestic-stock/v1/quotations/inquire-price", trID, map[string]string{
		"FID_COND_MRKT_DIV_CODE": fidCondMrktDivCode,
		"FID_INPUT_ISCD":         ticker,
	}, nil)
	if err != nil {
		return KisPriceQuote{}, err
	}
	return ParseKoreaPrice(resp.body, ticker), nil
}

// FetchHistoricalClose calls FHKST03010100 (inquire-daily-itemchartprice) for a past date.
// It returns 0 when KIS has no row for that exact date.
func (c *DomesticPriceClient) FetchHistoricalClose(ticker string, targetDate datex.Date) (float64, error) {
	target := targetDate.Time.Format("20060102")
	body, err := c.fetchDaily(ticker, targetDate.Time.AddDate(0, 0, -domesticDateBufferDays).Format("20060102"), target)
	if err != nil {
		return 0, err
	}
	return parseDomesticHistorical(body, target), nil
}

// FetchHistoricalRange calls FHKST03010100 for [startDate, endDate] and returns every
// daily close KIS reports in that window. KIS caps this endpoint at ~100 rows per call,
// so callers backfilling a long span should chunk into multiple calls.
func (c *DomesticPriceClient) FetchHistoricalRange(ticker string, startDate, endDate datex.Date) ([]HistoricalPoint, error) {
	body, err := c.fetchDaily(ticker, startDate.Time.Format("20060102"), endDate.Time.Format("20060102"))
	if err != nil {
		return nil, err
	}
	return parseDomesticHistoricalRange(body), nil
}

// fetchDaily returns the raw daily chart for ticker over [start, end], both YYYYMMDD.
func (c *DomesticPriceClient) fetchDaily(ticker, start, end string) ([]byte, error) {
	trID, err := TrIDForEnv(c.Session.Env, "FHKST03010100", "FHKST03010100")
	if err != nil {
		return nil, err
	}
	resp, err := c.Session.get("/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice", trID, map[string]string{
		"FID_COND_MRKT_DIV_CODE": "J",
		"FID_INPUT_ISCD":         ticker,
		"FID_INPUT_DATE_1":       start,
		"FID_INPUT_DATE_2":       end,
		"FID_PERIOD_DIV_CODE":    "D",
		"FID_ORG_ADJ_PRC":        "1",
	}, nil)
	if err != nil {
		return nil, err
	}
	return resp.body, nil
}

// parseDomesticHistoricalRange keeps a dated row whose close is unusable, with
// Price 0: dropping it would make a session look like a market closure.
func parseDomesticHistoricalRange(data []byte) []HistoricalPoint {
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return nil
	}

	var items []map[string]string
	for _, key := range []string{"output2", "output"} {
		blob, ok := raw[key]
		if !ok {
			continue
		}
		if json.Unmarshal(blob, &items) == nil && len(items) > 0 {
			break
		}
	}

	points := make([]HistoricalPoint, 0, len(items))
	for _, item := range items {
		d, err := parseKISDate(item["stck_bsop_date"])
		if err != nil {
			continue
		}
		points = append(points, HistoricalPoint{Date: d, Price: parseDomesticClose(item)})
	}
	return points
}

func parseDomesticHistorical(data []byte, targetStr string) float64 {
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return 0
	}

	// API returns output2 for chart data; fall back to output if absent.
	var items []map[string]string
	for _, key := range []string{"output2", "output"} {
		blob, ok := raw[key]
		if !ok {
			continue
		}
		if json.Unmarshal(blob, &items) == nil && len(items) > 0 {
			break
		}
		// Single-object fallback
		var single map[string]string
		if json.Unmarshal(blob, &single) == nil {
			items = []map[string]string{single}
			break
		}
	}

	for _, item := range items {
		if item["stck_bsop_date"] == targetStr {
			return parseDomesticClose(item)
		}
	}
	// No row for the date: the market was shut. Another row's close belongs to
	// another day, so the caller decides whether to walk back.
	return 0
}

func parseDomesticClose(item map[string]string) float64 {
	for _, key := range []string{"stck_clpr", "stck_prpr"} {
		if v := strings.TrimSpace(item[key]); v != "" && v != "0" {
			return parseFloat(v)
		}
	}
	return 0
}
