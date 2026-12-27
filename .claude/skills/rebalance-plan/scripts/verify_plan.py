#!/usr/bin/env python3
"""Decimal-based invariant check for a rebalance-plan trade plan.

Float arithmetic on won-scale sums silently drifts; this replaces the
inline ad-hoc check with a fixed, reusable one. Exit 0 = all invariants
hold; exit 1 = at least one failed (see printed detail).

Input: JSON on stdin or --file, shaped as:
{
  "accounts": [
    {"name": "ISA", "pre_value_krw": 50000000, "cash_krw": 1000000,
     "buys_krw": 2000000, "sells_krw": 1500000}
  ],
  "groups": [
    {"name": "금", "pre_value_krw": 12000000, "trade_krw": 3000000,
     "effective_target_pct": 20, "band_pct": 5}
  ]
}

For account and group pre_value_krw, sum the snapshot holdings' value_krw
on the same per-holding basis as the sale lines. The separately rounded
snapshot group total can differ by several won when many holdings are sold.
trade_krw is net (buy positive, sell negative) at the group level.
effective_target_pct / band_pct: use the interim target and its band if
the group is mid §Transition Schedule — see SKILL.md step 2.

Post-trade group weight is checked against total portfolio value including
post-trade cash (accounts[].cash_krw + sells_krw - buys_krw), matching
SKILL.md's "weight_pct against total portfolio value including cash" rule
— not holdings-only, which would inflate every group's post_pct.
"""

import argparse
import json
import sys
from decimal import Decimal, InvalidOperation


def D(v):
    try:
        return Decimal(str(v))
    except InvalidOperation:
        raise SystemExit(f"bad decimal value: {v!r}")


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--file", help="JSON file (default: stdin)")
    ap.add_argument("--remainder-pct", type=float, default=1.0,
                     help="max allowed unused cash remainder, %% of account value")
    args = ap.parse_args()

    raw = open(args.file).read() if args.file else sys.stdin.read()
    data = json.loads(raw)

    accounts = data.get("accounts")
    groups = data.get("groups")
    if not accounts or not groups:
        raise SystemExit(
            "input missing non-empty 'accounts'/'groups' arrays — "
            "a plan with nothing to check is not a verified plan"
        )

    failures = []

    # 1. per-account cash constraint
    post_cash_total = D(0)
    for a in accounts:
        cash, buys, sells = D(a["cash_krw"]), D(a["buys_krw"]), D(a["sells_krw"])
        pre_value = D(a["pre_value_krw"])
        available = sells + cash
        remainder = available - buys
        if buys < 0 or sells < 0:
            failures.append(f"[account:{a['name']}] buys and sells must be nonnegative")
        # Phase A sells precede all buys, including replacements in the same group.
        if sells > pre_value:
            failures.append(
                f"[account:{a['name']}] sells {sells} exceed pre-trade value {pre_value}"
            )
        if buys > available:
            failures.append(
                f"[account:{a['name']}] buys {buys} exceed sells+cash {available}"
            )
        # Sum the raw (possibly negative) remainder, not a clamped one: post_total below is
        # only a correct portfolio-wide denominator (== pre_total + sum of all pre-trade cash,
        # an identity that holds whenever check 3's money-conservation passes) because the
        # buys/sells terms cancel out in aggregate. Clamping any single account's remainder to
        # zero would break that cancellation and silently distort post_pct for every group, not
        # just the offending account's — the account-level failure above is the correct signal
        # for this case, and check 2 below is expected to look unusual alongside it.
        post_cash_total += remainder
        limit = pre_value * D(args.remainder_pct) / D(100)
        if pre_value > 0 and remainder > limit:
            failures.append(
                f"[account:{a['name']}] unused remainder {remainder} exceeds "
                f"{args.remainder_pct}% of account value ({limit}) — explain or fix"
            )

    # 2. post-trade group weights within band of effective target
    # Denominator includes post-trade cash — SKILL.md computes weight_pct against
    # total portfolio value including cash, not holdings only.
    pre_total = sum(D(g["pre_value_krw"]) for g in groups)
    trades = [D(g["trade_krw"]) for g in groups]
    trade_total = sum(trades)
    post_total = pre_total + trade_total + post_cash_total
    for g, trade in zip(groups, trades):
        pre_value = D(g["pre_value_krw"])
        post_value = pre_value + trade
        # A separately rounded snapshot group can be one won below the
        # summed sale lines. Keep the original amounts for all other checks.
        rounded_exit = pre_value > 0 and post_value == -1
        if post_value < 0 and not rounded_exit:
            failures.append(f"[group:{g['name']}] negative post-trade value {post_value}")
        elif post_total > 0:
            post_pct = post_value / post_total * D(100)
            target = D(g["effective_target_pct"])
            band = D(g["band_pct"])
            dev = abs(post_pct - target)
            if dev > band:
                failures.append(
                    f"[group:{g['name']}] post-trade {post_pct:.2f}% is "
                    f"{dev:.2f}pp from target {target}% (band {band}pp) — explain or fix"
                )

    # 3. no money invented: sum of account deltas == sum of group deltas
    account_delta = sum(D(a["buys_krw"]) - D(a["sells_krw"]) for a in accounts)
    if account_delta != trade_total:
        failures.append(
            f"account-level net trade {account_delta} != group-level net trade {trade_total} "
            "— a trade was double-counted or dropped"
        )

    # With equal net totals, covering all net buys also covers all net sells.
    # Account buys may be higher when trades within one group cancel out.
    group_buys = sum(trade for trade in trades if trade > 0)
    account_buys = sum(D(a["buys_krw"]) for a in accounts)
    if group_buys > account_buys:
        failures.append(f"group net buys {group_buys} exceed account buys {account_buys}")

    if failures:
        print("FAIL")
        for f in failures:
            print(f" - {f}")
        sys.exit(1)
    print("PASS — all invariants hold")


if __name__ == "__main__":
    main()
