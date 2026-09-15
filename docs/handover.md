# 인수인계 — slot-reminder-server

작성일: 2026-09-15 · 대상: 이 저장소를 이어서 작업할 사람(또는 Claude Code 세션). 설계 자체는 `docs/architecture.md`·`docs/data-model.md`에 있고, 이 문서는 **지금 어디까지 왔고 무엇이 검증됐고 무엇이 남았는지**만 적는다. 작업 규칙은 `CLAUDE.md`.

## 1. 한 줄 요약

42 인트라의 평가(scale_team)와 슬롯을 사용자별로 미러링하고, 개인 시간표·일정과 합쳐 아젠다로 보여 주며, 리마인더를 푸시로 보내는 Go 서버. 앱(iOS/Android)은 아직 없고, 서버는 앱이 붙을 수 있는 상태다.

## 2. 상태 (architecture.md §13 기준)

| 단계 | 내용 | 상태 |
|---|---|---|
| 1 | 42 API 프로브 → 가정 확인, 익명화 픽스처 | 완료. 미확인 2건은 §6 |
| 2 | 골격: config, store, migrate, /healthz, CI | 완료 |
| 3 | `internal/intra` 42 클라이언트(리미터·페이지네이션·에러 분류·픽스처) | 완료 |
| 4 | `internal/auth` 로그인·세션·계정, `/auth/*`·`/me` | 완료. **실제 42 앱으로 브라우저 로그인 왕복 확인** |
| 5 | `internal/syncer` 동기화 엔진·스케줄러, `tools/fake-intra` | 완료. **실제 계정으로 동기화 확인**(refresh 경로 포함, 슬롯 16청크 미러) |
| 6 | `internal/notify` 계획·훅·디스패처, `notify/apns`·`notify/fcm`, 기기·설정·알림 이력 API | 완료. 실물 푸시는 앱·키가 생기면(§6) |
| 7 | `internal/schedule` + 아젠다·평가·슬롯 창·동기화 상태·시간표·일정 API | 완료 |
| 8 | `ics` 피드(4개 엔드포인트, 지금 501), `seed-demo`(지금 "not implemented" 에러), 정리 작업(오래된 슬롯·알림·코드·세션 삭제) | **다음** |
| 9 | 배포 형태 결정(Compose 또는 PaaS), 백업 | 미정 |

API 35개 중 31개가 구현됐다. 남은 4개는 `internal/api/unimplemented.go`에 있는 피드 엔드포인트다.

## 3. 무엇이 어떻게 검증됐나

- **자동 테스트**(`make test-db`, CI에서도 돈다): 순수 단위(계획기·병합·간격·백오프·i18n·디코딩·암호화), DB 통합(테스트마다 전용 DB: auth 흐름, 동기화 시나리오 10여 개, 알림 훅·디스패처, API 핸들러 전부), 어댑터(가짜 APNs는 HTTP/2 + JWT 서명 검증, 가짜 FCM은 토큰 교환 + 전송).
- **손으로**: `tools/fake-intra`로 로그인 → 기기 등록 → 동기화 → 알림 16행 계획 → 아젠다(충돌 포함) → 이력 API. 실제 42로는 로그인 왕복과 첫 동기화(사용자 212606).
- **아직 안 한 것**: 실제 APNs/FCM 전송(키 없음), 실제 42에서 평가 생성·취소·재조정 이벤트(예정된 평가가 생겨야 볼 수 있음), 부하.

## 4. 실행법

처음 한 번 (`README.md`와 같다):

```sh
cp .env.example .env    # 아래 5절의 값 채우기
make db-up              # Docker Desktop이 켜져 있어야 한다
set -a; source .env; set +a
make vendor && make build && ./bin/slotreminder migrate up
```

매번:

```sh
make db-up                         # 컨테이너가 내려가 있으면
set -a; source .env; set +a
make build && ./bin/slotreminder serve   # API + 워커(ROLE=all)
```

확인 루틴: `curl localhost:8080/healthz` → 브라우저로 `http://localhost:8080/v1/auth/login?platform=ios` → `slotreminder://auth?code=…`의 code를 `POST /v1/auth/exchange {"code":…}` → 응답의 `session_token`으로 `GET /v1/me`, `GET /v1/me/agenda?from=…&to=…`, `GET /v1/me/notifications`. 워커 로그의 `msg=sync` 줄이 동기화 결과다(토큰은 절대 안 찍힌다).

42 없이(오프라인, 데모 데이터): `go run ./tools/fake-intra` 띄우고 `INTRA_BASE_URL=http://localhost:8484`로 서버를 띄운다. 로그인은 자동 승인, 사용자는 `user01`(100001).

## 5. 비밀과 설정 — 누가 무엇을 준비하나

| 항목 | 어디서 | 상태 |
|---|---|---|
| `INTRA_CLIENT_ID`, `INTRA_CLIENT_SECRET` | 42 인트라 Settings → API, 앱 "42 Slot Reminder (dev)". redirect URI에 `http://localhost:8080/v1/auth/callback`이 등록돼 있다. **시크릿은 주기적으로 만료**된다 — 로그인이 `intra_denied`로 실패하면 먼저 의심 | 사용자 보유(`.env`) |
| `STATE_HMAC_KEY`, `TOKEN_ENC_KEYS` | `make gen-keys` | 사용자 보유. **`TOKEN_ENC_KEYS`를 바꾸면 저장된 42 토큰을 못 풀어 재로그인 필요**(회전은 새 버전을 추가하는 방식, §8) |
| `PUBLIC_BASE_URL`, `APP_RETURN_URL` | 지금은 `http://localhost:8080`, `slotreminder://auth`. 배포하면 실제 도메인과 universal link | 배포 때 결정 |
| `APNS_KEY_P8`, `APNS_KEY_ID`, `APNS_TEAM_ID`, `APNS_BUNDLE_ID` | Apple Developer → Keys(APNs 키 .p8), 앱 번들 id | **없음**(iOS 앱 만들 때) |
| `FCM_SERVICE_ACCOUNT_JSON` | Firebase 콘솔 → 서비스 계정 | **없음**(Android 앱 만들 때) |
| `DEMO_ENABLED`, `DEMO_CODE` | 심사용 | 시드 만들 때 |

`.env`와 `probe-out/`는 커밋 금지(둘 다 `.gitignore`). `probe-out/`에는 다른 학생들의 실제 데이터가 있다.

## 6. 열린 문제

1. **42 API 미확인 2건**(프로브 재실행 필요, 예정된 평가가 있을 때): 예정 평가에서 corrector가 미리 보이는지(`"invisible"` 처리는 돼 있음), 42가 예약을 "이동"시키는지 "취소+재예약"으로 표현하는지(둘 다 처리는 돼 있음, 확인만 남음). `tools/intra-probe/README.md`.
2. **실물 푸시 검증**: APNs는 sandbox 게이트웨이(`devices.push_env`)로 iOS 개발 빌드에서 먼저. 어댑터 테스트는 가짜 게이트웨이 기준이라 헤더·페이로드는 맞지만 애플 쪽 거절 사유 문자열은 실물로 한 번 봐야 한다.
3. **PUT `/me/settings`, PATCH 시간표·일정**은 필수 필드 검증을 핸들러가 직접 한다(생성된 디코더는 `required`를 강제하지 않음). 빠진 불리언은 false로 들어간다 — 앱은 항상 전체 객체를 보낼 것.
4. **CI 경고**: `actions/checkout@v4`·`setup-go@v5`가 Node 20 deprecation 경고를 낸다. `checkout@v5`, `setup-go@v6`로 올리면 된다(기능 영향 없음, 급하지 않음).
5. **동기화 예산**: 앱당 1,200/h. 사용자 1명당 시간당 2~24회 호출(간격 5/15/60분). 수백 명이면 "Official App" 한도 상향을 42에 신청해야 한다(architecture §1).
6. **git 이력**: 2026-09-15에 `git filter-repo --mailmap`으로 저자 메일을 바꾸고 force-push했다. 다른 클론이 있으면 다시 받아야 한다.

## 7. 다음 단계 체크리스트

### §13-8 — ics, 데모 시드, 정리

- [ ] `internal/ics`: `docs/architecture.md` §5.6. `schedule.Merge`와 같은 재료(지난 30일~앞 90일)로 VEVENT 렌더링, UID 규칙(`eval-<id>@host` 등), `STATUS:CANCELLED`, `Cache-Control: private, max-age=300`. 라이브러리 없이 직접 써도 작다(RFC 5545 줄 접기 75바이트, CRLF, 이스케이프).
- [ ] 피드 API 4개: `GET/POST /me/feeds`, `DELETE /me/feeds/{id}`, `GET /feeds/{token}.ics`(공개, 토큰 SHA-256 조회, `last_fetched_at`은 5분에 한 번). 쿼리는 `db/queries/`에 새 파일. `unimplemented.go`에서 stub 4개 제거.
- [ ] `seed-demo`(`cmd/slotreminder/main.go`의 stub): `intra_users(-1,'demo')`, `users(-1, is_demo)`, 시간표·일정·평가 몇 개(참여자는 합성 음수 id), **시각은 실행 시점 기준 상대**(내일 14:00 등), 멱등. `DEMO_ENABLED=true` + `DEMO_CODE`로 `POST /auth/demo`. 데모 사용자는 `intra_tokens`·`sync_states`가 없어 워커가 건드리지 않는다(이미 그렇게 처리됨: `GET /me/sync`는 404).
- [ ] 정리 작업(워커, 하루 1회): `slots` 90일 지난 `deleted_at`/과거 청크, `notifications` 180일, `login_codes`·`sessions` 만료분(쿼리 `DeleteExpiredLoginCodes`·`DeleteExpiredSessions`는 이미 있음). architecture §10.
- [ ] 문서: architecture §13 갱신, README 상태.

### §13-9 — 배포

- [ ] 형태 결정: 작은 VM + Docker Compose(`slotreminder` + `postgres:16` + Caddy) 또는 관리형 PostgreSQL이 붙는 PaaS. 코드는 같다(`ROLE`, 환경변수).
- [ ] `PUBLIC_BASE_URL`을 실제 도메인으로, 42 앱의 redirect URI 추가, `APP_RETURN_URL`을 universal link로.
- [ ] `pg_dump` 일 1회, 복구 연습 한 번. `/healthz`와 `sync_states`의 `min(next_sync_at)` 경보(architecture §10).

### 앱이 붙을 때

- [ ] `api/openapi.yaml`에서 Swift/Kotlin 클라이언트 생성.
- [ ] 로그인: in-app 브라우저로 `/v1/auth/login?platform=…` → `slotreminder://auth?code=` 수신 → `POST /v1/auth/exchange`.
- [ ] `PUT /v1/me/devices/{install_id}`(푸시 토큰, `push_env`, 권한 상태)를 로그인 뒤와 포그라운드마다.
- [ ] 앱 포그라운드에 `POST /v1/me/sync`(60초 안에 돌았으면 `requested:false`).
- [ ] 주간 뷰·위젯은 `GET /v1/me/agenda?from&to`(최대 62일) 하나로.

## 8. 작업 방식 (이어서 할 때)

1. `docs/architecture.md`의 해당 절을 먼저 읽고, 구현이 설계와 다르면 설계를 갱신한다.
2. 스키마·쿼리·스펙을 바꾸면 `make generate` 후 생성물을 함께 커밋한다. CI가 재생성해 비교한다.
3. 테스트는 세 층: 순수 함수 테이블 테스트, `internal/testdb`로 실제 DB, 외부 API는 `httptest` 가짜. `make test-db`가 초록이어야 푸시한다.
4. 커밋은 사용자가 한다. 메시지는 영어 한 줄, AI 트레일러 없이(`CLAUDE.md`).
5. 붙여넣은 로그·응답에 토큰·세션·다른 학생 로그인이 있으면 지우고 보내도록 안내한다.
