# 배포 런북 — 작은 VM + Docker Compose

작성일: 2026-09-15 · 결정: VM 1대(1 GB RAM, Ubuntu LTS, 서울) + `deploy/docker-compose.yml`. 도메인은 `api.<도메인>` 하나. 백업은 VM 안에서 일 1회 `pg_dump`, 주 1회 맥으로 복사. 설계 근거는 `docs/architecture.md` §3·§10, 현재 상태는 `docs/handover.md`.

**실제 VM(2026-09-15)**: Azure(기존 크레딧), Korea Central, Ubuntu 24.04 LTS, 2 vCPU / 1 GB, 디스크 64 GB, 공인 IP `52.231.68.106`, 관리자 `azureuser`(무암호 sudo), 도메인 `api.slotremind.com`(가비아 DNS, A 레코드, TTL 300). 아래의 `azureuser@…`·`api.<도메인>`이 그것이다. 42 앱은 기존 dev 앱을 그대로 쓰고 redirect URI만 추가했다. **첫 배포 2026-09-15**(이미지 `sha-985243d`); `check-sync.sh` cron은 `~/slotreminder/check-sync.log`에 남는다.

한 가지 손버릇: `ssh … 'bash -s' <<EOF` 로 원격 스크립트를 넣을 때 `docker compose exec`는 stdin을 삼켜 스크립트의 나머지를 먹는다 — 그런 명령엔 `</dev/null`을 붙인다.

## 1. 구성

```mermaid
flowchart LR
    apps[앱 / 캘린더 앱 / 42 콜백] -->|443| caddy[caddy:2<br/>TLS 자동]
    caddy -->|app:8080| app[slotreminder serve<br/>API + 워커 ROLE=all]
    app --> pg[(postgres:16<br/>내부 네트워크만)]
    migrate[slotreminder migrate up<br/>매 up 마다 먼저 실행 후 종료] --> pg
    backup[backup 사이드카<br/>일 1회 pg_dump] --> pg
    backup --> dir[~/slotreminder/backups]
    dir -.->|주 1회 fetch-backup.sh| mac[맥]
```

| 파일 (`deploy/`) | 역할 |
|---|---|
| `docker-compose.yml` | 서비스 5개: `postgres`, `migrate`(한 번 돌고 종료), `app`, `caddy`, `backup`. 메모리 상한(app 256 MB, postgres 320 MB, caddy 128 MB, backup 64 MB)으로 1 GB VM을 지킨다 |
| `Caddyfile` | `{$DOMAIN}` → `app:8080`, Let's Encrypt 자동, JSON 접근 로그. 경로 규칙은 없다 — 개인정보 처리방침·지원 페이지(`/privacy`, `/support`)도 앱이 서빙한다(`internal/api/site/`의 HTML을 바이너리에 임베드; 바꾸면 이미지 재배포가 곧 반영이다) |
| `.env.example` | `.env`의 견본. `DATABASE_URL`·`PUBLIC_BASE_URL`·`LISTEN_ADDR`·`TRUST_PROXY`·`LOG_FORMAT`은 compose가 채우므로 여기엔 없다 |
| `backup.sh` | backup 컨테이너 안에서 도는 루프: 시작 시 1회 + 매일 `BACKUP_HOUR`(`TZ`) → `backups/slotreminder-YYYYMMDD-HHMM.dump`(custom 포맷, 압축), `latest.dump` 링크, `BACKUP_KEEP`개 보존 |
| `check-sync.sh` | cron용 경보: `/healthz` 200, 컨테이너 전부 healthy, 10분 이상 밀린 동기화 없음, 일시정지가 아닌 계정 중 3시간 넘게 성공한 동기화가 없는 행 없음(반복 실패를 잡는다. 실패한 동기화는 백오프로 다시 예약되므로 밀린 행으로는 안 보인다, 2026-10-17). 문제 있을 때만 출력하고 1로 끝난다 |
| `fetch-backup.sh` | 맥에서 실행: VM의 `latest.dump`를 `~/Backups/slotreminder/`로 복사, 최근 8개만 보존 |
| `fetch-backup.launchd.plist` | 위 스크립트를 월요일 09:00에 돌리는 macOS LaunchAgent 견본(`__REPO__`·`__HOST__`·`__HOME__` 치환) |

이미지는 `ghcr.io/jihoon42/slot-reminder-server`. CI(`.github/workflows/ci.yml`의 `image` 잡)가 `main` 푸시와 `v*` 태그마다 linux/amd64 + linux/arm64로 빌드해 `latest`·`sha-xxxxxxx`·`vX.Y.Z` 태그로 올린다. **VM에서는 빌드하지 않는다**(1 GB에서 Go 빌드는 무리고, 재현성도 이미지 쪽이 낫다). 이미지는 distroless·nonroot·6 MB, 컨테이너 HEALTHCHECK는 `slotreminder healthcheck`(자기 `/healthz`를 두드린다). `Dockerfile`의 `fake-intra` 타깃(`--target fake-intra`)은 로컬 데모 스택(`docker-compose.demo.yml`, README) 전용이고 기본 타깃(배포 이미지)은 그대로다.

## 2. 준비 목록 (한 번)

| 항목 | 값 / 어디서 |
|---|---|
| VM | Ubuntu 24.04 LTS, 1 GB RAM 이상, 디스크 20 GB 이상, 인바운드 22·80·443. 아키텍처는 amd64·arm64 아무거나(이미지가 둘 다). Azure면 아래 "Azure로 만들 때" |
| 도메인 | `api.<도메인>` A 레코드(IPv6가 있으면 AAAA도) → VM 공인 IP. `up` 전에 전파돼 있어야 인증서가 나온다 |
| GHCR 읽기 토큰 | GitHub → Settings → Developer settings → Personal access tokens (classic) → `read:packages`. 저장소가 private이라 패키지도 private이다 |
| 42 앱 | 인트라 Settings → API → 앱 → redirect URI에 `https://api.<도메인>/v1/auth/callback` **추가**(localhost 것은 개발용으로 남긴다). 클라이언트 시크릿은 **28일마다 만료**되므로 교체 주기도 28일이다: 만료 전에 인트라 앱 페이지에서 새 시크릿을 받아 `.env`의 `INTRA_CLIENT_SECRET`을 바꾸고 `docker compose up -d app`(사용자 재로그인은 필요 없다). 달력에 28일 반복 알림을 둔다. 놓치면 로그인이 `intra_denied`로 돌아오고 모든 계정의 토큰 갱신·앱 토큰 발급이 `invalid_client`로 실패해 `check-sync.sh`가 3시간 뒤 경보한다(§7, §10) |
| 비밀 | 맥에서 `make gen-keys`(`STATE_HMAC_KEY`, `TOKEN_ENC_KEYS`), `openssl rand -base64 24`(`POSTGRES_PASSWORD`), `DEMO_CODE`(8자 이상) |

`TOKEN_ENC_KEYS`는 운영용을 새로 만들고, 그 뒤로는 바꾸지 않는다(바꾸면 저장된 42 토큰을 못 풀어 전원 재로그인, `docs/handover.md` §5).

**Azure로 만들 때** (포털이든 CLI든 이 값이면 런북과 맞는다):

| 항목 | 값 |
|---|---|
| 리전 | `koreacentral`(서울) — 도쿄면 `japaneast` |
| 크기 | 1 GB RAM 이상의 B 시리즈(`Standard_B1s` 1 vCPU/1 GiB, `Standard_B2ts_v2` 2 vCPU/1 GiB). B1ls(0.5 GiB)는 부족 |
| 이미지 | Ubuntu Server 24.04 LTS (CLI 별칭 `Ubuntu2404`) |
| 공인 IP | **Standard SKU · Static** — 중지/시작해도 A 레코드가 안 바뀐다 |
| NSG 인바운드 | 22(가능하면 내 IP만), 80, 443 TCP. 443 UDP(HTTP/3)는 선택. 확인: 맥에서 `nc -z -G 5 <IP> 80` — 아직 아무것도 안 듣고 있으면 "refused"(열림), 무응답이면 NSG가 막은 것 |
| 관리자 | 이미지 기본 `azureuser`(무암호 sudo). 런북의 `azureuser@`가 이것 |

```sh
az group create -n slotreminder -l koreacentral
az network public-ip create -g slotreminder -n slotreminder-ip --sku Standard --allocation-method Static
az vm create -g slotreminder -n slotreminder -l koreacentral --image Ubuntu2404 --size Standard_B1s \
  --admin-username azureuser --generate-ssh-keys --public-ip-address slotreminder-ip --nsg-rule SSH --os-disk-size-gb 30
az vm open-port -g slotreminder -n slotreminder --port 80,443 --priority 1010
az network public-ip show -g slotreminder -n slotreminder-ip --query ipAddress -o tsv   # → api.<도메인> A 레코드
```

## 3. VM 준비

기본 사용자(Azure는 `azureuser`)로:

```sh
sudo apt-get update && sudo apt-get -y upgrade && sudo apt-get install -y ufw curl
# 1 GB RAM: 이미지 pull·postgres·앱이 겹칠 때를 위해 스왑 1 GB
sudo fallocate -l 1G /swapfile && sudo chmod 600 /swapfile && sudo mkswap /swapfile && sudo swapon /swapfile
echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab
# 방화벽: SSH, HTTP(인증서 발급·리다이렉트), HTTPS(+HTTP/3)
sudo ufw allow OpenSSH && sudo ufw allow 80/tcp && sudo ufw allow 443/tcp && sudo ufw allow 443/udp && sudo ufw --force enable
# Docker (공식 저장소; compose 플러그인 포함, v2.24 이상이면 된다)
curl -fsSL https://get.docker.com | sudo sh && sudo usermod -aG docker "$USER"
# 컨테이너 로그 회전(기본은 무제한)
sudo tee /etc/docker/daemon.json >/dev/null <<'JSON'
{ "log-driver": "json-file", "log-opts": { "max-size": "20m", "max-file": "5" } }
JSON
sudo systemctl restart docker
exit   # 다시 로그인해야 docker 그룹이 적용된다
```

다시 로그인한 뒤 GHCR 로그인(토큰은 화면에 남기지 말 것):

```sh
docker compose version
echo '<read:packages 토큰>' | docker login ghcr.io -u jihoon42 --password-stdin
```

Docker는 published 포트를 ufw를 우회해 연다 — compose가 여는 것은 caddy의 80/443뿐이고 postgres는 포트를 내지 않으므로 그대로 두면 된다.

## 4. 첫 배포

맥에서:

```sh
scp -r deploy/ azureuser@<VM_IP>:~/slotreminder
```

VM에서:

```sh
cd ~/slotreminder
cp .env.example .env && chmod 600 .env
nano .env        # DOMAIN, ACME_EMAIL, POSTGRES_PASSWORD, INTRA_CLIENT_ID/SECRET, STATE_HMAC_KEY, TOKEN_ENC_KEYS 는 반드시
docker compose pull
docker compose up -d          # postgres → migrate(종료) → app → caddy, backup
docker compose ps             # app: running (healthy), migrate: exited (0)
docker compose logs -f app    # "http server listening", "worker started" 가 보이면 Ctrl-C
curl -s https://api.<도메인>/healthz   # {"status":"ok","version":"sha-…"}
```

인증서는 caddy가 첫 시작에서 받는다(DNS가 아직이면 `docker compose logs caddy`에 ACME 실패가 찍히고 재시도한다). 마지막으로 브라우저에서 `https://api.<도메인>/v1/auth/login?platform=ios` → 42 로그인 → `slotreminder://auth?code=…`로 돌아오면 왕복이 된 것이다(`docker compose logs app`의 `"msg":"login"`, 잠시 뒤 `"msg":"sync"` — 운영 로그는 JSON이다).

## 5. 업데이트와 롤백

```sh
cd ~/slotreminder
docker compose pull && docker compose up -d   # migrate가 먼저 돌고 app이 새 이미지로 재시작(수 초 중단)
docker compose ps && docker compose logs --since 5m app
```

롤백은 `.env`의 `IMAGE=ghcr.io/jihoon42/slot-reminder-server:sha-<이전 커밋>`으로 바꾸고 다시 `docker compose up -d`. 마이그레이션은 앞으로만 호환되게 쓰므로(architecture §10) 이전 이미지는 새 스키마 위에서도 돈다. 태그 목록은 GitHub → Packages.

워커는 프로세스 하나여야 한다(architecture §3): `app`을 `--scale`하지 않는다.

## 6. 백업

- **VM 안**: `backup` 서비스가 시작 시 1회, 이후 매일 `BACKUP_HOUR`(기본 04:00 `TZ`)에 `~/slotreminder/backups/slotreminder-YYYYMMDD-HHMM.dump`를 만들고 `latest.dump`를 갱신하며 `BACKUP_KEEP`(기본 14)개만 남긴다. 확인: `docker compose logs backup`, `ls -l backups`. 수동: `docker compose exec backup bash /backup.sh once`.
- **맥으로(주 1회)**: `deploy/fetch-backup.sh azureuser@api.<도메인>` → `~/Backups/slotreminder/`. 맥 쪽 사본은 **최근 8개만** 남기고 더 오래된 것은 스크립트가 지운다(`KEEP`으로 조정; 개인정보 처리방침 3항의 "최근 8주분"이 이 숫자다). 자동화는 cron이 아니라 **launchd**(`deploy/fetch-backup.launchd.plist`, 월요일 09:00) — 맥이 자고 있어 놓친 회차를 깨어난 뒤 한 번 돌려 주기 때문이다. 설치 명령은 plist 머리의 주석에 있고, 로그는 `~/Backups/slotreminder/fetch.log`. SSH 키가 암호 없이(또는 키체인·agent로) 쓰여야 하고, `api.<도메인>`의 호스트 키가 `known_hosts`에 있어야 한다(첫 수동 실행에서 확인).
- **복구** (2026-09-15 로컬에서 연습함 — 두 경로 모두 성공):

```sh
cd ~/slotreminder
# (a) 덤프가 멀쩡한지 새 DB에 풀어 본다 — 서비스 영향 없음
docker compose exec backup createdb restore_test
docker compose exec backup pg_restore --no-owner --dbname=restore_test /backups/latest.dump
docker compose exec backup psql -d restore_test -c 'SELECT count(*) FROM users; SELECT max(version_id) FROM goose_db_version;'
docker compose exec backup dropdb restore_test
# (b) 실제 복구: 앱을 멈추고 덮어쓴다
docker compose stop app
docker compose exec backup pg_restore --clean --if-exists --no-owner --dbname=slotreminder /backups/<파일>.dump
docker compose start app && docker compose ps
```

맥 사본으로 복구할 때는 먼저 `scp ~/Backups/slotreminder/<파일>.dump azureuser@api.<도메인>:~/slotreminder/backups/` 하고 (b). 새 VM으로 통째로 옮길 때는 `deploy/`와 **같은 `.env`**(특히 `TOKEN_ENC_KEYS`)를 넣고 `docker compose up -d postgres` → (b) → `docker compose up -d`.

## 7. 경보

- `check-sync.sh`를 10분마다: `crontab -e` → `MAILTO=you@example.com` 줄과 `*/10 * * * * /home/azureuser/slotreminder/check-sync.sh`. 메일 대신 웹훅이면 `… || curl -s -X POST <webhook> -d "slotreminder: $(…)"`처럼 감싼다. 검사 내용: `https://<DOMAIN>/healthz` 200, `docker compose ps`의 컨테이너 전부 healthy(migrate 제외), `sync_states`에 `next_sync_at`이 10분 이상 지난 행이 없음, 일시정지(`paused_reason`)가 아닌 계정 중 마지막 성공 동기화(`last_success_at`, 한 번도 없으면 가입 시각)가 3시간 이전인 행이 없음(architecture §10). 마지막 규칙이 반복 실패를 잡는다(2026-10-17): 실패한 동기화는 백오프(최대 1시간)로 다시 예약되므로 `next_sync_at`은 밀리지 않고, 성공 시각만 멈춘다. 경보 줄에는 사용자 수, 연속 실패 최대치, `last_error` 종류가 붙는다(엔진의 오류 문자열이라 토큰이나 다른 사용자의 정보는 들어가지 않는다). 스크립트를 고치면 VM에도 복사한다: 맥에서 `scp deploy/check-sync.sh azureuser@api.<도메인>:~/slotreminder/` 뒤 VM에서 한 번 손으로 돌려(`~/slotreminder/check-sync.sh; echo $?`) 출력 없이 0인지 본다.
- 밖에서 한 번 더: UptimeRobot 같은 무료 감시로 `https://api.<도메인>/healthz` 5분 간격(선택). `/healthz`는 GET·HEAD 모두 200(UptimeRobot 기본 HEAD).
- 디스크: 덤프는 사용자 수백 명이어도 수 MB, 로그는 daemon.json으로 회전. 가끔 `df -h`, `docker system prune -f`(옛 이미지 정리).

## 8. 데모 계정 (심사 제출 전)

```sh
docker compose run --rm app seed-demo         # 사용자 -1 'demo', 오늘 기준 데이터; 다시 돌리면 재배치
nano .env                                     # DEMO_ENABLED=true, DEMO_CODE=<심사자에게 줄 코드>
docker compose up -d app
curl -s https://api.<도메인>/v1/auth/demo -H 'content-type: application/json' -d '{"code":"<DEMO_CODE>"}'
```

심사 기간에는 **매일 재시드**해서 데이터가 늘 "오늘" 기준이게 한다(시드는 서울 날짜로 오늘을 잡는다). 시각은 **KST 16:00 = 미국 서부 자정**: 이때 돌려야 미국 심사자의 하루 도중에 데이터가 하루 밀리지 않는다. 호스트 crontab은 VM 시계 기준이고 Azure 기본은 UTC이므로(`timedatectl`로 확인) `0 7 * * *`:

```sh
crontab -e   # 한 줄 추가; 심사가 끝나면 지운다
0 7 * * * cd /home/azureuser/slotreminder && docker compose run --rm -T app seed-demo >> seed-demo.log 2>&1
```

`docker compose run`은 `migrate`를 먼저 돌리고(멱등) 끝나면 컨테이너를 지운다. 로그인 중인 심사자의 세션은 남고(재시드는 세션·기기·피드를 보존한다), 앱의 "계정 삭제"도 데모 계정에서는 같은 재시드다(architecture §5.7). 확인: `tail -2 seed-demo.log`에 `demo account seeded`.

## 9. APNs 키 (iOS 푸시)

iOS 푸시는 APNs **토큰 인증**(.p8 키 + Key ID + Team ID)으로 보낸다(architecture §5.4). 키 하나로 sandbox·production 게이트웨이를 다 쓰고, 기기마다 `devices.push_env`가 어느 쪽인지 정한다. `APNS_*` 네 값은 **함께 있거나 함께 비어** 있어야 한다 — 일부만 있으면 앱이 시작하지 않는다(아래 "되돌리기"). 운영 `.env`에는 2026-10-09에 넣었다. **Key ID·Team ID 값은 문서·채팅에 적지 않는다** — VM의 `.env`와 맥의 비밀번호 관리자에만 있다.

### 만들기 (Apple Developer, 한 번)

1. **Certificates, Identifiers & Profiles → Identifiers** → App ID `com.slotremind.app` → Capabilities에서 **Push Notifications**를 켜고 저장한다(Xcode 타깃에도 같은 capability가 있어야 한다).
2. **Keys → +** → 이름(예: `slotreminder-apns`) → **Apple Push Notifications service (APNs)** 체크 → **Configure**: Environment **Sandbox & Production**, Key Restriction **Topic Specific** → `com.slotremind.app` → Continue → Register.
3. **Download** → `AuthKey_<KEY_ID>.p8`. **한 번만 받을 수 있다.** 같은 화면의 **Key ID**와 Membership details의 **Team ID**를 비밀번호 관리자에 같이 적는다.

### .p8 보관

- 다시 내려받을 수 없다. 잃어버리면 새 키를 만들고 옛 키를 폐기한다(아래 "교체").
- 두 곳에만: 맥의 `~/Secrets/`(`chmod 600`)와 비밀번호 관리자(파일 첨부 + Key ID·Team ID). **저장소·채팅·Claude Code 세션에 올리지 않는다** — `.gitignore`와 무관하게 내용을 붙여 넣는 순간 유출이다.
- VM에는 파일이 아니라 `.env`의 base64 한 줄로만 있다.

### .env 네 줄

맥에서 base64 **한 줄**을 만든다(macOS `base64`는 줄바꿈 없이 낸다; GNU면 `base64 -w0`). 화면에 찍지 말고 클립보드로:

```sh
base64 < ~/Secrets/AuthKey_<KEY_ID>.p8 | pbcopy
```

VM의 `~/slotreminder/.env`에서(`nano .env`, 값은 따옴표 없이):

```
APNS_KEY_P8=<base64 한 줄>
APNS_KEY_ID=<포털의 Key ID, 10자>
APNS_TEAM_ID=<Membership의 Team ID, 10자>
APNS_BUNDLE_ID=com.slotremind.app
```

`APNS_KEY_P8`은 파일 경로도 받지만(`internal/config`) 컨테이너에는 파일이 없으므로 운영에서는 항상 base64다. PEM 머리 `-----BEGIN PRIVATE KEY-----`의 base64가 `LS0tLS1CRUdJTi`로 시작하므로, 붙여 넣기가 제대로 됐는지는 이것으로 본다:

```sh
grep -c '^APNS_KEY_P8=LS0tLS1CRUdJTi' .env    # 1
chmod 600 .env
```

### 적용·확인

```sh
docker compose up -d                       # app 재생성, 수 초 중단
docker compose ps                          # app: healthy
docker compose logs --no-log-prefix app | grep -E '"msg":"(APNs configured|notification dispatcher started)"' | sed -E 's/"key_id":"[^"]*"/"key_id":"<redacted>"/'
```

기대: `"msg":"APNs configured"` 한 줄(`bundle_id`가 같이 찍힌다)과 `"msg":"notification dispatcher started"` 줄의 `"apns":true`. 두 줄은 프로세스가 시작할 때 한 번만 찍히므로 `--since`로 시간을 자르지 않고 지금 컨테이너의 로그 전체에서 찾는다 — 그래야 `up -d` 직후가 아니어도 맞는다(`--since 2m`은 시작 뒤 2분이 지나면 키가 멀쩡해도 빈 출력을 낸다; 2026-10-09에 그렇게 헷갈렸다). 컨테이너가 재시작했으면 마지막 쌍이 지금 것이다. `key_id` 값은 `sed`가 가리므로 출력을 그대로 붙여 넣어도 된다.

`APNs configured` 줄이 없고 디스패처 줄이 `"apns":false`면 실행 중인 컨테이너가 키를 못 받은 것이다. 값은 찍지 않고 개수만 본다:

```sh
grep -c '^APNS_[A-Z0-9_]*=.' .env      # 4: .env에 값이 있는 줄
docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$(docker compose ps -q app)" | grep -c '^APNS_[A-Z0-9_]*=.'   # 4: 실행 중인 app이 받은 값
```

`.env`가 4인데 컨테이너가 0이면 `.env`를 고친 뒤 `up -d`를 안 한 것이다(`up -d`는 `.env`만 바뀌어도 컨테이너를 다시 만든다). `.env`부터 4가 아니면 줄이 빠졌거나 값이 비었다. `docker compose config | grep -c 'APNS_'`는 확인이 되지 않는다 — 값이 비어도 `APNS_KEY_ID: ""`로 찍혀 8이 나온다.

실물 전송은 iOS 개발 빌드가 기기 토큰을 `PUT /v1/me/devices/{install_id}`로 등록한 뒤 리마인더 한 건으로 본다(`push_env=sandbox`면 sandbox 게이트웨이, handover §6-2): `notification_deliveries`에 `provider='apns', status='sent'`.

### 되돌리기 (푸시 끄기)

네 줄을 **모두** 비우고(`APNS_KEY_P8=`처럼 값만 지운다) `docker compose up -d`. 로그에 `"APNs not configured; iOS pushes are skipped"` 경고가 한 줄 남고 iOS 기기는 건너뛴다(알림 행은 그대로 `sent`로 마감된다, README). **일부만 비우면 앱이 시작하지 않는다**: 워커가 `APNs: APNS_KEY_P8, APNS_KEY_ID, APNS_TEAM_ID and APNS_BUNDLE_ID must be set together`로 실패하면 프로세스가 통째로 내려가므로 `ROLE=all`인 운영에서는 **API도 같이 내려간다**(컨테이너 재시작 반복, `/healthz` 불통 → `check-sync.sh` 경보). base64가 깨진 경우(`APNS_KEY_P8: neither an existing file path nor base64`)와 .p8이 아닌 파일을 넣은 경우(`apns: key must be an ECDSA P-256 key`)도 같다. `docker compose logs app | tail`에서 원인을 보고 `.env`를 고친 뒤 다시 `up -d`.

### 교체 (유출·분실·정기 교체)

1. 포털에서 새 키를 만든다("만들기" 2–3, 같은 설정). 옛 키는 아직 둔다 — 키 둘이 동시에 유효해도 된다.
2. `.env`의 `APNS_KEY_P8`·`APNS_KEY_ID`를 새 값으로(Team ID·Bundle ID는 그대로) → `docker compose up -d` → "적용·확인".
3. 새 키로 전송되는 것을 본 뒤 포털 **Keys**에서 옛 키를 **Revoke**한다(폐기하면 그 키로 서명한 전송은 403으로 거절되므로 순서를 지킨다). 맥의 옛 `.p8`과 비밀번호 관리자 항목도 정리한다.

## 10. 문제 해결

| 증상 | 확인 |
|---|---|
| 로그인이 `?error=intra_denied`로 돌아옴 | 42 클라이언트 시크릿 만료(28일 주기, §2; `handover` §5). 인트라에서 새 시크릿 → `.env` → `docker compose up -d app` |
| 인증서가 안 나옴 / 443 응답 없음 | DNS가 VM IP를 가리키는지, 80·443이 열렸는지, `docker compose logs caddy` |
| `app`이 안 뜸 | `docker compose logs migrate`(마이그레이션 실패면 app은 시작하지 않는다), `docker compose logs app`(설정 오류는 시작 시 한꺼번에 나열된다) |
| `app`이 재시작을 반복, 로그에 `APNs: … must be set together` / `APNS_KEY_P8: neither an existing file path nor base64` / `apns: key must be an ECDSA P-256 key` | `APNS_*` 네 줄이 일부만 있거나 base64가 깨졌다 — §9 "되돌리기" |
| `sync` 경보 | `docker compose logs --since 30m app \| grep '"msg":"sync'`(운영 로그는 JSON); 42 API 429면 예산(architecture §1), `paused_reason=token_invalid`면 사용자 재로그인 대상. `without a successful sync for 3 hours`면 반복 실패다: 붙어 오는 `last_error`가 `invalid_client`(토큰 갱신·앱 토큰 발급 거부)면 42 클라이언트 시크릿 만료(§2의 28일 주기, 아래 `intra_denied` 줄과 같은 조치), 5xx·429면 인트라 장애나 예산(기다린다), 한 계정만이면 그 `user_id`의 `"msg":"sync failed"` 줄을 본다 |
| 메모리 부족 | `docker stats`; 상한은 compose에 있다. 스왑이 잡혀 있는지 `free -m` |
| 이미지 pull 실패 | `docker login ghcr.io` 다시(토큰 만료), 패키지가 private인지 |

## 11. 로그타임 미러 (iOS 1.1 홈 탭, 2026-10-13)

켜기는 계정 단위다(`architecture.md` §5.5, §8): 데모 계정은 항상(시드된 이달 치), `LOGTIME_PILOT_LOGINS`의 42 로그인은 스위치와 무관하게, `LOGTIME_ENABLED=true`면 전원. 켜진 계정은 워커가 한 시간에 한 번(앱이 동기화를 청한 뒤에는 15분에 한 번) `/v2/users/:id/locations`를 읽어 날짜별 합계만 저장하고, `GET /v1/me/logtime`이 그것을 돌려준다(`architecture.md` §5.2 2-E). 42 호출 예산에 미치는 영향은 `data-model.md` §5 예산 문단(60분 간격 사용자 기준 2 → 3 호출/h). 기준치 `LOGTIME_BASELINES`는 캠퍼스별이고 기본값이 없다: `69:40/80`은 경산의 월 지원 기준이라 다른 캠퍼스에는 보이지 않는다(빈 배열). 데모 계정은 합성 캠퍼스 `-1`에 있으므로 `-1:40/80`을 더하면 데모에도 보인다. 하루 상한 `LOGTIME_DAILY_CAP_HOURS`(2026-10-14)도 캠퍼스별이고 기본값이 없다: `69:12`는 경산이 지원금 산정 때 하루 12시간까지만 인정하는 규칙이다. 저장된 값은 자르지 않고 `GET /v1/me/logtime`이 `daily_cap_hours`와 날짜별·달 `counted_seconds`를 더해 돌려준다(원값 `seconds`·`total_seconds`는 그대로). 데모에는 `-1:12`. 상한을 넣거나 바꾸는 것은 `.env` 수정 뒤 `docker compose up -d app`뿐이다(마이그레이션 없음, 저장된 값은 그대로).

순서는 둘이다. 개인정보 처리방침의 접속 시간 항목은 2026-10-22 시행이라(시험 신청 항목과 한 개정으로 합쳤다; 10항의 7일 공지, §12) 그 전에는 운영자 본인 계정만 파일럿으로 받아 인트라 프로필의 로그타임 달력과 대조한다.

```sh
nano .env                     # LOGTIME_PILOT_LOGINS=<운영자 42 로그인>, LOGTIME_BASELINES=69:40/80,-1:40/80, LOGTIME_DAILY_CAP_HOURS=69:12,-1:12
docker compose up -d app
docker compose logs --since 2m app | grep '"msg":"worker started"'      # "logtime":false,"logtime_pilots":1
docker compose logs --since 1h app | grep '"msg":"sync"' | tail -3      # 파일럿 계정만 logtime_call=true, 시간에 한 번
```

전체 켜기는 시행일(2026-10-22) 이후, iOS 1.1 출시에 맞춰. 읽을 때마다 이달 전체를 다시 계산하므로 미리 모아 둘 이득이 없다.

```sh
nano .env                     # LOGTIME_ENABLED=true  (LOGTIME_PILOT_LOGINS 줄은 지워도 된다)
docker compose up -d app
docker compose logs --since 2m app | grep '"msg":"worker started"'      # "logtime":true
```

끄기는 `LOGTIME_ENABLED=false`(또는 줄 삭제) 뒤 `docker compose up -d app`. 저장된 합계는 남지만 파일럿이 아닌 계정의 API는 `enabled: false`에 빈 달을 돌려준다. 확인 절차는 `handover.md` §7 "logtime-mirror 배포 뒤 확인".

## 12. 시험 미러 (iOS 1.1, 2026-10-14)

사용자가 인트라에서 신청한 시험을 평가처럼 받아 온다(`architecture.md` §5.2 2-F, §5.5, §8; `data-model.md` §5 F, §9-14). 학생 토큰으로는 시험이 403이라 **앱 토큰**(client_credentials; `INTRA_CLIENT_ID`·`INTRA_CLIENT_SECRET`으로 서버가 직접 받아 만료 전까지 캐시)으로 `/v2/users/:id/exams`를 읽는다. 앱 토큰은 남의 시험도 읽히는 권한이라 코드가 동기화 중인 사용자 본인의 42 id로만 부르고 시험 목록 말고는 아무것도 읽지 않는다. 켜기는 로그타임과 같은 계정 단위다: 데모 계정은 항상(시드된 시험), `EXAMS_PILOT_LOGINS`의 42 로그인은 스위치와 무관하게, `EXAMS_ENABLED=true`면 전원. 켜진 계정은 워커가 여섯 시간에 한 번(앱이 동기화를 청한 뒤에는 15분에 한 번) 신청 목록을 읽어 `exams`·`exam_registrations`에 넣고, `GET /v1/me/exams?from&to`가 그것을 돌려준다(시험마다 겹치는 수업·일정과 시험 시간에 열려 있는 슬롯 창). 42가 앱 토큰의 권한을 거둬 가 403이 반복돼도 동기화는 경고 로그만 남기고 정상이다. 예산은 `data-model.md` §5(60분 간격 사용자 기준 시간당 1/6 호출). 추가 비밀은 없다(앱 토큰은 기존 클라이언트 id·시크릿으로 받는다).

알림 종류 셋(`exam_reminder`·`exam_conflict`·`exam_slot_open`)은 **최근 기기(무효화되지 않았고 14일 안에 본 기기)가 하나 이상 있고 그 전부가 앱 1.1.0 이상인 계정에만** 계획된다(iOS 1.0은 모르는 종류가 이력에 한 줄이라도 있으면, 상태와 무관하게, 알림 이력 화면이 깨진다). 최근에 1.0 기기로 연 계정은 1.1 기기가 함께 있어도 미러와 API만 받고 알림은 받지 않는다.

데모 계정은 그 위에 `DEMO_EXAM_NOTICES`(기본 `false`)로 막혀 있다. 기기 규칙은 행을 만드는 시점에 1.0 기기가 이미 등록돼 있어야 막는데 심사관은 재시드 뒤에 로그인한다: 1.1 기기만 있을 때 재시드가 행을 만들고 그 뒤 1.0 심사관이 들어오면 다음 재시드까지(최대 하루) 그 심사관의 알림 이력 화면이 깨지고, 1.0 심사는 본선 기간과 겹친다. 꺼진 동안 데모는 시드된 시험 신청과 `GET /me/exams`를 그대로 받고 `exam_%` 행만 없다. **1.0이 심사에서 완전히 빠진 뒤에** 켠다: `.env`에 `DEMO_EXAM_NOTICES=true`, `docker compose up -d app`(앱의 `DELETE /me` 재시드도 같은 설정을 읽는다), `docker compose run --rm app seed-demo`. 그때부터 데모도 기기 규칙을 따른다.

순서는 로그타임과 같다. 개인정보 처리방침의 시험 신청 항목은 2026-10-22 시행이라(접속 시간 항목과 한 개정; 10항의 7일 공지) 그 전에는 운영자 본인 계정만 파일럿으로 받아 인트라의 시험 페이지와 대조한다.

```sh
nano .env                     # EXAMS_PILOT_LOGINS=<운영자 42 로그인>
docker compose up -d app
docker compose logs --since 2m app | grep '"msg":"worker started"'      # "exams":false,"exam_pilots":1
docker compose logs --since 1h app | grep '"msg":"sync"' | tail -3      # 파일럿 계정만 exams_call=true, 여섯 시간에 한 번
docker compose logs --since 1h app | grep '"msg":"sync: exams failed'   # 비어 있어야 한다; status=403이면 42가 앱 토큰의 시험 읽기를 막은 것(동기화는 정상)
```

전체 켜기는 시행일(2026-10-22) 이후, iOS 1.1 출시에 맞춰.

```sh
nano .env                     # EXAMS_ENABLED=true  (EXAMS_PILOT_LOGINS 줄은 지워도 된다)
docker compose up -d app
docker compose logs --since 2m app | grep '"msg":"worker started"'      # "exams":true
```

끄기는 `EXAMS_ENABLED=false`(또는 줄 삭제) 뒤 `docker compose up -d app`. 저장된 시험·신청은 남고(끝난 지 7일이 지난 시험은 정리 작업이 지운다) 파일럿이 아닌 계정의 API는 `enabled: false`에 빈 목록을 돌려준다. 확인 절차는 `handover.md` §7 "exam-mirror 배포 뒤 확인".
