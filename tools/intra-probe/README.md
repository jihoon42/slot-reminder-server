# intra-probe

`docs/data-model.md` 9절의 42 API 가정을 본인 계정으로 실제 확인하는 CLI. 표준 라이브러리만 쓴다.

## 준비

1. 인트라 → Settings → API → *Register a new app*. Redirect URI에 `http://localhost:8484/callback`을 넣는다(다른 포트를 쓰면 `-redirect`도 같이 바꾼다). Scopes는 "Access the user public data"(기본)에 더해 **"Manage teams, slots and all projects related stuff"**를 켠다 — `/v2/me/slots`는 이 `projects` 스코프가 없으면 403을 돌려준다(2026-09-14 확인). 프로브 기본값도 `-scope "public projects"`다.
2. 발급된 UID / SECRET을 환경변수로:

```sh
export INTRA_CLIENT_ID=...
export INTRA_CLIENT_SECRET=...
```

## 실행

```sh
go run ./tools/intra-probe            # 브라우저가 열리고 로그인하면 수집 시작
go run ./tools/intra-probe -no-browser   # URL만 출력 (원격 셸 등)
go run ./tools/intra-probe -from probe-out   # 저장된 응답으로 판정만 다시
```

호출은 600 ms 간격(2 req/s 제한)이고 전부 합쳐 70회 안팎(기본 20회 + 아래 탐색 12~14의 프로젝트 수만큼)이라 시간당 예산에 영향이 없다. 마지막에 refresh_token 갱신을 한 번 해 보는데, 이때 **처음 받은 액세스 토큰이 무효화될 수 있다**(그게 확인 항목 중 하나다). 원치 않으면 `-skip-refresh`.

4차 실행(탐색 12~14 포함)은 이렇게 돌린다:

```sh
go run ./tools/intra-probe -out probe-out-1009 -skip-refresh
```

## 탐색 항목 12~14 (`explore.go`)

1~11은 데이터 모델의 가정을 판정하고, 12~14는 아직 미러하지 않는 정보를 API 로 받을 수 있는지 **탐색**한다(동기화 코드는 건드리지 않는다). 응답은 `raw/scale_<id>.json`, `raw/evaluation_<id>.json`, `raw/project_scales_<id>.json`, `raw/users_events.json`, `raw/me_events.json`, `raw/event_<id>.json`, `raw/users_exams.json`, `raw/campus_exams.json` 으로 저장된다.

| # | 묻는 것 | 호출 |
|---|---|---|
| 12 | 평가자 쪽 예정 평가는 `team` 이 없어 프로젝트를 모른다(`scale.name` 은 "scale 6.3" 같은 버전 이름). `scale.id` 로 프로젝트를 알아낼 수 있나 | 예정 `scale_team` 의 scale 마다 `GET /v2/scales/:id` · `GET /v2/evaluations/:evaluation_id`(상태·키 목록·프로젝트를 가리키는 키). `/v2/me` 의 `projects_users` 프로젝트 전부에 `GET /v2/projects/:id/scales`(첫 호출이 401/403 이면 중단)를 불러 예정 scale 이 어느 프로젝트 목록에 있는지 판정("scale <id> → <slug>" / "어느 프로젝트에도 없음" / 403). 완료 평가(`users/:id/scale_teams`)에서 (scale.id, team.project_id) 쌍을 세어 수확 가능한 대응 수와 예정 scale 포함 여부, 목록과의 교차 검증 |
| 13 | 사용자가 구독한 42 이벤트 | `GET /v2/users/:id/events?range[begin_at]=now-7d,now+60d`, `GET /v2/me/events`(같은 range), 첫 이벤트의 `GET /v2/events/:id` — 상태, 개수, 키 목록, `kind` 분포, `begin_at`/`end_at` 유무, 이름 목록(캠퍼스 공개 행사) |
| 14 | 시험 일정·구독 여부 | `GET /v2/users/:id/exams`, `GET /v2/exams?filter[campus_id]=<primary campus>&range[begin_at]=now,now+60d` — 상태, 개수, 키 목록, 구독을 알 수 있는 키(`subscri*`/`user*`/`register*`), 두 목록의 교집합 |

판정: 12 는 예정 scale 전부의 프로젝트를 어느 경로로든 알 수 있으면 OK, 일부만이면 DIFFERS, 예정 평가가 없으면 UNKNOWN. 13·14 는 `users/:id/*` 가 200 이면 OK, 거부되면 DIFFERS.

## 결과

- `probe-out/report.md` — 항목별 판정(OK / DIFFERS / UNKNOWN / MANUAL)과 근거. **로그인은 적지 않는다**(`corrector=(login)` 처럼 가림)이라 그대로 붙여 넣어도 된다.
- `probe-out/raw/*.json` — 원본 응답. **다른 사람의 로그인이 들어 있으니 커밋하지 말 것**(루트 `.gitignore`에 포함). 나중에 intra 클라이언트 패키지의 테스트 픽스처로 재사용한다.
- `probe-out/capture.json` — 메타데이터. 토큰 자체는 저장하지 않는다.

리포트 1번에 `status 403`이 찍히면 토큰에 `projects` 스코프가 없는 것이다. 인트라 앱 설정에서 "Manage teams, slots and all projects related stuff"가 켜져 있는지 확인하고 다시 돌린다(앱 설정을 바꾸면 Authorize 화면이 다시 뜬다).

**확인됨(2026-10-08, 예정 평가 2건이 있을 때 3차 실행)**: 두 계열은 완료 여부로 갈린다. `/v2/me/scale_teams`(파라미터 없음, `filter[future]=true` 모두)는 **예정(미완료) 평가만** 돌려준다(2건, 지난 1년 `range`로 물으면 0건). `/v2/users/:id/scale_teams?range[begin_at]=…`는 범위가 앞으로 30일을 덮어도 **완료된(filled) 평가만** 돌려준다(42건, 예정 2건은 빠짐). 예정 평가를 corrector 쪽에서 보면 `team` 키 자체가 없고 `correcteds`는 `"invisible"`, `flag.name`에는 기본값 "Ok"가 들어 있다(`filled_at`은 null). `scale.duration`에는 900(15분)도 있다. 그래서 서버 동기화는 `me/scale_teams`로 예정분을, `users/:id/scale_teams`로 완료분을 받는다(`docs/data-model.md` §5). `/v2/scale_teams/:id` 단건 조회는 학생 토큰으로 403.

**확인됨(2026-10-08, 4차 실행 `probe-out-1009`, 탐색 12~14)**: 학생 토큰으로 `/v2/scales/:id`, `/v2/evaluations/:id`, `/v2/projects/:id/scales`, `/v2/users/:id/exams`, `/v2/exams`는 전부 403이다. 예정 평가의 프로젝트는 완료 객체에서 수확한 (scale.id → project_id) 대응(14쌍)으로만 알 수 있고, 처음 보는 scale(67240)은 모른다. `/v2/users/:id/events?range[begin_at]=…`는 구독 이벤트를 준다(`/v2/me/events`는 404). 자세한 건 `docs/data-model.md` §9의 12~14.

UNKNOWN이 나오면 대개 데이터가 없어서다: 슬롯을 하나 열어 두고, 가능하면 누가 예약한 상태에서(또는 내가 남의 슬롯을 예약한 상태에서) 다시 돌리면 2·3번 항목이 판정된다.
