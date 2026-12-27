---
name: portfolio-sync
description: >-
  Sync an account's holdings/cash from its linked broker (KIS or Toss),
  refresh stock prices, or backfill stock asset-class classification — via
  `go run ./cmd/pm`, the on-demand CLI. Use for: "ISA
  동기화해줘", "TOSS 계좌 동기화", "계좌 동기화해줘", "가격 갱신해줘", "가격 동기화", "시세
  업데이트", "가격이 오래됐어", "자산분류 채워줘", "ETF인지 주식인지 분류해줘", or when another
  skill reports stale prices needing refresh. For sync/price/classification
  failures (auth errors, empty snapshots, KIS not configured, wrong
  environment), run the command here, then hand off to kis-debug if the fix
  isn't obvious.
---

# Portfolio Sync

Run all commands from the repo root. Only run the sync the user requested.

## Sync one account's holdings/cash from its broker

```bash
go run ./cmd/pm sync -account "<UUID, name or unique substring>"
```

- Account resolution accepts a UUID, exact name or unique substring, same as portfolio-data's `-account` —
  if it errors "ambiguous", list the matches and ask which one.
- Routing (KIS vs Toss) is automatic based on which link the account has (`KisAccountNo` vs
  `TossAccountSeq`). Toss takes precedence if both are set.
- On success, the JSON result (`KisAccountSyncResult`) reports the KRW-converted aggregate
  `CashBalance`, raw `CashBalanceKRW` / `CashBalanceUSD`, optional `USDKRWRate`,
  `OldCashBalance`, `HoldingCount`, `CreatedStockCount`, and a `HoldingChanges` list — summarize
  the deltas for the user (what changed, not just "synced"). A `null` currency component means
  a legacy balance that has not yet been split by a broker sync. Check `CashBalanceUpdated`
  before reporting cash. When true, even zero is confirmed by the broker. When false, holdings
  synced but cash was not reported. Label the balance as previously stored and do not use it
  to size new orders. An older CLI without this flag cannot confirm freshness.
- **Empty-snapshot guard**: if the broker returns zero holdings while the account has existing
  ones on file, the sync stops with an error asking for confirmation, to avoid silently wiping
  real positions on a transient API hiccup. Ask the user: "정말 전량 매도해서 비어 있는 게 맞나요?"
  Only if they confirm, rerun with `-confirm-empty`:
  ```bash
  go run ./cmd/pm sync -account "<name>" -confirm-empty
  ```
  Never add `-confirm-empty` preemptively "just in case" — it removes a safety check that
  exists specifically to protect against data loss.
- `is not linked to KIS or Toss` means the account needs `pm account update -id <UUID>`
  with `-kis-account-no` or `-toss-account-seq`. For `sync service not configured`, check
  broker credentials instead. Primary KIS sync also needs `KIS_CANO` or a valid
  `KIS_ACCOUNT_NO`. The product code defaults to `01` when omitted.

## Refresh prices

```bash
go run ./cmd/pm price-sync
```

Runs one full price-sync pass across stocks and benchmarks (current prices, historical
checkpoints and benchmark deposit dates). The JSON includes `status`, `unsaved_prices` and
`unpriced_benchmark_dates`. Per-ticker fetch failures are logged, so `"synced"` does not
guarantee every ticker updated. `"synced_incomplete"` means `unsaved_prices` fetched current
prices could not be written to the database (the log names the tickers and the error), or
`unpriced_benchmark_dates` deposit dates lack a usable benchmark close. A confirmed close
in a different currency from the current price is counted as a gap and kept for manual correction.
When the database cannot list the stocks or deposits, the
command fails with an error and refreshes nothing. If a specific ticker still looks stale after
this, that's a kis-debug question (price client / exchange routing), not something to retry
blindly.

If the user or another skill (e.g. rebalance-plan) needs current prices, run this explicitly first.

A Korean close the user entered with `price set` after that day's 15:30 close is kept: the sync
logs `kept today's close entered by hand` and does not store its quote for that date.

## Backfill a date range for one ticker

```bash
go run ./cmd/pm price-backfill -ticker <TICKER> -from YYYY-MM-DD -to YYYY-MM-DD
```

Fetches every daily close KIS has for that ticker in `[from, to]` and saves whatever isn't
already cached in `stock_prices` — use this when a ticker's history has a gap (stale since a
past date, e.g. an exchange-routing bug that silently stopped updating it) or when a "how did
this move over period X" question needs days `price-sync`'s fixed 1y/6m/1m/1d checkpoints don't
cover. Returns `{"Ticker", "Requested", "Saved", "Skipped"}` — `Skipped` counts dates already
cached (confirmed closes are never overwritten; a quote saved before that day's session closed is
replaced and counts as `Saved`). Internally chunks ranges
over ~90 days into multiple KIS calls (its period-endpoint caps around 100 rows per call), with
the same `syncCallDelay` pacing as `price-sync`.

Only takes one ticker at a time — for many tickers, loop the command per ticker (same
KIS-rate-limit caution as everywhere else in this file: don't fire them back-to-back with no
delay). If `Saved` comes back 0 with `Requested` also 0, KIS returned nothing for that ticker/
range — hand off to kis-debug rather than assuming the range was simply already complete.

## Ad-hoc historical price lookups ("이번 주 얼마나 올랐어?")

`stock_prices` (`internal/db/schema.sql`) keeps one row per `(ticker, price_date)` and
accumulates real daily closes over time — it is not overwritten across dates. For a quick read
of what's already cached (no KIS call), use `pm price list` for each ticker. It returns
newest first, with a default limit of 30 rows.

```bash
go run ./cmd/pm price list -ticker SPY -from 2026-01-01 -to 2026-01-31 -limit 31
```

If a ticker is missing the dates you need, run `price-backfill` for it first (above), then
re-query. Weight per-ticker % changes by current `ValueKRW` (from `dashboard`) for a
portfolio-level estimate; call out that it's an approximation if quantities may have changed
over the window or USD/KRW moved.

## Backfill asset-class classification

```bash
go run ./cmd/pm classify-stocks
```

Fills missing `asset_class` and `security_group` via KIS. Report the
`Total`/`Classified`/`Skipped`/`Failed` counts. An unresolved asset class can be marked
`unknown`, which subsequent runs skip. Check failures with `pm stock list`.

## KIS rate limit

KIS token issuance is capped at once per minute (see AGENTS.md). Don't loop `sync`/`price-sync`/
`classify-stocks` calls back-to-back hoping a transient failure clears — if one fails, surface
the error and wait for the user's next instruction rather than immediately retrying.

## Failure modes to avoid

- Don't run `sync`, get an error, and silently fall back to `portfolio-data` manual edits to
  "fix" what looks wrong — the sync error is real signal; report it as-is.
- Don't chain `price-sync` → `classify-stocks` → `sync` speculatively when the user only asked
  for one of them — each is a separate, deliberate action.
- If the error text doesn't map cleanly to one of the cases above (unexpected KIS error code,
  HTTP failure, garbled response), hand off to the kis-debug skill rather than guessing at a fix.
