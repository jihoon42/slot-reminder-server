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

호출은 600 ms 간격(2 req/s 제한)이고 전부 합쳐 20회 안팎이라 시간당 예산에 영향이 없다. 마지막에 refresh_token 갱신을 한 번 해 보는데, 이때 **처음 받은 액세스 토큰이 무효화될 수 있다**(그게 확인 항목 중 하나다). 원치 않으면 `-skip-refresh`.

## 결과

- `probe-out/report.md` — 항목별 판정(OK / DIFFERS / UNKNOWN / MANUAL)과 근거.
- `probe-out/raw/*.json` — 원본 응답. **다른 사람의 로그인이 들어 있으니 커밋하지 말 것**(루트 `.gitignore`에 포함). 나중에 intra 클라이언트 패키지의 테스트 픽스처로 재사용한다.
- `probe-out/capture.json` — 메타데이터. 토큰 자체는 저장하지 않는다.

리포트 1번에 `status 403`이 찍히면 토큰에 `projects` 스코프가 없는 것이다. 인트라 앱 설정에서 "Manage teams, slots and all projects related stuff"가 켜져 있는지 확인하고 다시 돌린다(앱 설정을 바꾸면 Authorize 화면이 다시 뜬다).

`/v2/me/scale_teams` 계열은 예정된 평가만 돌려주는 것으로 보인다(지난 1년 범위로 물어도 0건). 지난 평가는 `/v2/users/:id/scale_teams` 계열이 준다(2026-09-14 확인, 42건). `/v2/scale_teams/:id` 단건 조회는 학생 토큰으로 403.

UNKNOWN이 나오면 대개 데이터가 없어서다: 슬롯을 하나 열어 두고, 가능하면 누가 예약한 상태에서(또는 내가 남의 슬롯을 예약한 상태에서) 다시 돌리면 2·3번 항목이 판정된다.
