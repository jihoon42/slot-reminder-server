# CLAUDE.md — slot-reminder-server 작업 지침

42 평가 슬롯 리마인더의 Go 서버. 42 인트라의 평가·슬롯을 미러링해 개인 시간표 옆에 놓고 알림을 보낸다. **처음이면 `docs/handover.md`를 먼저 읽는다** — 현재 상태, 검증된 것, 남은 일이 거기 있다.

## 문서 지도

| 파일 | 역할 |
|---|---|
| `docs/handover.md` | 인수인계: 상태, 실행법, 비밀 목록, 다음 단계 체크리스트 |
| `docs/deploy.md` | 배포 런북: VM 준비, 첫 배포, 업데이트·롤백, 백업·복구, 경보, APNs 키(§9). 파일은 `deploy/`, 이미지는 `Dockerfile` + CI `image` 잡 |
| `docs/architecture.md` | 설계의 원천. 패키지 경계(§4), 핵심 흐름(§5), 설정(§8), 테스트 전략(§11), 결정(§12), **구현 순서(§13)** |
| `docs/data-model.md` | 스키마와 규칙(시간 처리 §4, 동기화 §5, 알림 dedupe 키 §6) |
| `api/openapi.yaml` | API 계약. 서버 인터페이스(`internal/apigen`)와 앱 클라이언트를 여기서 생성 |
| `README.md` | 처음 한 번 세팅, 코드 생성, 검사, 가짜 42로 돌리기 |

코드를 바꾸면 해당 문서 절도 같이 고친다(설계와 코드가 어긋나면 문서를 코드에 맞춘다). 생성물(`internal/dbgen`, `internal/apigen`)은 커밋한다.

## 작업 규칙 (사용자와 합의된 것)

- 답변은 **한국어**. 설명은 순서대로, 짧게. 명령은 그대로 복사해 실행할 수 있게 코드 블록으로.
- 브랜치·커밋: 작업은 `step<N>-<주제>` 같은 브랜치에서 한다. `make check`·`make test-db`가 초록이면 **Claude가 커밋하고 푸시한다**(논리 단위마다 하나). `main`에 직접 푸시하지 않는다. PR을 열고 CI를 보고 머지하는 것은 사용자가 하되, 부탁하면 Claude가 PR을 열거나 머지된 브랜치를 지운다. 커밋 메시지는 영어 한 줄, 명령형(`Add …`, `Fix …`). **`Co-Authored-By`·`Claude-Session` 등 AI 트레일러는 커밋에도 PR 본문에도 넣지 않는다.** AI 사용 공개는 README처럼 과제가 요구하는 자리에만.
- **절대 커밋하지 않는다**: `.env`(비밀), `probe-out/`(다른 학생들의 실제 데이터). 둘 다 `.gitignore`에 있다. 픽스처는 `scripts/anonymize_probe.py`로 익명화한 것만.
- 토큰·세션·클라이언트 시크릿·다른 학생 로그인은 로그·문서·채팅에 절대 남기지 않는다. 사용자에게 출력 붙여넣기를 부탁할 때는 **어느 값을 지우고 보내야 하는지 매번 명시**한다(예: "`session_token` 값은 지우고, `msg=sync` 줄만").
- 코드는 엄격하게: 순수 함수는 테이블 테스트, DB를 만지는 것은 실제 PostgreSQL 통합 테스트(`internal/testdb`), 외부 API는 가짜 서버(`httptest`)로. 에러 문자열에 비밀이 들어가지 않게.
- 새 의존성은 신중히. 42 클라이언트·APNs·FCM은 표준 라이브러리로 만들었다. 꼭 필요하면 `make vendor`(`go mod tidy && go mod vendor`)까지 하고 `vendor/`는 커밋하지 않는다(`.gitignore`).

## 명령

```sh
make db-up          # docker compose postgres:16 (slotreminder + slotreminder_test)
set -a; source .env; set +a
make build          # ./bin/slotreminder
make check          # vet + 단위 테스트 + 스펙 lint (DB 없이)
make test-db        # TEST_DATABASE_URL 로 DB 통합 테스트까지 (테스트마다 전용 DB 생성 → CREATEDB 권한)
make generate       # sqlc generate + go tool oapi-codegen (스키마·쿼리·스펙 바꿨을 때)
./bin/slotreminder migrate up | serve | worker | seed-demo | healthcheck
go run ./tools/fake-intra   # 가짜 42 API (:8484), INTRA_BASE_URL=http://localhost:8484 로 서버 연결
make demo-local             # 42 없이 전체 스택을 Docker로(Postgres·가짜 42·마이그레이션·데모 시드·서버, docker-compose.demo.yml) + curl 점검; make demo-local-down 으로 정리
docker build -t slotreminder .                       # 배포 이미지(distroless); CI가 GHCR에 올린다
cd deploy && docker compose config                   # 운영 스택 검증 (.env 필요; 절차는 docs/deploy.md)
```

- Go 1.26, `GOFLAGS=-mod=vendor`(Makefile이 잡는다). sqlc는 **1.31.1 고정**(CI와 같아야 생성물이 일치). oapi-codegen은 `go tool`로 vendor에서 돈다.
- CI(`.github/workflows/ci.yml`): vet, 테스트(DB 포함), 마이그레이션 up→reset→up, `sqlc compile`, 생성 코드 최신 여부, redocly lint. 푸시 뒤 Actions를 확인한다.

## 코드 규칙

- 의존 방향은 `docs/architecture.md` §4. `api`는 `syncer`를 모르고 `syncer`는 `api`를 모른다(통로는 DB). 알림 계획(`notify.Plan`), 병합(`schedule`)은 DB·시계를 모르는 순수 함수.
- sqlc 쿼리는 `sqlc.arg`/`sqlc.narg`를 쓰고, 파라미터 타입이 애매하면 `::type`을 명시한다. nullable 컬럼에 대한 `sqlc.arg`는 포인터가 되므로 non-null이어야 하면 `::bigint` 같은 캐스트를 붙인다. 뷰·집계 컬럼도 캐스트로 타입을 고정한다(`begin_at::timestamptz`).
- pgx는 파라미터가 있는 다중 문장 `Exec`를 못 한다 — 문장을 나눈다. `$1`을 두 번 쓰면 캐스트로 타입을 알려 준다.
- 모든 `/me/*` 쿼리에 `user_id = <principal>`이 박혀 있어야 한다(소유권을 핸들러 논리에 맡기지 않는다).
- API 응답의 시각은 UTC(`utc()` 헬퍼, DB 세션 시간대도 UTC). 사용자 시간대는 문구 렌더링(알림)과 시간표 펼치기에만 쓴다.
- 새 엔드포인트: 스펙 → `make generate` → 핸들러 + DB 테스트(컴파일러가 `StrictServerInterface`에 빠진 메서드를 알려 준다; 37개 전부 구현돼 stub 파일은 없다).
- 42 **앱 토큰**(client_credentials, `intra.Client.App()`)은 시험 목록 하나를 위해서만 있고, 동기화 중인 사용자 본인의 42 id로만 부른다(남의 데이터도 읽히는 권한이다). 다른 용도로 넓히지 않는다.
- 에러는 `*HTTPError`로 돌려주고 렌더링은 `responseErrorHandler`가 한다. 알 수 없는 에러는 500 + 로그(요청 id).

## 현재 상태 (자세한 건 docs/handover.md)

architecture.md §13의 1–8 완료: 골격, `intra`, `auth`, `syncer`, `notify`(+APNs·FCM 어댑터), `schedule` + 아젠다·시간표·일정·기기·설정·알림 API, `ics` + 피드 API(35/35), `seed-demo`(`internal/demo`), 정리 작업(`internal/cleanup`, 워커 고루틴). §13-9 배포는 VM + Docker Compose로 결정하고 `Dockerfile`·CI 이미지 잡·`deploy/`·`docs/deploy.md`까지 준비됐다(로컬에서 스택 기동·백업·복구 연습 완료). 남은 것: **VM·도메인 준비와 첫 배포**(handover §7), 실제 캘린더 앱에서 ICS 구독 확인. 2026-10-08 `fix-upcoming-evals`(마이그레이션 6, 동기화 호출 A·B·C — data-model §5), 2026-10-09 `scale-projects`(마이그레이션 7, `scale_projects` 수확 + 이력 호출 D — data-model §5, §9-12)와 `fix-harvest-nonfatal`(마이그레이션 8, D 실패가 동기화를 막지 않게: 경고 로그만, `scales_harvest_attempted_at`으로 하루 한 번 재시도, 수확 전용 느슨한 디코더 `decodeScalePairs`)는 머지 뒤 재배포·확인 대기(handover §6-12·13). 2026-10-11 `fix-notify-render`(마이그레이션 없음: 보내기 직전 렌더링 `notify/render.go`·`refresh.go` — architecture §5.4 표 —, 닫힌 창의 대기 행 취소, 슬롯 리마인더 문구)도 머지 뒤 재배포·확인 대기(handover §6-14). 2026-10-11 `release-prep`(App Store 제출용, 기준 `../ios/docs/release.md` §6; 마이그레이션 없음): `/privacy`·`/support`를 앱이 임베드 서빙(`internal/api/site/`, Caddy는 그대로), 데모 `DELETE /me`는 재시드 + 그 세션만 폐기(`api.Deps.DemoReset`), 정리 작업에 고아 `evaluations`·`intra_users` 삭제(1시간 유예), 맥 백업 사본 8개 보존, 심사 기간 매일 KST 16:00 `seed-demo` cron(deploy.md §8), 사용자에게 보이는 이름 Telecadeta(ICS·PRODID·로그인 오류 페이지; roadmap §6) — 머지 뒤 재배포·확인 대기(handover §6-15). 2026-10-13 `logtime-mirror`(마이그레이션 9: `campuses`·`logtime_days`·`sync_states` 컬럼 셋; 동기화 단계 E는 켜진 계정(데모 항상, `LOGTIME_PILOT_LOGINS`, 전원은 `LOGTIME_ENABLED`)에 시간당 1회, 실패해도 동기화는 정상 마감; `GET /me/logtime`, 기준치 `LOGTIME_BASELINES=69:40/80`(기본값 없음); 처리방침에 접속 시간 항목, 시행일은 10/20에서 시험 개정과 합쳐 **2026-10-22**로)는 머지 뒤 재배포·파일럿 확인 대기, 전체 켜기는 시행일 이후 iOS 1.1에 맞춰(handover §6-16, deploy.md §11). 2026-10-14 `logtime-daily-cap`(마이그레이션 없음): 하루 상한 `LOGTIME_DAILY_CAP_HOURS=69:12,-1:12`(캠퍼스별, 읽을 때만 적용, 저장은 원값)로 `GET /me/logtime`에 `daily_cap_hours`·`counted_seconds`(날짜별·달)를 더하고 데모 시드에 13.5시간 날 하나; 머지 뒤 재배포·확인 대기(handover §6-17). 2026-10-14 `exam-mirror`(마이그레이션 10: `exams`·`exam_registrations`·`sync_states` 컬럼 둘·알림 kind 셋): 학생 토큰으로는 403인 시험을 **앱 토큰**(client_credentials, 본인 id로만)으로 읽는 동기화 단계 F(켜진 계정만: 데모 항상, `EXAMS_PILOT_LOGINS`, 전원은 `EXAMS_ENABLED`; 6시간에 1회, 앱이 청하면 15분; 403이 반복돼도 동기화는 정상), `GET /me/exams?from&to`(아젠다에는 섞지 않는다: iOS 1.0이 모르는 종류에 깨진다), 알림 `exam_reminder`(평가 리드 재사용)·`exam_conflict`·`exam_slot_open`(최근 14일 안에 본 기기가 전부 앱 1.1.0 이상인 계정에만, `notify/versions.go`; 데모 계정은 `DEMO_EXAM_NOTICES`가 켜질 때만), 데모에 다음 날 15~18시 시험, 처리방침 개정(접속 시간 + 시험 신청, 시행일 2026-10-22); 머지 뒤 재배포·파일럿 확인 대기(handover §6-18, deploy.md §12). 운영 로그는 JSON이라 grep은 `'"msg":"sync'` 꼴로. iOS 앱은 `../ios`(1.0 제출 준비, `../ios/docs/release.md`), Android 앱은 아직 없다(APNs 키는 2026-10-09 운영 `.env`에 설정 — deploy.md §9, Key ID는 문서에 안 적는다; FCM 키는 없음). `deploy/.env`·`deploy/backups/`는 커밋 금지(`.gitignore`). 2026-10-17 `pre-submission`(마이그레이션 없음, 1.0 심사 동결로 배포 보류, handover §7): 개인정보 점검 결과(handover §5), 로그타임 테스트를 캠퍼스 날짜에 고정(KST 00:30~01:00 CI 깨짐), `deploy/.env.example`에 `LOGTIME_*`·`EXAMS_*`·`DEMO_EXAM_NOTICES`, 데모 `/me`의 `campus_id` 생략, `check-sync.sh`에 3시간 성공 없음 경보와 42 시크릿 28일 교체(deploy.md §2·§7·§10), 심사위원용 로컬 데모 스택 `make demo-local`(README "로컬에서 돌려 보기").
