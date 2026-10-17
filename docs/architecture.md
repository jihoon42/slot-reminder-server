# 42 슬롯 리마인더 — 서버 아키텍처 v0.1

작성일: 2026-09-14 · 전제: `docs/data-model.md` v0.1, `api/openapi.yaml` 0.1.0 · 스택: Go 1.26 (goose v3.28 이 요구), net/http + chi, pgx + sqlc + goose, oapi-codegen, log/slog, golang-ical (42 클라이언트와 APNs·FCM 어댑터는 표준 라이브러리만)

## 1. 목표와 제약

이 서버가 하는 일은 셋뿐이다. **42를 대신 지켜본다**(동기화), **사용자 대신 기억한다**(알림), **한 화면에 합쳐 보여준다**(아젠다). 나머지는 이 셋을 안전하게 하기 위한 장치다.

제약은 다음과 같다.

| 제약 | 결과 |
|---|---|
| 42 API 예산: 앱당 2 req/s, 1,200 req/h | 사용자 요청 경로에서 42 API를 **절대** 호출하지 않는다. 42 호출은 워커만 하고, 앱은 미러를 읽는다. |
| 알림이 최우선 기능 | 알림 생성은 멱등(dedupe_key), 전송은 기록(deliveries)되고, 놓친 알림은 재시도된다. |
| 혼자 유지보수, 사용자 수백 명 | 프로세스 하나 + PostgreSQL 하나로 충분해야 하고, 그 이상은 설정 한 줄로 나뉘어야 한다. |
| 배포 형태 미정 | 인프라에 묶이는 결정을 코드에 넣지 않는다: 상태는 전부 PostgreSQL, 비밀은 환경변수, 프로세스 역할은 `ROLE` 변수. |
| 앱은 iOS·Android 네이티브 | OpenAPI 스펙이 계약이다. 서버 핸들러 인터페이스와 Swift/Kotlin 클라이언트를 같은 파일에서 생성한다. |
| 42 전체 캠퍼스 대상, UI는 ko/en/fr/pt | 캠퍼스별 시간대·언어를 사용자 속성으로 다룬다. 서버 문구는 메시지 카탈로그로 렌더링하고 코드에 한국어를 박지 않는다. 사용자가 늘면 42 예산(앱당 1,200/h)이 첫 병목이므로 공개 후 "Official App" 한도 상향을 신청한다. |

원칙을 한 줄씩 적으면: *42가 원천인 데이터는 워커만 쓴다 · 프로세스 메모리에 기대는 상태는 레이트 리미터 하나뿐이다 · 순수 함수로 만들 수 있는 것(시간표 펼치기, 충돌, 알림 계획)은 DB도 네트워크도 모르게 만든다.*

## 2. 구성 요소

```mermaid
flowchart LR
    subgraph clients [클라이언트]
        ios[iOS 앱 / 위젯]
        android[Android 앱 / 위젯]
        cal[외부 캘린더 앱]
    end
    subgraph server [slotreminder 프로세스]
        api[api<br/>chi + 생성된 핸들러]
        auth[auth]
        sched[schedule<br/>펼치기·병합·충돌]
        syncw[sync worker<br/>스케줄러 + 엔진]
        intra[intra client<br/>레이트 리미터]
        plan[notify.Plan + Hook]
        disp[notify.Dispatcher<br/>apns · fcm]
        ics[ics]
    end
    pg[(PostgreSQL)]
    intra42[api.intra.42.fr]
    apns[APNs]
    fcm[FCM]

    ios & android -->|OpenAPI /v1| api
    cal -->|GET /feeds/token.ics| api
    api --> auth & sched & ics
    api --> pg
    syncw --> intra --> intra42
    syncw --> plan
    syncw --> pg
    disp --> pg
    disp --> apns & fcm
    auth -->|OAuth code 교환| intra42
```

`auth`가 42를 호출하는 유일한 요청 경로다(로그인 시 코드 교환과 `/v2/me` 한 번). 이것도 예산에서 나가므로 6절의 리미터를 같이 통과한다.

## 3. 프로세스 구성 — 아직 정하지 않은 것을 다루는 법

한 바이너리 `slotreminder`에 서브커맨드를 둔다.

| 커맨드 | 하는 일 |
|---|---|
| `slotreminder serve` | HTTP API. `ROLE=all`(기본)이면 워커 고루틴(동기화 스케줄러, 알림 디스패처)도 같은 프로세스에서 띄운다. `ROLE=api`면 API만. |
| `slotreminder worker` | 워커만. `ROLE=api`인 API 인스턴스와 짝지어 쓴다. |
| `slotreminder migrate up\|down\|status` | goose 마이그레이션. 배포 스크립트가 `serve` 전에 실행. |
| `slotreminder seed-demo` | App Store 심사용 데모 계정과 데이터를 넣는다(멱등). |

두 안의 비교:

| | 단일 프로세스 (`ROLE=all`) | API / 워커 분리 |
|---|---|---|
| 운영 단위 | 컨테이너 1 + PostgreSQL | 컨테이너 2 + PostgreSQL |
| API 수평 확장 | 불가(워커가 둘이 되면 안 됨) | 가능 |
| 레이트 리미터 | 프로세스 메모리 | 워커 프로세스 메모리(워커 1개 유지) |
| 배포 중단 | 재시작 동안 API·알림 모두 잠깐 멈춤 | API는 롤링, 워커는 잠깐 멈춤 |
| 언제 | 지금 | API 지연이 워커 부하에 흔들릴 때, 혹은 인스턴스를 2개 이상 두고 싶을 때 |

**결정(2026-09-15)**: 단일 프로세스(`ROLE=all`) + 작은 VM(1 vCPU / 1 GB, Ubuntu LTS) + Docker Compose. 파일은 `deploy/`(compose, Caddyfile, 백업·경보 스크립트), 절차는 `docs/deploy.md`. 이미지는 CI가 GHCR에 올리고(`Dockerfile`, distroless·nonroot, amd64+arm64) VM은 pull만 한다. 컨테이너 HEALTHCHECK는 `slotreminder healthcheck`(자기 `/healthz`).

불변식은 하나다: **워커 역할을 맡은 프로세스는 항상 정확히 하나다.** 42 예산 계수기가 프로세스 메모리에 있고 알림 디스패처가 리스 없이 도는 이유가 이것이다. 나중에 워커를 여러 개 두고 싶으면 (a) 예산 계수기를 PostgreSQL 한 줄(`advisory lock` + 카운터)로 옮기고 (b) `notifications`에 `sending` 상태와 리스를 추가하면 된다 — 데이터 모델은 그때 한 마이그레이션이면 된다.

배포 형태를 정할 때 참고할 최소 구성: 작은 VM(1 vCPU / 1 GB)에 Docker Compose로 `slotreminder` + `postgres:16` + 리버스 프록시(Caddy, TLS 자동), 또는 관리형 PostgreSQL이 붙는 PaaS 컨테이너 하나. 어느 쪽이든 코드는 같다.

## 4. 패키지 구조와 의존 방향

```
cmd/slotreminder/            main: serve | worker | migrate | seed-demo
tools/intra-probe/           42 API 가정 검증 CLI (별도 문서)
tools/fake-intra/            로컬 개발용 가짜 42 API: 익명화 픽스처를 42의 URL·페이지네이션·헤더 모양으로 서빙, OAuth는 자동 승인
api/openapi.yaml             계약. oapi-codegen 으로 서버 인터페이스·타입 생성
db/migrations, db/queries    스키마와 sqlc 쿼리 (data-model.md)
internal/
  config/      환경변수 → Config 구조체, 시작 시 검증 (키 길이, URL, 필수값)
  dbgen/       sqlc 생성물. 손대지 않는다
  store/       pgxpool 열기, 트랜잭션 헬퍼 `store.Tx(ctx, func(q *dbgen.Queries) error)`
  intra/       42 API 클라이언트: OAuth(사용자 토큰 + 앱 토큰 client_credentials), 레이트 리미터, 타입, 페이지네이션, 에러 분류, 픽스처 클라이언트
  auth/        state 서명, 콜백 처리, login_codes, 세션 발급/검증, 토큰 암호화(AES-GCM), /me 계정 작업
  testdb/      테스트 전용: 테스트마다 마이그레이션된 전용 DB 하나 (TEST_DATABASE_URL 서버 안에 생성·삭제)
  syncer/      사용자 한 명 동기화 엔진 + 스케줄러 루프 + 이벤트 타입 + 간격·백오프 계산 + 로그타임 미러 단계 E(`logtime.go`: 세션 → 캠퍼스 날짜별 합계, 순수 함수 `perDay`) + 시험 미러 단계 F(`exams.go`: 앱 토큰으로 신청 읽기, 본인 42 id로만) (`sync`는 표준 라이브러리 이름이라 `syncer`)
  worker/      백그라운드 루프 조립: 디스패처·정리 작업은 항상, 42 앱이 설정돼 있으면 스케줄러, 아니면 DB ping만 하며 대기
  cleanup/     하루 1회 정리 작업: 오래된 슬롯·알림·로그인 코드·세션·폐기 피드 삭제 (10절)
  schedule/    아젠다 병합(`Merge`)과 충돌 계산(`Conflicts`; 판정 규칙 `Collides`는 notify도 쓴다) — 순수 함수. 시간표 펼치기는 DB 쿼리가 한다(data-model.md §4)
  notify/      Plan(이벤트·상태 → notifications 행 후보, 순수) / Hook(syncer.Notifier: 트랜잭션 안에서 입력 수집 → Plan → 적재) / Dispatcher(마감 행 → 기기별 전송·기록) / versions.go(시험 종류를 받을 수 있는 앱 버전 판정)
  notify/apns  APNs HTTP/2 + 토큰(.p8, ES256 JWT) 인증 어댑터 — 표준 라이브러리만
  notify/fcm   FCM HTTP v1 + 서비스 계정(RS256 JWT → 액세스 토큰) 어댑터 — 표준 라이브러리만
  ics/         ICS 피드 렌더링(RFC 5545, 라이브러리 없음) — `schedule.Merge` 결과를 VEVENT로, 순수 함수 (5.6절)
  i18n/        지원 언어 목록·매칭(ko/en/fr/pt; `pt-BR`→`pt`, 미지원→`en`), 메시지 카탈로그(언어 × 42키: 알림 33 + ICS 9), 상대 날짜·시각·기간 포맷
  apigen/      oapi-codegen 이 만든 ServerInterface·타입 (generate 대상)
  api/         핸들러(ServerInterface 구현), 미들웨어(세션, 로깅, 복구, 요청 크기), 에러 매핑, 공개 페이지 `/privacy`·`/support`(`site/`의 HTML을 임베드), `GET /me/logtime`(`logtime.go`, 설정 `LogtimeConfig`는 `cmd`가 `config`에서 옮겨 준다), `GET /me/exams`(`exams.go`, `ExamsConfig`도 같은 식)
  demo/        데모 계정 시드(`seed-demo`): 음수 id, 실행 시점 상대 시각, 재실행 가능 (5.7절)
```

의존 방향(화살표 방향으로만 import):

```
api ──▶ auth(인터페이스로), schedule, ics, notify(읽기 전용: 이력 조회), dbgen, store   (데모 재시드는 `Deps.DemoReset` 함수로 주입 — `cmd`가 `demo.Seed`를 묶고 `api`는 `demo`를 모른다)
worker ─▶ syncer, notify, notify/apns, notify/fcm, cleanup, intra, config, store
syncer ─▶ intra, dbgen, store   (알림기는 `syncer.Notifier` 인터페이스; 구현은 notify.Hook)
notify ─▶ syncer(Result·Event 타입), schedule(충돌 판정 `Collides`), i18n, dbgen
notify/apns, notify/fcm ─▶ notify(Target·Message·PushError 타입)
auth ─▶ intra(OAuth 교환·/v2/me), dbgen, store
ics ─▶ schedule(값 타입), i18n   (DB·시계 없음)
demo ─▶ notify(Hook), syncer(이벤트 타입), dbgen, store
cleanup ─▶ dbgen
schedule, notify.Plan ─▶ (값만; DB·네트워크 없음)
intra ─▶ (표준 라이브러리만)
```

`syncer`가 `api`를 모르고, `api`가 `syncer`를 모른다. 앱이 "지금 동기화해 줘"라고 하면 `api`는 `sync_states.next_sync_at`을 당겨 놓을 뿐이고, 워커가 다음 틱에 집어 간다. 둘 사이의 유일한 통로는 DB다. 둘은 `intra.Client` 하나를 **공유**한다(`cmd/slotreminder/serve.go`의 `intraDeps`) — 레이트 예산이 프로세스에 하나이기 때문이다.

`syncer.Engine`은 42를 세 인터페이스로만 본다: `Intra{Refresh, WithToken, App}`(토큰 갱신, 사용자 토큰 묶기, 앱 자신의 시야), `WithToken`이 돌려주는 `intra.Source`(사용자 토큰 호출), `App`이 돌려주는 `intra.AppSource`(앱 토큰 호출, 시험뿐).

```go
type Source interface {
    Me(ctx) (Me, error)
    UpcomingScaleTeams(ctx) (List[ScaleTeam], error)                            // /v2/me/scale_teams?filter[future]=true — 예정(미완료) 평가
    ScaleTeams(ctx, userID int64, from, to time.Time) (List[ScaleTeam], error) // /v2/users/{id}/scale_teams?range[begin_at] — 완료 평가
    ScaleTeamHistory(ctx, userID int64) (List[ScalePair], error)               // /v2/users/{id}/scale_teams (range 없음) — 완료 이력의 (scale, project) 쌍만, 느슨한 디코더
    Slots(ctx, from, to time.Time) (List[Slot], error)                          // /v2/me/slots?range[begin_at]
    Locations(ctx, userID int64, from, to time.Time) (List[Location], error)   // /v2/users/{id}/locations?range[begin_at]: 세션(접속 중이면 EndAt nil, host 없음), 느슨한 디코더
    Project(ctx, id int64) (Project, error)
}

type AppSource interface {
    UserExams(ctx, userID int64, from, to time.Time) (List[Exam], error)       // /v2/users/{id}/exams?range[begin_at]: 앱 토큰, 그 사용자의 신청 목록, 느슨한 디코더
}
```

`AppSource`는 앱 토큰(client_credentials)으로 하는 읽기다. 학생 토큰이 거부하는 시험 목록 하나를 위해 있고, **앱 토큰은 아무 사용자의 시험도 읽히므로 동기화 중인 사용자 본인의 42 id로만 부르며 그 밖의 것은 읽지 않는다**. 이 원칙은 `intra.AppSource`와 `syncer/exams.go`의 주석에도 있다. `List[T]`는 항목과 `X-Total`, 그리고 페이지 상한에 잘렸는지(`Truncated`)를 함께 돌려준다 — 잘린 목록으로는 "사라진 것" 처리를 하면 안 되기 때문이다(5.2절 4단계). `Skipped`는 느슨한 디코더가 건너뛴 객체 수다(`ScaleTeamHistory`, `Locations`, `UserExams`; 다른 디코더는 첫 이상한 객체에서 실패한다). 실제 구현은 `Client.WithToken(token)`이 돌려주는 HTTP 클라이언트, 테스트 구현은 `intra-probe` 캡처를 익명화한 `testdata/`를 읽는 `intra.Fixture`다(호출 기록, 예약된 실패, `Shift`로 시각 이동). 엔진 테스트는 네트워크 없이 돈다(11절).

## 5. 핵심 흐름

### 5.1 로그인

```mermaid
sequenceDiagram
    participant App
    participant API as slotreminder /v1
    participant Intra as api.intra.42.fr
    App->>API: GET /auth/login?platform=ios (in-app 브라우저)
    API-->>App: 302 → intra authorize (state = HMAC(platform, nonce, exp))
    App->>Intra: 로그인·동의
    Intra-->>API: GET /auth/callback?code&state
    API->>API: state 검증 (서명, 만료 10분)
    API->>Intra: POST /oauth/token (code) → access/refresh
    API->>Intra: GET /v2/me
    API->>API: intra_users·users·settings·sync_states upsert, 토큰 암호화 저장, projects 선적재
    API-->>App: 302 → APP_RETURN_URL?code=<login_code> (universal link / app link)
    App->>API: POST /auth/exchange {code}
    API-->>App: {session_token, user}
    App->>API: PUT /me/devices/{install_id} (푸시 토큰, 권한 상태)
```

- authorize 요청의 scope는 `public projects`다. 슬롯 읽기(`/v2/me/slots`)가 `projects` 스코프를 요구한다는 게 프로브로 확인됐고, 42 동의 화면에는 "Manage teams, slots and all projects related stuff"가 뜬다. 앱은 쓰기를 하지 않지만 권한 문구는 그렇게 보이므로, 로그인 화면에 "42가 슬롯을 읽을 때 요구하는 권한이며 이 앱은 슬롯을 만들거나 지우지 않는다"는 한 줄을 넣는다(ko/en/fr/pt).
- `state`는 서버에 저장하지 않는다. `base64url(platform|nonce|exp) . base64url(HMAC-SHA256)`으로 만들고(`auth.StateSigner`, 10분) 콜백에서 검증한다. 저장이 없으니 테이블도 없고, 재시작에도 살아남는다. 사용자가 42 동의 화면에서 거부하면 42는 `code` 없이 `error=access_denied`로 돌아오므로 콜백은 `code`를 선택 파라미터로 받고, 그 경우 앱 링크에 `?error=access_denied`를 붙여 보낸다. 앱이 받는 `error` 값은 `access_denied` / `intra_denied`(42가 코드를 거부) / `intra_unavailable`(네트워크·5xx·429) / `internal` 넷. state가 틀리면 앱으로 보내지 않고 400 HTML 페이지("앱에서 다시 시도")를 준다 — 어느 앱이 시작한 로그인인지 보증할 수 없기 때문이다.
- 콜백은 세션 토큰을 딥링크에 싣지 않는다. `login_codes`에 60초짜리 일회용 코드를 넣고 그 코드만 보낸다. `POST /auth/exchange`가 코드를 소비하며 세션을 발급한다 — 소비는 `UPDATE ... WHERE code_hash = $1 AND consumed_at IS NULL AND expires_at > now() RETURNING` 한 문장이라 두 번 쓸 수 없다. 코드·세션 토큰은 32바이트 난수의 base64url(43자)이고 DB에는 SHA-256만 있다. `/auth/exchange`와 `/auth/demo`는 주소당 분당 10회(메모리 토큰 버킷).
- 앱으로 돌아가는 링크는 iOS universal link / Android app link를 우선하고, 커스텀 스킴은 폴백이다. 커스텀 스킴은 다른 앱이 가로챌 수 있어서 일회용 코드가 필요했던 것이다.
- 세션 토큰은 32바이트 랜덤(base64url), DB에는 SHA-256만. 만료 180일, `last_used_at`은 요청마다가 아니라 1시간에 한 번만 갱신(쓰기 줄이기). 로그아웃은 `revoked_at`.
- 가입 시 `users.timezone`은 `/v2/me`의 `campus[primary].time_zone`(IANA 이름으로 로드되지 않으면 `UTC`), `locale`은 `campus[primary].language.identifier`를 `i18n.Match`로 지원 목록(ko/en/fr/pt)에 맞추고 없으면 `en`. 두 값은 첫 로그인에만 씨앗으로 쓰고 재로그인은 건드리지 않는다(사용자가 바꾼 값 보존). 앱은 첫 로그인 뒤 기기 언어가 지원 목록에 있으면 `PATCH /me {locale}`로 맞춘다. `notification_settings`·`sync_states` 행은 이때 만든다(쿼리에서 INNER JOIN 하는 이유). `/v2/me`의 `projects_users[].project`도 이때 `projects`에 미리 넣어 두어 동기화 때 조회를 아낀다. 이 모든 쓰기는 한 트랜잭션(`auth.Service.enrol`)이다.
- 재로그인(토큰 무효화 뒤): 같은 흐름. `intra_tokens`를 덮어쓰고 `invalid_since`를 비우고 `sync_states.paused_reason`을 풀고 `next_sync_at = now()`.
- 요청 인증: 생성된 strict 핸들러 앞의 미들웨어 하나(`api.guard`)가 operation id 로 공개 작업(`GetHealth`, `StartLogin`, `FinishLogin`, `ExchangeLoginCode`, `DemoLogin`, `GetFeedCalendar`)을 구분하고, 나머지는 `Authorization: Bearer` 를 `auth.Authenticate`로 풀어 `Principal{SessionID, UserID, Platform, IsDemo, Timezone, Locale}`을 컨텍스트에 넣는다. 핸들러는 결과 객체 또는 에러만 돌려주고, 에러→HTTP 매핑은 `api.responseErrorHandler` 한 곳이다(`*api.HTTPError`, `auth.ErrUnauthorized`→401, `auth.ErrInvalidCode`→401, `*auth.ValidationError`→400 `validation` + details, 그 밖에는 500 + 요청 id 로그). 아직 없는 작업은 501을 돌려주되 세션 검사는 똑같이 받는다.
- 데모 로그인 세션의 `platform`은 `web`(모름). 42 앱 등록에는 콜백 URL `<PUBLIC_BASE_URL>/v1/auth/callback`을 정확히 넣어야 한다(로컬은 `http://localhost:8080/v1/auth/callback`; 42는 여러 줄을 허용).

### 5.2 동기화

```mermaid
sequenceDiagram
    participant S as syncer.Scheduler (워커 2, 10s 틱)
    participant DB as PostgreSQL
    participant E as syncer.Engine
    participant I as intra.Client
    participant N as Notifier (notify.Plan)
    S->>DB: ClaimDueSyncs(1명, lease 120s) — 워커마다 한 명씩, SKIP LOCKED
    S->>E: Sync(user)
    E->>DB: GetSyncState (첫 동기화인지), 토큰 로드·복호화 (만료 5분 전이면 refresh 후 즉시 저장)
    E->>I: A. UpcomingScaleTeams() — 예정 평가, 상한 없음, 페이지 ≤ 5, 401이면 refresh 한 번 후 재시도
    E->>DB: CountUnfilledEvaluations(now-2h, now) — 시작했는데 결과 없는 평가가 있을 때만 B
    E->>I: B. ScaleTeams(userID, now-2h, now) — 완료 객체(team·mark·flag), 조건부
    E->>I: C. Slots(now, now+30d) — 같은 규칙
    E->>DB: ClaimScalesHarvest — scales_harvested_at IS NULL 이고 마지막 시도가 24h 전이면 시도 시각을 적고 D
    E->>I: D. ScaleTeamHistory(userID) — 완료 이력에서 (scale, project) 쌍만, 느슨한 디코더; 실패해도 경고만 남기고 계속
    E->>DB: ClaimLogtimeRead: LOGTIME_ENABLED 이고 마지막 시도가 1h(앱이 청했으면 15m) 전이면 시도 시각을 적고 E
    E->>I: E. Locations(userID, 이달 1일-2일, now+1일): 캠퍼스 시간대(campuses; 모르면 Me() 한 번) 자정 기준 날짜별 합계로 줄임; 실패해도 경고만 남기고 계속
    E->>DB: ClaimExamsRead: EXAMS_ENABLED(또는 파일럿)이고 마지막 시도가 6h(앱이 청했으면 15m) 전이면 시도 시각을 적고 F
    E->>I: F. App().UserExams(userID, now-1일, now+60일): 앱 토큰(캐시, 401이면 한 번 재발급), 본인 id로만; 실패(403 포함)해도 경고만 남기고 계속
    E->>I: Project(id) — 모르는 프로젝트만 (프로세스 캐시; 수확한 쌍의 프로젝트 포함)
    E->>DB: Tx: UpsertIntraUser*, UpsertProject*, ListScaleProjects → UpsertScaleProject*(새 쌍이면 BackfillEvaluationProjects), MarkScalesHarvested(D가 성공했을 때), ListEvaluationStates(이벤트 판정), UpsertEvaluation*(알려진 값은 COALESCE, 팀 없으면 scale_projects 에서 project), 참여자 재작성, UpsertSlot*, DeleteLogtimeDays → InsertLogtimeDays → MarkLogtimeSynced(E가 성공했을 때), UpsertExam* → UpsertExamRegistration* → DeleteVanishedExamRegistrations(잘리지 않았을 때) → MarkExamsSynced(F가 성공했을 때)
    E->>DB: Tx: CancelVanishedEvaluations(start+2m ~, 상한 없음), MarkVanishedSlots — 잘리지 않았을 때만
    E->>N: AfterSync(tx, Result{이벤트, 관찰 집합}) — 같은 트랜잭션 안
    E->>DB: commit, FinishSyncOK(next_sync_at = 적응형)
```

엔진의 단계와 규칙(`syncer.Engine.Sync`):

1. **토큰.** `access_token_expires_at - now < 5m`이면 먼저 refresh. 42 호출이 401을 돌려주면 refresh 한 번 후 재시도(호출당 한 번). refresh가 `invalid_grant`면 `intra_tokens.invalid_since`, `sync_states.paused_reason = 'token_invalid'`(1시간 뒤가 아니라 **재로그인까지** 멈춤 — `paused_reason`이 있으면 `ClaimDueSyncs`가 집지 않는다), `TokenInvalid` 이벤트를 알림기에 넘긴 뒤 `ErrTokenInvalid`로 끝난다. 새 토큰(액세스·리프레시 둘 다 — 리프레시 토큰도 회전한다)은 **응답을 받은 즉시 저장**한다(DB 오류면 3회 재시도, 그래도 실패하면 토큰을 무효 처리한다 — 프로브로 확인한 대로 42는 refresh 순간 옛 액세스 토큰을 무효화하므로 저장 못 한 새 토큰은 잃어버린 토큰이다). refresh는 사용자당 직렬화한다(같은 사용자를 두 워커가 동시에 refresh하면 한쪽의 리프레시 토큰이 죽는다 — 리스가 그 보장이다).
2. **수집.** 호출 셋, 보통은 둘만 나간다(데이터 모델 5절). **A** `UpcomingScaleTeams()` = `/v2/me/scale_teams?filter[future]=true`: 예정(미완료) 평가 전부, 양쪽 역할, 상한 없음 — 2026-10-08 프로브로 **이 목록만 예정 평가를 준다**는 것이 확인됐다(`users/{id}` 쪽은 범위가 덮어도 완료분만 준다). corrector 쪽 객체에는 `team`이 없고 `correcteds`는 `"invisible"`이다. **B** `ScaleTeams(userID, now-2h, now)` = `/v2/users/{id}/scale_teams?range[begin_at]`: 완료(filled) 객체만 오는 목록이라 결과 관찰용이고, **DB에 그 창 안에 시작했는데 `filled_at`·`cancelled_at`이 모두 NULL인 평가가 있을 때만**(`CountUnfilledEvaluations`) 부른다 — 완료 객체가 team·project·mark·flag와 피평가자 참여자를 가져온다. **C** `Slots(now, now+30d)` = `/v2/me/slots?range[begin_at]`: 파라미터 없이 부르면 전체 이력이 와서 예산을 태운다(프로브에서 860청크). 관찰 집합은 A∪B(A를 먼저, B를 뒤에 써서 두 호출 사이에 채워진 평가는 완료 객체가 이긴다). 단건 조회 `/v2/scale_teams/:id`는 학생 토큰으로 403이라 쓰지 않는다. 응답이 페이지 상한(5)을 넘으면 `List.Truncated`가 서고 경고 로그가 남는다 — A가 잘렸으면 4단계(사라진 평가)를, C가 잘렸으면 사라진 청크 처리를 건너뛴다. 500청크는 30일 안에 125시간을 여는 양이라 실제로는 닿지 않는다.
2-D. **scale → 과제 수확(D).** corrector 쪽 예정 객체에는 `team`이 없고 학생 토큰으로는 scale의 과제를 물을 수 없다(data-model §9-12, 전부 403). 그래서 `team`이 보이는 객체마다 `(scale.id, team.project_id)` 쌍을 `scale_projects`에 적는다(`learnScaleProjects`: `ListScaleProjects`로 아는 쌍을 읽고 `UpsertScaleProject`; **처음 보는 쌍**이면 `BackfillEvaluationProjects`로 같은 scale의 `project_id IS NULL` 줄을 — 누구의 줄이든 — 소급해 채운다, 이벤트 없음). 팀 없는 객체는 업서트 때 이 표에서 과제를 찾는다. 쌍의 원천은 A·B의 객체와, **사용자당 평생 한 번** 읽는 완료 이력 **D** `ScaleTeamHistory(userID)` = `/v2/users/{id}/scale_teams`(range 없음, 최대 5페이지): `sync_states.scales_harvested_at IS NULL`이고 마지막 시도로부터 24시간(`Options.HarvestRetry`)이 지났을 때만 C 뒤에 부른다(`ClaimScalesHarvest`가 `scales_harvest_attempted_at`을 적으면서 판정, 마이그레이션 00008). 쌍만 수확한 뒤 같은 트랜잭션에서 `MarkScalesHarvested`(성공한 읽기만). 이력의 옛 평가는 미러에 넣지 않는다. **D의 실패는 동기화의 실패가 아니다**(`harvestHistory`): 경고 로그 `sync: scale team history failed, harvest postponed`(`user_id`, `err`)만 남기고 A·B·C 결과로 정상 마감하며, 하루 뒤 다시 시도한다 — 예외는 D 도중 토큰이 죽은 경우(`ErrTokenInvalid`, 일시정지). 디코더도 수확 전용으로 느슨하다(`intra.decodeScalePairs`): `scale.id`·`team.project_id`만 읽고 둘 중 하나라도 없거나 0이거나 모양이 다르면 그 객체만 건너뛴다(`List.Skipped`, 경고 로그 `skipped`); `begin_at`·`duration`은 보지 않는다. 엄격한 디코더(`decodeScaleTeams`)로 이력 전체를 읽던 처음 구현은 옛 객체 하나만 이상해도 매번 실패해 그 사용자의 동기화를 영영 멈출 수 있었다(2026-10-09 `fix-harvest-nonfatal`). 한계: 처음 보는 scale 버전은 누군가 완료할 때까지 과제를 모른다(`project_id NULL`, 앱은 `scale.name`).
2-E. **로그타임 미러(E).** 켜진 계정만: `Options.Logtime`(`LOGTIME_ENABLED`, 기본 꺼짐)이면 전원, 아니면 `Options.LogtimePilotLogins`(`LOGTIME_PILOT_LOGINS`, 소문자 42 로그인)에 있는 사용자(`GetUserCampusZone`이 돌려주는 `login`으로 판정; 데모 계정은 동기화가 없고 시드가 이달 치를 넣는다). 호출 전에 `ClaimLogtimeRead`가 `sync_states.logtime_attempted_at`을 적으면서 간격을 판정한다: 마지막 시도로부터 `LogtimeRefresh`(1시간)가 지났을 때, 앱이 `POST /me/sync`로 청한 뒤 처음 도는 동기화(`sync_requested_at > last_success_at`)에서는 `LogtimeRefreshRequested`(15분)가 지났을 때. 날짜를 자르는 시간대는 캠퍼스의 것(`campusZone`: `GetUserCampusZone`으로 `campuses.time_zone`; 표에 줄이 없는 옛 계정은 `Me()`를 한 번 불러 `UpsertCampus`·`intra_users.campus_id`를 적는다; 캠퍼스 시간대가 없거나 못 읽으면 `users.timezone`). 범위는 캠퍼스 시간대 이달 1일 0시의 이틀 전부터 지금 + 1일(`logtimeRange`), 세션을 자정에서 잘라 날짜별로 더하고(`perDay`, 접속 중 세션은 동기화 시작 시각까지) 범위 시작 다음 날부터 오늘까지만 남긴다(`reduceLogtime`: 그 앞날은 범위 밖에서 시작한 세션이 빠졌을 수 있다). 트랜잭션 안에서 그 구간의 줄을 지우고 다시 넣은 뒤 `MarkLogtimeSynced(as_of)`. **E의 실패는 동기화의 실패가 아니다**(`readLogtime`): `/v2/me`·locations의 5xx·429, 잘린 목록(5페이지 = 500세션 초과)은 경고 로그(`sync: campus zone unknown, logtime postponed` / `sync: locations failed, logtime postponed` / `sync: locations truncated, logtime not written`)만 남기고 다음 간격에 다시 시도하며, 예외는 토큰이 죽은 경우(`ErrTokenInvalid`, 일시정지). 디코더는 느슨하다(`intra.decodeLocations`: id·`begin_at` 없음, `end_at < begin_at`만 건너뛴다, `host`는 읽지 않는다). 저장하는 것은 날짜별 합계뿐이다(data-model §3.2 `logtime_days`, 개인정보 처리방침 1절).
2-F. **시험 미러(F).** 켜진 계정만: `Options.Exams`(`EXAMS_ENABLED`, 기본 꺼짐)면 전원, 아니면 `Options.ExamPilotLogins`(`EXAMS_PILOT_LOGINS`)에 있는 사용자(`GetUser`의 `login`으로 판정; 데모 계정은 시드가 시험 하나를 넣는다). 학생 토큰으로는 `/v2/users/:id/exams`가 403이라(data-model §9-14) **앱 토큰**으로 읽는다: `e.intra.App().UserExams(userID, now-1일, now+60일)`. 앱 토큰은 남의 시험도 읽히므로 **동기화 중인 사용자 본인의 42 id로만** 부른다. 호출 전에 `ClaimExamsRead`가 `sync_states.exams_attempted_at`을 적으면서 간격을 판정한다: 마지막 시도로부터 `ExamsRefresh`(6시간; 신청은 며칠 전에 하고 알림은 미러에서 계획되므로 자주 읽을 이유가 없다)가 지났을 때, 앱이 청한 뒤 처음 도는 동기화에서는 `ExamsRefreshRequested`(15분). 트랜잭션 안에서 `UpsertExam`·`UpsertExamRegistration`, 잘리지 않았으면 범위 안의 사라진 신청 삭제(`DeleteVanishedExamRegistrations`), `MarkExamsSynced(as_of)`; 훅이 같은 트랜잭션에서 사라진 신청의 대기 행을 취소한다(5.3절). **F의 실패는 동기화의 실패가 아니다**(`readExams`): 토큰 발급 실패, 5xx·429, 그리고 42가 권한을 거둬 간 **403이 반복돼도** 경고 로그(`sync: exams failed, mirror postponed`, `status`)만 남기고 A·B·C로 정상 마감한다; 토큰이 사용자 것이 아니라 일시정지로 이어질 길이 없다. 디코더는 느슨하다(`intra.decodeExams`).
3. **관찰 집합 → DB.** 모르는 프로젝트(평가의 것과 수확한 쌍의 것)는 트랜잭션 **앞에서** `Project(id)`로 채운다(`ListKnownProjectIDs`로 거르고, 한 번 본 id는 프로세스 캐시; 조회 실패는 `project_id NULL`로 넘어가고 다음 동기화가 다시 시도한다). 트랜잭션 안에서 참여자 `intra_users` upsert(`COALESCE`로 더 풍부한 값을 유지), `UpsertProject`, 그다음 `ListEvaluationStates(seenIDs)`로 **쓰기 전 상태**(있었는지, `begin_at`, 취소됐었는지)를 한 번에 읽고 `UpsertEvaluation` + 참여자 삭제 후 재삽입, 슬롯은 `UpsertSlot`(`evaluation_id`는 그 scale_team을 이번에 관찰했을 때만 연결 — 남의 예약은 우리 평가 행이 없다). `UpsertEvaluation`은 `team_id`·`team_name`·`project_id`·`filled_at`·`final_mark`·`flag_name`에 대해 **새 값이 NULL이면 기존 값을 유지**한다(COALESCE): 예정 객체(team 없음, 결과 없음)와 완료 객체(둘 다 있음)가 같은 줄을 번갈아 쓰기 때문이다. `team_id`는 그래서 NULL일 수 있다(마이그레이션 00006).
4. **사라진 것.** `CancelVanishedEvaluations(user, start + 2m, seenIDs)`와 `MarkVanishedSlots(user, from, to, seenIDs)`. 평가의 하한은 "동기화 시작 직후"라 진행 중이던(곧 예정 목록에서 빠질) 평가를 취소로 오해하지 않고, 상한은 없다 — 예정 목록(A)에 상한이 없으니 그 밖이라는 것이 없다. 슬롯은 조회 창 안만. 사라진 평가는 이벤트가 된다. **성공한 수집 뒤에만, 해당 목록이 잘리지 않았을 때만** 실행한다.
5. **이벤트.** 엔진이 만드는 이벤트는 넷: `EvaluationCreated{eval, role}`, `EvaluationCancelled{eval, role}`, `EvaluationRescheduled{eval, role, previousBegin}`, `TokenInvalid`. 첫 동기화(`sync_states.last_success_at IS NULL`)에서는 생성·재조정 이벤트를 만들지 않는다(이력 40건이 "새 평가"로 울리면 안 된다). 이미 지난 평가도 마찬가지. 취소됐던 평가가 다시 보이면 생성 이벤트다. 슬롯에는 이벤트가 없다(창 리마인더는 상태로부터 계획된다).
6. **계획과 적재.** `Notifier.AfterSync(ctx, txQueries, result)`를 **같은 트랜잭션 안에서** 부른다 — 알림기가 실패하면 미러도 롤백되어 "이벤트는 봤는데 알림은 없는" 상태가 남지 않는다. 지금은 `NopNotifier`, 5.3절이 붙는 자리다.
7. **마감.** 성공: `FinishSyncOK(NextInterval)`. 실패: `FinishSyncFailed(err, Backoff, paused)`. 어느 쪽이든 리스는 풀린다. 로그 한 줄: `msg=sync user_id calls evaluations slots events first recent_call harvest_call logtime_call logtime_days exams_call exams truncated next_in duration_ms`(`recent_call=true`는 B를, `harvest_call=true`는 D를, `logtime_call=true`는 E를, `exams_call=true`는 F를 부른 동기화; D·E·F는 성패 무관, `logtime_days`는 E가 쓴 날 수, `exams`는 F가 쓴 신청 수).

에러 분류는 `intra` 패키지가 하고, 백오프는 `syncer.Backoff(err, consecutiveFailures)`가 정한다: `ErrUnauthorized`(401 → refresh 경로, 두 번째 401은 그대로 실패), `ErrRateLimited`(429 → 리미터가 쿨다운, 사용자는 `max(Retry-After, 60s)` 뒤), `ErrTransient`(네트워크, 5xx → `min(60s·2^n, 1h)`), `ErrPermanent`(그 밖의 4xx → 1h), `ErrTokenInvalid`(1h + 일시정지). 사용자 하나의 실패가 다른 사용자를 막지 않는다.

적응형 간격(데이터 모델 5절과 같다): 2시간 안에 평가/열린 창 있음 → 5분, 24시간 안 → 15분, 그 외 → 60분, 앱 포그라운드 → 즉시(최근 60초 안에 돌았으면 무시). 계산은 `syncer.NextInterval(upcoming []time.Time, now)` 순수 함수.

### 5.3 알림 계획 (`notify.Plan`)

입력은 전부 값이다(`notify.Input`): 이벤트 목록, 사용자의 평가(동기화 창 전체, 취소된 것 포함 — 이벤트가 가리킬 수 있으므로), 열린 창(48시간 이내; 신청한 시험이 있으면 마지막 시험의 끝까지), 시간표 발생·개인 일정(7일 이내), 신청한 시험(진행 중이거나 30일 이내)과 그 행을 계획해도 되는지(`ExamNotices`: 최근 기기가 전부 앱 1.1.0 이상인 계정), `notification_settings`, `users.timezone`, `users.locale`, `now`. 출력은 `notifications` 행 후보 목록과, 미발송 리마인더를 취소할 `evaluation_id` 목록, 그리고 창 행·시험 행의 취소 판정 재료(본 창·시험). DB를 모르므로 테이블로 테스트한다. 같은 입력이면 같은 순서로 같은 출력이다.

| 후보 | 조건 | `scheduled_for` |
|---|---|---|
| `eval_created` | 이벤트, `notify_eval_created` | now (방해금지 적용) |
| `eval_cancelled` | 이벤트, `notify_eval_cancelled` | now |
| `eval_rescheduled` | 이벤트, 두 토글 중 하나라도 켜짐 | now |
| `eval_reminder` × 리드 | 예정 평가(취소 안 됨, **7일 이내**)마다, `begin - lead > now` | `begin - lead` |
| `slot_reminder` × 리드 | 열린 창(**48시간 이내**)마다, `begin - lead > now` | `begin - lead` |
| `conflict` | `notify_conflict`, 평가(7일)/창(48시간)이 수업·일정과 겹침(`schedule.Collides`: 반개구간 `[a,b)` 교차, 종일 일정 제외; 같은 제목은 한 번) | now (방해금지 적용) |
| `daily_digest` | 설정됨, **보낼 시각까지 90분 이내**일 때만 만들고, 그날 평가·창이 하나도 없으면 만들지 않는다 | 오늘 현지 `daily_digest_minute` (지났으면 내일) |
| `intra_token_invalid` | 이벤트 | now (방해금지 적용) |
| `exam_reminder` × 리드 | `ExamNotices`, 신청한 시험(**7일 이내**)마다 `eval_reminder_leads`로, `begin - lead > now` | `begin - lead` |
| `exam_conflict` | `ExamNotices`, `notify_conflict`, 시험(7일)이 수업·일정과 겹침(같은 `schedule.Collides`) | now (방해금지 적용) |
| `exam_slot_open` | `ExamNotices`, 진행 중이거나 30일 이내의 시험 × 그 구간과 겹치는 열린 창마다(토글 없음: 예약되면 평가자 취소로 이어진다, roadmap §1) | now (방해금지 적용) |

시험 종류 셋은 iOS 1.0이 모르는 종류라(생성 클라이언트가 `kind`를 닫힌 열거형으로 디코딩해 이력 페이지가 통째로 실패한다; 푸시는 Week 탭으로 떨어져 무해) `Input.ExamNotices`가 참일 때만 계획한다. 훅이 `ListDeviceAppVersions`로 계정의 기기를 읽어, 최근 기기(`invalidated_at`이 없고 `last_seen_at`이 14일 안)가 하나 이상 있고 그 전부의 `app_version`이 1.1.0 이상일 때만 참으로 둔다(`notify/versions.go`, "1.1.0 (3)" 꼴의 앞 숫자만 읽고 보고된 적 없는 버전은 옛것으로 친다). 최근 1.0 기기가 하나라도 있으면 1.1 기기가 함께 있어도 계획하지 않는다. 행은 상태와 무관하게 이력에 남아 1.0 쪽 이력 화면을 깨뜨리기 때문이다(§12). 데모 계정은 그 위에 `DEMO_EXAM_NOTICES`(기본 꺼짐, `notify.WithDemoExamNotices`)가 켜져 있을 때만 이 판정을 받고, 꺼져 있으면 기기와 무관하게 거짓이다(§12). 일일 요약의 시험 줄은 문구뿐이라 모든 계정에 들어간다.

지평선을 두는 이유: 동기화 창은 30일이지만 리마인더를 30일 치 미리 쌓아 두면 대기 큐만 커진다; 매 동기화마다 다시 계획되므로 7일이면 충분하다. 다이제스트를 90분 전에야 만드는 이유: 내용은 보낼 때 다시 렌더링되므로(5.4절) 신선도 문제는 아니고, 하루 전에 만들면 "그날 아무것도 없는" 날마다 행을 만들었다가 보낼 때 취소하게 돼 이력에 `cancelled` 행이 쌓인다 — 동기화 간격(최대 60분) 안에서, 그날 뭔가 있을 때만 만든다.

같은 사실이 매 동기화마다 다시 계획되지만 `dedupe_key`가 같아 `EnqueueNotification`은 두 번째부터 아무것도 하지 않는다(pgx의 `ErrNoRows`가 "이미 있음"). 단, **`cancelled` 상태의 같은 키는 되살린다**(`ON CONFLICT … DO UPDATE … WHERE status = 'cancelled'`): 평가가 API 딸꾹질로 잠깐 사라졌다가 같은 시각으로 돌아오면 리마인더도 돌아와야 한다. 취소·재조정 이벤트는 `CancelPendingForEvaluation`을 먼저 호출한 뒤 새 후보를 넣는다(재조정은 새 `begin_at`이 키에 들어가므로 새 리마인더가 생긴다). 이벤트가 가리키는 평가가 목록에 없어도(창 밖) 이벤트 자체의 시각·역할로 문구를 만든다 — 과제명만 "평가"로 뭉뚱그려진다.

방해금지: `scheduled_for`가 현지 방해금지 구간(자정 넘김 허용)에 들면 구간 끝으로 미룬다. **예외**: 리마인더 둘(15분 전 알림을 아침으로 미루면 의미가 없다), 취소·재조정(늦게 알수록 손해), 다이제스트(사용자가 고른 시각). 제목·본문은 여기서 `locale`로 **한 번 렌더링해 저장**하고(대기 중인 행도 알림 센터가 읽을 수 있게), 보낼 때 디스패처가 **같은 코드(`notify/render.go`의 `renderer`)로 다시 렌더링해 덮어쓴다**(5.4절) — `internal/i18n`의 메시지 카탈로그(언어 × 42키 — 알림 33, ICS 9 —, `{when}`·`{project}`·`{who}` 자리표시자; 네 언어가 같은 자리표시자를 쓰는지 테스트가 확인)와 `i18n.When`(오늘/내일/요일/날짜 + 시각, 사용자 시간대), `i18n.Duration`(15분·1시간·하루). 평가자 미공개(`corrector = "invisible"`)면 "미공개"로 적는다. `data`에는 딥링크 재료만 넣는다: 평가는 `{"evaluation_id"}`, 창은 `{"window_begin","window_end"}`(RFC 3339 UTC), 토큰 무효는 `{"action":"login"}`, 다이제스트는 `{"date"}`, 시험은 `{"exam_id"}`(`exam_slot_open`은 창 재료도 함께).

`notify.Hook`이 이 함수를 엔진에 잇는다(`syncer.Notifier`): 미러가 갱신된 **같은 트랜잭션** 안에서 `GetUser`·`GetNotificationSettings`·`ListUserEvaluations(now-2h, now+30d, 취소 포함)`·`ListOpenSlotWindows(48h)`·(충돌 켜졌을 때만) `ListTimetableOccurrences`·`ListPersonalEvents`로 입력을 모으고, `Plan`을 돌리고, `CancelPendingForEvaluation` → **열린 창에 없는 창 행 취소** → `EnqueueNotification` 순으로 적는다(`Apply`). 창 행 취소: `Plan`은 자기가 본 열린 창의 시작 시각 집합(`Output.OpenWindows`)을 돌려주고, `Apply`는 그 사용자의 대기 중 `slot_reminder`와 창 `conflict`(`evaluation_id IS NULL`) 가운데 키의 `t`/`w` 시각이 집합에 없는 것을 취소한다(`ListPendingWindowNotifications` → `CancelNotifications`) — 사용자가 인트라에서 슬롯을 닫았거나 앞쪽 청크를 닫아 창의 시작이 바뀐 경우(새 시작 시각으로 새 행이 생긴다; 뒤쪽만 줄어든 창은 키가 같아 그대로 두고 보낼 때 새 길이로 렌더링된다). 창이 돌아오면 같은 키의 enqueue가 되살린다. 시험 행도 같은 식이다(`cancelVanishedExams`): `ListUserExams(now, now+30d)`로 모은 신청과 창 목록을 `Output.Exams`·`Output.Windows`로 되돌려 받아, 대기 중 시험 행(`ListPendingExamNotifications`) 가운데 키의 `x`가 신청 목록에 없거나(철회), `t`가 지금의 `begin_at`과 다르거나(이동; 새 시각의 행이 새로 생긴다), `exam_slot_open`은 `w` 시각의 열린 창이 시험과 더는 겹치지 않는 것을 취소한다(`vanishedExamRows`; 로그 `notify: planned`의 `cancelled_exams`·`exam_notices`). 알림기가 실패하면 미러도 롤백된다(5.2절 6단계). 토큰 무효 경로는 트랜잭션 밖에서 같은 훅을 부른다.

### 5.4 알림 전송 (`notify.Dispatcher`)

15초 틱, 한 번에 50행. `ListDueNotifications(50)` → 각 행에 대해 **보내기 직전 새로고침**(아래) → `ListPushTargets(user)` → 기기마다 어댑터 `Push` → `RecordDelivery` → 결과 판정. 50행이 꽉 찼으면 틱을 기다리지 않고 바로 다음 패스(밀린 큐는 제공자 속도로 빠진다).

**보내기 직전 새로고침**(`notify/refresh.go`, 2026-10-11): 행은 하루(리마인더)에서 일주일(충돌) 전에 계획되고 그 사이 세상이 바뀐다 — "내일 14:00"이 당일이 되고, 인트라가 숨기던 팀이 보이게 되고, 창이 줄거나 닫힌다. 그래서 디스패처는 보내기 직전에 `GetUser`(지금의 시간대·언어)와 행의 주제를 DB에서 다시 읽어 계획기와 **같은 `renderer`**로 제목·본문을 다시 만들고(`{when}`은 보내는 시각 기준), 달라졌으면 `UpdateNotificationText`로 행에 덮어쓴 뒤 푸시한다 — **저장된 글자가 곧 보낸 글자**다(알림 이력 API가 그걸 보여 준다). 주제는 dedupe_key의 `t`/`w`(시각)·`l`(리드)·`d`(날짜) 조각(data-model §6, 형식은 그대로)과 `evaluation_id`로 찾는다. 주제가 더는 맞지 않으면 보내지 않고 `cancelled`로 마감한다(로그 `notify.cancelled`, `reason`):

| kind | 다시 읽는 것 | 취소하는 경우(`reason`) |
|---|---|---|
| `eval_reminder`, `eval_created`, `conflict`(평가) | `GetUserEvaluation`: 역할·과제·상대(미공개 여부)·취소·시각 | 취소됨(`evaluation_cancelled`), 키의 시각과 다름(`evaluation_moved`, `eval_created`는 키에 시각이 없어 제외), 이미 끝남(`evaluation_over`), 참여자가 아님(`not_a_participant`) |
| `slot_reminder`, `conflict`(창) | `GetOpenSlotWindow(키의 시각)`: 지금의 길이 | 그 시각에 시작하는 열린 창이 없음(`window_closed`), 이미 끝남(`window_over`) |
| `conflict` | 위에 더해 그 구간의 수업·일정(`loadBusy`)으로 겹침 재계산 | 겹치는 것이 없음(`no_conflict`) |
| `daily_digest` | 키의 날짜(사용자 시간대)의 평가·창 | 그날 아무것도 없음(`nothing_to_digest`) |
| `intra_token_invalid` | — | — (문구만 지금 언어로) |
| `eval_cancelled`, `eval_rescheduled` | 안 읽는다 | — 사건 자체를 전하는 문구이고 즉시 전송된다; 이동 전 시각은 미러에 없다 |
| `exam_reminder`, `exam_conflict` | `GetUserExam(키의 x)`: 이름·시각·장소, 신청 여부 | 신청 철회(`exam_unregistered`), 키의 시각과 다름(`exam_moved`), 이미 끝남(`exam_over`); `exam_conflict`는 겹치는 것이 없음(`no_conflict`) |
| `exam_slot_open` | `GetUserExam` + `GetOpenSlotWindow(키의 w)` | 신청 철회·시험 종료, 창 없음(`window_closed`)·끝남(`window_over`), 창이 시험과 안 겹침(`window_outside_exam`) |

주제를 식별할 수 없는 행(`evaluation_id` 없음, 키에 시각 없음)은 잃어버리지 않고 계획 때 문구 그대로 보낸다(경고 로그). 새로고침의 DB 오류는 전송 실패와 같이 다룬다(`MarkNotificationFailed`, 재시도). 평가 리마인더 쪽 확인은 훅의 `CancelPendingForEvaluation`이 이미 하는 일의 보험이고, 창 쪽 확인은 훅의 창 행 취소(5.3절)와 짝이다 — 동기화와 전송 사이에 닫힌 슬롯은 미러에 아직 없으므로 다음 동기화 전까지는 어느 쪽도 못 막는다. 판정 규칙:

- 실패 0 → `MarkNotificationSent`. 대상 기기가 없거나(로그인만 하고 기기 등록 전), 해당 플랫폼 어댑터가 설정돼 있지 않아도 같다 — 행은 끝나고 앱 내 알림 센터(`GET /me/notifications`)에는 남는다.
- 실패가 전부 죽은 토큰(`PushError.Invalid`)인데 살아 있는 기기에는 갔다 → `sent`. 살아 있는 기기가 하나도 없다 → 재시도해도 소용없으므로 즉시 `failed`(남은 시도 소모 안 함).
- 그 밖의 실패(일시 오류, 네트워크, 제공자 4xx) → `MarkNotificationFailed(err, maxAttempts=5, retryAfter=60s·attempts)`. 5번째 실패에서 `failed`.
- 죽은 토큰은 그 자리에서 `InvalidateDeviceToken` — 다음 패스부터 대상에서 빠진다. 앱이 새 토큰으로 `PUT /me/devices/{install_id}`를 부르면 되살아난다(토큰이 바뀌면 `invalidated_at`이 지워진다).

어댑터는 `notify.Pusher{Push(ctx, Target, Message) (providerID, error)}` 하나로 통일했고, 실패는 `*notify.PushError{Status, Reason, Invalid, Retry}`로 돌아온다. 둘 다 **표준 라이브러리만** 쓴다 — `sideshow/apns2`·`firebase-admin-go`를 벤더링하면 의존성이 수십 개 늘어나는데, 필요한 것은 JWT 서명 30줄과 HTTP 요청 하나다(`intra` 클라이언트와 같은 결정).

- APNs(`notify/apns`): 토큰 기반 인증 — `.p8`(PKCS#8, P-256)로 ES256 JWT를 만들어 50분 캐시(애플: 1시간마다 갱신, 20분보다 자주는 금지), `ExpiredProviderToken`/`InvalidProviderToken`이면 한 번 새로 발급해 재시도. HTTP/2는 Go의 `http.Transport`가 TLS 호스트에 자동으로 협상한다. 헤더: `apns-topic = 번들 id`, `apns-push-type: alert`, `apns-priority: 10`, `apns-collapse-id = dedupe_key`(64바이트 초과면 SHA-256), `apns-expiration`(리마인더는 +1시간, 나머지는 +24시간). 페이로드는 `aps.alert{title,body}` + `aps.sound` + `aps.thread-id = kind` + 최상위에 `notification_id`, `kind`, `data`의 키들(4 KB 초과는 거부). 기기의 `push_env`에 따라 sandbox/production 게이트웨이. `BadDeviceToken`·`DeviceTokenNotForTopic`·`Unregistered`(410)·`ExpiredToken` → 무효화; 429·5xx·`Shutdown` → 재시도; 그 밖의 400(`BadTopic` 등) → 우리 잘못, 재시도 없이 실패.
- FCM(`notify/fcm`): 서비스 계정 JSON(`client_email`, `private_key`, `project_id`, `token_uri`)으로 RS256 JWT를 만들어 `token_uri`에서 액세스 토큰을 받고(만료 2분 전까지 캐시; 401이면 한 번 새로 받아 재시도), `POST /v1/projects/{project}/messages:send`. `notification{title,body}` + `data`(전부 문자열 — FCM 규칙) + `android{priority: high, ttl, notification.tag = dedupe_key}`(같은 알림의 재전송이 화면에서 겹쳐 보이지 않게; `collapse_key`는 기기당 4개 제한이 있어 쓰지 않는다). `UNREGISTERED`·`NOT_FOUND`·`SENDER_ID_MISMATCH`·"registration token"을 탓하는 `INVALID_ARGUMENT` → 무효화; `UNAVAILABLE`·`INTERNAL`·`QUOTA_EXCEEDED` → 재시도.
- 디스패처는 하나다(3절 불변식). 전송 도중 프로세스가 죽으면 그 행은 `pending`으로 남아 다음 틱에 다시 나간다 — **at-least-once**이고, collapse id / tag가 사용자에게 보이는 중복을 접는다.
- 설정: `APNS_KEY_P8`·`APNS_KEY_ID`·`APNS_TEAM_ID`·`APNS_BUNDLE_ID` 넷은 함께 있어야 하고(하나만 있으면 시작 실패), 넷 다 없으면 iOS 전송을 건너뛴다는 경고만 남긴다. `FCM_SERVICE_ACCOUNT_JSON`도 같다. 앱이 붙기 전(지금)은 둘 다 비어 있어도 서버는 정상이다.

기기 등록(`PUT /me/devices/{install_id}`)은 멱등 upsert다: 설치 id가 키, 토큰이 바뀌면 `invalidated_at`을 지우고, 같은 `(platform, push_token)`을 다른 설치가 들고 있으면(토큰을 유지한 재설치) 그쪽에서 먼저 떼어 낸다. iOS 토큰에는 `push_env`가 필수, Android에는 금지. 기기가 보고한 `timezone`은 IANA 이름인지 검증만 하고 `users.timezone`을 바꾸지는 않는다(드리프트 감지용).

### 5.5 아젠다

`GET /me/agenda?from&to`(반개구간 `[from, to)`, 최대 62일)는 네 쿼리를 돌리고 `schedule.Merge`가 합친다: `ListTimetableOccurrences` → `ClassOccurrence`, `ListPersonalEvents` → `PersonalEvent`, `ListUserEvaluations` → `Evaluation`, `ListOpenSlotWindows` → `SlotWindow`. `schedule.Conflicts`가 평가·창마다 겹치는 수업·일정을 붙인다(반개구간 교차 — 10:00–11:00과 11:00–12:00은 겹치지 않는다). 종일 일정은 충돌·충돌 알림에서 제외한다(아젠다·ICS에는 그대로 나온다; data-model.md §6) — 판정은 `schedule.Collides` 하나를 `Conflicts`와 `notify.Plan`이 같이 쓴다. 정렬은 시작 시각 → 종류(수업, 일정, 평가, 창) → id로 결정적이다. 시간표 펼치기는 DB(`ListTimetableOccurrences`, 사용자 시간대의 날짜 단위)가 하고, 핸들러는 `[from, to)`가 닿는 현지 날짜 범위를 넘긴 뒤 `Merge`가 순간 단위로 잘라 낸다. 캐시는 두지 않는다 — 사용자당 수십 행이고, 위젯이 15분마다 부르는 정도다. 응답에 `last_sync_at`(`sync_states.last_success_at`; 데모 계정은 null)을 실어 앱이 "n분 전 기준"을 보여 준다. `GET /me/evaluations`(취소 포함 옵션)와 `GET /me/slots/windows`는 같은 재료의 부분집합이고 충돌도 같이 붙는다. 평가의 `status`는 `cancelled_at`/`filled_at`에서 파생(`cancelled` > `completed` > `scheduled`), `corrector_login`은 미공개면 null, `project`는 조회가 끝난 뒤에만 채워진다.

`GET /me/logtime?month=YYYY-MM`(`internal/api/logtime.go`, 2026-10-13)은 로그타임 미러 한 달치다: `ListLogtimeDays`의 날짜별 합계(있는 날만, 오름차순)와 합계, `as_of`(`sync_states.logtime_synced_at`; 데모 계정은 시드가 실행 시점 상대이므로 요청 시각), 날짜를 자른 시간대(`GetUserCampusZone`: 캠퍼스 시간대, 모르면 사용자 시간대, 동기화와 같은 선택), 캠퍼스 기준치 `baseline_hours`(`LOGTIME_BASELINES`의 그 캠퍼스 항목, 없으면 빈 배열; 기본값은 두지 않는다. 기준치는 캠퍼스마다 다른 규칙이라 다른 캠퍼스에 보이면 틀린 값이다), 하루 상한 `daily_cap_hours`(`LOGTIME_DAILY_CAP_HOURS`의 그 캠퍼스 항목, 없으면 null)와 `counted_seconds`(날짜별과 달 합계: 날마다 `min(seconds, 상한)`, 상한이 없으면 `seconds`·`total_seconds`와 같다. 상한은 읽을 때만 적용하고 저장된 원값은 자르지 않는다, data-model §3.2; 2026-10-14). `month`를 생략하면 그 시간대의 이달. **`enabled`는 계정 단위다**(`LogtimeConfig.enabledFor`, 동기화와 같은 판정): 데모 계정은 항상(42에서 받는 값이 아니라 시드라 처리방침 시행일과 무관하고, 본선 시연과 1.1 심사가 데모로 홈 탭을 본다), `LOGTIME_PILOT_LOGINS`의 로그인은 스위치와 무관하게, `LOGTIME_ENABLED`면 전원. 나머지 계정은 404가 아니라 `enabled: false`에 빈 달: 앱이 "이 계정에는 없음"(카드를 숨김)과 "아직 못 받음"(`enabled: true`, `as_of: null`)을 구분할 수 있게. 42 호출은 없다(워커만 부른다).

`GET /me/exams?from&to`(`internal/api/exams.go`, 2026-10-14)는 시험 미러의 범위 조회다: `ListUserExams`의 신청한 시험(구간 `[from, to)`와 겹치는 것, 시작순; 범위 규칙은 아젠다와 같이 최대 62일)에 시험마다 겹치는 수업·일정(`conflicts`, `schedule.Conflicts`: 종일 제외)과 **시험 시간에 열려 있는 슬롯 창**(`open_slot_windows`, 반개구간 겹침)을 붙인다. 재료는 아젠다와 같은 `sources`를 시험들이 덮는 구간 전체에 대해 읽는다. `as_of`는 `sync_states.exams_synced_at`(데모는 요청 시각). **`enabled`는 로그타임과 같은 계정 단위 판정이다**(`ExamsConfig.enabledFor`: 데모 항상, `EXAMS_PILOT_LOGINS`, 전원은 `EXAMS_ENABLED`; 꺼진 계정은 `enabled: false`에 빈 목록). **시험은 `GET /me/agenda`에 섞지 않는다**: 이미 심사에 낸 iOS 1.0이 `AgendaItem`을 닫힌 discriminator로 디코딩해 모르는 종류를 받으면 아젠다 해석이 깨진다. 아젠다에 넣는 것은 1.0이 사라진 뒤 스펙 범프 때(12절).

시간표 API(`/me/timetables…`)는 sqlc 쿼리 위의 얇은 핸들러다. 규칙: 세트(`timetables`)는 이름·기간, 과목(`timetable_items`)은 제목·색·장소·메모 + 칸 1~14개, 칸은 요일·현지 분. `POST …/items`와 `PUT …/items/{id}`는 **한 트랜잭션**에서 과목을 쓰고 칸을 전부 지운 뒤 다시 넣는다 — 칸을 옮겨도 자기 옛 자리와 부딪히지 않고, 하나라도 겹치면(`EXCLUDE` 위반, SQLSTATE `23P01`) 전체가 롤백되고 409 `overlap`이 돌아간다. PATCH는 스펙의 입력 스키마가 필수 필드를 다 요구하므로 전체 교체다. 일정(`/me/events`)도 같은 식이고, `all_day`면 사용자 시간대의 자정 경계인지 검증한다(앱이 계산해 보낸다, data-model.md §4). 동기화 상태(`GET/POST /me/sync`)는 `sync_states`를 그대로 비추고, `POST`는 `RequestSyncNow`(60초 안에 돈 적 있으면 안 당김)의 결과로 `requested`를 채우며, 일시정지면 409 `sync_paused`, 데모 계정(행 없음)은 404다.

### 5.6 ICS 피드

렌더링은 `internal/ics`(`api → ics → schedule, i18n`; DB·시계 없음), 엔드포인트는 `internal/api/feeds.go`, 쿼리는 `db/queries/feeds.sql`.

- **관리**(세션 필요): `POST /me/feeds`(포함 소스 불리언 4개, 기본은 평가·슬롯만)는 32바이트 랜덤 토큰(`auth.NewSecret`)을 만들어 **SHA-256만 저장**하고 URL `PUBLIC_BASE_URL/v1/feeds/<token>.ics`를 **한 번만** 돌려준다. `GET /me/feeds`는 URL 없는 목록, `DELETE /me/feeds/{id}`는 `revoked_at`을 찍는다(행은 남아 유출된 URL이 계속 죽어 있다; 회전 = 폐기 + 생성). 사용자당 활성 피드 20개 상한(400 `validation`). `PUBLIC_BASE_URL`이 없으면 생성은 503.
- **공개 조회** `GET /feeds/{token}.ics`(세션 없음, 토큰이 자격): 모양 검사(base64url, 128자 이하) → 해시로 `calendar_feeds` 조회(`revoked_at IS NULL`, 사용자 시간대·언어 조인) → 지금 기준 **지난 30일~앞 90일**을 아젠다와 같은 `sources`(포함한 소스만 조회, 취소 평가 포함) → `schedule.Merge` → `ics.Render`. 응답은 `text/calendar; charset=utf-8`, `Cache-Control: private, max-age=300`. `last_fetched_at`은 SQL 조건으로 5분에 한 번만 움직인다. 틀린 토큰은 이유와 무관하게 404. 캘린더 앱 폴링이 캠퍼스 NAT 뒤에서 몰릴 수 있어 IP 제한은 두지 않는다(토큰 256비트).
- **렌더링**: CRLF, 75옥텟 접기(UTF-8 경계 보존), TEXT 이스케이프(`\;` `\,` `\\` `\n`, 제어문자 제거). 시각은 UTC(`DTSTART:20260916T050000Z`, VTIMEZONE 불필요), 종일 일정은 사용자 시간대의 날짜(`DTSTART;VALUE=DATE`, 끝은 배타). UID는 안정적으로: `eval-<id>@<host>`, `slot-<user>-<begin unix>@<host>`, `class-<item_id>-<YYYYMMDD 현지>@<host>`, `event-<id>@<host>`(host는 `PUBLIC_BASE_URL`의 호스트). 평가는 `SUMMARY: <과제> · <역할>`, DESCRIPTION에 상대(미공개면 "미공개")·팀·결과(완료 시)·겹치는 수업/일정, `STATUS:CONFIRMED`; 취소된 평가는 창 안에 있는 동안 `[취소됨]` 접두사 + `STATUS:CANCELLED`로 한 번 더 나간 뒤 사라진다. 열린 슬롯 창은 `TRANSP:TRANSPARENT`(약속이 아니라 가용 시간). 시간표 칸은 RRULE 대신 발생 단위로 펼친다(유효 기간 규칙이 DB 쿼리 한 곳에만 있게). 문구는 `i18n`의 `ics.*` 키(4언어). `X-WR-CALNAME`·`X-WR-TIMEZONE`과 갱신 힌트(`REFRESH-INTERVAL`·`X-PUBLISHED-TTL` 15분)를 싣는다.

### 5.7 계정 삭제와 데모

`DELETE /me` → 세션 검증 → `DELETE FROM users WHERE id = $1` → 캐스케이드. 42 토큰은 42 쪽에서 폐기할 API가 없으므로 그냥 버린다(암호화된 채로 삭제됨). 응답은 204, 이후 그 세션은 401. 공유 미러(`evaluations`·`evaluation_participants`)와 `intra_users` 줄은 그 자리에서는 남고, 다른 앱 사용자가 아무도 참여하지 않는 평가와 어디서도 참조하지 않는 프로필은 다음 정리 작업이 지운다(10절).

**데모 계정의 `DELETE /me`는 삭제가 아니라 재시드다**(2026-10-11, 심사 노트 "resets the demo data"): 세션의 `is_demo`가 참이면 핸들러는 `api.Deps.DemoReset`(`cmd/slotreminder/serve.go`가 `demo.Seed`로 묶는다)을 불러 아래 시드를 오늘 기준으로 다시 깔고, **요청한 세션 하나만** 폐기한 뒤 204를 돌려준다 — 심사자는 로그아웃된 것처럼 보이지만 공유 계정은 남아 다음 심사자가 바로 로그인할 수 있고, 같은 계정으로 로그인 중인 다른 세션은 끊기지 않는다. 시드가 실패하면 500이고 세션은 그대로다; `DemoReset`이 안 묶인 서버(테스트)에서는 503.

데모: `slotreminder seed-demo`(`internal/demo.Seed`, 한 트랜잭션)가 `intra_users(-1, 'demo')`와 합성 동료 3명(`demo_*` — 실제 42 로그인에는 없는 `_`를 넣어 `intra_users.login` 충돌을 피한다), `users(-1, is_demo, Asia/Seoul, en)`, 합성 캠퍼스 `campuses(-1, 'Demo campus', Asia/Seoul)`(데모 사용자의 `campus_id`; `LOGTIME_BASELINES`의 `-1:40/80`과 `LOGTIME_DAILY_CAP_HOURS`의 `-1:12`가 여기 걸린다. 42 캠퍼스가 아니므로 `/me`와 로그인 응답의 `user`는 데모 계정에 `campus_id`를 내지 않는다: 두 앱의 설정 화면에 "캠퍼스 -1"이 보이지 않게, 2026-10-17), 설정 행, 음수 id 과제 4개를 넣고, 데모의 이전 데이터(시간표·일정·슬롯·알림·음수 평가)를 지운 뒤 **실행 시점 기준 상대 시각**으로 다시 깐다: 시간표 1개(과목 3개, 요일을 실행일 기준으로 잡아 2일 뒤 평가가 항상 수업과 겹친다), 일정 3개(내일 치과 — 열린 슬롯과 겹침, 시간 일정, 종일), 평가 5개(내일 피평가, 2일 뒤 평가자, 4일 뒤 평가자 미공개, 3일 전 완료 100점, 5일 뒤 취소), 슬롯 청크 24개(열린 창 + 예약 청크 3개가 창을 가른다), 이달 1일부터 오늘까지의 로그타임(평일 5~7시간, 토요일 3시간, 일요일 없음, 오늘 2.5시간, 오늘 전 가장 가까운 일요일 아닌 날은 13.5시간으로 하루 상한 12시간을 넘긴다(1일, 또는 1일이 일요일인 2일에는 없음); `GET /me/logtime`은 데모에 항상 `enabled: true`). 알림은 실제 동기화와 같은 `notify.Hook`으로 계획한다(생성·취소 알림은 바로, 리마인더·충돌은 제때, 시험 알림 종류 셋은 `DEMO_EXAM_NOTICES`가 켜져 있을 때만: 5.3절). 재실행하면 오늘 기준으로 재배치되고 세션·기기·피드는 남는다. `POST /auth/demo {code}`는 `DEMO_ENABLED=true`일 때만 열리고 `DEMO_CODE`와 비교한다. 데모 사용자는 `intra_tokens`·`sync_states` 행이 없어 워커가 건드리지 않는다(`GET /me/sync`는 404, 아젠다의 `last_sync_at`은 null).

## 6. 42 API 클라이언트 (`internal/intra`)

- 인터페이스는 4절의 `Source`와 `AppSource`. `intra.New(clientID, secret, opts...)`으로 프로세스에 하나 만들고, 사용자 토큰은 `client.WithToken(token)`으로 묶어 `Source`를 얻는다 — 토큰이 갱신되면 다시 묶는다. **앱 토큰**(2026-10-14, `oauth.go`의 `appAccessToken`): `client.App()`이 돌려주는 `AppSource`는 client_credentials 그랜트로 받은 앱 자신의 토큰을 쓴다. 토큰은 클라이언트 안에 하나를 캐시해 만료 5분 전까지 쓰고, 그때 새로 받으며, 호출이 401을 돌려주면(일찍 폐기됨) **한 번만** 새로 받아 다시 부른다(다른 호출자가 이미 바꿔 둔 토큰이면 다시 받지 않는다; 거듭 거부되면 401이 호출자 것). 리프레시 토큰은 없다. 같은 리미터(시간당 1,200은 애플리케이션 단위)를 타고, 토큰은 로그·에러 문자열에 들어가지 않는다. 앱 토큰은 아무 사용자의 시험도 읽히므로 **동기화 중인 사용자 본인의 42 id로만, 시험 목록만** 읽는다(4절). `tools/fake-intra`도 client_credentials를 받아 `fake-app-` 토큰을 주고 `/v2/users/{id}/exams`는 그 토큰에만 200(학생 토큰에는 403)을 준다. `WithBaseURL`은 `INTRA_BASE_URL`(기본 `https://api.intra.42.fr`)에서 오고, 바꾸는 경우는 `tools/fake-intra`를 향할 때뿐이다(서버가 시작 로그에 경고를 남긴다). 표준 라이브러리만 쓴다: OAuth는 `AuthorizeURL`·`Exchange`·`Refresh` 세 함수(리프레시 토큰 회전을 DB에 즉시 저장해야 하므로 `x/oauth2`의 자동 갱신은 오히려 방해다), 리미터는 응답 헤더로 보정해야 해서 직접 만들었다.
- **에러 분류**: 모든 실패는 `*intra.Error{Kind, Op, Status, RetryAfter}`이고 `errors.Is(err, intra.ErrUnauthorized | ErrRateLimited | ErrTransient | ErrPermanent | ErrInvalidGrant)`로 분기한다. 401→Unauthorized, 429와 리미터 거부→RateLimited, 네트워크·5xx→Transient, 그 밖의 4xx와 디코딩 실패→Permanent, 토큰 엔드포인트의 `invalid_grant`→InvalidGrant. 에러 문자열에 토큰은 들어가지 않는다.
- **레이트 리미터** (`intra.Limiter`): 초당 한도는 슬라이딩 윈도(1초 안에 시작 2회)로 예약제 — 호출자는 예약된 시각까지만 잔다. 시간당 한도는 로컬 계수기로 시작(1200)하고 응답의 `X-Hourly-Ratelimit-Remaining`으로 매번 덮어쓴다(재시작 뒤 첫 응답이면 정확). 계수기가 0이 되거나 429를 받으면 쿨다운(`Retry-After` > 시간당 잔여가 남았으면 1초(초당 한도) > 60초)에 들어가고, 그동안 `Acquire`는 자지 않고 `RetryAfter`를 담은 RateLimited 에러를 즉시 돌려준다 — 동기화는 빨리 실패하고 다음 틱에 재시도한다. 42는 리셋 시각을 알려주지 않으므로 쿨다운이 끝나면 **탐침 한 건**만 내보내고 그 응답 헤더로 시간이 넘어갔는지 안다. `Budget()`이 남은 예산이고, 스케줄러는 예산이 여유분(20)까지 내려가면 클레임을 멈춘다(7절).
- **시험 디코더**(`decodeExams`, 느슨): `/v2/users/{id}/exams`의 객체에서 id·`name`·`begin_at`·`end_at`·`location`·`campus{id,name}`만 읽고 `ip_range`·`max_people`·`nbr_subscribers`·`cursus`·`projects`는 버린다; id·시각이 없거나 끝이 앞선 객체만 건너뛴다(`Skipped`), `campus`가 객체가 아니면 캠퍼스만 비운다.
- **타입**: 42의 다형 필드는 경계에서 평평하게 만든다. `corrector`는 객체 또는 `"invisible"`·null → `Corrector *UserRef` + `CorrectorHidden bool`, `correcteds`도 같은 식, `truant: {}`는 없음. `team` 키가 없으면(corrector 쪽 예정 평가) `Team`은 0값이고, `filled_at`이 없으면 `final_mark`·`flag`는 버린다 — 미완료 객체에도 기본 flag "Ok"가 실려 온다(2026-10-08 프로브). `scale.duration`(초, 프로브 확인; 900도 있다) → `time.Duration`과 `EndAt`. `/v2/me`는 email·phone·wallet을 포함하지만 `Me`에는 옮기지 않는다. id·`begin_at`·양수 `scale.duration`이 없는 scale_team은 디코딩 에러(Permanent)다 — 조용한 0이 끝나지 않는 평가가 되는 것보다 낫다.
- **페이지네이션**: `page[size]=100`, `page[number]` 반복. `X-Total`이 있으면 그것으로 끝을 알고, 없으면 짧은 페이지로 안다. 상한은 5페이지(슬롯 500청크 = 30일 안에 125시간 열기)이고 넘치면 `Truncated`와 경고 로그. 프로브에서 본 헤더 `X-Page`/`X-Per-Page`/`X-Total`이 그대로 테스트 서버에도 있다.
- **픽스처**: `scripts/anonymize_probe.py probe-out internal/intra/testdata`가 `intra-probe` 캡처(완료 scale_team 42건, 슬롯 500청크 중 예약 30 + 빈 60, 그리고 캡처에 `raw/scale_teams_future.json`이 있으면 예정 평가 → `scale_teams_future.json`)를 익명화한다: 사람은 id·로그인을 다시 매기고(user01…, 100001…) 이름·이메일·전화·이미지·코멘트·피드백·저장소 필드는 지우거나 가짜로, 사람에게 닿는 id(scale_team·team·slot)도 다시 매긴다(예정분은 완료분 뒤 번호를 받아 함께 읽힌다). `team` 키가 없던 객체는 없는 채로 둔다. 원래 로그인이 하나라도 남으면 쓰기를 거부한다. `intra.LoadFixture`는 HTTP 클라이언트와 같은 디코더로 읽으므로 "픽스처가 읽히면 서버도 읽는다"; `Fixture`는 42처럼 완료 여부로 목록을 가른다(`UpcomingScaleTeams` = 미완료, `ScaleTeams` = 완료). 골든 테스트가 완료 42건·15 corrector·27 corrected·30분 33건·60분 9건에 더해 예정 2건(2026-10-08 캡처: corrector, 15분·30분, team 없음·correcteds 숨김)을 박아 두어 42가 응답 모양을 바꾸면 테스트가 먼저 안다.

## 7. 스케줄러

`syncer.Scheduler`는 워커 고루틴 2개(레이트 리미터가 진짜 병목이라 더 늘릴 이유가 없다)를 띄운다. 워커 하나의 루프: `Budget() <= 여유 20`이면 한 틱(10초 + 지터) 대기 → `ClaimDueSyncs(1명, lease 120s)` → 비었으면 한 틱 대기 → 있으면 `Engine.Sync` 후 **곧바로** 다음 클레임. 한 번에 한 명씩 집기 때문에 "묶음으로 리스해 놓고 죽는" 경우가 없고, 예산 계산도 단순하다. 사용자 한 명의 동기화는 보통 2회 호출 ≈ 1초다.

공정성: `ORDER BY next_sync_at`이라 늦은 사용자가 먼저고, `SKIP LOCKED`라 두 워커가 같은 사용자를 집지 않는다. 예산이 부족하면 클레임을 멈출 뿐 순서는 유지되므로 굶는 사용자가 없다. 리스 만료(120초)는 프로세스가 죽은 경우를 위한 것이다. 정상 종료: 컨텍스트가 취소되면 새 클레임은 멈추지만 진행 중인 동기화는 `context.WithoutCancel`로 끝까지 돈다(HTTP 타임아웃이 상한) — 미러가 반쯤 쓰인 채 남지 않게. `Run`이 워커들을 기다리고, `serve`는 그것을 최대 30초 기다린다.

시작 직후 폭주 방지: 재시작하면 모든 사용자의 `next_sync_at`이 과거라 한꺼번에 due가 된다. 워커 둘이 한 명씩 집어 리미터가 허락하는 속도(초당 2회 = 사용자당 약 1초)로 흘려보내므로 따로 상한을 둘 필요가 없다.

## 8. 설정과 비밀

전부 환경변수. `config.Load()`가 시작 시 전부 읽고 검증하며, 하나라도 틀리면 프로세스가 뜨지 않는다.

| 변수 | 용도 |
|---|---|
| `ROLE` | `all`(기본) / `api` / `worker` |
| `LISTEN_ADDR` | 기본 `:8080` |
| `DATABASE_URL` | pgx 연결 문자열 |
| `PUBLIC_BASE_URL` | 콜백·피드 URL의 기준 (`https://api.example.com`) |
| `APP_RETURN_URL` | 로그인 후 앱으로 돌아가는 링크 (universal/app link) |
| `INTRA_CLIENT_ID`, `INTRA_CLIENT_SECRET` | 42 앱 |
| `INTRA_BASE_URL` | 42 API 오리진(기본 `https://api.intra.42.fr`). `tools/fake-intra`로 오프라인 개발할 때만 `http://localhost:8484` |
| `STATE_HMAC_KEY` | OAuth state 서명 키(32바이트 base64) |
| `TOKEN_ENC_KEYS` | `1:<base64 32B>,2:<base64 32B>` — 가장 큰 버전이 현재 키. `intra_tokens.key_version`으로 복호화 키를 고른다. 회전: 새 버전 추가 → 배포 → 백그라운드로 재암호화 → 옛 키 제거 |
| `SESSION_TTL` | 기본 `4320h`(180일) |
| `APNS_KEY_P8`(파일 경로 또는 base64), `APNS_KEY_ID`, `APNS_TEAM_ID`, `APNS_BUNDLE_ID` | iOS 푸시 |
| `FCM_SERVICE_ACCOUNT_JSON`(파일 경로 또는 base64) | Android 푸시 |
| `SYNC_TICK`, `SYNC_LEASE`, `SYNC_CONCURRENCY`, `SYNC_SLOT_HORIZON_DAYS` | 워커 튜닝(기본 10s / 120s / 2 / 30) |
| `TRUST_PROXY` | `true`면 `X-Forwarded-For`를 믿는다(리버스 프록시 뒤에서만) |
| `DEMO_ENABLED`, `DEMO_CODE` | 심사용 데모 |
| `LOGTIME_ENABLED` | 기본 `false`. `true`면 전원에게 동기화 E가 붙고(5.2절 2-E) `GET /me/logtime`이 미러를 돌려준다. `false`여도 데모 계정과 `LOGTIME_PILOT_LOGINS`의 사용자는 켜져 있고, 나머지는 API가 `enabled: false`에 빈 달. 전체 켜기는 처리방침 시행일(2026-10-22) 이후 iOS 1.1 출시에 맞춘다 |
| `LOGTIME_PILOT_LOGINS` | 쉼표로 구분한 42 로그인(대소문자 무관). 스위치와 무관하게 E가 돌고 `enabled: true`. 시행일 전에 운영자 본인 계정으로만 실데이터를 받아 인트라 달력과 대조하는 용도 |
| `LOGTIME_BASELINES` | 캠퍼스별 월 기준치(접속 시간), 시간 단위 오름차순: `<campus_id>:<h>/<h>[,...]`. 경산은 `69:40/80`(월 지원 기준 40h·80h). 와일드카드는 없다: 다른 캠퍼스의 기준은 다르므로 목록에 없는 캠퍼스의 `baseline_hours`는 빈 배열. 데모 계정의 합성 캠퍼스 `-1`에 `-1:40/80`을 더하면 데모에도 보인다. 캠퍼스를 코드에 박지 않는다 |
| `LOGTIME_DAILY_CAP_HOURS` | 캠퍼스별 하루 상한(접속 시간), 시간 단위 정수 1~24: `<campus_id>:<h>[,...]`. 경산은 `69:12`(지원금 산정 때 하루 최대 12시간까지만 인정). 기준치와 같은 규칙: 와일드카드 없음, 목록에 없는 캠퍼스는 상한 없음(`daily_cap_hours: null`), 데모의 합성 캠퍼스는 `-1:12`, 사용자 설정은 없다. 저장된 `logtime_days.seconds`는 자르지 않고 `GET /me/logtime`이 읽을 때만 `counted_seconds`로 적용한다(data-model §3.2) |
| `EXAMS_ENABLED` | 기본 `false`. `true`면 전원에게 동기화 F가 붙고(5.2절 2-F) `GET /me/exams`가 미러를 돌려준다. `false`여도 데모 계정(시드된 시험)과 `EXAMS_PILOT_LOGINS`의 사용자는 켜져 있고, 나머지는 API가 `enabled: false`에 빈 목록. 전체 켜기는 처리방침 시행일(2026-10-22) 이후, iOS 1.1 출시에 맞춘다. 42가 앱 토큰의 시험 읽기를 막으면 동기화는 경고만 남기고 정상이다 |
| `EXAMS_PILOT_LOGINS` | 쉼표로 구분한 42 로그인(대소문자 무관). 스위치와 무관하게 F가 돌고 `enabled: true`. 시행일 전에 운영자 본인 계정으로만 인트라의 시험 페이지와 대조하는 용도 |
| `DEMO_EXAM_NOTICES` | 기본 `false`. 데모 계정에 시험 알림 종류 셋을 계획할지. `false`면 데모는 시드된 시험과 `GET /me/exams`만 받고 `exam_%` 행은 만들지 않는다: 기기 규칙은 행을 만드는 시점에 1.0 기기가 등록돼 있어야 막는데 심사관은 그 뒤에 들어오고, 행 하나로 1.0 이력 화면이 다음 재시드까지(최대 하루) 깨진다. `true`면 데모도 기기 규칙을 따른다. 1.0이 심사에서 완전히 빠진 뒤에 켠다(deploy.md §12) |
| `LOG_LEVEL`, `LOG_FORMAT` | slog (`info`, `json`) |

암호화: AES-256-GCM, 행마다 12바이트 랜덤 nonce를 암호문 앞에 붙이고, AAD로 `user_id`를 넣어 다른 사용자 행에 잘라 붙여도 복호화되지 않게 한다.

## 9. 보안 체크리스트

- 세션·로그인 코드·피드 토큰은 DB에 해시만. 42 토큰은 암호화. 로그에는 어느 것도 찍지 않는다(`slog` 핸들러에서 키 이름으로 마스킹).
- `state`는 HMAC + 10분 만료; 로그인 코드는 60초·일회용; `POST /auth/exchange`, `/auth/demo`는 IP당 분당 10회로 제한(chi 미들웨어, 메모리).
- 네이티브 앱만 쓰므로 CORS 없음. 요청 본문 1 MB 제한. JSON 디코더 `DisallowUnknownFields`는 쓰지 않는다(클라이언트가 앞서 나갈 수 있게).
- 모든 `/me/*` 조회는 `WHERE user_id = $1`이 쿼리에 박혀 있다(sqlc 쿼리 검토 항목). 소유권 검사가 핸들러 논리에 의존하지 않는다.
- TLS는 프록시/플랫폼이. 서버는 `X-Forwarded-For`를 믿되 프록시 뒤에서만(설정 `TRUST_PROXY=true`).
- DB 계정은 앱 스키마에만 권한. `btree_gist` 확장 생성은 마이그레이션 계정이 한 번.
- 의존성은 `go.sum` 고정, `govulncheck`를 CI에.

## 10. 관측성과 운영

- 로그: `slog` JSON. 요청 로그(경로, 상태, 소요, user_id), 동기화 요약 한 줄(`user_id, calls, evals, slots, events, notifications_enqueued, duration, next_in`), 전송 결과 한 줄(`notification_id, kind, devices, ok, failed`).
- 지표: `expvar`로 시작(`sync_total`, `intra_calls_total`, `intra_429_total`, `notifications_sent_total`, `notifications_failed_total`, `budget_remaining`). Prometheus는 필요해지면.
- `/healthz`는 DB `SELECT 1`. 워커 생존은 `sync_states`에서 `min(next_sync_at)`이 10분 이상 과거면 경보(외부 크론이 SQL 한 줄로 확인). 반복 실패는 따로 잡는다(2026-10-17): 일시정지가 아닌 계정의 `last_success_at`(없으면 `users.created_at`)이 3시간 이전이면 경보. 실패한 동기화는 백오프(최대 1시간)로 재예약되므로 `next_sync_at` 규칙에는 걸리지 않기 때문이다. 만료된 42 클라이언트 시크릿의 `invalid_client`는 영구 오류로 분류돼(일시정지가 아니다) 이 규칙에 걸린다.
- 배포 절차: `migrate up` → `serve` 재시작(`deploy/docker-compose.yml`의 `migrate` 서비스가 `app`보다 먼저 돌고 끝나야 `app`이 뜬다; `docker compose pull && up -d`가 전부). 마이그레이션은 앞으로만 호환되게(컬럼 추가는 nullable로, 삭제는 두 배포에 나눠서) — 그래야 `IMAGE=…:sha-<이전>`으로 롤백이 된다.
- 백업: `deploy/backup.sh`(사이드카) `pg_dump -Fc` 일 1회, 14개 보존, `latest.dump` 링크; 주 1회 `deploy/fetch-backup.sh`로 맥에 사본. 복구는 `pg_restore`(새 DB 검증 / `--clean --if-exists`로 덮어쓰기) — 2026-09-15 로컬에서 연습(`docs/deploy.md` §6).
- 경보: `deploy/check-sync.sh`(cron 10분): `/healthz` 200, 컨테이너 healthy, `sync_states`에 10분 이상 밀린 행 없음, 3시간 넘게 성공 없이 실패만 거듭하는 행 없음.
- 정리 작업(`internal/cleanup`, 워커 고루틴, 시작 1분 뒤 첫 실행 후 24시간마다, 결과는 `msg=cleanup` 한 줄): `slots`는 `deleted_at` 또는 `end_at`이 90일 지난 청크, `notifications`는 180일 지난 것(전송 기록 캐스케이드), `login_codes` 만료 후 1일, `sessions` 만료·폐기 후 30일, `calendar_feeds` 폐기 후 90일, 그리고 **앱 사용자가 아무도 뒤에 없는 공유 미러 줄**(2026-10-11, 개인정보 처리방침 4항): 참여자가 전부 탈퇴 계정·동료뿐이고 어느 사용자의 예약 청크도 알림도 가리키지 않는 `evaluations`(참여자 줄은 캐스케이드), 그다음 계정도 아니고 남은 평가의 참여자도 아닌 `intra_users`. 두 삭제는 동기화가 마지막으로 만진 지(`last_seen_at`·`synced_at`) 1시간이 지난 줄만 건드린다 — 동기화는 평가·프로필을 먼저 업서트하고 참여자를 넣으므로, 그 행 잠금을 기다린 뒤 다시 평가하는 조건이 그 새 시각을 보고 물러난다. 순서는 슬롯·알림 → 평가 → 프로필. 보존 기간은 `db/queries/cleanup.sql`(·`auth.sql`)에 상수로 있다. 문장마다 독립 실행이라 하나가 실패해도 나머지는 돌고, 삭제는 멱등이라 배포 겹침으로 둘이 돌아도 무해하다.

## 11. 테스트 전략

층을 나누고, 각 층은 아래 층을 실제로 쓴다.

| 층 | 대상 | 방식 |
|---|---|---|
| 순수 단위 | `schedule`(펼치기·병합·충돌), `ics`(이스케이프·75옥텟 접기·UID·STATUS·종일 날짜·결정성), `notify.Plan`(역할별 문구, 토글, 리드·지평선, 충돌, 다이제스트, 방해금지, 결정성), `i18n`(카탈로그 완전성·자리표시자 일치, 상대 날짜·기간), `syncer.NextInterval`·`Backoff`, `syncer.perDay`·`logtimeRange`·`reduceLogtime`(자정·월 경계·접속 중 세션·서반구 캠퍼스), `intra` 디코딩(세션 포함), `auth` state/암호화, `config`의 기준치 파싱 | 테이블 테스트. `intra`는 프로브 픽스처를 골든으로 |
| DB 통합 | `dbgen` 쿼리, 제약조건, `auth` 흐름, `syncer.Scheduler`(한 번씩만 집는지, 리스가 남지 않는지, 예산 여유에서 멈추는지), `notify.Hook`(실제 시간표 펼치기로 충돌, 취소→되살림), `notify.Dispatcher`(기기별 기록·무효화·재시도 간격·최종 실패·어댑터 없음), `api`의 기기·설정·이력·피드 핸들러, `demo.Seed`(상대 시각·재실행·실사용자 행 무해), `cleanup.Once`(보존선 양쪽 행) | 실제 PostgreSQL(`TEST_DATABASE_URL`). `testdb.New(t)`가 테스트마다 전용 DB를 만들어 마이그레이션하고 끝나면 지우므로 패키지들이 병렬로 돌아도 서로 안 밟는다. `db/model_test.sql`은 여기에 흡수 |
| 엔진 시나리오 | `syncer.Engine` | `intra.Fixture`를 감싼 가짜 `Intra`(토큰 검사, 각본대로 refresh)와 기록용 `Notifier`로 DB 상태·이벤트를 검사: 첫 동기화 미러(골든 개수), 팀이 숨겨진 예정 평가(corrector 한 줄, 청크 연결, 이벤트 없음 → 다음 동기화의 신규 이벤트), 캡처된 예정 객체 통과, 완료 목록(B)이 조건에 맞을 때만 호출되고 완료 객체가 team·project·결과를 채우며 예정 객체가 다시 와도 지우지 않음, 상한 밖(45일 뒤) 평가의 취소, 신규·재예약·취소·재예약 이벤트, 선제 refresh·401 refresh·refresh 일시 실패·`invalid_grant` 일시정지, 백오프 표와 회복, 잘린 목록에서 사라짐 처리 생략, 알림기 실패 시 롤백, 모르는 프로젝트 NULL, 로그타임 E(켜졌을 때만 호출, 캠퍼스 학습, 자정을 넘긴 세션·접속 중 세션의 날짜별 합계, 1시간·15분 간격, 세션이 사라진 날의 줄 삭제, `/v2/me`·locations 실패·잘림이 동기화를 막지 않음, 토큰 사망은 일시정지). 실제 HTTP 경로는 `tools/fake-intra` + 빌드된 바이너리로 손으로 한 번 돌린다(로그인 → 동기화 → 행 확인; `LOGTIME_ENABLED=true`면 `locations`까지) |
| 계약 | `api` | 생성된 Go 클라이언트로 `httptest` 서버를 두드린다. 스펙과 구현이 어긋나면 컴파일이 안 된다 |
| 제공자 어댑터 | `notify/apns`, `notify/fcm` | `httptest` 가짜 게이트웨이(APNs는 HTTP/2 + 공개키로 JWT 서명 검증, FCM은 토큰 엔드포인트 + 전송 엔드포인트)로 헤더·페이로드·에러 분류·토큰 캐시/갱신을 검사. 실물 전송은 앱이 붙을 때 한 번 |
| 가혹 테스트 | 동기화·알림 불변식 | 무작위 응답 시퀀스 생성기(예약·취소·이동·슬롯 열기/닫기·API 실패를 뒤섞음)를 수천 회 돌리며 불변식 검사 |

가혹 테스트의 불변식: `dedupe_key`는 유일하다(DB가 보장하지만 계획기가 같은 키를 다른 내용으로 내지 않는지), 취소된 평가에 `pending` 리마인더가 없다, 리마인더의 `scheduled_for < begin_at`, 창은 서로 겹치지 않는다, 평가마다 corrector 참여자는 최대 1, 어떤 실패 시퀀스 뒤에도 마지막 성공 동기화의 관찰 집합과 DB가 일치한다. 밤새 돌려 리포트를 남기는 식으로 쓰면 된다 — 실패 시퀀스는 시드로 재현된다.

CI: `go vet`, `go test ./...`(DB 서비스 포함), `sqlc vet`, `redocly lint api/openapi.yaml`, `goose up → down → up`, `oapi-codegen`·`sqlc generate` 결과가 커밋과 같은지(`git diff --exit-code`).

## 12. 결정 요약

| 결정 | 대안 | 이유 |
|---|---|---|
| 사용자 요청 경로에서 42 호출 금지 | 화면 열 때 직접 조회 | 예산이 앱당 1,200/h. 미러가 있으니 요청은 DB만 본다. |
| 한 바이너리, `ROLE`로 역할 | 처음부터 서비스 분리 | 배포 형태 미정. 분리는 환경변수 한 줄. |
| 워커는 정확히 하나 | 다중 워커 + 분산 리미터 | 지금 규모에 불필요. 필요해지면 마이그레이션 하나. |
| `state`는 HMAC, 저장 안 함 | `oauth_states` 테이블 | 테이블·정리 작업이 준다. |
| 일회용 로그인 코드 | 딥링크에 세션 직접 | 커스텀 스킴 가로채기 방지. |
| 계획(순수)과 전송(부수효과) 분리 | 동기화 중 바로 푸시 | 계획은 테이블 테스트, 전송은 재시도 가능. |
| at-least-once 전송 + collapse-id | exactly-once 시도 | 푸시는 중복이 손실보다 낫고, collapse-id가 화면 중복을 접는다. |
| 아젠다 캐시 없음 | Redis/메모리 캐시 | 사용자당 수십 행. 측정 후에 넣어도 늦지 않다. |
| 서버 문구는 메시지 카탈로그 + 자체 매처 | 언어별 Go 함수, `x/text` | 4개 언어 × 35키는 map 리터럴이 가장 짧고, 테스트가 네 언어의 완전성을 지킨다. |
| ICS는 손으로 쓴다 | `golang-ical` | VCALENDAR 하나에 VEVENT 속성 열 개와 규칙 셋(CRLF, 75옥텟 접기, 이스케이프)뿐이라 200줄이면 되고, 바이트 단위로 테스트된다. |
| 데모 데이터는 실행 시점 상대 + 재실행 가능 | 고정 날짜, 1회성 | 심사 때 "다가오는 평가"가 항상 보여야 하고, 다시 돌리면 오늘 기준으로 돌아온다. |
| APNs·FCM 어댑터를 표준 라이브러리로 | `sideshow/apns2`, `firebase-admin-go` | 필요한 건 JWT 서명과 HTTP 요청 하나. 벤더 의존성 수십 개를 피하고, 가짜 게이트웨이로 끝까지 테스트한다. |
| 취소된 알림 행은 같은 키로 되살린다 | 새 키 발급 | 사라졌다 돌아온 평가의 리마인더가 조용히 없어지는 것이 최악의 실패다. |
| 예정 평가는 `me/scale_teams`, 완료 평가는 **조건부** `users/:id/scale_teams` | `users/:id` 한 번으로 둘 다 | 42가 둘을 완료 여부로 가른다(2026-10-08 프로브: `users/:id`는 범위가 덮어도 완료분만). 예정분만 보면 사용자당 2회 호출이 그대로이고, 방금 시작한 평가의 결과를 기다리는 동안만 3회다. |
| 숨겨진 팀은 API에서 `team.id = 0` + `name null` | 스펙의 `team`을 nullable로 | 이미 깔린 앱(스펙 0.1.0)이 `team.id`를 필수 정수로 디코딩한다. `api/openapi.yaml`에 "0 = 아직 숨김"을 적어 두었고, **다음 스펙 범프 때 `team`을 nullable로 바꾼다**(Kotlin 클라이언트를 만들기 전, handover §6-9의 시각 형식과 함께). |
| 로그타임은 세션이 아니라 **날짜별 합계만** 저장 | 세션(자리·시작·종료) 미러 | 홈 탭은 합계만 쓰고, 계획서와 개인정보 처리방침이 "자리·출입 기록을 모으지 않는다"고 약속한다. 디코더가 `host`를 읽지 않으므로 코드 어디에도 자리가 없다. 지난달 합계가 그 달 말 상태로 굳는 것은 감수한다(2026-10-13). |
| 로그타임의 날짜 경계는 `campuses.time_zone` | `users.timezone` | 인트라의 로그타임 달력과 날짜가 맞아야 하는데 `users.timezone`은 사용자가 바꿀 수 있다. 표가 생기기 전 계정은 동기화가 `/v2/me`를 한 번 더 불러 채운다(호출 1회, 평생 한 번). |
| 로그타임 읽기는 시간당 1회, 앱이 청하면 15분 | 매 동기화마다 / 하루 1회 | 홈 탭은 "오늘 몇 시간"이 분 단위로 틀려도 되지만 앱을 연 직후는 신선해야 한다. 예산 식(data-model §5)에서 60분 간격 사용자의 비용이 2 → 3 호출/h로 늘 뿐이다. |
| 로그타임은 **계정 단위**로 켠다: 데모 항상, `LOGTIME_PILOT_LOGINS`, 전원은 `LOGTIME_ENABLED`; 꺼진 계정은 `enabled: false` | 서버 전체 스위치 하나 / 꺼지면 404 | 처리방침 시행일(2026-10-22) 전에 운영자 계정만 실데이터를 받아 인트라 달력과 대조하고, 데모는 시드라 처리방침과 무관하게 시연·심사에 쓴다. 읽을 때마다 이달 전체를 다시 계산하므로 미리 모아 둘 이득이 없어 전체 켜기는 iOS 1.1 출시에 맞춘다. 404는 앱에서 "서버 고장"과 구분이 안 된다. |
| 캠퍼스 기준치에 기본값(`*`)을 두지 않는다 | 모든 캠퍼스에 40/80 | 40·80은 경산의 월 지원 기준이라 다른 캠퍼스에 보이면 틀린 값이다. 목록에 없으면 빈 배열이고, 데모는 합성 캠퍼스 `-1`에 항목을 준다(2026-10-13). |
| 하루 상한은 저장이 아니라 **읽을 때** 적용(`LOGTIME_DAILY_CAP_HOURS`, 캠퍼스별 설정) | 동기화가 자르고 저장 / 사용자 설정 | 인트라의 로그타임 달력은 원값(10/9의 12.90h)을 보여 주므로 미러도 원값이어야 대조가 된다. 하루 12시간은 경산의 지원금 규칙이라 사용자가 고를 것이 아니고 캠퍼스마다 다르며, 바뀌어도 다시 쓸 줄이 없다. API가 `seconds`와 `counted_seconds`를 둘 다 주면 앱이 "12.9h 접속, 12h 인정"을 보여 줄 수 있다(2026-10-14). |
| 시험은 **앱 토큰**(client_credentials)으로, **본인 42 id로만** 읽는다 | 학생 토큰 / 캠퍼스 목록 `/v2/campus/:id/exams`에서 걸러내기 | 학생 토큰으로는 시험이 403이고 이벤트 목록에도 안 나온다(data-model §9-14). 앱 토큰은 남의 시험도 읽히는 권한이라 사용 범위를 시험 목록 하나, 동기화 중인 사용자의 id 하나로 못 박고 코드 주석과 이 문서에 적는다. 캠퍼스 목록은 누가 신청했는지 말해 주지 않는다(2026-10-14). |
| 시험 읽기는 **6시간에 1회**(앱이 청하면 15분), 실패(403 포함)는 동기화 실패가 아님 | 매 동기화 / 로그타임처럼 1시간 | 신청은 며칠 전에 하고 알림은 미러에서 계획되므로 신선도가 급하지 않다. 42가 앱 토큰의 권한을 언제든 바꿀 수 있으니 403이 반복돼도 A·B·C는 정상이어야 한다(D·E와 같은 원칙). |
| 시험은 `GET /me/agenda`가 아니라 **`GET /me/exams`**로 | `AgendaItem`에 `exam` 종류 추가 | 이미 심사에 낸 iOS 1.0이 `AgendaItem`을 닫힌 discriminator로 디코딩한다. 모르는 종류 하나가 아젠다 전체를 깨뜨리므로 새 엔드포인트로 내고, 꺼진 계정은 `enabled: false`. 아젠다 합류는 1.0이 사라진 뒤 스펙 범프 때. |
| 시험 알림 종류 셋(`exam_reminder`·`exam_conflict`·`exam_slot_open`)은 **최근 기기가 전부 앱 1.1.0 이상인 계정에만** | 기존 종류 재사용 / 모든 계정 / 1.1 기기가 하나라도 있는 계정 | iOS 1.0의 생성 클라이언트는 `kind`를 닫힌 열거형으로 디코딩해 모르는 종류가 이력에 섞이면 그 페이지가 통째로 실패한다(푸시는 Week 탭으로 떨어져 무해). 기존 종류를 재사용하면 1.1이 시험을 구분할 수 없다. 최근 기기(`invalidated_at`이 없고 `last_seen_at`이 14일 안)가 하나 이상 있고 전부 1.1.0 이상일 때만 계획한다. 1.1 기기가 하나라도 있으면 계획하던 처음 규칙은, 1.0 심사관들과 함께 쓰는 데모 계정에서 1.1 빌드를 시험하는 순간 다음 재시드부터 심사관의 이력 화면을 깨뜨렸을 것이다(행은 상태와 무관하게 이력에 남는다). 운영자 계정도 1.0 TestFlight와 1.1 빌드를 같이 쓴다. 대가는 오래된 1.0 기기가 남은 계정이 최대 14일 동안 시험 알림을 못 받는 것이고, 이력이 깨지는 것보다 낫다(2026-10-14). |
| 데모 계정은 `DEMO_EXAM_NOTICES`(기본 꺼짐)가 켜져 있을 때만 시험 알림 종류 셋을 계획 | 기기 규칙만 | 기기 규칙은 행을 만드는 시점에 1.0 기기가 이미 등록돼 있어야 막는다. 심사관은 나중에 들어온다: 1.1 기기만 있을 때 재시드가 행을 만들고 그 뒤 1.0 심사관이 로그인하면 다음 재시드까지(최대 하루) 그 심사관의 이력이 깨지고, 1.0 심사는 본선 기간과 겹친다. 시드된 시험 신청과 `GET /me/exams`는 그대로 두고 행만 막는다(`notify.WithDemoExamNotices`, 훅이 `users.is_demo`로 판정). 1.0이 심사에서 완전히 빠진 뒤 켠다(2026-10-14). |

## 13. 다음 단계 (구현 순서)

1. **프로브 실행** → 9절 항목에 따라 `intra` 타입과 `duration` 정규화, 호출 횟수 확정. 픽스처 확보. — 완료. 3차 실행(2026-10-08, 예정 평가 2건)으로 **예정 평가의 출처가 `me/scale_teams`뿐**이고 corrector 쪽 객체에 `team`이 없다는 것을 확인해 5.2절의 호출 순서를 A·B·C로 고쳤다(데이터 모델 9절). 남은 것은 피평가자 쪽 corrector 가시성과 예약 이동.
2. 골격: `go.mod` 의존성, `config`, `store`, `migrate` 커맨드, `/healthz`, 로깅·복구 미들웨어. 여기서 CI를 먼저 붙인다. — 완료.
3. `intra` 클라이언트(리미터·페이지네이션·디코딩·픽스처 소스). — 완료(6절).
4. `auth`: 로그인 흐름 끝까지(실기기 없이도 `curl`로 세션까지 받을 수 있게). — 완료(5.1절). 실제 42 앱으로 브라우저 왕복 확인.
5. `syncer` 엔진 + 스케줄러, 시나리오 테스트, `tools/fake-intra`. — 완료(5.2절, 7절), 실제 계정으로 확인(handover §3). 2026-10-08: 예정 평가가 미러에 한 줄도 안 들어오던 문제를 `me/scale_teams`(A) + 조건부 `users/:id`(B)로 고쳤다 — 배포 뒤 확인은 handover §6-12. 2026-10-09: 팀 없는 예정 평가의 과제를 scale → 과제 수확(D)으로 채우고, D의 실패가 동기화를 막지 않게(경고만, 하루 한 번 재시도, 느슨한 수확 디코더) 고쳤다 — handover §6-13.
6. `notify.Plan` → `Hook` → `Dispatcher` + APNs·FCM 어댑터, 기기·설정·알림 이력 API. — 완료(5.3절, 5.4절). 남은 것: iOS 앱이 생기면 `.p8` 키로 실물 전송 한 번(`APNS_*` 설정 → `PUT /me/devices` → 슬롯 하나 열고 30분 전 리마인더 확인).
7. `schedule` + 아젠다·평가·슬롯 창·동기화 상태·시간표·일정 API. — 완료(5.5절). 이 시점에 iOS 앱이 붙을 수 있다(`docs/handover.md` 7절에 앱 쪽 순서).
8. `ics`, 데모 시드, 정리 작업. — 완료(5.6절, 5.7절, 10절). 남은 것: 실제 캘린더 앱(iOS 캘린더·Google Calendar)에 피드 URL을 구독해 한 번 확인.
9. 배포 형태 결정 → Compose 파일 또는 PaaS 설정, 백업. — 결정·파일·런북 완료(3절, 10절, `deploy/`, `docs/deploy.md`): Dockerfile, CI 이미지 잡(GHCR, amd64+arm64), compose(5 서비스), 백업·복구(연습 완료)·경보 스크립트. **남은 것은 실행**: VM·도메인 준비 → 첫 배포 → 42 앱 redirect URI → 실제 로그인 왕복(`docs/handover.md` 7절).
10. **로그타임 미러 + `GET /me/logtime`**(v1.1 순서 ④의 서버 쪽, roadmap §2). 완료(2026-10-13, 브랜치 `logtime-mirror`, 마이그레이션 00009; 5.2절 2-E, 5.5절, 8절). 남은 것: 머지·재배포 뒤 운영자 계정만 `LOGTIME_PILOT_LOGINS`로 먼저 켜 인트라 프로필의 로그타임 달력과 대조하고(deploy.md §11), 전체(`LOGTIME_ENABLED=true`)는 처리방침 시행일 2026-10-22 이후 iOS 1.1 출시에 맞춰 켜기, 2026-10-14 클러스터에서 프로브 재실행으로 접속 중 세션의 `end_at: null` 확인(handover §6-16), iOS 1.1 홈 탭.
11. **시험 미러 + `GET /me/exams` + 시험 알림**(roadmap §2 "42 이벤트·시험 미러링"의 시험 반쪽, 서버 쪽). 완료(2026-10-14, 브랜치 `exam-mirror`, 마이그레이션 00010; 4절 `AppSource`, 5.2절 2-F, 5.3절·5.4절의 시험 행, 5.5절, 6절 앱 토큰, 8절 `EXAMS_*`, 12절). 남은 것: 머지·재배포 뒤 운영자 계정만 `EXAMS_PILOT_LOGINS`로 먼저 켜 인트라의 시험 페이지와 대조(deploy.md §12, handover §7), 전체(`EXAMS_ENABLED=true`)는 처리방침 시행일 2026-10-22 이후 iOS 1.1 출시에 맞춰, iOS·Android 화면(시험 목록·알림 종류 셋·딥링크 `exam_id`)은 앱 쪽 작업, 구독 이벤트(data-model §9-13)는 아직.
