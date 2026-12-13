#!/usr/bin/env bash
# set-go-version.sh — write one Go release into the `go` directive of the root
# go.work and of every project's go.mod, or check that they all name it.
#
# Usage: set-go-version.sh <version>          e.g. set-go-version.sh 1.27.5
#        set-go-version.sh --check [<version>]
#
# CI and lydite's govulncheck scan install exactly the release each go.mod
# names (agentic/rules/go-directive-names-a-patched-release.md), so every
# directive has to move together. Writing them all from one command keeps a
# project from staying behind on a release with a known standard-library
# advisory.
#
# --check writes nothing. It exits 1 and lists every file whose directive
# differs from <version>, or, without one, from go.work's. A file with no `go`
# directive is an error in both modes.
set -euo pipefail

root="$(git -C "$(dirname "$0")" rev-parse --show-toplevel)"
cd "$root"

die() { echo "set-go-version: $*" >&2; exit 2; }

check=false
if [[ "${1:-}" == "--check" ]]; then
  check=true
  shift
fi
version="${1:-}"
[[ $# -le 1 ]] || die "expected at most one version"

files=(go.work)
while IFS= read -r -d '' f; do
  files+=("${f#./}")
done < <(find source -name go.mod -not -path '*/testdata/*' -print0 | sort -z)

directive() { awk '$1 == "go" && NF == 2 { print $2; exit }' "$1"; }

if [[ -z "$version" ]]; then
  $check || die "usage: set-go-version.sh <version> | --check [<version>]"
  version="$(directive go.work)"
  [[ -n "$version" ]] || die "go.work has no go directive"
fi
# A full patch release: `go 1.27` means 1.27.0, which carries every advisory
# fixed after it.
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "'$version' is not a full release such as 1.27.5"

status=0
for f in "${files[@]}"; do
  current="$(directive "$f")"
  [[ -n "$current" ]] || { echo "$f: no go directive" >&2; status=1; continue; }
  [[ "$current" == "$version" ]] && continue
  if $check; then
    echo "$f: go $current, want go $version"
    status=1
  else
    tmp="$(mktemp)"
    awk -v v="$version" '!done && $1 == "go" && NF == 2 { print "go " v; done = 1; next } { print }' "$f" > "$tmp"
    cat "$tmp" > "$f"
    rm -f "$tmp"
    echo "$f: go $current -> go $version"
  fi
done
exit "$status"
