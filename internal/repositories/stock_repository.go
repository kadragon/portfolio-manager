package repositories

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kadragon/portfolio-manager/internal/db/sqlc"
	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

// StockRepository provides stock CRUD operations.
type StockRepository struct {
	q *sqlc.Queries
}

// NewStockRepository builds a StockRepository over the given queries handle.
func NewStockRepository(q *sqlc.Queries) *StockRepository {
	return &StockRepository{q: q}
}

// Create inserts a new stock with an empty name and no exchange.
func (r *StockRepository) Create(ctx context.Context, ticker string, groupID uuidx.UUID) (models.Stock, error) {
	now := ktime.Now()
	row, err := r.q.CreateStock(ctx, sqlc.CreateStockParams{
		ID:        uuidx.New(),
		Ticker:    ticker,
		GroupID:   groupID,
		Exchange:  sql.NullString{Valid: false},
		CreatedAt: now,
		UpdatedAt: now,
		Name:      "",
	})
	if err != nil {
		return models.Stock{}, err
	}
	return toStock(row), nil
}

// ListByGroup returns all stocks for the given group in insertion order.
func (r *StockRepository) ListByGroup(ctx context.Context, groupID uuidx.UUID) ([]models.Stock, error) {
	rows, err := r.q.ListStocksByGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	out := make([]models.Stock, 0, len(rows))
	for _, row := range rows {
		out = append(out, toStock(row))
	}
	return out, nil
}

// ListAll returns every stock in insertion order.
func (r *StockRepository) ListAll(ctx context.Context) ([]models.Stock, error) {
	rows, err := r.q.ListAllStocks(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]models.Stock, 0, len(rows))
	for _, row := range rows {
		out = append(out, toStock(row))
	}
	return out, nil
}

// GetByID returns the stock with the given id, or nil if absent.
func (r *StockRepository) GetByID(ctx context.Context, id uuidx.UUID) (*models.Stock, error) {
	row, err := r.q.GetStockByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s := toStock(row)
	return &s, nil
}

// GetByTicker returns the unique stock with the given ticker, or nil if absent.
func (r *StockRepository) GetByTicker(ctx context.Context, ticker string) (*models.Stock, error) {
	rows, err := r.q.ListStocksByTicker(ctx, ticker)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	if len(rows) > 1 {
		return nil, fmt.Errorf("ticker %q is ambiguous: multiple stocks match", ticker)
	}
	s := toStock(rows[0])
	return &s, nil
}

// ExchangeHint returns the only known exchange for a ticker, if any.
// Price history belongs to a ticker even when several stocks share it.
func (r *StockRepository) ExchangeHint(ctx context.Context, ticker string) (string, error) {
	rows, err := r.q.ListTickerExchanges(ctx, ticker)
	if err != nil {
		return "", err
	}
	switch len(rows) {
	case 0:
		return "", nil
	case 1:
		return rows[0].String, nil
	}
	// Two distinct spellings can name one venue. A third can still conflict.
	hint := models.LongExchangeCode(rows[0].String)
	for _, row := range rows[1:] {
		if models.LongExchangeCode(row.String) != hint {
			return "", nil
		}
	}
	return hint, nil
}

// UpdateTicker changes the stock's ticker symbol.
func (r *StockRepository) UpdateTicker(ctx context.Context, id uuidx.UUID, ticker string) (models.Stock, error) {
	row, err := r.q.UpdateStockTicker(ctx, sqlc.UpdateStockTickerParams{
		Ticker:    ticker,
		UpdatedAt: ktime.Now(),
		ID:        id,
	})
	if err != nil {
		return models.Stock{}, err
	}
	return toStock(row), nil
}

// UpdateGroup moves the stock to a different group.
func (r *StockRepository) UpdateGroup(ctx context.Context, id uuidx.UUID, groupID uuidx.UUID) (models.Stock, error) {
	row, err := r.q.UpdateStockGroup(ctx, sqlc.UpdateStockGroupParams{
		GroupID:   groupID,
		UpdatedAt: ktime.Now(),
		ID:        id,
	})
	if err != nil {
		return models.Stock{}, err
	}
	return toStock(row), nil
}

// UpdateExchange sets the stock's exchange field.
func (r *StockRepository) UpdateExchange(ctx context.Context, id uuidx.UUID, exchange string) (models.Stock, error) {
	row, err := r.q.UpdateStockExchange(ctx, sqlc.UpdateStockExchangeParams{
		Exchange:  sql.NullString{String: exchange, Valid: true},
		UpdatedAt: ktime.Now(),
		ID:        id,
	})
	if err != nil {
		return models.Stock{}, err
	}
	return toStock(row), nil
}

// UpdateAssetClass sets the stock's asset class ("etf" or "stock"); an empty
// value clears it back to NULL (unclassified).
func (r *StockRepository) UpdateAssetClass(ctx context.Context, id uuidx.UUID, assetClass string) (models.Stock, error) {
	row, err := r.q.UpdateStockAssetClass(ctx, sqlc.UpdateStockAssetClassParams{
		AssetClass: sql.NullString{String: assetClass, Valid: assetClass != ""},
		UpdatedAt:  ktime.Now(),
		ID:         id,
	})
	if err != nil {
		return models.Stock{}, err
	}
	return toStock(row), nil
}

// UpdateSecurityGroup sets the stock's KIS security-group code (scty_grp_id_cd);
// an empty value clears it back to NULL (unclassified).
func (r *StockRepository) UpdateSecurityGroup(ctx context.Context, id uuidx.UUID, securityGroup string) (models.Stock, error) {
	row, err := r.q.UpdateStockSecurityGroup(ctx, sqlc.UpdateStockSecurityGroupParams{
		SecurityGroup: sql.NullString{String: securityGroup, Valid: securityGroup != ""},
		UpdatedAt:     ktime.Now(),
		ID:            id,
	})
	if err != nil {
		return models.Stock{}, err
	}
	return toStock(row), nil
}

// UpdateName sets the stock's display name.
func (r *StockRepository) UpdateName(ctx context.Context, id uuidx.UUID, name string) (models.Stock, error) {
	row, err := r.q.UpdateStockName(ctx, sqlc.UpdateStockNameParams{
		Name:      name,
		UpdatedAt: ktime.Now(),
		ID:        id,
	})
	if err != nil {
		return models.Stock{}, err
	}
	return toStock(row), nil
}

// Delete removes the stock with the given id.
func (r *StockRepository) Delete(ctx context.Context, id uuidx.UUID) error {
	return r.q.DeleteStock(ctx, id)
}

func toStock(row sqlc.Stock) models.Stock {
	var exchange *string
	if row.Exchange.Valid {
		exchange = &row.Exchange.String
	}
	var assetClass *string
	if row.AssetClass.Valid {
		assetClass = &row.AssetClass.String
	}
	var securityGroup *string
	if row.SecurityGroup.Valid {
		securityGroup = &row.SecurityGroup.String
	}
	return models.Stock{
		ID:            row.ID,
		Ticker:        row.Ticker,
		GroupID:       row.GroupID,
		Exchange:      exchange,
		Name:          row.Name,
		AssetClass:    assetClass,
		SecurityGroup: securityGroup,
		CreatedAt:     row.CreatedAt.Time,
		UpdatedAt:     row.UpdatedAt.Time,
	}
}
