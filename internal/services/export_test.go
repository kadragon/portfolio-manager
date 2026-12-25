package services

import (
	"testing"
	"time"

	"github.com/kadragon/portfolio-manager/internal/datex"
	"github.com/kadragon/portfolio-manager/internal/ktime"
	"github.com/kadragon/portfolio-manager/internal/models"
)

// CheckpointDatesForTest returns the 1y/6m/1m/1d dates SyncOnce asks for today.
func CheckpointDatesForTest() map[string]datex.Date {
	dates := map[string]datex.Date{}
	for label, d := range computeTargetDates(datex.FromTime(ktime.NowKST()).Time) {
		dates[label] = datex.FromTime(d)
	}
	return dates
}

// PrevBizDayForTest returns the weekday before d.
func PrevBizDayForTest(d datex.Date) datex.Date {
	return datex.FromTime(prevBizDay(d.Time.AddDate(0, 0, -1)))
}

// IsProvisionalQuoteForTest exposes the provisional-quote rule at a fixed clock.
func IsProvisionalQuoteForTest(sp *models.StockPrice, now time.Time) bool {
	return isProvisionalQuote(sp, now)
}

// SetNowForTest fixes the clock SyncOnce reads. Historical closes are still saved
// with the real time.
func (s *PriceSyncService) SetNowForTest(now time.Time) {
	s.now = func() time.Time { return now }
}

// SetSyncCallDelayForTest shortens the inter-call pacing for the duration of one
// test and restores it afterwards. Price sync spends almost all of its wall clock
// in syncCallDelay; a test exercising a multi-day walk-back would otherwise pay
// seconds per case for rate limiting no fake client needs.
func SetSyncCallDelayForTest(t *testing.T, d time.Duration) {
	t.Helper()
	prev := syncCallDelay
	syncCallDelay = d
	t.Cleanup(func() { syncCallDelay = prev })
}
