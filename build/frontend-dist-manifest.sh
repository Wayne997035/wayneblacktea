#!/bin/sh
# [F1224-203] Records and checks what cmd/server/web/dist (embedded by go:embed)
# held when `task frontend-check` passed, so a dist that was changed, added to
# or removed from re-runs the frontend gate.
#
# usage: frontend-dist-manifest.sh <write|verify> [dist] [manifest]
# The manifest lives in tmp/ (gitignored), not inside dist, which would embed it.
set -eu

mode="${1:-}"
dist="${2:-$(dirname "$0")/../cmd/server/web/dist}"
manifest="${3:-$(dirname "$0")/../tmp/frontend-dist.manifest}"

die() {
    echo "frontend-dist-manifest: $1" >&2
    exit 1
}

case "$mode" in
    write | verify) ;;
    *) die "usage: $0 <write|verify> [dist] [manifest]" ;;
esac

[ -f "$dist/index.html" ] || die "index.html is missing in $dist"
# A symlink (or any other non-regular entry) is not covered by the hashes below.
other="$(find "$dist" ! -type d ! -type f)" || die "cannot scan $dist"
[ -z "$other" ] || die "$dist holds a non-regular file"

hash_dist() {
    (cd "$dist" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 shasum -a 256)
}

if [ "$mode" = verify ]; then
    [ -f "$manifest" ] || die "no manifest at $manifest"
    current="$(hash_dist)" || die "cannot hash $dist"
    [ "$current" = "$(cat "$manifest")" ] || die "dist contents differ from the manifest"
else
    mkdir -p "$(dirname "$manifest")"
    # Write beside the target and rename, so an interrupted run leaves no half file.
    partial="$(mktemp "$manifest.XXXXXX")"
    trap 'rm -f "$partial"' EXIT
    hash_dist >"$partial" || die "cannot hash $dist"
    mv "$partial" "$manifest"
fi
