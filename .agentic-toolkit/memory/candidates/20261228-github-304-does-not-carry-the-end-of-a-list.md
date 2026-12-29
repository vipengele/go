---
about: "Why a list page that names no next page is never cached"
saw:
  - source/github/internal/rest/cache.go
  - source/github/internal/rest/page.go
---

A page's ETag covers the page and not what follows it, so a list can grow while a cached page still
answers 304. `cachedAnswer` (`source/github/internal/rest/cache.go`) therefore does not store a page of
a paginated read that names no next page, and `paginate` (`source/github/internal/rest/page.go`) ends a
list on any answer without `rel=next`, whatever its size.

Guessing the end from the page size instead was tried and reverted: each guess, and a further page read
past `MaxPages`, produced a new cut list or false `*PageLimitError`.

The cost: the last page of every list, a single-page list included, is read unconditionally.
