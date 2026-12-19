package repositories

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kadragon/portfolio-manager/internal/db/sqlc"
	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

// OrderExecutionRepository persists order execution records.
type OrderExecutionRepository struct {
	q *sqlc.Queries
}

// NewOrderExecutionRepository builds the repository.
func NewOrderExecutionRepository(q *sqlc.Queries) *OrderExecutionRepository {
	return &OrderExecutionRepository{q: q}
}

// Create assigns an ID and timestamp and stores the order outcome.
func (r *OrderExecutionRepository) Create(ctx context.Context, record models.OrderExecutionRecord) (models.OrderExecutionRecord, error) {
	var exch sql.NullString
	if record.Exchange != "" {
		exch = sql.NullString{String: record.Exchange, Valid: true}
	}

	var ordType sql.NullString
	if record.OrderType != "" {
		ordType = sql.NullString{String: record.OrderType, Valid: true}
	}

	var rawJSON sql.NullString
	if record.RawResponse != nil {
		b, err := json.Marshal(record.RawResponse)
		if err != nil {
			return models.OrderExecutionRecord{}, err
		}
		rawJSON = sql.NullString{String: string(b), Valid: true}
	}

	row, err := r.q.CreateOrderExecution(ctx, sqlc.CreateOrderExecutionParams{
		ID:          uuidx.New(),
		AccountID:   record.AccountID,
		AccountName: nullString(&record.AccountName),
		Ticker:      record.Ticker,
		Side:        record.Side,
		Quantity:    int64(record.Quantity),
		Currency:    record.Currency,
		Exchange:    exch,
		Status:      record.Status,
		Message:     record.Message,
		OrderType:   ordType,
		Price:       record.Price,
		RawResponse: rawJSON,
		CreatedAt:   ktime.Now(),
	})
	if err != nil {
		return models.OrderExecutionRecord{}, err
	}
	return toDomainOrderExecution(row), nil
}

// ListRecent returns the most recent executions ordered by created_at DESC.
func (r *OrderExecutionRepository) ListRecent(ctx context.Context, limit int) ([]models.OrderExecutionRecord, error) {
	rows, err := r.q.ListRecentOrderExecutions(ctx, int64(limit))
	if err != nil {
		return nil, err
	}
	result := make([]models.OrderExecutionRecord, 0, len(rows))
	for _, row := range rows {
		result = append(result, toDomainOrderExecution(row))
	}
	return result, nil
}

// List returns recent execution records with optional exact ticker and status filters.
func (r *OrderExecutionRepository) List(ctx context.Context, ticker, status string, limit int) ([]models.OrderExecutionRecord, error) {
	rows, err := r.q.ListOrderExecutions(ctx, sqlc.ListOrderExecutionsParams{
		Ticker:   ticker,
		Status:   status,
		RowLimit: int64(limit),
	})
	if err != nil {
		return nil, err
	}
	result := make([]models.OrderExecutionRecord, 0, len(rows))
	for _, row := range rows {
		result = append(result, toDomainOrderExecution(row))
	}
	return result, nil
}

func toDomainOrderExecution(row sqlc.OrderExecution) models.OrderExecutionRecord {
	var raw map[string]any
	if row.RawResponse.Valid && row.RawResponse.String != "" {
		_ = json.Unmarshal([]byte(row.RawResponse.String), &raw)
	}

	exchange := ""
	if row.Exchange.Valid {
		exchange = row.Exchange.String
	}

	orderType := ""
	if row.OrderType.Valid {
		orderType = row.OrderType.String
	}

	return models.OrderExecutionRecord{
		ID:          row.ID,
		AccountID:   row.AccountID,
		AccountName: row.AccountName.String,
		Ticker:      row.Ticker,
		Side:        row.Side,
		Quantity:    int(row.Quantity),
		Currency:    row.Currency,
		Exchange:    exchange,
		Status:      row.Status,
		Message:     row.Message,
		OrderType:   orderType,
		Price:       row.Price,
		RawResponse: raw,
		CreatedAt:   row.CreatedAt,
	}
}
