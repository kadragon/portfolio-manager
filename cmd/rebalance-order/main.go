// Command rebalance-order places a single market or limit order for one account
// (KIS or Toss, whichever the account is linked to) and records the outcome
// in the order_executions table. It is invoked by the execute-rebalance-plan
// Claude Code skill, one order at a time, after the user confirms each order
// in conversation — this binary has no interactive confirmation of its own
// beyond the -yes flag, which is a defense-in-depth guard against accidental
// invocation, not a substitute for the skill asking the user first.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strconv"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/services"
)

func main() {
	account := flag.String("account", "", "account UUID, exact name, or unique name substring (e.g. ISA, TOSS)")
	ticker := flag.String("ticker", "", "ticker symbol")
	side := flag.String("side", "", "buy or sell")
	qtyText := flag.String("qty", "", "share quantity (base 10)")
	exchange := flag.String("exchange", "", "overseas exchange order-code (NASD/NYSE/AMEX); leave empty for domestic")
	currency := flag.String("currency", "KRW", "currency recorded on the execution log (KRW/USD)")
	price := flag.String("price", "", "limit price; empty places a market order. A limit buy reserves exactly price×qty, unlike a market buy which reserves at the daily upper limit")
	yes := flag.Bool("yes", false, "actually place the order; without this flag, only prints a dry-run preview")
	flag.Parse()
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unexpected argument %q\n", flag.Arg(0))
		os.Exit(2)
	}

	qty, qtyErr := strconv.Atoi(*qtyText)
	normalizedSide, usageErr := services.ValidateOrderSideAndQuantity(*side, qty)
	if *account == "" || *ticker == "" || qtyErr != nil || usageErr != nil {
		fmt.Fprintln(os.Stderr, "usage: rebalance-order -account NAME_OR_UUID -ticker TICKER -side buy|sell -qty N [-exchange NASD] [-currency KRW] [-yes]")
		os.Exit(2)
	}

	open := container.NewReadOnly
	if *yes {
		open = container.New
	}
	c, err := open("")
	if err != nil {
		log.Fatalf("init container: %v", err)
	}
	defer func() { _ = c.Close() }()

	var tossClient services.TossOrderClient
	if c.TossClient != nil {
		tossClient = c.TossClient
	}

	svc := services.NewOrderExecutionService(
		c.Accounts,
		c.OrderExecutions,
		func(keyID *int64, cano, acntPrdtCd string) (services.KISOrderClient, error) {
			return c.BuildKISOrderClient(keyID, cano, acntPrdtCd)
		},
		tossClient,
	)

	ctx := context.Background()
	target, err := svc.ResolveAccount(ctx, *account)
	if err != nil {
		log.Fatalf("resolve account: %v", err)
	}
	switch target.Broker() {
	case models.BrokerToss:
		fmt.Fprintf(os.Stderr, "broker=Toss — %s\n", envWarning("real"))
	case models.BrokerKIS:
		env := container.KISEnvironment()
		fmt.Fprintf(os.Stderr, "broker=KIS KIS_ENV=%q — %s\n", env, envWarning(env))
	default:
		log.Fatal(target.NotLinkedError())
	}
	order, err := services.PrepareOrder(*ticker, *side, qty, *exchange, *currency, *price)
	if err != nil {
		if *yes {
			log.Fatalf("order not placed: %v", err)
		}
		log.Fatal(err)
	}
	if !*yes {
		fmt.Printf("[DRY RUN] account=%q id=%s ticker=%s side=%s qty=%d exchange=%s currency=%s type=%s\n(rerun with -yes to actually place this order)\n",
			target.Name, target.ID, order.Ticker(), normalizedSide, qty, *exchange, *currency, order.PreviewType())
		return
	}

	record, err := svc.PlaceResolvedOrder(ctx, target, order)
	if err != nil {
		log.Fatalf("order not placed: %v", err)
	}

	out, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		log.Fatalf("marshal result: %v", err)
	}
	fmt.Println(string(out))

	if record.Status != "success" {
		os.Exit(1)
	}
}

func envWarning(env string) string {
	switch env {
	case "real", "prod":
		return "REAL trading — execution uses real money"
	case "demo", "vps", "paper":
		return "paper/demo trading — this will NOT place a live market order"
	default:
		return "UNRECOGNIZED value — KIS silently routes unknown KIS_ENV values to the REAL production API (see AGENTS.md)"
	}
}
