#!/usr/bin/env bash
# set-go-version.sh — write one Go release into the `go` directive of the root
# go.work and of every project's go.mod, or check that they all name it.
#
# Usage: set-go-version.sh <version>          e.g. set-go-version.sh 1.27.5
#        set-go-version.sh --check [<version>]
#
# CI and lydite's govulncheck scan install exactly the release each go.mod
# names (.agentic-toolkit/definitions/rules/go-directive-names-a-patched-release.md),
# so every directive has to move together. Writing them all from one command keeps a
# project from staying behind on a release with a known standard-library
# advisory. The floor itself is lydite's scan: a directive on a release with a
# known advisory fails it, whatever this script was asked to write.
#
# The projects are every go.mod under source/, as CI's changed-projects action
# finds them. Directives are read and written by `go mod edit` and
# `go work edit`, so Go's own parser decides what a directive is: a repeated
# `go` line, a malformed file or an invalid version is refused by Go.
#
# --check writes nothing. It exits 1 and lists every file whose directive
# differs from <version>, or, without one, from go.work's.
#
# Before writing anything, every file must be a regular, writable file whose
# directive is a full release no newer than <version>: lowering a directive
# reopens the advisories the newer release fixed. A write that fails part way
# leaves the files written so far on <version>; --check lists the rest, and
# running the same command again finishes them.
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
command -v go > /dev/null || die "go is not on PATH"
command -v jq > /dev/null || die "jq is not on PATH"

# Go commands run from an empty directory, so no go.mod or go.work around them
# selects a toolchain or a workspace: a directive newer than the local Go is
# read and written, never acted on.
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT
gocmd() { (cd "$scratch" && GOWORK=off GOFLAGS= GOTOOLCHAIN=local go "$@"); }

[[ -d source ]] || die "no source/ directory under $root"
find source -name go.mod -type f > "$scratch/list" || die "could not list source/"
sort -o "$scratch/list" "$scratch/list" || die "could not sort the project list"
files=(go.work)
while IFS= read -r f; do
  files+=("$f")
done < "$scratch/list"
(( ${#files[@]} > 1 )) || die "no go.mod under source/"

# A full release in Go's grammar: no leading zeros, and a patch number, since
# `go 1.27` means 1.27.0 and carries every advisory fixed after it.
is_release() { [[ "$1" =~ ^[1-9][0-9]*\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; }

# older A B: release A is older than release B. Components carry no leading
# zeros, so the shorter one is the smaller and equal lengths compare as text:
# no arithmetic, so no component is too large to compare.
older() {
  local -a a b
  local i
  IFS=. read -r -a a <<< "$1"
  IFS=. read -r -a b <<< "$2"
  for i in 0 1 2; do
    if (( ${#a[i]} != ${#b[i]} )); then
      (( ${#a[i]} < ${#b[i]} ))
      return
    fi
    [[ "${a[i]}" < "${b[i]}" ]] && return 0
    [[ "${a[i]}" > "${b[i]}" ]] && return 1
  done
  return 1
}

errors=0
current=()
for f in "${files[@]}"; do
  current+=("")
  # Paths are printed in messages the runner reads as workflow commands, and
  # every project path is a module path segment anyway.
  if [[ ! "$f" =~ ^[A-Za-z0-9._/-]+$ ]]; then
    echo "a project path holds a character outside [A-Za-z0-9._/-]" >&2
    errors=1
    continue
  fi
  if [[ -L "$f" || ! -f "$f" ]]; then
    echo "$f: not a regular file" >&2
    errors=1
    continue
  fi
  if [[ "$f" == go.work ]]; then
    json="$(gocmd work edit -json "$root/$f" 2>&1)" || { echo "$f: $json" >&2; errors=1; continue; }
  else
    json="$(gocmd mod edit -json "$root/$f" 2>&1)" || { echo "$f: $json" >&2; errors=1; continue; }
  fi
  d="$(jq -r '.Go // ""' <<< "$json")"
  if ! is_release "$d"; then
    echo "$f: go directive '${d}' is not a full release such as 1.27.5" >&2
    errors=1
    continue
  fi
  current[${#current[@]}-1]="$d"
done
(( errors == 0 )) || die "nothing written or checked: fix the files above first"

[[ -n "$version" ]] || version="${current[0]}"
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
  [[ -w "${files[i]}" ]] || die "${files[i]} is not writable"
  if older "$version" "${current[i]}"; then
    die "${files[i]} names go ${current[i]}, newer than $version: refusing to lower it"
  fi
done

for i in "${!files[@]}"; do
  f="${files[i]}"
  [[ "${current[i]}" == "$version" ]] && continue
  if [[ "$f" == go.work ]]; then
    gocmd work edit -go="$version" "$root/$f" || die "$f: could not write go $version"
  else
    gocmd mod edit -go="$version" "$root/$f" || die "$f: could not write go $version"
  fi
  echo "$f: go ${current[i]} -> go $version"
done
