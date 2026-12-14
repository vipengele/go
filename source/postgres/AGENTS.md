# postgres

`go.vipengele.org/postgres`: Postgres access for a service on pgx (`github.com/jackc/pgx/v5`), over
two endpoints, pooled and direct, and a forward migration runner (ADR-0050). Read `doc.go` first. It
has no sibling dependency, so nothing here imports `commons`, `resilience`, `daemon` or `httpserver`.

## Commands (run from `source/postgres`)

```bash
go build ./...
go vet ./...
go test -race -shuffle=on ./...
gofmt -l .
golangci-lint run
go mod tidy
```

## Gotchas

- `depguard` in `.golangci.yml` allows the standard library, this module and `github.com/jackc/pgx/v5`
  and its packages, nothing else, and `gochecknoglobals` is on: defaults are built by functions,
  never package variables.
- The pooled endpoint may run consecutive statements on different server connections, so the pooled
  pool defaults to `QueryExecModeCacheDescribe` and holds no session state. The direct endpoint
  carries the migration runner's advisory lock, so the runner never runs through a pooler. A `Direct`
  URL alone serves both roles; a `Pooled` URL alone serves only the pooled role.
- Errors name the role and never the URL, which can hold a password.
- The pool floor `MinConns` is 0 by default and 0 is valid, so an idle pool holds no connection and a
  scale-to-zero database can sleep. The library starts no background work that touches the database.
- The pool is the caller's: the project returns a `*pgxpool.Pool`, wraps it in no query interface and
  owns no Runner.
- Migrations are forward only: `<version>_<name>.sql` files in an `fs.FS`, recorded in the ledger
  table `vpg.migrations_ledger`, always schema-qualified.
- Planning, checksums and drift detection are pure and sit behind a ledger interface with an
  in-memory fake. Only the executor needs a database: tests that do are gated by
  `POSTGRES_TEST_DIRECT_URL` and `POSTGRES_TEST_POOLED_URL` and skip when the variable is unset, so
  a skipped test exits 0 and CI checks that the expected tests report a pass.
