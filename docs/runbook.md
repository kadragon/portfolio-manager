# Runbook

빌드/테스트/실행 명령어 모음. 웹 UI/Docker는 없음 — `cmd/pm` CLI를 Claude Code 스킬
(portfolio-data, portfolio-sync)이나 직접 `go run`으로 호출.

## 설치

```bash
make go-tools              # sqlc 설치 (go install)
```

## 사용

```bash
go run ./cmd/pm help                    # 서브커맨드 목록
go run ./cmd/pm account list            # 예: 계좌 목록
go run ./cmd/pm dashboard               # 포트폴리오 요약
```

`cmd/pm`의 전체 리소스/verb 표는 `go run ./cmd/pm help` 출력 또는
`.claude/skills/portfolio-data/SKILL.md` 참고. 가격 동기화·계좌 동기화는 더 이상
백그라운드로 자동 실행되지 않음 — `pm price-sync`/`pm sync`를 필요할 때 직접 호출.

### Estimate overseas capital gains

```bash
go run ./cmd/pm toss tax-harvest -account TOSS -headroom-krw 2119802
```

Use a Toss-linked account and its remaining gain headroom in whole KRW. The
command reads current US holdings and USD/KRW from Toss. It uses a read-only
database connection and places no orders.

The report recommends `toss_average` to approximate the gain displayed by
Toss. It values the USD `averagePurchasePrice` from holdings at the current
Toss USD/KRW rate and subtracts that basis from net sale proceeds in KRW.
This estimate uses the full held quantity and works with incomplete order
history or without `EXIM_AUTH_KEY`.

In the observed QQQ sale on December 3, 2026, 4.4 shares at USD 665.86
netted USD 2,926.81. Using the USD 391.434591 average purchase price and
approximately KRW 1,324.62/USD gives a gain of KRW 1,595,502 and leaves
KRW 524,300 of the KRW 2,119,802 headroom. Toss showed about KRW 530,000
remaining. The FIFO estimate of KRW 2,083,381 was about KRW 490,000 higher
than the Toss-based estimate. Moving average with buy-date FX gave KRW 1,515,449.

Each row is an independent alternative for the full headroom. Each method
reports estimated share quantity, gross and net USD/KRW proceeds, KRW basis,
gain, and unused headroom. It selects the quantity with the greatest positive gain within the cap,
using whole shares by default. Set `-quantity-decimals N` to a value from 0 to
6 to model a finer quantity increment. A quantity of zero means no positive
gain fits. A fractional estimate uses the requested calculation precision and does not
validate fractional order eligibility or the currently sellable quantity.

The secondary `fifo` and `moving_average` estimates can diverge from the gain
displayed by Toss. With `EXIM_AUTH_KEY` configured, the command follows every
page of CLOSED orders for each holding. Each buy uses the order's filled USD
amount plus commission, converted at
the [EXIM deal base rate](https://www.data.go.kr/data/3068846/openapi.do) on its
reported fill date in Korea. When that date has no publication, the most recent
published rate within the prior six days is used. Toss reports one aggregated
execution per order, so partial fills within an order share its reported fill
timestamp. A hypothetical sale uses the holding's last price, current Toss
USD/KRW and a 0.1% sell commission. These inputs approximate the
[settlement-date exchange rate used for tax calculations](https://www.law.go.kr/lsLinkProc.do?chrClsCd=010202&joLnkStr=%EC%A0%9C178%EC%A1%B0%EC%9D%985&joNo=017805000&lsNm=%EC%86%8C%EB%93%9D%EC%84%B8%EB%B2%95+%EC%8B%9C%ED%96%89%EB%A0%B9&mode=2).

Actual settlement gains can exceed the supplied headroom when execution
prices, exchange rates, or costs differ from the estimate.

The [split table](../internal/services/tax_harvest_splits.go) records
[SCHD's 3-for-1 split](https://www.schwabassetmanagement.com/products/schd),
with October 11, 2024 as the first day of post-split trading. Before
reconciliation, the command multiplies earlier buy and sell quantities by
three, using midnight US Eastern on that day as the cutoff. Each buy keeps
its total USD cost, including commission, and its original Korean FX date,
so its per-share basis falls to one third. Fills at or after the cutoff are
already in post-split units. A symbol row with adjusted fills lists the
events in `applied_splits`, with an `effective_at` timestamp and a `ratio`
expressing new shares per old share.

The `status` and `reason` fields describe the primary estimate. Read
`history_status` and `history_reason` for the comparison methods, including
unavailable inputs and failed reconciliation. When holdings exceed a positive,
non-oversold history quantity by at most 0.01 share, the comparisons can still
be estimated. The row's
`unknown_basis_quantity` and `warning` fields report the excluded shares.
Both FIFO and moving-average sizing use only shares with a reconstructed
basis. The unknown shares may have a different place in the broker's FIFO
order. Set `-history-tolerance SHARES` to a nonnegative decimal in ordinary
notation to override the default, or set it to `0` to require an exact match.
The report echoes the applied value as `history_tolerance`. Larger excesses,
history quantities above holdings, oversold histories, and histories with no
remaining shares stay `history_mismatch`. The command also flags buys and sells that share a fill
timestamp, since their execution order affects the reconstructed basis.
Transfers, unlisted corporate actions, open fills, and
[orders outside the API's coverage](https://developers.tossinvest.com/docs/order-history)
can make the order history incomplete. Matching quantities alone cannot detect
offsetting events or confirm the broker's tax basis.

## 코드 생성

```bash
make go-gen                # sqlc generate
```

## 빌드

```bash
make go-build              # go build ./...
go build -o pm ./cmd/pm    # pm 바이너리만
```

## 테스트

```bash
make go-test               # go test ./... (integration 제외)
make go-cover              # 커버리지 + 85% 게이트 (생성 코드 제외)
go test -tags integration ./...   # 통합 테스트 포함
go test ./internal/arch/   # 아키텍처 가드 (레이어 경계)
```

### rebalance-plan / execute-rebalance-plan 스킬 스크립트 (Python)

`.claude/skills/{rebalance-plan,execute-rebalance-plan}/scripts/*.py`는 Go 빌드에 포함되지 않는
독립 유틸리티 — 표준 라이브러리 `unittest`로 커버:

```bash
python3 -m unittest discover -s .claude/skills/rebalance-plan/scripts -p 'test_*.py'
python3 -m unittest discover -s .claude/skills/execute-rebalance-plan/scripts -p 'test_*.py'
```

### Live API smoke tests

Live tests are opt-in and must never run in CI by default.

```bash
set -a && source .env && set +a
TOSS_LIVE=1 go test ./internal/toss -run TestLiveFetchAccountSnapshot -count=1 -v
```

Toss account sync requires:

- `TOSS_CLIENT_ID`
- `TOSS_CLIENT_SECRET`
- `TOSS_BASE_URL` (optional; defaults to `https://openapi.tossinvest.com`)
- `TOSS_ACCOUNT_SEQ` (optional for the live test; when absent, the first account from `/api/v1/accounts` is used)

The live test calls only read endpoints: OAuth token issuance, accounts, holdings, KRW/USD buying power, and USD/KRW exchange rate. It logs counts and presence checks only; do not print tokens, account numbers, raw holdings, or balances.

## 린트/검증

```bash
make go-vet                # go vet ./...
make go-lint                # golangci-lint run
sqlc diff                   # sqlc 생성물 최신 여부
make go-check                # generate + build + vet + lint + test 일괄
```

## 디버깅

### KST 마이그레이션

기존 DB 행은 `+00:00` offset 으로 저장되어 있으나, 신규 행은 `+09:00`(KST)로 저장됨.
코드 레벨에서 파싱 시 양쪽 모두 허용 (`internal/ktime` 패키지). 자연 복구되며 별도 마이그레이션 불필요.

읽기 영향 모델: Stock, Group, Account, Holding, Deposit, StockPrice (6개).
`OrderExecution`은 예외 (KST 도입 이후 생성). 타임스탬프는 `ktime.Now()`로 설정.

### Pre-commit `go test` build failure on partial commits

Pre-commit stashes **unstaged tracked** changes but leaves **untracked** files
in place. An untracked test file referencing unstaged implementation code makes
`go test ./...` fail at build time during commit. Fix: stage the implementation
together with its test, or move the untracked test file aside for that commit.
