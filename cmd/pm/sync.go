package main

import (
	"context"
	"flag"
	"fmt"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/services"
)

// runSync syncs one account's holdings/cash from its linked broker (KIS or
// Toss, chosen by which link the account has), mirroring
// AccountHandler.syncAccount / syncTossAccount.
func runSync(ctx context.Context, c *container.Container, args []string) error {
	fs := flag.NewFlagSet("pm sync", flag.ExitOnError)
	account := fs.String("account", "", "account UUID, exact name, or unique name substring (required)")
	confirmEmpty := fs.Bool("confirm-empty", false, "allow the sync to wipe holdings when the broker snapshot is empty")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	acct, err := resolveAccountRef(ctx, c, *account)
	if err != nil {
		return err
	}

	switch acct.Broker() {
	case models.BrokerToss:
		if c.TossAccountSync == nil {
			return fmt.Errorf("toss sync service not configured (.env TOSS_CLIENT_ID/TOSS_CLIENT_SECRET)")
		}
		accountSeq, err := acct.TossAccountSeqString()
		if err != nil {
			return fmt.Errorf("sync: %w", err)
		}
		result, err := c.TossAccountSync.SyncAccount(ctx, acct, accountSeq, "", *confirmEmpty)
		if err != nil {
			return syncErr(err)
		}
		return printJSON(result)

	case models.BrokerKIS:
		syncSvc := c.SyncServiceForKeyID(acct.KisAPIKeyID)
		if syncSvc == nil {
			return fmt.Errorf("KIS sync service not configured (.env KIS_CANO/KIS_ACNT_PRDT_CD)")
		}
		link, err := acct.KISLink()
		if err != nil {
			return fmt.Errorf("sync: %w", err)
		}
		result, err := syncSvc.SyncAccount(ctx, acct, link.CANO, link.AcntPrdtCd, *confirmEmpty)
		if err != nil {
			return syncErr(err)
		}
		return printJSON(result)

	default:
		return fmt.Errorf("sync: %w", acct.NotLinkedError())
	}
}

// syncErr surfaces the "empty snapshot" guard as an actionable message
// pointing at -confirm-empty, matching the web UI's confirmation prompt.
func syncErr(err error) error {
	if services.IsKisEmptySnapshotError(err) {
		return fmt.Errorf("sync stopped: %w (rerun with -confirm-empty if the account is really empty)", err)
	}
	return fmt.Errorf("sync failed: %w", err)
}

func runClassifyStocks(ctx context.Context, c *container.Container, _ []string) error {
	if c.StockClassification == nil || !c.StockClassification.Enabled() {
		return fmt.Errorf("KIS stock classification service not configured (.env KIS_APP_KEY/KIS_APP_SECRET)")
	}
	res, err := c.StockClassification.ClassifyAll(ctx)
	if err != nil {
		return fmt.Errorf("classify stocks: %w", err)
	}
	return printJSON(res)
}
