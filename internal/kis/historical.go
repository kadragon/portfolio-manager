package kis

import (
	"encoding/json"
	"time"

	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/ktime"
)

// HistoricalPoint is one day's close from a period/range price fetch.
type HistoricalPoint struct {
	Date  datex.Date
	Price float64
}

// parseKISDate parses KIS's "YYYYMMDD" date form (stck_bsop_date / xymd) into a datex.Date.
func parseKISDate(s string) (datex.Date, error) {
	t, err := time.ParseInLocation("20060102", s, ktime.KST)
	if err != nil {
		return datex.Date{}, err
	}
	return datex.Date{Time: t}, nil
}

// historicalRows accepts the same daily response shapes for exact dates and
// ranges. KIS can return a single row as an object instead of an array.
func historicalRows(data []byte, dateKey string, keys ...string) []map[string]string {
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil {
		return nil
	}

	var items []map[string]string
	for _, key := range keys {
		blob, ok := raw[key]
		if !ok {
			continue
		}
		if json.Unmarshal(blob, &items) == nil && len(items) > 0 {
			return items
		}
		var single map[string]string
		if json.Unmarshal(blob, &single) != nil {
			continue
		}
		// An undated object must not hide rows under the domestic fallback key.
		if _, err := parseKISDate(single[dateKey]); err == nil {
			return []map[string]string{single}
		}
	}
	// A field type error can leave dated rows in the array. Keep them so
	// price repair still sees evidence that the market traded on those dates.
	return items
}
