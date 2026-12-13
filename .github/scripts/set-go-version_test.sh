#!/usr/bin/env bash
# set-go-version_test.sh — exercises set-go-version.sh against throwaway
# repositories. Run it from anywhere; it needs only git and a POSIX userland.
set -euo pipefail

script="$(cd "$(dirname "$0")" && pwd)/set-go-version.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
failures=0
n=0

# fixture <dir>: a repository holding go.work and two projects on go 1.27.4,
# one nested, with the script at its usual path.
fixture() {
  local dir="$1"
  mkdir -p "$dir/.github/scripts" "$dir/source/a" "$dir/source/b/c"
  cp "$script" "$dir/.github/scripts/"
  printf 'go 1.27.4\n\nuse ./source/a\n' > "$dir/go.work"
  printf 'module example.com/a\n\ngo 1.27.4\n' > "$dir/source/a/go.mod"
  printf 'module example.com/b/c\n\ngo 1.27.4 // the toolchain line\n\nrequire example.com/a v1.0.0\n' > "$dir/source/b/c/go.mod"
  git -C "$dir" init -q
}

run() { "$1/.github/scripts/set-go-version.sh" "${@:2}"; }

pass() { n=$((n + 1)); echo "PASS $1"; }
fail() { n=$((n + 1)); failures=$((failures + 1)); echo "FAIL $1: $2"; }

expect_status() { # name want got
  if [[ "$2" == "$3" ]]; then pass "$1"; else fail "$1" "exit $3, want $2"; fi
}

t=0
next() { t=$((t + 1)); dir="$work/t$t"; fixture "$dir"; }

next
run "$dir" 1.27.5 > /dev/null 2>&1 || true
if [[ "$(cat "$dir/source/a/go.mod")" == $'module example.com/a\n\ngo 1.27.5' ]] \
  && grep -qx 'go 1.27.5' "$dir/go.work"; then
  pass "writes the release into go.work and every go.mod"
else
  fail "writes the release into go.work and every go.mod" "$(cat "$dir/source/a/go.mod")"
fi
if grep -qx 'go 1.27.5 // the toolchain line' "$dir/source/b/c/go.mod"; then
  pass "keeps a trailing comment on the directive"
else
  fail "keeps a trailing comment on the directive" "$(grep '^go' "$dir/source/b/c/go.mod")"
fi
status=0; run "$dir" --check > /dev/null || status=$?
expect_status "--check passes once every directive matches go.work" 0 "$status"

next
printf 'go 1.27.5\n' > "$dir/go.work"
status=0; out="$(run "$dir" --check)" || status=$?
expect_status "--check fails when a go.mod differs from go.work" 1 "$status"
if [[ "$out" == *"source/a/go.mod: go 1.27.4, want go 1.27.5"* ]]; then
  pass "--check names each differing file"
else
  fail "--check names each differing file" "$out"
fi

for bad in 1.27 1.027.5 01.27.5 1.27.05 1.27.5rc1 ""; do
  next
  status=0; run "$dir" "$bad" > /dev/null 2>&1 || status=$?
  expect_status "refuses '$bad' as a release" 2 "$status"
  if [[ "$bad" != "" ]] && ! grep -qx 'go 1.27.4' "$dir/go.work"; then
    fail "refusing '$bad' writes nothing" "$(cat "$dir/go.work")"
  fi
done

next
status=0; run "$dir" 1.27.3 > /dev/null 2>&1 || status=$?
expect_status "refuses to lower a directive" 2 "$status"
if grep -qx 'go 1.27.4' "$dir/source/a/go.mod" && grep -qx 'go 1.27.4' "$dir/go.work"; then
  pass "a refused downgrade writes nothing"
else
  fail "a refused downgrade writes nothing" "$(cat "$dir/go.work")"
fi

next
printf 'module example.com/b/c\n' > "$dir/source/b/c/go.mod"
status=0; run "$dir" 1.27.5 > /dev/null 2>&1 || status=$?
expect_status "refuses when a go.mod has no directive" 2 "$status"
if grep -qx 'go 1.27.4' "$dir/go.work" && grep -qx 'go 1.27.4' "$dir/source/a/go.mod"; then
  pass "a go.mod with no directive stops the run before any write"
else
  fail "a go.mod with no directive stops the run before any write" "$(cat "$dir/go.work")"
fi

next
outside="$work/outside-go.mod"
printf 'module example.com/elsewhere\n\ngo 1.27.4\n' > "$outside"
mkdir -p "$dir/source/link"
ln -s "$outside" "$dir/source/link/go.mod"
status=0; run "$dir" 1.27.5 > /dev/null 2>&1 || status=$?
expect_status "refuses a go.mod that is a symlink" 2 "$status"
if grep -qx 'go 1.27.4' "$outside" && grep -qx 'go 1.27.4' "$dir/go.work"; then
  pass "a symlinked go.mod and its target are left untouched"
else
  fail "a symlinked go.mod and its target are left untouched" "$(cat "$outside")"
fi

next
rm -rf "$dir/source"
status=0; run "$dir" 1.27.5 > /dev/null 2>&1 || status=$?
expect_status "refuses a tree with no source/ directory" 2 "$status"

next
mkdir "$dir/.git/set-go-version.lock"
status=0; run "$dir" 1.27.5 > /dev/null 2>&1 || status=$?
expect_status "refuses while another run holds the lock" 2 "$status"
if [[ -d "$dir/.git/set-go-version.lock" ]] && grep -qx 'go 1.27.4' "$dir/go.work"; then
  pass "a refused run leaves the other run's lock and writes nothing"
else
  fail "a refused run leaves the other run's lock and writes nothing" "lock or go.work changed"
fi

next
run "$dir" 1.27.5 > /dev/null 2>&1 || true
if [[ ! -d "$dir/.git/set-go-version.lock" ]] && [[ -z "$(find "$dir/source" "$dir" -maxdepth 1 -name '.go.*' -print)" ]]; then
  pass "a finished run leaves no lock and no temporary file"
else
  fail "a finished run leaves no lock and no temporary file" "$(ls -a "$dir" "$dir/.git")"
fi

echo "$((n - failures)) of $n passed"
(( failures == 0 ))
