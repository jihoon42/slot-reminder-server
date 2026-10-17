#!/bin/bash
# Liveness check for cron on the VM (docs/deploy.md §7): the API must answer,
# every container must be healthy, and the worker must be keeping up —
# architecture.md §10: alert when a due sync is more than 10 minutes late
# (the worker is stuck or down), and when an account has had no successful
# sync for hours although it is not paused (its syncs keep failing: the
# intra refuses the calls, the 42 client secret expired, the budget is gone;
# a failing sync is re-scheduled with backoff, so it never shows up as
# overdue). Prints nothing when all is well (so cron only mails problems)
# and exits 1 otherwise.
#
#   */10 * * * * /home/<user>/slotreminder/check-sync.sh
set -uo pipefail
cd "$(dirname "$0")"
domain=$(grep -E '^DOMAIN=' .env | cut -d= -f2- | cut -d' ' -f1)
overdue_minutes=10 # a due sync not picked up for this long: worker stuck or down
stale_hours=3      # no successful sync for this long (never, for a new account): syncs failing repeatedly
fail=0

psql_one() {
	docker compose exec -T postgres psql -U slotreminder -d slotreminder -tAc "$1" 2>&1
}

code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "https://$domain/healthz")
if [[ "$code" != "200" ]]; then
	echo "healthz: HTTP $code"
	fail=1
fi

overdue=$(psql_one "SELECT count(*) FROM sync_states WHERE paused_reason IS NULL AND next_sync_at < now() - interval '$overdue_minutes minutes'")
if [[ "$overdue" != "0" ]]; then
	echo "sync: $overdue user(s) more than $overdue_minutes minutes overdue (worker stuck or down?)"
	fail=1
fi

# Accounts that are not paused but have not completed a sync in stale_hours
# (counted from the login for an account that never has). last_error holds
# the engine's error text, which never carries tokens or other users' data.
stale_where="FROM sync_states s JOIN users u ON u.id = s.user_id
	WHERE s.paused_reason IS NULL AND COALESCE(s.last_success_at, u.created_at) < now() - interval '$stale_hours hours'"
stale=$(psql_one "SELECT count(*) $stale_where")
if [[ "$stale" != "0" ]]; then
	detail=$(psql_one "SELECT 'up to ' || max(s.consecutive_failures) || ' failures in a row; last errors: ' || COALESCE(string_agg(DISTINCT left(s.last_error, 120), ' | '), '(none recorded)') $stale_where")
	echo "sync: $stale user(s) without a successful sync for $stale_hours hours ($detail); see docs/deploy.md §10"
	fail=1
fi

unhealthy=$(docker compose ps --format '{{.Service}} {{.State}} {{.Health}}' | grep -Ev '^migrate |running healthy$|running $' || true)
if [[ -n "$unhealthy" ]]; then
	echo "containers: $unhealthy"
	fail=1
fi

exit $fail
