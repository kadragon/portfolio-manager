package models

import (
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

// MatchAccountName prefers the first full match, then a unique case-insensitive
// substring. An ambiguous query returns candidate names in input order.
func MatchAccountName(accounts []Account, name string, equal func(string, string) bool) (match *Account, ambiguous []string) {
	for i := range accounts {
		if equal(accounts[i].Name, name) {
			return &accounts[i], nil
		}
	}
	lower := strings.ToLower(name)
	for i := range accounts {
		a := &accounts[i]
		if strings.Contains(strings.ToLower(a.Name), lower) {
			match = a
			ambiguous = append(ambiguous, a.Name)
		}
	}
	if len(ambiguous) > 1 {
		return nil, ambiguous
	}
	return match, nil
}
