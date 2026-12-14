---
about: "the test-postgres job fails on any --- SKIP in source/postgres, so no test in that module may skip, including ones that skip for a network reason"
saw:
  - .github/workflows/ci-test.yml
  - source/postgres/integration_test.go
---

`test-postgres` runs `go test -race -shuffle=on -v ./...` in `source/postgres` with both
`POSTGRES_TEST_*_URL` variables set, tees the log and fails on any `--- SKIP` or on no `--- PASS`,
because a skipped test exits 0 (`.github/workflows/ci-test.yml`, job `test-postgres`). The gate is
the whole package, not only the database tests: a unit test that calls `t.Skip` (for example one
that needs a blackholed address and skips where the network refuses it) breaks the job. Tests in
`source/postgres` are therefore offline and deterministic, or they assert; the dial-timeout test
uses a loopback listener (`source/postgres/config_test.go`).

Locally the database tests skip when the URLs are unset (`source/postgres/integration_test.go`,
`internal/pgtest`), which is why `go test ./...` passes with nothing installed.
