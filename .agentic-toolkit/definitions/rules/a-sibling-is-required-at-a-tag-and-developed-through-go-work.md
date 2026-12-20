---
description: A project requires a sibling at one of its tags (v0.0.0, hand-tagged on main, while it has none), never replaces it, and is developed against it through the committed go.work; toleo moves the require at release.
---

# A sibling is required at a tag and developed through `go.work`

When `source/b` uses packages from `source/a`, `source/b/go.mod` requires `go.vipengele.org/a` at
one of `a`'s tags, and nothing else (ADR-0053):

```
// source/cli/spec/go.mod
require go.vipengele.org/commons v0.2.0
```

No `go.mod` carries a `replace` of a sibling. The committed root `go.work` lists every project, so
while `b` is developed with `a` the go command builds `b` against `source/a` as it sits in the
checkout, locally and in CI's workspace build, whatever version `b` requires. A change that spans
two projects is one pull request.

The required version is a tag that exists. A sibling with no release is required at `v0.0.0`, and
the tag `source/a/v0.0.0` is pushed by hand on `main` before any project requires it: the go command
fetches a required version even in workspace mode, and a version with no tag cannot be fetched. A
pseudo-version is never required.

Nothing checks a `go.mod` between releases. toleo's release guardrails, in `toleo release` and
`toleo publish`, refuse a `replace`, a local path, a pseudo-version and a sibling required at a
version that is untagged or older than the one the release plans, before any tag exists. The
release pull request `toleo release` opens moves `b`'s `require` of `a` to `a`'s planned version and
writes its `go.sum` lines, and `defaults.bump_on: all` releases `b` whenever `a` releases, so nobody
edits a sibling version by hand for a release.

A `GOWORK=off` build of `b` on `main` can fail while `b` uses a change of `a` that no tag carries
yet. That is expected: the release builds `b` with `GOWORK=off` against `a`'s planned version
(`toleo-validate.yml`, `toleo-build.yml`), so `b` is never tagged that way.

## Applies to

- Starting to use a sibling: `go mod edit -require=go.vipengele.org/a@<a's latest tag>` (`v0.0.0`
  when `a` has none, after pushing `source/a/v0.0.0` on `main`), and a `use` line for `a` in
  `go.work` if it has none.
- Releasing `b` together with `a`: one `toleo release` pull request plans both, `a` first; never
  raise the `require` by hand.
- A new project: its `use` line in `go.work` is part of adding it, and its `v0.0.0` tag is pushed on
  `main` once its `go.mod` has merged, before another project requires it.
- A nested project (ADR-0060): `source/daemon/telemetry` requires its enclosing `daemon` at one of
  `daemon`'s tags like any other sibling, and `go.work` lists both directories. The enclosing project
  never requires its nested one.
- An example under `source/examples`: it requires the projects it demonstrates at their tags and
  builds with `GOWORK=off`, as a consumer of those tags does; toleo never releases it.
