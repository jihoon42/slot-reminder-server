#!/bin/bash
# Weekly copy of the newest VM dump to this Mac (docs/deploy.md §6). The deploy
# directory on the VM is assumed to be ~/slotreminder. Only the newest KEEP
# copies (8: the privacy policy promises eight weeks of backups) stay here.
#
#   deploy/fetch-backup.sh <user>@api.example.com [~/Backups/slotreminder]
set -euo pipefail
host=${1:?usage: fetch-backup.sh user@host [dest-dir]}
dest=${2:-$HOME/Backups/slotreminder}
keep=${KEEP:-8}
mkdir -p "$dest"
name=$(ssh "$host" 'readlink ~/slotreminder/backups/latest.dump')
[[ -n "$name" ]] || { echo "no latest.dump on $host" >&2; exit 1; }
scp -q "$host:~/slotreminder/backups/$name" "$dest/$name"
echo "fetched $dest/$name"
# Newest first by modification time (the copy time), as backup.sh does on the VM.
ls -1t "$dest"/slotreminder-*.dump | tail -n +$((keep + 1)) | while IFS= read -r old; do
	rm -f "$old"
	echo "removed $old"
done
