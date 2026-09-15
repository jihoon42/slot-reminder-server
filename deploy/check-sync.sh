#!/bin/bash
# Liveness check for cron on the VM (docs/deploy.md): the API must answer,
# every container must be healthy, and the worker must be keeping up —
# architecture.md §10 says alert when a due sync is more than 10 minutes
# late. Prints nothing when all is well (so cron only mails problems) and
# exits 1 otherwise.
#
#   */10 * * * * /home/ubuntu/slotreminder/check-sync.sh
set -uo pipefail
cd "$(dirname "$0")"
domain=$(grep -E '^DOMAIN=' .env | cut -d= -f2- | cut -d' ' -f1)
fail=0

code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "https://$domain/healthz")
if [[ "$code" != "200" ]]; then
	echo "healthz: HTTP $code"
	fail=1
fi

overdue=$(docker compose exec -T postgres psql -U slotreminder -d slotreminder -tAc \
	"SELECT count(*) FROM sync_states WHERE paused_reason IS NULL AND next_sync_at < now() - interval '10 minutes'" 2>&1)
if [[ "$overdue" != "0" ]]; then
	echo "sync: $overdue user(s) more than 10 minutes overdue (worker stuck or down?)"
	fail=1
fi

unhealthy=$(docker compose ps --format '{{.Service}} {{.State}} {{.Health}}' | grep -Ev '^migrate |running healthy$|running $' || true)
if [[ -n "$unhealthy" ]]; then
	echo "containers: $unhealthy"
	fail=1
fi

exit $fail
