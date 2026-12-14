package repositories

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kadragon/portfolio-manager/internal/db/sqlc"
	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

// AccountRepository provides account CRUD operations.
type AccountRepository struct {
	q *sqlc.Queries
}

// NewAccountRepository builds an AccountRepository over the given queries handle.
func NewAccountRepository(q *sqlc.Queries) *AccountRepository {
	return &AccountRepository{q: q}
}

// Create inserts a new account with zero cash balance by default.
func (r *AccountRepository) Create(ctx context.Context, name string, cashBalance numeric.Decimal) (models.Account, error) {
	now := ktime.Now()
	krwCash := cashBalance
	usdCash := numeric.Zero
	row, err := r.q.CreateAccount(ctx, sqlc.CreateAccountParams{
		ID:             uuidx.New(),
		Name:           name,
		CashBalance:    cashBalance,
		CashBalanceKrw: &krwCash,
		CashBalanceUsd: &usdCash,
		CreatedAt:      now,
		UpdatedAt:      now,
	})
	if err != nil {
		return models.Account{}, err
	}
	return toAccount(row), nil
}

// ListAll returns all accounts in insertion order.
func (r *AccountRepository) ListAll(ctx context.Context) ([]models.Account, error) {
	rows, err := r.q.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]models.Account, 0, len(rows))
	for _, row := range rows {
		out = append(out, toAccount(row))
	}
	return out, nil
}

// GetByID returns the account with the given id, or nil if absent.
func (r *AccountRepository) GetByID(ctx context.Context, id uuidx.UUID) (*models.Account, error) {
	row, err := r.q.GetAccountByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a := toAccount(row)
	return &a, nil
}

// UpdateNameCash treats manually supplied cash as KRW and clears any USD cash
// component while preserving broker linkage fields.
func (r *AccountRepository) UpdateNameCash(ctx context.Context, id uuidx.UUID, name string, cashBalance numeric.Decimal) (models.Account, error) {
	krwCash := cashBalance
	usdCash := numeric.Zero
	row, err := r.q.UpdateAccountCashBalances(ctx, sqlc.UpdateAccountCashBalancesParams{
		Name:           name,
		CashBalance:    cashBalance,
		CashBalanceKrw: &krwCash,
		CashBalanceUsd: &usdCash,
		UpdatedAt:      ktime.Now(),
		ID:             id,
	})
	if err != nil {
		return models.Account{}, err
	}
	return toAccount(row), nil
}

// UpdateCashBalances atomically stores a broker cash snapshot: the canonical
// KRW aggregate plus its raw KRW and USD components.
func (r *AccountRepository) UpdateCashBalances(
	ctx context.Context,
	id uuidx.UUID,
	name string,
	cashBalance, cashBalanceKRW, cashBalanceUSD numeric.Decimal,
) (models.Account, error) {
	row, err := r.q.UpdateAccountCashBalances(ctx, sqlc.UpdateAccountCashBalancesParams{
		Name:           name,
		CashBalance:    cashBalance,
		CashBalanceKrw: &cashBalanceKRW,
		CashBalanceUsd: &cashBalanceUSD,
		UpdatedAt:      ktime.Now(),
		ID:             id,
	})
	if err != nil {
		return models.Account{}, err
	}
	return toAccount(row), nil
}

// Update writes every editable field of a (name, cash, broker bindings,
// account type); a nil pointer field is stored as NULL.
func (r *AccountRepository) Update(ctx context.Context, a models.Account) (models.Account, error) {
	row, err := r.q.UpdateAccount(ctx, sqlc.UpdateAccountParams{
		Name:           a.Name,
		CashBalance:    a.CashBalance,
		CashBalanceKrw: a.CashBalanceKRW,
		CashBalanceUsd: a.CashBalanceUSD,
		KisAccountNo:   nullString(a.KisAccountNo),
		KisApiKeyID:    nullInt64(a.KisAPIKeyID),
		AccountType:    nullString(a.AccountType),
		TossAccountSeq: nullInt64(a.TossAccountSeq),
		UpdatedAt:      ktime.Now(),
		ID:             a.ID,
	})
	if err != nil {
		return models.Account{}, err
	}
	return toAccount(row), nil
}

// DeleteWithHoldings removes holdings then the account (two sequential statements, parity with Python).
func (r *AccountRepository) DeleteWithHoldings(ctx context.Context, id uuidx.UUID) error {
	if err := r.q.DeleteHoldingsByAccount(ctx, id); err != nil {
		return err
	}
	return r.q.DeleteAccount(ctx, id)
}

func toAccount(row sqlc.Account) models.Account {
	var kisAccountNo *string
	if row.KisAccountNo.Valid {
		kisAccountNo = &row.KisAccountNo.String
	}
	var kisAPIKeyID *int64
	if row.KisApiKeyID.Valid {
		kisAPIKeyID = &row.KisApiKeyID.Int64
	}
	var accountType *string
	if row.AccountType.Valid {
		accountType = &row.AccountType.String
	}
	var tossAccountSeq *int64
	if row.TossAccountSeq.Valid {
		tossAccountSeq = &row.TossAccountSeq.Int64
	}
	return models.Account{
		ID:             row.ID,
		Name:           row.Name,
		CashBalance:    row.CashBalance,
		CashBalanceKRW: row.CashBalanceKrw,
		CashBalanceUSD: row.CashBalanceUsd,
		CreatedAt:      row.CreatedAt.Time,
		UpdatedAt:      row.UpdatedAt.Time,
		KisAccountNo:   kisAccountNo,
		KisAPIKeyID:    kisAPIKeyID,
		AccountType:    accountType,
		TossAccountSeq: tossAccountSeq,
	}
}

func nullString(s *string) sql.NullString {
	if s == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: *s, Valid: true}
}

func nullInt64(v *int64) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *v, Valid: true}
}
