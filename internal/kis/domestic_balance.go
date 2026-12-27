package kis

import (
	"fmt"
	"sort"
	"strings"

	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/shopspring/decimal"
)

// DomesticBalanceClient fetches domestic account balance from the KIS API.
type DomesticBalanceClient struct {
	Session *Session
}

// FetchAccountSnapshot fetches cash balance and holdings via paginated KIS balance API.
// Holdings in the returned snapshot are sorted by ticker (matches Python's sorted()).
func (c *DomesticBalanceClient) FetchAccountSnapshot(cano, acntPrdtCd string) (models.KisAccountSnapshot, error) {
	trID, err := balanceTrIDForEnv(c.Session.Env)
	if err != nil {
		return models.KisAccountSnapshot{}, err
	}

	type cursor struct{ fk, nk string }
	var page cursor
	seen := map[cursor]bool{page: true}
	var headers map[string]string
	cashBalance := numeric.Zero
	hasCash := false
	holdingQty := map[string]decimal.Decimal{} // ticker → aggregated qty
	holdingName := map[string]string{}         // ticker → first seen name

	for {
		params := map[string]string{
			"CANO":                  cano,
			"ACNT_PRDT_CD":          acntPrdtCd,
			"AFHR_FLPR_YN":          "N",
			"OFL_YN":                "",
			"INQR_DVSN":             "01",
			"UNPR_DVSN":             "01",
			"FUND_STTL_ICLD_YN":     "N",
			"FNCG_AMT_AUTO_RDPT_YN": "N",
			"PRCS_DVSN":             "00",
			"CTX_AREA_FK100":        page.fk,
			"CTX_AREA_NK100":        page.nk,
		}
		resp, err := c.Session.get("/uapi/domestic-stock/v1/trading/inquire-balance", trID, params, headers)
		if err != nil {
			return models.KisAccountSnapshot{}, err
		}

		output1 := toSliceOfMaps(resp.data["output1"])
		// Reconciliation treats every missing position as sold. Never accept
		// a missing page or let toSliceOfMaps silently drop malformed rows.
		if rows, ok := resp.data["output1"].([]any); output1 == nil || (ok && len(rows) != len(output1)) {
			return models.KisAccountSnapshot{}, fmt.Errorf("KIS balance: missing or invalid output1")
		}
		output2 := toSliceOfMaps(resp.data["output2"])

		for _, item := range output1 {
			ticker := strings.TrimSpace(strVal(item, "pdno"))
			if ticker == "" && strings.TrimSpace(strVal(item, "hldg_qty")) == "" {
				return models.KisAccountSnapshot{}, fmt.Errorf("KIS balance: empty position in output1")
			}
			if ticker == "" {
				continue
			}
			qty, err := decimal.NewFromString(strings.TrimSpace(strVal(item, "hldg_qty")))
			if err != nil {
				return models.KisAccountSnapshot{}, fmt.Errorf("KIS balance: invalid hldg_qty for %s", ticker)
			}
			if !qty.IsPositive() {
				continue
			}
			if prev, ok := holdingQty[ticker]; ok {
				holdingQty[ticker] = prev.Add(qty)
			} else {
				holdingQty[ticker] = qty
			}
			if _, hasName := holdingName[ticker]; !hasName {
				name := strings.TrimSpace(strVal(item, "prdt_name"))
				if name != "" {
					holdingName[ticker] = name
				}
			}
		}

		if len(output2) > 0 {
			cash, reported, err := parseCashBalance(output2[0])
			if err != nil {
				return models.KisAccountSnapshot{}, err
			}
			if reported {
				cashBalance, hasCash = cash, true
			}
		}

		// KIS inquire-balance uses F and M for pages with more results.
		if cont := resp.header.Get("tr_cont"); cont != "F" && cont != "M" {
			break
		}
		page.fk = strings.TrimSpace(strVal(resp.data, "ctx_area_fk100"))
		page.nk = strings.TrimSpace(strVal(resp.data, "ctx_area_nk100"))
		// Replaying a page would count its positions twice.
		if seen[page] {
			return models.KisAccountSnapshot{}, fmt.Errorf("KIS balance: repeated continuation cursor")
		}
		seen[page] = true
		headers = map[string]string{"tr_cont": "N"}
	}

	tickers := make([]string, 0, len(holdingQty))
	for t := range holdingQty {
		tickers = append(tickers, t)
	}
	sort.Strings(tickers)

	holdings := make([]models.KisHoldingPosition, 0, len(tickers))
	for _, t := range tickers {
		holdings = append(holdings, models.KisHoldingPosition{
			Ticker:   t,
			Quantity: numeric.Wrap(holdingQty[t]),
			Name:     holdingName[t],
		})
	}

	usdCash := numeric.Zero
	return models.KisAccountSnapshot{
		CashBalance:         cashBalance,
		PreserveCashBalance: !hasCash,
		CashBalanceKRW:      &cashBalance,
		CashBalanceUSD:      &usdCash,
		Holdings:            holdings,
	}, nil
}

func balanceTrIDForEnv(env string) (string, error) {
	return TrIDForEnv(env, "TTTC8434R", "VTTC8434R")
}

// parseCashBalance checks keys in order: prvs_rcdl_excc_amt (가수도정산금액, D+2 settled) →
// dnca_tot_amt → ord_psbl_cash → tot_dnca_amt.
// "0" terminates the chain and returns 0 (real zero balance).
// Nil or empty string skips the key and falls through to the next candidate.
// The boolean distinguishes an explicit zero from an unreported balance.
func parseCashBalance(row map[string]any) (numeric.Decimal, bool, error) {
	for _, key := range []string{"prvs_rcdl_excc_amt", "dnca_tot_amt", "ord_psbl_cash", "tot_dnca_amt"} {
		s := strings.TrimSpace(strVal(row, key))
		if s == "" {
			continue
		}
		balance, err := numeric.FromString(s)
		if err != nil {
			return numeric.Zero, false, fmt.Errorf("KIS balance: invalid %s", key)
		}
		return balance, true, nil
	}
	return numeric.Zero, false, nil
}

func parseDecimal(s string) decimal.Decimal {
	s = strings.TrimSpace(s)
	if s == "" {
		return decimal.Zero
	}
	d, err := decimal.NewFromString(s)
	if err != nil {
		return decimal.Zero
	}
	return d
}

func strVal(m map[string]any, key string) string {
	if v, ok := m[key]; ok && v != nil {
		return fmt.Sprintf("%v", v)
	}
	return ""
}

func toSliceOfMaps(v any) []map[string]any {
	if v == nil {
		return nil
	}
	if m, ok := v.(map[string]any); ok {
		return []map[string]any{m}
	}
	if s, ok := v.([]any); ok {
		result := make([]map[string]any, 0, len(s))
		for _, item := range s {
			if m, ok := item.(map[string]any); ok {
				result = append(result, m)
			}
		}
		return result
	}
	return nil
}
