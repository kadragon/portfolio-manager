package services

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/models"
)

// maxClosureDays bounds how long a run of non-trading days may be before a hole
// in a response stops counting as a market closure. It is also the margin fetched
// on each side of the inspected dates, so a closure has its neighboring sessions
// in the same response. See benchmarkDepositLookback for the longest known run.
const maxClosureDays = int(benchmarkDepositLookback / (24 * time.Hour))

// repairSpanDays is the widest spread of inspected dates one request may cover:
// with maxClosureDays on both sides the request stays within backfillWindowDays.
const repairSpanDays = backfillWindowDays - 2*maxClosureDays

// SuspectClose is one stored row whose date its market may not have traded on. It
// carries every stored value, so a deleted row can be put back with `pm price set`.
type SuspectClose struct {
	Ticker   string `json:"ticker"`
	Date     string `json:"date"`
	Price    string `json:"price"`
	Currency string `json:"currency"`
	Name     string `json:"name"`
	Exchange string `json:"exchange"`
	Reason   string `json:"reason"`
	Deleted  bool   `json:"deleted"`
}

// RepairResult reports one RepairNonTradingCloses pass. Undetermined rows are
// never changed: the evidence does not settle whether they are corrupt.
type RepairResult struct {
	Corrupt      []SuspectClose `json:"corrupt"`
	Undetermined []SuspectClose `json:"undetermined"`
}

// repairWindow is a group of one ticker's stored rows checked by one request.
type repairWindow struct {
	rows   []models.StockPrice
	traded []datex.Date // dates the broker listed, unordered; nil when the request failed
}

// RepairNonTradingCloses finds closes stored under dates their market did not
// trade on, and deletes them when confirm is set. Deleting is the whole repair:
// the next SyncOnce then stores the prior close under the date it traded on.
//
// On an error the result still lists the rows already deleted.
func (s *PriceSyncService) RepairNonTradingCloses(ctx context.Context, confirm bool) (RepairResult, error) {
	result := RepairResult{Corrupt: []SuspectClose{}, Undetermined: []SuspectClose{}}
	stored, err := s.stockPrices.ListAll(ctx)
	if err != nil {
		return result, fmt.Errorf("list stored prices: %w", err)
	}

	windows := repairWindows(stored)
	// openDays holds every date any ticker of a currency traded on. A date missing
	// for one ticker only is a halt or a data hole, not a market closure.
	openDays := map[string]bool{}
	for i := range windows {
		if i > 0 {
			delay(ctx)
		}
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		w := &windows[i]
		w.traded = s.fetchTradedDates(w.rows)
		for _, d := range w.traded {
			openDays[w.rows[0].Currency+d.ISO()] = true
		}
	}

	for _, w := range windows {
		for _, row := range w.rows {
			corrupt, reason := judgeStoredClose(row, w.traded, openDays[row.Currency+row.PriceDate.ISO()])
			switch {
			case corrupt:
				result.Corrupt = append(result.Corrupt, newSuspectClose(row, reason))
			case reason != "":
				result.Undetermined = append(result.Undetermined, newSuspectClose(row, reason))
			}
		}
	}
	if !confirm {
		return result, nil
	}

	for i := range result.Corrupt {
		c := &result.Corrupt[i]
		date, err := datex.ParseDate(c.Date)
		if err != nil {
			return result, fmt.Errorf("parse stored date %s %s: %w", c.Ticker, c.Date, err)
		}
		if c.Deleted, err = s.stockPrices.Delete(ctx, c.Ticker, date); err != nil {
			return result, fmt.Errorf("delete stored close %s %s: %w", c.Ticker, c.Date, err)
		}
	}
	return result, nil
}

// repairWindows groups the rows worth checking, which arrive ordered by ticker and
// date, into spans one GetHistoricalRange call can cover. Rows created on their own
// date (KST) are left out: they began as a current quote, which SyncOnce saves under
// today's date whether or not the market is open, while a historical fetch always
// creates its row on a later day.
func repairWindows(stored []models.StockPrice) []repairWindow {
	var windows []repairWindow
	for _, row := range stored {
		if datex.FromTime(row.CreatedAt.Time).ISO() <= row.PriceDate.ISO() {
			continue
		}
		if n := len(windows); n > 0 {
			first := windows[n-1].rows[0]
			limit := first.PriceDate.Time.AddDate(0, 0, repairSpanDays)
			if first.Ticker == row.Ticker && first.Currency == row.Currency && !row.PriceDate.Time.After(limit) {
				windows[n-1].rows = append(windows[n-1].rows, row)
				continue
			}
		}
		windows = append(windows, repairWindow{rows: []models.StockPrice{row}})
	}
	return windows
}

// fetchTradedDates returns the dates the broker lists around one window's rows, or
// nil when the request fails.
func (s *PriceSyncService) fetchTradedDates(rows []models.StockPrice) []datex.Date {
	first, last := rows[0], rows[len(rows)-1]
	start := datex.FromTime(first.PriceDate.Time.AddDate(0, 0, -maxClosureDays))
	end := datex.FromTime(last.PriceDate.Time.AddDate(0, 0, maxClosureDays))
	if today := datex.FromTime(ktime.NowKST()); end.ISO() > today.ISO() {
		end = today
	}
	points, err := s.client.GetHistoricalRange(last.Ticker, start, end, last.Exchange.String)
	if err != nil {
		log.Printf("price repair: traded dates %s %s..%s: %v", last.Ticker, start.ISO(), end.ISO(), err)
		return nil
	}
	dates := make([]datex.Date, 0, len(points))
	for _, p := range points {
		dates = append(dates, p.Date)
	}
	return dates
}

// judgeStoredClose decides one row created after its own date. An empty reason
// means the row is fine; a reason without corrupt means the evidence is not enough.
func judgeStoredClose(row models.StockPrice, traded []datex.Date, marketOpen bool) (corrupt bool, reason string) {
	date := row.PriceDate.ISO()
	// The response vouches only for the span between the sessions it lists, so the
	// date needs a session on each side.
	var before, after datex.Date
	for _, d := range traded {
		switch iso := d.ISO(); {
		case iso == date:
			return false, ""
		case iso < date && (before.Time.IsZero() || iso > before.ISO()):
			before = d
		case iso > date && (after.Time.IsZero() || iso < after.ISO()):
			after = d
		}
	}
	if before.Time.IsZero() || after.Time.IsZero() {
		return false, "broker response does not cover this date"
	}
	if after.Time.After(before.Time.AddDate(0, 0, maxClosureDays)) {
		return false, fmt.Sprintf("broker lists no session between %s and %s, too long for a market closure", before.ISO(), after.ISO())
	}
	if marketOpen {
		return false, "broker lists no session for this ticker, but other tickers in the same currency traded"
	}
	// Until 09:00 KST the next day it is still price_date in UTC. The former Docker
	// deployment dated current quotes by a UTC clock, and a sync that crosses KST
	// midnight keeps the date it started on, so such a row may be a current quote.
	created := datex.FromTime(row.CreatedAt.Time).ISO()
	if row.CreatedAt.UTC().Format(time.DateOnly) <= date {
		return false, fmt.Sprintf("market closed, but the row was created early on %s and may be a current quote", created)
	}
	return true, fmt.Sprintf("market closed: no session between %s and %s; row created %s", before.ISO(), after.ISO(), created)
}

func newSuspectClose(row models.StockPrice, reason string) SuspectClose {
	return SuspectClose{
		Ticker:   row.Ticker,
		Date:     row.PriceDate.ISO(),
		Price:    row.Price.String(),
		Currency: row.Currency,
		Name:     row.Name,
		Exchange: row.Exchange.String,
		Reason:   reason,
	}
}
