package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/services"
	"github.com/shopspring/decimal"
)

func tossTaxHarvest(ctx context.Context, c *container.Container, args []string) error {
	fs := flag.NewFlagSet("pm toss tax-harvest", flag.ContinueOnError)
	account := fs.String("account", "", "Toss-linked account name or UUID (required)")
	headroom := decimalIntFlag[int64](fs, "headroom-krw", 0, "remaining gain headroom in whole KRW (required); actual settlement gain may exceed the estimate")
	precision := decimalIntFlag(fs, "quantity-decimals", 0, "decimal places for estimated share quantities (0–6)")
	tolerance := fs.String("history-tolerance", "0.01", "maximum unexplained excess holding in shares (0 requires an exact match)")
	if err := parseFlags(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if strings.TrimSpace(*account) == "" || *headroom <= 0 || *precision < 0 || *precision > 6 {
		return fmt.Errorf("provide -account NAME_OR_UUID and positive -headroom-krw KRW; optional -quantity-decimals must be 0–6")
	}
	historyTolerance, err := decimal.NewFromString(*tolerance)
	if err != nil || strings.ContainsAny(*tolerance, "eE") || historyTolerance.IsNegative() {
		return fmt.Errorf("-history-tolerance must be a nonnegative decimal in shares, such as 0.01")
	}
	client, err := requireToss(c)
	if err != nil {
		return err
	}
	seq, err := tossAccountSeq(ctx, c, *account)
	if err != nil {
		return err
	}
	report, err := services.EstimateTaxHarvest(ctx, client, c.EximClient, strings.TrimSpace(*account), seq, *headroom, int32(*precision), historyTolerance)
	if err != nil {
		return fmt.Errorf("tax harvest: %w", err)
	}
	return printJSON(report)
}
