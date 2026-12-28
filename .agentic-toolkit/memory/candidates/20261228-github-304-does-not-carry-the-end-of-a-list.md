---
about: "Why a cached Link header without rel=next is not restored on a 304"
saw:
  - source/github/internal/rest/cache.go
  - source/github/internal/rest/page.go
---

A page's ETag covers the page and not what follows it, so a list can grow while its full last page
still answers 304. `cachedAnswer` (`source/github/internal/rest/cache.go`) therefore restores a cached
`Link` only when it names a next page. Restoring one that says the list ended makes `paginate`
(`source/github/internal/rest/page.go`) stop there and return a short list with no error.

Known limits, both latent while no exported method calls `rest.List`: a revalidated list of exactly
`MaxPages` full pages fails with a `*PageLimitError`, and a revalidated last page shorter than the page
size still ends the list.
