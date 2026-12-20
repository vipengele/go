#!/usr/bin/env bash
# detect.sh — the body of the changed-projects action (action.yml states the rules). Run from the
# repository root with EVENT, PR_BASE, MERGE_BASE, PUSH_BEFORE and GITHUB_OUTPUT set; it appends
# `projects=<JSON array>` to $GITHUB_OUTPUT. detect_test.sh exercises it. Needs git, go and jq.
set -euo pipefail

mapfile -t gomods < <(find source -name go.mod -type f 2>/dev/null | sort)
if ((${#gomods[@]} == 0)); then
  echo "no project under source/ yet"
  echo "projects=[]" >> "$GITHUB_OUTPUT"
  exit 0
fi

all="$(printf '%s\n' "${gomods[@]}" | sed -e 's|^source/||' -e 's|/go\.mod$||' | sort -u | jq -R . | jq -sc .)"

case "$EVENT" in
  pull_request*) base="$PR_BASE" ;;
  merge_group)   base="$MERGE_BASE" ;;
  push)          base="$PUSH_BEFORE" ;;
  *)             base="" ;;
esac

# An all-zero SHA is what a push that creates a branch reports.
if [[ -z "$base" || "$base" =~ ^0+$ ]] || ! git cat-file -e "${base}^{commit}" 2>/dev/null; then
  echo "no usable base for ${EVENT}; selecting every project"
  echo "projects=${all}" >> "$GITHUB_OUTPUT"
  exit 0
fi

changed="$(git diff --name-only "$base" HEAD)"
echo "changed files:"; echo "$changed" | sed 's/^/  /'

if grep -qE '^(\.github/(workflows/(ci-[a-z]+|toleo[a-z-]*)\.yml|actions/)|\.lydite/|go\.work(\.sum)?$|\.toleo\.yaml$)' <<< "$changed"; then
  echo "a shared CI file changed; selecting every project"
  echo "projects=${all}" >> "$GITHUB_OUTPUT"
  exit 0
fi

# owner($path): the project whose identifier is the longest prefix of
# $path at a `/` boundary, or null. Only existing projects are
# candidates, so a file of a project directory that no longer exists
# selects nothing.
owner='def owner($path):
  [$all[] as $p | select($path == $p or ($path | startswith($p + "/"))) | $p]
  | max_by(length);'

selected="$(grep -E '^source/' <<< "$changed" | jq -R . | jq -sc --argjson all "$all" "${owner}"'
  [.[] | ltrimstr("source/") as $f | owner($f) | select(. != null)] | unique' || true)"
selected="${selected:-[]}"

# The release-tool workflows live outside source/ but belong to the
# `update` project; they select it, and nothing else, when it exists.
if grep -qE '^\.github/workflows/release-tool[a-z-]*\.yml$' <<< "$changed"; then
  selected="$(jq -c --argjson all "$all" '. + [$all[] | select(. == "update")] | unique' <<< "$selected")"
fi

# A require of go.vipengele.org/<path> is a cross-project edge to the
# project owning <path> (ADR-0053, ADR-0004); the closure selects every
# consumer of a selected project.
edges="$(for gomod in "${gomods[@]}"; do
  project="$(sed -e 's|^source/||' -e 's|/go\.mod$||' <<< "$gomod")"
  go mod edit -json "$gomod" | jq -c --arg project "$project" --argjson all "$all" "${owner}"'
    {project: $project,
     deps: [(.Require // [])[].Path
            | select(startswith("go.vipengele.org/"))
            | owner(ltrimstr("go.vipengele.org/"))
            | select(. != null)] | unique}'
done | jq -sc .)"

selected="$(jq -nc --argjson selected "$selected" --argjson edges "$edges" '
  def dependents($p):
    [$edges[] | select(.project != $p) | select(any(.deps[]; . == $p)) | .project] | unique;

  def closure:
    . as $set
    | ($set + [$set[] as $p | dependents($p)[]] | unique) as $next
    | if $next == $set then $set else $next | closure end;

  $selected | unique | closure')"
echo "projects=${selected}" >> "$GITHUB_OUTPUT"
