package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/kadragon/portfolio-manager/internal/toss"
)

// orderFlags are the flags of the order-management actions, already checked by
// validateAction.
type orderFlags struct {
	orderID, conditionalOrderID string
	orderType, quantity, price  string
	symbol, condType            string
	expireDate, clientOrderID   string
	first                       toss.ConditionRequest
	second                      *toss.ConditionRequest
	confirmHighValueOrder       bool
	yes                         bool
}

// runManageOrder previews the action, or submits it when f.yes is set. Actions
// on an existing order fetch it first, so the preview shows what it IS, not
// just what it will become — without this, a human confirming -yes has nothing
// to compare against and can't catch a fat-finger typo (e.g. 5 vs 50) or a
// wrong opaque ID. Fetching also fails fast if the ID doesn't exist, before
// any mutation.
func runManageOrder(ctx context.Context, client *toss.Client, action, account, accountSeq string, f orderFlags) error {
	switch action {
	case "modify":
		return runModify(ctx, client, account, accountSeq, f)
	case "cancel":
		return runCancel(ctx, client, account, accountSeq, f)
	case "create-conditional":
		return runCreateConditional(ctx, client, account, accountSeq, f)
	case "modify-conditional":
		return runModifyConditional(ctx, client, account, accountSeq, f)
	case "cancel-conditional":
		return runCancelConditional(ctx, client, account, accountSeq, f)
	default:
		return fmt.Errorf("unsupported order action %q", action)
	}
}

func runModify(ctx context.Context, client *toss.Client, account, accountSeq string, f orderFlags) error {
	current, err := client.GetOrder(ctx, accountSeq, f.orderID)
	if err != nil {
		return fmt.Errorf("look up current order before modify: %w", err)
	}
	req, err := buildModifyRequest(f.orderType, f.quantity, f.price, f.confirmHighValueOrder)
	if err != nil {
		return fmt.Errorf("validate modify: %w", err)
	}
	if !f.yes {
		printDryRun("modify", account, accountSeq, map[string]any{"orderId": f.orderID, "currentOrder": current, "proposedChange": req})
		return nil
	}
	resp, err := client.ModifyOrder(ctx, accountSeq, f.orderID, req)
	if err != nil {
		return fmt.Errorf("modify order: %w", orderError("modify", err))
	}
	printJSON(resp)
	return nil
}

func runCancel(ctx context.Context, client *toss.Client, account, accountSeq string, f orderFlags) error {
	current, err := client.GetOrder(ctx, accountSeq, f.orderID)
	if err != nil {
		return fmt.Errorf("look up current order before cancel: %w", err)
	}
	if !f.yes {
		printDryRun("cancel", account, accountSeq, map[string]any{"orderId": f.orderID, "currentOrder": current})
		return nil
	}
	resp, err := client.CancelOrder(ctx, accountSeq, f.orderID)
	if err != nil {
		return fmt.Errorf("cancel order: %w", orderError("cancel", err))
	}
	printJSON(resp)
	return nil
}

func runCreateConditional(ctx context.Context, client *toss.Client, account, accountSeq string, f orderFlags) error {
	req := toss.ConditionalOrderCreateRequest{
		Symbol:                strings.ToUpper(strings.TrimSpace(f.symbol)),
		Type:                  strings.ToUpper(strings.TrimSpace(f.condType)),
		Quantity:              strings.TrimSpace(f.quantity),
		OrderType:             strings.ToUpper(strings.TrimSpace(f.orderType)),
		ClientOrderID:         strings.TrimSpace(f.clientOrderID),
		ExpireDate:            strings.TrimSpace(f.expireDate),
		First:                 f.first,
		Second:                f.second,
		ConfirmHighValueOrder: f.confirmHighValueOrder,
	}
	if !f.yes {
		printDryRun("create-conditional", account, accountSeq, map[string]any{"request": req})
		return nil
	}
	resp, err := client.CreateConditionalOrder(ctx, accountSeq, req)
	if err != nil {
		return fmt.Errorf("create conditional order: %w", orderError("create-conditional", err))
	}
	printJSON(resp)
	return nil
}

func runModifyConditional(ctx context.Context, client *toss.Client, account, accountSeq string, f orderFlags) error {
	current, err := client.GetConditionalOrder(ctx, accountSeq, f.conditionalOrderID)
	if err != nil {
		return fmt.Errorf("look up current conditional order before modify: %w", err)
	}
	req := toss.ConditionalOrderModifyRequest{
		Type:                  strings.ToUpper(strings.TrimSpace(f.condType)),
		Quantity:              strings.TrimSpace(f.quantity),
		OrderType:             strings.ToUpper(strings.TrimSpace(f.orderType)),
		ExpireDate:            strings.TrimSpace(f.expireDate),
		First:                 f.first,
		Second:                f.second,
		ConfirmHighValueOrder: f.confirmHighValueOrder,
	}
	if !f.yes {
		printDryRun("modify-conditional", account, accountSeq, map[string]any{"conditionalOrderId": f.conditionalOrderID, "currentConditionalOrder": current, "proposedChange": req})
		return nil
	}
	resp, err := client.ModifyConditionalOrder(ctx, accountSeq, f.conditionalOrderID, req)
	if err != nil {
		return fmt.Errorf("modify conditional order: %w", orderError("modify-conditional", err))
	}
	printJSON(resp)
	return nil
}

func runCancelConditional(ctx context.Context, client *toss.Client, account, accountSeq string, f orderFlags) error {
	current, err := client.GetConditionalOrder(ctx, accountSeq, f.conditionalOrderID)
	if err != nil {
		return fmt.Errorf("look up current conditional order before cancel: %w", err)
	}
	if !f.yes {
		printDryRun("cancel-conditional", account, accountSeq, map[string]any{"conditionalOrderId": f.conditionalOrderID, "currentConditionalOrder": current})
		return nil
	}
	if err := client.CancelConditionalOrder(ctx, accountSeq, f.conditionalOrderID); err != nil {
		return fmt.Errorf("cancel conditional order: %w", orderError("cancel-conditional", err))
	}
	fmt.Printf("conditional order %s canceled\n", f.conditionalOrderID)
	return nil
}
