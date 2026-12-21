---
name: postgres-db-job-fails-on-any-skip
kind: gotcha
description: "CI's test-postgres job fails on any --- SKIP anywhere in source/postgres and source/postgres/telemetry, so no test in those modules may skip — not even a unit test skipping for a network reason — and each DB-gated test must be listed by name."
anchors:
  - path: .github/workflows/ci-test.yml
    blob: dd25407a0516
  - path: source/postgres/*_test.go
    matches:
      - path: source/postgres/config_test.go
        blob: b56421b38f79
      - path: source/postgres/connect_test.go
        blob: 9d00a7446510
      - path: source/postgres/example_test.go
        blob: 8eaf43f5396e
      - path: source/postgres/integration_test.go
        blob: 19c21f1c05fd
      - path: source/postgres/tx_test.go
        blob: 9145c282a350
  - path: source/postgres/*/*_test.go
    matches:
      - path: source/postgres/migrate/example_test.go
        blob: 16da26f8834a
      - path: source/postgres/migrate/ledger_ownership_test.go
        blob: b76e7eb533a3
      - path: source/postgres/migrate/pgledger_test.go
        blob: f2d108a31961
      - path: source/postgres/migrate/plan_test.go
        blob: e10d95205123
      - path: source/postgres/migrate/runner_fault_test.go
        blob: 29dea80a83c4
      - path: source/postgres/migrate/runner_integration_test.go
        blob: 5b240923c464
      - path: source/postgres/migrate/runner_session_test.go
        blob: 8a5b37f95a87
      - path: source/postgres/migrate/runner_test.go
        blob: f627d80662ab
      - path: source/postgres/migrate/source_test.go
        blob: 97f3d102061d
      - path: source/postgres/telemetry/dbtest_test.go
        blob: 074ac54aad72
      - path: source/postgres/telemetry/tracer_test.go
        blob: 829933ad8e6c
  - path: source/postgres/internal/pgtest/*_test.go
    matches:
      - path: source/postgres/internal/pgtest/pgtest_test.go
        blob: 10476877c20a
  - path: source/postgres/internal/pgtest/pgtest.go
    blob: e27e4b2b00f4
confidence: verified
---

`test-postgres` runs `go test -race -shuffle=on -v ./...` in `source/postgres` with both `POSTGRES_TEST_*_URL` variables set, tees the log and fails on any `--- SKIP` (`.github/workflows/ci-test.yml:250-258`), because a skipped test exits 0. It then requires a `--- PASS` for each DB-gated test it names (`ci-test.yml:259-273`), so a new gated test must be added to that list. `source/postgres/telemetry` gets the same treatment with its own list of `TestDB*` tests (`ci-test.yml:276-298`).

The gate is the whole module, not only the database tests: a unit test that calls `t.Skip` (for example one needing a blackholed address that skips where the network refuses it) breaks the job. Tests there are offline and deterministic, or they assert; the dial-timeout test uses a loopback listener (`source/postgres/config_test.go:423`). The one conditional skip outside the URL gate, `migrate/runner_session_test.go:79` (Direct URL negotiating TLS), stays silent only because CI's URLs carry `sslmode=disable` (`ci-test.yml:208-209`).

Locally the database tests skip when the URLs are unset (`source/postgres/internal/pgtest/pgtest.go:26`, `telemetry/dbtest_test.go:38`), which is why `go test ./...` passes with nothing installed.
