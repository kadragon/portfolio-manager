package models

// KIS names each US exchange with two codes. The long form (NASD/NYSE/AMEX) is
// what orders take and what stocks.exchange holds; the short form (NAS/NYS/AMS)
// is what quotation endpoints take and what stock_prices.exchange holds. Rows
// written before that split may hold the short form in stocks.exchange.
var usExchangeCodes = []struct{ long, short string }{
	{"NASD", "NAS"},
	{"NYSE", "NYS"},
	{"AMEX", "AMS"},
}

// ShortExchangeCode returns the short form of a US exchange code. Any other
// value, including a code already in short form, is returned unchanged.
func ShortExchangeCode(code string) string {
	for _, c := range usExchangeCodes {
		if c.long == code {
			return c.short
		}
	}
	return code
}

// LongExchangeCode returns the long form of a US exchange code. Any other
// value, including a code already in long form, is returned unchanged.
func LongExchangeCode(code string) string {
	for _, c := range usExchangeCodes {
		if c.short == code {
			return c.long
		}
	}
	return code
}
