#!/usr/bin/env bash
# run.sh — the self-test of the release scripts in .github/scripts/release.
#
# Usage: run.sh [case-name...]
#
# Each case builds its own git repository in a temporary directory, runs one
# script against it and asserts on the result. Offline and quick: no network,
# no fetch, no Go toolchain download. Prints one PASS or FAIL line per case and
# exits non-zero when any case fails. With arguments, only the named cases run.
#
# A case is a function registered with `register <name> <function>`; each
# script under test has its own section below.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
scripts="$(cd "$here/.." && pwd)"

# shellcheck source=fixture.sh
source "$here/fixture.sh"

export GOWORK=off GOTOOLCHAIN=local GOFLAGS=-mod=mod GOPROXY=off

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

cases=()
declare -A case_fn=()

# register <name> <function>: add a case.
register() {
  cases+=("$1")
  case_fn[$1]="$2"
}

# fail <message>: fail the current case.
fail() {
  printf '  %s\n' "$*" >&2
  return 1
}

# --- pending.sh ---------------------------------------------------------------

# pending [releases...]: run pending.sh on $FIXTURE with its local tags and the
# given Release tags. Sets $out, $err and $status.
pending() {
  local releases="$FIXTURE.releases"
  printf '%s\n' "$@" | grep -v '^$' > "$releases" || true
  status=0
  out="$("$scripts/pending.sh" "$FIXTURE" "$(fixture_tags_file)" "$releases" 2> "$FIXTURE.err")" || status=$?
  err="$(cat "$FIXTURE.err")"
}

# expect_json <jq-expected>: pending.sh succeeded and printed, after `jq -S`,
# the JSON given in jq syntax.
expect_json() {
  local want got
  ((status == 0)) || fail "pending.sh exited $status: $err" || return 1
  want="$(jq -nSc "$1")"
  got="$(jq -Sc . <<< "$out")" || fail "output is not JSON: $out" || return 1
  [[ "$got" == "$want" ]] || fail "want $want" "got  $got" || return 1
}

# expect_error <pattern>: pending.sh failed and its stderr matches the pattern.
expect_error() {
  ((status != 0)) || fail "pending.sh succeeded, printing $out" || return 1
  grep -qE "$1" <<< "$err" || fail "stderr does not match /$1/: $err" || return 1
}

pending_empty_set() {
  fixture_repo empty
  fixture_project a
  fixture_commit
  pending
  expect_json '{tiers: [], unannounced: []}'
}
register "pending: an empty set" pending_empty_set

pending_no_projects() {
  fixture_repo no-projects
  fixture_commit
  pending
  expect_json '{tiers: [], unannounced: []}'
}
register "pending: a repository with no project" pending_no_projects

pending_one_project() {
  fixture_repo one
  fixture_project cli/core
  fixture_notes cli/core v0.1.0
  fixture_commit
  pending
  expect_json '{tiers: [[{project: "cli/core", version: "v0.1.0"}]], unannounced: []}'
}
register "pending: one project" pending_one_project

pending_chain() {
  fixture_repo chain
  fixture_project commons
  fixture_project cli/spec commons
  fixture_project update cli/spec
  for p in commons cli/spec update; do fixture_notes "$p" v0.2.0; done
  fixture_commit
  pending
  expect_json '{tiers: [[{project: "commons", version: "v0.2.0"}],
                        [{project: "cli/spec", version: "v0.2.0"}],
                        [{project: "update", version: "v0.2.0"}]],
                unannounced: []}'
}
register "pending: a 3-deep chain in tier order" pending_chain

pending_through_released() {
  fixture_repo through-released
  fixture_project a
  fixture_project b a
  fixture_project c b
  fixture_notes b v0.1.0
  fixture_commit
  fixture_tag source/b/v0.1.0
  fixture_notes a v0.1.0
  fixture_notes c v0.1.0
  fixture_commit
  pending source/b/v0.1.0
  expect_json '{tiers: [[{project: "a", version: "v0.1.0"}], [{project: "c", version: "v0.1.0"}]],
                unannounced: []}'
}
register "pending: a dependency through a released project still orders" pending_through_released

pending_major_suffix() {
  fixture_repo major-suffix
  fixture_project a
  fixture_project b a/v2
  fixture_notes a v0.1.0
  fixture_notes b v0.1.0
  fixture_commit
  pending
  expect_json '{tiers: [[{project: "a", version: "v0.1.0"}], [{project: "b", version: "v0.1.0"}]],
                unannounced: []}'
}
register "pending: a require with a major suffix is an edge to its project" pending_major_suffix

pending_independent() {
  fixture_repo independent
  fixture_project config
  fixture_project commons
  fixture_project filelock
  fixture_notes filelock v1.0.0
  fixture_notes commons v0.3.0
  fixture_notes config v0.1.1
  fixture_commit
  pending
  expect_json '{tiers: [[{project: "commons", version: "v0.3.0"},
                         {project: "config", version: "v0.1.1"},
                         {project: "filelock", version: "v1.0.0"}]],
                unannounced: []}'
}
register "pending: independent projects share one sorted tier" pending_independent

pending_unannounced() {
  fixture_repo unannounced
  fixture_project a
  fixture_project b
  fixture_notes a v0.1.0
  fixture_notes b v0.1.0
  fixture_commit
  fixture_tag source/a/v0.1.0
  fixture_tag source/b/v0.1.0
  pending source/b/v0.1.0
  expect_json '{tiers: [], unannounced: ["source/a/v0.1.0"]}'
}
register "pending: a tag with notes and no Release is unannounced" pending_unannounced

pending_tag_without_notes() {
  fixture_repo tag-without-notes
  fixture_project spike/probe
  fixture_commit
  fixture_tag source/spike/probe/v0.0.1
  fixture_tag tools/vanity-worker/v1.0.0
  pending
  expect_json '{tiers: [], unannounced: []}'
}
register "pending: a tag without notes is ignored" pending_tag_without_notes

pending_tag_commit_lacks_notes() {
  fixture_repo tag-commit-lacks-notes
  fixture_project a
  fixture_commit
  fixture_tag source/a/v0.1.0
  fixture_notes a v0.1.0
  fixture_commit "notes after the tag"
  pending
  expect_json '{tiers: [], unannounced: []}'
}
register "pending: a tag whose commit lacks its notes is not unannounced" pending_tag_commit_lacks_notes

pending_notes_without_project() {
  fixture_repo notes-without-project
  fixture_project cli/core
  fixture_notes gone v0.1.0
  fixture_notes cli v0.1.0
  fixture_notes cli/core/extra v0.1.0
  mkdir -p "$FIXTURE/docs/release-notes/cli/core"
  printf 'notes index\n' > "$FIXTURE/docs/release-notes/cli/core/README.md"
  fixture_commit
  pending
  expect_json '{tiers: [], unannounced: []}'
}
register "pending: notes outside a project, or not named for a version, are ignored" pending_notes_without_project

pending_ls_remote_input() {
  fixture_repo ls-remote-input
  fixture_project a
  fixture_project b
  fixture_notes a v0.1.0
  fixture_notes b v0.2.0
  fixture_commit
  fixture_tag source/a/v0.1.0
  local tags="$FIXTURE.remote" releases="$FIXTURE.releases"
  fixture_git for-each-ref --format='%(objectname)%09%(refname)' refs/tags > "$tags"
  fixture_git for-each-ref --format='%(*objectname)%09%(refname)^{}' refs/tags >> "$tags"
  : > "$releases"
  status=0
  out="$("$scripts/pending.sh" "$FIXTURE" "$tags" "$releases" 2> "$FIXTURE.err")" || status=$?
  err="$(cat "$FIXTURE.err")"
  expect_json '{tiers: [[{project: "b", version: "v0.2.0"}]], unannounced: ["source/a/v0.1.0"]}'
}
register "pending: reads git ls-remote output, peeled lines included" pending_ls_remote_input

pending_tag_not_fetched() {
  fixture_repo tag-not-fetched
  fixture_project a
  fixture_commit
  local tags="$FIXTURE.remote" releases="$FIXTURE.releases"
  printf 'source/a/v0.1.0\n' > "$tags"
  : > "$releases"
  status=0
  out="$("$scripts/pending.sh" "$FIXTURE" "$tags" "$releases" 2> "$FIXTURE.err")" || status=$?
  err="$(cat "$FIXTURE.err")"
  expect_error 'source/a/v0.1.0 is listed but not present'
}
register "pending: a listed tag missing from the checkout is an error" pending_tag_not_fetched

pending_two_versions() {
  fixture_repo two-versions
  fixture_project a
  fixture_notes a v0.1.0
  fixture_notes a v0.2.0
  fixture_commit
  pending
  expect_error 'a has more than one pending version: v0.1.0, v0.2.0'
}
register "pending: two pending versions of one project is an error" pending_two_versions

pending_cycle() {
  fixture_repo cycle
  fixture_project a c
  fixture_project b a
  fixture_project c b
  fixture_project d
  fixture_notes d v0.1.0
  fixture_commit
  pending
  expect_error 'dependency cycle among projects: a, b, c$'
}
register "pending: a dependency cycle is an error" pending_cycle

# chain_of <n>: projects p1 … p<n>, each requiring the one before, all pending.
chain_of() {
  local i
  fixture_project p1
  fixture_notes p1 v0.1.0
  for ((i = 2; i <= $1; i++)); do
    fixture_project "p$i" "p$((i - 1))"
    fixture_notes "p$i" v0.1.0
  done
  fixture_commit
}

pending_depth_eight() {
  fixture_repo depth-eight
  chain_of 8
  pending
  expect_json '{tiers: [range(1; 9) | [{project: "p\(.)", version: "v0.1.0"}]], unannounced: []}'
}
register "pending: 8 tiers are accepted" pending_depth_eight

pending_depth_nine() {
  fixture_repo depth-nine
  chain_of 9
  pending
  expect_error 'pending projects are 9 tiers deep, more than 8: p9'
}
register "pending: more than 8 tiers is an error" pending_depth_nine

# --- release-project.sh -------------------------------------------------------

fixture_shims

# release_project <args...>: run release-project.sh on $FIXTURE, with the
# stubs of gh and `go list` first on PATH, short retry budgets and no host git
# config. Sets $out, $err and $status; stub calls go to $STUB_LOG.
release_project() {
  export STUB_LOG="$FIXTURE.calls"
  touch "$STUB_LOG"
  status=0
  out="$(PATH="$WORK/bin:$PATH" RELEASE_ROOT="$FIXTURE" \
    RELEASE_VANITY_BASE="${RELEASE_VANITY_BASE:-http://127.0.0.1:9}" \
    RELEASE_WORKER_TIMEOUT=1 RELEASE_WORKER_INTERVAL=0.2 \
    RELEASE_PROXY_ATTEMPTS=3 RELEASE_PROXY_INTERVAL=0 \
    GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
    "$scripts/release-project.sh" "$@" 2> "$FIXTURE.err")" || status=$?
  err="$(cat "$FIXTURE.err")"
}

# expect_ok: release-project.sh succeeded.
expect_ok() {
  ((status == 0)) || fail "release-project.sh exited $status: $err" || return 1
}

# expect_fail <pattern>: release-project.sh failed and its stderr matches the
# pattern.
expect_fail() {
  ((status != 0)) || fail "release-project.sh succeeded, printing $out" || return 1
  grep -qE "$1" <<< "$err" || fail "stderr does not match /$1/: $err" || return 1
}

# expect_calls <expected>: the stub calls, one per line, are exactly these.
expect_calls() {
  local got
  got="$(cat "$STUB_LOG")"
  [[ "$got" == "$1" ]] || fail "want calls:" "$1" "got calls:" "$got" || return 1
}

# releasable: a fixture with origin, where cli/core requires commons, commons
# is tagged v0.1.0 on origin, and the notes of cli/core v0.1.0 are on main.
releasable() {
  fixture_repo "$1"
  fixture_origin
  fixture_project commons
  fixture_notes commons v0.1.0
  fixture_commit "commons"
  fixture_tag source/commons/v0.1.0
  mkdir -p "$FIXTURE/source/cli/core"
  printf 'module go.vipengele.org/cli/core\n\ngo 1.25.0\n\nrequire go.vipengele.org/commons v0.1.0\n' \
    > "$FIXTURE/source/cli/core/go.mod"
  fixture_notes cli/core v0.1.0
  fixture_commit "cli/core"
  fixture_push refs/tags/source/commons/v0.1.0
}

validate_passes() {
  releasable validate-passes
  fixture_worker cli/core
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_ok
  grep -q 'source/cli/core/v0.1.0 at .* is valid' <<< "$out" || fail "no success line: $out"
}
register "release-project: validate passes a releasable commit" validate_passes

validate_replace() {
  releasable validate-replace
  printf '\nreplace go.vipengele.org/commons => ../../commons\n' >> "$FIXTURE/source/cli/core/go.mod"
  fixture_commit "replace"
  fixture_push
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'replace of go.vipengele.org/commons -> \.\./\.\./commons: a consumer'
}
register "release-project: validate fails a replace" validate_replace

validate_untagged_sibling() {
  releasable validate-untagged-sibling
  # The sibling's tag exists in the checkout but not on origin, which is
  # where a consumer resolves it.
  fixture_tag source/commons/v0.2.0
  sed -i 's/commons v0.1.0/commons v0.2.0/' "$FIXTURE/source/cli/core/go.mod"
  fixture_commit "require an unreleased commons"
  fixture_push
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'go.vipengele.org/commons v0.2.0 has no tag source/commons/v0.2.0 on origin'
}
register "release-project: validate fails a sibling untagged on origin" validate_untagged_sibling

validate_pseudo_version() {
  releasable validate-pseudo-version
  sed -i 's/commons v0.1.0/commons v0.1.1-0.20261117043900-0123456789ab/' "$FIXTURE/source/cli/core/go.mod"
  fixture_commit "pseudo-version"
  fixture_push
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'required at the pseudo-version v0.1.1-0.20261117043900-0123456789ab'
}
register "release-project: validate fails a sibling at a pseudo-version" validate_pseudo_version

validate_module_path() {
  releasable validate-module-path
  sed -i 's|^module .*|module go.vipengele.org/core|' "$FIXTURE/source/cli/core/go.mod"
  fixture_commit "wrong module path"
  fixture_push
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'module path is go.vipengele.org/core, expected go.vipengele.org/cli/core'
}
register "release-project: validate fails a module path off the vanity map" validate_module_path

# major_project <name> <module>: a fixture with origin, where source/a declares
# <module> and the notes of a v2.0.0 and a v1.1.0 are on main.
major_project() {
  fixture_repo "$1"
  fixture_origin
  mkdir -p "$FIXTURE/source/a"
  printf 'module %s\n\ngo 1.25.0\n' "$2" > "$FIXTURE/source/a/go.mod"
  fixture_notes a v2.0.0
  fixture_notes a v1.1.0
  fixture_commit "a"
  fixture_push
}

validate_major_suffix() {
  major_project validate-major-suffix go.vipengele.org/a/v2
  fixture_worker a
  release_project validate a v2.0.0 "$(fixture_git rev-parse HEAD)"
  expect_ok
}
register "release-project: validate passes a /v2 module path at v2.0.0" validate_major_suffix

validate_major_suffix_at_v1() {
  major_project validate-major-suffix-at-v1 go.vipengele.org/a/v2
  release_project validate a v1.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'module path is go.vipengele.org/a/v2, expected go.vipengele.org/a for v1.1.0'
}
register "release-project: validate fails a /v2 module path at v1.x" validate_major_suffix_at_v1

validate_major_suffix_missing() {
  major_project validate-major-suffix-missing go.vipengele.org/a
  release_project validate a v2.0.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'module path is go.vipengele.org/a, expected go.vipengele.org/a/v2 for v2.0.0'
}
register "release-project: validate fails a v2.0.0 module path without /v2" validate_major_suffix_missing

validate_major_sibling() {
  fixture_repo validate-major-sibling
  fixture_origin
  mkdir -p "$FIXTURE/source/commons"
  printf 'module go.vipengele.org/commons/v2\n\ngo 1.25.0\n' > "$FIXTURE/source/commons/go.mod"
  fixture_notes commons v2.0.0
  fixture_commit "commons"
  fixture_tag source/commons/v2.0.0
  fixture_project cli/core commons/v2
  fixture_notes cli/core v0.1.0
  fixture_commit "cli/core"
  fixture_push refs/tags/source/commons/v2.0.0
  fixture_worker cli/core
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_ok
}
register "release-project: validate passes a sibling required at /v2 and tagged source/<sibling>/v2.0.0" validate_major_sibling

validate_major_sibling_untagged() {
  fixture_repo validate-major-sibling-untagged
  fixture_origin
  mkdir -p "$FIXTURE/source/commons"
  printf 'module go.vipengele.org/commons/v2\n\ngo 1.25.0\n' > "$FIXTURE/source/commons/go.mod"
  fixture_project cli/core commons/v2
  fixture_notes cli/core v0.1.0
  fixture_commit "cli/core"
  fixture_push
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'go.vipengele.org/commons/v2 v2.0.0 has no tag source/commons/v2.0.0 on origin'
}
register "release-project: validate fails a /v2 sibling untagged on origin" validate_major_sibling_untagged

validate_missing_gomod() {
  releasable validate-missing-gomod
  fixture_notes absent v0.1.0
  fixture_commit "notes without a project"
  fixture_push
  release_project validate absent v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'source/absent/go.mod does not exist at'
}
register "release-project: validate fails a project with no go.mod at the commit" validate_missing_gomod

validate_inside_module() {
  releasable validate-inside-module
  fixture_project cli
  fixture_commit "enclosing module"
  fixture_push
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'source/cli/core is nested inside the module at source/cli'
}
register "release-project: validate fails a project inside another module" validate_inside_module

validate_missing_notes() {
  releasable validate-missing-notes
  release_project validate cli/core v0.2.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'docs/release-notes/cli/core/v0.2.0.md is missing'
}
register "release-project: validate fails missing notes" validate_missing_notes

validate_nested_module() {
  releasable validate-nested-module
  fixture_project cli/core/inner
  fixture_commit "nested module"
  fixture_push
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'source/cli/core contains another module at source/cli/core/inner'
}
register "release-project: validate fails a project holding another module" validate_nested_module

validate_not_on_main() {
  releasable validate-not-on-main
  fixture_git checkout -q -b feature
  fixture_notes cli/core v0.2.0
  fixture_commit "notes off main"
  fixture_push
  release_project validate cli/core v0.2.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'is not on origin/main'
}
register "release-project: validate fails a commit not on main" validate_not_on_main

validate_tag_exists() {
  releasable validate-tag-exists
  fixture_tag source/cli/core/v0.1.0
  fixture_push refs/tags/source/cli/core/v0.1.0
  fixture_git tag -d source/cli/core/v0.1.0 > /dev/null
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'source/cli/core/v0.1.0 already exists on origin'
}
register "release-project: validate fails a tag already on origin" validate_tag_exists

validate_prerelease() {
  releasable validate-prerelease
  fixture_notes cli/core v0.2.0-rc.1
  fixture_commit "prerelease notes"
  fixture_push
  release_project validate cli/core v0.2.0-rc.1 "$(fixture_git rev-parse HEAD)"
  expect_fail 'source/cli/core/v0.2.0-rc.1 carries a prerelease suffix'
}
register "release-project: validate fails a prerelease suffix" validate_prerelease

validate_malformed() {
  releasable validate-malformed
  release_project validate cli/core 0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'source/cli/core/0.1.0 is not source/<project>/vX.Y.Z'
}
register "release-project: validate fails a version that is not vX.Y.Z" validate_malformed

validate_worker_silent() {
  releasable validate-worker-silent
  fixture_worker commons
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail '/cli/core\?go-get=1 does not answer for go.vipengele.org/cli/core after 1s' || return 1
  expect_fail "vipengele/go-vanity's configuration/registry.yaml"
}
register "release-project: validate fails when the vanity host does not answer" validate_worker_silent

validate_worker_fork() {
  releasable validate-worker-fork
  FIXTURE_WORKER_REPO=https://github.com/someone/go-fork fixture_worker cli/core
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'names the repository https://github.com/someone/go-fork for go.vipengele.org/cli/core, not https://github.com/vipengele/go' || return 1
  ! grep -q 'retrying' <<< "$out" || fail "waited on a host that names another repository: $out"
}
register "release-project: validate fails at once when the vanity host names another repository" validate_worker_fork

validate_worker_commented_entry() {
  releasable validate-worker-commented-entry
  FIXTURE_WORKER_HEAD='<!-- <meta name="go-import" content="go.vipengele.org/cli/core git https://github.com/vipengele/go source/cli/core"> -->' \
    FIXTURE_WORKER_REPO=https://github.com/someone/go-fork fixture_worker cli/core
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'names the repository https://github.com/someone/go-fork for go.vipengele.org/cli/core, not https://github.com/vipengele/go'
}
register "release-project: validate ignores a go-import entry inside an HTML comment" validate_worker_commented_entry

validate_worker_ambiguous() {
  releasable validate-worker-ambiguous
  FIXTURE_WORKER_HEAD='<meta name="go-import" content="go.vipengele.org/cli/core git https://github.com/vipengele/go source/cli/core">' \
    fixture_worker cli/core
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'page is ambiguous' || return 1
  ! grep -q 'retrying' <<< "$out" || fail "waited on an ambiguous page: $out"
}
register "release-project: validate fails a page with two go-import entries for the module" validate_worker_ambiguous

tag_pushes() {
  releasable tag-pushes
  local sha bare="$FIXTURE.origin.git" tag=source/cli/core/v0.1.0 body
  sha="$(fixture_git rev-parse HEAD)"
  release_project tag cli/core v0.1.0 "$sha" https://github.com/vipengele/go/actions/runs/42
  expect_ok || return 1
  [[ "$(git -C "$bare" cat-file -t "refs/tags/$tag")" == tag ]] || fail "$tag on origin is not an annotated tag" || return 1
  [[ "$(git -C "$bare" rev-parse "refs/tags/$tag^{commit}")" == "$sha" ]] || fail "$tag on origin is not at $sha" || return 1
  body="$(git -C "$bare" cat-file -p "refs/tags/$tag")"
  grep -q '^tagger github-actions\[bot\] <41898282+github-actions\[bot\]@users.noreply.github.com>' <<< "$body" \
    || fail "tagger is not github-actions[bot]:" "$body" || return 1
  grep -q 'https://github.com/vipengele/go/actions/runs/42' <<< "$body" || fail "no run URL:" "$body" || return 1
  ! grep -q 'BEGIN' <<< "$body" || fail "the tag is signed:" "$body" || return 1
  [[ -z "$(fixture_git config --get user.name || true)" ]] || fail "the bot identity was written to the config" || return 1

  # The same call again fails, and so does a push of that tag from a checkout
  # that lacks it: origin refuses to move a tag.
  release_project tag cli/core v0.1.0 "$sha" https://github.com/vipengele/go/actions/runs/43
  expect_fail 'cannot create the tag|rejected' || return 1
  fixture_git tag -d "$tag" > /dev/null
  release_project tag cli/core v0.1.0 "$(fixture_git rev-parse HEAD~1)" https://github.com/vipengele/go/actions/runs/44
  expect_fail "origin rejected $tag" || return 1
  [[ "$(git -C "$bare" rev-parse "refs/tags/$tag^{commit}")" == "$sha" ]] || fail "$tag on origin moved"
}
register "release-project: tag pushes an annotated bot tag and refuses a second" tag_pushes

# announceable <name> <version>: a fixture with the tag source/a/<version> on
# origin.
announceable() {
  fixture_repo "announce-$1"
  shift
  fixture_origin
  fixture_project a
  fixture_notes a "$1"
  printf 'The notes of a %s.\n' "$1" >> "$FIXTURE/docs/release-notes/a/$1.md"
  fixture_commit
  fixture_tag "source/a/$1"
  fixture_push "refs/tags/source/a/$1"
}

announce_creates_prerelease() {
  announceable prerelease v0.3.0
  # The checkout lacks the tag; announce fetches it from origin.
  fixture_git tag -d source/a/v0.3.0 > /dev/null
  release_project announce source/a/v0.3.0
  expect_ok || return 1
  grep -qx 'gh release create source/a/v0.3.0 --verify-tag --title a v0.3.0 --notes-file .*\.md --prerelease' "$STUB_LOG" \
    || fail "no prerelease create:" "$(cat "$STUB_LOG")" || return 1
  [[ "$(head -2 "$STUB_LOG")" == $'gh release view source/a/v0.3.0\ngo list -m go.vipengele.org/a@v0.3.0' ]] \
    || fail "the Release and the proxy are not checked first:" "$(cat "$STUB_LOG")" || return 1
  grep -q 'The notes of a v0.3.0.' "$STUB_LOG.notes" || fail "the notes are not the tag's"
}
register "release-project: announce creates a prerelease for v0.x from the tag's notes" announce_creates_prerelease

announce_stable() {
  announceable stable v1.0.0
  release_project announce source/a/v1.0.0
  expect_ok || return 1
  grep -qx 'gh release create source/a/v1.0.0 --verify-tag --title a v1.0.0 --notes-file .*\.md' "$STUB_LOG" \
    || fail "no stable create:" "$(cat "$STUB_LOG")"
}
register "release-project: announce creates a full release for v1+" announce_stable

announce_major_suffix() {
  fixture_repo announce-major-suffix
  fixture_origin
  mkdir -p "$FIXTURE/source/a"
  printf 'module go.vipengele.org/a/v2\n\ngo 1.25.0\n' > "$FIXTURE/source/a/go.mod"
  fixture_notes a v2.0.0
  fixture_commit
  fixture_tag source/a/v2.0.0
  fixture_push refs/tags/source/a/v2.0.0
  release_project announce source/a/v2.0.0
  expect_ok || return 1
  grep -qx 'go list -m go.vipengele.org/a/v2@v2.0.0' "$STUB_LOG" \
    || fail "the proxy is not asked for the /v2 module path:" "$(cat "$STUB_LOG")"
}
register "release-project: announce asks the proxy for the /v2 module path of a v2 tag" announce_major_suffix

announce_already_exists() {
  announceable exists v0.1.0
  STUB_GH_CREATE=exists release_project announce source/a/v0.1.0
  expect_ok || return 1
  grep -q 'already exists' <<< "$out" || fail "no already-exists line: $out"
}
register "release-project: announce treats an existing Release as success" announce_already_exists

announce_create_fails() {
  announceable create-fails v0.1.0
  STUB_GH_CREATE=fail release_project announce source/a/v0.1.0
  expect_fail 'gh release create source/a/v0.1.0 failed'
}
register "release-project: announce fails when the Release cannot be created" announce_create_fails

announce_view_exists() {
  announceable view-exists v0.1.0
  STUB_GH_VIEW=0 release_project announce source/a/v0.1.0
  expect_ok || return 1
  expect_calls 'gh release view source/a/v0.1.0'
}
register "release-project: announce skips create when the Release exists" announce_view_exists

announce_proxy_fails() {
  announceable proxy-fails v0.1.0
  STUB_GO_LIST=1 release_project announce source/a/v0.1.0
  expect_fail 'go.vipengele.org/a@v0.1.0 is not resolvable through the module proxy' || return 1
  expect_calls 'gh release view source/a/v0.1.0
go list -m go.vipengele.org/a@v0.1.0
go list -m go.vipengele.org/a@v0.1.0
go list -m go.vipengele.org/a@v0.1.0'
}
register "release-project: announce fails after the proxy attempts, creating nothing" announce_proxy_fails

announce_proxy_attempt_has_deadline() {
  announceable proxy-stalls v0.1.0
  STUB_GO_LIST_SLEEP=30 RELEASE_PROXY_TIMEOUT=0.2 release_project announce source/a/v0.1.0
  expect_fail 'go.vipengele.org/a@v0.1.0 is not resolvable through the module proxy' || return 1
  expect_calls 'gh release view source/a/v0.1.0
go list -m go.vipengele.org/a@v0.1.0
go list -m go.vipengele.org/a@v0.1.0
go list -m go.vipengele.org/a@v0.1.0'
}
register "release-project: announce counts a stalled proxy attempt as failed and retries" announce_proxy_attempt_has_deadline

announce_existing_release_during_proxy_outage() {
  announceable outage v0.1.0
  STUB_GO_LIST=1 STUB_GH_VIEW=0 release_project announce source/a/v0.1.0
  expect_ok || return 1
  expect_calls 'gh release view source/a/v0.1.0'
}
register "release-project: announce succeeds on an existing Release while the proxy fails every attempt" announce_existing_release_during_proxy_outage

# The tag is moved from the commit verify validated to another one, on origin
# and in the checkout, before announce runs. RELEASE_VERIFIED_SHA carries the
# validated commit into announce, which refuses a tag that no longer names it.
announce_refuses_retargeted_tag() {
  local verified
  announceable retargeted v0.1.0
  verified="$(fixture_git rev-parse HEAD)"
  printf 'Notes no verify checked.\n' > "$FIXTURE/docs/release-notes/a/v0.1.0.md"
  fixture_commit "retargeted"
  fixture_git tag -f -a -m source/a/v0.1.0 source/a/v0.1.0 > /dev/null
  fixture_git push -q -f origin refs/tags/source/a/v0.1.0
  RELEASE_VERIFIED_SHA="$verified" release_project announce source/a/v0.1.0
  ! grep -q '^gh release create' "$STUB_LOG" \
    || fail "a Release was created from the retargeted tag:" "$(cat "$STUB_LOG")" "notes:" "$(cat "$STUB_LOG.notes")" \
    || return 1
  expect_fail "source/a/v0.1.0 .*not.* $verified"
}
register "release-project: announce refuses a tag that no longer points at the verified commit" announce_refuses_retargeted_tag

announce_refuses_tag_moved_on_origin() {
  local verified
  announceable origin-moved v0.1.0
  verified="$(fixture_git rev-parse HEAD)"
  fixture_commit "moved on origin"
  fixture_git tag -f -a -m source/a/v0.1.0 source/a/v0.1.0 > /dev/null
  fixture_git push -q -f origin refs/tags/source/a/v0.1.0
  fixture_git tag -f source/a/v0.1.0 "$verified" > /dev/null
  RELEASE_VERIFIED_SHA="$verified" release_project announce source/a/v0.1.0
  ! grep -q '^gh release create' "$STUB_LOG" \
    || fail "a Release was created from the tag moved on origin:" "$(cat "$STUB_LOG")" \
    || return 1
  expect_fail "source/a/v0.1.0 .*on origin, not .* $verified"
}
register "release-project: announce refuses a tag moved on origin while the local tag is the verified commit" announce_refuses_tag_moved_on_origin

announce_verified_tag() {
  announceable verified v0.1.0
  RELEASE_VERIFIED_SHA="$(fixture_git rev-parse HEAD)" release_project announce source/a/v0.1.0
  expect_ok || return 1
  grep -q '^gh release create source/a/v0.1.0' "$STUB_LOG" \
    || fail "no Release was created:" "$(cat "$STUB_LOG")"
}
register "release-project: announce publishes a tag that points at the verified commit" announce_verified_tag

# A Release that exists does not hide a moved tag: announce checks the tag
# before it asks whether the Release exists.
announce_existing_release_refuses_retargeted_tag() {
  local verified
  announceable existing-retargeted v0.1.0
  verified="$(fixture_git rev-parse HEAD)"
  fixture_commit "retargeted"
  fixture_git tag -f -a -m source/a/v0.1.0 source/a/v0.1.0 > /dev/null
  STUB_GH_VIEW=0 RELEASE_VERIFIED_SHA="$verified" release_project announce source/a/v0.1.0
  expect_fail "source/a/v0.1.0 .*not.* $verified" || return 1
  expect_calls ''
}
register "release-project: announce refuses a moved tag even when its Release exists" announce_existing_release_refuses_retargeted_tag

announce_empty_verified_sha() {
  announceable empty-verified v0.1.0
  RELEASE_VERIFIED_SHA="" release_project announce source/a/v0.1.0
  expect_fail 'RELEASE_VERIFIED_SHA is set but empty' || return 1
  expect_calls ''
}
register "release-project: announce fails when RELEASE_VERIFIED_SHA is set but empty" announce_empty_verified_sha

finish_check_passes() {
  releasable finish-check-passes
  fixture_tag source/cli/core/v0.1.0
  fixture_push refs/tags/source/cli/core/v0.1.0
  fixture_git tag -d source/cli/core/v0.1.0 > /dev/null
  fixture_worker cli/core
  release_project finish-check source/cli/core/v0.1.0
  expect_ok
}
register "release-project: finish-check passes an existing tag" finish_check_passes

finish_check_local_only() {
  releasable finish-check-local-only
  fixture_tag source/cli/core/v0.1.0
  fixture_worker cli/core
  release_project finish-check source/cli/core/v0.1.0
  expect_fail 'source/cli/core/v0.1.0 does not exist on origin'
}
register "release-project: finish-check fails a tag missing on origin" finish_check_local_only

finish_check_tag_moved() {
  releasable finish-check-tag-moved
  fixture_tag source/cli/core/v0.1.0
  fixture_push refs/tags/source/cli/core/v0.1.0
  fixture_commit "after the tag"
  fixture_push
  fixture_git tag -f -a -m moved source/cli/core/v0.1.0 > /dev/null
  fixture_worker cli/core
  release_project finish-check source/cli/core/v0.1.0
  expect_fail 'points at .*, not at '
}
register "release-project: finish-check fails a tag on origin at another commit than the local tag" finish_check_tag_moved

test_passes() {
  fixture_repo test-passes
  fixture_project a
  fixture_go_source a
  printf 'package fixture\n\n// Windows reports whether the build is for Windows.\nfunc Windows() bool { return true }\n' \
    > "$FIXTURE/source/a/os_windows.go"
  fixture_commit
  release_project test a
  expect_ok || return 1
  grep -qx '==> GOOS=windows go vet ./...' <<< "$out" || fail "no Windows vet: $out" || return 1
  grep -qx '==> go test -race -shuffle=on ./...' <<< "$out" || fail "no test run: $out"
}
register "release-project: test passes a tidy module, vetting it for Windows" test_passes

test_untidy() {
  fixture_repo test-untidy
  fixture_project a
  fixture_go_source a
  # go mod tidy rewrites go.mod in its canonical layout, with a blank line
  # between the module and go lines, so this go.mod is not tidy.
  sed -i "/^$/d" "$FIXTURE/source/a/go.mod"
  fixture_commit
  release_project test a
  expect_fail 'go mod tidy changes go.mod or go.sum of a' || return 1
  ! grep -q 'GOOS=windows' <<< "$out" || fail "Windows vet ran without a Windows file"
}
register "release-project: test fails a module go mod tidy changes" test_untidy

test_build_fails() {
  fixture_repo test-build-fails
  fixture_project a
  fixture_go_source a
  printf 'package fixture\n\nfunc Broken() int { return "not an int" }\n' \
    > "$FIXTURE/source/a/broken.go"
  fixture_commit
  release_project test a
  ((status != 0)) || fail "release-project.sh succeeded, printing $out" || return 1
  grep -q 'not an int' <<< "$out$err" || fail "no compile error in the output: $out $err"
}
register "release-project: test fails a module that does not build" test_build_fails

test_suite_fails() {
  fixture_repo test-suite-fails
  fixture_project a
  fixture_go_source a
  printf 'package fixture\n\nimport "testing"\n\nfunc TestFails(t *testing.T) {\n\tt.Fatal("fails")\n}\n' \
    > "$FIXTURE/source/a/failing_test.go"
  fixture_commit
  release_project test a
  ((status != 0)) || fail "release-project.sh succeeded, printing $out" || return 1
  grep -q 'FAIL' <<< "$out" || fail "no failing test in the output: $out"
}
register "release-project: test fails a module whose suite fails" test_suite_fails

# --- release commit -----------------------------------------------------------

# chain_released <name>: a fixture with origin where sibling a and dependent b
# are released by one merge to main. b replaces a by its directory and
# requires a v0.2.0, a's pending version; the notes of a v0.2.0 and of
# b v0.1.0 are on main, and the earlier tier has pushed source/a/v0.2.0 on
# main's head. Sets $main to main's head. With `proxy`, a file:// GOPROXY
# serves a v0.2.0.
chain_released() {
  fixture_repo "$1"
  fixture_origin
  mkdir -p "$FIXTURE/source/a"
  printf 'module go.vipengele.org/a\n\ngo 1.25.0\n' > "$FIXTURE/source/a/go.mod"
  fixture_go_source a
  fixture_go_dependent b a v0.2.0
  fixture_notes a v0.2.0
  fixture_notes b v0.1.0
  fixture_commit "a and b"
  fixture_tag source/a/v0.2.0
  fixture_push refs/tags/source/a/v0.2.0
  main="$(fixture_git rev-parse HEAD)"
  [[ "${2:-}" != proxy ]] || fixture_proxy a v0.2.0
}

# output_value <key>: the value of the key=value line of $out.
output_value() {
  sed -n "s/^$1=//p" <<< "$out"
}

release_commit_chain() {
  chain_released release-commit-chain proxy
  fixture_worker b
  local bare="$FIXTURE.origin.git" tag=source/b/v0.1.0 branches commit dir="$FIXTURE.release-commit"
  local gomod changed
  branches="$(git -C "$bare" for-each-ref refs/heads)"

  # verify: the release commit, validated and tested in its checkout.
  release_project prepare b v0.1.0 "$main" "$dir"
  expect_ok || return 1
  commit="$(output_value commit)"
  [[ "$(output_value artifact)" == release-commit-b-v0.1.0 ]] || fail "artifact name: $out" || return 1
  [[ -n "$commit" && "$commit" != "$main" ]] || fail "no release commit: $out" || return 1
  [[ "$(fixture_git rev-parse HEAD)" == "$commit" ]] || fail "the checkout is not at $commit" || return 1
  [[ -f "$dir/go.mod" && -f "$dir/go.sum" ]] || fail "go.mod and go.sum are not in $dir" || return 1
  release_project validate b v0.1.0 "$commit"
  expect_ok || return 1
  release_project test b
  expect_ok || return 1

  # tag: a fresh checkout of origin, a second later, rebuilds the same commit.
  sleep 1
  local verify_fixture="$FIXTURE"
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git clone -q "$bare" "$WORK/release-commit-chain-tag"
  FIXTURE="$WORK/release-commit-chain-tag"
  release_project tag b v0.1.0 "$main" https://github.com/vipengele/go/actions/runs/42 "$dir" "$commit"
  expect_ok || return 1
  FIXTURE="$verify_fixture"

  [[ "$(git -C "$bare" cat-file -t "refs/tags/$tag")" == tag ]] || fail "$tag on origin is not an annotated tag" || return 1
  [[ "$(git -C "$bare" rev-parse "refs/tags/$tag^{commit}")" == "$commit" ]] || fail "$tag on origin is not at $commit" || return 1
  [[ "$(git -C "$bare" rev-parse "$commit^@")" == "$main" ]] || fail "$commit's parents are not $main alone" || return 1
  [[ "$(git -C "$bare" log -1 --format='%s|%an|%cn' "$commit")" == 'chore(release): b v0.1.0|github-actions[bot]|github-actions[bot]' ]] \
    || fail "subject or identity:" "$(git -C "$bare" log -1 --format='%s|%an|%cn' "$commit")" || return 1
  gomod="$(git -C "$bare" show "$commit:source/b/go.mod")"
  ! grep -q replace <<< "$gomod" || fail "the release commit's go.mod replaces:" "$gomod" || return 1
  grep -qE '^require go\.vipengele\.org/a v0\.2\.0$' <<< "$gomod" || fail "a is not required at v0.2.0:" "$gomod" || return 1
  changed="$(git -C "$bare" diff-tree -r --no-renames --name-only "$main" "$commit")"
  [[ "$changed" == $'source/b/go.mod\nsource/b/go.sum' ]] || fail "the release commit changes:" "$changed" || return 1
  [[ "$(git -C "$bare" for-each-ref refs/heads)" == "$branches" ]] || fail "a branch on origin moved" || return 1
  [[ -z "$(git -C "$bare" branch --contains "$commit")" ]] || fail "$commit is on a branch of origin" || return 1

  # finish: the tag on a release commit checks out and announces.
  fixture_git checkout -q main
  release_project finish-check "$tag"
  expect_ok || return 1
  release_project announce "$tag"
  expect_ok || return 1
  grep -qx 'go list -m go.vipengele.org/b@v0.1.0' "$STUB_LOG" || fail "the proxy is not asked for b:" "$(cat "$STUB_LOG")"
}
register "release-commit: a dependent replacing its sibling is tagged on a release commit, and no branch moves" release_commit_chain

release_commit_mismatch() {
  chain_released release-commit-mismatch proxy
  local dir="$FIXTURE.release-commit" commit
  release_project prepare b v0.1.0 "$main" "$dir"
  expect_ok || return 1
  commit="$(output_value commit)"
  printf '\n// changed after verify\n' >> "$dir/go.mod"
  release_project tag b v0.1.0 "$main" https://github.com/vipengele/go/actions/runs/42 "$dir" "$commit"
  expect_fail "not $commit, the commit that was validated" || return 1
  [[ -z "$(git -C "$FIXTURE.origin.git" tag -l source/b/v0.1.0)" ]] || fail "source/b/v0.1.0 was pushed"
}
register "release-commit: tag fails when the go.mod handed to it is not the one validated" release_commit_mismatch

release_commit_sibling_unreleased() {
  chain_released release-commit-sibling-unreleased
  release_project prepare b v0.1.0 "$main" "$FIXTURE.release-commit"
  expect_fail 'go mod tidy of b without its sibling replaces failed'
}
register "release-commit: prepare fails when the sibling does not resolve at the version required" release_commit_sibling_unreleased

release_commit_requires_unreadable() {
  chain_released release-commit-requires-unreadable proxy
  local real shim="$FIXTURE.jqfail" path_before="$PATH"
  real="$(command -v jq)"
  mkdir -p "$shim"
  # Fails only the sibling-requires extraction, whose filter selects on .Path.
  printf '#!/usr/bin/env bash\nfor a in "$@"; do\n  [[ "$a" != *"select(.Path"* ]] || exit 5\ndone\nexec %q "$@"\n' "$real" > "$shim/jq"
  chmod +x "$shim/jq"
  PATH="$shim:$PATH"
  release_project prepare b v0.1.0 "$main" "$FIXTURE.release-commit"
  PATH="$path_before"
  expect_fail 'cannot read the sibling requires of source/b/go\.mod' || return 1
  [[ ! -e "$FIXTURE.release-commit/go.mod" ]] || fail "go.mod was written although the requires could not be read"
}
register "release-commit: prepare fails when the sibling requires cannot be read" release_commit_requires_unreadable

release_commit_none() {
  releasable release-commit-none
  local sha
  sha="$(fixture_git rev-parse HEAD)"
  release_project prepare cli/core v0.1.0 "$sha" "$FIXTURE.release-commit"
  expect_ok || return 1
  [[ "$out" == "commit=$sha"$'\n'"artifact=release-commit-cli_core-v0.1.0" ]] || fail "want commit=$sha and the artifact name, got: $out" || return 1
  [[ ! -e "$FIXTURE.release-commit" ]] || fail "go.mod and go.sum were written for a project replacing nothing"
}
register "release-commit: prepare releases the commit itself when no sibling is replaced" release_commit_none

# sibling_a_extra: on main, sibling a gains the package go.vipengele.org/a/extra,
# committed and pushed with the tag source/a/v0.3.0, which the file:// GOPROXY
# serves alongside a v0.2.0. Sets $main to main's head.
sibling_a_extra() {
  mkdir -p "$FIXTURE/source/a/extra"
  printf 'package extra\n\n// Triple returns three times n.\nfunc Triple(n int) int { return 3 * n }\n' \
    > "$FIXTURE/source/a/extra/extra.go"
  fixture_notes a v0.3.0
  fixture_commit "a/extra"
  fixture_tag source/a/v0.3.0
  fixture_push refs/tags/source/a/v0.3.0
  main="$(fixture_git rev-parse HEAD)"
  fixture_proxy a v0.3.0
}

release_commit_sibling_package_newer() {
  chain_released release-commit-sibling-package-newer proxy
  sibling_a_extra
  printf 'package dependent\n\nimport "go.vipengele.org/a/extra"\n\n// Sextuple returns six times n.\nfunc Sextuple(n int) int { return extra.Triple(2 * n) }\n' \
    > "$FIXTURE/source/b/sextuple.go"
  fixture_commit "b uses a/extra"
  main="$(fixture_git rev-parse HEAD)"
  release_project prepare b v0.1.0 "$main" "$FIXTURE.release-commit"
  expect_fail 'requires go\.vipengele\.org/a at v0\.3\.0, but source/b/go\.mod requires it at v0\.2\.0; source/b/go\.mod must require go\.vipengele\.org/a at v0\.3\.0, the version tidy needs' || return 1
  [[ ! -e "$FIXTURE.release-commit/go.mod" ]] || fail "go.mod was written for a release commit that was refused" || return 1
  [[ "$(fixture_git rev-parse HEAD)" == "$main" ]] || fail "the checkout moved off $main"
}
register "release-commit: prepare fails when the dependent needs a sibling package newer than the version its go.mod requires" release_commit_sibling_package_newer

release_commit_rebuild_after_newer_sibling() {
  chain_released release-commit-rebuild-after-newer-sibling proxy
  fixture_worker b
  local tag=source/b/v0.1.0 commit
  release_project prepare b v0.1.0 "$main" "$FIXTURE.release-commit"
  expect_ok || return 1
  commit="$(output_value commit)"
  fixture_git tag -a -m "$tag" "$tag" "$commit"
  fixture_git push -q origin "refs/tags/$tag"
  fixture_git tag -d "$tag" > /dev/null
  fixture_git checkout -q -f main

  sibling_a_extra
  release_project finish-check "$tag"
  expect_ok || return 1
  grep -q "$tag at $commit is valid" <<< "$out" || fail "no success line: $out"
}
register "release-commit: finish-check rebuilds a tagged release commit identically after a newer sibling tag" release_commit_rebuild_after_newer_sibling

# chain_two_siblings <name>: chain_released, then sibling c and b's second
# replace of it, by directory, at c's pending version v0.3.0, which is tagged
# and pushed on main's new head. A file:// GOPROXY serves a v0.2.0 and c
# v0.3.0. Sets $main to main's head.
chain_two_siblings() {
  chain_released "$1"
  mkdir -p "$FIXTURE/source/c"
  printf 'module go.vipengele.org/c\n\ngo 1.25.0\n' > "$FIXTURE/source/c/go.mod"
  fixture_go_source c
  (
    cd "$FIXTURE/source/b"
    go mod edit -require=go.vipengele.org/c@v0.3.0 -replace=go.vipengele.org/c=../c
  )
  printf 'package dependent\n\nimport other "go.vipengele.org/c"\n\n// Octuple returns eight times n.\nfunc Octuple(n int) int { return other.Double(Quadruple(n)) }\n' \
    > "$FIXTURE/source/b/octuple.go"
  fixture_notes c v0.3.0
  fixture_commit "c and b's second sibling"
  fixture_tag source/c/v0.3.0
  fixture_push refs/tags/source/c/v0.3.0
  main="$(fixture_git rev-parse HEAD)"
  fixture_proxy a v0.2.0
  fixture_proxy c v0.3.0
}

release_commit_two_siblings() {
  chain_two_siblings release-commit-two-siblings
  local bare="$FIXTURE.origin.git" tag=source/b/v0.1.0 commit dir="$FIXTURE.release-commit" gomod changed
  release_project prepare b v0.1.0 "$main" "$dir"
  expect_ok || return 1
  commit="$(output_value commit)"
  [[ -n "$commit" && "$commit" != "$main" ]] || fail "no release commit: $out" || return 1
  [[ "$(fixture_git rev-parse HEAD)" == "$commit" ]] || fail "the checkout is not at $commit" || return 1
  gomod="$(fixture_git show "$commit:source/b/go.mod")"
  ! grep -q replace <<< "$gomod" || fail "the release commit's go.mod replaces:" "$gomod" || return 1
  grep -qE '^(require )?[[:space:]]*go\.vipengele\.org/a v0\.2\.0$' <<< "$gomod" || fail "a is not required at v0.2.0:" "$gomod" || return 1
  grep -qE '^(require )?[[:space:]]*go\.vipengele\.org/c v0\.3\.0$' <<< "$gomod" || fail "c is not required at v0.3.0:" "$gomod" || return 1
  changed="$(fixture_git diff-tree -r --no-renames --name-only "$main" "$commit")"
  [[ "$changed" == $'source/b/go.mod\nsource/b/go.sum' ]] || fail "the release commit changes:" "$changed" || return 1

  sleep 1
  local prepared_fixture="$FIXTURE"
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git clone -q "$bare" "$WORK/release-commit-two-siblings-tag"
  FIXTURE="$WORK/release-commit-two-siblings-tag"
  release_project tag b v0.1.0 "$main" https://github.com/vipengele/go/actions/runs/42 "$dir" "$commit"
  expect_ok || return 1
  FIXTURE="$prepared_fixture"
  [[ "$(git -C "$bare" rev-parse "refs/tags/$tag^{commit}")" == "$commit" ]] || fail "$tag on origin is not at $commit" || return 1
}
register "release-commit: a dependent replacing two siblings is tagged on a release commit requiring both at their tags" release_commit_two_siblings

release_commit_prepare_wrong_head() {
  chain_released release-commit-prepare-wrong-head proxy
  local head
  head="$(fixture_git rev-parse HEAD)"
  fixture_commit "after main"
  release_project prepare b v0.1.0 "$head" "$FIXTURE.release-commit"
  expect_fail "is at $(fixture_git rev-parse HEAD), not at $head"
}
register "release-commit: prepare fails when the checkout is not at the commit given" release_commit_prepare_wrong_head

release_commit_prepare_dirty() {
  local file
  for file in go.mod go.sum; do
    chain_released "release-commit-prepare-dirty-$file" proxy
    printf '\n// edited in the checkout\n' >> "$FIXTURE/source/b/$file"
    release_project prepare b v0.1.0 "$main" "$FIXTURE.release-commit"
    expect_fail "source/b/go\.mod or go\.sum differs from $main in the checkout" || return 1
  done
}
register "release-commit: prepare fails when the project's go.mod or go.sum is modified in the checkout" release_commit_prepare_dirty

# release_candidate <name> <file...>: on releasable's main head, a commit not
# on main that changes cli/core's go.sum and each given file. Sets $candidate.
release_candidate() {
  releasable "$1"
  shift
  local file
  fixture_git checkout -q --detach
  printf 'go.vipengele.org/commons v0.1.0/go.mod h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n' > "$FIXTURE/source/cli/core/go.sum"
  for file in "$@"; do
    mkdir -p "$(dirname "$FIXTURE/$file")"
    printf 'changed\n' >> "$FIXTURE/$file"
  done
  fixture_commit "chore(release): cli/core v0.1.0"
  candidate="$(fixture_git rev-parse HEAD)"
}

# cli/core's go.mod on main replaces no sibling, so prepare releases main's
# head itself and no child of it is a release commit, whatever it changes.
release_commit_no_replace_child() {
  release_candidate release-commit-no-replace-child
  fixture_worker cli/core
  release_project validate cli/core v0.1.0 "$candidate"
  expect_fail "$candidate is not the release commit prepare builds on its parent .*replaces no sibling" || return 1
  ! grep -q 'is valid' <<< "$out" || fail "validate passed the child: $out"
}
register "release-commit: validate fails a child of main changing only the project's go.sum when main's go.mod replaces no sibling" release_commit_no_replace_child

release_commit_other_file() {
  local file
  for file in README.md source/commons/go.sum source/cli/core/core.go; do
    release_candidate "release-commit-other-file-${file//\//-}" "$file"
    release_project validate cli/core v0.1.0 "$candidate"
    expect_fail "is not on origin/main, nor a release commit of cli/core: against its parent .* it changes ${file//./\\.}; a release commit changes only" || return 1
  done
}
register "release-commit: validate fails a commit off main that changes any other file" release_commit_other_file

release_commit_parent_off_main() {
  releasable release-commit-parent-off-main
  fixture_git checkout -q -b feature
  fixture_commit "off main"
  fixture_push feature
  printf 'go.vipengele.org/commons v0.1.0/go.mod h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n' > "$FIXTURE/source/cli/core/go.sum"
  fixture_commit "chore(release): cli/core v0.1.0"
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'is not on origin/main, nor a release commit whose single parent is'
}
register "release-commit: validate fails a go.mod-only commit whose parent is not on main" release_commit_parent_off_main

release_commit_merge() {
  releasable release-commit-merge
  local main_head one
  main_head="$(fixture_git rev-parse HEAD)"
  fixture_git checkout -q --detach
  printf 'x\n' > "$FIXTURE/source/cli/core/go.sum"
  fixture_commit "one"
  one="$(fixture_git rev-parse HEAD)"
  fixture_git checkout -q --detach "$main_head"
  printf 'y\n' > "$FIXTURE/README.md"
  fixture_commit "two"
  fixture_git merge -q --no-edit -m merge "$one" > /dev/null
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'nor a release commit whose single parent is'
}
register "release-commit: validate fails a merge commit off main" release_commit_merge

release_commit_empty() {
  releasable release-commit-empty
  fixture_git checkout -q --detach
  fixture_commit "empty"
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail 'changes nothing against its parent'
}
register "release-commit: validate fails a commit off main that changes nothing" release_commit_empty

# A release commit is a function of its parent: prepare's go.mod and go.sum,
# under the bot identity, the subject and the parent's commit time. Every one
# of those markers can be written by hand, so only a commit identical to the
# one prepare builds on the parent is a release commit. Here the parent is
# main, whose b requires a v0.2.0, and the tagged child requires a v0.1.0,
# also tagged on origin, while carrying every marker prepare writes.
release_commit_forged_finish() {
  chain_released release-commit-forged-finish proxy
  fixture_worker b
  local tag=source/b/v0.1.0 prepared forged tree date
  local bot='github-actions[bot]' bot_email='41898282+github-actions[bot]@users.noreply.github.com'
  fixture_tag source/a/v0.1.0
  fixture_push refs/tags/source/a/v0.1.0

  release_project prepare b v0.1.0 "$main" "$FIXTURE.release-commit"
  expect_ok || return 1
  prepared="$(output_value commit)"
  fixture_git checkout -q -f --detach "$main"

  (
    cd "$FIXTURE/source/b"
    go mod edit -dropreplace=go.vipengele.org/a -require=go.vipengele.org/a@v0.1.0
  )
  fixture_git add source/b/go.mod
  tree="$(fixture_git write-tree)"
  date="$(fixture_git show -s --format=%ct "$main") +0000"
  forged="$(GIT_COMMITTER_NAME="$bot" GIT_COMMITTER_EMAIL="$bot_email" \
    GIT_AUTHOR_NAME="$bot" GIT_AUTHOR_EMAIL="$bot_email" \
    GIT_AUTHOR_DATE="$date" GIT_COMMITTER_DATE="$date" \
    fixture_git commit-tree -p "$main" -m "chore(release): b v0.1.0" "$tree")"
  fixture_git checkout -q -f main
  [[ "$forged" != "$prepared" ]] || fail "the forged commit is the one prepare builds" || return 1

  fixture_git tag -a -m "$tag" "$tag" "$forged"
  fixture_git push -q origin "refs/tags/$tag"
  fixture_git tag -d "$tag" > /dev/null
  release_project finish-check "$tag"
  expect_fail "$forged" || return 1
  ! grep -q 'is valid' <<< "$out" || fail "finish-check passed the forged commit: $out"
}
register "release-commit: finish-check fails a tag on a child of main that is not the release commit prepare builds" release_commit_forged_finish

# clone_without_tags <name>: a clone of $FIXTURE's origin that fetched no tag,
# as $FIXTURE. --no-local copies only what the transport sends, so a commit
# reachable only from a tag is not in it.
clone_without_tags() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git clone -q --no-local --no-tags "$FIXTURE.origin.git" "$WORK/$1"
  FIXTURE="$WORK/$1"
}

# A sibling tag counts only on a commit main holds or rebuilds: here
# source/commons/v0.2.0 is on a child of main that changes commons' source,
# which no review saw, and cli/core on main requires it.
release_commit_sibling_tag_off_main() {
  releasable release-commit-sibling-tag-off-main
  fixture_notes commons v0.2.0
  fixture_commit "commons v0.2.0 notes"
  local off
  fixture_git checkout -q --detach
  printf 'package commons\n' > "$FIXTURE/source/commons/unreviewed.go"
  fixture_commit "unreviewed commons"
  off="$(fixture_git rev-parse HEAD)"
  fixture_tag source/commons/v0.2.0
  fixture_git push -q origin refs/tags/source/commons/v0.2.0
  fixture_git checkout -q main
  sed -i 's/commons v0.1.0/commons v0.2.0/' "$FIXTURE/source/cli/core/go.mod"
  fixture_commit "require commons v0.2.0"
  fixture_push
  clone_without_tags release-commit-sibling-tag-off-main-clone
  fixture_worker cli/core
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail "go\.vipengele\.org/commons v0\.2\.0 is the tag source/commons/v0\.2\.0 on origin at $off, which is not a release of commons: .*it changes source/commons/unreviewed\.go" || return 1
  ! grep -q 'is valid' <<< "$out" || fail "validate passed: $out"
}
register "release-commit: validate fails a dependent requiring a sibling tag on a commit off main that is not a release commit" release_commit_sibling_tag_off_main

# A sibling tag on a commit main holds still needs the sibling's notes for that
# version there: source/commons/v0.2.0 is on main's head, which carries no
# notes of commons v0.2.0, so that version never went through release approval.
release_commit_sibling_tag_without_notes() {
  releasable release-commit-sibling-tag-without-notes
  local tagged
  printf 'package commons\n' > "$FIXTURE/source/commons/extra.go"
  fixture_commit "commons without notes"
  tagged="$(fixture_git rev-parse HEAD)"
  fixture_tag source/commons/v0.2.0
  fixture_git push -q origin refs/tags/source/commons/v0.2.0
  sed -i 's/commons v0.1.0/commons v0.2.0/' "$FIXTURE/source/cli/core/go.mod"
  fixture_commit "require commons v0.2.0"
  fixture_push
  clone_without_tags release-commit-sibling-tag-without-notes-clone
  fixture_worker cli/core
  release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail "go\.vipengele\.org/commons v0\.2\.0 is the tag source/commons/v0\.2\.0 on origin at $tagged, which is not a release of commons: .*docs/release-notes/commons/v0\.2\.0\.md is missing at the commit, so commons v0\.2\.0 was never released through its notes" || return 1
  ! grep -q 'is valid' <<< "$out" || fail "validate passed: $out"
}
register "release-commit: validate fails a dependent requiring a sibling tag on a commit without the sibling's notes for that version" release_commit_sibling_tag_without_notes

# A file name is text the repository controls: here the commit off main that
# source/commons/v0.2.0 points at adds a file whose name breaks the line and
# continues as a workflow command. In GitHub Actions the name reaches the
# runner inside one error annotation, never as a line of its own.
release_commit_sibling_tag_file_name_no_command() {
  releasable release-commit-sibling-tag-file-name
  fixture_notes commons v0.2.0
  fixture_commit "commons v0.2.0 notes"
  local off name shown line
  name=$'source/commons/x\n::warning::x'
  fixture_git checkout -q --detach
  printf 'package commons\n' > "$FIXTURE/$name"
  fixture_commit "unreviewed commons"
  off="$(fixture_git rev-parse HEAD)"
  fixture_tag source/commons/v0.2.0
  fixture_git push -q origin refs/tags/source/commons/v0.2.0
  fixture_git checkout -q main
  sed -i 's/commons v0.1.0/commons v0.2.0/' "$FIXTURE/source/cli/core/go.mod"
  fixture_commit "require commons v0.2.0"
  fixture_push
  clone_without_tags release-commit-sibling-tag-file-name-clone
  fixture_worker cli/core
  GITHUB_ACTIONS=true release_project validate cli/core v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_fail "^::error::source/cli/core/go\.mod: go\.vipengele\.org/commons v0\.2\.0 is the tag source/commons/v0\.2\.0 on origin at $off, which is not a release of commons" || return 1
  printf -v shown '%q' "$name"
  grep -qF "it changes $shown;" <<< "$err" || fail "the error does not name $shown: $err" || return 1
  while IFS= read -r line; do
    [[ "$line" != '::warning::'* ]] || fail "a stderr line is a workflow command: $line" || return 1
  done <<< "$err"
}
register "release-commit: a sibling release commit's file name reaches the runner as no workflow command" release_commit_sibling_tag_file_name_no_command

# source/b/v0.1.0 is on b's release commit, which is on no branch, and c on
# main requires it.
release_commit_sibling_tag_release_commit() {
  chain_released release-commit-sibling-tag-release-commit proxy
  local commit
  release_project prepare b v0.1.0 "$main" "$FIXTURE.release-commit"
  expect_ok || return 1
  commit="$(output_value commit)"
  fixture_git tag -a -m source/b/v0.1.0 source/b/v0.1.0 "$commit"
  fixture_git push -q origin refs/tags/source/b/v0.1.0
  fixture_git checkout -q -f main
  mkdir -p "$FIXTURE/source/c"
  printf 'module go.vipengele.org/c\n\ngo 1.25.0\n\nrequire go.vipengele.org/b v0.1.0\n' > "$FIXTURE/source/c/go.mod"
  fixture_notes c v0.1.0
  fixture_commit "c"
  fixture_push
  clone_without_tags release-commit-sibling-tag-release-commit-clone
  ! git -C "$FIXTURE" cat-file -e "$commit^{commit}" 2> /dev/null || fail "the clone holds $commit before validate" || return 1
  fixture_worker c
  release_project validate c v0.1.0 "$(fixture_git rev-parse HEAD)"
  expect_ok || return 1
  grep -q 'source/c/v0.1.0 at .* is valid' <<< "$out" || fail "no success line: $out"
}
register "release-commit: validate passes a dependent requiring a sibling tag on the sibling's release commit" release_commit_sibling_tag_release_commit

# resolve <mode> <project> <version> <sha> <tag>: run release-project.sh
# resolve with those inputs, from an empty directory that is no repository.
# Sets $out, $err and $status.
resolve() {
  local dir="$WORK/resolve"
  mkdir -p "$dir"
  status=0
  out="$(cd "$dir" && env -u RELEASE_ROOT INPUT_MODE="$1" INPUT_PROJECT="$2" \
    INPUT_VERSION="$3" INPUT_SHA="$4" INPUT_TAG="$5" \
    "$scripts/release-project.sh" resolve 2> "$dir/err")" || status=$?
  err="$(cat "$dir/err")"
}

# expect_resolved <lines>: resolve succeeded and printed exactly these lines.
expect_resolved() {
  ((status == 0)) || fail "release-project.sh exited $status: $err" || return 1
  [[ "$out" == "$1" ]] || fail "want:" "$1" "got:" "$out" || return 1
}

readonly resolve_sha=0123456789abcdef0123456789abcdef01234567

resolve_release() {
  resolve release a v1.2.3 "$resolve_sha" ""
  expect_resolved "mode=release
project=a
version=v1.2.3
tag=source/a/v1.2.3
sha=$resolve_sha
ref=$resolve_sha"
}
register "release-project: resolve names the commit of a release" resolve_release

resolve_nested() {
  resolve release cli/core v0.1.0 "$resolve_sha" ""
  expect_resolved "mode=release
project=cli/core
version=v0.1.0
tag=source/cli/core/v0.1.0
sha=$resolve_sha
ref=$resolve_sha"
}
register "release-project: resolve names a nested project" resolve_nested

resolve_dispatch() {
  resolve "" "" "" "" source/cli/core/v0.1.0
  expect_resolved "mode=finish
project=cli/core
version=v0.1.0
tag=source/cli/core/v0.1.0
sha=
ref=refs/tags/source/cli/core/v0.1.0"
}
register "release-project: resolve finishes the tag of a dispatch" resolve_dispatch

resolve_finish_call() {
  resolve finish a v1.0.0 "" ""
  expect_resolved "mode=finish
project=a
version=v1.0.0
tag=source/a/v1.0.0
sha=
ref=refs/tags/source/a/v1.0.0"
}
register "release-project: resolve finishes the tag a caller names" resolve_finish_call

resolve_not_a_tag() {
  resolve release a v1.2 "$resolve_sha" ""
  expect_fail 'source/a/v1\.2 is not source/<project>/vX\.Y\.Z' || return 1
  resolve release A v1.2.3 "$resolve_sha" ""
  expect_fail 'source/A/v1\.2\.3 is not source/<project>/vX\.Y\.Z' || return 1
  resolve release ../a v1.2.3 "$resolve_sha" ""
  expect_fail 'is not source/<project>/vX\.Y\.Z' || return 1
  [[ -z "$out" ]] || fail "printed $out"
}
register "release-project: resolve fails a project and version that form no tag" resolve_not_a_tag

resolve_split_tag() {
  # source/a/b/v1.0.0 is a release tag, but of project a/b, not of a.
  resolve release a b/v1.0.0 "$resolve_sha" ""
  expect_fail 'project a and version b/v1\.0\.0 do not form one release tag'
}
register "release-project: resolve fails a project and version that form another project's tag" resolve_split_tag

resolve_unknown_mode() {
  resolve publish a v1.2.3 "$resolve_sha" ""
  expect_fail 'mode is publish, expected release or finish'
}
register "release-project: resolve fails an unknown mode" resolve_unknown_mode

resolve_malformed_sha() {
  local sha
  for sha in 0123456 "${resolve_sha^^}" main ""; do
    resolve release a v1.2.3 "$sha" ""
    expect_fail "sha is '${sha}', expected a full commit id" || return 1
  done
}
register "release-project: resolve fails a sha that is not a full commit id" resolve_malformed_sha

resolve_hostile_tag() {
  local tag
  for tag in 'source/a/v1.0.0
ref=main' 'source/a/v1.0.0;id' 'source/$(id)/v1.0.0' ''; do
    resolve "" "" "" "" "$tag"
    expect_fail 'is not source/<project>/vX\.Y\.Z' || return 1
    [[ -z "$out" ]] || fail "printed $out" || return 1
  done
}
register "release-project: resolve fails a tag holding a newline or shell syntax" resolve_hostile_tag

# --- verify-sibling-deps -----------------------------------------------------

verify_script="$(cd "$scripts/../../actions/verify-sibling-deps" && pwd)/verify.sh"

# verify_deps: run the verify-sibling-deps check on $FIXTURE against its
# origin. Sets $out (stdout and stderr) and $status.
verify_deps() {
  status=0
  out="$(GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GITHUB_REPOSITORY= \
    "$verify_script" "$FIXTURE" "$FIXTURE.origin.git" 2>&1)" || status=$?
}

# expect_verified: the check passed.
expect_verified() {
  ((status == 0)) || fail "verify.sh exited $status: $out" || return 1
}

# expect_rejected <pattern>: the check failed, with an error matching the
# pattern.
expect_rejected() {
  ((status != 0)) || fail "verify.sh succeeded, printing $out" || return 1
  grep -E '^::error' <<< "$out" | grep -qE "$1" || fail "no error matches /$1/: $out" || return 1
}

# chain_fixture <name> <commons-version> <replace-target> [mode]: commons is
# tagged v0.1.0 on origin and has the notes of v0.2.0 untagged; cli/core
# requires commons at <commons-version> and, unless the target is empty,
# replaces it by <replace-target>. With mode `strict` cli/core also has
# untagged notes; otherwise its notes are tagged.
chain_fixture() {
  fixture_repo "$1"
  fixture_origin
  fixture_project commons
  fixture_notes commons v0.1.0
  fixture_commit "commons v0.1.0"
  fixture_tag source/commons/v0.1.0
  fixture_notes commons v0.2.0
  mkdir -p "$FIXTURE/source/cli/core"
  {
    printf 'module go.vipengele.org/cli/core\n\ngo 1.25.0\n\nrequire go.vipengele.org/commons %s\n' "$2"
    [[ -z "$3" ]] || printf '\nreplace go.vipengele.org/commons => %s\n' "$3"
  } > "$FIXTURE/source/cli/core/go.mod"
  fixture_notes cli/core v0.1.0
  fixture_commit "cli/core"
  if [[ "${4:-}" != strict ]]; then
    fixture_tag source/cli/core/v0.1.0
  fi
  fixture_push --tags
}

verify_strict_replace_pending() {
  chain_fixture verify-strict-replace-pending v0.2.0 ../../commons strict
  verify_deps
  expect_verified
  grep -q 'cli/core is in strict mode' <<< "$out" || fail "no strict-mode notice: $out"
}
register "verify-sibling-deps: strict mode accepts a directory replace at the sibling's pending version" verify_strict_replace_pending

verify_strict_replace_tagged() {
  chain_fixture verify-strict-replace-tagged v0.1.0 ../../commons strict
  verify_deps
  expect_verified
}
register "verify-sibling-deps: strict mode accepts a directory replace at the sibling's tagged version" verify_strict_replace_tagged

verify_strict_replace_unrelated() {
  chain_fixture verify-strict-replace-unrelated v0.3.0 ../../commons strict
  verify_deps
  expect_rejected 'go.vipengele.org/commons v0.3.0 is replaced by its project directory, but has no tag .* strict mode'
}
register "verify-sibling-deps: strict mode fails a directory replace at a version neither pending nor tagged" verify_strict_replace_unrelated

verify_strict_replace_notes_of_another() {
  # Notes make a version pending only for the project they belong to.
  chain_fixture verify-strict-replace-notes-of-another v0.3.0 ../../commons strict
  fixture_notes cli/core v0.3.0
  fixture_commit "notes of cli/core v0.3.0"
  fixture_push
  verify_deps
  expect_rejected 'go.vipengele.org/commons v0.3.0 is replaced by its project directory'
}
register "verify-sibling-deps: strict mode fails a replace at a version only another project has notes for" verify_strict_replace_notes_of_another

verify_strict_replace_other_directory() {
  chain_fixture verify-strict-replace-other-directory v0.2.0 ../../elsewhere strict
  verify_deps
  expect_rejected 'replace of go.vipengele.org/commons -> \.\./\.\./elsewhere resolves to source/elsewhere'
}
register "verify-sibling-deps: strict mode fails a replace by another directory" verify_strict_replace_other_directory

verify_strict_replace_versioned() {
  chain_fixture verify-strict-replace-versioned v0.2.0 '' strict
  printf '\nreplace go.vipengele.org/commons v0.2.0 => ../../commons\n' >> "$FIXTURE/source/cli/core/go.mod"
  fixture_commit "versioned replace"
  fixture_push
  verify_deps
  expect_rejected 'replace of go.vipengele.org/commons v0.2.0 -> \.\./\.\./commons names a version'
}
register "verify-sibling-deps: strict mode fails a replace naming a version" verify_strict_replace_versioned

verify_strict_no_replace_pending() {
  chain_fixture verify-strict-no-replace-pending v0.2.0 '' strict
  verify_deps
  expect_rejected 'go.vipengele.org/commons v0.2.0 has no tag source/commons/v0.2.0 .* strict mode'
}
register "verify-sibling-deps: strict mode fails a sibling at its pending version without a replace" verify_strict_no_replace_pending

verify_strict_no_replace_tagged() {
  chain_fixture verify-strict-no-replace-tagged v0.1.0 '' strict
  verify_deps
  expect_verified
}
register "verify-sibling-deps: strict mode accepts a tagged sibling without a replace" verify_strict_no_replace_tagged

verify_development_replace_any_version() {
  chain_fixture verify-development-replace v0.3.0 ../../commons
  verify_deps
  expect_verified
  ! grep -q 'cli/core is in strict mode' <<< "$out" || fail "reported strict mode: $out"
}
register "verify-sibling-deps: development mode accepts a directory replace at any version" verify_development_replace_any_version

verify_development_replace_other_directory() {
  chain_fixture verify-development-replace-other v0.1.0 ../../elsewhere
  verify_deps
  expect_rejected 'replace of go.vipengele.org/commons -> \.\./\.\./elsewhere resolves to source/elsewhere'
}
register "verify-sibling-deps: development mode fails a replace by another directory" verify_development_replace_other_directory

verify_development_untagged() {
  chain_fixture verify-development-untagged v0.2.0 ''
  verify_deps
  expect_rejected 'go.vipengele.org/commons v0.2.0 has no tag source/commons/v0.2.0 .* require a tagged release'
}
register "verify-sibling-deps: development mode fails an untagged sibling without a replace" verify_development_untagged

verify_pseudo_version() {
  for mode in development strict; do
    chain_fixture "verify-pseudo-version-$mode" v0.0.0-20261117000000-0123456789ab ../../commons "$mode"
    verify_deps
    expect_rejected 'go.vipengele.org/commons is required at the pseudo-version' || return 1
  done
}
register "verify-sibling-deps: a sibling at a pseudo-version fails in both modes, replaced or not" verify_pseudo_version

verify_non_sibling_replace() {
  chain_fixture verify-non-sibling-replace v0.1.0 '' strict
  printf '\nreplace example.com/other => ../other\n' >> "$FIXTURE/source/cli/core/go.mod"
  fixture_commit "replace a non-sibling"
  fixture_push
  verify_deps
  expect_rejected 'replace of example.com/other -> \.\./other: only a sibling may be replaced'
}
register "verify-sibling-deps: a replace of a non-sibling fails" verify_non_sibling_replace

verify_module_path() {
  chain_fixture verify-module-path v0.1.0 ''
  sed -i 's|^module go.vipengele.org/commons$|module go.vipengele.org/common|' "$FIXTURE/source/commons/go.mod"
  fixture_commit "module path off the vanity map"
  fixture_push
  verify_deps
  expect_rejected 'module path is go.vipengele.org/common, expected go.vipengele.org/commons'
}
register "verify-sibling-deps: a module path off the vanity map fails" verify_module_path

# major_fixture <name> <module> [version...]: commons declares the module
# go.vipengele.org/<module>, is tagged v1.0.0 on origin and has the notes of
# each given version untagged.
major_fixture() {
  local name="$1" module="$2" version
  shift 2
  fixture_repo "$name"
  fixture_origin
  mkdir -p "$FIXTURE/source/commons"
  printf 'module go.vipengele.org/%s\n\ngo 1.25.0\n' "$module" > "$FIXTURE/source/commons/go.mod"
  fixture_notes commons v1.0.0
  fixture_commit "commons v1.0.0"
  fixture_tag source/commons/v1.0.0
  for version in "$@"; do
    fixture_notes commons "$version"
  done
  fixture_commit "commons notes"
  fixture_push --tags
}

verify_major_suffix_with_notes() {
  major_fixture verify-major-suffix-with-notes commons/v2 v2.0.0
  verify_deps
  expect_verified
}
register "verify-sibling-deps: a module path ending in /vN passes when the highest release notes are at vN" verify_major_suffix_with_notes

verify_major_suffix_without_notes() {
  major_fixture verify-major-suffix-without-notes commons/v2
  verify_deps
  expect_rejected 'module path is go.vipengele.org/commons/v2, expected go.vipengele.org/commons;'
}
register "verify-sibling-deps: a module path ending in /vN fails when no release notes are at vN" verify_major_suffix_without_notes

verify_major_unsuffixed_with_notes() {
  major_fixture verify-major-unsuffixed-with-notes commons v2.0.0
  verify_deps
  expect_rejected 'module path is go.vipengele.org/commons, expected go.vipengele.org/commons/v2;'
}
register "verify-sibling-deps: a module path without /vN fails when the highest release notes are at v2 or above" verify_major_unsuffixed_with_notes

verify_major_draft_notes() {
  major_fixture verify-major-draft-notes commons v2.draft
  verify_deps
  expect_verified || return 1
  ! grep -q 'commons is in strict mode' <<< "$out" || fail "a draft put commons in strict mode: $out"
}
register "verify-sibling-deps: a notes file not named for a release version sets no major version and no strict mode" verify_major_draft_notes

verify_major_linked_notes() {
  major_fixture verify-major-linked-notes commons
  mkdir -p "$FIXTURE/notes"
  printf 'commons v2.0.0\n' > "$FIXTURE/notes/v2.0.0.md"
  ln -s ../../../notes/v2.0.0.md "$FIXTURE/docs/release-notes/commons/v2.0.0.md"
  fixture_commit "commons v2.0.0 notes, linked"
  fixture_push
  verify_deps
  expect_rejected 'module path is go.vipengele.org/commons, expected go.vipengele.org/commons/v2;'
}
register "verify-sibling-deps: release notes linked into the notes directory count as the release planner counts them" verify_major_linked_notes

verify_major_sibling() {
  major_fixture verify-major-sibling commons/v2 v2.0.0
  mkdir -p "$FIXTURE/source/cli/core"
  printf 'module go.vipengele.org/cli/core\n\ngo 1.25.0\n\nrequire go.vipengele.org/commons/v2 v2.0.0\n\nreplace go.vipengele.org/commons/v2 => ../../commons\n' \
    > "$FIXTURE/source/cli/core/go.mod"
  fixture_notes cli/core v0.1.0
  fixture_commit "cli/core"
  fixture_push
  verify_deps
  expect_verified || return 1
  grep -q 'cli/core is in strict mode' <<< "$out" || fail "no strict-mode notice: $out" || return 1

  fixture_tag source/commons/v2.0.0
  printf 'module go.vipengele.org/cli/core\n\ngo 1.25.0\n\nrequire go.vipengele.org/commons/v2 v2.0.0\n' \
    > "$FIXTURE/source/cli/core/go.mod"
  fixture_commit "cli/core requires commons/v2 v2.0.0"
  fixture_push --tags
  verify_deps
  expect_verified
}
register "verify-sibling-deps: a sibling's /vN module path is replaced by and tagged under its project directory" verify_major_sibling

verify_nested_module() {
  chain_fixture verify-nested-module v0.1.0 ''
  fixture_project commons/inner
  fixture_commit "nested module"
  fixture_push
  verify_deps
  expect_rejected 'source/commons/inner/go.mod is inside the project directory of source/commons/go.mod'
}
register "verify-sibling-deps: a project directory holding another go.mod fails" verify_nested_module

verify_remote_unlisted() {
  chain_fixture verify-remote-unlisted v0.1.0 ''
  rm -rf "$FIXTURE.origin.git"
  verify_deps
  expect_rejected 'git ls-remote --tags .* failed'
}
register "verify-sibling-deps: a remote whose tags cannot be listed fails" verify_remote_unlisted

# --- runner -------------------------------------------------------------------

selected=("$@")
((${#selected[@]})) || selected=("${cases[@]}")

failed=0
for name in "${selected[@]}"; do
  fn="${case_fn[$name]:-}"
  if [[ -z "$fn" ]]; then
    echo "FAIL $name (no such case)"
    failed=1
    continue
  fi
  # A case runs in a subshell with errexit in force, so a fixture step that
  # fails fails the case; a case tested by `if` would run with errexit off.
  set +e
  (
    set -e
    "$fn"
  )
  rc=$?
  set -e
  if ((rc == 0)); then
    echo "PASS $name"
  else
    echo "FAIL $name"
    failed=1
  fi
done
exit "$failed"
