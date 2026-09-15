#!/bin/bash
# Daily pg_dump, run by the backup service of docker-compose.yml inside the
# postgres:16 image (docs/deploy.md). Writes
# /backups/slotreminder-YYYYMMDD-HHMM.dump (custom format, compressed),
# points latest.dump at it, and keeps the newest BACKUP_KEEP files. One dump
# at start, then every day at BACKUP_HOUR local time (TZ). `backup.sh once`
# dumps and exits.
set -euo pipefail
: "${BACKUP_DIR:=/backups}" "${BACKUP_KEEP:=14}" "${BACKUP_HOUR:=4}"

run() {
	local file="$BACKUP_DIR/slotreminder-$(date +%Y%m%d-%H%M).dump"
	pg_dump --format=custom --compress=6 --file="$file.part"
	mv "$file.part" "$file"
	ln -sfn "$(basename "$file")" "$BACKUP_DIR/latest.dump"
	ls -1t "$BACKUP_DIR"/slotreminder-*.dump | tail -n +$((BACKUP_KEEP + 1)) | xargs -r rm -f
	echo "backup: $file ($(du -h "$file" | cut -f1)), keeping the newest $BACKUP_KEEP"
}

seconds_until_next_run() {
	local now next
	now=$(date +%s)
	next=$(date -d "today $BACKUP_HOUR:00" +%s)
	((next <= now)) && next=$(date -d "tomorrow $BACKUP_HOUR:00" +%s)
	echo $((next - now))
}

if [[ "${1:-}" == "once" ]]; then
	run
	exit 0
fi
run || echo "backup: first run failed; next attempt at $BACKUP_HOUR:00" >&2
while true; do
	sleep "$(seconds_until_next_run)"
	run || echo "backup: failed; next attempt tomorrow" >&2
done
