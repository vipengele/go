#!/usr/bin/env bash
# set-go-version_test.sh — exercises set-go-version.sh against throwaway
# repositories. Needs git, go and jq.
set -euo pipefail

script="$(cd "$(dirname "$0")" && pwd)/set-go-version.sh"
work="$(mktemp -d)"
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
failures=0
n=0

# fixture <dir>: a committed repository holding go.work and two projects on
# go 1.27.4, one nested and with a commented directive, and the script at its
# usual path.
fixture() {
  local dir="$1"
  mkdir -p "$dir/.github/scripts" "$dir/source/a" "$dir/source/b/c"
  cp "$script" "$dir/.github/scripts/"
  printf 'go 1.27.4\n\nuse ./source/a\n' > "$dir/go.work"
  printf 'module example.com/a\n\ngo 1.27.4\n' > "$dir/source/a/go.mod"
  printf 'module example.com/b/c\n\ngo 1.27.4 // the toolchain line\n' > "$dir/source/b/c/go.mod"
  git -C "$dir" init -q
  git -C "$dir" add -A
  git -C "$dir" -c user.name=t -c user.email=t@example.com commit -qm fixture
}

run() { "$1/.github/scripts/set-go-version.sh" "${@:2}"; }

pass() { n=$((n + 1)); echo "PASS $1"; }
fail() { n=$((n + 1)); failures=$((failures + 1)); echo "FAIL $1: $2"; }

expect_status() { # name want got
  if [[ "$2" == "$3" ]]; then pass "$1"; else fail "$1" "exit $3, want $2"; fi
}

# unchanged <name> <dir>: nothing in the fixture was modified.
unchanged() {
  local changes
  changes="$(git -C "$2" status --porcelain)"
  if [[ -z "$changes" ]]; then pass "$1"; else fail "$1" "$changes"; fi
}

directive_of() { awk '$1 == "go" { print $2; exit }' "$1"; }

t=0
next() { t=$((t + 1)); dir="$work/t$t"; fixture "$dir"; }

next
status=0; run "$dir" 1.27.5 > /dev/null 2>&1 || status=$?
expect_status "writing a newer release succeeds" 0 "$status"
if [[ "$(directive_of "$dir/go.work")" == 1.27.5 && "$(directive_of "$dir/source/a/go.mod")" == 1.27.5 ]]; then
  pass "writes the release into go.work and every go.mod"
else
  fail "writes the release into go.work and every go.mod" "$(cat "$dir/source/a/go.mod")"
fi
if grep -qx 'go 1.27.5 // the toolchain line' "$dir/source/b/c/go.mod"; then
  pass "keeps a trailing comment on the directive"
else
  fail "keeps a trailing comment on the directive" "$(grep '^go' "$dir/source/b/c/go.mod")"
fi
if [[ "$(git -C "$dir" status --porcelain | sort)" == $' M go.work\n M source/a/go.mod\n M source/b/c/go.mod' ]]; then
  pass "a write changes the manifests and leaves nothing else behind"
else
  fail "a write changes the manifests and leaves nothing else behind" "$(git -C "$dir" status --porcelain)"
fi
status=0; run "$dir" --check > /dev/null || status=$?
expect_status "--check passes once every directive matches go.work" 0 "$status"

next
printf 'go 1.27.5\n' > "$dir/go.work"
status=0; out="$(run "$dir" --check)" || status=$?
expect_status "--check fails when a go.mod differs from go.work" 1 "$status"
if [[ "$out" == *"source/a/go.mod: go 1.27.4, want go 1.27.5"* && "$out" == *"source/b/c/go.mod: go 1.27.4, want go 1.27.5"* ]]; then
  pass "--check names every differing file"
else
  fail "--check names every differing file" "$out"
fi

next
printf 'module example.com/a\r\n\r\ngo 1.27.4\r\n' > "$dir/source/a/go.mod"
status=0; run "$dir" --check > /dev/null 2>&1 || status=$?
expect_status "reads a go.mod with CRLF line endings" 0 "$status"

next
mkdir -p "$dir/source/testdata/m"
printf 'module example.com/testdata/m\n\ngo 1.27.3\n' > "$dir/source/testdata/m/go.mod"
status=0; run "$dir" --check > /dev/null 2>&1 || status=$?
expect_status "checks a project under a directory named testdata, as CI builds it" 1 "$status"

for bad in 1.27 1.027.5 01.27.5 1.27.05 1.27.5rc1 ""; do
  next
  status=0; run "$dir" "$bad" > /dev/null 2>&1 || status=$?
  expect_status "refuses '$bad' as a release" 2 "$status"
  unchanged "refusing '$bad' writes nothing" "$dir"
done

next
status=0; run "$dir" 1.27.3 > /dev/null 2>&1 || status=$?
expect_status "refuses to lower a directive" 2 "$status"
unchanged "a refused downgrade writes nothing" "$dir"

next
printf 'module example.com/a\n\ngo 1.27.99999999999999999999\n' > "$dir/source/a/go.mod"
git -C "$dir" -c user.name=t -c user.email=t@example.com commit -qam big
status=0; run "$dir" 1.27.5 > /dev/null 2>&1 || status=$?
expect_status "refuses to lower a directive whose patch exceeds any integer" 2 "$status"
unchanged "a refused downgrade past the integer range writes nothing" "$dir"

for current in 1.28 1.28rc1; do
  next
  printf 'module example.com/a\n\ngo %s\n' "$current" > "$dir/source/a/go.mod"
  git -C "$dir" -c user.name=t -c user.email=t@example.com commit -qam lang
  status=0; run "$dir" 1.27.5 > /dev/null 2>&1 || status=$?
  expect_status "refuses while a go.mod names '$current', not a full release" 2 "$status"
  unchanged "a go.mod naming '$current' stops the run before any write" "$dir"
done

next
printf 'module example.com/b/c\n\ngo 1.27.4\ngo 1.27.4\n' > "$dir/source/b/c/go.mod"
git -C "$dir" -c user.name=t -c user.email=t@example.com commit -qam dup
status=0; run "$dir" 1.27.5 > /dev/null 2>&1 || status=$?
expect_status "refuses a go.mod with a repeated go directive" 2 "$status"
unchanged "a repeated directive stops the run before any write" "$dir"

next
printf 'module example.com/b/c\n' > "$dir/source/b/c/go.mod"
git -C "$dir" -c user.name=t -c user.email=t@example.com commit -qam nodirective
status=0; run "$dir" 1.27.5 > /dev/null 2>&1 || status=$?
expect_status "refuses when a go.mod has no directive" 2 "$status"
unchanged "a go.mod with no directive stops the run before any write" "$dir"

next
chmod a-w "$dir/source/b/c/go.mod"
status=0; run "$dir" 1.27.5 > /dev/null 2>&1 || status=$?
expect_status "refuses when a go.mod is not writable" 2 "$status"
unchanged "an unwritable go.mod stops the run before any write" "$dir"

next
outside="$work/outside-go.mod"
printf 'module example.com/elsewhere\n\ngo 1.27.4\n' > "$outside"
mkdir -p "$dir/source/link"
ln -s "$outside" "$dir/source/link/go.mod"
status=0; run "$dir" 1.27.5 > /dev/null 2>&1 || status=$?
expect_status "skips a go.mod that is a symlink, as CI does, and writes the rest" 0 "$status"
if [[ "$(directive_of "$outside")" == 1.27.4 ]]; then
  pass "a symlinked go.mod's target is left untouched"
else
  fail "a symlinked go.mod's target is left untouched" "$(cat "$outside")"
fi

next
mkdir -p "$dir/source/x"$'\n'"::warning::y"
printf 'module example.com/x\n\ngo 1.27.4\n' > "$dir/source/x"$'\n'"::warning::y/go.mod"
status=0; err="$(run "$dir" --check 2>&1)" || status=$?
expect_status "refuses a project path holding a newline" 2 "$status"
if [[ "$err" != *"::warning::"* ]]; then
  pass "a refused path is not printed"
else
  fail "a refused path is not printed" "$err"
fi

next
chmod 000 "$dir/source/b"
status=0; run "$dir" --check > /dev/null 2>&1 || status=$?
chmod 755 "$dir/source/b"
expect_status "refuses, not reports a mismatch, when source/ cannot be listed" 2 "$status"

next
mkdir -p "$work/bin"
printf '#!/bin/sh\nexit 1\n' > "$work/bin/sort"
chmod +x "$work/bin/sort"
status=0; PATH="$work/bin:$PATH" run "$dir" --check > /dev/null 2>&1 || status=$?
expect_status "refuses when the project list cannot be sorted" 2 "$status"

next
rm -rf "$dir/source"
status=0; run "$dir" 1.27.5 > /dev/null 2>&1 || status=$?
expect_status "refuses a tree with no source/ directory" 2 "$status"

echo "$((n - failures)) of $n passed"
(( failures == 0 ))
