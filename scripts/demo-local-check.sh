#!/bin/bash
# Walks the local demo stack (docker-compose.demo.yml, `make demo-local`) the
# way a reviewer would, with curl alone, and prints what it finds: the demo
# account's agenda, notifications, logtime and exams, then a login through
# the fake intra and the first sync of that user. Nothing here needs a 42
# account, and no token is printed. Exit 1 when a step fails.
#
#   scripts/demo-local-check.sh                 # BASE_URL=http://localhost:8080, DEMO_CODE=telecadeta-demo
set -uo pipefail
base=${BASE_URL:-http://localhost:8080}
code=${DEMO_CODE:-telecadeta-demo}
fail=0

say() { printf '%s\n' "$*"; }
field() { # field <json> <key>: the string value of a top-level or nested key (first match)
	printf '%s' "$1" | sed -n "s/.*\"$2\":\"\([^\"]*\)\".*/\1/p" | head -1
}
count() { printf '%s' "$1" | grep -o "$2" | wc -l | tr -d ' '; }
summary() { # summary <json> <key>: "3 class, 2 evaluation" over the values of that key
	printf '%s' "$1" | grep -o "\"$2\":\"[a-z_]*\"" | sed "s/\"$2\":\"\([a-z_]*\)\"/\1/" | sort | uniq -c | sed 's/^ *//' | paste -sd ',' - | sed 's/,/, /g'
}
day() { # day <offset in days> -> YYYY-MM-DDT00:00:00Z (BSD or GNU date)
	date -u -v"$1"d +%Y-%m-%dT00:00:00Z 2>/dev/null || date -u -d "$1 days" +%Y-%m-%dT00:00:00Z
}
get() { curl -s --max-time 10 -H "Authorization: Bearer $1" "$base$2"; }

say "== slot-reminder-server local demo ($base)"
for _ in $(seq 1 60); do
	if [[ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "$base/healthz")" == "200" ]]; then break; fi
	sleep 2
done
if [[ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "$base/healthz")" != "200" ]]; then
	say "healthz: not answering; try: docker compose -f docker-compose.demo.yml logs app"
	exit 1
fi
say "healthz: ok ($(curl -s "$base/healthz"))"

# ---- the review account (no 42 behind it; seeded relative to today)
session=$(curl -s --max-time 10 -X POST "$base/v1/auth/demo" -H 'content-type: application/json' -d "{\"code\":\"$code\"}")
token=$(field "$session" session_token)
if [[ -z "$token" ]]; then
	say "demo login failed: $session"
	exit 1
fi
me=$(get "$token" /v1/me)
say "demo login: ok -> user $(field "$me" login) (is_demo $(printf '%s' "$me" | sed -n 's/.*"is_demo":\([a-z]*\).*/\1/p'), campus_id $(printf '%s' "$me" | grep -q '"campus_id"' && echo present || echo absent), timezone $(field "$me" timezone))"

from=$(day -1); to=$(day +7)
agenda=$(get "$token" "/v1/me/agenda?from=$from&to=$to")
n=$(count "$agenda" '"type":"')
if [[ "$n" -eq 0 ]]; then
	say "agenda: no items ($agenda)"
	fail=1
else
	say "agenda $from .. $to: $n items ($(summary "$agenda" type))"
fi
notifications=$(get "$token" "/v1/me/notifications?limit=100")
say "notifications: $(count "$notifications" '"kind":"') rows in the history (planned by the seed; nothing is pushed without APNs/FCM keys)"
logtime=$(get "$token" /v1/me/logtime)
say "logtime this month: $(printf '%s' "$logtime" | sed -n 's/.*"total_seconds":\([0-9]*\).*/\1/p') s total, counted $(printf '%s' "$logtime" | grep -o '"counted_seconds":[0-9]*' | head -1 | cut -d: -f2) s (daily cap $(printf '%s' "$logtime" | sed -n 's/.*"daily_cap_hours":\([0-9a-z]*\).*/\1/p') h, baseline $(printf '%s' "$logtime" | sed -n 's/.*"baseline_hours":\(\[[0-9,]*\]\).*/\1/p'))"
exams=$(get "$token" "/v1/me/exams?from=$from&to=$(day +60)")
say "exams: $(count "$exams" '"begin_at":"') registration(s)"

# ---- a login through the fake intra, then the first sync of that user
say "== fake 42 login (tools/fake-intra approves anyone as the fixture user)"
authorize=$(curl -s -o /dev/null -w '%{redirect_url}' --max-time 10 "$base/v1/auth/login?platform=ios")
callback=$(curl -s -o /dev/null -w '%{redirect_url}' --max-time 10 "$authorize")
app_url=$(curl -s -o /dev/null -w '%{redirect_url}' --max-time 10 "$callback")
login_code=$(printf '%s' "$app_url" | sed -n 's/.*[?&]code=\([^&]*\).*/\1/p')
if [[ -z "$login_code" ]]; then
	say "login redirect chain broke: $authorize -> $callback -> $app_url"
	fail=1
else
	session=$(curl -s --max-time 10 -X POST "$base/v1/auth/exchange" -H 'content-type: application/json' -d "{\"code\":\"$login_code\"}")
	utoken=$(field "$session" session_token)
	if [[ -z "$utoken" ]]; then
		say "code exchange failed: $session"
		fail=1
	else
		say "login: ok -> user $(field "$(get "$utoken" /v1/me)" login) (the app would receive $(printf '%s' "$app_url" | sed 's/code=[^&]*/code=<one-time code>/'))"
		synced=""
		for _ in $(seq 1 45); do
			status=$(get "$utoken" /v1/me/sync)
			if printf '%s' "$status" | grep -q '"last_success_at":"'; then synced=$status; break; fi
			sleep 2
		done
		if [[ -z "$synced" ]]; then
			say "sync: no success within 90 s ($status); see: docker compose -f docker-compose.demo.yml logs app | grep sync"
			fail=1
		else
			say "sync: first sync done at $(field "$synced" last_success_at) (next at $(field "$synced" next_sync_at))"
			agenda=$(get "$utoken" "/v1/me/agenda?from=$from&to=$(day +30)")
			say "agenda of that user, next 30 days: $(count "$agenda" '"type":"') items mirrored from the fake intra ($(summary "$agenda" type))"
			say "notifications planned for that user: $(count "$(get "$utoken" '/v1/me/notifications?limit=100')" '"kind":"')"
		fi
	fi
fi

say "== next"
say "  demo session:  curl -s $base/v1/auth/demo -H 'content-type: application/json' -d '{\"code\":\"$code\"}'"
say "  then:          curl -s $base/v1/me/agenda?from=$from\\&to=$to -H 'authorization: Bearer <session_token>'"
say "  browser login: open '$base/v1/auth/login?platform=ios'   (lands on slotreminder://auth?code=...; POST /v1/auth/exchange with it)"
say "  pages:         $base/privacy  $base/support"
say "  logs:          docker compose -f docker-compose.demo.yml logs -f app"
say "  stop:          make demo-local-down"
exit $fail
