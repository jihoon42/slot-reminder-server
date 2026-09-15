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
| `Caddyfile` | `{$DOMAIN}` → `app:8080`, Let's Encrypt 자동, JSON 접근 로그 |
| `.env.example` | `.env`의 견본. `DATABASE_URL`·`PUBLIC_BASE_URL`·`LISTEN_ADDR`·`TRUST_PROXY`·`LOG_FORMAT`은 compose가 채우므로 여기엔 없다 |
| `backup.sh` | backup 컨테이너 안에서 도는 루프: 시작 시 1회 + 매일 `BACKUP_HOUR`(`TZ`) → `backups/slotreminder-YYYYMMDD-HHMM.dump`(custom 포맷, 압축), `latest.dump` 링크, `BACKUP_KEEP`개 보존 |
| `check-sync.sh` | cron용 경보: `/healthz` 200, 컨테이너 전부 healthy, 10분 이상 밀린 동기화 없음. 문제 있을 때만 출력하고 1로 끝난다 |
| `fetch-backup.sh` | 맥에서 실행: VM의 `latest.dump`를 `~/Backups/slotreminder/`로 복사 |
| `fetch-backup.launchd.plist` | 위 스크립트를 월요일 09:00에 돌리는 macOS LaunchAgent 견본(`__REPO__`·`__HOST__`·`__HOME__` 치환) |

이미지는 `ghcr.io/jihoon42/slot-reminder-server`. CI(`.github/workflows/ci.yml`의 `image` 잡)가 `main` 푸시와 `v*` 태그마다 linux/amd64 + linux/arm64로 빌드해 `latest`·`sha-xxxxxxx`·`vX.Y.Z` 태그로 올린다. **VM에서는 빌드하지 않는다**(1 GB에서 Go 빌드는 무리고, 재현성도 이미지 쪽이 낫다). 이미지는 distroless·nonroot·6 MB, 컨테이너 HEALTHCHECK는 `slotreminder healthcheck`(자기 `/healthz`를 두드린다).

## 2. 준비 목록 (한 번)

| 항목 | 값 / 어디서 |
|---|---|
| VM | Ubuntu 24.04 LTS, 1 GB RAM 이상, 디스크 20 GB 이상, 인바운드 22·80·443. 아키텍처는 amd64·arm64 아무거나(이미지가 둘 다). Azure면 아래 "Azure로 만들 때" |
| 도메인 | `api.<도메인>` A 레코드(IPv6가 있으면 AAAA도) → VM 공인 IP. `up` 전에 전파돼 있어야 인증서가 나온다 |
| GHCR 읽기 토큰 | GitHub → Settings → Developer settings → Personal access tokens (classic) → `read:packages`. 저장소가 private이라 패키지도 private이다 |
| 42 앱 | 인트라 Settings → API → 앱 → redirect URI에 `https://api.<도메인>/v1/auth/callback` **추가**(localhost 것은 개발용으로 남긴다) |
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

인증서는 caddy가 첫 시작에서 받는다(DNS가 아직이면 `docker compose logs caddy`에 ACME 실패가 찍히고 재시도한다). 마지막으로 브라우저에서 `https://api.<도메인>/v1/auth/login?platform=ios` → 42 로그인 → `slotreminder://auth?code=…`로 돌아오면 왕복이 된 것이다(`docker compose logs app`의 `msg=login`, 잠시 뒤 `msg=sync`).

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
- **맥으로(주 1회)**: `deploy/fetch-backup.sh azureuser@api.<도메인>` → `~/Backups/slotreminder/`. 자동화는 cron이 아니라 **launchd**(`deploy/fetch-backup.launchd.plist`, 월요일 09:00) — 맥이 자고 있어 놓친 회차를 깨어난 뒤 한 번 돌려 주기 때문이다. 설치 명령은 plist 머리의 주석에 있고, 로그는 `~/Backups/slotreminder/fetch.log`. SSH 키가 암호 없이(또는 키체인·agent로) 쓰여야 하고, `api.<도메인>`의 호스트 키가 `known_hosts`에 있어야 한다(첫 수동 실행에서 확인).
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

- `check-sync.sh`를 10분마다: `crontab -e` → `MAILTO=you@example.com` 줄과 `*/10 * * * * /home/azureuser/slotreminder/check-sync.sh`. 메일 대신 웹훅이면 `… || curl -s -X POST <webhook> -d "slotreminder: $(…)"`처럼 감싼다. 검사 내용: `https://<DOMAIN>/healthz` 200, `docker compose ps`의 컨테이너 전부 healthy(migrate 제외), `sync_states`에 `next_sync_at`이 10분 이상 지난 행이 없음(architecture §10).
- 밖에서 한 번 더: UptimeRobot 같은 무료 감시로 `https://api.<도메인>/healthz` 5분 간격(선택). `/healthz`는 GET·HEAD 모두 200(UptimeRobot 기본 HEAD).
- 디스크: 덤프는 사용자 수백 명이어도 수 MB, 로그는 daemon.json으로 회전. 가끔 `df -h`, `docker system prune -f`(옛 이미지 정리).

## 8. 데모 계정 (심사 제출 전)

```sh
docker compose run --rm app seed-demo         # 사용자 -1 'demo', 오늘 기준 데이터; 다시 돌리면 재배치
nano .env                                     # DEMO_ENABLED=true, DEMO_CODE=<심사자에게 줄 코드>
docker compose up -d app
curl -s https://api.<도메인>/v1/auth/demo -H 'content-type: application/json' -d '{"code":"<DEMO_CODE>"}'
```

## 9. 문제 해결

| 증상 | 확인 |
|---|---|
| 로그인이 `?error=intra_denied`로 돌아옴 | 42 클라이언트 시크릿 만료(`handover` §5). 인트라에서 새 시크릿 → `.env` → `docker compose up -d app` |
| 인증서가 안 나옴 / 443 응답 없음 | DNS가 VM IP를 가리키는지, 80·443이 열렸는지, `docker compose logs caddy` |
| `app`이 안 뜸 | `docker compose logs migrate`(마이그레이션 실패면 app은 시작하지 않는다), `docker compose logs app`(설정 오류는 시작 시 한꺼번에 나열된다) |
| `sync` 경보 | `docker compose logs --since 30m app | grep sync`; 42 API 429면 예산(architecture §1), `paused_reason=token_invalid`면 사용자 재로그인 대상 |
| 메모리 부족 | `docker stats`; 상한은 compose에 있다. 스왑이 잡혀 있는지 `free -m` |
| 이미지 pull 실패 | `docker login ghcr.io` 다시(토큰 만료), 패키지가 private인지 |
