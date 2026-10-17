# slot-reminder-server

42 평가 슬롯 리마인더의 서버. 설계 문서를 먼저 읽는다.

| 경로 | 내용 |
|---|---|
| `docs/data-model.md` | 데이터 모델 v0.1 — 19개 테이블, 설계 근거, 동기화·알림 규칙, 42 API 확인 결과 |
| `docs/architecture.md` | 서버 아키텍처 v0.1 — 패키지 경계, 핵심 흐름, 스케줄러, 설정, 보안, 테스트 전략, 구현 순서 |
| `docs/handover.md` | 인수인계 — 현재 상태, 검증된 것, 실행법, 비밀 목록, 열린 문제, 다음 단계 체크리스트 |
| `CLAUDE.md` | Claude Code 세션용 작업 지침(규칙, 명령, 코드 관례) |
| `api/openapi.yaml` | API 계약 (OpenAPI 3.0.3). oapi-codegen 으로 서버 인터페이스, Swift/Kotlin 클라이언트 생성 |
| `db/migrations/` | goose 마이그레이션 (PostgreSQL 16, `btree_gist` 필요). 바이너리에 임베드됨 |
| `db/queries/` | sqlc 쿼리 → `internal/dbgen` |
| `db/model_test.sql` | 스키마 동작 검증 스크립트 (`make schema-test`) |
| `cmd/slotreminder` | 바이너리: `serve` / `worker` / `migrate` / `seed-demo` / `healthcheck` |
| `Dockerfile`, `deploy/` | 배포 이미지(distroless, nonroot)와 VM용 Compose 스택(Caddy·PostgreSQL·백업·경보 스크립트). 절차는 `docs/deploy.md` |
| `docs/deploy.md` | 배포 런북 — VM 준비, 첫 배포, 업데이트·롤백, 백업·복구, 경보, APNs 키, 문제 해결 |
| `internal/` | `config`, `store`, `migrate`, `intra` (42 API 클라이언트), `auth` (로그인 흐름·세션·계정), `api` (생성된 핸들러 구현, 인증 미들웨어, 에러 매핑; 계정·기기·알림 설정·알림 이력·아젠다·평가·슬롯 창·동기화·시간표·일정·ICS 피드; 공개 페이지 `/privacy`·`/support`는 `internal/api/site/`의 HTML을 임베드), `syncer` (동기화 엔진·스케줄러·간격/백오프, 로그타임 E·시험 F 단계), `notify` (알림 계획·엔진 훅·디스패처, `apns`·`fcm` 어댑터), `schedule` (아젠다 병합·충돌, 순수 함수), `ics` (ICS 피드 렌더링, RFC 5545, 순수 함수), `demo` (심사용 데모 계정 시드), `cleanup` (하루 1회 정리 작업), `worker` (백그라운드 루프 조립), `i18n` (언어 매칭, 알림·ICS 문구 카탈로그, 날짜 포맷), `testdb` (테스트용 전용 DB) |
| `scripts/` | `vm-go.sh` (Claude VM 툴체인), `anonymize_probe.py` (프로브 캡처 → `internal/intra/testdata`) |
| `tools/intra-probe/` | 42 API 가정 검증 CLI — `tools/intra-probe/README.md` |
| `tools/fake-intra/` | 로컬 개발용 가짜 42 API (아래 "42 없이 돌리기") |

## 로컬에서 돌려 보기 (42 계정 없이, Docker만)

전체 스택을 이 저장소만으로 띄워 본다: PostgreSQL, 가짜 42 API(`tools/fake-intra`, 익명화 픽스처), 마이그레이션, 심사용 데모 계정 시드, 서버. 42 계정·OAuth 앱·APNs·FCM 키는 필요 없다(푸시는 보내지 않고 알림 행만 남는다). 필요한 것은 Docker(Compose v2 포함, Docker Desktop이면 그대로)와 8080·8484 포트.

```sh
make demo-local        # 이미지 빌드(처음 몇 분) → 기동 → scripts/demo-local-check.sh 가 curl 로 한 바퀴 돌고 결과를 찍는다
make demo-local-down   # 정리(컨테이너와 데이터베이스 볼륨 삭제)
```

`make demo-local`이 끝나면 다음이 손에 있다.

- **데모 계정**(앱 심사용과 같은 것, 42 없이): `POST /v1/auth/demo`에 코드 `telecadeta-demo`를 보내면 세션이 온다. 그 세션으로 `GET /v1/me`, `GET /v1/me/agenda?from&to`(시간표·일정·평가·열린 슬롯과 충돌), `GET /v1/me/notifications`, `GET /v1/me/logtime`, `GET /v1/me/exams?from&to`를 부른다. 데이터는 시드 시점(오늘) 기준이다.

```sh
curl -s localhost:8080/v1/auth/demo -H 'content-type: application/json' -d '{"code":"telecadeta-demo"}'
curl -s "localhost:8080/v1/me/agenda?from=$(date -u +%Y-%m-%dT00:00:00Z)&to=$(date -u -v+7d +%Y-%m-%dT00:00:00Z)" -H 'authorization: Bearer <session_token>'   # Linux: date -u -d '+7 days'
```

- **가짜 42 로그인과 동기화**: 브라우저로 `http://localhost:8080/v1/auth/login?platform=ios`를 열면 가짜 인트라(`localhost:8484`)가 바로 승인하고 `slotreminder://auth?code=…`로 돌아온다(앱이 받을 URL이라 브라우저는 열지 못하지만 주소에 code가 있다). 그 code를 `POST /v1/auth/exchange {"code": …}`에 넣으면 세션이 오고, 워커가 10초 안에 그 사용자(`user01`)를 동기화해 평가·슬롯이 미러되고 알림이 계획된다(`GET /v1/me/sync`, `GET /v1/me/agenda`). `scripts/demo-local-check.sh`가 이 과정을 curl로 재현한다.
- 서버 로그: `docker compose -f docker-compose.demo.yml logs -f app`(`msg=sync`, `msg="notify: planned"`). 페이지: `http://localhost:8080/privacy`, `/support`.

구성은 `docker-compose.demo.yml` 하나다(프로젝트 이름 `slotreminder-demo`, 개발용 `docker-compose.yml`의 DB와 겹치지 않는다). 그 안의 키는 이 스택 전용 임시값이고, 서버 컨테이너는 가짜 인트라 컨테이너의 네트워크 네임스페이스에서 돌아 `localhost:8484`가 서버에게도 브라우저에게도 같은 가짜 42가 된다(42 로그인은 브라우저를 `INTRA_BASE_URL`로 보내므로). 8080이나 8484가 이미 쓰이고 있으면 그 프로세스를 멈추고 다시 `make demo-local`.

## 처음 한 번

```sh
cp .env.example .env            # 값 채우기; make gen-keys 로 키 생성
make db-up                      # docker compose: postgres:16 (+ slotreminder_test DB)
set -a; source .env; set +a
make vendor                     # go mod tidy && go mod vendor
make build && ./bin/slotreminder migrate up
./bin/slotreminder serve        # http://localhost:8080/healthz · /privacy · /support
```

코드 생성(스키마나 스펙을 바꿨을 때) — 생성물(`internal/dbgen`, `internal/apigen`)은 커밋한다:

```sh
brew install sqlc               # 또는 SQLC="docker run --rm -v $(pwd):/src -w /src sqlc/sqlc" make generate-db
make generate                   # sqlc generate + go tool oapi-codegen
```

Go는 1.26 계열의 최신 패치(CI `go-version: 1.26.x`, Dockerfile `golang:1.26`; `govulncheck`가 옛 패치의 표준 라이브러리 취약점을 잡아낸다). sqlc 버전은 CI(`ci.yml`)와 맞춘다(지금 1.31.1). 생성 파일 머리의 `sqlc vX.Y.Z` 줄이 그 버전이다; CI가 다시 생성해서 커밋과 다르면 실패한다.

## 42 없이 돌리기

`tools/fake-intra` 는 익명화 픽스처(`internal/intra/testdata`)를 42 의 URL·페이지네이션·레이트리밋 헤더 모양으로 서빙하고, OAuth 는 누가 와도 승인한다. 시각은 픽스처의 가장 늦은 평가가 이틀 뒤, 가장 늦은 슬롯이 하루 뒤가 되도록 옮긴다. `/v2/users/:id/locations`(로그타임 미러의 원천)는 캡처가 없어 최근 45일 치 세션을 그 자리에서 만들어 준다(오늘 진행 중인 세션은 `end_at: null`). `LOGTIME_ENABLED=true` 로 서버를 띄우면 동기화 로그의 `logtime_call=true` 와 `GET /v1/me/logtime` 에서 확인할 수 있고, `-locations-status 502` 로 띄우면 그 읽기가 실패해도 동기화가 정상 마감되는 것을 본다. 시험도 같다: 토큰 엔드포인트가 `client_credentials` 그랜트에 앱 토큰(`fake-app-…`)을 주고 `/v2/users/:id/exams` 는 그 토큰에만 `exams.json`(가장 늦은 시험이 사흘 뒤가 되도록 옮김)을 서빙한다(학생 토큰에는 403, 실제 인트라와 같다). `EXAMS_ENABLED=true` 로 띄우면 `exams_call=true` 와 `GET /v1/me/exams?from&to` 에서 보이고, `-exams-status 403` 으로 띄우면 42 가 권한을 거둬 간 상황을 흉내 낸다(동기화는 경고만 남기고 정상).

```sh
go run ./tools/fake-intra                                   # :8484
INTRA_BASE_URL=http://localhost:8484 INTRA_CLIENT_ID=x INTRA_CLIENT_SECRET=x ./bin/slotreminder serve
open 'http://localhost:8080/v1/auth/login?platform=ios'     # 바로 slotreminder://auth?code=... 로 돌아온다
```

그다음 `POST /v1/auth/exchange {"code": ...}` 로 세션을 받으면, 워커가 다음 틱에 그 사용자(`user01`, 100001)를 동기화한다 — 로그의 `msg=sync` 줄과 `evaluations`·`slots` 테이블에서 확인. 같은 트랜잭션에서 알림이 계획되므로(`msg="notify: planned"`) `notifications` 테이블과 `GET /v1/me/notifications` 에 리마인더 행이 생긴다. APNs/FCM 키가 없으면 디스패처는 행을 `sent` 로 마감만 하고(전송 기록 없음) 앱 내 알림 센터용 이력만 남는다.

## 데모 계정 (App Store 심사용, 42 없이)

```sh
./bin/slotreminder seed-demo                                   # 사용자 -1 'demo' + 오늘 기준 시간표·일정·평가·슬롯·알림; 재실행하면 오늘 기준으로 재배치
DEMO_ENABLED=true DEMO_CODE=<8자 이상> ./bin/slotreminder serve
curl -s localhost:8080/v1/auth/demo -H 'content-type: application/json' -d '{"code":"<DEMO_CODE>"}'
```

데모 사용자는 42 토큰·동기화 상태가 없어 워커가 건드리지 않는다(`GET /v1/me/sync` 는 404). 데모 계정의 `DELETE /v1/me`(앱의 계정 삭제)는 계정을 지우지 않고 `seed-demo`와 같은 재시드를 한 뒤 그 세션만 폐기한다 — 심사자가 눌러도 다음 심사자의 데모 로그인이 막히지 않는다(architecture.md §5.7). ICS 피드는 `POST /v1/me/feeds {}` 의 `url` 을 캘린더 앱에 구독 URL로 넣는다(세션 불필요, 지난 30일~앞 90일, 5분 캐시).

## 검사

```sh
make check                      # vet + 단위 테스트 + 스펙 lint (DB 없이도 됨)
make test-db                    # TEST_DATABASE_URL 이 있으면 DB 통합 테스트까지 (테스트마다 전용 DB를 만드므로 CREATEDB 권한 필요)
make schema-test                # db/model_test.sql
```

CI(`.github/workflows/ci.yml`)는 위에 더해 `govulncheck`, 마이그레이션 up→reset→up 왕복, `sqlc compile`, 생성 코드 최신 여부, redocly lint를 돌리고, `main` 푸시와 `v*` 태그에서는 이미지를 `ghcr.io/jihoon42/slot-reminder-server`(linux/amd64 + arm64)로 올린다.

## 배포

작은 VM + Docker Compose(`deploy/`). 로컬에서 이미지를 만들어 보려면:

```sh
docker build -t slotreminder --build-arg VERSION=$(git describe --tags --always --dirty) .
docker run --rm slotreminder version
```

VM 준비부터 첫 배포·업데이트·백업·복구·경보까지는 `docs/deploy.md`.

## 빌드 환경 (Claude 쪽)

Claude가 쓰는 리눅스 VM(aarch64)은 go.dev 와 Go 모듈 프록시에 닿지 않는다(GitHub 은 된다). 그래서

- 툴체인: `scripts/vm-go.sh` 가 GitHub `actions/go-versions` 릴리스에서 go.mod 의 `go` 버전에 맞는 최신 패치를 받아 `$HOME/go-<버전>` 에 푼다. `eval "$(scripts/vm-go.sh)"` 로 환경(`GOROOT`, `PATH`, `GOTOOLCHAIN=local`, `GOFLAGS=-mod=vendor`)을 잡는다. 폴더에는 아무것도 남기지 않는다.
- 의존성: `vendor/` 를 쓴다. import 가 바뀌면 맥에서 `make vendor` (= `go mod tidy && go mod vendor`). `vendor/` 는 `.gitignore` 에 있다.
- 코드 생성: `go tool oapi-codegen` 은 vendor 에 있어 그대로 되고, sqlc 는 GitHub 릴리스 바이너리(`sqlc_<ver>_linux_arm64.tar.gz`)를 `$HOME/bin` 에 받아 쓴다. 그래서 쿼리·스펙 변경 뒤 생성까지 VM 에서 끝난다.

DB 가 필요한 테스트(`TEST_DATABASE_URL`)는 VM 에서는 건너뛰고, CI 와 Claude 의 클라우드 샌드박스(PostgreSQL 16)에서 돈다.

## 상태

- 데이터 모델·아키텍처·API 스펙: v0.1. 42 API 가정은 프로브로 확인 완료(3차 2026-10-08: 예정 평가는 `me/scale_teams`에만, 완료 평가는 `users/:id/scale_teams`에만 온다 — 동기화 호출 순서를 그에 맞췄다; 남은 것은 피평가자 쪽 corrector 가시성과 예약 이동).
- 서버 코드: 골격, `intra`(architecture.md §6), `auth` + `/auth/*`·`/me` API(§5.1), `syncer` 엔진 + 스케줄러(§5.2, §7), `notify` 계획·훅·디스패처 + APNs·FCM 어댑터 + 기기·알림 설정·알림 이력 API(§5.3, §5.4). Go 1.26 + vendor 로 빌드·vet·테스트, 실제 PostgreSQL 에서 로그인·세션·계정 삭제·동기화 시나리오·알림 계획(충돌, 취소→되살림)·전송(기기별 기록, 토큰 무효화, 재시도, 최종 실패) 통합 테스트 통과, 가짜 APNs/FCM 게이트웨이로 어댑터 검증, 가짜 42(`tools/fake-intra`)로 로그인→동기화→알림 행→이력 API까지 손으로 확인. 실제 42 계정으로 동기화 확인(슬롯 16청크 미러). §13-7 완료: `schedule` 병합·충돌 + 아젠다·평가·슬롯 창·동기화 상태·시간표(칸 겹침은 DB 제약 → 409 `overlap`, 한 트랜잭션)·일정 API, DB 통합 테스트와 가짜 42 e2e로 확인. §13-8 완료: `ics` 렌더러 + 피드 API 4개(API 35/35), `seed-demo`(음수 id, 실행 시점 상대, 재실행 가능), 워커의 하루 1회 정리 작업(`cleanup`). 다음은 architecture.md §13 의 9번(배포) — `docs/handover.md` 체크리스트. 2026-10-13(§13-10): 로그타임 미러(동기화 단계 E, `logtime_days`·`campuses`; 켜기는 계정 단위: 데모 항상, `LOGTIME_PILOT_LOGINS`, 전원은 `LOGTIME_ENABLED`)와 `GET /me/logtime`(API 36/36). 2026-10-14: 캠퍼스별 하루 상한 `LOGTIME_DAILY_CAP_HOURS`(읽을 때만 적용, 저장은 원값)로 `daily_cap_hours`·`counted_seconds`. 2026-10-14(§13-11): 시험 미러: 앱 토큰(client_credentials)으로 본인 신청 목록만 읽는 동기화 단계 F(`exams`·`exam_registrations`, 6시간에 1회, 403이 반복돼도 동기화는 정상), `GET /me/exams`(API 37/37; 아젠다에는 섞지 않는다), 알림 종류 셋(앱 1.1.0 이상 기기가 있는 계정에만), 데모 시험, 처리방침 개정(시행일 2026-10-22).
- 배포: VM + Docker Compose로 결정, `Dockerfile`·CI 이미지·`deploy/`·`docs/deploy.md` 준비, 로컬에서 스택 기동과 백업·복구 연습 완료. 남은 것은 VM·도메인을 만들고 첫 배포(`docs/handover.md` §7).
- 미결: 실제 캘린더 앱에서의 ICS 구독 확인은 공개 URL이 생긴 뒤.
