package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"slices"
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
	// Approval identifies the exact Corrupt rows and values. A run deletes them only
	// when given the same code, so it cannot delete a row the user did not review.
	Approval     string         `json:"approval"`
	Corrupt      []SuspectClose `json:"corrupt"`
	Undetermined []SuspectClose `json:"undetermined"`
}

// ErrRepairNotApproved reports that the corrupt rows differ from the approved ones.
var ErrRepairNotApproved = errors.New("corrupt rows differ from the approved dry run, nothing deleted")

// repairWindow is a group of one ticker's stored rows checked by one request.
type repairWindow struct {
	rows   []models.StockPrice
	traded []string // ISO dates the broker listed, unordered; nil when the request failed
}

// RepairNonTradingCloses finds closes stored under dates their market did not
// trade on. With an empty approval it only reports them. With the Approval code of
// an earlier report it deletes them, unless the rows found now differ from that
// report. Deleting is the whole repair: the next SyncOnce then stores the prior
// close under the date it traded on. A row changed while the broker calls ran is
// kept and reported with Deleted false; the other approved rows are still deleted.
//
// On an error the result still lists the rows already deleted.
func (s *PriceSyncService) RepairNonTradingCloses(ctx context.Context, approval string) (RepairResult, error) {
	result := RepairResult{Corrupt: []SuspectClose{}, Undetermined: []SuspectClose{}}
	stored, err := s.stockPrices.ListAll(ctx)
	if err != nil {
		return result, fmt.Errorf("list stored prices: %w", err)
	}

	windows := repairWindows(stored)
	for i := range windows {
		if i > 0 {
			delay(ctx)
		}
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		windows[i].traded = s.fetchTradedDates(windows[i].rows)
	}

	var corruptRows []models.StockPrice // the rows result.Corrupt reports, in the same order
	for _, w := range windows {
		for _, row := range w.rows {
			corrupt, reason := judgeStoredClose(row, w.traded, windows)
			switch {
			case corrupt:
				corruptRows = append(corruptRows, row)
				result.Corrupt = append(result.Corrupt, newSuspectClose(row, reason))
			case reason != "":
				result.Undetermined = append(result.Undetermined, newSuspectClose(row, reason))
			}
		}
	}
	result.Approval = approvalCode(result.Corrupt)
	if approval == "" {
		return result, nil
	}
	if approval != result.Approval {
		return result, ErrRepairNotApproved
	}

	for i := range result.Corrupt {
		c := &result.Corrupt[i]
		if c.Deleted, err = s.stockPrices.DeleteUnchanged(ctx, corruptRows[i]); err != nil {
			return result, fmt.Errorf("delete stored close %s %s: %w", c.Ticker, c.Date, err)
		}
		if !c.Deleted {
			c.Reason += "; the row was changed or removed during the run, so this run did not delete it"
		}
	}
	return result, nil
}

// approvalCode hashes the stored values of rows. Reasons are left out: they name
// neighboring sessions, not what a run would delete.
func approvalCode(rows []SuspectClose) string {
	h := sha256.New()
	for _, r := range rows {
		_, _ = fmt.Fprintf(h, "%q %q %q %q %q %q\n", r.Ticker, r.Date, r.Price, r.Currency, r.Name, r.Exchange)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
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
func (s *PriceSyncService) fetchTradedDates(rows []models.StockPrice) []string {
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
	dates := make([]string, 0, len(points))
	for _, p := range points {
		dates = append(dates, p.Date.ISO())
	}
	return dates
}

// showsClosure reports whether one response lists sessions on both sides of date,
// no further apart than a market closure can last, and none on date itself. A
// response vouches only for the span between the sessions it lists. before and
// after are the nearest sessions.
func showsClosure(traded []string, date string) (before, after string, ok bool) {
	for _, d := range traded {
		switch {
		case d == date:
			return "", "", false
		case d < date:
			before = max(before, d)
		case after == "" || d < after:
			after = d
		}
	}
	if before == "" || after == "" {
		return before, after, false
	}
	from, err := datex.ParseDate(before)
	if err != nil {
		return before, after, false
	}
	return before, after, after <= datex.FromTime(from.Time.AddDate(0, 0, maxClosureDays)).ISO()
}

// judgeStoredClose decides one row created after its own date. An empty reason
// means the row is fine; a reason without corrupt means the evidence is not enough.
// One ticker's missing session may be a halt or a hole in the broker's data, so the
// closure needs a second ticker of the same currency that shows it too, and none
// that traded.
func judgeStoredClose(row models.StockPrice, traded []string, windows []repairWindow) (corrupt bool, reason string) {
	date := row.PriceDate.ISO()
	if slices.Contains(traded, date) {
		return false, ""
	}
	before, after, ok := showsClosure(traded, date)
	if !ok {
		return false, "broker response does not show whether the market traded on this date"
	}
	confirmed := false
	for _, w := range windows {
		if w.rows[0].Currency != row.Currency {
			continue
		}
		// Windows overlap, so this ticker's other responses can list the date too.
		if slices.Contains(w.traded, date) {
			return false, fmt.Sprintf("broker lists no session here, but another response shows %s traded", w.rows[0].Ticker)
		}
		if _, _, ok := showsClosure(w.traded, date); ok && w.rows[0].Ticker != row.Ticker {
			confirmed = true
		}
	}
	if !confirmed {
		return false, "broker lists no session for this ticker, but no other ticker in the same currency confirms a closure"
	}
	// Until 09:00 KST the next day it is still price_date in UTC. The former Docker
	// deployment dated current quotes by a UTC clock, and a sync that crossed KST
	// midnight used to keep the date it started on, so such a row may be a current quote.
	created := datex.FromTime(row.CreatedAt.Time).ISO()
	if row.CreatedAt.UTC().Format(time.DateOnly) <= date {
		return false, fmt.Sprintf("market closed, but the row was created early on %s and may be a current quote", created)
	}
	return true, fmt.Sprintf("market closed: no session between %s and %s; row created %s", before, after, created)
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
