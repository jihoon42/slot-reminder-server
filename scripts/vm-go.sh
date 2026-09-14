#!/usr/bin/env bash
# Installs a Go toolchain for the offline build VM (Claude's side, see README
# "빌드 환경") into $HOME and prints the environment to use. go.dev and
# proxy.golang.org are unreachable from that VM, GitHub is not, so the archive
# comes from the actions/go-versions releases (the same files actions/setup-go
# uses). Also fine on any Linux/macOS box with curl + python3.
#
#   eval "$(scripts/vm-go.sh)"          # newest patch of the go.mod minor (e.g. 1.26.x)
#   eval "$(scripts/vm-go.sh 1.27.1)"   # a specific version
#
# Idempotent: archives are cached in $GO_TOOLCHAIN_CACHE (default
# ~/.cache/go-toolchain) and an already extracted tree is reused.
set -euo pipefail

cd "$(dirname "$0")/.."

want="${1:-$(sed -n 's/^go \([0-9][0-9]*\.[0-9][0-9]*\).*/\1/p' go.mod)}"
if [ -z "$want" ]; then
	echo "vm-go: cannot read the go version from go.mod" >&2
	exit 1
fi

case "$(uname -s)" in
Linux) os=linux ;;
Darwin) os=darwin ;;
*)
	echo "vm-go: unsupported OS $(uname -s)" >&2
	exit 1
	;;
esac
case "$(uname -m)" in
aarch64 | arm64) arch=arm64 ;;
x86_64) arch=x64 ;;
*)
	echo "vm-go: unsupported architecture $(uname -m)" >&2
	exit 1
	;;
esac

cache="${GO_TOOLCHAIN_CACHE:-$HOME/.cache/go-toolchain}"
mkdir -p "$cache"
manifest="$cache/versions-manifest.json"
curl -fsSL -o "$manifest" https://raw.githubusercontent.com/actions/go-versions/main/versions-manifest.json

# Pick the newest stable release matching $want (1.26 -> newest 1.26.x,
# 1.26.8 -> exactly that) that has an archive for this OS/arch.
read -r ver url < <(python3 - "$want" "$os" "$arch" "$manifest" <<'EOF'
import json
import sys

want, os_, arch, path = sys.argv[1:5]
prefix = want.split(".")


def key(v):
    return tuple(int(x) for x in v.split("."))


best = None
with open(path) as f:
    releases = json.load(f)
for rel in releases:
    v = rel["version"]
    if not rel.get("stable") or v.count(".") != 2 or v.split(".")[: len(prefix)] != prefix:
        continue
    for file in rel["files"]:
        if file["platform"] == os_ and file["arch"] == arch:
            if best is None or key(v) > key(best[0]):
                best = (v, file["download_url"])
if best is None:
    sys.exit(f"vm-go: no stable go {want} for {os_}/{arch} in the manifest")
print(best[0], best[1])
EOF
)

tarball="$cache/go-$ver-$os-$arch.tar.gz"
if [ ! -s "$tarball" ]; then
	curl -fsSL -o "$tarball.part" "$url"
	mv "$tarball.part" "$tarball"
fi

dest="$HOME/go-$ver"
if [ ! -x "$dest/bin/go" ]; then
	rm -rf "$dest.tmp"
	mkdir -p "$dest.tmp"
	tar -xzf "$tarball" -C "$dest.tmp"
	# actions/go-versions archives have the tree at the top level; official
	# go.dev archives wrap it in go/. Accept both.
	if [ -d "$dest.tmp/go/bin" ] && [ ! -d "$dest.tmp/bin" ]; then
		mv "$dest.tmp/go" "$dest"
		rm -rf "$dest.tmp"
	else
		mv "$dest.tmp" "$dest"
	fi
fi

"$dest/bin/go" version >&2

cat <<EOF
export GOROOT="$dest"
export PATH="$dest/bin:\$PATH"
export GOTOOLCHAIN=local
export GOFLAGS=-mod=vendor
export GOCACHE="\$HOME/.cache/go-build"
EOF
