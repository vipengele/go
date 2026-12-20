#!/usr/bin/env bash
# detect_test.sh — exercises detect.sh against throwaway repositories. Needs git, go and jq.
set -euo pipefail

script="$(cd "$(dirname "$0")" && pwd)/detect.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
failures=0
n=0

# gomod <dir> <path> [required path...]: source/<path>/go.mod declaring go.vipengele.org/<path> and
# requiring each go.vipengele.org/<required path> at v0.0.0.
gomod() {
  local dir="$1" path="$2" req
  mkdir -p "$dir/source/$path"
  printf 'module go.vipengele.org/%s\n\ngo 1.27.5\n' "$path" > "$dir/source/$path/go.mod"
  shift 2
  for req in "$@"; do
    printf 'require go.vipengele.org/%s v0.0.0\n' "$req" >> "$dir/source/$path/go.mod"
  done
}

commit() { git -C "$1" add -A && git -C "$1" -c user.name=t -c user.email=t@example.com commit -qm "$2"; }

# fixture <dir>: a committed repository holding `daemon`, the project `daemon/telemetry` nested
# inside it and requiring it, `tool`, which requires `daemon/telemetry`, `other`, which requires
# nothing, and the grouping directory source/cli holding `cli/core`.
fixture() {
  local dir="$1"
  gomod "$dir" daemon
  gomod "$dir" daemon/telemetry daemon
  gomod "$dir" tool daemon/telemetry
  gomod "$dir" other
  gomod "$dir" cli/core
  printf 'package daemon\n' > "$dir/source/daemon/daemon.go"
  printf 'package telemetry\n' > "$dir/source/daemon/telemetry/telemetry.go"
  printf 'package other\n' > "$dir/source/other/other.go"
  git -C "$dir" init -q
  commit "$dir" fixture
}

pass() { n=$((n + 1)); echo "PASS $1"; }
fail() { n=$((n + 1)); failures=$((failures + 1)); echo "FAIL $1: $2"; }

# selects <name> <dir> <want JSON>: detect.sh, run on a pull request whose base is the fixture's
# first commit, selects exactly <want JSON>.
selects() {
  local out got status=0
  out="$work/output-$n"
  : > "$out"
  (cd "$2" && EVENT=pull_request PR_BASE="$(git rev-list --max-parents=0 HEAD)" MERGE_BASE='' \
    PUSH_BEFORE='' GITHUB_OUTPUT="$out" "$script" > /dev/null 2>&1) || status=$?
  got="$(sed -n 's/^projects=//p' "$out")"
  if ((status != 0)); then
    fail "$1" "exit $status"
  elif [[ "$(jq -c 'sort' <<< "$got")" == "$(jq -c 'sort' <<< "$3")" ]]; then
    pass "$1"
  else
    fail "$1" "got $got, want $3"
  fi
}

t=0
next() { t=$((t + 1)); dir="$work/t$t"; fixture "$dir"; }

next
printf '// changed\n' >> "$dir/source/daemon/telemetry/telemetry.go"
commit "$dir" change
selects "a change inside a nested project selects it and its dependents, not the enclosing project" \
  "$dir" '["daemon/telemetry","tool"]'

next
printf '// changed\n' >> "$dir/source/daemon/daemon.go"
commit "$dir" change
selects "a change to the enclosing project selects the nested project that requires it" \
  "$dir" '["daemon","daemon/telemetry","tool"]'

next
printf '// changed\n' >> "$dir/source/other/other.go"
commit "$dir" change
selects "a change to a project nobody requires selects it alone" "$dir" '["other"]'

next
printf 'x\n' > "$dir/source/cli/README.md"
commit "$dir" change
selects "a change in a grouping directory but outside every project selects nothing" "$dir" '[]'

next
printf 'x\n' > "$dir/go.work"
commit "$dir" change
selects "a change to go.work selects every project" \
  "$dir" '["cli/core","daemon","daemon/telemetry","other","tool"]'

echo "$((n - failures)) of $n passed"
((failures == 0))
