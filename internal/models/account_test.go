package models

import (
	"strings"
	"testing"
)

func strPtr(s string) *string { return &s }
func i64Ptr(v int64) *int64   { return &v }

func TestAccountBroker(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		acct Account
		want Broker
	}{
		{"unlinked", Account{}, BrokerNone},
		{"blank KIS number", Account{KisAccountNo: strPtr("  ")}, BrokerNone},
		{"KIS", Account{KisAccountNo: strPtr("12345678-01")}, BrokerKIS},
		{"Toss", Account{TossAccountSeq: i64Ptr(42)}, BrokerToss},
		{"both prefers Toss", Account{KisAccountNo: strPtr("12345678-01"), TossAccountSeq: i64Ptr(42)}, BrokerToss},
	}
	for _, tc := range cases {
		if got := tc.acct.Broker(); got != tc.want {
			t.Errorf("%s: Broker() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestAccountTossAccountSeqString(t *testing.T) {
	t.Parallel()
	seq, err := Account{Name: "TOSS", TossAccountSeq: i64Ptr(42)}.TossAccountSeqString()
	if err != nil || seq != "42" {
		t.Fatalf("got %q, %v; want 42", seq, err)
	}
	_, err = Account{Name: "ISA"}.TossAccountSeqString()
	if err == nil || err.Error() != `account "ISA" is not linked to a Toss accountSeq` {
		t.Fatalf("unlinked error = %v", err)
	}
}

func TestAccountKISLink(t *testing.T) {
	t.Parallel()
	link, err := Account{Name: "ISA", KisAccountNo: strPtr("12345678-01"), KisAPIKeyID: i64Ptr(2)}.KISLink()
	if err != nil || link.CANO != "12345678" || link.AcntPrdtCd != "01" || link.KeyID == nil || *link.KeyID != 2 {
		t.Fatalf("got %+v, %v", link, err)
	}
	if _, err := (Account{Name: "ISA", KisAccountNo: strPtr(" ")}).KISLink(); err == nil ||
		err.Error() != `account "ISA" has no KIS account number linked` {
		t.Fatalf("blank number error = %v", err)
	}
	if _, err := (Account{Name: "ISA", KisAccountNo: strPtr("1234")}).KISLink(); err == nil ||
		!strings.Contains(err.Error(), "need 8+2 digits") {
		t.Fatalf("malformed number error = %v", err)
	}
}

func TestParseKISAccountNo(t *testing.T) {
	t.Parallel()
	for in, ok := range map[string]bool{"12345678-01": true, "1234567801": true, "1234567-01": false, "": false} {
		cano, prdt, err := ParseKISAccountNo(in)
		if ok != (err == nil) {
			t.Errorf("%q: err = %v, want ok=%v", in, err, ok)
		}
		if ok && (cano != "12345678" || prdt != "01") {
			t.Errorf("%q: got %q/%q", in, cano, prdt)
		}
	}
}

func TestAccountClearKISAccountNoCascadesKeyID(t *testing.T) {
	t.Parallel()
	a := Account{KisAccountNo: strPtr("12345678-01"), KisAPIKeyID: i64Ptr(2), TossAccountSeq: i64Ptr(7)}
	a.ClearKISAccountNo()
	if a.KisAccountNo != nil || a.KisAPIKeyID != nil {
		t.Fatalf("KIS link not cleared: %+v", a)
	}
	if a.TossAccountSeq == nil {
		t.Fatal("Toss link must survive a KIS clear")
	}
}

func TestMatchAccountNameRejectsMultipleEqualMatches(t *testing.T) {
	accounts := []Account{{Name: "ISA"}, {Name: "isa"}, {Name: "연금저축"}}
	match, ambiguous := MatchAccountName(accounts, "Isa", strings.EqualFold)
	if match != nil || len(ambiguous) != 2 || ambiguous[0] != "ISA" || ambiguous[1] != "isa" {
		t.Fatalf("got match=%v ambiguous=%v, want nil and [ISA isa]", match, ambiguous)
	}
	// A case-exact name among the case-insensitive matches is not ambiguous.
	if match, ambiguous := MatchAccountName(accounts, "isa", strings.EqualFold); match == nil || match.Name != "isa" || ambiguous != nil {
		t.Fatalf("case-exact: got match=%v ambiguous=%v, want isa", match, ambiguous)
	}
	// Identical names stay ambiguous.
	dup := []Account{{Name: "ISA"}, {Name: "ISA"}}
	if match, ambiguous := MatchAccountName(dup, "ISA", strings.EqualFold); match != nil || len(ambiguous) != 2 {
		t.Fatalf("duplicates: got match=%v ambiguous=%v, want ambiguous", match, ambiguous)
	}
	exact := func(a, b string) bool { return a == b }
	if match, ambiguous := MatchAccountName(accounts, "isa", exact); match == nil || match.Name != "isa" || ambiguous != nil {
		t.Fatalf("exact equality: got match=%v ambiguous=%v, want isa", match, ambiguous)
	}
	padded := []Account{{Name: "ISA "}, {Name: "ISA"}}
	if match, ambiguous := MatchAccountName(padded, "ISA", exact); match != &padded[1] || ambiguous != nil {
		t.Fatalf("exact equality with padded sibling: got match=%v ambiguous=%v, want ISA", match, ambiguous)
	}
}
