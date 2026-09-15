#!/bin/bash
# Weekly copy of the newest VM dump to this Mac (docs/deploy.md). The deploy
# directory on the VM is assumed to be ~/slotreminder.
#
#   deploy/fetch-backup.sh ubuntu@api.example.com [~/Backups/slotreminder]
set -euo pipefail
host=${1:?usage: fetch-backup.sh user@host [dest-dir]}
dest=${2:-$HOME/Backups/slotreminder}
mkdir -p "$dest"
name=$(ssh "$host" 'readlink ~/slotreminder/backups/latest.dump')
[[ -n "$name" ]] || { echo "no latest.dump on $host" >&2; exit 1; }
scp -q "$host:~/slotreminder/backups/$name" "$dest/$name"
echo "fetched $dest/$name"
