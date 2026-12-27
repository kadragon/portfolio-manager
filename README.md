# Portfolio Manager

국내외 주식과 현금을 관리하는 개인용 명령줄 도구입니다. 한국투자증권(KIS) Open Trading API와
Toss Invest API에서 시세와 계좌 정보를 가져옵니다. 웹 서버 없이 터미널에서 직접 실행하거나
Claude Code 스킬로 대화하며 사용할 수 있습니다.

## 주요 기능

- **포트폴리오 관리** — `portfolio-data`로 계좌, 그룹, 종목, 입금 내역, 보유 수량을 등록·조회·수정·삭제합니다.
- **대시보드** — 현재가, 평가액, 수익률과 연환산 수익률을 확인합니다. 그룹별 실제 비중은 `pm snapshot -fx <원/달러 환율>`로 조회합니다. 벤치마크는 첫 입금일부터의 가격 변동률(`lump-sum`, 기본값) 또는 각 입금 시점에 맞춰 투자한 결과(`timing-matched`)로 비교합니다.
- **계좌와 시세 동기화** — `portfolio-sync`로 보유 종목과 원화·달러 잔액을 갱신하고 KIS에서 종목별 자산 분류를 가져옵니다. 계좌와 가격은 명령을 실행할 때만 갱신됩니다.
- **가격 이력** — 일별 가격을 조회하거나 직접 정정합니다. `pm price-backfill`로 과거 종가를 채우고 `pm price repair`로 휴장일에 잘못 저장한 종가를 점검합니다.
- **리밸런싱** — `rebalance-plan`이 `pm snapshot`의 그룹별 평가 결과를 바탕으로 매매 계획을 세웁니다. `execute-rebalance-plan`은 TOSS·ISA 계좌 주문을 처리합니다.
- **증권사별 조회** — `pm kis order-cash`로 매수 가능 금액을 확인합니다. `pm toss`로 시세, 종목별 수급, 잔고, 주문 내역을 조회하고 `pm toss tax-harvest`로 해외 주식 양도차익 목표에 맞는 매도 수량을 추정할 수 있습니다.
- **주문 이력** — `pm order-execution list`로 주문 유형, 지정가, 처리 상태를 확인합니다. 이력은 새 기록만 추가하며 종목과 상태로 필터링할 수 있습니다.

## 기술 구성

| 구분 | 기술 |
|------|------|
| 명령줄 도구 | Go (`cmd/pm`, `cmd/rebalance-order`, `cmd/toss-order-manage`) |
| 대화형 인터페이스 | Claude Code 스킬 (`.claude/skills/`) |
| 데이터베이스 | SQLite (`modernc.org/sqlite`, `CGO_ENABLED=0` 지원) + sqlc |
| 시세와 주문 | KIS Open Trading API, Toss Invest API |
| 원·달러 환율 | 한국수출입은행 EXIM API 또는 고정 환율 |

## 시작하기

### 준비 사항

Go 1.26.2 이상을 설치하고 저장소 최상위 디렉터리에서 실행합니다.
스킬을 사용하려면 Claude Code가 필요합니다.

### 설치와 실행

로컬 데이터는 API 키 없이도 관리할 수 있습니다. 아래 예시에서는 `go run ./cmd/pm`을
사용합니다. 본문에서는 이 명령을 `pm`으로 줄여 씁니다.

```bash
go run ./cmd/pm help
go run ./cmd/pm account list
go run ./cmd/pm dashboard
go run ./cmd/pm toss help
```

`dashboard`와 `snapshot`은 기존 DB를 읽기 전용으로 엽니다. 처음에는 `pm account list`로 DB를 생성하세요.
기본 데이터베이스는 `.data/portfolio.db`입니다. 다른 파일을 쓰려면 `PORTFOLIO_DB_PATH`를 지정하세요.

### 환경 변수 (`.env`)

필요한 연동 항목만 실행 디렉터리의 `.env`에 작성하세요. 셸에 설정한 값이 우선합니다.
주석은 별도 줄에 적고 실제 키와 계좌번호는 저장소에 올리지 마세요.

```env
# KIS 시세와 계좌 연동
KIS_APP_KEY=
KIS_APP_SECRET=
KIS_ENV=demo
# 계좌번호 앞 8자리와 상품 코드 2자리
KIS_CANO=
KIS_ACNT_PRDT_CD=
# 두 항목 대신 KIS_ACCOUNT_NO에 10자리를 입력해도 됩니다.

# Toss Invest API
TOSS_CLIENT_ID=
TOSS_CLIENT_SECRET=

# 원·달러 환율
EXIM_AUTH_KEY=
# 고정 환율을 쓰려면 아래 줄의 주석을 해제하세요.
# USD_KRW_RATE=1350.00
```

**KIS 모의투자에는 `demo`, `vps`, `paper` 중 하나를 지정하세요.** `real`과 `prod`는 실전투자용입니다.
생략하면 `real`을 사용합니다. 알 수 없는 값도 실전 서버 주소를 선택하지만 거래 ID를 선택할 때 오류가 납니다.

달러 자산을 원화로 평가하려면 환율을 설정하세요. `USD_KRW_RATE`가 EXIM보다 우선하며
둘 다 없으면 대시보드에 달러 자산의 원화 평가액이 0원으로 표시될 수 있습니다.

### 동기화와 주문

`pm account update`에서 `-kis-account-no` 또는 `-toss-account-seq`로 계좌를 연결하세요.
`pm sync -account`에는 계좌 이름이나 UUID를 지정합니다. 시세는 `pm price-sync`로 갱신하세요.

- `rebalance-order`는 KIS와 Toss에 시장가 주문을 냅니다. `-price`를 지정하면 지정가 주문을 냅니다.
- `toss-order-manage`는 주문 정정·취소, 조건 주문, 미국 주식 달러 금액 주문과 소수점 수량 매도를 지원합니다.

두 주문 도구 모두 기본값은 미리보기입니다. `toss-order-manage`는 미리보기에서도 작업에 따라 기존 주문, 종목 정보, 매도 가능 수량을 조회합니다.
**`-yes`를 붙이면 주문 요청을 전송합니다.**
응답을 받지 못했다면 다시 주문하기 전에 증권사에서 접수 여부를 확인하세요.

### 코드 생성

SQL 쿼리를 수정할 때는 다음 명령으로 Go 코드를 다시 생성합니다.

```bash
make go-tools   # sqlc v1.31.1 설치
make go-gen     # sqlc generate
```

## 프로젝트 구조

```text
cmd/pm/                 포트폴리오 관리, 동기화, 대시보드, 증권사별 조회
cmd/rebalance-order/    리밸런싱 주문
cmd/toss-order-manage/  Toss 주문 관리
.claude/skills/         Claude Code 스킬과 보조 스크립트
internal/
  container/            저장소, 서비스, API 클라이언트 구성
  services/             평가, 시세, 주문 실행, 계좌 동기화
  repositories/         sqlc를 이용한 데이터 접근
  db/                   스키마와 sqlc 생성 코드
  kis/, toss/           증권사별 API 클라이언트
  uuidx/, numeric/, datex/, ktime/   SQLite 호환 자료형
query/queries.sql       sqlc 쿼리 원본
```

## 테스트

```bash
make go-test    # 전체 Go 테스트
make go-cover   # 커버리지 기준 85% (sqlc 생성 코드, cmd, container, models 제외)
```

KIS 실서버 연동 테스트는 기본적으로 건너뜁니다. 테스트는 `.env`를 직접 읽지 않으므로 `KIS_APP_KEY`, `KIS_APP_SECRET`, `KIS_ENV`를 셸에 내보낸 뒤 필요한 테스트만 실행하세요.

```bash
KIS_LIVE=1 go test ./internal/kis -run TestLiveOverseasPriceRaw -v
```

## 라이선스

독점 소프트웨어입니다.
