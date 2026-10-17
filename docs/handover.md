# 인수인계 — slot-reminder-server

작성일: 2026-09-15 · 대상: 이 저장소를 이어서 작업할 사람(또는 Claude Code 세션). 설계 자체는 `docs/architecture.md`·`docs/data-model.md`에 있고, 이 문서는 **지금 어디까지 왔고 무엇이 검증됐고 무엇이 남았는지**만 적는다. 작업 규칙은 `CLAUDE.md`.

## 1. 한 줄 요약

42 인트라의 평가(scale_team)와 슬롯을 사용자별로 미러링하고, 개인 시간표·일정과 합쳐 아젠다로 보여 주며, 리마인더를 푸시로 보내는 Go 서버. 앱(iOS/Android)은 아직 없고, 서버는 앱이 붙을 수 있는 상태다.

## 2. 상태 (architecture.md §13 기준)

| 단계 | 내용 | 상태 |
|---|---|---|
| 1 | 42 API 프로브 → 가정 확인, 익명화 픽스처 | 완료. 3차 실행(2026-10-08)으로 예정 평가의 출처·모양 확인(data-model §9). 미확인은 §6-1 |
| 2 | 골격: config, store, migrate, /healthz, CI | 완료 |
| 3 | `internal/intra` 42 클라이언트(리미터·페이지네이션·에러 분류·픽스처) | 완료 |
| 4 | `internal/auth` 로그인·세션·계정, `/auth/*`·`/me` | 완료. **실제 42 앱으로 브라우저 로그인 왕복 확인** |
| 5 | `internal/syncer` 동기화 엔진·스케줄러, `tools/fake-intra` | 완료. **실제 계정으로 동기화 확인**(refresh 경로 포함, 슬롯 16청크 미러). 2026-10-13: 로그타임 미러 단계 E + `GET /me/logtime`(`logtime-mirror`, 마이그레이션 9, 기본 꺼짐). 2026-10-14 파일럿으로 인트라 달력과 일치 확인(§7), 전체 켜기는 시행일 뒤(§6-16). 같은 날 하루 상한 `logtime-daily-cap`(마이그레이션 없음) **배포·확인 대기**(§6-17). 2026-10-14: 시험 미러 단계 F(`exam-mirror`, 마이그레이션 10, 앱 토큰으로 본인 신청만, 기본 꺼짐) + `GET /me/exams` **배포·파일럿 확인 대기**(§6-18). 2026-10-08: 예정 평가가 미러에 안 들어오던 문제 수정(`fix-upcoming-evals`, 마이그레이션 6) — **배포·확인 대기**(§6-12). 2026-10-09: 팀 없는 예정 평가의 과제를 scale→과제 수확으로 채움(`scale-projects`, 마이그레이션 7, PR #11 머지)과 그 이력 읽기 D의 실패가 동기화 전체를 막던 문제 수정(`fix-harvest-nonfatal`, 마이그레이션 8) — 둘 다 **배포·확인 대기**(§6-13) |
| 6 | `internal/notify` 계획·훅·디스패처, `notify/apns`·`notify/fcm`, 기기·설정·알림 이력 API | 완료. APNs 키는 운영에 설정됨(2026-10-09, `deploy.md` §9); 실물 푸시 확인은 앱이 생기면(§6-2), FCM 키는 Android 앱 때. 2026-10-11: 실기기에서 본 알림 문제 셋(계획 시점에 굳은 문구, 지운 슬롯의 리마인더, 슬롯 리마인더 문구)을 `fix-notify-render`로 고침 — **배포·확인 대기**(§6-14). 2026-10-14: 시험 알림 종류 셋(`exam_reminder`·`exam_conflict`·`exam_slot_open`, 최근 기기가 전부 앱 1.1.0 이상인 계정에만) **배포·확인 대기**(§6-18) |
| 7 | `internal/schedule` + 아젠다·평가·슬롯 창·동기화 상태·시간표·일정 API | 완료 |
| 8 | `internal/ics` + 피드 API 4개, `seed-demo`(`internal/demo`), 정리 작업(`internal/cleanup`, 워커 고루틴) | 완료. 실제 캘린더 앱 구독 확인은 배포 뒤. 2026-10-11 `release-prep`(App Store 제출용): 데모 `DELETE /me`는 재시드, 정리 작업에 고아 평가·프로필 삭제, `/privacy`·`/support` 임베드 서빙 — **배포·확인 대기**(§6-15) |
| 9 | 배포: Azure VM + Docker Compose(`deploy/`, `docs/deploy.md`), 이미지는 GHCR | **운영 중**(2026-09-15 첫 배포: `https://api.slotremind.com`, 이미지 `sha-985243d`, 인증서·워커·백업·경보 cron 확인). 남은 것은 §7의 로그인 왕복 확인과 맥 쪽 주간 백업 cron |

API 37개가 전부 구현됐다(`internal/api/unimplemented.go`는 없어졌다; 36번째는 2026-10-13의 `GET /me/logtime`, 37번째는 2026-10-14의 `GET /me/exams`).

## 3. 무엇이 어떻게 검증됐나

- **자동 테스트**(`make test-db`, CI에서도 돈다): 순수 단위(계획기·병합·간격·백오프·i18n·디코딩·암호화·ICS 렌더링), DB 통합(테스트마다 전용 DB: auth 흐름, 동기화 시나리오 10여 개, 알림 훅·디스패처, API 핸들러 전부 — 피드 포함 —, 데모 시드, 정리 작업), 어댑터(가짜 APNs는 HTTP/2 + JWT 서명 검증, 가짜 FCM은 토큰 교환 + 전송).
- **손으로**: `tools/fake-intra`로 로그인 → 기기 등록 → 동기화 → 알림 16행 계획 → 아젠다(충돌 포함) → 이력 API. 실제 42로는 로그인 왕복과 첫 동기화(사용자 212606). 2026-09-15: `seed-demo` → `POST /auth/demo` → `/me`·아젠다(16항목, 충돌 3건)·알림 19행 → 피드 생성 → 세션 없이 `.ics` 조회(114 VEVENT, 캐시 헤더) → 폐기 후 404까지 빌드된 바이너리로 확인.
- **배포 파일**(2026-09-15, 로컬 Docker로): 이미지 빌드(6 MB, nonroot) → `deploy/docker-compose.yml`을 로컬 이미지로 기동(postgres → migrate → app healthy → backup) → `backup.sh once` → 새 DB에 `pg_restore` → 앱 정지 후 `--clean --if-exists` 복원 → 앱 healthy. Caddyfile은 `caddy validate`, 워크플로는 actionlint.
- **운영 VM**(2026-09-15): `docker compose pull && up -d` → migrate 버전 5 → app healthy → Let's Encrypt 인증서(`api.slotremind.com`, 12월 만료·자동 갱신) → 밖에서 `/healthz` 200(HTTP/2, HTTP→HTTPS 308) → `/v1/auth/login`이 42로 302(콜백 URI 정확) → **실제 42 로그인 왕복과 첫 동기화**(슬롯 16청크 미러, 재로그인마다 즉시 재동기화) → `check-sync.sh` 통과 → 첫 `pg_dump`, 맥으로 복사. 컨테이너 메모리 합계 약 80 MB. 로그인 시도 중 한 번은 브라우저가 콜백을 끊어 `login: code exchange failed … context canceled`가 남았다 — 해로울 것 없는 정상 경로(사용자는 `?error=intra_unavailable`로 돌아가고 다시 시도).
- **아직 안 한 것**: 실제 APNs/FCM 전송(APNs 키는 2026-10-09 운영에 설정 — 앱 빌드가 생기면 확인; FCM 키는 없음), 실제 42에서 평가 생성·취소·재조정 이벤트(예정된 평가가 생겨야 볼 수 있음 — 2026-10-08에 2건이 생겼지만 당시 동기화가 예정분을 못 받았다, §6-12), 부하.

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

확인 루틴: `curl localhost:8080/healthz` → 브라우저로 `http://localhost:8080/v1/auth/login?platform=ios` → `slotreminder://auth?code=…`의 code를 `POST /v1/auth/exchange {"code":…}` → 응답의 `session_token`으로 `GET /v1/me`, `GET /v1/me/agenda?from=…&to=…`, `GET /v1/me/notifications`. 워커 로그의 `msg=sync` 줄이 동기화 결과다(토큰은 절대 안 찍힌다; 운영은 `LOG_FORMAT=json`이라 `"msg":"sync"`로 찾는다).

42 없이(오프라인, 데모 데이터): `go run ./tools/fake-intra` 띄우고 `INTRA_BASE_URL=http://localhost:8484`로 서버를 띄운다. 로그인은 자동 승인, 사용자는 `user01`(100001). Go 없이 Docker만으로 전체(Postgres·가짜 42·마이그레이션·데모 시드·서버)를 띄우는 길은 `make demo-local`(`docker-compose.demo.yml`, README "로컬에서 돌려 보기"; 2026-10-17, 심사위원용). `scripts/demo-local-check.sh`가 데모 로그인·아젠다·가짜 42 로그인·첫 동기화를 curl로 확인한다.

데모 계정(심사용, 42 불필요):

```sh
./bin/slotreminder seed-demo                     # 사용자 -1 'demo' + 오늘 기준 데이터; 다시 돌리면 오늘 기준으로 재배치
DEMO_ENABLED=true DEMO_CODE=<8자 이상> ./bin/slotreminder serve
curl -s localhost:8080/v1/auth/demo -H 'content-type: application/json' -d '{"code":"<DEMO_CODE>"}'   # session_token
```

ICS 피드: `POST /v1/me/feeds {}` → 응답의 `url`(한 번만 보여 준다)을 `curl`(세션 없이)하면 `text/calendar`가 온다. 캘린더 앱에 구독 URL로 넣으면 된다. 지난 30일~앞 90일, 5분 캐시.

## 5. 비밀과 설정 — 누가 무엇을 준비하나

| 항목 | 어디서 | 상태 |
|---|---|---|
| `INTRA_CLIENT_ID`, `INTRA_CLIENT_SECRET` | 42 인트라 Settings → API, 앱 "Telecadeta"(2026-10-11까지의 이름은 "42 Slot Reminder (dev)"; `../ios/docs/release.md` §1). redirect URI에 `http://localhost:8080/v1/auth/callback`이 등록돼 있다. **시크릿은 28일마다 만료**된다(교체 주기 28일, 절차는 deploy.md §2·§10). 로그인이 `intra_denied`로 실패하거나 `check-sync.sh`가 "without a successful sync for 3 hours" 경보를 내면 먼저 의심 | 사용자 보유(`.env`) |
| `STATE_HMAC_KEY`, `TOKEN_ENC_KEYS` | `make gen-keys` | 사용자 보유. **`TOKEN_ENC_KEYS`를 바꾸면 저장된 42 토큰을 못 풀어 재로그인 필요**(회전은 새 버전을 추가하는 방식, §8) |
| `PUBLIC_BASE_URL`, `APP_RETURN_URL` | 운영에서는 compose가 `https://<DOMAIN>`으로 채운다(`deploy/.env`의 `DOMAIN=api.slotremind.com`); `APP_RETURN_URL`은 앱에 universal link가 생길 때까지 `slotreminder://auth` | 도메인 `slotremind.com`, A 레코드 `api` → `52.231.68.106`(2026-09-15) |
| `POSTGRES_PASSWORD`, `ACME_EMAIL`, GHCR `read:packages` 토큰 | `deploy/.env`(VM에만, 커밋 금지), `docker login ghcr.io`(VM) | VM 만들 때 |
| `APNS_KEY_P8`, `APNS_KEY_ID`, `APNS_TEAM_ID`, `APNS_BUNDLE_ID` | Apple Developer → Keys(APNs 키 .p8, Sandbox & Production, Topic Specific `com.slotremind.app`), 번들 id `com.slotremind.app`. 절차·확인·되돌리기·교체는 `docs/deploy.md` §9 | **설정됨(2026-10-09)** — VM `.env`(base64 한 줄)와 맥 `~/Secrets`·비밀번호 관리자에만; Key ID·Team ID는 문서에 안 적는다. 실물 전송 확인은 iOS 개발 빌드가 생기면(§6-2) |
| `FCM_SERVICE_ACCOUNT_JSON` | Firebase 콘솔 → 서비스 계정 | **없음**(Android 앱 만들 때) |
| `DEMO_ENABLED`, `DEMO_CODE` | 심사용. `seed-demo`로 데이터를 넣은 뒤 켠다(코드 8자 이상) | 심사 제출 때 결정 |
| `DEMO_EXAM_NOTICES` | 기본 `false`. 데모 계정에 시험 알림 행을 만들지. 1.0 심사관은 재시드 뒤에 로그인하므로 기기 규칙으로는 못 막는다(deploy.md §12) | 1.0이 심사에서 완전히 빠진 뒤 `true` |

`.env`와 `probe-out/`는 커밋 금지(둘 다 `.gitignore`). `probe-out/`에는 다른 학생들의 실제 데이터가 있다.

**개인정보 점검(2026-10-17, 브랜치 `pre-submission`)**: 추적 파일 전부와 94개 커밋의 모든 트리·커밋 메시지를 프로브 캡처의 다른 카뎃 로그인 33개·사용자 id 33개·이름·이메일과 대조해 0건, 토큰 조각(64자 hex, `s4t2ud` 접두, Bearer 값) 0건, 픽스처는 `userNN`/`User NN`/`example.com`으로 익명화 확인; `probe-out*`은 커밋된 적이 없고 작업 트리에만 있던 사본 6개(캡처 토큰 포함)는 지웠다(`.gitignore`·`.dockerignore`가 `probe-out*/`를 막는다). 저장소에 남은 개인 식별 정보는 운영자 본인 것뿐이다(처리방침의 운영자 이름, 문서·테스트의 본인 42 id와 로그인).

## 6. 열린 문제

1. **42 API 미확인 2건**(본인이 **피평가자**로 예약된 평가가 있을 때 프로브 재실행): 피평가자 쪽에서 corrector가 미리 보이는지(`"invisible"` 처리는 돼 있음 — 반대쪽은 확인됐다: corrector 쪽에서는 상대 팀이 `team` 없음·`correcteds` `"invisible"`로 숨겨지고 서버는 `team_id NULL`로 받는다, 2026-10-08), 42가 예약을 "이동"시키는지 "취소+재예약"으로 표현하는지(둘 다 처리는 돼 있음, 확인만 남음). `tools/intra-probe/README.md`.
2. **실물 푸시 검증**: APNs는 sandbox 게이트웨이(`devices.push_env`)로 iOS 개발 빌드에서 먼저. 어댑터 테스트는 가짜 게이트웨이 기준이라 헤더·페이로드는 맞지만 애플 쪽 거절 사유 문자열은 실물로 한 번 봐야 한다.
3. **PUT `/me/settings`, PATCH 시간표·일정**은 필수 필드 검증을 핸들러가 직접 한다(생성된 디코더는 `required`를 강제하지 않음). 빠진 불리언은 false로 들어간다 — 앱은 항상 전체 객체를 보낼 것.
4. **동기화 예산**: 앱당 1,200/h. 사용자 1명당 시간당 2~24회 호출(간격 5/15/60분). 수백 명이면 "Official App" 한도 상향을 42에 신청해야 한다(architecture §1).
5. **git 이력**: 2026-09-15에 `git filter-repo --mailmap`으로 저자 메일을 바꾸고 force-push했다. 다른 클론이 있으면 다시 받아야 한다.
6. **데모 로그인 `demo`**: 실제 42 사용자의 로그인이 `demo`면 동기화가 `intra_users.login` UNIQUE에 걸린다(합성 동료는 `demo_*`라 안전). 42에 그런 계정이 있다고 확인되면 시드의 로그인을 바꾼다(`internal/demo.Login`, auth 테스트).
7. **ICS를 실제 캘린더 앱에서**: 렌더링은 RFC 5545 규칙대로 테스트됐지만 iOS 캘린더·Google Calendar 구독은 공개 URL이 생기는 배포 뒤에 한 번 눌러 본다(취소 평가의 `STATUS:CANCELLED` 표시 방식이 앱마다 다르다).
8. **`govulncheck`가 CI를 빨갛게 만들면**: 대개 표준 라이브러리 취약점이 새 Go 패치에서 고쳐진 경우다(2026-09-15에 1.26.0으로 돌던 CI가 그렇게 걸렸다 — `Fixed in go1.26.6`). CI·Dockerfile·`vm-go.sh`는 모두 "1.26의 최신 패치"를 쓰므로 보통은 재실행이면 되고, 1.26 계열 자체가 지원 종료(1.28 출시 뒤)되면 `ci.yml`의 `go-version`, `Dockerfile`의 `golang:1.26`, `go.mod`의 `go` 줄을 다음 계열로 올린다. 이미지를 새로 만들어 배포해야 실제 서버도 패치된다(`docker compose pull && up -d`).
9. **시각 직렬화 형식이 두 가지**(2026-09-18, iOS 2단계에서 발견): Go의 `time.Time`은 소수점 초가 0이면 `2026-09-18T10:00:00Z`, 아니면 `…:00.123456Z`로 내보낸다. 생성된 Swift 클라이언트의 기본 디코더는 한 형식만 받아 iOS는 관대한 RFC 3339 디코더를 넣어 막았다(`Packages/APIClient`). 서버가 **항상 초 단위로 잘라 한 형식만** 내도록 고치는 게 맞다(슬롯 청크가 15분 단위라 초 이하는 정보가 없다) — 응답 직렬화에서 `Truncate(time.Second)`, `api/openapi.yaml`의 `date-time` 설명에 "UTC, 초 단위, 소수점 없음" 명시, 스펙 범프 없이 가능. Kotlin 클라이언트를 만들기 전에.
10. **문자열 길이를 바이트로 셌다**(`fix-length-runes`, 2026-10-07): 시간표 이름·항목 제목/장소/메모·칸 장소·일정 제목/장소/메모의 `maxLength`를 Go `len()`(UTF-8 바이트)으로 검사해 한글은 제목 67자·이름 34자·메모 667자부터 400이 났다(스펙과 iOS는 글자 = 코드 포인트). `internal/api/timetables.go`의 `runeLen`(`utf8.RuneCountInString`) 하나로 모으고 한글 경계 테스트(`TestStringLimitsCountCharacters`)를 넣었다. 머지 뒤 이미지 재배포(`docker compose pull && docker compose up -d`)까지 끝나면 이 항목을 지운다.
11. **42 이벤트·시험이 앱에 안 보인다**(2026-10-07 발견): 서버는 평가·슬롯만 미러링해서, 사용자가 구독한 인트라 이벤트(예: 42 Central 온라인 밋업)와 시험이 아젠다·ICS에 없다. 계획은 `docs/roadmap.md` §2 — 먼저 `tools/intra-probe`로 `/v2/users/:id/events`(와 시험 리소스)가 앱 scope로 열리는지, 시험이 events에 포함되는지 확인한다.
12. **예정 평가가 미러에 없었다**(2026-10-08 발견, 브랜치 `fix-upcoming-evals`): 동기화가 `/v2/users/:id/scale_teams`만 불렀는데 그 목록은 **완료된 평가만** 준다(범위가 앞으로 30일을 덮어도). 운영 DB의 `evaluations`에 예정 평가가 0줄 → 앱·알림·피드에 예약된 평가가 안 보였다(슬롯 미러는 정상: 예약 청크 `booked`, 완충 청크 `deleted`). 고침: 호출을 **A** `/v2/me/scale_teams?filter[future]=true`(예정분, 취소 판정 기준, 상한 없음) → **B** `/v2/users/:id/scale_teams?range[begin_at]=now-2h,now`(**조건부**: 그 창에 시작했는데 결과 없는 평가가 DB에 있을 때만, 완료 객체로 team·mark·flag 채움) → **C** 슬롯으로 바꿨다(data-model §5). corrector 쪽 예정 객체에는 `team`이 없어 `evaluations.team_id`를 NULL 허용으로(마이그레이션 00006), `UpsertEvaluation`은 알려진 값을 COALESCE로 지키고, API는 숨겨진 팀을 `team.id 0 + name null`로 낸다(스펙 설명에 명시, 다음 범프 때 nullable — architecture §12). **머지 뒤 이미지 재배포**(`docker compose pull && docker compose up -d`; `migrate` 서비스가 00006을 적용한다) 후 §7의 "fix-upcoming-evals 배포 뒤 확인"을 돌리고 이 항목을 지운다.

13. **평가자 쪽 예정 평가의 과제가 비어 있다**(2026-10-08 프로브 4차, 브랜치 `scale-projects`, PR #11 머지·미배포) **+ 이력 읽기 D가 실패하면 동기화 전체가 실패했다**(2026-10-09, 브랜치 `fix-harvest-nonfatal`): corrector 쪽 예정 객체에는 `team`이 없고 학생 토큰으로는 `/v2/scales/:id`·`/v2/evaluations/:id`·`/v2/projects/:id/scales`가 전부 403이라 과제를 물을 수 없다(data-model §9-12). 고침: `team`이 보이는 객체의 `(scale.id, team.project_id)` 쌍(1:1)을 공유 표 `scale_projects`(마이그레이션 00007)에 수확하고, 팀 없는 예정 평가는 업서트 때 거기서 `project_id`를 채우며, 새 쌍이 들어오면 같은 scale의 NULL 줄을 소급한다(누구의 줄이든, 알림 없음). 쌍의 원천은 매 동기화의 A·B 객체와 **사용자당 한 번** 읽는 완료 이력 D(최대 5페이지, 옛 평가는 미러에 안 넣음 — data-model §5). 처음 구현(PR #11)은 D가 실패하면 — 5xx, 429, 또는 옛 객체 하나가 엄격한 디코더(`begin_at`·`scale.duration` 필수)에 걸려도 — `run()`이 "scale team history" 오류로 끝나 A·B·C 결과(예정 평가·슬롯)까지 버리고, `scales_harvested_at`이 NULL이라 다음 동기화도 D를 다시 불러 **그 사용자의 동기화가 영영 멈출 수 있었다**(신규 가입자의 첫 동기화도 같다). `fix-harvest-nonfatal`(마이그레이션 00008 `sync_states.scales_harvest_attempted_at`): D 실패는 경고 로그(`sync: scale team history failed, harvest postponed`, `user_id`·`err`)만 남기고 A·B·C로 정상 마감하며 `scales_harvested_at`은 성공했을 때만 적는다; D를 부르기 전에 시도 시각을 적고(`ClaimScalesHarvest`) 24시간 안에는 다시 부르지 않는다(매 동기화마다 최대 5페이지를 태우지 않게); 이력 디코더는 수확 전용으로 느슨해서 `scale.id`·`team.project_id`만 읽고 둘 중 하나라도 없거나 0이거나 모양이 다르면 그 객체만 건너뛴다(건너뛴 수는 로그 `skipped`). **한계: 처음 보는 scale 버전은 누군가 그 scale로 평가를 끝낼 때까지 모른다**(앱은 `scale.name` "scale 6.3"만 보여 준다). 머지 뒤 재배포(`migrate`가 00007·00008 적용) 후 §7의 "scale-projects · fix-harvest-nonfatal 배포 뒤 확인"을 돌리고 이 항목을 지운다.

14. **알림 문구가 계획 시점에 굳고, 지운 슬롯에 리마인더가 왔다**(2026-10-11 실기기, 브랜치 `fix-notify-render`): (1) 전날 동기화가 만든 "내일 14:00"이 당일 15분 전에 그대로 나갔고, 계획 때 숨겨져 있던 팀이 그 뒤 보이게 됐는데도 "미공개 팀"으로 나갔다 — 제목·본문을 생성 시점에만 렌더링했기 때문. (2) 인트라에서 지운 슬롯 창에 리마인더가 왔다 — 평가에는 `CancelPendingForEvaluation`이 있지만 창 행을 취소하는 길이 없었다. (3) `slot_reminder` 본문에서 "못 갈 시간에 열어 둔 슬롯을 예약되기 전에 닫게 한다"(roadmap §1)는 의도가 안 읽혔다. 고침: 디스패처가 **보내기 직전** 그때의 DB(평가 행·팀·상대 가시성·창 모양·사용자 시간대·언어)로 계획기와 같은 `renderer`(`notify/render.go`)로 제목·본문을 다시 만들어 행에 덮어쓰고 보낸다(`{when}`은 보내는 시각 기준; 종류별 규칙은 architecture §5.4 표, 코드는 `notify/refresh.go`). 주제가 사라진 행 — 취소·이동·종료된 평가, 닫힌 창, 비어 버린 요약, 사라진 겹침 — 은 보내지 않고 `cancelled`로 마감한다(로그 `"msg":"notify.cancelled"`, `reason`). 훅은 동기화 뒤 열린 창의 시작 시각 집합에 없는 대기 중 `slot_reminder`·창 `conflict`를 취소한다(`Plan`의 `Output.OpenWindows` → `Apply`의 `ListPendingWindowNotifications`·`CancelNotifications`; 로그 `notify: planned`의 `cancelled_windows`; data-model §6). 슬롯 리마인더 본문은 4개 언어 모두 "…클러스터에 못 가면 지금 닫아 주세요" 꼴로(제목은 그대로). `eval_cancelled`·`eval_rescheduled`만 계획 때 문구 그대로 나간다(사건 자체의 문구, 즉시 전송, 이전 시각은 미러에 없음). 스키마 변경 없음(마이그레이션 없음), dedupe_key 형식·at-least-once·collapse id·이력 API 모양 그대로. 일일 요약을 90분 전에야 만드는 규칙은 유지했다 — 이유가 신선도에서 "빈 날에 `cancelled` 행을 남기지 않기"로 바뀌었을 뿐(architecture §5.3). 머지 뒤 재배포 후 §7의 "fix-notify-render 배포 뒤 확인"을 돌리고 이 항목을 지운다.

15. **App Store 제출 준비**(2026-10-11, 브랜치 `release-prep`, 기준은 `../ios/docs/release.md` §6 — 거기 적힌 문장들이 이 변경에 기댄다): (1) 개인정보 처리방침·지원 페이지를 앱이 `/privacy`·`/support`로 서빙한다(`internal/api/site/`의 HTML을 임베드, GET·HEAD, `text/html; charset=utf-8`, `Cache-Control: public, max-age=3600`; 운영자 이름·연락 이메일을 채웠다). Caddy·compose는 손대지 않아 운영 반영은 `docker compose pull && up -d`로 끝나고 Caddy 설정 실수로 API가 내려갈 길이 없다. (2) 데모 계정의 `DELETE /me`는 삭제 대신 재시드 + **요청한 세션만** 폐기(`api.Deps.DemoReset` ← `demo.Seed`, architecture §5.7, 스펙 설명 갱신) — 전에는 사용자 행이 통째로 지워져 `seed-demo` 전까지 데모 로그인이 막혔다. (3) 정리 작업이 앱 사용자가 아무도 뒤에 없는 `evaluations`(참여자 전부 탈퇴 계정·동료뿐, 어느 사용자의 예약 청크·알림도 가리키지 않음)와 계정도 참여자도 아닌 `intra_users`를 지운다(동기화가 1시간 안에 만진 줄은 다음 날; architecture §10, data-model §3.1·§3.2; 마이그레이션 없음). (4) `deploy/fetch-backup.sh`가 맥 사본을 최근 8개만 남기고, 심사 기간에는 매일 KST 16:00(UTC 07:00)에 `seed-demo`를 돌리는 cron(deploy.md §8). (5) 사용자에게 보이는 이름은 Telecadeta — ICS 캘린더 이름(4개 언어)·PRODID·로그인 오류 페이지 제목(roadmap §6 결정). OpenAPI 제목·README·설계 문서 제목·CLI 도움말의 "42 Slot Reminder"는 개발자용이라 그대로. (6) `slot_reminder` 문구: ko 본문 "…있습니다", en 제목 "Your open slot starts in {lead}". 머지 뒤 재배포 후 §7의 "release-prep 배포 뒤 확인"을 돌리고 이 항목을 지운다. iOS 쪽 숙제: `../ios/docs/release.md` §0의 "서버 Caddy가 `server/deploy/site/`를 서빙"은 이제 "앱 바이너리가 서빙"으로 고친다(`deploy/site/`는 없어졌다).

16. **로그타임 미러 + `GET /me/logtime`**(2026-10-13, 브랜치 `logtime-mirror`, 마이그레이션 00009, iOS 1.1 홈 탭 "이번 달 공부 시간"의 서버 쪽; 설계는 data-model §3.2·§5 E·§9-16, architecture §5.2 2-E·§5.5·§8·§12): `/v2/users/:id/locations`의 세션을 캠퍼스 시간대(`campuses`, 로그인 때 적고 옛 계정은 동기화가 `/v2/me`로 한 번 채움) 자정에서 잘라 날짜별 합계만 `logtime_days`에 저장한다(자리·세션 시각은 저장 안 함, 처리방침 1절에 적음). 동기화의 새 단계 E는 켜진 계정(`LOGTIME_ENABLED=true`면 전원, 아니면 `LOGTIME_PILOT_LOGINS`의 로그인)에만, 마지막 시도로부터 1시간(앱이 `POST /me/sync`로 청한 뒤 처음 도는 동기화는 15분) 지났을 때만 부르고, 실패하면 경고 로그(`"msg":"sync: locations failed, logtime postponed"` 등)만 남기고 A·B·C로 정상 마감한다. API는 `GET /me/logtime?month=YYYY-MM`(날짜별 합계, 합계, `as_of`, `time_zone`, `baseline_hours`; `enabled`는 계정 단위: 데모는 항상 시드된 이달 치를, 파일럿 로그인은 스위치와 무관하게, 나머지는 스위치가 꺼져 있으면 `enabled: false`에 빈 달). 기준치는 `.env`의 `LOGTIME_BASELINES=69:40/80`(경산의 월 지원 기준; 와일드카드 없음, 다른 캠퍼스는 빈 배열, 데모의 합성 캠퍼스는 `-1:40/80`). **열린 것**: (a) 접속 중 세션이 `end_at: null`로 오는지는 2026-10-14 클러스터에서 `tools/intra-probe`를 다시 돌려 본다(어느 쪽이든 동작하게 짜 둠). (b) 날짜 기준은 2026-10-14 파일럿으로 확인됐다(운영자 계정의 10/8 5.50h, 10/9 12.90h가 인트라 달력과 일치, 캠퍼스 시간대의 날 기준); 접속 중 처리·`primary=false` 세션은 더 대조해야 안다. (c) 개인정보 처리방침의 시행일은 2026-10-20으로 올렸다가 2026-10-14에 시험 신청 항목(§6-18)과 한 개정으로 합쳐 **2026-10-22**로 미뤘다(배포일로부터 7일 이상, 10항의 "시행 7일 전 공지"; 언어별 섹션 머리에 이번 개정의 내용(1·2·3·4항)과 "그 전까지는 10/12 판 적용"을 한 줄로 알린다). 그 전에는 운영자 본인 계정만 `LOGTIME_PILOT_LOGINS`로 받아 인트라 달력과 대조한다. **전체 켜기(`LOGTIME_ENABLED=true`)는 시행일 이후, iOS 1.1 출시에 맞춰.** 읽을 때마다 이달 전체를 다시 계산하므로 미리 모아 둘 이득이 없다. 머지·재배포 뒤 §7의 "logtime-mirror 배포 뒤 확인"을 돌리고 이 항목을 지운다.

17. **로그타임 하루 상한**(2026-10-14, 브랜치 `logtime-daily-cap`, 마이그레이션 없음; 설계는 data-model §3.2·§9-16, architecture §5.5·§8·§12): 42경산은 지원금 산정 때 하루 로그타임을 최대 12시간까지만 인정한다(파일럿에서 운영자 계정의 10/9가 12.90h였다). 캠퍼스 규칙이라 `LOGTIME_BASELINES`처럼 캠퍼스별 서버 설정 `LOGTIME_DAILY_CAP_HOURS=69:12,-1:12`(캠퍼스 id:시간, 정수 1~24, 와일드카드 없음, 목록에 없는 캠퍼스는 상한 없음; 파싱·검증은 `config`의 기준치 옆)로 두고 사용자 설정은 없다. 저장(`logtime_days.seconds`)은 인트라 원값 그대로이고 상한은 **읽을 때만** 적용한다: `GET /me/logtime`에 `daily_cap_hours`(정수, 없으면 null), 달의 `counted_seconds`(날짜별 `min(seconds, 상한)`의 합; 상한이 없으면 `total_seconds`와 같다), `days[].counted_seconds`가 늘었고 `seconds`·`total_seconds`는 원값 합 그대로다(스펙에 필수 필드 셋 추가, 버전 범프 없음; iOS 1.1 홈 탭이 "12.9h 접속, 12h 인정"을 보여 준다). 데모 시드는 오늘 전 가장 가까운 일요일 아닌 날을 13.5시간으로 넣어 홈 탭에서 상한이 보인다(1일, 또는 1일이 일요일인 2일에는 없음). 머지 뒤 재배포 + `.env`에 상한 한 줄(deploy.md §11) → §7의 "logtime-daily-cap 배포 뒤 확인"을 돌리고 이 항목을 지운다.

18. **시험 미러 + `GET /me/exams` + 시험 알림**(2026-10-14, 브랜치 `exam-mirror`, 마이그레이션 00010; 설계는 data-model §3.2·§5 F·§6·§9-14, architecture §4·§5.2 2-F·§5.3·§5.4·§5.5·§6·§8·§12; 운영 절차는 deploy.md §12): 사용자가 인트라에서 신청한 시험을 평가처럼 받아 온다. 학생 토큰으로는 `/v2/users/:id/exams`·`/v2/exams`가 403이고 시험은 이벤트 목록에도 없지만(`probe-out-1014a`), **앱 토큰(client_credentials)으로는 200**이고 사용자 목록은 신청 기준이다. 그래서 (1) `intra.Client`에 앱 토큰을 더했다(`oauth.go` `appAccessToken`: 만료 5분 전까지 캐시, 401이면 한 번만 재발급, 같은 리미터, 로그·에러에 토큰 없음; `Client.App()`이 `AppSource{UserExams}`). **앱 토큰은 남의 시험도 읽히므로 동기화 중인 사용자 본인의 42 id로만, 시험 목록만 읽는다**(코드 주석·architecture §4·§6·CLAUDE.md). (2) 동기화 단계 F(`syncer/exams.go`): 켜진 계정(`EXAMS_ENABLED=true`면 전원, 아니면 `EXAMS_PILOT_LOGINS`)에만, 마지막 시도로부터 **6시간**(앱이 `POST /me/sync`로 청한 뒤 처음 도는 동기화는 15분) 지났을 때만 `range[begin_at]=now-1d,now+60d`로 읽고, 실패하면(토큰 발급 실패·5xx·429·**403이 반복돼도**) 경고 로그(`"msg":"sync: exams failed, mirror postponed"`, `status`)만 남기고 A·B·C로 정상 마감한다. (3) 저장은 전역 `exams`(42 id·이름·시작·끝·장소·캠퍼스; `ip_range`·`nbr_subscribers` 등은 버림)와 사용자별 `exam_registrations`; 다음 읽기의 범위 안에서 사라진 신청은 지우고 그 대기 알림은 훅이 취소한다; 끝난 지 7일 지난 시험은 정리 작업이 지운다(`DeleteOldExams`). (4) 데모 시드에 다음 날 15:00~18:00 시험 하나(치과·열린 슬롯과 겹친다). (5) API는 아젠다에 섞지 않고 `GET /me/exams?from&to`(`enabled`·`as_of`·`items[]`에 `conflicts`와 시험 시간에 열린 `open_slot_windows`; 꺼진 계정은 `enabled: false`에 빈 목록): iOS 1.0이 `AgendaItem`을 닫힌 discriminator로 디코딩해 모르는 종류에 깨지기 때문. (6) 알림: iOS 1.0의 생성 클라이언트가 `Notification.kind`도 닫힌 열거형으로 디코딩해 모르는 종류가 `/me/notifications`에 섞이면 그 페이지가 통째로 실패하는 것을 확인했다(`../ios/SlotRemind/Model/NotificationItem.swift`의 빠짐없는 switch; 푸시는 `PushRoute.swift`가 모르는 종류를 Week 탭으로 보내 무해). 그래서 새 종류 셋 `exam_reminder`(평가 리마인더 리드 재사용)·`exam_conflict`(시간표·일정 겹침)·`exam_slot_open`(시험 시간에 열려 있는 슬롯 창마다, 가장 중요)은 **최근 기기(`invalidated_at`이 없고 `last_seen_at`이 14일 안인 기기)가 하나 이상 있고 그 전부가 `app_version` 1.1.0 이상인 계정에만** 계획한다(`notify/versions.go`). 최근에 1.0 기기로 연 계정은 1.1 기기가 함께 있어도 계획하지 않는다: 데모 계정은 1.0 심사관들과 함께 쓰는데 본선 동안 1.1 빌드를 같은 계정으로 시험하면 1.1 기기가 등록되고, 1.1 기기가 하나라도 있으면 계획하던 처음 규칙으로는 다음 재시드부터 심사관의 이력 화면이 깨져 반려될 수 있었다(행은 상태와 무관하게 이력에 남아 되돌릴 수 없다). 운영자 계정도 1.0 TestFlight 기기와 1.1 개발 빌드를 같이 쓴다. 대가는 오래된 1.0 기기가 남은 계정이 그 기기를 마지막으로 연 뒤 최대 14일 동안 시험 알림을 못 받는 것이고, 이력이 깨지는 것보다 낫다. 데모 계정은 그 위에 `DEMO_EXAM_NOTICES`(기본 false, `notify.WithDemoExamNotices`)로 막는다: 기기 규칙은 행을 만드는 시점에 1.0 기기가 등록돼 있어야 막는데 심사관은 재시드 뒤에 로그인하므로, 1.1 기기만 있을 때 재시드가 만든 행 하나가 다음 재시드까지(최대 하루) 심사관의 이력을 깨뜨리고 1.0 심사는 본선 기간과 겹친다. 시드된 시험 신청과 `GET /me/exams`는 그대로다. 1.0이 심사에서 완전히 빠진 뒤 켠다(deploy.md §12). 키의 `x{exam}`이 주제이고 훅·디스패처가 철회·이동·창 닫힘을 판정해 취소한다. 일일 요약에는 시험 줄이 들어간다(문구뿐). (7) 처리방침 1·2·3·4항에 시험 신청 정보(이름·시간·장소)를 더하고 10/20 개정과 합쳐 한 개정으로, 시행일 **2026-10-22**(deploy·handover·roadmap·architecture의 10/20 언급도 고침). **열린 것**: (a) iOS·Android 화면(시험 목록, 알림 종류 셋과 `exam_id` 딥링크, 설정의 시험 리드)은 앱 쪽 작업이다. (b) ICS 피드에 시험 VEVENT를 넣을지는 미정(roadmap §2). (c) 픽스처 `internal/intra/testdata/exams.json`은 캡처가 아니라 10/14에 본 키 모양대로 손으로 쓴 것이라, 파일럿에서 실제 응답을 한 번 받아 보면(`campus` 객체의 모양, `location`이 null인 경우) 디코더 가정이 확인된다. 머지·재배포 뒤 §7의 "exam-mirror 배포 뒤 확인"을 돌리고, 전체 켜기(`EXAMS_ENABLED=true`)는 시행일 이후 iOS 1.1 출시에 맞춰 한 뒤 이 항목을 지운다.

## 7. 다음 단계 체크리스트

### §13-8 — ics, 데모 시드, 정리 (완료, 2026-09-15)

- [x] `internal/ics`: RFC 5545 렌더러(CRLF, 75옥텟 접기, 이스케이프, UID 규칙, `STATUS:CANCELLED`, 종일 `VALUE=DATE`, 창은 `TRANSP:TRANSPARENT`). architecture §5.6.
- [x] 피드 API 4개(`internal/api/feeds.go`, `db/queries/feeds.sql`): 토큰은 해시만 저장, URL은 생성 응답에 한 번, 공개 조회는 `Cache-Control: private, max-age=300`, `last_fetched_at` 5분. `unimplemented.go` 삭제(35/35).
- [x] `seed-demo`(`internal/demo`): 음수 id, 실행 시점 상대, 재실행 = 오늘 기준 재배치(세션 유지), 알림은 `notify.Hook`으로. architecture §5.7.
- [x] 정리 작업(`internal/cleanup`, `db/queries/cleanup.sql`): 슬롯 90일, 알림 180일, 코드 1일, 세션(만료·폐기) 30일, 폐기 피드 90일. 워커 고루틴, 하루 1회. architecture §10.
- [x] 문서: architecture §4·§5.6·§5.7·§10·§11·§12·§13, README, CLAUDE.md.

### §13-9 — 배포 (`docs/deploy.md`가 절차)

- [x] 형태 결정: 작은 VM(1 vCPU / 1 GB, Ubuntu LTS, 서울·도쿄) + Docker Compose. `Dockerfile`(distroless, `slotreminder healthcheck`), CI `image` 잡(GHCR, amd64+arm64, `latest`·`sha-`·`v*`), `deploy/docker-compose.yml`(postgres·migrate·app·caddy·backup, 메모리 상한), `Caddyfile`, `.env.example`.
- [x] 백업·복구: `deploy/backup.sh` 일 1회 + 14개 보존, `fetch-backup.sh` 주 1회 맥 복사, 복구 연습(새 DB·덮어쓰기) 완료. 경보 `deploy/check-sync.sh`(healthz·컨테이너·`sync_states` 10분; 2026-10-17부터 3시간 성공 없음도, VM 사본 교체는 아래 "pre-submission 배포 뒤 확인").
- [x] VM 만들기: Azure Korea Central, Ubuntu 24.04, 2 vCPU / 1 GB, `azureuser@52.231.68.106`(2026-09-15). `docs/deploy.md` §3(스왑·ufw·Docker·로그 회전)까지 적용; GHCR 로그인은 사용자 터미널에서.
- [x] `api.slotremind.com` A 레코드 → `52.231.68.106`(TTL 300).
- [x] `deploy/`를 `~/slotreminder`로 복사, `.env`는 VM에서 생성(`STATE_HMAC_KEY`·`TOKEN_ENC_KEYS`·`POSTGRES_PASSWORD`는 VM 안에서만 만들어짐; `INTRA_CLIENT_ID/SECRET`은 사용자가 직접).
- [x] `docker compose pull && up -d`, `/healthz` 확인(2026-09-15, 이미지 `sha-985243d`).
- [x] 42 앱(기존 dev 앱)에 `https://api.slotremind.com/v1/auth/callback` 추가; `/v1/auth/login`이 그 URI로 42에 302하는 것 확인.
- [x] 브라우저 로그인 왕복(2026-09-15, 사용자 212606, iOS·Android 플랫폼 값 모두) → `msg=login` → 첫 `msg=sync`(`first=true`, 호출 2, 슬롯 16청크) → 이후 재로그인마다 즉시 재동기화, `next_in` 1h, 실패 0.
- [x] VM cron: `check-sync.sh` 10분마다(`~/slotreminder/check-sync.log`).
- [x] 맥에서 `fetch-backup.sh azureuser@api.slotremind.com` 수동 실행 확인(`~/Backups/slotreminder/`).
- [x] 맥 LaunchAgent `com.slotreminder.fetch-backup`(월 09:00, 놓친 회차는 깨어난 뒤 실행) 등록·시험 실행(2026-09-15). 견본은 `deploy/fetch-backup.launchd.plist`.
- [ ] 외부 uptime 감시: UptimeRobot으로 `https://api.slotremind.com/healthz` 5분 간격(사용자).
- [ ] `APP_RETURN_URL`을 universal link로 — 앱이 생길 때.

### fix-upcoming-evals 배포 뒤 확인 (2026-10-08, §6-12)

- [ ] PR 머지 → CI `image` 잡 → VM에서 `docker compose pull && docker compose up -d` → `docker compose ps`에서 `migrate: exited (0)`, `app: healthy`.
- [ ] `docker compose logs --since 10m app | grep '"msg":"sync"'`(운영 로그는 JSON): 재로그인 없이 다음 동기화부터 `"calls":2`, `"evaluations":<예정 수>`, `"recent_call":false`(예정 평가가 있으면 `evaluations`가 0이 아니어야 한다). 평가가 막 끝난 뒤의 동기화 한 번만 `"calls":3`, `"recent_call":true`.
- [ ] DB 한 줄(VM, `~/slotreminder`에서; 출력에 다른 학생 로그인은 없다):

```sh
docker compose exec -T postgres psql -U slotreminder -d slotreminder -c "SELECT count(*) AS upcoming, count(*) FILTER (WHERE team_id IS NULL) AS hidden_team, (SELECT count(*) FROM evaluation_participants p JOIN evaluations e ON e.id = p.evaluation_id WHERE e.begin_at > now() AND e.cancelled_at IS NULL) AS participants FROM evaluations WHERE begin_at > now() AND cancelled_at IS NULL"
```

  기대: `upcoming` = 인트라 "Upcoming evaluations" 수, corrector 쪽 예정분은 `hidden_team`에 세어지고 `participants`는 그 평가당 1(corrector)·피평가자 쪽은 팀 인원+1. 끝난 평가는 2시간 안에 `filled_at`·`team_id`가 채워진다(`SELECT id, begin_at, filled_at, team_id, flag_name FROM evaluations ORDER BY begin_at DESC LIMIT 5`).
- [ ] 앱 아젠다·`GET /v1/me/agenda`에 예정 평가가 보이고(숨겨진 팀은 `team.id` 0, `project` null), 알림 이력에 `eval_reminder`가 계획됐는지(`GET /v1/me/notifications`), ICS 피드에 `UID:eval-…`가 있는지.

### scale-projects · fix-harvest-nonfatal 배포 뒤 확인 (2026-10-09, §6-13)

운영 로그는 JSON(`LOG_FORMAT=json`)이라 grep은 `'"msg":"sync'` 꼴로 한다(텍스트 로그의 `msg=sync`는 로컬용).

- [ ] PR 머지 → CI `image` 잡 → VM에서 `docker compose pull && docker compose up -d` → `docker compose ps`에서 `migrate: exited (0)`, `app: healthy`; `docker compose logs migrate | tail -3`에 `current version: 8`.
- [ ] 동기화 줄(사용자마다 다음 동기화부터):

```sh
docker compose logs --since 30m app | grep '"msg":"sync"'
```

  기존 사용자의 첫 동기화 한 번만 `"harvest_call":true`(호출 수 +1, 수확한 쌍의 프로젝트가 표에 없으면 조회만큼 더), 그다음부터 `"harvest_call":false`·`"calls":2`. 실패 줄은 없어야 한다 — D가 실패해도 이제 `"msg":"sync failed"`로 나오지 않는다:

```sh
docker compose logs --since 30m app | grep '"msg":"sync failed"'
```

- [ ] 수확 쪽 로그:

```sh
docker compose logs --since 30m app | grep -E '"msg":"sync: (learned scale project|scale team history failed|history objects|history truncated)'
```

  `learned scale project`가 쌍 수만큼(프로브 기준 한 계정에 14). `scale team history failed, harvest postponed`가 있으면 D가 실패한 것이다 — 그래도 같은 `user_id`의 `"msg":"sync"` 줄은 정상이어야 하고, 24시간 뒤 동기화에 `"harvest_call":true`가 한 번 더 나온다(그 사이는 `false`). `history objects without a usable scale/project pair skipped`는 옛 객체를 건너뛴 것(`skipped` 수)이고 수확 자체는 된 것이다.
- [ ] DB(VM, `~/slotreminder`에서; 출력에 다른 학생 로그인은 없다):

```sh
docker compose exec -T postgres psql -U slotreminder -d slotreminder -c "SELECT (SELECT count(*) FROM scale_projects) AS pairs, (SELECT count(*) FROM sync_states WHERE scales_harvested_at IS NOT NULL) AS harvested_users, (SELECT count(*) FROM sync_states WHERE scales_harvested_at IS NULL AND scales_harvest_attempted_at IS NOT NULL) AS postponed_users, count(*) AS upcoming, count(*) FILTER (WHERE team_id IS NULL) AS hidden_team, count(*) FILTER (WHERE team_id IS NULL AND project_id IS NOT NULL) AS hidden_with_project FROM evaluations WHERE begin_at > now() AND cancelled_at IS NULL"
```

  기대: `pairs` ≈ 사용자들의 완료 이력에 나온 scale 수(프로브 기준 한 계정에 14), `harvested_users` = 동기화된 사용자 수, `postponed_users` 0(D가 실패한 사용자 수 — 하루 뒤 다시 시도되므로 다음 날에는 0이어야 한다), `hidden_with_project`는 그 scale이 표에 있는 예정 평가 수(처음 보는 scale 버전이면 0이 정상). 어느 줄이 비었는지: `SELECT id, scale_id, begin_at, project_id FROM evaluations WHERE begin_at > now() AND cancelled_at IS NULL ORDER BY begin_at`. 어느 사용자가 미뤄졌는지: `SELECT user_id, scales_harvest_attempted_at, last_success_at, last_error FROM sync_states WHERE scales_harvested_at IS NULL`(`last_error`는 NULL이어야 한다 — D 실패는 거기 적히지 않는다).
- [ ] 앱 아젠다·`GET /v1/me/agenda`에서 숨겨진 팀의 예정 평가에 `project`가 채워졌는지(표에 있는 scale일 때).

### fix-notify-render 배포 뒤 확인 (2026-10-11, §6-14)

마이그레이션은 없다. 배포 전에 계획돼 이미 대기 중인 행도 새 디스패처가 보낼 때 다시 렌더링하므로 재계획할 것은 없다; 배포 전에 닫힌 창의 대기 행은 다음 동기화의 훅이(또는 보낼 때 디스패처가) 취소한다.

- [ ] PR 머지 → CI `image` 잡 → VM에서 `docker compose pull && docker compose up -d` → `docker compose ps`에서 `migrate: exited (0)`(`current version: 8` 그대로), `app: healthy`.
- [ ] 리마인더가 하나 나간 뒤 로그(운영 로그는 JSON):

```sh
docker compose logs --since 24h app | grep -E '"msg":"notify\.(sent|cancelled)"'
```

  `notify.sent` 줄의 `notification_id`를 이력 API(`GET /v1/me/notifications`)에서 찾으면 `title`/`body`가 **보낸 시각 기준**("오늘 14:00")이고, 팀이 보였으면 로그인이 적혀 있어야 한다. `notify.cancelled`에는 `reason`(`window_closed`, `evaluation_cancelled`, `nothing_to_digest`, …)이 붙는다 — 지운 슬롯에는 더 이상 리마인더가 가지 않는다.
- [ ] 슬롯을 닫은 뒤 첫 동기화의 `"msg":"notify: planned"` 줄에 `cancelled_windows`가 0이 아니어야 한다:

```sh
docker compose logs --since 24h app | grep '"msg":"notify: planned"'
```

- [ ] DB 한 줄(VM, `~/slotreminder`에서; 출력에 다른 학생 로그인은 없다):

```sh
docker compose exec -T postgres psql -U slotreminder -d slotreminder -c "SELECT kind, status, count(*) FROM notifications WHERE created_at > now() - interval '7 days' GROUP BY 1, 2 ORDER BY 1, 2"
```

  기대: `slot_reminder`의 `cancelled`는 닫은 창 수만큼, `sent`는 실제로 열려 있던 창만. `failed`가 늘었으면 `last_error`가 `refresh: …`로 시작하는지 본다(새로고침의 DB 오류는 전송 실패처럼 재시도된다).
- [ ] 실기기: 슬롯을 열어 두고 30분 전 알림이 새 문구("…클러스터에 못 가면 지금 닫아 주세요.")로 오는지, 인트라에서 지운 뒤에는 안 오는지, 전날 잡힌 평가의 당일 리마인더가 "오늘 …"로 오는지.

### release-prep 배포 뒤 확인 (2026-10-11, §6-15)

마이그레이션은 없다(`current version: 8` 그대로). 제출 전날(10/12 오전) iOS `release-prep`과 함께 머지하고 아래를 돈다.

- [ ] PR 머지 → CI `image` 잡 → VM에서 `docker compose pull && docker compose up -d` → `docker compose ps`에서 `app: healthy`.
- [ ] 페이지: 밖에서 `curl -sI https://api.slotremind.com/privacy | head -3`과 `/support`가 `200`, `content-type: text/html; charset=utf-8`. 브라우저로 열어 한국어·영어 두 절, 운영자 이름·연락 이메일, 지원 페이지의 `/privacy#ko` 링크가 보이는지. App Store Connect의 지원 URL·개인정보 처리방침 URL은 이 둘이다(`release.md` §2).
- [ ] 데모 재시드: `.env`에 `DEMO_ENABLED=true`·`DEMO_CODE`가 있는 상태에서

```sh
curl -s https://api.slotremind.com/v1/auth/demo -H 'content-type: application/json' -d '{"code":"<DEMO_CODE>"}'   # session_token을 받는다 — 붙여넣을 때 그 값은 지운다
curl -s -o /dev/null -w '%{http_code}\n' -X DELETE https://api.slotremind.com/v1/me -H 'authorization: Bearer <session_token>'   # 204
curl -s -o /dev/null -w '%{http_code}\n' https://api.slotremind.com/v1/me -H 'authorization: Bearer <session_token>'             # 401
curl -s -o /dev/null -w '%{http_code}\n' https://api.slotremind.com/v1/auth/demo -H 'content-type: application/json' -d '{"code":"<DEMO_CODE>"}'   # 200 — 다음 심사자도 로그인된다
docker compose logs --since 10m app | grep '"msg":"demo account reset"'
```

- [ ] cron: `crontab -l`에 `0 7 * * * … seed-demo` 줄(deploy.md §8); 다음 날 `tail -2 ~/slotreminder/seed-demo.log`에 `demo account seeded`.
- [ ] 정리 작업(시작 1분 뒤 첫 실행): `docker compose logs --since 5m app | grep '"msg":"cleanup"'` 줄에 `evaluations`·`intra_users` 필드가 있다. DB(VM, `~/slotreminder`에서; 출력에 다른 학생 로그인은 없다):

```sh
docker compose exec -T postgres psql -U slotreminder -d slotreminder -c "SELECT (SELECT count(*) FROM evaluations e WHERE NOT EXISTS (SELECT 1 FROM evaluation_participants p JOIN users u ON u.id = p.intra_user_id WHERE p.evaluation_id = e.id)) AS orphan_evaluations, (SELECT count(*) FROM intra_users iu WHERE NOT EXISTS (SELECT 1 FROM users u WHERE u.id = iu.id) AND NOT EXISTS (SELECT 1 FROM evaluation_participants p WHERE p.intra_user_id = iu.id)) AS unreferenced_profiles"
```

  기대: 첫 실행 뒤 둘 다 0이거나, 0이 아니면 그 줄의 `last_seen_at`·`synced_at`이 한 시간 안(다음 날 실행에서 지워진다).
- [ ] ICS: 구독 중인 캘린더 앱에서 피드 이름이 "Telecadeta"로 바뀌는지(다음 새로고침 뒤).
- [ ] 맥: 다음 월요일 `~/Backups/slotreminder/fetch.log`에 `fetched …`, 사본이 8개를 넘는 주부터 `removed …`.

### logtime-mirror 배포 뒤 확인 (2026-10-13, §6-16)

마이그레이션 00009(`campuses`, `logtime_days`, `sync_states` 컬럼 셋)가 있다. 기본은 꺼져 있으므로 배포만으로는 데모 계정(시드된 이달 치, 항상 `enabled: true`) 말고는 달라지지 않는다. 절차는 `docs/deploy.md` §11: 먼저 운영자 계정만 파일럿으로, 전체는 처리방침 시행일 2026-10-22 이후 iOS 1.1 출시에 맞춰.

**2026-10-14 파일럿 결과**: 운영자 계정의 10/8 5.50h, 10/9 12.90h가 인트라 프로필의 로그타임 달력과 일치했고, 캠퍼스 시간대의 날 기준이 확인됐다(§6-16 (b)). 12.90h는 경산의 하루 상한 12시간을 넘는 실제 사례라 `logtime-daily-cap`(§6-17)으로 이어졌다.

- [ ] PR 머지 → CI `image` 잡 → VM에서 `docker compose pull && docker compose up -d` → `docker compose ps`에서 `migrate: exited (0)`(`current version: 9`), `app: healthy`. 로그인·동기화·알림이 전과 같은지(`"msg":"sync"` 줄에 `logtime_call=false`).
- [ ] 파일럿 켜기: `.env`에 `LOGTIME_PILOT_LOGINS=<운영자 42 로그인>`, `LOGTIME_BASELINES=69:40/80,-1:40/80` → `docker compose up -d app` → 시작 로그 `worker started`에 `logtime=false`, `logtime_pilots=1`. 다른 계정의 `"msg":"sync"` 줄은 `logtime_call=false` 그대로.
- [ ] 첫 동기화 로그(운영 로그는 JSON):

```sh
docker compose logs --since 10m app | grep -E '"msg":"sync(: campus learned from /v2/me)?"'
```

  기대: 옛 계정은 `campus learned from /v2/me` 한 줄 뒤 `"msg":"sync"`에 `logtime_call=true`, `logtime_days`가 이달 날 수 안팎. 다음 동기화부터 한 시간 안에는 `logtime_call=false`. 경고 `locations failed, logtime postponed`가 반복되면 `err`를 본다(403이면 42 앱 스코프 문제).
- [x] API(2026-10-14 확인: 운영자 계정의 10/8 5.50h, 10/9 12.90h가 인트라 달력과 일치, 캠퍼스 시간대 날짜 기준 확인됨):

```sh
curl -s https://api.slotremind.com/v1/me/logtime -H 'authorization: Bearer <session_token>'   # 붙여넣을 때 토큰은 지운다
```

  기대(운영자 세션): `enabled: true`, `time_zone: "Asia/Seoul"`, `as_of`가 방금, `baseline_hours: [40, 80]`, `days`가 이달 날짜별 초. 인트라 프로필의 로그타임 달력과 **날짜별로** 대조한다(허용 오차 몇 분; 오늘은 접속 중 세션만큼 차이). 하루 이상 어긋나는 날이 있으면 §6-16(b). 파일럿이 아닌 계정의 세션으로는 `enabled: false`, `days: []`.
- [ ] 데모: `POST /v1/auth/demo`로 받은 세션으로 같은 요청 → `enabled: true`, `baseline_hours: [40, 80]`(합성 캠퍼스 `-1`), `days`가 이달 1일부터 오늘까지의 시드 값, `as_of`가 요청 시각.
- [ ] DB(VM, `~/slotreminder`에서; 출력에 다른 학생 로그인은 없다):

```sh
docker compose exec -T postgres psql -U slotreminder -d slotreminder -c "SELECT (SELECT count(*) FROM campuses) AS campuses, (SELECT count(DISTINCT user_id) FROM logtime_days) AS users_with_logtime, (SELECT count(*) FROM sync_states WHERE logtime_synced_at IS NULL) AS unread"
```

  기대: `campuses` ≥ 1, `unread`는 한 시간 뒤 0.
- [ ] 앱 포그라운드 경로: 앱(또는 `curl -X POST …/v1/me/sync`)으로 동기화를 청한 뒤 15분 안에 두 번째 요청을 보내도 `logtime_call`이 한 번만 서는지.
- [ ] 개인정보 처리방침: `/privacy`의 시행일이 두 언어 모두 2026년 10월 22일이고(시험 개정과 합쳐 10/20에서 미뤘다), 그 아래 개정 안내 줄(1·2·3·4항, 그 전까지는 10/12 판)과 1항의 접속 시간·시험 신청 항목이 보이는지.
- [ ] 전체 켜기(2026-10-22 이후, iOS 1.1 출시에 맞춰): `.env`에 `LOGTIME_ENABLED=true` → `docker compose up -d app` → `worker started`에 `logtime=true` → 한 시간 안에 다른 계정의 `"msg":"sync"` 줄에도 `logtime_call=true`, DB 질의의 `unread`가 0. 그러면 §6-16을 지운다.

### logtime-daily-cap 배포 뒤 확인 (2026-10-14, §6-17)

마이그레이션은 없다. 상한은 `.env`에 없으면 어느 캠퍼스에도 걸리지 않으므로(`daily_cap_hours: null`, `counted_seconds` = `total_seconds`) 배포만으로는 응답에 필드 셋이 늘 뿐이다. 절차는 `docs/deploy.md` §11.

- [ ] PR 머지 → CI `image` 잡 → VM에서 `docker compose pull && docker compose up -d` → `app: healthy`(`migrate`는 그대로 버전 9).
- [ ] `.env`에 `LOGTIME_DAILY_CAP_HOURS=69:12,-1:12` → `docker compose up -d app`.
- [ ] API(운영자 세션; 붙여넣을 때 토큰은 지운다):

```sh
curl -s https://api.slotremind.com/v1/me/logtime -H 'authorization: Bearer <session_token>'
```

  기대: `daily_cap_hours: 12`. 10/9는 `seconds` 46440(12.90h) 그대로에 `counted_seconds` 43200, 10/8은 둘 다 19800(5.50h). 달의 `counted_seconds`는 `total_seconds`보다 12시간을 넘긴 날의 초과분만큼(10/9 기준 3240) 작고, 12시간을 안 넘는 날은 둘이 같다.
- [ ] 데모: `docker compose exec app /slotreminder seed-demo`(심사 기간 cron이 매일 KST 16:00에도 돈다) 뒤 `POST /v1/auth/demo` 세션으로 같은 요청 → `daily_cap_hours: 12`, 오늘 전 가장 가까운 일요일 아닌 날이 `seconds` 48600·`counted_seconds` 43200(1일, 또는 1일이 일요일인 2일에는 없음), 나머지 날은 둘이 같다.
- [ ] 상한을 지운 `.env`로 올리면(`LOGTIME_DAILY_CAP_HOURS` 줄 삭제 → `up -d app`) `daily_cap_hours: null`, `counted_seconds` = `total_seconds`; 확인했으면 다시 넣는다. 다른 캠퍼스 계정이 생기면 그 계정은 상한 줄이 있어도 null.
- [ ] 끝나면 §6-17을 지운다.

### exam-mirror 배포 뒤 확인 (2026-10-14, §6-18)

마이그레이션 00010(`exams`, `exam_registrations`, `sync_states` 컬럼 둘, 알림 kind 셋)이 있다. 기본은 꺼져 있으므로 배포만으로는 데모 계정(시드된 시험, 항상 `enabled: true`) 말고는 달라지지 않는다. 절차는 `docs/deploy.md` §12: 먼저 운영자 계정만 파일럿으로, 전체는 처리방침 시행일 2026-10-22 이후 iOS 1.1 출시에 맞춰. 추가 비밀은 없다(앱 토큰은 기존 `INTRA_CLIENT_ID`·`INTRA_CLIENT_SECRET`으로 받는다).

- [ ] PR 머지 → CI `image` 잡 → VM에서 `docker compose pull && docker compose up -d` → `docker compose ps`에서 `migrate: exited (0)`(`current version: 10`), `app: healthy`. 로그인·동기화·알림이 전과 같은지(`"msg":"sync"` 줄에 `exams_call=false`).
- [ ] 파일럿 켜기: `.env`에 `EXAMS_PILOT_LOGINS=<운영자 42 로그인>` → `docker compose up -d app` → 시작 로그 `worker started`에 `exams=false`, `exam_pilots=1`. 다른 계정의 `"msg":"sync"` 줄은 `exams_call=false` 그대로.
- [ ] 첫 동기화 로그(운영 로그는 JSON):

```sh
docker compose logs --since 10m app | grep -E '"msg":"sync(: exams failed, mirror postponed|: exam objects without a usable session skipped)?"'
```

  기대: 파일럿 계정의 `"msg":"sync"`에 `exams_call=true`, `exams`가 인트라 "Exams" 페이지의 신청 수(지난 하루~앞 60일). 다음 동기화부터 여섯 시간 안에는 `exams_call=false`. `exams failed, mirror postponed`가 있으면 `status`를 본다: 403이면 42가 앱 토큰의 시험 읽기를 막은 것이고(동기화는 정상이어야 한다), 401이 거듭되면 앱 토큰 재발급이 거부된 것(클라이언트 시크릿 만료 의심, §5). `objects … skipped`가 있으면 실제 응답 모양이 픽스처 가정과 다른 것(§6-18 (c)): 그 객체 키를 `tools/intra-probe` 캡처로 받아 디코더를 고친다.
- [ ] API(운영자 세션; 붙여넣을 때 토큰은 지운다):

```sh
curl -s "https://api.slotremind.com/v1/me/exams?from=$(date -u +%Y-%m-%dT00:00:00Z)&to=$(date -u -v+60d +%Y-%m-%dT00:00:00Z)" -H 'authorization: Bearer <session_token>'
```

  기대: `enabled: true`, `as_of`가 방금, `items`가 인트라 Exams 페이지의 신청과 일치(이름·`begin_at`·`end_at`·`location`·`campus_id` 69), 시험 시간에 슬롯을 열어 두었으면 `open_slot_windows`에 그 창, 시간표와 겹치면 `conflicts`. 파일럿이 아닌 계정의 세션으로는 `enabled: false`, `items: []`, `as_of: null`.
- [ ] 데모: `docker compose exec app /slotreminder seed-demo` 뒤 `POST /v1/auth/demo` 세션으로 같은 요청 → `enabled: true`, `as_of`가 요청 시각, `items`에 다음 날 15:00~18:00 KST `Exam Rank 02`(`campus_id` -1), `conflicts`에 Dentist(치과), `open_slot_windows`에 16:00~18:00 창.
- [ ] 알림(운영자 계정에 1.1 개발 빌드 기기가 `PUT /me/devices`로 등록돼 있을 때만; 1.0만 있으면 아무것도 없어야 한다):

```sh
docker compose logs --since 10m app | grep '"msg":"notify: planned"'
docker compose exec -T postgres psql -U slotreminder -d slotreminder -c "SELECT kind, status, count(*) FROM notifications WHERE kind LIKE 'exam_%' GROUP BY 1, 2 ORDER BY 1, 2"
```

  기대: `notify: planned` 줄에 `exam_notices=true`; 신청한 시험마다 `exam_reminder`(리드 수만큼, 7일 안의 시험만)가 `pending`, 시험 시간에 슬롯을 열어 두었으면 `exam_slot_open`이 곧 `sent`(실기기에 "시험 시간에 열린 슬롯" 푸시), 시간표와 겹치면 `exam_conflict`. 인트라에서 신청을 취소하면 다음 읽기(최대 6시간, 앱에서 동기화를 청하면 15분) 뒤 `exam_registrations`에서 줄이 빠지고 `notify: planned`의 `cancelled_exams`가 0이 아니며 그 행들이 `cancelled`. 14일 안에 1.0 기기로 연 계정에는 1.1 기기가 함께 등록돼 있어도 `exam_%` 행이 한 줄도 없어야 한다. 데모 계정(`user_id = -1`)에는 `DEMO_EXAM_NOTICES`를 켜기 전까지 기기와 무관하게 `exam_%` 행이 없어야 한다.
- [ ] DB(VM, `~/slotreminder`에서; 출력에 다른 학생 로그인은 없다):

```sh
docker compose exec -T postgres psql -U slotreminder -d slotreminder -c "SELECT (SELECT count(*) FROM exams) AS exams, (SELECT count(*) FROM exam_registrations) AS registrations, (SELECT count(*) FROM sync_states WHERE exams_synced_at IS NOT NULL) AS read_users, (SELECT count(*) FROM sync_states WHERE exams_synced_at IS NULL AND exams_attempted_at IS NOT NULL) AS failed_users"
```

  기대: `registrations`가 파일럿의 신청 수(+ 데모 1), `failed_users` 0(0이 아니면 위 경고 로그의 `status`).
- [ ] 앱 포그라운드 경로: 앱(또는 `curl -X POST …/v1/me/sync`)으로 동기화를 청한 뒤 15분 안에 두 번째 요청을 보내도 `exams_call`이 한 번만 서는지.
- [ ] 정리 작업(시작 1분 뒤 첫 실행): `docker compose logs --since 5m app | grep '"msg":"cleanup"'` 줄에 `exams` 필드가 있다(끝난 지 7일이 지난 시험이 생기면 그 수).
- [ ] 개인정보 처리방침: `/privacy`의 시행일이 두 언어 모두 2026년 10월 22일이고, 개정 안내 줄에 접속 시간과 시험 신청 항목이, 1항에 "이용자를 대신해 42에서 받아 오는 시험 신청 정보"가, 3항에 "시험이 끝난 뒤 7일"이 보이는지.
- [ ] 전체 켜기(2026-10-22 이후, iOS 1.1 출시에 맞춰): `.env`에 `EXAMS_ENABLED=true` → `docker compose up -d app` → `worker started`에 `exams=true` → 여섯 시간 안에 다른 계정의 `"msg":"sync"` 줄에도 `exams_call=true`, DB 질의의 `failed_users`가 0. 그러면 §6-18을 지운다.

### pre-submission 배포 뒤 확인 (2026-10-17, 심사 동결 해제 뒤)

브랜치 `pre-submission`(마이그레이션 없음). 1.0 App Store 심사가 끝날 때까지 운영 서버에는 배포하지 않는다.

- [ ] PR 머지 → CI `image` 잡 → VM에서 `docker compose pull && docker compose up -d` → `app: healthy`.
- [ ] 데모: `POST /v1/auth/demo` 세션으로 `GET /v1/me`에 `campus_id`가 없는지(`is_demo: true`), 두 앱의 설정 화면에 "캠퍼스 -1"이 안 보이는지. 운영자 계정에는 `campus_id: 69` 그대로.
- [ ] 경보 스크립트 교체: 맥에서 `scp deploy/check-sync.sh azureuser@api.slotremind.com:~/slotreminder/` 뒤 VM에서 `~/slotreminder/check-sync.sh; echo $?` → 출력 없이 0. 다음 cron 회차의 `check-sync.log`도 조용한지.
- [ ] 42 클라이언트 시크릿 28일 교체 알림을 달력에 넣었는지(deploy.md §2), 운영 `.env`에 `LOGTIME_*`·`EXAMS_*`·`DEMO_EXAM_NOTICES` 줄이 `deploy/.env.example`과 같은 이름으로 있는지.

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
4. 단계 브랜치에서 테스트가 초록이면 Claude가 커밋·푸시하고, PR·머지는 사용자가 한다(`CLAUDE.md`). 메시지는 영어 한 줄, AI 트레일러 없이.
5. 붙여넣은 로그·응답에 토큰·세션·다른 학생 로그인이 있으면 지우고 보내도록 안내한다.
