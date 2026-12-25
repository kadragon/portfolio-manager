package repositories

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/db/sqlc"
	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/numeric"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

// StockPriceRepository caches stock prices by ticker and date.
type StockPriceRepository struct {
	q *sqlc.Queries
}

// NewStockPriceRepository builds a StockPriceRepository.
func NewStockPriceRepository(q *sqlc.Queries) *StockPriceRepository {
	return &StockPriceRepository{q: q}
}

// GetByTickerAndDate returns the cached price for (ticker, date), or nil if absent.
func (r *StockPriceRepository) GetByTickerAndDate(ctx context.Context, ticker string, priceDate datex.Date) (*models.StockPrice, error) {
	row, err := r.q.GetStockPriceByTickerAndDate(ctx, sqlc.GetStockPriceByTickerAndDateParams{
		Ticker:    ticker,
		PriceDate: priceDate,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sp := toStockPrice(row)
	return &sp, nil
}

// GetOnOrBeforeDate returns the most recent stored price at or before priceDate
// for a ticker, or nil if none exists. Use for historical change-rate lookups so
// a non-business target date falls back to the nearest prior trading day.
func (r *StockPriceRepository) GetOnOrBeforeDate(ctx context.Context, ticker string, priceDate datex.Date) (*models.StockPrice, error) {
	row, err := r.q.GetStockPriceOnOrBeforeDate(ctx, sqlc.GetStockPriceOnOrBeforeDateParams{
		Ticker:    ticker,
		PriceDate: priceDate,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sp := toStockPrice(row)
	return &sp, nil
}

// ListByTickerRange returns cached prices for ticker within [from, to] (inclusive),
// newest first, capped at limit rows.
func (r *StockPriceRepository) ListByTickerRange(ctx context.Context, ticker string, from, to datex.Date, limit int64) ([]models.StockPrice, error) {
	rows, err := r.q.ListStockPricesByTickerRange(ctx, sqlc.ListStockPricesByTickerRangeParams{
		Ticker:   ticker,
		FromDate: from,
		ToDate:   to,
		RowLimit: limit,
	})
	if err != nil {
		return nil, err
	}
	prices := make([]models.StockPrice, len(rows))
	for i, row := range rows {
		prices[i] = toStockPrice(row)
	}
	return prices, nil
}

// ListAll returns every cached price, ordered by ticker and then date.
func (r *StockPriceRepository) ListAll(ctx context.Context) ([]models.StockPrice, error) {
	rows, err := r.q.ListAllStockPrices(ctx)
	if err != nil {
		return nil, err
	}
	prices := make([]models.StockPrice, len(rows))
	for i, row := range rows {
		prices[i] = toStockPrice(row)
	}
	return prices, nil
}

// Delete removes one cached close and reports whether a row existed.
func (r *StockPriceRepository) Delete(ctx context.Context, ticker string, priceDate datex.Date) (bool, error) {
	count, err := r.q.DeleteStockPriceByTickerAndDate(ctx, sqlc.DeleteStockPriceByTickerAndDateParams{
		Ticker:    ticker,
		PriceDate: priceDate,
	})
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// DeleteUnchanged removes the close read as sp only while the stored row still has
// the same id and updated_at, which every Save renews. It reports whether it did.
func (r *StockPriceRepository) DeleteUnchanged(ctx context.Context, sp models.StockPrice) (bool, error) {
	count, err := r.q.DeleteUnchangedStockPrice(ctx, sqlc.DeleteUnchangedStockPriceParams{
		ID:        sp.ID,
		UpdatedAt: sp.UpdatedAt,
	})
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// Save upserts a price entry. If a row already exists for (ticker, date),
// it updates price/currency/exchange/updated_at and preserves the existing name
// when the new name is empty (matches Python behaviour).
func (r *StockPriceRepository) Save(
	ctx context.Context,
	ticker string,
	priceDate datex.Date,
	price numeric.Decimal,
	currency string,
	name string,
	exchange sql.NullString,
) (models.StockPrice, error) {
	return r.SaveAt(ctx, ticker, priceDate, price, currency, name, exchange, ktime.Now())
}

// SaveAt is Save with an explicit updated_at, which decides whether the row stands
// as a confirmed close (see services.ManualCloseSavedAt).
func (r *StockPriceRepository) SaveAt(
	ctx context.Context,
	ticker string,
	priceDate datex.Date,
	price numeric.Decimal,
	currency string,
	name string,
	exchange sql.NullString,
	updatedAt ktime.Time,
) (models.StockPrice, error) {
	row, err := r.q.UpsertStockPrice(ctx, sqlc.UpsertStockPriceParams{
		ID:        uuidx.New(),
		Ticker:    ticker,
		Price:     price,
		Currency:  currency,
		Name:      name,
		Exchange:  exchange,
		PriceDate: priceDate,
		CreatedAt: ktime.Now(),
		UpdatedAt: updatedAt,
	})
	if err != nil {
		return models.StockPrice{}, err
	}
	return toStockPrice(row), nil
}

func toStockPrice(row sqlc.StockPrice) models.StockPrice {
	return models.StockPrice{
		ID:        row.ID,
		Ticker:    row.Ticker,
		Price:     row.Price,
		Currency:  row.Currency,
		Name:      row.Name,
		Exchange:  row.Exchange,
		PriceDate: row.PriceDate,
		CreatedAt: row.CreatedAt,
		UpdatedAt: row.UpdatedAt,
	}
}
