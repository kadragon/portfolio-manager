package services

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/kadragon/portfolio-manager/internal/numeric"
)

// EximClient fetches exchange rates from the Korea EXIM Bank open API.
// Base URL: https://oapi.koreaexim.go.kr
type EximClient struct {
	HTTPClient *http.Client
	BaseURL    string
	AuthKey    string
}

type eximEntry struct {
	Result   int    `json:"result"`
	CurUnit  string `json:"cur_unit"`
	DealBasR string `json:"deal_bas_r"`
}

// FetchUSDRate returns the USD/KRW deal base rate for searchDate (YYYYMMDD format).
// Returns an error when USD is not present in the response.
func (c *EximClient) FetchUSDRate(searchDate string) (float64, error) {
	rate, err := c.FetchPublishedUSDRate(context.Background(), searchDate)
	if err != nil {
		return 0, err
	}
	if rate.IsZero() {
		return 0, fmt.Errorf("EXIM: USD rate not found for %s", searchDate)
	}
	return rate.InexactFloat64(), nil
}

// FetchPublishedUSDRate returns zero for dates with no publication (an empty
// response array). Provider errors and invalid rate data return errors.
func (c *EximClient) FetchPublishedUSDRate(ctx context.Context, searchDate string) (numeric.Decimal, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.BaseURL+"/site/program/financial/exchangeJSON", nil)
	if err != nil {
		return numeric.Zero, fmt.Errorf("EXIM request: %w", err)
	}
	q := req.URL.Query()
	q.Set("authkey", c.AuthKey)
	q.Set("searchdate", searchDate)
	q.Set("data", "AP01")
	req.URL.RawQuery = q.Encode()

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		// The transport error can contain the authenticated URL.
		if ctx.Err() != nil {
			return numeric.Zero, fmt.Errorf("EXIM request: %w", ctx.Err())
		}
		return numeric.Zero, fmt.Errorf("EXIM request failed for %s", searchDate)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return numeric.Zero, fmt.Errorf("EXIM read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return numeric.Zero, fmt.Errorf("EXIM HTTP %d", resp.StatusCode)
	}

	var entries []eximEntry
	if err := json.Unmarshal(body, &entries); err != nil {
		return numeric.Zero, fmt.Errorf("EXIM decode response: %w", err)
	}
	for _, e := range entries {
		if e.Result != 0 && e.Result != 1 {
			return numeric.Zero, fmt.Errorf("EXIM result %d for %s", e.Result, searchDate)
		}
		if e.CurUnit == "USD" {
			raw := strings.ReplaceAll(e.DealBasR, ",", "")
			rate, err := numeric.FromString(raw)
			if err != nil || !rate.IsPositive() {
				return numeric.Zero, fmt.Errorf("EXIM: invalid deal_bas_r for USD on %s", searchDate)
			}
			return rate, nil
		}
	}
	if entries == nil || len(entries) > 0 {
		return numeric.Zero, fmt.Errorf("EXIM: USD rate not found for %s", searchDate)
	}
	return numeric.Zero, nil
}
