package kis

import (
	"encoding/json"
	"fmt"
	"strings"
)

var excdToPrdtTypeCd = map[string]string{
	"NAS": "512",
	"NYS": "513",
	"AMS": "529",
}

// OverseasStockInfo holds basic info for an overseas stock.
type OverseasStockInfo struct {
	Pdno       string
	PrdtTypeCd string
	Excd       string
	Name       string
	// PrdtClsfName is the product classification name (상품분류명); contains "ETF"
	// for exchange-traded funds.
	PrdtClsfName string
	// EtfRiskCd is the overseas-ETF risk indicator code (해외주식ETF위험지표코드);
	// non-empty only for ETFs.
	EtfRiskCd string
	// EtpTrackMul is the ETP tracking multiple (ETP추적수익율배수); non-zero only
	// for ETPs (ETF/ETN).
	EtpTrackMul string
}

// AssetClass returns "etf" or "stock" derived from the info's classification fields.
func (i OverseasStockInfo) AssetClass() string {
	return ClassifyOverseasAssetClass(i.PrdtClsfName, i.EtfRiskCd, i.EtpTrackMul)
}

// ClassifyOverseasAssetClass maps KIS overseas search-info fields to "etf" or
// "stock". An ETF reports "ETF" in its product classification name, carries an
// overseas-ETF risk indicator code, or has a non-zero ETP tracking multiple.
func ClassifyOverseasAssetClass(prdtClsfName, etfRiskCd, etpTrackMul string) string {
	if strings.Contains(strings.ToUpper(prdtClsfName), "ETF") {
		return "etf"
	}
	if strings.TrimSpace(etfRiskCd) != "" {
		return "etf"
	}
	if m := strings.TrimSpace(etpTrackMul); m != "" && m != "0" {
		return "etf"
	}
	return "stock"
}

// OverseasInfoClient fetches stock name and product info via overseas search-info.
type OverseasInfoClient struct {
	Session *Session
	TrID    string
}

// FetchBasicInfo calls CTPF1702R (or env-configured tr_id) to look up overseas stock metadata.
// excd is the order-form exchange code (e.g. "NAS", "NYS", "AMS").
func (c *OverseasInfoClient) FetchBasicInfo(excd, ticker string) (OverseasStockInfo, error) {
	prdtTypeCd := excdToPrdtTypeCd[excd]
	if prdtTypeCd == "" {
		prdtTypeCd = "512"
	}
	resp, err := c.Session.get("/uapi/overseas-price/v1/quotations/search-info", c.TrID, map[string]string{
		"PRDT_TYPE_CD": prdtTypeCd,
		"PDNO":         ticker,
	}, nil)
	if err != nil {
		return OverseasStockInfo{}, fmt.Errorf("KIS overseas info %s: %w", ticker, err)
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(resp.body, &raw); err != nil {
		return OverseasStockInfo{}, err
	}

	output, err := extractOutputObject(raw)
	if err != nil {
		return OverseasStockInfo{}, fmt.Errorf("KIS overseas info %s: %w", ticker, err)
	}

	name := output["prdt_name"]
	if name == "" {
		name = output["prdt_eng_name"]
	}
	if name == "" {
		name = output["prdt_name120"]
	}
	if name == "" {
		name = output["prdt_abrv_name"]
	}

	pdno := output["pdno"]
	if pdno == "" {
		pdno = ticker
	}

	return OverseasStockInfo{
		Pdno:         pdno,
		PrdtTypeCd:   prdtTypeCd,
		Excd:         excd,
		Name:         name,
		PrdtClsfName: output["prdt_clsf_name"],
		EtfRiskCd:    output["ovrs_stck_etf_risk_drtp_cd"],
		EtpTrackMul:  output["etp_chas_erng_rt_dbnb"],
	}, nil
}

// OverseasSecurityGroup maps an overseas asset class to the KIS security-group
// code used for foreign-listed securities: "etf" → "FE" (해외ETF), "stock" →
// "FS" (해외주식). Any other value yields "" (unclassified). KIS's overseas
// search-info does not return scty_grp_id_cd, so it is derived from the asset
// class; this is relabeling for display/audit only — it carries no new
// eligibility signal (foreign-listed securities are already barred from
// 연금/IRP/ISA).
func OverseasSecurityGroup(assetClass string) string {
	switch assetClass {
	case "etf":
		return "FE"
	case "stock":
		return "FS"
	default:
		return ""
	}
}

// ClassifyAssetClass looks up an overseas ticker and returns "etf" or "stock".
// excd is the order-form exchange code (e.g. "NAS"/"NYS"/"AMS").
func (c *OverseasInfoClient) ClassifyAssetClass(excd, ticker string) (string, error) {
	info, err := c.FetchBasicInfo(excd, ticker)
	if err != nil {
		return "", err
	}
	return info.AssetClass(), nil
}
