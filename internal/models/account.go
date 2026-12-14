package models

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

// Account type values. Drive tax/eligibility rules in the rebalance engine.
const (
	AccountTypeBrokerage = "brokerage" // 위탁: anything
	AccountTypeIRP       = "irp"       // IRP: domestic-listed ETFs/funds only
	AccountTypePension   = "pension"   // 연금저축: domestic-listed ETFs/funds only
	AccountTypeISA       = "isa"       // ISA(중개형): domestic-listed (ETF or stock)
)

// ValidAccountType reports whether s is a recognized account type.
func ValidAccountType(s string) bool {
	switch s {
	case AccountTypeBrokerage, AccountTypeIRP, AccountTypePension, AccountTypeISA:
		return true
	default:
		return false
	}
}

type Account struct {
	ID             uuidx.UUID
	Name           string
	CashBalance    numeric.Decimal
	CashBalanceKRW *numeric.Decimal
	CashBalanceUSD *numeric.Decimal
	CreatedAt      time.Time
	UpdatedAt      time.Time
	KisAccountNo   *string
	KisAPIKeyID    *int64
	// AccountType is the tax/eligibility class: "brokerage", "irp", "pension"
	// (연금저축), or "isa". nil = unclassified (treated strictly: buys blocked).
	AccountType    *string
	TossAccountSeq *int64
}

// Broker names which broker an account is linked to.
type Broker int

const (
	BrokerNone Broker = iota
	BrokerToss
	BrokerKIS
)

// KISLink is a parsed KIS account binding: the 8-digit CANO, the 2-digit
// account-product code, and the API key set that services it (nil = key 1).
type KISLink struct {
	CANO       string
	AcntPrdtCd string
	KeyID      *int64
}

// Broker reports the account's linked broker. Toss wins when both links are
// set; a blank KIS account number counts as unlinked.
func (a Account) Broker() Broker {
	switch {
	case a.TossAccountSeq != nil:
		return BrokerToss
	case a.KisAccountNo != nil && strings.TrimSpace(*a.KisAccountNo) != "":
		return BrokerKIS
	default:
		return BrokerNone
	}
}

// TossAccountSeqString returns the Toss accountSeq as the string the Toss API
// takes, or an error when the account is not Toss-linked.
func (a Account) TossAccountSeqString() (string, error) {
	if a.TossAccountSeq == nil {
		return "", fmt.Errorf("account %q is not linked to a Toss accountSeq", a.Name)
	}
	return strconv.FormatInt(*a.TossAccountSeq, 10), nil
}

// KISLink parses the account's KIS binding, or errors when no KIS account
// number is linked or it is not 8+2 digits. It ignores any Toss link; use
// Broker to pick between the two.
func (a Account) KISLink() (KISLink, error) {
	if a.KisAccountNo == nil || strings.TrimSpace(*a.KisAccountNo) == "" {
		return KISLink{}, fmt.Errorf("account %q has no KIS account number linked", a.Name)
	}
	cano, prdt, err := ParseKISAccountNo(*a.KisAccountNo)
	if err != nil {
		return KISLink{}, fmt.Errorf("account %q: %w", a.Name, err)
	}
	return KISLink{CANO: cano, AcntPrdtCd: prdt, KeyID: a.KisAPIKeyID}, nil
}

// NotLinkedError is the error for an account with neither broker link.
func (a Account) NotLinkedError() error {
	return fmt.Errorf("account %q is not linked to KIS or Toss", a.Name)
}

// ClearKISAccountNo unlinks KIS. The API key id only selects which key set
// services the KIS number, so it is cleared with it; a caller that sets a key
// id explicitly does so after this call.
func (a *Account) ClearKISAccountNo() {
	a.KisAccountNo = nil
	a.KisAPIKeyID = nil
}

// ParseKISAccountNo extracts the 8-digit CANO and 2-digit account-product
// code from a KIS account number such as "12345678-01" or "1234567801".
func ParseKISAccountNo(s string) (cano, acntPrdtCd string, err error) {
	var digits strings.Builder
	for _, ch := range s {
		if ch >= '0' && ch <= '9' {
			digits.WriteRune(ch)
		}
	}
	d := digits.String()
	if len(d) != 10 {
		return "", "", fmt.Errorf("invalid KIS account number format (need 8+2 digits): %q", s)
	}
	return d[:8], d[8:], nil
}

// MatchAccountRef matches UUIDs and names. A UUID that conflicts with a name
// match is ambiguous. Names prefer a unique full match, then a unique
// case-insensitive substring. A unique case-exact name breaks ties.
// Ambiguity returns the original candidate names in input order.
func MatchAccountRef(accounts []Account, name string, equal func(string, string) bool) (match *Account, ambiguous []string) {
	return matchAccountRef(accounts, name, equal, func(value string) string { return value })
}

// MatchOrderAccountRef matches UUIDs or compares names after trimming whitespace.
// Multiple full matches involving a padded name are ambiguous because trimming
// must never change which account a previously valid order selects.
func MatchOrderAccountRef(accounts []Account, name string) (match *Account, ambiguous []string) {
	return matchAccountRef(accounts, strings.TrimSpace(name), strings.EqualFold, strings.TrimSpace)
}

func matchAccountRef(accounts []Account, ref string, equal func(string, string) bool, normalize func(string) string) (*Account, []string) {
	nameMatch, ambiguous := matchAccountName(accounts, ref, equal, normalize)
	id, err := uuidx.Parse(ref)
	if err != nil {
		return nameMatch, ambiguous
	}
	for i := range accounts {
		account := &accounts[i]
		if account.ID != id {
			continue
		}
		if nameMatch != nil && nameMatch != account {
			ambiguous = []string{nameMatch.Name}
		}
		if len(ambiguous) > 0 {
			return nil, append(ambiguous, account.Name)
		}
		return account, nil
	}
	return nameMatch, ambiguous
}

func matchAccountName(accounts []Account, name string, equal func(string, string) bool, normalize func(string) string) (match *Account, ambiguous []string) {
	normalizedMatch := false
	for i := range accounts {
		rawName := accounts[i].Name
		candidate := normalize(rawName)
		if equal(candidate, name) {
			match = &accounts[i]
			ambiguous = append(ambiguous, rawName)
			normalizedMatch = normalizedMatch || candidate != rawName
		}
	}
	if len(ambiguous) > 1 {
		if normalizedMatch {
			return nil, ambiguous
		}
		var exact *Account
		for i := range accounts {
			if accounts[i].Name == name {
				if exact != nil {
					return nil, ambiguous
				}
				exact = &accounts[i]
			}
		}
		if exact != nil {
			return exact, nil
		}
		return nil, ambiguous
	}
	if match != nil {
		return match, nil
	}
	ambiguous = nil
	lower := strings.ToLower(name)
	for i := range accounts {
		a := &accounts[i]
		if strings.Contains(strings.ToLower(normalize(a.Name)), lower) {
			match = a
			ambiguous = append(ambiguous, a.Name)
		}
	}
	if len(ambiguous) > 1 {
		return nil, ambiguous
	}
	return match, nil
}
