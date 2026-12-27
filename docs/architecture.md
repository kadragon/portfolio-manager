# Architecture

## 레이어 구조

```
cmd/pm                        포트폴리오 관리·조회·동기화
cmd/rebalance-order           KIS·Toss 주문
cmd/toss-order-manage         Toss 주문 정정·취소, 조건 주문, 금액 주문, 소수점 매도
  ↓
internal/container/           합성 루트 — cmd/가 여기서 repository/service/KIS·Toss 클라이언트를 얻음
  ↓
internal/services/            비즈니스 로직 (포트폴리오, 가격, 주문 실행, KIS·Toss 동기화)
  ↓
internal/repositories/        DB 액세스 — GP-1 (sqlc 래핑)
  ↓
internal/db/sqlc/             생성된 쿼리 (modernc.org/sqlite, pure Go)
```

레이어 의존성 방향: `cmd/ → services/ → repositories/ → db/sqlc`. `cmd/`는 `container`에서 받은 저장소를
직접 사용하거나 서비스에 주입한다. `internal/db`·`internal/db/sqlc` 직접 import 금지.

CLI는 명령마다 새 프로세스로 실행된다. `pm price-sync`는 가격을, `pm sync -account <이름 또는 UUID>`는
연결된 계좌의 보유 종목과 현금을 동기화한다. 백그라운드 작업은 없다.

## 핵심 원칙

1. **Repository 레이어가 모든 DB 액세스 소유** (GP-1) — `internal/arch/arch_test.go`가 강제
2. **레이어 의존성 역전 금지** (GP-3) — `internal/arch/arch_test.go`가 강제
3. **KIS live 테스트는 `KIS_LIVE=1` 가드** (GP-2) — 미설정 시 `t.Skip`
4. **시크릿은 `.env`로만** (GP-4) — golangci-lint(gosec)가 검사

## 주요 패키지

| 패키지 | 역할 |
|--------|------|
| `internal/container` | 합성 루트 (composition root). DB 위에 repository/service/KIS·Toss 클라이언트 조립 |
| `internal/models` | 도메인 구조체 |
| `internal/{uuidx,numeric,datex,ktime}` | Peewee 호환 SQLite 타입 (UUID hex, NUMERIC affinity, KST datetime) |
| `internal/kis` | KIS API 클라이언트 (auth/token/price/balance/order, 통합 클라이언트). `Session`(`session.go`)이 키 세트별 인증 요청(토큰·헤더·`EGW00123` 갱신·GET `EGW00201` 백오프·GET `rt_cd` 검사)을 전담하고, 엔드포인트 클라이언트는 경로·TR-ID·파라미터·파싱만 가진다 — **주의:** `DomesticOrderClient`/`OverseasOrderClient`는 CANO/AcntPrdtCd를 struct 필드로 굽는다(계좌별로 매번 새 client 필요). `DomesticBalanceClient.FetchAccountSnapshot(cano, acntPrdtCd string)`처럼 메서드 인자로 받지 않으니 재사용하면 다른 계좌 주문이 잘못된 계좌로 나간다 — 계좌마다 `container.BuildKISOrderClient(keyID, cano, acntPrdtCd)`로 새로 만들 것 (`internal/services/order_execution_service.go` 참고) |
| `internal/toss` | Toss Invest API 클라이언트 (인증, 시세, 계좌, 주문) |
| `cmd/pm` | 전체 명령은 `pm help`, Toss 조회는 `pm toss help` 참고. 기본 출력은 JSON, `holding list -brief`는 탭으로 구분 |

## 데이터 모델

SQLite 단일 파일 (기본 `.data/portfolio.db`, `PORTFOLIO_DB_PATH`로 변경). 스키마는 `internal/db/schema.sql` (Peewee 프로덕션 DB와 컬럼 순서/인덱스명 호환). 주요 테이블: `groups`, `stocks`, `accounts`, `holdings`, `deposits`, `stock_prices`, `order_executions`.

## DB 접근 규칙

- 모든 쿼리는 Repository 메서드를 통해서만 (sqlc 쿼리 직접 호출 금지)
- `cmd/`·`services/`에서 sqlc 직접 호출 금지 (arch 테스트로 강제)
- 쿼리 추가: `query/queries.sql` 편집 → `make go-gen` → `internal/db/sqlc/` 생성 확인
- 타임스탬프는 Go 코드(`ktime.Now()`)에서 설정 — SQL DEFAULT 미사용 (Peewee 호환)
