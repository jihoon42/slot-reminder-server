# 42 슬롯 리마인더 — 데이터 모델 v0.1

작성일: 2026-09-14 · 대상: PostgreSQL 16 · 마이그레이션: goose · 쿼리: sqlc + pgx

## 1. 범위와 전제

이 문서는 서버 DB 스키마의 첫 판이다. 이번 세션에서 확정한 전제는 다음과 같다.

| 항목 | 결정 |
|---|---|
| 42 슬롯 조작 | **읽기 전용**. 슬롯 열기/닫기는 인트라에서 하고, 앱은 42의 슬롯·평가 상태를 미러링해 보여주고 알림만 보낸다. |
| 고정 시간표 | **주간 반복 블록 + 일회성 일정**. 날짜별 예외(휴강 등)는 이번 판에 없다. |
| 알림 | 최우선 기능. 서버가 예약 시각을 계산해 APNs/FCM으로 푸시. |
| 클라이언트 | iOS·Android 네이티브 + ICS 피드(외부 캘린더 앱). |
| 인증 | 42 OAuth(authorization code) → 서버가 토큰 보관, 앱과는 자체 세션. |
| 데모 모드 | App Store 심사용 데모 계정을 스키마 수준에서 허용 (음수 intra id). |
| 대상 캠퍼스·언어 | 42 전체 캠퍼스가 대상(경산에서 시작). 시간대는 캠퍼스 `time_zone`, 언어(`users.locale`, ko/en/fr/pt)는 캠퍼스 `language`로 초기화하고 사용자가 바꿀 수 있다. 서버가 만드는 문구(알림, ICS)만 이 언어를 쓰고, 앱 UI 언어는 앱이 정한다. |

42 API 쪽 확인된 사실: 레이트 리밋은 **애플리케이션당 2 req/s, 1,200 req/h**(사용자 토큰별이 아님), 액세스 토큰 만료 7,200초, web application flow에서는 `refresh_token`이 내려온다. 페이지 크기 최대 100.

프로브(2026-09-14, 본인 계정)로 추가 확인된 것: **`/v2/me/slots`는 `projects` 스코프가 없으면 403**("Insufficient scope … [projects]") — 읽기 전용 앱이어도 42 앱 등록과 authorize 요청에 `public projects`가 필요하고, 동의 화면에는 "Manage teams, slots and all projects related stuff"가 표시된다. refresh 시 **옛 액세스 토큰은 즉시 무효화되고 리프레시 토큰도 회전**한다. 응답 헤더에 `X-Hourly-Ratelimit-Limit/Remaining`, `X-Secondly-Ratelimit-Limit/Remaining`, `X-Total/X-Page/X-Per-Page`가 온다. `/v2/me`에는 `campus[].time_zone`, `campus[].language.identifier`, `campus_users[].is_primary`, `projects_users[].project{id,name,slug}`가 있다(그리고 email·phone·wallet 등 우리가 저장하지 않을 개인정보도 함께 온다 — 클라이언트 경계에서 버린다).

## 2. 한눈에 보기

23개 테이블 + 뷰 2개. 다섯 묶음으로 나뉜다.

```mermaid
erDiagram
    intra_users ||--o| users : "앱 가입"
    intra_users ||--o{ evaluation_participants : "참여"
    users ||--o| intra_tokens : "42 토큰"
    users ||--o{ sessions : "앱 세션"
    users ||--o{ login_codes : "로그인 코드"
    users ||--o{ devices : "설치"
    users ||--o{ slots : "내 슬롯"
    users ||--o{ timetables : "시간표 세트"
    users ||--o{ personal_events : "일회성 일정"
    users ||--o| notification_settings : "알림 설정"
    users ||--o{ notifications : "알림"
    users ||--o| sync_states : "동기화 상태"
    users ||--o{ calendar_feeds : "ICS 피드"
    users ||--o{ logtime_days : "일별 로그타임"
    users ||--o{ exam_registrations : "시험 신청"
    exams ||--o{ exam_registrations : "신청자"
    campuses ||--o{ intra_users : "소속 캠퍼스"
    projects ||--o{ evaluations : "과제"
    evaluations ||--o{ evaluation_participants : "역할"
    evaluations ||--o{ slots : "예약된 청크"
    evaluations ||--o{ notifications : "관련 알림"
    timetables ||--o{ timetable_items : "과목/근무"
    timetable_items ||--o{ timetable_item_times : "요일·시각"
    timetables ||--o{ timetable_item_times : "겹침 검사용"
    notifications ||--o{ notification_deliveries : "기기별 전송"
    devices ||--o{ notification_deliveries : "기기"
```

| 묶음 | 테이블 | 역할 |
|---|---|---|
| 계정·인증 | `intra_users`, `users`, `intra_tokens`, `sessions`, `login_codes`, `devices` | 누구인지, 42에 뭘로 접근하는지, 어느 기기로 푸시할지 |
| 42 미러 | `projects`, `evaluations`, `evaluation_participants`, `scale_projects`, `slots`, `campuses`, `logtime_days`, `exams`, `exam_registrations` (+ 뷰 `open_slot_windows`, `user_evaluations`) | 42가 진실의 원천인 데이터의 로컬 사본 |
| 개인 일정 | `timetables`, `timetable_items`, `timetable_item_times`, `personal_events` | 사용자가 직접 입력하는 데이터 |
| 알림 | `notification_settings`, `notifications`, `notification_deliveries` | 설정, 아웃박스 겸 이력, 기기별 전송 기록 |
| 동기화·피드 | `sync_states`, `calendar_feeds` | 워커 스케줄링, ICS 비밀 URL |

원칙 세 가지. 첫째, **42가 원천인 데이터와 사용자가 원천인 데이터를 섞지 않는다.** 미러 테이블은 동기화 워커만 쓰고 사용자는 읽기만 한다. 둘째, **시각은 전부 `timestamptz`(UTC 저장)** 이고, 유일한 예외는 주간 반복 블록의 "현지 자정 기준 분"이다. 셋째, **계정 삭제는 `users` 한 줄 삭제**로 끝난다(App Store 요구사항) — 사용자 소유 테이블은 모두 `ON DELETE CASCADE`.

## 3. 엔티티별 설명

### 3.1 계정·인증

**`intra_users`** — 우리가 아는 모든 42 사용자. 앱 사용자뿐 아니라 평가자·팀원으로 등장하는 사람도 포함된다(로그인, 표시 이름, 이미지). PK는 42 user id 그대로. **음수 id는 합성 계정(데모)용으로 예약.** 계정도 아니고 어느 평가의 참여자도 아닌 줄은 매일 정리 작업이 지운다(`synced_at`이 1시간 넘은 것만; architecture §10) — 탈퇴한 사용자의 프로필도 다른 사용자의 평가에 이름이 남아 있는 동안만 산다.

**`users`** — 앱 계정. `intra_users`의 서브타입으로 PK를 공유한다(`users.id = 42 user id`). 42 계정 하나 = 앱 계정 하나이므로 별도 내부 id를 둘 이유가 없었다. `timezone`(IANA, 기본 `Asia/Seoul`, 가입 시 캠퍼스의 `time_zone`으로 초기화)과 `locale`(서버가 만드는 문구의 언어, ko/en/fr/pt 중 하나, 기본 `en`, 가입 시 캠퍼스 `language.identifier`로 초기화)을 가진다. 지원 언어 목록은 DB 제약이 아니라 앱 코드에 둔다 — 언어를 추가할 때 마이그레이션이 필요 없도록. `CHECK (is_demo = (id < 0))`로 데모 계정 불변식을 DB가 지킨다.

**`intra_tokens`** — 사용자당 한 줄. 액세스/리프레시 토큰은 **앱이 AES-256-GCM으로 암호화한 뒤 `bytea`로** 저장하며 `key_version`으로 키 회전을 지원한다. 리프레시가 `invalid_grant`로 실패하면 `invalid_since`를 찍고 `sync_states.paused_reason='token_invalid'`로 동기화를 멈춘 뒤 재로그인 알림을 보낸다. 데모 계정은 이 줄이 없다.

**`sessions`** — 앱↔서버 자체 세션. 불투명 랜덤 토큰을 발급하고 **SHA-256 해시만 저장**한다(DB 유출 시 세션 탈취 방지). 만료·폐기 컬럼으로 기기별 로그아웃이 된다. JWT 대신 DB 조회형을 택한 이유: 요청당 인덱스 조회 한 번이 비용의 전부이고, 즉시 폐기가 된다.

**`login_codes`** — 42 OAuth 콜백은 서버가 받는다(클라이언트 시크릿 보호). 콜백 처리 후 앱으로 돌아갈 때 세션 토큰을 딥링크에 직접 싣지 않고 **일회용 코드**(해시 저장, 짧은 만료, `consumed_at`)를 실어 보내고, 앱이 그 코드를 세션으로 교환한다. 커스텀 스킴 URL은 다른 앱이 가로챌 수 있어서다.

**`devices`** — 앱 설치 단위. `install_id`(앱이 첫 실행 때 생성한 UUID)가 전역 유니크이므로 같은 기기에서 다른 계정으로 로그인하면 줄이 새 사용자로 **이동**한다(이전 사용자에게 더는 푸시가 가지 않음 — 의도된 동작). `(platform, push_token)` 부분 유니크 인덱스로 토큰 중복을 막고, iOS는 `push_env`(sandbox/production)로 어느 APNs 게이트웨이에 보낼지 기억한다(디버그 빌드 토큰을 production으로 보내면 `BadDeviceToken`). `push_enabled`는 OS 권한 상태를 앱이 보고한 값이고, `invalidated_at`은 APNs 410 / FCM UNREGISTERED 응답으로 세팅한다.

### 3.2 42 미러

**`projects`** — 42 project id, 이름, slug. 처음 보는 project_id가 나오면 조회해서 넣고 영구 캐시한다. 가입 직후 `/v2/me`의 `projects_users`에서 사용자가 등록한 과제를 한 번에 채우면 대부분의 조회가 필요 없어진다.

**`evaluations`** — 42 `scale_team`(예약된 평가 하나)의 미러. **사용자별이 아니라 전역**이다: 평가자와 피평가자가 둘 다 앱 사용자면 같은 줄을 공유한다. 컬럼은 알림·캘린더에 필요한 것만 골랐다. 줄은 참여한 앱 사용자가 한 명이라도 있는 동안 산다: 참여자가 전부 탈퇴 계정·동료뿐이고 어느 사용자의 예약 청크(`slots.evaluation_id`)도 알림(`notifications.evaluation_id`)도 가리키지 않으면 매일 정리 작업이 지운다(`last_seen_at`이 1시간 넘은 것만; architecture §10).

- `begin_at`, `duration_seconds`(= `scale.duration`), `end_at`(동기화가 계산해 저장; `timestamptz + interval`은 STABLE이라 생성 컬럼으로 못 만든다).
- `team_id`, `team_name`, `project_id` — 팀 테이블을 따로 두지 않고 접었다. 우리가 쓰는 팀 속성은 이름과 과제뿐이고 둘 다 불변이라, 이름 하나 보관하려고 테이블과 조인을 늘릴 가치가 없었다. **`team_id`는 NULL일 수 있다**(마이그레이션 00006): corrector 쪽에서 보는 예정 평가에는 42가 `team`을 아예 주지 않는다(9절, 2026-10-08). 완료 객체가 오면 채워지고 그 뒤로는 유지된다(`UpsertEvaluation`의 COALESCE). API는 그동안 `team.id = 0`으로 낸다(`api/openapi.yaml`).
- `filled_at`(평가 완료), `final_mark`, `flag_name` — 지난 평가 표시용. 한번 채워지면 미완료 객체가 다시 와도 지우지 않는다(COALESCE). 미완료 객체에도 `flag.name` 기본값("Ok")이 실려 오므로 디코더는 `filled_at`이 없으면 flag·mark를 버린다.
- `first_seen_at`, `last_seen_at`, `cancelled_at` — 생명주기. 상태 컬럼을 따로 두지 않고 `cancelled_at`/`filled_at`의 null 여부로 파생시킨다(진실이 둘이 되는 걸 피하기 위해).
- `raw jsonb` — 마지막 API 응답 원본. 42 API의 미묘한 동작을 아직 다 모르는 단계라 디버깅·전방 호환용으로 남긴다. 슬롯은 줄 수가 많아 raw를 두지 않았다.

**`scale_projects`** — `scale_id → project_id`(마이그레이션 00007). corrector 쪽에서 보는 예정 평가에는 `team`이 없어 과제를 모르고, 학생 토큰으로는 scale이 어느 과제 것인지 물을 수도 없다(`/v2/scales/:id`·`/v2/evaluations/:id`·`/v2/projects/:id/scales` 전부 403, 9절 12번). 대신 `team`이 보이는 모든 객체(완료 평가, 피평가자 쪽 예정 평가)에는 `(scale.id, team.project_id)` 쌍이 실려 있고 이 대응은 1:1이라, 동기화가 **어느 사용자의 것이든** 본 쌍을 여기에 적어 두고 팀 없는 객체의 `project_id`를 여기서 채운다(5절 D). 처음 보는 scale 버전은 누군가 그 scale로 평가를 끝낼 때까지 모른다 — 그동안 `project_id`는 NULL이고 새 쌍이 들어오면 같은 scale의 NULL 줄을 소급해 채운다(알림 없음). 처음 본 과제를 유지하고 다시 보면 `last_seen_at`만 갱신한다.

**`evaluation_participants`** — `(evaluation_id, intra_user_id, role)`. `role ∈ {corrector, corrected}`. 부분 유니크 인덱스로 **평가당 corrector는 최대 한 명**을 강제한다. 평가자 줄이 없으면 API가 `"invisible"`을 돌려준 경우다. corrector 쪽에서 보는 예정 평가는 `correcteds`가 `"invisible"`이라 corrector 줄 하나뿐이고, 시작 뒤 완료 객체가 오면 피평가자 줄이 채워진다. 사용자의 평가 목록은 이 테이블을 `users.id`로 조인해서 얻는다(뷰 `user_evaluations`).

**`slots`** — `/v2/me/slots`가 돌려주는 대로 **청크 단위**(인트라는 연 구간을 15분 청크로 쪼개 준다) 한 줄씩. `booking ∈ {free, booked, invisible}`은 API의 `scale_team` 필드가 `null` / 객체 / `"invisible"`인 것과 1:1 대응이고, `booked`면 `evaluation_id`를 단다. `CHECK (booking <> 'free' OR evaluation_id IS NULL)`. 42에서 사라진 청크는 `deleted_at`.

**뷰 `open_slot_windows`** — 연속된 `free` 청크를 gaps-and-islands로 묶어 "14:00–16:00 열려 있음" 창을 만든다. 예약된 청크는 창을 끊고(그 부분은 평가로 표시되므로), 남은 자유 구간만 창으로 남는다. 파생 테이블 대신 뷰로 둔 이유: 동기화가 창을 유지·보수할 필요가 없고, 청크 수가 사용자당 수십 개라 비용이 없다.

**`campuses`**: 서버가 본 42 캠퍼스(마이그레이션 00009). id, 이름, `time_zone`(IANA, 인트라가 안 주면 NULL), `language`. 로그인이 `/v2/me`의 `campus[]`를 전부 적고, 이 표가 생기기 전에 가입한 계정은 동기화가 로그타임을 처음 읽을 때 `/v2/me`를 한 번 불러 채운다(5절 E). 로그타임 미러가 날짜를 자르는 시간대의 원천이다: `users.timezone`은 캠퍼스 값으로 초기화되지만 사용자가 바꿀 수 있고, 인트라의 로그타임 달력은 캠퍼스의 날로 센다. `intra_users.campus_id`에서 LEFT JOIN으로 찾는다(FK는 없다. 참여자 줄은 캠퍼스를 모르고, 표가 생기기 전의 줄도 있다). 데모 계정은 시드가 합성 캠퍼스 `-1`(`demo.CampusID`, 이름 "Demo campus", 시드의 시간대)을 넣고 데모 사용자를 거기 둔다. `/me`는 데모 계정에 `campus_id`를 내지 않는다(42 캠퍼스가 아니다, 2026-10-17). `LOGTIME_BASELINES`에 `-1:40/80`을 더하면 데모에도 기준치가 보이고, `LOGTIME_DAILY_CAP_HOURS`의 `-1:12`도 같은 자리에 걸린다.

**`logtime_days`**: 사용자별·날짜별 접속 시간 합계(초). `(user_id, day)`가 키이고 `day`는 캠퍼스 시간대의 달력 날짜, `seconds >= 0`. 원천은 `/v2/users/:id/locations`의 세션인데 **세션은 저장하지 않는다**: 자리(`host`)도, 세션의 시작·종료 시각도 합산한 뒤 버린다(개인정보 처리방침 1절 "자리와 접속 시각은 저장하지 않는다"). 동기화 E가 이달 치를 통째로 다시 쓰고(5절), API `GET /me/logtime`이 한 달치를 읽는다. 데모 계정도 시드가 이달 치를 넣는다. 계정 삭제에 캐스케이드. **값은 인트라가 준 그대로이고 하루 상한은 저장하지 않는다**(2026-10-14): 42경산이 지원금 산정 때 하루 로그타임을 최대 12시간까지만 인정하는 것은 캠퍼스 규칙이라 `LOGTIME_BASELINES`처럼 캠퍼스별 서버 설정 `LOGTIME_DAILY_CAP_HOURS=69:12`(기본값 없음, 목록에 없는 캠퍼스는 상한 없음, 사용자 설정은 없다)으로 두고 **읽을 때만** 적용한다. API가 날짜마다 `min(seconds, 상한)`을 `days[].counted_seconds`로, 그 합을 달의 `counted_seconds`로 더해 주고 `seconds`·`total_seconds`는 원값 그대로다(상한이 없으면 둘이 같다). 그래서 마이그레이션도, 상한이 바뀔 때 다시 쓸 줄도 없고, 인트라 달력의 원값과 대조할 수 있다.

**`exams`**: 사용자가 신청한 시험 세션의 미러(마이그레이션 00010, 2026-10-14). `evaluations`처럼 **전역**이다: 42 exam id 하나에 한 줄, 같은 시험을 신청한 앱 사용자 모두가 공유한다. 저장하는 것은 앱이 보여 줄 것뿐이다: 이름, `begin_at`·`end_at`, 장소(`location`, 인트라의 "cluster3" 같은 문자열, 없으면 NULL), 캠퍼스(`campus_id`, 객체 `campus.id`). 인트라 객체의 나머지(`ip_range`, `max_people`, `nbr_subscribers`, `cursus`, `projects`)는 클라이언트 경계에서 버린다(개인정보 처리방침 1절). 원천은 `/v2/users/:id/exams`인데 **학생 토큰으로는 403**이고 앱 토큰(client_credentials)으로만 200이라(9절 14번) 동기화가 앱 토큰으로 읽는다(5절 F). 끝난 지 7일이 지난 줄은 정리 작업이 지운다(신청 줄은 캐스케이드; 알림 행은 FK 없이 이력으로 남는다).

**`exam_registrations`**: `(user_id, exam_id)`, 사용자별 신청. `/v2/users/:id/exams`가 그 사용자에게 돌려주는 목록이 곧 신청 목록이라(캠퍼스 목록 `/v2/campus/:id/exams`와 달리 신청한 것만 온다, 9절 14번), 다음 읽기의 범위 안에서 사라진 줄은 취소된 신청으로 보고 지운다(`DeleteVanishedExamRegistrations`). 지워진 신청에 대한 대기 중 알림은 같은 트랜잭션의 알림 훅이 취소한다(6절). 계정 삭제에 캐스케이드. 데모 계정은 시드가 음수 id 시험 하나(다음 날 15:00~18:00)를 넣고 신청해 둔다.

### 3.3 개인 일정

**`timetables`** — 에브리타임의 "학기 시간표"에 해당하는 반복 블록 세트. `valid_from`~`valid_to`(포함) 기간을 가진다. 사용자는 세트를 여러 개 가질 수 있고(학교 시간표 + 알바 시간표), 어떤 날짜에 적용되는 건 그 날짜를 기간에 포함하는 **모든 세트의 합집합**이다. 세트끼리는 겹쳐도 된다.

**`timetable_items`** — 과목/근무 하나(제목, 색, 장소, 메모). 에브리타임의 "과목 → 여러 (요일, 시각) 칸" 구조를 그대로 옮겼다. 제목을 바꾸면 모든 칸이 같이 바뀌어야 하니 두 단계가 자연스럽고, 나중에 스크린샷 AI 추출을 붙일 때도 과목 단위로 매핑된다.

**`timetable_item_times`** — 칸 하나. `weekday`(ISO: 1=월 … 7=일), `start_minute`/`end_minute`(현지 자정 기준 분, `[0,1439]`/`[1,1440]`, `start < end`). 하루를 넘기는 칸은 허용하지 않는다.
- `timetable_id`를 비정규화해서 들고, `FOREIGN KEY (item_id, timetable_id) REFERENCES timetable_items (id, timetable_id)` 복합 FK로 "칸의 세트 = 과목의 세트"를 보장한다.
- **같은 세트 안에서는 칸이 겹칠 수 없다**(에브리타임 규칙): `EXCLUDE USING gist (timetable_id WITH =, weekday WITH =, int4range(start_minute, end_minute) WITH &&)`. 반열림 구간이라 09:00–10:30과 10:30–12:00은 나란히 놓인다. `btree_gist` 확장이 필요하다. 겹침을 허용하고 싶어지면 이 제약만 떼면 된다.

**`personal_events`** — 일회성 일정. `starts_at`/`ends_at`은 정확한 순간이고, `all_day=true`면 `users.timezone`의 현지 자정을 경계로 넣는 규약이다(Google Calendar의 date/dateTime 구분과 같은 취지, 컬럼은 하나로).

### 3.4 알림

**`notification_settings`** — 사용자당 한 줄, **가입 시 기본값으로 생성**(쿼리에서 INNER JOIN 가능). 리드 타임은 분 단위 배열: `eval_reminder_leads`(기본 `{1440,60,15}`), `slot_reminder_leads`(기본 `{30}` — "열어 둔 슬롯이 30분 뒤 시작하는데 아직 아무도 안 잡았다"는 대기 알림). 종류별 on/off, 일일 다이제스트 시각, 방해금지 시간대(현지 분, 자정 넘김 허용). `CHECK (0 < ALL (…))`로 0 이하 리드 타임을 막는다.

**`notifications`** — 아웃박스이자 이력. 한 줄 = 한 사용자에게 가는 메시지 하나. **`dedupe_key UNIQUE`가 핵심**으로, 동기화가 같은 사실을 몇 번 관찰하든 같은 알림은 한 줄만 생긴다(`INSERT … ON CONFLICT (dedupe_key) DO UPDATE … WHERE status = 'cancelled'`: 이미 있으면 아무것도 안 하되, 취소됐던 같은 키는 되살린다 — 사라졌다 돌아온 평가의 리마인더). 제목/본문은 생성 시점에 `users.locale`로 렌더링해 저장하고(대기 중에도 앱 내 알림 센터가 읽을 글자가 있게), 디스패처가 **보내기 직전 그때의 미러·사용자 시간대·언어로 다시 렌더링해 덮어쓴다** — 저장된 글자가 곧 보낸 글자다(architecture §5.4). `data jsonb`는 딥링크 페이로드. `status ∈ {pending, sent, failed, cancelled}`, 부분 인덱스 `(scheduled_for) WHERE status='pending'`로 디스패처가 마감분만 훑는다.

**`notification_deliveries`** — 알림 × 기기 전송 기록. 어떤 토큰이 거절됐는지 추적해 `devices.invalidated_at`을 세팅하는 근거가 된다.

### 3.5 동기화·피드

**`sync_states`** — 데모가 아닌 사용자당 한 줄. `next_sync_at`(부분 인덱스), `lease_until`(워커가 잡고 있는 동안; 만료된 리스는 재획득 가능), 마지막 성공/실패, 연속 실패 횟수, `paused_reason`, `scales_harvested_at`(완료 이력에서 scale→과제 쌍을 **수확한** 시각 — 성공한 읽기만 적는다; NULL이면 수확이 남은 것 — 신규 사용자도, 마이그레이션 00007 이전부터 있던 사용자도 한 번씩), `scales_harvest_attempted_at`(이력 읽기 D를 마지막으로 **시도한** 시각, 성패 무관, 마이그레이션 00008; 그로부터 24시간 안에는 D를 다시 부르지 않는다 — 5절 D). 마이그레이션 00009의 셋: `sync_requested_at`(앱이 `POST /me/sync`로 동기화를 청한 마지막 시각; 그 뒤 처음 도는 동기화는 로그타임을 15분 간격으로 새로 읽을 수 있다), `logtime_attempted_at`(로그타임 읽기 E를 마지막으로 **시도한** 시각, 성패 무관; 간격 판정의 기준), `logtime_synced_at`(성공한 읽기가 센 기준 시각, API의 `as_of`). 마이그레이션 00010의 둘: `exams_attempted_at`(시험 읽기 F를 마지막으로 **시도한** 시각, 성패 무관; 간격 판정의 기준), `exams_synced_at`(성공한 읽기의 시각, `GET /me/exams`의 `as_of`). 워커는 `FOR UPDATE SKIP LOCKED`로 마감된 줄을 집어 간다(워커가 여럿이어도 안전).

**`calendar_feeds`** — 비밀 URL ICS 피드. URL의 랜덤 토큰은 **해시만 저장**하고, 회전은 폐기+신규. 어떤 소스를 포함할지 불리언 넷.

## 4. 시간 처리 규칙

1. DB에 들어가는 순간은 전부 `timestamptz`. 42 API가 주는 `2026-09-16T05:00:00.000Z`를 그대로 넣는다.
2. 주간 반복 칸만 "현지 자정 기준 분"으로 저장한다. 사용자가 "월 09:00"라고 말한 건 UTC 오프셋이 어떻게 되든 월 09:00이기 때문이다(한국은 DST가 없지만 42는 전 세계 캠퍼스가 있다).
3. 칸을 실제 순간으로 펼치는 건 조회 시점에 한다 (`db/queries/agenda.sql`의 `ListTimetableOccurrences`):

```sql
((d.day + make_interval(mins => tit.start_minute)) AT TIME ZONE u.timezone)::timestamptz
-- d.day 는 generate_series(GREATEST(valid_from, $from), LEAST(valid_to, $to), '1 day') 중
-- extract(isodow FROM d.day) = tit.weekday 인 날짜
```

검증: `Asia/Seoul` 사용자의 "월 09:00–10:30"은 2026-09-14 주에 `2026-09-14T00:00Z`–`01:30Z`로 펼쳐진다(테스트로 확인).

4. `all_day` 일정은 현지 자정 경계 규약(3.3). 앱이 경계를 계산해서 보낸다.

## 5. 동기화 규칙

한 번의 사용자 동기화 = API 호출 **2회(A·C)** + 업서트. 방금 시작한 평가의 결과를 기다리는 동기화만 **3회(B 추가)**, 사용자당 한 번은 이력 수확 **D**가 한 번 더 붙는다(실패하면 하루에 한 번씩 다시). 로그타임 미러가 켜져 있으면(`LOGTIME_ENABLED`, 기본 꺼짐) 한 시간에 한 번꼴로 **E**(이달 세션 읽기)가, 시험 미러가 켜져 있으면(`EXAMS_ENABLED`, 기본 꺼짐) 여섯 시간에 한 번꼴로 **F**(앱 토큰으로 시험 신청 읽기)가 붙는다. 42가 예정 평가와 완료 평가를 **엔드포인트로 가른다**는 것이 2026-10-08 프로브로 확인됐기 때문이다(9절): 예정분은 `me/scale_teams`에만, 완료분은 `users/{id}/scale_teams`에만 있다.

| 단계 | 호출 | 하는 일 |
|---|---|---|
| A | `GET /v2/me/scale_teams?filter[future]=true&page[size]=100` | **예정(미완료) 평가**, 양쪽 역할, 상한 없음(목록 자체에 상한이 없다). 각 scale_team을 `evaluations`에 업서트(`UpsertEvaluation`), 참여자 목록은 삭제 후 재삽입(`DeleteEvaluationParticipants` → `InsertEvaluationParticipants`). corrector 쪽에서 보는 객체에는 `team`이 없어 `team_id`·`team_name`·`project_id`가 NULL로 들어가고, `correcteds`가 `"invisible"`이라 참여자는 corrector 한 줄이다. 모르는 project_id(피평가자 쪽 객체)는 `projects` 조회 후 채움. 취소 판정(3단계)은 이 목록이 기준. |
| B | `GET /v2/users/{id}/scale_teams?range[begin_at]=now-2h,now&page[size]=100` — **조건부** | **완료(filled) 평가**만 돌려주는 목록이라 결과 관찰용으로만 쓴다: DB에 이 사용자의 평가 중 `begin_at`이 그 창 안이고 `filled_at IS NULL`·`cancelled_at IS NULL`인 줄이 있을 때만 부른다(`CountUnfilledEvaluations`). 완료 객체가 `team_id`·`team_name`·`project_id`·`filled_at`·`final_mark`·`flag_name`과 피평가자 참여자를 가져오고, 그 뒤 예정 객체가 다시 와도 `UpsertEvaluation`의 COALESCE가 그 값을 지킨다. 2시간 안에 결과가 안 나오면(채점이 늦으면) 줄은 마지막 상태(scheduled)로 남는다. |
| C | `GET /v2/me/slots?range[begin_at]=now,now+30d&page[size]=100` | 청크 업서트(`UpsertSlot`). 예약된 청크는 A∪B에서 관찰한 `evaluations` 줄에 연결. **range는 필수** — 파라미터 없이 부르면 전체 이력(수백 청크)이 온다. 청크에 박힌 `scale_team`은 `scale`·`team`이 없는 요약본이라 평가 정보의 원천으로 쓰지 않는다. |
| D | `GET /v2/users/{id}/scale_teams?page[size]=100`(range 없음, 최대 5페이지) — **사용자당 한 번**, 실패하면 하루 한 번 재시도 | `sync_states.scales_harvested_at IS NULL`이고 마지막 시도(`scales_harvest_attempted_at`)로부터 24시간이 지났을 때만(`ClaimScalesHarvest`가 시도 시각을 적으면서 판정, C 다음에). 완료 이력 전체에서 `(scale.id, team.project_id)` 쌍만 `scale_projects`에 수확하고(`UpsertScaleProject`) **성공한 읽기만** 시각을 적는다(`MarkScalesHarvested`, 같은 트랜잭션). **옛 평가는 `evaluations`에 넣지 않는다.** 5페이지를 넘는 이력은 읽은 만큼만 수확한다. **D의 실패는 동기화의 실패가 아니다**: 5xx·429·디코드할 수 없는 페이지면 경고 로그(`msg="sync: scale team history failed, harvest postponed"`, `user_id`·`err`)만 남기고 A·B·C 결과로 동기화를 정상 마감한다 — `scales_harvested_at`은 NULL로 남고 24시간 뒤 동기화가 다시 시도하며, 그 사이 호출 수는 평소대로 2다. 유일한 예외는 D 도중 토큰이 죽은 경우(재로그인 필요 → 동기화 실패·일시정지). 디코더는 수확 전용으로 느슨하다(`intra.decodeScalePairs`): 객체마다 `scale.id`와 `team.project_id`만 읽고 둘 중 하나라도 없거나 0이거나 모양이 다르면(`team`이 `"invisible"` 문자열 등) **그 객체만 건너뛴다**(`begin_at`·`scale.duration`은 보지 않는다) — 옛 객체 하나가 이상해도 나머지는 수확되고 `harvested_at`이 적히며, 건너뛴 수는 경고 로그(`skipped`)에 남는다. 쌍 수확은 D뿐 아니라 A·B의 `team`이 있는 객체에서도 매번 한다: 처음 보는 쌍이면 같은 scale의 `project_id IS NULL`인 `evaluations` 줄을 소급해 채우고(`BackfillEvaluationProjects`, 누구의 줄이든, 알림 없음), A의 팀 없는 객체는 업서트 때 `scale_projects`에서 과제를 찾아 넣는다. 로그 `harvest_call=true`(D를 부른 동기화, 성패 무관). |
| E | `GET /v2/users/{id}/locations?range[begin_at]=<캠퍼스 시간대 이달 1일 0시 - 2일>,<지금 + 1일>&page[size]=100` (페이지 끝까지, 최대 5페이지), **켜진 계정만(`LOGTIME_ENABLED`면 전원, 아니면 `LOGTIME_PILOT_LOGINS`의 로그인), 간격이 찼을 때만** | 홈 탭 "이번 달 공부 시간"의 로그타임 미러(2026-10-13 프로브 16: `locations_stats`는 학생 토큰으로 403이라 세션을 받아 직접 합산한다). 간격은 `ClaimLogtimeRead`가 `logtime_attempted_at`을 적으면서 판정한다: 마지막 시도로부터 **1시간**(`Options.LogtimeRefresh`)이 지났을 때만, 앱이 `POST /me/sync`로 청한 뒤 처음 도는 동기화(`sync_requested_at > last_success_at`)에서는 **15분**(`LogtimeRefreshRequested`)이 지났을 때만. 날짜 경계는 **캠퍼스 시간대**(`campuses.time_zone`; 표에 없는 계정은 `/v2/me`를 한 번 불러 적는다, 캠퍼스 시간대가 없으면 `users.timezone`)의 자정이다. 세션을 자정에서 잘라 날짜별로 합산하고(`syncer.perDay`, 프로브의 것을 옮김), `end_at`이 null(접속 중)이면 동기화 시작 시각까지 센다. 쓰는 날은 **범위 시작 다음 날부터 오늘까지**(지난달 마지막 날 포함): 그 날들은 겹칠 수 있는 세션이 전부 읽혔다(하루를 넘기는 세션이 아닌 한). 그 구간의 줄을 지우고 다시 넣는다(`DeleteLogtimeDays` → `InsertLogtimeDays`, 세션이 사라진 날은 줄도 사라진다). 지난달들은 그 달이 끝날 때 쓰인 값으로 남는다. 성공한 읽기만 `MarkLogtimeSynced(as_of = 동기화 시작 시각)`. **E의 실패는 동기화의 실패가 아니다**(D와 같다): 5xx·429, `/v2/me` 실패, 잘린 목록(500세션 초과)이면 경고 로그(`msg="sync: locations failed, logtime postponed"` 또는 `… campus zone unknown …`, `… locations truncated …`)만 남기고 A·B·C로 정상 마감한다. 시도 시각은 적혔으므로 다음 시도는 간격이 찬 뒤다. 예외는 토큰이 죽은 경우. 디코더는 느슨하다(`intra.decodeLocations`): id·`begin_at`이 없거나 `end_at`이 `begin_at`보다 앞선 객체만 건너뛴다(`Skipped`, 경고 로그). `host`는 디코더가 읽지도 않는다. 로그 `logtime_call=true`(E를 부른 동기화, 성패 무관), `logtime_days`(쓴 날 수). |
| F | `GET /v2/users/{id}/exams?range[begin_at]=<지금 - 1일>,<지금 + 60일>&page[size]=100` (**앱 토큰**, 최대 5페이지), **켜진 계정만(`EXAMS_ENABLED`면 전원, 아니면 `EXAMS_PILOT_LOGINS`의 로그인), 간격이 찼을 때만** | 시험 미러(2026-10-14, 9절 14번: 학생 토큰으로는 403, client_credentials 앱 토큰으로는 200이고 사용자 목록은 신청 기준). 앱 토큰은 **남의 시험도 읽히므로 동기화 중인 사용자 본인의 42 id로만 부른다**(`intra.AppSource`의 주석, architecture §6). 간격은 `ClaimExamsRead`가 `exams_attempted_at`을 적으면서 판정한다: 마지막 시도로부터 **6시간**(`Options.ExamsRefresh`; 시험 신청은 며칠 전에 하고 알림은 미러에서 계획되므로 이 정도면 충분하다)이 지났을 때만, 앱이 `POST /me/sync`로 청한 뒤 처음 도는 동기화에서는 **15분**(`ExamsRefreshRequested`)이 지났을 때만. 응답의 시험마다 `exams`를 업서트하고(`UpsertExam`: 이름·시각·장소는 새 값, 캠퍼스는 COALESCE) 신청 줄을 업서트한다(`UpsertExamRegistration`). 목록이 잘리지 않았으면 **범위 안에서 시작하는** 시험 가운데 목록에 없는 신청 줄을 지운다(`DeleteVanishedExamRegistrations`; 범위 앞의 시험은 이력이라 그대로). 성공한 읽기만 `MarkExamsSynced(as_of = 동기화 시작 시각)`. **F의 실패는 동기화의 실패가 아니다**(D·E와 같다): 5xx·429, 토큰 발급 실패, 그리고 **403**(42가 권한을 거둬 갔을 때, 반복돼도)이면 경고 로그(`msg="sync: exams failed, mirror postponed"`, `user_id`·`err`·`status`)만 남기고 A·B·C로 정상 마감한다; 시도 시각은 적혔으므로 다음 시도는 간격이 찬 뒤다. 토큰이 사용자 것이 아니므로 일시정지로 이어지는 경우는 없다. 디코더는 느슨하다(`intra.decodeExams`): id·`begin_at`·`end_at`이 없거나 `end_at`이 앞선 객체만 건너뛴다(`Skipped`, 경고 로그); `campus`가 객체가 아니면 캠퍼스만 모른 채 둔다. 로그 `exams_call=true`(F를 부른 동기화, 성패 무관), `exams`(쓴 신청 수). |
| 3 | — | 이번 A에 안 돌아온 미래 평가 → `cancelled_at`(`CancelVanishedEvaluations`: `begin_at > 동기화 시작 + 2분`, **상한 없음** — A에 상한이 없으므로), 안 돌아온 창 안 청크 → `deleted_at`(`MarkVanishedSlots`). |
| 4 | — | 변화를 알림으로 변환(6절). `FinishSyncOK`로 `next_sync_at` 재계산(A∪B의 `begin_at`과 빈 청크 기준). 로그 `msg=sync`의 `recent_call=true`가 B를 부른 동기화다. |

### 평가 생명주기

```
(없음) --sync에서 처음 봄--> scheduled --filled_at 생김--> completed
                              |
                              +--성공한 sync에서 사라짐(begin_at > sync 시작)--> cancelled
                              +--다시 나타남--> scheduled (cancelled_at = NULL 로 복구)
                              +--begin_at 이 바뀜--> rescheduled 이벤트 (줄은 그대로)
```

취소 판정은 **성공한 동기화에서만**, 그리고 **`begin_at > 동기화 시작 시각(+여유)`인 평가에만** 적용한다. 예정 목록(A)은 미완료만 담으므로, 동기화 도중에 시작해 버린(그래서 곧 목록에서 빠질) 평가가 "사라진 것"으로 오판되는 걸 막기 위한 조건이다. 상한은 없다 — A에 상한이 없으니 45일 뒤 평가가 사라져도 취소다. 시작한 평가는 2시간 안에 B가 완료 객체를 보면 완료로 갱신되고, 그 안에 결과가 안 나오면 그냥 마지막 상태로 남는다. 평가는 전역 줄이므로 참여자 중 누구의 동기화든 판정 근거가 된다(어느 참여자에게 사라졌으면 모두에게 취소된 것).

42가 예약을 "옮기는" 대신 취소+재예약(새 id)을 한다면 `eval_rescheduled`는 실제로는 발생하지 않는다. 그래도 `begin_at` 비교는 남겨 두었다 — 비용이 없고, 틀린 가정에 대한 보험이다.

### 레이트 리밋 예산

애플리케이션당 1,200 req/h, 사용자당 동기화 보통 2회 호출(A·C; 결과를 기다리는 동기화만 3회, 이력 수확 D는 사용자당 1회 — 실패해도 하루 1회 — 라 예산에 들지 않는다) → 시간당 **600 사용자-동기화**. 로그인·과제 조회 몫으로 20%를 남기면 480. 사용자 N명을 T분 간격으로 돌리면 `N × 60/T ≤ 480`, 즉 **N/T ≤ 8**: 40명이면 5분, 80명이면 10분, 240명이면 30분 간격이 상한이다. 그래서 `sync_states.next_sync_at`은 고정 주기가 아니라 **적응형**으로 둔다:

| 상황 | 다음 동기화 |
|---|---|
| 2시간 안에 평가/열린 슬롯 있음 | 5분 |
| 24시간 안에 있음 | 15분 |
| 그 외 | 60분 |
| 앱을 열었을 때 | 즉시 (사용자당 최소 60초 간격) |
| 연속 실패 | 지수 백오프, `consecutive_failures` 기준 |

초당 2회 제한은 프로세스 안 토큰 버킷(`x/time/rate`)으로 지킨다. 서버 인스턴스가 하나라는 전제이며, 여러 대로 늘리면 이 버킷을 DB나 Redis로 옮겨야 한다.

동기화 밖의 호출은 로그인·과제 조회와 같은 20% 몫에서 나간다. 사용자 조작 호출: 슬롯 닫기 1회 = 청크당 `DELETE /v2/slots/:id` 1회(2시간 창이면 8회; §9-15, v1.1 순서 ⑦).

로그타임 읽기 E(`/v2/users/:id/locations`, §9-16, 2026-10-13 결정)는 사용자당 **시간당 최대 1회**(한 달 세션은 보통 1페이지, 많아야 2페이지)이고, 앱을 열어 둔 채 `POST /me/sync`를 거듭 부르는 사용자만 15분마다, 즉 **최대 4회**다. 60분 간격 사용자에게는 2 → 3 호출/h(+50%), 5분 간격 사용자에게는 24 → 25(+4%). 예산 식은 `N × (120/T + 1) ≤ 960`이 되어 상한은 T=60분이면 320명(E 없이 480), 15분이면 106명(120), 10분이면 73명(80), 5분이면 38명(40)이다. E는 다른 호출과 같은 리미터를 타고, 실패해도 간격 안에서는 다시 부르지 않으므로 고장 난 엔드포인트가 예산을 태우지 않는다.

시험 읽기 F(`/v2/users/:id/exams`, 앱 토큰, §9-14, 2026-10-14 결정)는 사용자당 **6시간에 1회**(신청은 한 페이지), 앱을 열어 둔 채 `POST /me/sync`를 거듭 부르는 사용자만 15분마다다. 60분 간격 사용자 기준 시간당 1/6 호출이 더해질 뿐이고(E까지 켜면 2 → 3.17 호출/h), 앱 토큰 발급(`POST /oauth/token`, client_credentials)은 프로세스에 하나를 만료(7,200초) 전까지 캐시하므로 두 시간에 한 번이다. 앱 토큰 호출도 같은 리미터와 시간당 1,200 예산을 쓴다(한도는 애플리케이션당이지 토큰당이 아니다). 예산 식은 `N × (120/T + 1 + 1/6) ≤ 960`이 되어 상한은 T=60분이면 303명, 15분이면 104명, 5분이면 38명이다.

## 6. 알림 규칙

| kind | 생성 시점 | 대상 | dedupe_key |
|---|---|---|---|
| `eval_created` | `UpsertEvaluation`이 새 줄을 만들 때 | 그 평가의 앱 사용자 전원(역할별 문구) | `eval_created:u{user}:e{eval}` |
| `eval_cancelled` | `CancelVanishedEvaluations` | 참여자 전원 | `eval_cancelled:u{user}:e{eval}:t{begin_epoch}` |
| `eval_rescheduled` | `previous_begin_at ≠ begin_at` | 참여자 전원 | `eval_rescheduled:u{user}:e{eval}:t{new_begin_epoch}` |
| `eval_reminder` | 평가가 scheduled인 동안, 리드마다 | 참여자 전원 | `eval_reminder:u{user}:e{eval}:t{begin_epoch}:l{lead}` |
| `slot_reminder` | 열린 창(`open_slot_windows`)마다, 리드마다 | 슬롯 주인 | `slot_reminder:u{user}:t{window_begin_epoch}:l{lead}` |
| `conflict` | 평가/창이 수업·일정과 겹칠 때 | 사용자 | `conflict:u{user}:e{eval}:t{begin_epoch}` (창은 `w{begin_epoch}`) |
| `daily_digest` | 설정된 현지 시각 | 사용자 | `daily_digest:u{user}:d{YYYY-MM-DD}` |
| `intra_token_invalid` | 리프레시 실패 | 사용자 | `intra_token_invalid:u{user}:d{YYYY-MM-DD}` |
| `exam_reminder` | 신청한 시험이 scheduled인 동안, **평가 리마인더 리드마다**(`eval_reminder_leads`를 재사용; 시험은 놓치면 안 되는 평가와 같은 축이고 1.0 앱의 설정 화면에 시험용 리드를 더할 수 없다) | 신청자 | `exam_reminder:u{user}:x{exam}:t{begin_epoch}:l{lead}` |
| `exam_conflict` | 시험이 수업·일정과 겹칠 때(`notify_conflict`) | 신청자 | `exam_conflict:u{user}:x{exam}:t{begin_epoch}` |
| `exam_slot_open` | **시험 시간에 열려 있는 슬롯 창**마다(창이 시험 구간과 겹치면; 예약되면 평가자 취소로 이어지므로 가장 중요, roadmap §1), 토글 없음, 즉시(방해금지 적용) | 신청자 | `exam_slot_open:u{user}:x{exam}:w{window_begin_epoch}` |

**시험 종류 셋은 최근 기기(`devices.invalidated_at`이 없고 `last_seen_at`이 14일 안)가 하나 이상 있고 그 전부가 앱 버전 1.1.0 이상(`devices.app_version`, "1.1.0 (3)" 꼴; 보고된 적 없으면 옛것으로 친다)인 계정에만 계획한다**(2026-10-14, `notify/versions.go`): iOS 1.0의 생성 클라이언트는 `Notification.kind`를 닫힌 Swift 열거형으로 디코딩해 모르는 종류가 `/me/notifications`에 섞이면 그 페이지 전체가 실패한다(푸시는 모르는 종류를 Week 탭으로 보내 무해). 행은 상태와 무관하게 이력에 남으므로(정리 작업이 180일 뒤 지울 때까지) 한 줄만 생겨도 그 계정의 1.0 기기는 이력 화면이 깨진다. 그래서 최근 1.0 기기가 하나라도 있으면 1.1 기기가 함께 있어도 계획하지 않는다(데모 계정은 1.0 심사관들과 함께 쓰고, 운영자 계정도 1.0 TestFlight와 1.1 빌드를 같이 쓴다). 대가는 오래된 1.0 기기가 남은 계정이 그 기기를 마지막으로 연 뒤 최대 14일 동안 시험 알림을 못 받는 것이다. 데모 계정은 그 위에 `DEMO_EXAM_NOTICES`(기본 false)가 켜져 있을 때만 이 규칙을 따르고, 꺼져 있으면 기기와 무관하게 시험 행을 만들지 않는다: 심사관은 재시드 뒤에 로그인하므로 기기 규칙으로는 막을 수 없다(architecture §12). 시험 행에는 `evaluation_id`처럼 FK 컬럼이 없고 **키의 `x{exam}`이 주제**다(`data`에는 `exam_id`, `exam_slot_open`에는 `window_begin`·`window_end`도). 동기화 뒤 훅은 대기 중 시험 행 가운데 주제가 사라진 것을 취소한다: 신청이 사라졌거나(`x`의 시험이 `ListUserExams`에 없음), 시험이 옮겨졌거나(`t`가 지금의 `begin_at`과 다름; 새 시각으로 새 행이 생긴다), `exam_slot_open`은 `w` 시각에 시작하는 열린 창이 더는 시험과 겹치지 않을 때(`vanishedExamRows`). 디스패처도 보내기 직전 같은 판정을 한다(architecture §5.4). 일일 요약에는 시험 줄이 들어가지만(문구뿐이라 1.0도 안전) 종류는 그대로 `daily_digest`다.

**종일 일정(`all_day`)은 충돌·충돌 알림에서 제외한다**(2026-10-07): 하루 중 언제인지 모르는 메모 성격이고 Google·Outlook도 종일을 기본 free로 본다. 정말 자리를 비우는 날은 시각 일정으로 넣는다. 종일 일정 자체는 아젠다·ICS에 그대로 나가고 `conflicts`에서만 빠진다 — 판정은 아젠다와 `conflict` 알림이 같은 함수(`schedule.Collides`)를 쓴다.

키에 `begin_epoch`를 넣는 이유: 시각이 바뀌면 이미 보낸 24시간 전 알림과 무관하게 새 시각 기준 알림이 다시 나가야 하고, 옛 시각의 미발송 알림은 `CancelPendingForEvaluation`으로 취소된다. 창(`slot_reminder`)은 42 슬롯 id가 아니라 창의 시작 시각으로 식별한다 — 청크 id는 인트라에서 슬롯을 열었다 닫으면 바뀌지만 "목요일 14시 창"이라는 사실은 같기 때문이다. 같은 이유로 **창 행의 취소도 시작 시각으로 판정한다**: 동기화 뒤 훅이 대기 중인 `slot_reminder`·창 `conflict` 가운데 키의 시각이 지금 열린 창의 시작이 아닌 것을 취소한다(창을 닫았거나 앞쪽 청크를 닫아 시작이 밀린 경우; 뒤쪽만 줄어든 창은 같은 행이 새 길이로 나간다). 키의 `t`/`w`·`l`·`d` 조각은 디스패처가 보내기 직전 주제를 다시 읽을 때도 읽는다 — 형식이 계약이다.

방해금지 시간대에 걸린 `scheduled_for`는 생성 시점에 시간대 끝으로 미룬다(리마인더는 예외 — 평가 15분 전 알림을 아침으로 미루면 의미가 없다). 디스패처는 **하나의 프로세스**로 돌리고(`ListDueNotifications`에 리스 컬럼이 없는 이유), 전송 실패는 `MarkNotificationFailed`가 `attempts`를 올리며 재시도하다 상한에서 `failed`로 마감한다. 보내기 직전 주제가 사라진 행 — 취소·이동·종료된 평가, 닫힌 창, 비어 버린 요약, 사라진 겹침 — 은 디스패처가 `cancelled`로 마감하고 보내지 않는다(architecture §5.4).

## 7. 핵심 조회

앱 화면(주간 뷰, 위젯, ICS)은 모두 같은 질문이다: **"이 사용자의 [from, to) 구간에 뭐가 있나."** 네 소스를 각각 조회해 Go에서 합친다 — 소스별로 모양이 달라 SQL UNION으로 억지로 맞추는 것보다 낫다.

| 소스 | 쿼리 | 비고 |
|---|---|---|
| 수업/근무 | `ListTimetableOccurrences(user, from_date, to_date)` | 4절의 펼치기 |
| 일회성 일정 | `ListPersonalEvents(user, from, to)` | 구간 겹침 조건 `starts_at < to AND ends_at > from` |
| 평가 | `ListUserEvaluations(user, from, to, include_cancelled)` | 역할, 과제명, 상대 로그인 포함 |
| 열린 슬롯 창 | `ListOpenSlotWindows(user, from, to)` | 뷰 |

충돌 감지는 같은 재료로 `tstzrange(a) && tstzrange(b)`를 돌리면 된다(종일 일정은 빼고 — §6; 테스트 스크립트에 예시). 결과를 테이블로 저장하지 않는다 — 알림 중복은 `dedupe_key`가 막고, 화면은 그때그때 계산해도 사용자당 수십 줄이다.

## 8. 설계 결정 요약

| 결정 | 대안 | 이유 |
|---|---|---|
| `users.id` = 42 user id | 내부 identity + `intra_user_id` | 1:1이 정의상 보장되고 조인 한 번이 준다. 데모는 음수 id로 흡수. |
| 열거형을 `text + CHECK`로 | PostgreSQL `ENUM` | `ALTER TYPE … ADD VALUE`는 트랜잭션 안에서 못 돌아 goose와 마찰. sqlc 쪽은 Go 상수로 커버. |
| `evaluations` 전역 공유 | 사용자별 사본 | 평가자·피평가자가 모두 앱 사용자일 때 상태가 갈라지는 걸 막는다. |
| 팀 테이블 없음 | `teams` 정규화 | 쓰는 속성이 이름·과제뿐이고 불변. |
| 슬롯은 청크 그대로 + 창은 뷰 | 창을 파생 테이블로 유지 | 동기화가 단순해지고 42의 표현과 1:1. |
| 시간표 겹침을 EXCLUDE 제약으로 | 앱 검증만 | 에브리타임 규칙을 DB가 보장; AI 추출 결과도 같은 문에서 걸러진다. |
| 상태 컬럼 대신 시각 컬럼(`cancelled_at`, `filled_at`, `deleted_at`) | `status` enum | 언제 그렇게 됐는지가 같이 남고, 진실이 둘이 되지 않는다. |
| 토큰·세션·피드 비밀은 해시/암호화 저장 | 평문 | DB 유출 = 계정 탈취가 되지 않게. |
| 알림 제목/본문을 생성 시 렌더링해 저장하고, 전송 시 같은 코드로 다시 렌더링해 덮어씀 | 생성 시에만(처음 구현) / 전송 시에만(재료만 저장) | 대기 중인 행도 알림 센터에 읽을 글자가 있고, 보낸 글자는 보낸 시점의 사실·시간대·언어를 따른다. 처음 구현(생성 시에만)은 전날 만든 "내일 14:00"이 당일에 그대로 나가고 그 사이 보이게 된 팀이 "미공개"로 나갔다(2026-10-11 실기기). |
| `raw jsonb` on evaluations | 없음 | API 동작을 아직 다 모르는 단계의 보험. 안정되면 제거 가능. |

## 9. 실제 42 API 응답으로 확인할 것

문서 페이지 대부분이 로그인 뒤에 있어 아래는 기억과 관례에 기댄 부분이다. `tools/intra-probe`(본인 42 계정으로 OAuth를 타고 아래 항목을 자동 판정하는 CLI)를 한 번 돌려 확인하고, 다르면 이 문서와 스키마를 고친다.

| # | 항목 | 상태 (2026-09-14 1차 실행) |
|---|---|---|
| 1 | `/v2/me/slots` 청크가 15분인지, 예약된 청크가 목록에 남는지 | **확인** (2차 실행, `projects` 스코프) — 500개 전부 15분, 예약된 청크 30개가 `scale_team` 객체를 달고 남아 있음 |
| 2 | `scale.duration` 단위(초로 가정) | **확인** — 초. 지난 예약 12건의 청크 합(30/60분)과 `duration`(1800/3600)이 전부 일치 |
| 3 | 피평가자에게 `corrector`가 언제 `"invisible"`인지 | **부분 확인**(3차, 2026-10-08) — 완료된 피평가 27건 모두 corrector 객체가 보임. 반대 방향은 확인됨: corrector 쪽에서 본 예정 평가 2건은 `correcteds`가 `"invisible"`이고 `team` 키가 없다(상대 팀은 시작 전까지 숨김 → `team_id` NULL, 참여자 corrector 한 줄). 피평가자 쪽에서 corrector가 미리 보이는지는 아직 캡처가 없다(참여자 행 없는 경우도 처리하도록 유지) |
| 4 | 합쳐 주는 엔드포인트가 양쪽 역할을 다 주는지 | **확인**(3차) — 둘 다 양쪽 역할을 주되 **완료 여부로 갈린다**: `/v2/me/scale_teams`(파라미터 없음·`filter[future]=true` 모두)는 예정(미완료) 평가만(2건 = as_corrector 2 + as_corrected 0), `/v2/users/:id/scale_teams?range`는 범위가 앞으로 30일을 덮어도 완료된 평가만(42건 = 15 + 27, 예정 2건 빠짐). 동기화는 예정분을 `me`, 완료분을 `users/:id`에서 받는다(5절) |
| 5 | 슬롯 엔드포인트가 `range[begin_at]`/`filter[future]`를 받는지 | **확인** — 둘 다 서버에서 적용됨 (16개/16개) |
| 6 | `/v2/me`의 `projects_users[].project`, `campus[].time_zone`, `campus[].language` | **확인** (35개 프로젝트, Asia/Seoul, ko) |
| 7 | 리프레시 토큰 동작 | **확인** — 갱신되고, 옛 액세스 토큰 즉시 401, 리프레시 토큰 회전. 수명은 여전히 미상 |
| 8 | 레이트 리밋 헤더 | **확인** — `X-Hourly-Ratelimit-Limit/Remaining`, `X-Secondly-Ratelimit-Limit/Remaining` |
| 9 | 42가 예약을 옮기는지, 취소+재예약인지 | 수동 관찰 필요 |
| + | 슬롯 읽기에 필요한 스코프 | **확인** — `projects` 필수 (위 1절) |
| + | scale_team 객체 필드 | **확인** — 완료된 42건에는 기대한 18개 필드가 모두 있음. `flag.name` 관찰값: Ok / Outstanding project / Incomplete work. 완료된 건은 `team.status = finished`. **예정 평가(corrector 쪽, 3차)는 `team` 키 자체가 없다**(`id`·`name`·`project_id`·`status`·`users` 전부), `truant`는 `{}`, `scale`은 있고(`duration` 900도 있음), `filled_at`·`final_mark`는 null인데 `flag.name`은 기본값 "Ok"가 들어 있다 → `team_id` NULL 허용(00006), 디코더는 `filled_at`이 없으면 flag·mark를 버린다 |
| + | `/v2/me/scale_teams`의 `filter[future]` | **확인**(3차) — 받아들여진다. 파라미터 없는 호출과 같은 2건(X-Total=2); `range[begin_at]=지난 1년`은 0건 |
| + | 단건 조회 `/v2/scale_teams/:id` | **불가** — 학생 토큰으로 403 "Access Denied". 모든 평가 정보는 사용자 범위 목록에서만 얻는다 |
| 12 | (탐색) 평가자 쪽 예정 평가의 `scale.id` 로 프로젝트를 알 수 있는지 — `/v2/scales/:id`, `/v2/evaluations/:id`, `/v2/projects/:id/scales`, 완료 객체의 (scale.id, project_id) 수확 | **API로는 불가, 수확으로 구현됨**(4차 `probe-out-1009` → 브랜치 `scale-projects`) — 학생 토큰으로 `/v2/scales/:id`, `/v2/evaluations/:id`, `/v2/projects/:id/scales` 전부 403 "Access Denied". 완료 평가의 (scale.id, team.project_id) 쌍(14개)은 1:1이라 `scale_projects` 표(마이그레이션 00007)에 수확해 팀 없는 예정 평가의 `project_id`를 채운다(5절 D). **한계: 처음 보는 scale 버전(예: 67240)은 누군가 그 scale로 평가를 끝낼 때까지 모른다** — 그때까지 `project_id` NULL, 앱은 `scale.name`("scale 6.3")만 보여 준다 |
| 13 | (탐색) 구독한 42 이벤트 — `/v2/users/:id/events`, `/v2/me/events`, `/v2/events/:id` | **가능**(4차) — `/v2/users/:id/events?range[begin_at]=…`가 구독한 이벤트를 준다(2개, X-Total=2, 둘 다 `kind=conference`). 키: `id, name, description, location, kind, begin_at, end_at, campus_ids, cursus_ids, max_people, nbr_subscribers, waitlist, prohibition_of_cancellation, themes, created_at, updated_at`. `begin_at`/`end_at` 모두 있음. `/v2/events/:id` 단건도 200(같은 키). `/v2/me/events`는 404(없는 경로) |
| 14 | (탐색) 시험 — `/v2/users/:id/exams`, `/v2/exams?filter[campus_id]` | **학생 토큰으로는 불가, 앱 토큰으로 구현됨**(2026-10-14, `probe-out-1014a` + 브랜치 `exam-mirror`): 학생 토큰으로는 `/v2/users/:id/exams`·`/v2/exams?filter[campus_id]` 둘 다 403 "Access Denied"이고 시험은 `/v2/users/:id/events`에도 나오지 않는다(4차·6차). **앱 토큰(client_credentials)으로는** `/v2/campus/69/exams` 200, `/v2/users/212606/exams` 200. 사용자 쪽 목록은 **신청 기준**이다(지난 1년 캠퍼스 81건, 본인 6건 = 본인이 본 시험들). 객체 키: `begin_at, campus, created_at, cursus, end_at, id, ip_range, location, max_people, name, nbr_subscribers, projects, updated_at`(예: 본과정 `EXAM`, 06:00Z~09:00Z, `location` cluster3). 미러는 `exams`·`exam_registrations`(3.2절), 동기화 F(5절), `GET /me/exams`(architecture §5.5); 앱 토큰은 남의 시험도 읽히므로 **본인 42 id로만** 부른다. 픽스처 `internal/intra/testdata/exams.json`은 캡처가 아니라 이 키 모양대로 손으로 쓴 것이다 |
| 15 | (탐색·**쓰기**) 학생 토큰으로 슬롯을 지울 수 있는지(`DELETE /v2/slots/:id`, 15a, roadmap §2 "슬롯 닫기"의 조건)와 만들 수 있는지(`POST /v2/slots`, 15b). 창 하나가 청크 N개일 때 하나를 지우면 나머지가 남는지(창 전부를 닫으려면 N번인지), POST 응답이 청크 N개인지 하나인지, 통하는 파라미터 조합(apidoc: 튜터가 아니면 `user_id`를 못 준다) | **확인(5차, 2026-10-13, `tools/intra-probe -write`): 15a OK, 15b OK.** 15a: `DELETE /v2/slots/:id`는 학생 토큰으로 204(본문 없음). 삭제는 청크 단위라 창 전부를 닫으려면 청크 수만큼 호출한다(2청크 창에서 1개를 지우면 1개가 남는다). 예약된 청크(`scale_team`이 null이 아닌 것)의 삭제는 시험하지 않았고 서버는 보내면 안 된다. 지금 스코프(`public projects`)로 쓰기가 되므로 재로그인은 필요 없다. 15b: `POST /v2/slots`는 `slot[user_id]`(본인 id)가 있어야 201이고 없으면 404 `{}`(apidoc의 "튜터가 아니면 `user_id`를 못 준다"와 다르다). 응답은 청크 배열(`id`, `begin_at`, `end_at`, `scale_team`, `user`)이라 재조회 없이 id를 안다. 30분(청크 2개)만 시험했다. 결정: "닫기"는 v1.1 순서 ⑦로 들여오고 "열기"는 가능하지만 자동 열기는 하지 않는다(roadmap §2). 호출 예산은 §5 |
| 16 | (탐색) 로그타임: `/v2/users/:id/locations_stats`(상태, `begin_at`/`end_at` 형식, 날짜 → `HH:MM:SS.ffffff`, 날짜 키가 캠퍼스 시간대의 날인지 UTC의 날인지, 접속 중인 세션이 오늘에 들어가는지, 이달 합계)와 `/v2/users/:id/locations`(세션 필드 `begin_at`·`end_at`(null = 접속 중)·`host`·`campus_id`, 한 페이지 최대) 중 홈 탭 "이번 달 공부 시간"을 위해 무엇을 미러할지. `/v2/me`의 `location`은 이미 안다 | **확인(5차, 2026-10-13, 읽기만) → 구현됨(2026-10-13, 브랜치 `logtime-mirror`, 마이그레이션 00009): `locations`를 미러한다.** `locations_stats`는 학생 토큰으로 403(파라미터 유무·`time_zone`과 무관). `/v2/users/:id/locations`는 200이고 세션마다 `begin_at`, `end_at`(null = 접속 중), `host`, `campus_id`, `primary`가 온다(`page[size]=100` 통함, 이달 9개 1페이지; `user` 객체에 이메일·전화가 실려 오지만 디코더는 id만 본다). 구현은 5절 E: 캠퍼스 시간대(`campuses`) 자정 기준으로 날짜별 합계만 `logtime_days`에 저장하고 `host`·세션 시각은 저장하지 않는다(개인정보 처리방침 1절). 호출 빈도는 5절 예산 문단(시간당 1회, 앱이 청하면 15분). API는 `GET /me/logtime?month=YYYY-MM`(architecture §5.5), 켜기는 계정 단위다(데모는 항상, `LOGTIME_PILOT_LOGINS`의 로그인은 스위치와 무관하게, 전원은 `LOGTIME_ENABLED`). 기준치는 `LOGTIME_BASELINES=69:40/80`(캠퍼스별 서버 설정, 경산의 월 지원 기준; 기본값은 없어 다른 캠퍼스는 빈 배열). **남은 확인**: (1) 접속 중 세션이 `end_at: null`로 오는지는 2026-10-14 클러스터 재실행으로 본다(어느 쪽이든 동작한다: null이면 지금까지, 아니면 받은 값까지 센다). (2) 날짜 기준과 접속 중 세션 처리는 배포 뒤 인트라 프로필의 로그타임 달력과 하루 단위로 대조한다(handover §7). (3) `primary=false` 세션(한 번에 두 자리에 로그인)을 인트라가 로그타임에 넣는지는 모른다. 지금은 겹침 없이 전부 더한다. **2026-10-14 파일럿 확인**: 운영자 계정의 10/8 5.50h, 10/9 12.90h가 인트라 달력과 일치해 (2)의 날짜 기준(캠퍼스 시간대)은 확인됐다. 접속 중 세션 처리와 (3)은 그대로 남는다. 같은 날 **하루 상한**(브랜치 `logtime-daily-cap`, 마이그레이션 없음): 12.90h처럼 12시간을 넘는 날이 실제로 있고 경산은 지원금 산정 때 하루 12시간까지만 인정하므로 `LOGTIME_DAILY_CAP_HOURS=69:12`(캠퍼스별, 읽을 때만 적용, 저장은 원값)로 API에 `daily_cap_hours`와 날짜별·달 `counted_seconds`를 더했다(3.2절) |

2차 실행에서 더 알게 된 것:

- **파라미터 없는 `/v2/me/slots`는 전체 이력을 돌려준다**(`X-Total: 860`, 2025년 초부터의 청크 전부). 동기화는 반드시 `range[begin_at]`을 붙인다 — 이 계정 기준 미래 청크는 16개뿐이라 한 페이지로 끝난다.
- 슬롯에 박혀 오는 `scale_team`은 **요약본**이다: `id, begin_at, corrector, correcteds, filled_at, final_mark, flag, truant, scale_id, comment, feedback, created_at, updated_at`만 있고 `scale`(duration)과 `team`은 `null`. 따라서 `slots.evaluation_id`는 이 id로 연결하되, 평가 자체(길이·과제)는 `scale_teams` 엔드포인트에서 받은 행이 원천이다. 요약본만 있고 본체가 아직 없는 청크는 `booked` + `evaluation_id NULL`로 들어간다(스키마의 약한 CHECK가 이 경우를 위한 것).
- 지난 예약 12건은 청크 합이 30분 또는 60분이었다 — `scale.duration`이 1800/3600으로 온다면 초 단위 확정.
- `/v2/me/scale_teams?range[begin_at]=…`도 동작한다(최근 30일 = 0건, 마지막 평가가 8월 8일이라 일관됨).

3차 실행(2026-10-08, 본인이 corrector인 예정 평가 2건이 있을 때, `probe-out-1008/`)에서 더 알게 된 것:

- **`/v2/users/:id/scale_teams?range[begin_at]=…`는 범위가 앞으로 30일까지여도 완료된(filled) 평가만 돌려준다**(42건). 예정 평가 2건은 안 나온다.
- **`/v2/me/scale_teams`(파라미터 없음)와 `?filter[future]=true`는 예정 평가만 돌려준다**(2건, 둘 다 corrector). `?range[begin_at]=지난 1년`은 0건.
- 예정 평가(corrector 쪽) 객체: `team` 키 자체가 없다(id·name·project_id·status·users 전부 없음). `correcteds`는 `"invisible"`, `corrector`는 본인 객체, `truant`는 `{}`, `scale`(duration 포함)은 있음, `filled_at`·`final_mark`는 null이지만 `flag.name`은 기본값("Ok")이 들어 있다. `scale.duration`에 900(15분)도 있다.
- 결과: 그때까지의 동기화(`users/:id`만 호출)로는 운영 DB의 `evaluations`에 예정 평가가 한 줄도 없었고, 앱·알림·피드에 예약된 평가가 안 보였다. 슬롯 미러는 정상이었다(예약된 청크는 `booked`, 완충 청크는 `deleted`). 고친 흐름이 5절의 A·B·C다.

4차 실행(2026-10-08, 탐색 12~14, `probe-out-1009/`; 번호는 `tools/intra-probe/README.md`의 보고서 번호)에서 알게 된 것:

- **scale → 프로젝트는 학생 토큰으로 못 푼다.** `/v2/scales/:id`, `/v2/evaluations/:evaluation_id`, `/v2/projects/:id/scales` 모두 403(첫 프로젝트에서 거부돼 나머지 34개는 호출하지 않음). 예정 평가 객체에는 `scale.evaluation_id`(9559)와 `scale.name`("scale 6.3")만 있다.
- 유일한 경로는 **완료 객체 수확**이다: 완료 평가의 `scale.id`와 `team.project_id`는 1:1이고(14쌍, scale마다 프로젝트 하나), 어느 사용자든 그 scale로 평가를 한 번 끝내면 대응을 알 수 있다. 다만 새 scale 버전(여기서는 67240)은 누군가 완료하기 전까지 모른다. 구현(브랜치 `scale-projects`, 2026-10-09): 공유 미러 `scale_projects`(3.2절)와 5절 D — 사용자당 한 번 완료 이력 전체에서 쌍을 수확하고, 이후 매 동기화의 `team` 있는 객체에서도 수확하며, 팀 없는 예정 평가는 업서트 때 표에서 과제를 찾고, 새 쌍은 NULL 줄을 소급한다. 이력 읽기의 실패는 동기화를 막지 않고 하루 뒤 다시 시도하며, 이력 디코더는 쌍만 느슨하게 읽는다(`fix-harvest-nonfatal`, 마이그레이션 00008).
- **이벤트는 받을 수 있다.** `/v2/users/:id/events?range[begin_at]=…`가 구독 이벤트만 돌려주고 `begin_at`/`end_at`/`location`/`kind`가 있어 시간표 옆에 놓기에 충분하다. `/v2/me/events`는 없는 경로(404 HTML). 이벤트 객체에는 사용자 정보가 없다.
- **시험은 못 받는다.** `/v2/users/:id/exams`, `/v2/exams` 모두 403. 시험이 `kind=exam` 이벤트로 이벤트 목록에 섞여 오는지는 시험을 등록한 상태에서 다시 돌려 봐야 안다.

남은 것은 3번의 나머지 반쪽(피평가자 쪽에서 corrector가 미리 보이는지)과 9번(예약 이동)이며, 본인이 피평가자로 예약된 평가가 있을 때 프로브를 한 번 더 돌려 확인한다. 그때까지 동기화는 corrector 참여자 행이 없는 경우도 정상으로 취급한다. 시험(14번)은 2026-10-14에 앱 토큰으로 풀렸다; 구독 이벤트(13번)는 아직 미러하지 않는다(roadmap §2).

## 10. 검증 내역

샌드박스의 PostgreSQL 16.13에서 다음을 실행했다.

- 마이그레이션 5개 **up → down → up** 왕복 (트랜잭션 단위, goose 섹션 그대로).
- 제약조건 테스트: 데모 id 불변식, 참여자 PK·단일 corrector, `end_at > begin_at`, `free` 청크에 evaluation_id 금지, 시간표 기간·요일·길이·**겹침(EXCLUDE)**·복합 FK, 리드 타임 양수, 방해금지 쌍, iOS 전용 `push_env`, 푸시 토큰 유니크 — 각각 의도한 SQLSTATE로 실패.
- 뷰: 14:00–16:00(8청크) 중 14:30–15:00이 예약된 경우 `open_slot_windows`가 14:00–14:30(2청크), 15:00–16:00(4청크)의 두 창을 낸다. 삭제된 청크와 다른 날 청크는 창에 합쳐지지 않는다.
- 시간표 펼치기: KST 월 09:00 → `2026-09-14T00:00Z`, 두 세트 합집합, 주간 4회 발생.
- 충돌 감지: 평가(수 14:00–15:00 KST)와 개인 일정(수 13:30–15:00) 겹침 1건만 검출, 수업(수 09:00–10:30)은 미검출.
- 알림 dedupe(같은 키 2회 삽입 → 1줄), `updated_at` 트리거, 동기화 리스 획득(`FOR UPDATE SKIP LOCKED`), 사라진 평가 취소 판정, 계정 삭제 시 캐스케이드(슬롯·시간표·칸·알림·기기·동기화 상태가 함께 삭제되고, 공유 미러(`evaluations`, `evaluation_participants`)와 `intra_users`는 생존 — 그중 다른 사용자가 뒤에 없는 줄은 다음 정리 작업이 지운다, `internal/cleanup` 테스트).
- `db/queries/*.sql`의 24개 쿼리 전부 스키마에 대해 `PREPARE` 통과. `UpsertEvaluation`의 `previous_begin_at`(스냅샷 서브쿼리)이 신규 삽입에서 NULL, 갱신에서 이전 값을 돌려주는 것을 확인.

sqlc 바이너리는 샌드박스 네트워크 정책으로 받지 못해 `sqlc generate`는 돌리지 못했다. 쿼리는 sqlc가 요구하는 형태(`-- name:` 주석, 파라미터 명시 캐스트)로 써 두었으니 로컬에서 한 번 돌려 볼 것.

2026-10-08(`fix-upcoming-evals`, 로컬 postgres:16): 마이그레이션 6개 **up → reset → up**, `db/model_test.sql`에 팀이 숨겨진 예정 평가(503, `team_id NULL`, corrector 한 줄)를 넣어 뷰·취소 판정·캐스케이드까지 22개 NOTICE ok, CI와 같은 sqlc 1.31.1로 생성물 일치.

2026-10-09(`fix-harvest-nonfatal`, 로컬 postgres:16): 마이그레이션 8개 **up → reset → up**, `db/model_test.sql` 24개 NOTICE ok, sqlc 1.31.1 생성물 일치. 동기화 시나리오에 D 실패(502·403 → 동기화 성공, 시도 시각 기록, 24시간 안 재호출 없음, 하루 뒤 재시도 성공)와 이상한 이력 객체 건너뛰기 테스트를 추가했다(`internal/syncer/engine_test.go`, `internal/intra`의 디코더 표·클라이언트 테스트).

2026-10-13(`logtime-mirror`, 로컬 postgres:16): 마이그레이션 9개 **up → reset → up**, `db/model_test.sql` 28개 NOTICE ok(`logtime_days`의 음수·중복·비사용자 거부, 배열 업서트, 캐스케이드, `campuses` 생존 추가), sqlc 1.31.1 생성물 일치, redocly lint 통과. 테스트: 순수(`perDay` 자정·월 경계·여러 날 세션·접속 중 세션, `logtimeRange`·`reduceLogtime`의 월 경계와 서반구 캠퍼스), 디코더 표(열린 세션, `host`·이메일 무시, 이상한 객체 건너뛰기), 클라이언트(페이지 넘김·range 파라미터·잘림·403), 엔진 시나리오(켜졌을 때 미러·캠퍼스 학습·1시간/15분 간격·세션이 사라진 날의 줄 삭제, `/v2/me`·locations 실패와 잘림이 동기화를 막지 않음, 토큰 사망은 일시정지, 꺼져 있으면 호출 없음), API(`GET /me/logtime`의 달·시간대·기준치·`as_of`·꺼짐·데모), 로그인의 `campuses` 기록, 데모 시드의 이달 로그타임과 합성 캠퍼스. 같은 날 2차: 계정 단위 켜기(스위치 꺼짐 + 파일럿 / 꺼짐 + 데모 / 꺼짐 + 나머지 / 켜짐)를 API와 엔진 양쪽에서, 목록에 없는 캠퍼스·모르는 캠퍼스·캠퍼스 없음의 `baseline_hours`가 빈 배열인 것, `*`가 설정에서 거부되는 것.

2026-10-14(`logtime-daily-cap`, 마이그레이션·쿼리 변경 없음, sqlc 생성물 그대로): redocly lint 통과, oapi-codegen 생성물 일치. 테스트: 설정(`LOGTIME_DAILY_CAP_HOURS`의 공백·중복·0·25·소수·슬래시·와일드카드 거부, 기준치 오류와 함께 보고), 순수(`countedSeconds`: 상한 없음, 미만, 정확히, 1초 초과, 12.90h, 25시간 날), API(`GET /me/logtime`: 상한 있는 캠퍼스의 날짜별·달 `counted_seconds`와 원값 `seconds`·`total_seconds`, 항목 없는 캠퍼스·모르는 캠퍼스·캠퍼스 없음의 `daily_cap_hours: null`, 데모의 합성 캠퍼스, 설정 자체가 없을 때, 꺼진 계정), 데모 시드(고정 날짜 다섯 가지로 13.5시간 날의 위치와 없음).

2026-10-14(`exam-mirror`, 마이그레이션 00010, 로컬 postgres:16): 마이그레이션 10개 **up → reset → up**, `db/model_test.sql` 33개 NOTICE ok(`exams`의 `end_at > begin_at`, 신청 중복·비사용자·모르는 시험 거부, 시험 종류의 kind 검사 통과, 계정 삭제 때 신청 캐스케이드·시험 줄 생존 추가), sqlc 1.31.1 생성물 일치, redocly lint 통과. 테스트: 클라이언트(앱 토큰 캐시·만료 5분 전 재발급·401에 한 번 재발급 뒤 재시도·거듭 거부되면 401 그대로, 토큰 엔드포인트 오류 분류, 시험 페이지·range 파라미터·잘림·이상한 객체 건너뛰기·`campus`가 문자열이어도 시험은 유지, 403·503 분류, 오류 문자열에 시크릿·토큰 없음, 픽스처 `exams.json`), 엔진 시나리오(켜졌을 때 미러·범위·6시간/15분 간격·사라진 신청 삭제·옮겨진 시험 갱신·시험 줄 생존, 502·403×2·429가 동기화를 막지 않고 신청을 건드리지 않음·일시정지 없음, 기본 꺼짐·파일럿·전원, 잘린 목록은 사라진 신청을 지우지 않음), 설정(`EXAMS_ENABLED`·`EXAMS_PILOT_LOGINS`, 로그타임과 독립), 정리(끝난 지 8일 삭제·6일 유지·신청 캐스케이드·알림 이력 생존), API(`GET /me/exams`: 범위·겹침·종일 제외·시험 시간의 열린 창·범위 가장자리·검증·세션·`as_of` null·계정 단위 켜기·데모), 알림(버전 파싱, 최근 기기 판정 표: 전부 1.1/섞임/14일 넘은 1.0 무시/무효화된 기기 무시/최근 기기 없음/버전 미보고, 키 파싱 `x`, 계획: 리드·겹침·창별 `exam_slot_open`·진행 중 시험·끝난 시험·영어·장소 없음·`ExamNotices` 없으면 없음, 요약의 시험 줄, 사라진 주제 판정 표, 훅: 최근 1.0 기기 → 없음·1.1 기기를 더해도 1.0이 2일 전 것이면 없음·1.0이 15일 전 것이면 계획·데모 계정: `DEMO_EXAM_NOTICES` 꺼짐이면 1.1 기기만 있어도 없음, 켜짐이면 기기 규칙·창 닫힘/재개·시험 이동·신청 철회, 디스패처: 재렌더링·이동·철회·창 닫힘·끝난 시험 취소), 데모 시드(다음 날 15~18시 시험·신청·열린 창 겹침, 시험 알림은 `DEMO_EXAM_NOTICES` 꺼짐이면 1.1 기기가 있어도 없음, 켜짐이면 기기 규칙대로: 1.1만 → 계획, 1.0 심사관 기기가 더해지면 없음).

## 11. 다음 단계

1. **첫 동기화 코드로 9절 확인.** 결과에 따라 `slots.booking`, `duration_seconds`, 호출 횟수를 조정.
2. `sqlc.yaml` 작성 후 `sqlc generate`:

```yaml
version: "2"
sql:
  - engine: postgresql
    schema: db/migrations
    queries: db/queries
    gen:
      go:
        package: dbgen
        out: internal/dbgen
        sql_package: pgx/v5
        emit_json_tags: true
        emit_pointers_for_null_types: true
```

3. 마이그레이션 적용: `goose -dir db/migrations postgres "$DATABASE_URL" up` (DB 사용자에게 `CREATE EXTENSION btree_gist` 권한이 필요하다 — 관리형 DB라면 대부분 허용).
4. 서버 아키텍처 설계로 넘어감: 패키지 경계(auth / intra client / sync worker / notifier / api), OpenAPI 스펙 우선(oapi-codegen), 데모 계정 시드.
