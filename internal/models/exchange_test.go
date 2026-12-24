package models

import "testing"

func TestExchangeCodeForms(t *testing.T) {
	cases := []struct{ in, short, long string }{
		{"NASD", "NAS", "NASD"},
		{"NYSE", "NYS", "NYSE"},
		{"AMEX", "AMS", "AMEX"},
		{"NAS", "NAS", "NASD"},
		{"NYS", "NYS", "NYSE"},
		{"AMS", "AMS", "AMEX"},
		{"", "", ""},
		{"nasd", "nasd", "nasd"},
		{"OTHER", "OTHER", "OTHER"},
	}
	for _, tc := range cases {
		if got := ShortExchangeCode(tc.in); got != tc.short {
			t.Errorf("ShortExchangeCode(%q) = %q, want %q", tc.in, got, tc.short)
		}
		if got := LongExchangeCode(tc.in); got != tc.long {
			t.Errorf("LongExchangeCode(%q) = %q, want %q", tc.in, got, tc.long)
		}
	}
}
