#!/usr/bin/env bash
# release-project.sh — the steps of one project's release: validate it, test
# it, tag it, announce it, and check a tag whose announcement is unfinished.
#
# Usage:
#   release-project.sh resolve
#   release-project.sh validate <project> <version> <sha>
#   release-project.sh prepare <project> <version> <sha> <out-dir>
#   release-project.sh test <project>
#   release-project.sh tag <project> <version> <sha> <run-url> [<dir> <commit>]
#   release-project.sh announce <tag>
#   release-project.sh finish-check <tag>
#
# Every subcommand but resolve acts on the git repository at $RELEASE_ROOT, the
# current directory when unset. Its remote `origin` is the repository releases are
# pushed to: tags are listed there with `git ls-remote`, never read from the
# local refs, so a tag pushed by a concurrent run counts even when this
# checkout has not fetched it.
#
#   resolve       Reads release.yml's inputs from INPUT_MODE, INPUT_PROJECT,
#                 INPUT_VERSION, INPUT_SHA and INPUT_TAG, and prints the release
#                 they name as key=value lines for $GITHUB_OUTPUT: mode,
#                 project, version, tag, sha and ref. An empty INPUT_MODE is a
#                 dispatch and means mode finish of INPUT_TAG; mode release or
#                 finish takes the tag source/<INPUT_PROJECT>/<INPUT_VERSION>,
#                 which must hold exactly that project and version. Mode release
#                 requires INPUT_SHA to be a full commit id and checks out that
#                 commit; mode finish checks out refs/tags/<tag>. The inputs are
#                 untrusted text: each is matched before it is printed, so no
#                 line carries a newline, and none is ever evaluated. Reads no
#                 repository.
#   validate      Fails unless <sha> may be released as <project> <version>.
#                 Files are read from the commit object <sha>, not from the
#                 working tree, so the checkout's state does not matter. The
#                 checks: the tag source/<project>/<version> is well formed and
#                 carries no prerelease suffix; source/<project>/go.mod exists
#                 and is neither inside nor around another project; <sha> is
#                 on $RELEASE_MAIN_REF, or is, byte for byte, the release
#                 commit prepare builds on a single parent on it, which is
#                 rebuilt with go mod tidy through the module proxy, every
#                 sibling at the version the parent's go.mod requires; the notes
#                 docs/release-notes/<project>/<version>.md exist; the go.mod
#                 declares go.vipengele.org/<project>, with the suffix /vN
#                 when <version> is vN.x.y for N >= 2, replaces nothing, and
#                 requires every sibling at a version tagged on origin, never a
#                 pseudo-version, whose tag points at a commit on
#                 $RELEASE_MAIN_REF or at the release commit prepare builds
#                 for that sibling; the tag does not exist on origin; and the
#                 vanity host answers for the module.
#   prepare       Makes the commit to release from <sha>, checked out in the
#                 working tree, and prints it as commit=<id> for
#                 $GITHUB_OUTPUT, with artifact=<name>, a name for <out-dir>
#                 that is unique among the releases of one workflow run
#                 (`/` in the project becomes `_`, which no project
#                 identifier holds). A go.mod that replaces no sibling releases
#                 <sha> itself. A go.mod that replaces a sibling, which a
#                 dependent released in the same pull request as its sibling
#                 does (ADR-0006), is released from a release commit: every
#                 sibling replace is dropped, go mod tidy resolves each sibling
#                 at its tag through the module proxy, the resulting go.mod and
#                 go.sum are copied to <out-dir>, and the release commit is
#                 <sha> with those two files changed, subject
#                 `chore(release): <project> <version>`, authored and committed
#                 by github-actions[bot] at <sha>'s commit time. The working
#                 tree is left checked out at the commit printed. Fails when
#                 the checkout is not at <sha>, when tidy cannot resolve a
#                 sibling, which is unreleased at the version required, and
#                 when tidy requires a sibling at another version than the
#                 go.mod does, or one the go.mod does not require: the go.mod
#                 must require each sibling at the version tidy needs. Every
#                 sibling is therefore resolved at the version the go.mod pins,
#                 and every rebuild of the release commit is the same whatever
#                 newer sibling versions the module proxy holds.
#   test          Runs the project's checks in the working tree, as a consumer
#                 of the tag would build it: go.mod and go.sum are tidy, then
#                 go build, GOOS=windows go vet when the project holds a
#                 *_windows.go or *_windows_test.go file, go vet, and
#                 go test -race -shuffle=on.
#   tag           Creates the unsigned annotated tag on <sha> as
#                 github-actions[bot], with <run-url> in its message, and
#                 pushes that tag alone to origin. A rejected push fails. With
#                 <dir> and <commit>, the tag is on the release commit rebuilt
#                 from <sha> and the go.mod and go.sum in <dir>, as prepare
#                 builds it, and the rebuilt commit must be <commit>, the one
#                 that was validated and tested. The release commit reaches
#                 origin with the tag alone; no branch is pushed.
#   announce      Asks the module proxy for the tagged version of the module
#                 path the tag's go.mod declares, then creates the GitHub
#                 Release from the notes in the tag's commit. An existing
#                 Release counts as success. With RELEASE_VERIFIED_SHA set, the
#                 tag must point at that commit before anything is read or
#                 published, an existing Release included.
#   finish-check  Runs validate's checks at the commit of <tag>, requiring the
#                 tag on origin at that commit instead of its absence.
#
# Environment:
#   RELEASE_ROOT             the repository; default: the current directory
#   RELEASE_MAIN_REF         the ref a released commit must be on;
#                            default: origin/main
#   RELEASE_VANITY_BASE      the vanity host's base URL, served by
#                            vipengele/go-vanity; default: https://go.vipengele.org
#   RELEASE_VANITY_REPO      the repository the vanity host must name in its
#                            go-import answer; default: https://github.com/vipengele/go
#   RELEASE_WORKER_TIMEOUT   seconds to wait for the vanity host; default: 300
#   RELEASE_WORKER_INTERVAL  seconds between vanity host attempts; default: 15
#   RELEASE_PROXY_ATTEMPTS   module proxy attempts; default: 6
#   RELEASE_PROXY_INTERVAL   seconds between proxy attempts; default: 10
#   RELEASE_PROXY_TIMEOUT    seconds one proxy attempt may take before it counts
#                            as failed; default: 60
#   RELEASE_VERIFIED_SHA     announce: the commit verify validated and tested;
#                            announce fails unless the tag points at it. Unset,
#                            the tag is announced wherever it points; set but
#                            empty, announce fails. release.yml always sets it.
#
# GOWORK=off throughout: the root go.work is for local development and a
# release never reads it (ADR-0006).
set -euo pipefail

# shellcheck source=lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

export GOWORK=off

readonly bot_name='github-actions[bot]'
readonly bot_email='41898282+github-actions[bot]@users.noreply.github.com'

# resolve runs before any repository is checked out, so it needs no root.
root=""
if [[ "${1:-}" != resolve ]]; then
  root="$(cd "${RELEASE_ROOT:-.}" && pwd)"
fi
main_ref="${RELEASE_MAIN_REF:-origin/main}"
vanity_base="${RELEASE_VANITY_BASE:-https://go.vipengele.org}"
vanity_repo="${RELEASE_VANITY_REPO:-https://github.com/vipengele/go}"
worker_timeout="${RELEASE_WORKER_TIMEOUT:-300}"
worker_interval="${RELEASE_WORKER_INTERVAL:-15}"
proxy_attempts="${RELEASE_PROXY_ATTEMPTS:-6}"
proxy_interval="${RELEASE_PROXY_INTERVAL:-10}"
proxy_timeout="${RELEASE_PROXY_TIMEOUT:-60}"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

usage() {
  sed -n 's/^#   release-project.sh /usage: release-project.sh /p' "${BASH_SOURCE[0]}" >&2
  exit 2
}

# project_version <tag>: set $project and $version from a release tag, or die.
project_version() {
  local tag="$1"
  [[ "$tag" =~ $RELEASE_TAG_RE ]] || release_die "$tag is not source/<project>/vX.Y.Z"
  project="${BASH_REMATCH[1]}"
  version="${BASH_REMATCH[3]}"
}

# tag_name <project> <version>: print the release tag, dying unless the two
# form one with exactly that project and version.
tag_name() {
  local tag="source/$1/$2"
  [[ "$tag" =~ $RELEASE_TAG_RE && "${BASH_REMATCH[1]}" == "$1" && "${BASH_REMATCH[3]}" == "$2" ]] \
    || release_die "$tag is not source/<project>/vX.Y.Z"
  printf '%s\n' "$tag"
}

# commit_of <rev>: print the commit <rev> names, or die.
commit_of() {
  git -C "$root" rev-parse -q --verify "$1^{commit}" 2> /dev/null \
    || release_die "$1 is not a commit in $root"
}

# local_tag <tag>: make the tag present locally, fetching it from origin when
# the checkout lacks it.
local_tag() {
  local tag="$1"
  git -C "$root" rev-parse -q --verify "refs/tags/$tag" > /dev/null && return 0
  git -C "$root" fetch -q --no-tags origin "refs/tags/$tag:refs/tags/$tag" \
    || release_die "tag $tag is neither in $root nor on origin"
}

# worker_answers <project>: succeed once the vanity host answers a go-get
# request for the project with the go-import meta of its module, retrying for
# up to $worker_timeout seconds. The host, served by vipengele/go-vanity, learns
# a new project only once its entry in go-vanity's configuration/registry.yaml
# is merged and deployed (ADR-0047), which follows the merge of its go.mod.
# An answer that names another repository than $vanity_repo is final, not a
# host that has yet to learn the project: waiting would not change it, so it
# fails at once and names both repositories.
worker_answers() {
  local project="$1" url page content deadline module matches
  local -a fields entry
  url="${vanity_base}/${project}?go-get=1"
  module="${RELEASE_MODULE_PREFIX}${project}"
  deadline=$((SECONDS + worker_timeout))
  while :; do
    if page="$(curl -fsS --max-time 10 "$url" 2> /dev/null)"; then
      # Go's HTML parser skips comments, so a go-import meta inside one is not
      # an answer.
      page="$(perl -0pe 's/<!--.*?-->//gs' <<< "$page")"
      matches=0
      entry=()
      while IFS= read -r content; do
        content="${content#*content=\"}"
        content="${content%\"}"
        read -r -a fields <<< "$content"
        if [[ "${fields[0]:-}" == "$module" ]]; then
          matches=$((matches + 1))
          entry=("${fields[@]}")
        fi
      done < <(grep -oE '<meta name="go-import" content="[^"]*"' <<< "$page" || true)
      if ((matches > 1)); then
        release_die "$url has $matches go-import entries for $module: the page is ambiguous, and Go refuses it or picks one of them. Leave one in the project's entry in vipengele/go-vanity's configuration/registry.yaml"
      fi
      if [[ "$matches" == 1 && "${#entry[@]}" == 4 && "${entry[1]}" == git && "${entry[3]}" == "source/${project}" ]]; then
        if [[ "${entry[2]}" != "$vanity_repo" ]]; then
          release_die "$url names the repository ${entry[2]} for $module, not ${vanity_repo}: consumers would resolve the released version from another repository. Correct the project's entry in vipengele/go-vanity's configuration/registry.yaml"
        fi
        echo "$url answers for $module"
        return 0
      fi
    fi
    if ((SECONDS >= deadline)); then
      return 1
    fi
    echo "$url does not answer for ${RELEASE_MODULE_PREFIX}${project} yet; retrying in ${worker_interval}s"
    sleep "$worker_interval"
  done
}

# release_commit_changes <project> <parent> <commit>: succeed when <commit>
# changes, against <parent>, source/<project>/go.mod or go.sum and nothing
# else. That is all a release commit may change: everything else released is
# what was reviewed and merged to main. Otherwise print why not and fail.
release_commit_changes() {
  local project="$1" parent="$2" commit="$3" file shown changed=0
  while IFS= read -r -d '' file; do
    case "$file" in
      "source/${project}/go.mod" | "source/${project}/go.sum") changed=1 ;;
      *)
        printf -v shown '%q' "$file"
        printf '%s\n' "against its parent $parent it changes $shown; a release commit changes only source/${project}/go.mod and go.sum"
        return 1
        ;;
    esac
  done < <(git -C "$root" diff-tree -r -z --no-renames --name-only "$parent" "$commit")
  ((changed)) && return 0
  printf '%s\n' "it changes nothing against its parent $parent; a release commit changes source/${project}/go.mod or go.sum"
  return 1
}

# on_main <project> <version> <commit>: die unless <commit> is on $main_ref, or
# is the release commit of <project> <version>: the very commit prepare builds
# on a single parent on $main_ref. Every marker of a release commit, its
# identity, subject, date and the files it changes, can be written by hand, so
# only byte identity with the rebuild proves it was made from what main holds.
# A release commit is on no branch; only its tag is pushed.
on_main() {
  local project="$1" version="$2" commit="$3" why parent prepared
  local -a parents
  git -C "$root" rev-parse -q --verify "${main_ref}^{commit}" > /dev/null \
    || release_die "$main_ref does not exist in $root; fetch it before validating"
  git -C "$root" merge-base --is-ancestor "$commit" "$main_ref" && return 0
  read -r -a parents <<< "$(git -C "$root" rev-list --parents -n 1 "$commit")"
  ((${#parents[@]} == 2)) && git -C "$root" merge-base --is-ancestor "${parents[1]}" "$main_ref" \
    || release_die "$commit is not on $main_ref, nor a release commit whose single parent is; only a commit on main, or a release commit made on one, is released"
  parent="${parents[1]}"
  why="$(release_commit_changes "$project" "$parent" "$commit")" \
    || release_die "$commit is not on $main_ref, nor a release commit of $project: $why"
  prepared="$(prepared_commit "$project" "$version" "$parent")"
  [[ "$prepared" != "$parent" ]] \
    || release_die "$commit is not the release commit prepare builds on its parent $parent: source/${project}/go.mod there replaces no sibling, so $parent itself is released"
  [[ "$prepared" == "$commit" ]] \
    || release_die "$commit is not the release commit prepare builds on its parent $parent, which is $prepared"
}

# sibling_release_point <tag> <project> <version> <commit>: set
# $release_point_why to why <commit>, which the sibling tag <tag> points at on
# origin, is not a release of <project> <version>, or to nothing when it is:
# when it is on $main_ref, or is the release commit on_main accepts for
# <project> <version>. Any tag on origin satisfies go mod tidy, so a dependent
# requiring a sibling tag pushed on an unreviewed commit would release those
# bytes; only a commit main holds, or one rebuilt from main, counts. The
# repository-settings half of this protection is a tag ruleset restricting who
# may create `source/**` tags; this check holds whoever pushed the tag.
#
# A commit the checkout lacks is fetched with <tag> from origin. The commit
# must hold docs/release-notes/<project>/<version>.md: every genuine release
# passed check() with its notes, and a release commit changes only go.mod and
# go.sum, so a tag on a commit without them was never released through its
# notes, even when main holds the commit. The ancestor check follows because on_main's rebuild runs go mod tidy, which only a
# commit off main needs. on_main dies on failure, so it runs in a subshell with
# errexit enabled, which only holds outside an `if`, `||` or `&&`: that is why
# this function reports through a variable and always succeeds.
#
# Its error lines become $release_point_why, decoded from the workflow-command
# data release_error encodes them as, so the caller's release_error encodes
# the message once. Every other line it printed is forwarded to stderr; in
# GitHub Actions inside a `::stop-commands::` block under a random token, so
# the runner reads none of them as a workflow command.
sibling_release_point() {
  local tag="$1" project="$2" version="$3" commit="$4" status line why token
  local -a forwarded=()
  release_point_why=""
  if ! git -C "$root" cat-file -e "${commit}^{commit}" 2> /dev/null; then
    git -C "$root" fetch -q --no-tags origin "refs/tags/$tag" 2> /dev/null || true
    if ! git -C "$root" cat-file -e "${commit}^{commit}" 2> /dev/null; then
      release_point_why="the commit cannot be fetched from origin"
      return 0
    fi
  fi
  if ! git -C "$root" cat-file -e "${commit}:docs/release-notes/${project}/${version}.md" 2> /dev/null; then
    release_point_why="docs/release-notes/${project}/${version}.md is missing at the commit, so ${project} ${version} was never released through its notes"
    return 0
  fi
  git -C "$root" merge-base --is-ancestor "$commit" "$main_ref" && return 0
  set +e
  (
    set -e
    on_main "$project" "$version" "$commit"
  ) < /dev/null >&2 2> "$tmp/release-point.err"
  status=$?
  set -e
  ((status != 0)) || return 0
  while IFS= read -r line; do
    case "$line" in
      '::error::'*)
        why="${line#::error::}"
        why="${why//'%0D'/$'\r'}"
        why="${why//'%0A'/$'\n'}"
        why="${why//'%25'/%}"
        release_point_why="${release_point_why:+$release_point_why; }$why"
        ;;
      'error: '*) release_point_why="${release_point_why:+$release_point_why; }${line#error: }" ;;
      *) forwarded+=("$line") ;;
    esac
  done < "$tmp/release-point.err"
  if ((${#forwarded[@]})); then
    if [[ "${GITHUB_ACTIONS:-}" == true ]]; then
      token="$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
      printf '::stop-commands::%s\n' "$token" >&2
      printf '%s\n' "${forwarded[@]}" >&2
      printf '::%s::\n' "$token" >&2
    else
      printf '%s\n' "${forwarded[@]}" >&2
    fi
  fi
  [[ -n "$release_point_why" ]] || release_point_why="on_main exited $status"
  return 0
}

# build_release_commit <project> <version> <base> <dir>: write the release
# commit of <project> on <base>, with the go.mod and go.sum in <dir>, and print
# its id. A go.sum absent from <dir> is absent from the commit. The commit is a
# function of its inputs alone: the bot identity, <base>'s commit time and an
# unsigned commit, so the job that tags it rebuilds the very commit the job
# that tested it made. The index is a temporary file, so neither the
# repository's index nor its working tree is touched.
build_release_commit() {
  local project="$1" version="$2" base="$3" dir="$4"
  local index="$tmp/release-index" file path blob tree date commit why
  [[ -f "$dir/go.mod" ]] || release_die "$dir/go.mod does not exist; a release commit carries the project's go.mod"
  dir="$(cd "$dir" && pwd)"
  rm -f "$index"
  GIT_INDEX_FILE="$index" git -C "$root" read-tree "$base"
  for file in go.mod go.sum; do
    path="source/${project}/${file}"
    if [[ -f "$dir/$file" ]]; then
      blob="$(git -C "$root" hash-object -w --no-filters -- "$dir/$file")"
      GIT_INDEX_FILE="$index" git -C "$root" update-index --add --cacheinfo "100644,${blob},${path}"
    else
      GIT_INDEX_FILE="$index" git -C "$root" update-index --force-remove -- "$path"
    fi
  done
  tree="$(GIT_INDEX_FILE="$index" git -C "$root" write-tree)"
  date="$(git -C "$root" show -s --format=%ct "$base") +0000"
  commit="$(GIT_COMMITTER_NAME="$bot_name" GIT_COMMITTER_EMAIL="$bot_email" \
    GIT_AUTHOR_NAME="$bot_name" GIT_AUTHOR_EMAIL="$bot_email" \
    GIT_AUTHOR_DATE="$date" GIT_COMMITTER_DATE="$date" \
    git -C "$root" commit-tree --no-gpg-sign -p "$base" \
    -m "chore(release): ${project} ${version}" "$tree")" \
    || release_die "cannot create the release commit of $project $version on $base"
  why="$(release_commit_changes "$project" "$base" "$commit")" \
    || release_die "the release commit $commit of $project $version is not one: $why"
  printf '%s\n' "$commit"
}

# sibling_requires <json>: each sibling require of the `go mod edit -json`
# output <json>, as `<path> <version>` lines.
sibling_requires() {
  jq -r --arg prefix "$RELEASE_MODULE_PREFIX" \
    '(.Require // [])[] | select(.Path | startswith($prefix)) | .Path + " " + .Version' <<< "$1"
}

# release_files <project> <dir> <out>: in the module at <dir>, drop every
# sibling replace, go mod tidy, and copy the resulting go.mod and go.sum to
# <out>. Sets $replaced to the replaces dropped; with none, nothing is changed
# and <out> is not written. Without its replaces, go mod tidy resolves each
# sibling at the version required, through the module proxy, as a consumer of
# the tag will. That version is the sibling's tag, which an earlier tier
# pushed and announced.
#
# Tidy must leave every sibling require at the version the go.mod declares and
# add none. A package the required sibling version lacks makes tidy take the
# newest version on the proxy that has it, so the release commit, and every
# rebuild that validate and finish-check compare it against, would depend on
# what the proxy holds at that moment; a later sibling release would then turn
# a tagged release commit into one no rebuild matches.
release_files() {
  local project="$1" dir="$2" out="$3" json requires r path version declared_version status=0
  local -A declared=()
  json="$(cd "$dir" && go mod edit -json)" || release_die "source/$project/go.mod does not parse"
  mapfile -t replaced < <(jq -r --arg prefix "$RELEASE_MODULE_PREFIX" \
    '(.Replace // [])[] | select(.Old.Path | startswith($prefix))
     | .Old.Path + (if .Old.Version then "@" + .Old.Version else "" end)' <<< "$json")
  ((${#replaced[@]} > 0)) || return 0
  requires="$(sibling_requires "$json")" || release_die "cannot read the sibling requires of source/$project/go.mod"
  while read -r path version; do
    [[ -n "$path" ]] && declared["$path"]="$version"
  done <<< "$requires"
  (
    cd "$dir"
    for r in "${replaced[@]}"; do
      run go mod edit -dropreplace="$r"
    done
    run go mod tidy
  ) >&2 || release_die "go mod tidy of $project without its sibling replaces failed; each sibling it requires must be released, at the version required, before $project"

  json="$(cd "$dir" && go mod edit -json)" || release_die "source/$project/go.mod does not parse after go mod tidy"
  requires="$(sibling_requires "$json")" || release_die "cannot read the sibling requires of source/$project/go.mod after go mod tidy"
  while read -r path version; do
    [[ -n "$path" ]] || continue
    declared_version="${declared[$path]:-none}"
    [[ "$declared_version" != "$version" ]] || continue
    release_error "go mod tidy of $project without its sibling replaces requires $path at $version, but source/$project/go.mod requires it at $declared_version; source/$project/go.mod must require $path at $version, the version tidy needs"
    status=1
  done <<< "$requires"
  ((status == 0)) || release_die "source/$project/go.mod does not require each sibling at the version its packages need; the release commit would depend on which sibling versions the module proxy holds"

  mkdir -p "$out"
  rm -f "$out/go.mod" "$out/go.sum"
  cp "$dir/go.mod" "$out/go.mod"
  [[ ! -f "$dir/go.sum" ]] || cp "$dir/go.sum" "$out/go.sum"
}

# prepared_commit <project> <version> <base>: print the commit prepare makes
# on <base>: <base> itself when its go.mod replaces no sibling, otherwise the
# release commit, rebuilt from <base>'s source/<project> written out to a
# temporary directory. Neither the repository's index nor its working tree is
# touched.
prepared_commit() {
  local project="$1" version="$2" base="$3"
  local work="$tmp/prepared" index="$tmp/prepared-index" dir
  local -a replaced
  rm -rf "$work" "$index"
  mkdir -p "$work/tree"
  GIT_INDEX_FILE="$index" git -C "$root" read-tree "$base"
  GIT_INDEX_FILE="$index" git -C "$root" ls-files -z -- "source/${project}/" \
    | GIT_INDEX_FILE="$index" git -C "$root" checkout-index -z --stdin --prefix="$work/tree/"
  dir="$work/tree/source/${project}"
  [[ -f "$dir/go.mod" ]] || release_die "source/$project/go.mod does not exist at $base"
  release_files "$project" "$dir" "$work/out"
  if ((${#replaced[@]} == 0)); then
    printf '%s\n' "$base"
    return 0
  fi
  build_release_commit "$project" "$version" "$base" "$work/out"
}

# check <project> <version> <commit> <mode>: every check of validate, against
# the commit object. In mode `release` the tag must not exist on origin; in
# mode `finish` it must, at <commit>.
#
# Checks that need no go.mod parse fail at once; the go.mod checks are all
# reported before failing, so one run lists everything to fix.
check() {
  local project="$1" version="$2" commit="$3" mode="$4"
  local tag gomod parent nested file notes json want have status=0
  tag="$(tag_name "$project" "$version")"
  gomod="source/${project}/go.mod"

  git -C "$root" cat-file -e "${commit}:${gomod}" 2> /dev/null \
    || release_die "$gomod does not exist at $commit"

  # A project is exactly one module. A go.mod in an enclosing directory makes
  # source/<project> a nested module of another project, and a go.mod below it
  # carves packages out of the module being released.
  parent="$project"
  while [[ "$parent" == */* ]]; do
    parent="${parent%/*}"
    if git -C "$root" cat-file -e "${commit}:source/${parent}/go.mod" 2> /dev/null; then
      release_die "source/${project} is nested inside the module at source/${parent}; a project may not sit inside another project"
    fi
  done
  nested=""
  while IFS= read -r file; do
    if [[ "$file" == "source/${project}/"*/go.mod ]]; then
      nested="$file"
      break
    fi
  done < <(git -C "$root" ls-tree -r --name-only "$commit" -- "source/${project}/")
  [[ -z "$nested" ]] \
    || release_die "source/${project} contains another module at ${nested%/go.mod}; a project may not contain another project"

  on_main "$project" "$version" "$commit"

  notes="docs/release-notes/${project}/${version}.md"
  git -C "$root" cat-file -e "${commit}:${notes}" 2> /dev/null \
    || release_die "$notes is missing at $commit; a release carries its notes"

  [[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] \
    || release_die "$tag carries a prerelease suffix; only source/<project>/vX.Y.Z is released"

  # The go.mod at the commit is what every consumer of the tag reads, and a
  # pushed tag is permanent. A consumer ignores a replace while a GOWORK=off
  # build here honours it, so no build catches a leftover one: this does.
  mkdir -p "$tmp/gomod"
  git -C "$root" show "${commit}:${gomod}" > "$tmp/gomod/go.mod"
  if ! json="$(cd "$tmp/gomod" && go mod edit -json go.mod 2>&1)"; then
    release_die "$gomod does not parse: ${json//$'\n'/ }"
  fi

  # Go's import compatibility rule: a module at major version 2 or above
  # carries the suffix /vN in its path, and one at v0 or v1 carries none. The
  # tag stays source/<project>/<version> either way.
  local major
  want="${RELEASE_MODULE_PREFIX}${project}"
  major="${version%%.*}"
  major="${major#v}"
  if ((10#$major >= 2)); then
    want="${want}/v$((10#$major))"
  fi
  have="$(jq -r .Module.Path <<< "$json")"
  if [[ "$have" != "$want" ]]; then
    release_error "$gomod: module path is ${have}, expected ${want} for ${version}; a module at v2 or above ends in /vN for its major version N, one at v0 or v1 has no suffix"
    status=1
  fi

  local old oldv new newv
  while IFS=$'\x1f' read -r old oldv new newv; do
    if [[ "$old" == "$RELEASE_MODULE_PREFIX"* ]]; then
      release_error "$gomod: replace of ${old}${oldv:+ $oldv} -> ${new}${newv:+ $newv}: a consumer of $tag ignores it; drop it (go mod edit -dropreplace=${old}) and require the sibling at a tagged release"
    else
      release_error "$gomod: replace of ${old}${oldv:+ $oldv} -> ${new}${newv:+ $newv}: only a sibling may be replaced, and a released go.mod replaces none"
    fi
    status=1
  done < <(jq -r '(.Replace // [])[] | [.Old.Path, (.Old.Version // ""), .New.Path, (.New.Version // "")] | join("\u001f")' <<< "$json")

  local -A remote=()
  local name sha
  release_remote_tags "$root" > "$tmp/remote-tags" \
    || release_die "git ls-remote --tags origin failed; the tags on origin cannot be listed"
  while IFS=$'\t' read -r name sha; do
    [[ -n "$name" ]] && remote["$name"]="$sha"
  done < "$tmp/remote-tags"

  # A sibling's tag is named by the project owning the required path, which
  # drops a major-version suffix: go.vipengele.org/a/v2 v2.1.0 is released by
  # source/a/v2.1.0. A path no project at the commit owns is looked up with
  # only its suffix dropped.
  local all path required sibling release_point_why
  all="$(git -C "$root" ls-tree -r --name-only "$commit" -- source/ \
    | sed -n -e 's|^source/\(.*\)/go\.mod$|\1|p' | jq -R . | jq -sc .)"
  while read -r path required sibling; do
    [[ -n "$path" ]] || continue
    if [[ -z "$sibling" ]]; then
      sibling="${path#"$RELEASE_MODULE_PREFIX"}"
      [[ "$sibling" =~ ^(.+)/v([0-9]+)$ ]] && ((10#${BASH_REMATCH[2]} >= 2)) && sibling="${BASH_REMATCH[1]}"
    fi
    if [[ "$required" =~ ^v[0-9]+\.[0-9]+\.[0-9]+-.*[0-9]{14}-[0-9a-f]{12}$ ]]; then
      release_error "$gomod: ${path} is required at the pseudo-version ${required}; a released go.mod requires every sibling at a tagged release"
      status=1
    elif [[ -z "${remote["source/${sibling}/${required}"]:-}" ]]; then
      release_error "$gomod: ${path} ${required} has no tag source/${sibling}/${required} on origin; release ${sibling} first, then require that tag"
      status=1
    else
      sha="${remote["source/${sibling}/${required}"]}"
      sibling_release_point "source/${sibling}/${required}" "$sibling" "$required" "$sha"
      if [[ -n "$release_point_why" ]]; then
        release_error "$gomod: ${path} ${required} is the tag source/${sibling}/${required} on origin at ${sha}, which is not a release of ${sibling}: neither on ${main_ref} nor the release commit prepare builds on a commit on it (${release_point_why}); require a version of ${sibling} that release.yml tagged"
        status=1
      fi
    fi
  done < <(jq -r --arg prefix "$RELEASE_MODULE_PREFIX" --argjson all "$all" "${RELEASE_JQ_OWNER}"'
    (.Require // [])[] | select(.Path | startswith($prefix))
    | "\(.Path) \(.Version) \(owner(.Path | ltrimstr($prefix)) // "")"' <<< "$json")

  ((status == 0)) || exit 1

  case "$mode" in
    release)
      # A tag already on origin was pushed by a concurrent run, or by hand: the
      # version is released and this run has nothing to tag.
      [[ -z "${remote[$tag]:-}" ]] \
        || release_die "$tag already exists on origin; $project $version is released"
      ;;
    finish)
      [[ -n "${remote[$tag]:-}" ]] || release_die "$tag does not exist on origin"
      [[ "${remote[$tag]}" == "$commit" ]] \
        || release_die "$tag on origin points at ${remote[$tag]}, not at $commit"
      ;;
  esac

  # The vanity host serves the unsuffixed path, which is also the go-import prefix
  # of a /vN module: the Go command finds go.vipengele.org/<project>/vN inside
  # the repository root that go.vipengele.org/<project> names.
  worker_answers "$project" \
    || release_die "${vanity_base}/${project}?go-get=1 does not answer for ${RELEASE_MODULE_PREFIX}${project} after ${worker_timeout}s. It answers once the project has an entry in vipengele/go-vanity's configuration/registry.yaml, merged and deployed: add the entry if it is missing or check its deploy, then re-run this one (ADR-0004, ADR-0047)"

  echo "$tag at $commit is valid"
}

cmd_resolve() {
  (($# == 0)) || usage
  local input_mode="${INPUT_MODE:-}" input_project="${INPUT_PROJECT:-}"
  local input_version="${INPUT_VERSION:-}" input_sha="${INPUT_SHA:-}"
  local mode tag project version sha="" ref
  case "$input_mode" in
    "")
      mode=finish
      tag="${INPUT_TAG:-}"
      ;;
    release | finish)
      mode="$input_mode"
      tag="source/${input_project}/${input_version}"
      ;;
    *)
      release_die "mode is ${input_mode//$'\n'/ }, expected release or finish"
      ;;
  esac

  # A prerelease suffix passes here; validate reports it as such.
  [[ "$tag" =~ $RELEASE_TAG_RE ]] || release_die "${tag//$'\n'/ } is not source/<project>/vX.Y.Z"
  project="${BASH_REMATCH[1]}"
  version="${BASH_REMATCH[3]}"
  if [[ -n "$input_mode" && ("$project" != "$input_project" || "$version" != "$input_version") ]]; then
    release_die "project ${input_project//$'\n'/ } and version ${input_version//$'\n'/ } do not form one release tag"
  fi

  if [[ "$mode" == release ]]; then
    [[ "$input_sha" =~ ^[0-9a-f]{40}$ ]] \
      || release_die "sha is '${input_sha//$'\n'/ }', expected a full commit id"
    sha="$input_sha"
    ref="$sha"
  else
    ref="refs/tags/${tag}"
  fi

  printf '%s\n' "mode=${mode}" "project=${project}" "version=${version}" \
    "tag=${tag}" "sha=${sha}" "ref=${ref}"
}

cmd_validate() {
  (($# == 3)) || usage
  local commit
  commit="$(commit_of "$3")"
  check "$1" "$2" "$commit" release
}

cmd_finish_check() {
  (($# == 1)) || usage
  local tag="$1" project version commit
  project_version "$tag"
  local_tag "$tag"
  commit="$(commit_of "refs/tags/$tag")"
  check "$project" "$version" "$commit" finish
}

cmd_prepare() {
  (($# == 4)) || usage
  local project="$1" version="$2" out="$4" base head dir commit artifact
  local -a replaced
  tag_name "$project" "$version" > /dev/null
  artifact="release-commit-${project//\//_}-${version}"
  base="$(commit_of "$3")"
  head="$(commit_of HEAD)"
  [[ "$head" == "$base" ]] || release_die "the checkout at $root is at $head, not at $base"
  dir="$root/source/$project"
  [[ -f "$dir/go.mod" ]] || release_die "source/$project/go.mod does not exist"
  [[ -z "$(git -C "$root" status --porcelain -- "source/$project/go.mod" "source/$project/go.sum")" ]] \
    || release_die "source/$project/go.mod or go.sum differs from $base in the checkout"

  release_files "$project" "$dir" "$out"
  if ((${#replaced[@]} == 0)); then
    echo "source/$project/go.mod replaces no sibling; $base is released as it is" >&2
    printf 'commit=%s\nartifact=%s\n' "$base" "$artifact"
    return 0
  fi
  commit="$(build_release_commit "$project" "$version" "$base" "$out")"

  # The working tree already holds the commit's go.mod and go.sum; checking it
  # out makes the tree clean against HEAD, which the test step requires.
  git -C "$root" checkout -q -f --detach "$commit"
  echo "release commit $commit on $base drops the replace of ${replaced[*]}" >&2
  printf 'commit=%s\nartifact=%s\n' "$commit" "$artifact"
}

# run <args...>: echo a command, then run it.
run() {
  echo "==> $*"
  "$@"
}

cmd_test() {
  (($# == 1)) || usage
  local project="$1" dir
  dir="$root/source/$project"
  [[ -f "$dir/go.mod" ]] || release_die "source/$project/go.mod does not exist"
  cd "$dir"

  # go mod tidy resolves every requirement through the module proxy, as a
  # consumer's build does. A go.mod or go.sum that tidy changes, or a go.sum it
  # creates, is not the module that was reviewed.
  run go mod tidy
  if [[ -n "$(git status --porcelain -- go.mod go.sum)" ]]; then
    git --no-pager diff -- go.mod go.sum
    release_die "go mod tidy changes go.mod or go.sum of $project; the tagged module is not tidy"
  fi

  run go build ./...
  # A release runs no Windows tests; the gated windows-latest job in ci-test
  # does (ADR-0030). The cross-compile still vets the Windows-only files,
  # writing no artefacts.
  if [[ -n "$(find . \( -name '*_windows.go' -o -name '*_windows_test.go' \) -not -path './vendor/*' -print -quit)" ]]; then
    echo "==> GOOS=windows go vet ./..."
    GOOS=windows go vet ./...
  fi
  run go vet ./...
  run go test -race -shuffle=on ./...
}

cmd_tag() {
  (($# == 4 || $# == 6)) || usage
  local project="$1" version="$2" run_url="$4" tag commit
  tag="$(tag_name "$project" "$version")"
  commit="$(commit_of "$3")"
  if (($# == 6)); then
    # The rebuilt commit has the id of the one validated and tested only if
    # every byte of its go.mod and go.sum is the same, so the artifact that
    # carried them between the jobs cannot change what is tagged.
    local built
    built="$(build_release_commit "$project" "$version" "$commit" "$5")"
    [[ "$built" == "$6" ]] \
      || release_die "the release commit rebuilt on $commit from $5 is $built, not $6, the commit that was validated"
    commit="$built"
  fi

  # The identity lives in the environment of this one command, which outranks
  # any configured user and leaves the repository's config untouched. The tag
  # is unsigned whatever tag.gpgSign says.
  GIT_COMMITTER_NAME="$bot_name" GIT_COMMITTER_EMAIL="$bot_email" \
    GIT_AUTHOR_NAME="$bot_name" GIT_AUTHOR_EMAIL="$bot_email" \
    git -C "$root" -c tag.gpgSign=false tag -a --no-sign \
    -m "$project $version" -m "Released by $run_url" "$tag" "$commit" \
    || release_die "cannot create the tag $tag"

  # Only this tag is pushed. Origin refuses a tag it already has, so a version
  # released concurrently fails here instead of being moved.
  git -C "$root" push origin "refs/tags/$tag" \
    || release_die "origin rejected $tag; it may already be released"
  echo "pushed $tag at $commit"
}

# origin_tag_is_verified <tag>: die unless the tag on origin peels to
# $RELEASE_VERIFIED_SHA. The runner's local tag is a fetch from an earlier
# moment; this reads origin now. It does nothing when RELEASE_VERIFIED_SHA is
# unset, as in a manual run.
origin_tag_is_verified() {
  local tag="$1" listing remote
  [[ -n "${RELEASE_VERIFIED_SHA:-}" ]] || return 0
  listing="$(release_remote_tags "$root")" \
    || release_die "cannot list the tags on origin to check $tag"
  remote="$(awk -F '\t' -v tag="$tag" '$1 == tag { print $2 }' <<< "$listing")"
  [[ -n "$remote" ]] || release_die "$tag is not on origin, so it is not announced; verify validated $RELEASE_VERIFIED_SHA"
  [[ "$remote" == "$RELEASE_VERIFIED_SHA" ]] \
    || release_die "$tag points at $remote on origin, not at $RELEASE_VERIFIED_SHA, the commit verify validated; it was moved after verify, so it is not announced"
}

cmd_announce() {
  (($# == 1)) || usage
  local tag="$1" project version module attempt notes output source_ref
  project_version "$tag"
  local_tag "$tag"
  cd "$root"

  # The tag is read again here, in another job than the one that validated it,
  # and a tag moved in between would publish notes and a go.mod nobody checked.
  # A moved tag fails even when its Release exists, so no run reports success
  # for a tag that no longer names the verified commit.
  #
  # With RELEASE_VERIFIED_SHA set, the go.mod and the notes are read from that
  # commit rather than through the tag, and the tag on origin, which
  # `gh release create --verify-tag` publishes against, is checked against it
  # before the Release is looked up and again right before it is created. The
  # window left between that last check and the create is closed only by a
  # tag-protection ruleset on `source/**` tags. Without the variable (a manual
  # run) the tag as fetched is what is read, and origin is not compared.
  source_ref="refs/tags/${tag}^{commit}"
  if [[ -n "${RELEASE_VERIFIED_SHA+set}" ]]; then
    local tagged
    [[ -n "$RELEASE_VERIFIED_SHA" ]] \
      || release_die "RELEASE_VERIFIED_SHA is set but empty; it names the commit verify validated"
    tagged="$(commit_of "refs/tags/$tag")"
    [[ "$tagged" == "$RELEASE_VERIFIED_SHA" ]] \
      || release_die "$tag points at $tagged, not at $RELEASE_VERIFIED_SHA, the commit verify validated; it was moved after verify, so it is not announced"
    source_ref="$RELEASE_VERIFIED_SHA"
    origin_tag_is_verified "$tag"
  fi

  # A release is idempotent: finishing a partial release, or racing another
  # run that announces the same tag, succeeds on what already exists. This
  # comes before the proxy check, so a published tag finishes while the proxy
  # is down.
  if gh release view "$tag" > /dev/null 2>&1; then
    echo "release $tag already exists"
    return 0
  fi

  # The proxy is asked for the module path the tagged go.mod declares, which
  # carries a /vN suffix at v2 and above.
  mkdir -p "$tmp/gomod"
  git -C "$root" show "${source_ref}:source/${project}/go.mod" > "$tmp/gomod/go.mod" 2> /dev/null \
    || release_die "source/${project}/go.mod is missing at $tag"
  module="$(cd "$tmp/gomod" && go mod edit -json go.mod | jq -r .Module.Path)" \
    || release_die "source/${project}/go.mod at $tag does not parse"
  [[ -n "$module" && "$module" != null ]] \
    || release_die "source/${project}/go.mod at $tag declares no module path"

  # Asking the proxy for the version makes it fetch the tag now, so the first
  # consumer does not wait for it, and proves the module path and the tag
  # agree. The proxy can lag the push by a moment, hence the retries. Each
  # attempt has a deadline: a stalled request would hold the job, and the
  # release slot behind it, until the runner's own limit.
  for ((attempt = 1; ; attempt++)); do
    if GOPROXY=https://proxy.golang.org timeout "$proxy_timeout" go list -m "${module}@${version}"; then
      break
    fi
    if ((attempt >= proxy_attempts)); then
      release_die "${module}@${version} is not resolvable through the module proxy. The proxy resolves it through go.vipengele.org, which answers once the project has an entry in vipengele/go-vanity's configuration/registry.yaml, merged and deployed: check that entry and that go.vipengele.org answers, then finish the release (ADR-0004, ADR-0047)"
    fi
    echo "attempt ${attempt} failed; retrying in ${proxy_interval}s"
    sleep "$proxy_interval"
  done

  notes="$tmp/notes.md"
  git -C "$root" show "${source_ref}:docs/release-notes/${project}/${version}.md" > "$notes" 2> /dev/null \
    || release_die "docs/release-notes/${project}/${version}.md is missing at $tag"

  origin_tag_is_verified "$tag"

  local prerelease=()
  if [[ "$version" == *-* || "$version" == v0.* ]]; then prerelease=(--prerelease); fi
  if output="$(gh release create "$tag" \
    --verify-tag \
    --title "$project $version" \
    --notes-file "$notes" \
    "${prerelease[@]}" 2>&1)"; then
    printf '%s\n' "$output"
  elif grep -qiE 'already[ _]exists' <<< "$output"; then
    printf '%s\n' "$output"
    echo "release $tag already exists"
  else
    printf '%s\n' "$output" >&2
    release_die "gh release create $tag failed"
  fi
}

(($# >= 1)) || usage
subcommand="$1"
shift
case "$subcommand" in
  resolve) cmd_resolve "$@" ;;
  validate) cmd_validate "$@" ;;
  prepare) cmd_prepare "$@" ;;
  test) cmd_test "$@" ;;
  tag) cmd_tag "$@" ;;
  announce) cmd_announce "$@" ;;
  finish-check) cmd_finish_check "$@" ;;
  *) usage ;;
esac
