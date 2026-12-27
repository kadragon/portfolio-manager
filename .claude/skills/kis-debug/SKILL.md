---
name: kis-debug
description: >-
  Diagnose KIS Open Trading API and Toss Invest API failures in the
  portfolio-manager Go app — KIS auth/token errors (EGW00123, 500),
  wrong-environment routing, overseas price returning empty/zero, account-sync
  errors (OPSQ2000 INVALID_CHECK_ACNO), multi-API-key sets (KIS_APP_KEY_2) not
  taking effect, missing FX/exchange rates; Toss client silently nil (missing
  TOSS_CLIENT_ID/TOSS_CLIENT_SECRET), Toss OAuth/order errors, TossAccountSeq not linked.
  Use when a `pm sync`/`pm toss`/`toss-order-manage`/`rebalance-order` call
  fails, prices don't render, a KIS or Toss error code or stack trace appears,
  exchange rates look wrong, or the user reports "동기화 실패", "가격 조회 안됨",
  "해외 주식", "환율", "토스 주문 실패", "토스 동기화 안됨", or pastes a
  koreainvestment.com / koreaexim.go.kr / tossinvest.com error — even without
  naming KIS or Toss. Maps symptom → root cause → fix.
---

# KIS / Toss API Debug

Diagnostic decision-tree for KIS Open Trading API and Toss Invest API failures. Match the symptom, find the cause, run the check or apply the fix. Scoped to **debugging** — not a feature tutorial. KIS sections are below; Toss sections are under [Toss API failures](#toss-api-failures) further down.

## Hard safety rule — read first

**Token issuance is rate-limited to 1 request/minute.** Never loop live auth to "verify" a fix. One failed token call locks you out for ~60s. To check live behavior safely, use the guarded live test (below), which reuses the cached token — do **not** write throwaway scripts that hit `/oauth2/tokenP` in a loop.

```bash
# Export KIS_APP_KEY, KIS_APP_SECRET and KIS_ENV first. The test uses .data/kis_token_1.json.
KIS_LIVE=1 go test ./internal/kis/ -run TestLiveOverseasPriceRaw -v
```
Source: `internal/kis/overseas_price_live_test.go` (skips unless `KIS_LIVE=1`; CI never sets it).

## How the integration is wired

- Composition root: `internal/container/container.go` — `buildKISAuth` (primary key), `buildKISAuthExtra` (key sets 2–9), `buildExchangeRate` (FX).
- KIS clients: `internal/kis/` — `Session` (`session.go`: token, headers, retries, `rt_cd` check), auth, token manager, price (domestic/overseas/unified), balance/sync, error handlers, parsers.
- Token cache files: `.data/kis_token_{n}.json` (n = key-set id). RFC3339 expiry.
- Error format raised app-side: `KIS API error {msg_cd}: {msg1}` (`internal/kis/session.go` `raiseBizError`).

Each `pm` invocation reloads `.env`. Exported variables take precedence. A valid cached token can outlive a configuration change.

## Symptom → cause → action

### 1. Token / auth errors (HTTP 500, `EGW00123`, "Server disconnected")

`EGW00123` = access token expired. The client already auto-refreshes and retries once (`internal/kis/error_handler.go` detects it; `Session.withTokenRefresh` in `internal/kis/session.go` refreshes and retries every GET and order POST). So a *single* EGW00123 in logs that then succeeds is normal.

Persistent 500 / "Server disconnected without sending a response":
- **Most likely rate-limit lockout** from repeated token issuance (1/min). Stop retrying, wait 60s, try once.
- `TokenManager.GetToken` requests a new token if the cache is missing, unreadable or within a minute of expiry.
- Check that `KIS_APP_KEY` and `KIS_APP_SECRET` are set for the selected environment.
- If authentication still fails after a key or environment change, remove only the affected
  `.data/kis_token_{n}.json` once. Allow a minute since the last issuance, then make one
  read-only request to obtain a fresh token. Never replay an order to test authentication.

### 2. Wrong environment — silently hitting production

`KIS_ENV` is lowercased and truncated at the first `/` by `container.KISEnvironment`. Routing in `buildKISAuth`:
- `demo` / `vps` / `paper` → `https://openapivts.koreainvestment.com:29443` (paper trading)
- **anything else, including typos and empty → `https://openapi.koreainvestment.com:9443` (PRODUCTION)**

The CLI defaults to `real`. For endpoints that call `TrIDForEnv` in `internal/kis/session.go`,
only `real`/`prod` and `demo`/`vps`/`paper` select a TR-ID. Other values fail validation.
Check the resolved environment against the intended account before proceeding.

### 3. Overseas price empty or zero

Overseas quotation endpoints require the **3-letter** exchange code; orders use the 4-letter form — opposite conventions (`internal/models/exchange.go` `ShortExchangeCode`): `NASD→NAS`, `NYSE→NYS`, `AMEX→AMS`. Missing this conversion → endpoint returns empty/zero, not an error.

- Confirm the call path runs through `models.ShortExchangeCode` before the wire: `FetchCurrentPrice` and `fetchDaily` (historical close/range) in `overseas_price.go`, `FetchBasicInfo` via `getOverseasPrice` in `unified_price.go`.
- `IsDomesticTicker` in `internal/kis/market.go` routes exactly six bytes to the domestic client and all other lengths overseas.
- A new exchange code not in the `NASD/NYSE/AMEX` mapping passes through unchanged → likely empty. Add the mapping if a new venue appears.

```bash
KIS_LIVE=1 go test ./internal/kis/ -run TestLiveOverseasPriceRaw -v   # confirms live overseas fetch
```

### 4. Account sync fails — `OPSQ2000 ERROR : INPUT INVALID_CHECK_ACNO`

Check the selected account's KIS link. `pm sync` gets the 8-digit CANO and 2-digit product
code from `Account.KISLink` in `internal/models/account.go`. The primary sync service needs
`KIS_CANO` or a valid `KIS_ACCOUNT_NO` to initialize, but the linked number determines the
balance request. `balanceTrIDForEnv` uses `TTTC8434R` (real) or `VTTC8434R` (demo).

### 5. Multi-key set (`KIS_APP_KEY_2`) not taking effect

`buildKISAuthExtra` in `internal/container/container.go` builds sets 2–9 only when primary
credentials are configured. Each extra set needs both `KIS_APP_KEY_{id}` and
`KIS_APP_SECRET_{id}`. It shares the primary environment, customer type, base URL and HTTP
client, but has its own token manager and cache.

Check the account's intended `-kis-api-key-id` and the startup logs. `pm account list`
omits the key ID. `resolveSyncService` defaults to key 1 and warns when falling back
from an unmapped extra key.

### 6. FX / exchange rate missing or wrong (overseas value shows ₩0)

`buildExchangeRate` priority (`internal/container/container.go`): `USD_KRW_RATE` (fixed override) → `EXIM_AUTH_KEY` (live EXIM API) → **nil (no conversion → overseas values collapse to 0)**.

So overseas holdings showing ₩0 with correct quantity/price often means **no FX source configured**. EXIM client: `internal/services/exim_client.go` (base `https://oapi.koreaexim.go.kr`, `AP01`, returns `deal_bas_r`). The service tries today and the previous six days, caches successful rates in memory for this process, and returns zero if all attempts fail.

### 7. One ticker permanently or intermittently missing after `price-sync`

`prioritizedExchanges` normalizes short codes with `models.LongExchangeCode`. A successful
lookup can update the stock's long code. Cached quotes use short codes. `currentQuote` in
`internal/services/price_sync_service.go` retries an error or nonpositive quote once after
200 ms. Check stderr and cached dates before retrying.

```bash
go run ./cmd/pm stock list
go run ./cmd/pm price list -ticker SPY -limit 5
```

### 8. Zero or missing `1d` change

`GetStockChangeRates` in `internal/services/price_service.go` compares the current price
with a close on or before the previous weekday. A zero means the prices match. The period
is omitted if no usable close is found within 14 days of the target or the currency differs.
Check `pm price list` for dates and currencies. Past provisional quotes are skipped.

## Toss API failures

Toss has a much thinner error surface than KIS: no file-cached token, no env-name routing to
typo, and no code-to-action dispatch table in `internal/toss` (unlike KIS's `error_handler.go`).
Most Toss diagnosis is "read the wrapped error text" rather than "match a known code."

### 9. Toss client silently `nil` — Toss requests fail with "not configured"

`buildTossClient` (`internal/container/container.go`) reads `TOSS_CLIENT_ID` /
`TOSS_CLIENT_SECRET`; if either is blank, it returns `nil` **without raising an error** —
`Container.TossClient` stays nil and `TossAccountSync` is never built. The error only surfaces
later at the call site, not at startup:

- `pm toss` API queries: `"toss client not configured (.env TOSS_CLIENT_ID/TOSS_CLIENT_SECRET)"` (`cmd/pm/toss.go`)
- `toss-order-manage`: `"Toss is not configured (.env TOSS_CLIENT_ID/TOSS_CLIENT_SECRET)"` (`cmd/toss-order-manage/main.go`)
- `rebalance-order -yes`: `"account %q is Toss-linked but no Toss client is configured"` (`internal/services/order_execution_service.go`)

### 10. Account not linked to Toss

`"account %q is not linked to a Toss accountSeq"` (`internal/models/account.go`) means the account row has no `TossAccountSeq` set —
that's a portfolio-data `account update -toss-account-seq` task, not a Toss API problem.

### 11. Toss auth/OAuth errors

OAuth2 client-credentials flow, `internal/toss/client.go`. POSTs to
`{TOSS_BASE_URL}/oauth2/token`; the token is cached **in-memory only** for the process lifetime
(no `.data/*.json` file like KIS) and reused until ~1 minute before expiry (`client.go`).
Auth failure format: `"toss auth HTTP {status}: {error}: {error_description}"`
(`parseOAuthError`, `internal/toss/http.go`) — e.g. an `invalid_client` error means the
client ID/secret pair itself is wrong, not an expired token.

Token issuance is documented as **rate-limited to ~1/min** at the API level
(`internal/toss/client_live_test.go`), same caution as KIS: don't loop live Toss auth calls
to "verify" a fix.

### 12. Toss API errors (orders, market data, account)

HTTP errors (status ≥400) with a readable body go through `parseAPIError` (`internal/toss/http.go`):
`"{prefix} HTTP {status}: {code}: {message} (request_id={id})"` when a request ID is present. `{prefix}` is a call-site
string like `"toss conditional order"` or `"toss price-limits"`, so the prefix itself tells you
which endpoint failed. Read `{code}`/`{message}` as the actual signal; there's no app-side
code-to-action table to consult, unlike KIS's `EGW00123`. Codes seen in this repo's tests only
(not a documented exhaustive list) include `INVALID_ACCOUNT`, `RATE_LIMIT_EXCEEDED` — treat
`RATE_LIMIT_EXCEEDED` as "back off and retry later," not as a config problem.

For an unknown order outcome, verify that Toss did not accept the action before retrying. Also check the
conditional order list for conditional actions (`cmd/toss-order-manage/main.go`, `orderError`).

There's no client-side pre-check for market-closed or insufficient buying power (e.g.
`create-amount` outside US regular hours) — those come back as a Toss server error through
`parseAPIError`, not a distinct app error path. Confirm market hours with
`pm toss market-calendar-us` before assuming the error text is wrong.

### 13. Wrong Toss base URL

Unlike `KIS_ENV`, Toss has **no sandbox/live split to route between** — there is one
`defaultBaseURL = "https://openapi.tossinvest.com"` (`internal/toss/client.go`), only
overridable via `TOSS_BASE_URL` (`container.go`). So a "wrong environment" symptom here
almost always means `TOSS_BASE_URL` is explicitly (and probably accidentally) set to something
else, not a typo silently falling back to production the way `KIS_ENV` does:

```bash
grep -E '^TOSS_BASE_URL=' .env   # unset is normal; if set, confirm it's intentional
```
`toss-order-manage` prints the resolved base URL as a live-money warning after validation and client setup
(`"Toss base URL=%q — this places a LIVE order-management action against real money"`,
`main.go`) — treat that banner the same way as the `KIS_ENV` banner in
execute-rebalance-plan: read it before confirming any `-yes` run.

### 14. Live Toss check

```bash
TOSS_LIVE=1 go test ./internal/toss -run TestLiveFetchAccountSnapshot -count=1 -v
```
Documented in `docs/runbook.md` §Live API smoke tests, gated by `internal/toss/client_live_test.go`. Export
`TOSS_CLIENT_ID`/`TOSS_CLIENT_SECRET` (optional `TOSS_ACCOUNT_SEQ`/`TOSS_BASE_URL`). Read-only —
`TestLiveTossReadEndpoints` sweeps read endpoints only; live tests never place a real order
(`client_live_test.go`). Same rule as KIS: don't write a throwaway script that hits
`/oauth2/token` in a loop.

## Output contract

Always close a diagnosis with **(a) the named root cause** and **(b) a concrete next step** — a check command to confirm or the exact fix. Don't stop at "it's probably the env"; state which env value, what it should be, and the command to verify. If live verification is needed, use the `KIS_LIVE=1` (KIS) or `TOSS_LIVE=1` (Toss) test — never loop auth.
