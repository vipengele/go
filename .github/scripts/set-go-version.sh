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
# differs from <version>, or, without one, from go.work's.
#
# Writing is all or nothing: every file is read and validated first, and
# nothing is written while any file has no directive, is not a regular file,
# or names a newer release than <version> (lowering a directive reopens the
# advisories the newer release fixed). Each file is then replaced by a rename
# from a temporary file beside it, so an interrupted run leaves each file
# whole, and a symlink is replaced rather than written through. Concurrent
# writing runs are refused.
#
# Exit status: 0 done or consistent, 1 --check found a mismatch, 2 refused.
set -euo pipefail

root="$(git -C "$(dirname "$0")" rev-parse --show-toplevel)"
cd "$root"

die() { echo "set-go-version: $*" >&2; exit 2; }

check=false
if [[ "${1:-}" == "--check" ]]; then
  check=true
  shift
fi
[[ $# -le 1 ]] || die "expected at most one version"
version="${1:-}"
$check || [[ -n "$version" ]] || die "usage: set-go-version.sh <version> | --check [<version>]"

[[ -d source ]] || die "no source/ directory under $root"
list="$(mktemp)"
tmp=""
lock=""
cleanup() {
  rm -f "$list"
  [[ -z "$tmp" ]] || rm -f "$tmp"
  [[ -z "$lock" ]] || rmdir "$lock" 2>/dev/null || true
}
trap cleanup EXIT

# find runs as a command of its own, so a failure to list source/ fails the
# script under set -e instead of yielding an empty list.
find source -name go.mod -not -path '*/testdata/*' -print0 > "$list"
files=(go.work)
while IFS= read -r -d '' f; do
  files+=("$f")
done < <(sort -z "$list")
(( ${#files[@]} > 1 )) || die "no go.mod under source/"

# The directive is the first line whose fields are `go <version>`, ignoring a
# trailing `//` comment.
directive() {
  awk '{ l = $0; sub(/[ \t]*\/\/.*$/, "", l); n = split(l, a, " ") }
       n == 2 && a[1] == "go" { print a[2]; exit }' "$1"
}

# A full release in Go's grammar: no leading zeros, and a patch number, since
# `go 1.27` means 1.27.0 and carries every advisory fixed after it.
is_release() { [[ "$1" =~ ^[1-9][0-9]*\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; }

# older A B: A is an older release than B.
older() {
  local IFS=.
  local -a a=($1) b=($2)
  local i
  for i in 0 1 2; do
    (( 10#${a[i]} < 10#${b[i]} )) && return 0
    (( 10#${a[i]} > 10#${b[i]} )) && return 1
  done
  return 1
}

errors=0
current=()
for f in "${files[@]}"; do
  if [[ -L "$f" || ! -f "$f" ]]; then
    echo "$f: not a regular file" >&2
    errors=1
    current+=("")
    continue
  fi
  d="$(directive "$f")"
  [[ -n "$d" ]] || { echo "$f: no go directive" >&2; errors=1; }
  current+=("$d")
done
(( errors == 0 )) || die "nothing written or checked: fix the files above first"

if [[ -z "$version" ]]; then
  version="${current[0]}"
fi
is_release "$version" || die "'$version' is not a full release such as 1.27.5"

if $check; then
  status=0
  for i in "${!files[@]}"; do
    if [[ "${current[i]}" != "$version" ]]; then
      echo "${files[i]}: go ${current[i]}, want go $version"
      status=1
    fi
  done
  exit "$status"
fi

for i in "${!files[@]}"; do
  if is_release "${current[i]}" && older "$version" "${current[i]}"; then
    die "${files[i]} names go ${current[i]}, newer than $version: refusing to lower it"
  fi
done

lock="$(git rev-parse --absolute-git-dir)/set-go-version.lock"
mkdir "$lock" 2>/dev/null || { lock=""; die "another run holds $(git rev-parse --absolute-git-dir)/set-go-version.lock"; }

for i in "${!files[@]}"; do
  f="${files[i]}"
  [[ "${current[i]}" == "$version" ]] && continue
  tmp="$(mktemp "$(dirname "$f")/.$(basename "$f").XXXXXX")"
  chmod "$(stat -c %a "$f" 2>/dev/null || stat -f %Lp "$f")" "$tmp"
  awk -v v="$version" '
    !done { l = $0; c = ""
            if (match(l, /[ \t]*\/\/.*$/)) { c = substr(l, RSTART); l = substr(l, 1, RSTART - 1) }
            n = split(l, a, " ")
            if (n == 2 && a[1] == "go") { print "go " v c; done = 1; next } }
    { print }' "$f" > "$tmp"
  mv -f "$tmp" "$f"
  tmp=""
  echo "$f: go ${current[i]} -> go $version"
done
