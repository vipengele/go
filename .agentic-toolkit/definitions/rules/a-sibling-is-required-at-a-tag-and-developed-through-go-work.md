---
description: A project requires a sibling at one of its tags (v0.0.0, hand-tagged on main, while it has none), never replaces it, and is developed against it through the committed go.work; toleo moves the require at release.
---

# A sibling is required at a tag and developed through `go.work`

When `source/b` uses packages from `source/a`, `b`'s `go.mod` requires `go.vipengele.org/a` at one of
`a`'s tags, with no `replace`, no local path and no pseudo-version (ADR-0053):

```
// source/cli/spec/go.mod
require go.vipengele.org/commons v0.2.0
```

Why: the committed `go.work` lists every project, so `b` is developed and built in CI against
`source/a` as it sits in the checkout, whatever version `b` requires. A change spanning two projects
is one pull request. toleo's guardrails refuse a `replace`, local path, pseudo-version or stale
sibling before any tag exists, and the release pull request moves every `require` to the planned
versions (`bump_on: all` releases `b` whenever `a` releases). So never edit a sibling version by
hand for a release.

- The required version is a tag that exists, because the go command fetches it even in workspace
  mode. A sibling with no release is required at `v0.0.0`: push the tag `source/a/v0.0.0` by hand
  on `main` first.
- Starting to use a sibling: `go mod edit -require=go.vipengele.org/a@<latest tag>`, plus a `use`
  line for `a` in `go.work` if it has none.
- The `replace` entries of `go.work` are not a breach of this rule, which is about `go.mod`. Each names a
  version (`go.vipengele.org/a v0.2.0 => ./source/a`), so a planned version with no tag yet resolves to
  the checkout. The release pull request writes them; leave them.
- A new project gets its `use` line in `go.work` and its `v0.0.0` tag once its `go.mod` has merged,
  before another project requires it.
- A `GOWORK=off` build of `b` on `main` can fail while `b` uses a change of `a` that no tag carries
  yet. That is expected; the release builds `b` against `a`'s planned version.
- A nested project (ADR-0060) requires its enclosing project like any sibling; the enclosing
  project never requires its nested one.
- An example under `source/examples` requires the projects it demonstrates at their tags and builds
  with `GOWORK=off`; toleo never releases it.
