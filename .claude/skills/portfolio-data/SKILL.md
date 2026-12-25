---
name: portfolio-data
description: >-
  Keep the portfolio-manager DB (`go run ./cmd/pm`) matching reality. Use this skill whenever the
  user states a fact about their real accounts that the DB should now reflect, even in passing or
  mixed with other requests: trades they made themselves (in a broker app, or by hand from a
  rebalance instruction sheet), resulting share counts, remaining cash (예수금), or money deposited or
  contributed (입금/적립금). Typical phrasing: "다 체결했어, 069500 12주 됐고 예수금 8천원 남음", "50만원 추가 입금했어". Also
  use it for explicit CRUD on accounts, groups/target weights, stocks, holdings, deposits and cached
  prices, and for dashboard or total-asset questions ("포트폴리오 어때?", "총 자산 얼마야"). Do NOT use it to
  decide what to buy or allocate (→ rebalance-plan), to place orders (→ execute-rebalance-plan), to
  pull data from the broker API or refresh prices (→ portfolio-sync), or to debug sync/API errors (→
  kis-debug).
---

# Portfolio Data

Thin conversational wrapper around `cmd/pm`'s CRUD and dashboard subcommands. Every call prints
indented JSON to stdout and exits non-zero with a message on stderr on failure — parse that,
don't invent fields. Run all commands from the repo root: `go run ./cmd/pm <resource> <verb> [flags]`.

## Resources and verbs

```
account   list | get -id | add -name -cash | update -id [-name -cash -kis-account-no -kis-api-key-id -account-type -toss-account-seq] | delete -id | set-cash -id -cash
group     list | get -id | add -name -target | update -id [-name -target] | delete -id
stock     list [-group] | get -id | add -group -ticker | update -id [-ticker -exchange -name -asset-class -security-group] | move -id -group | delete -id
deposit   list | get -id | add -amount -date [-note] | update -id [-amount -date -note] | delete -id
holding   list [-account -ticker T -brief] | get -id | add -account -stock -qty | add-by-ticker -account -ticker -qty | bulk -account -updates | update -id -qty | delete -id
price     list -ticker T [-from DATE -to DATE -limit N] | set -ticker T -date DATE -price P [-currency C -name N -exchange E] | delete -ticker T -date DATE | repair [-confirm APPROVAL]
order-execution list [-limit N] [-ticker T] [-status STATUS]
dashboard [-no-change-rates] [-sort {value,1d,1m,6m,1y}] [-asc] [-benchmark-mode {lump-sum,timing-matched}]
```

`go run ./cmd/pm help` prints this same table if you need to double check a flag name.

## Before you can update/delete/move anything, you need its `-id`

Every `get`/`update`/`delete`/`move` verb takes a UUID `-id`, not a name. Run the matching
`list` first, find the row, and take its `"ID"` field. Use `get -id` to re-check one target
without re-reading the full collection. Never guess or fabricate a UUID.

## Reference resolution — name vs UUID

- `-account` (on `holding` and, indirectly, via account matching elsewhere) accepts an **exact
  account name or a unique case-insensitive substring** — "ISA", "isa", "토스" all work as long
  as they match exactly one account. If the CLI errors "account name %q is ambiguous: matches
  ...", read the list back to the user and ask which one they meant — never guess.
- `-group` (on `stock add`/`stock list`/`stock move`) accepts **either a group UUID or an exact
  group name** — "국내성장" works directly, no need to look up its ID first.

## Field conventions

- Money/quantity fields (`-cash`, `-amount`, `-qty`) are decimal strings — pass `"1234.56"`,
  not a float, and never pre-round what the user gave you.
- Dates (`-date` on `deposit`) are ISO `YYYY-MM-DD`.
- `deposit_date` is unique: `deposit add` on a date that already has a row **adds** `-amount` to it
  (notes joined with " / "). Record a withdrawal as a negative `-amount`. To correct a row, use
  `deposit update -amount`, not a second `add`.
- Tickers are case-insensitive on input — `cmd/pm` upper-cases them itself.
- `account-type` is one of `brokerage|irp|pension|isa`; anything else is rejected.
- On `account update`, `-kis-account-no`/`-kis-api-key-id`/`-toss-account-seq` reset to null on
  either an empty string or `/clear`. Clear each field explicitly; clearing one does not silently
  clear another.
- Account JSON never exposes the KIS API key slot value or credentials — there is no field
  derived from it at all (not even a presence flag), to avoid retripping a CodeQL
  clear-text-logging alert this repo has hit before.
- **`/clear` semantics differ by field/command — check which one you're on before passing an
  empty value:**
  - `account update -kis-account-no`/`-kis-api-key-id`/`-toss-account-seq`: **empty string or
    `/clear` both clear** the field.
  - `account update -account-type`: **only the literal `/clear` clears** it — an empty string
    (`-account-type ""`) is **not** treated as a clear signal and instead fails validation
    (`invalid -account-type ""`), because it falls through to the same
    `brokerage|irp|pension|isa` check as any other value.
  - `deposit update -note`: **only the literal `/clear` clears** it — an empty or omitted
    `-note` leaves the existing note **untouched** (not cleared, and not an error). Passing
    `-note ""` on a deposit update is a silent no-op.
- `update`/`account`/`group`/`stock` verbs only touch the flags you actually pass — every other
  field on the row is preserved as-is. Don't re-pass unrelated fields "just in case".
- `holding bulk -updates "id1:qty1,id2:qty2"` takes a comma-separated list of `holdingID:qty`
  pairs, all against the same `-account`.
- `holding add-by-ticker` looks the ticker up via `stock list`/`GetByTicker` under the hood; if
  the stock doesn't exist yet, it errors rather than guessing a group to create it in — run
  `stock add -group <ref> -ticker <t>` first, then retry.
- `holding list` without `-account` returns all accounts. Holding list/get output includes the
  account name, ticker, stock name, group ID, and group name alongside the stored IDs.
  `-ticker T` narrows it to one ticker (combinable with `-account`). `-brief` prints one
  tab-separated line per holding — ticker, stock name, quantity (plus account name when
  `-account` is omitted) — sorted by ticker: use it to check quantities against a list the user
  gives you instead of post-processing the JSON.
- `price set` corrects one cached daily close. For a new `(ticker,date)` row, `-currency` and
  `-name` are required; when updating an existing row, omitted metadata is preserved. A `-date`
  after today (KST) is rejected. A price entered after that day's regular session ended (15:30
  KST, or 16:00 New York) counts as its confirmed close and `price-sync` keeps it; `UpdatedAt` may
  then read some hours ahead. One entered earlier is an intraday price that a later sync replaces.
- `price repair` lists closes stored under dates the ticker's market did not trade on (left by
  syncs before #227 was fixed). It calls KIS for every ticker with stored history and is a dry run:
  `corrupt` holds the rows to delete, `undetermined` the rows the broker data could not settle,
  which it never changes. Show the user the dry run first and keep its output, which records the
  old values. Only after they agree, run it with `-confirm <approval>`, using the `approval` code
  from that dry run. It repeats the detection and deletes the `corrupt` rows only if they are the
  same as in the dry run; otherwise it deletes nothing, and the new list needs a new approval.
  A `corrupt` row with `deleted: false` after a run that ends `repaired` was changed or removed
  meanwhile and was left alone; its `reason` says so, and its `price` is the old value. To put a
  row back, use `price set` with its `ticker`, `date`, `price`, `currency`, `name` and
  `exchange` (when `name` is empty, pass the ticker). Afterwards run `price-sync`
  (→ portfolio-sync) to store the prior closes under their own dates.
- `order-execution list` is read-only and intentionally omits the broker `RawResponse` payload.

## Presenting results

Don't dump raw JSON at the user. Summarize in Korean: for a list, a short table or bullet list
with the fields that matter (name, cash, ticker, group, quantity...); for a single
create/update/delete, confirm what changed in one line. Keep the underlying JSON around in case
the user needs to reference an ID next.

## Confirm before destructive actions

`delete` calls (especially `account delete`, which cascades and removes that account's
holdings, and `price delete`, which removes one cached close) are not reversible from the CLI.
`price repair -confirm` deletes many cached closes at once, and undoing it means re-entering each
one with `price set`. Confirm with the user before running any of these — state what will be
removed — the same way you would before any other irreversible
action. `update`/`move`/`add` are low-risk (still editable afterward) and don't need the same
level of ceremony, but do restate what you're about to run if the request was ambiguous.

## Failure modes to avoid

- Don't fabricate a `-id` because you "remember" it from earlier in the conversation — DB state
  may have changed since; re-list if there's any doubt.
- Don't retry a failed command with different flags hoping something sticks — read the error
  message (it's usually exactly what's wrong: invalid UUID, missing required flag, ambiguous
  account name, invalid account-type) and fix that specific thing.
- A delete of a missing ID/date returns an error. Never report deletion unless the command
  itself succeeds.
- `dashboard` requires KIS-backed price data to compute the full summary; if it falls back to a
  per-group holdings breakdown (no `TotalValue`/`ReturnRate` fields), prices may be missing or
  stale — point the user at the portfolio-sync skill's `price-sync` rather than trying to
  compute totals yourself from the holdings list.
- Don't read the default `-benchmark-mode lump-sum` diff as underperformance — see below.

## Reading the dashboard's benchmark block

`BenchmarkMode` names the basis, and the two bases are not comparable:

- `lump-sum` (default): each benchmark's **price** change from the first deposit date to now, in
  the benchmark's own currency. `ReturnRate` meanwhile is money-weighted over every deposit
  ((TotalAssets − TotalInvested) / TotalInvested). So whenever contributions arrived well after
  the first deposit, `Difference` overstates underperformance — the benchmark is credited with
  compounding money the portfolio did not yet hold. USD-listed SPY/QQQ also carry no FX effect
  while the portfolio return is in KRW.
- `timing-matched`: replays every deposit into the benchmark on that deposit's own date and
  values the units at the current price, against KRW-listed proxies (360750 S&P 500,
  368590 Nasdaq 100, 226490 KOSPI). Same money-weighted basis and same currency as `ReturnRate`,
  so `Difference` is a fair read.

```bash
go run ./cmd/pm dashboard -benchmark-mode timing-matched -no-change-rates
```

Use `timing-matched` for any "우리가 시장보다 잘했나?" question. Neither mode includes dividends.

A `timing-matched` benchmark reports a `null` `ReturnRate` — never a partial one — whenever any
deposit cannot be priced honestly, because dropping a deposit would shrink the invested base and
flatter the benchmark. Four distinct causes, so read the DB before picking a remedy:

1. **No deposits at all** (`TotalInvested` 0) — nothing to replay; all three benchmarks null.
   `price-backfill` will not change this.
2. **No current price for the proxy** — `pm price list -ticker 360750 -limit 1` is empty. Run the
   portfolio-sync skill's `price-sync` (it covers both benchmark sets).
3. **A deposit predates the proxy's earliest cached close.**
4. **A deposit falls in a hole in the cached history** — the nearest earlier close is more than
   31 days before the deposit date, so it is rejected rather than used as a stand-in price. A quote
   saved while that day's session was open does not count as a close, even though
   `pm price list` shows a row for the date.

For 3 and 4, `price-backfill` that ticker over the deposit range. Price history is sparse
checkpoints (1y/6m/1m/1d plus today), not a daily series, so multi-year holes are normal on a DB
that has only ever run `price-sync`.
