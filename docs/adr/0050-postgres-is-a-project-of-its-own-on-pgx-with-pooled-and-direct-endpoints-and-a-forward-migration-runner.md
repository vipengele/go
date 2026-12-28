# `postgres` is a project of its own on pgx, with pooled and direct endpoints and a forward migration runner

Status: accepted. It applies ADR-0001 (a project is released alone) and ADR-0004 (a project is a
directory with its own `go.mod` and a vanity module path) to Postgres access, and follows the
reasoning of `0048-httpclient-is-a-project-of-its-own.md`: a dependency that only some consumers
want belongs in a project of its own.

`go.vipengele.org/postgres`, the project `source/postgres`, tag `source/postgres/vX.Y.Z`, gives a
service connections to a Postgres database, including serverless Postgres such as Neon that sits
behind a connection pooler and scales to zero, and a runner that applies its schema changes forward.

## The rule

- **A project, on pgx.** `source/postgres` requires `github.com/jackc/pgx/v5` and no sibling:
  not `commons`, `resilience`, `daemon` or `httpserver`. The driver is the project's reason to exist,
  so its module graph reaching every consumer is the point, and nothing else rides along.
- **The pool is the consumer's.** `postgres` returns a `*pgxpool.Pool` and wraps it in no query
  interface, so a query generator or an ORM attaches to it (`pgx/v5/stdlib` turns it into a
  `*sql.DB`). No ORM is part of the project; one would be an adapter project that requires
  `postgres`, as `httpengine/<name>` requires `httpclient`.
- **Two endpoints, chosen by configuration.** A config struct, whose zero value is the default
  (ADR-0046), holds two explicit URLs, `Pooled` and `Direct`. A `Direct` URL alone serves both
  roles, since a direct URL works as a pooled one without pooling; a `Pooled` URL alone serves only
  the pooled role, and asking for the direct role fails, naming it, so the migration runner never
  runs through a pooler. The caller asks for a pool by role, and the migration runner takes only the
  direct one. Errors name the role and never the URL.
- **Query mode by role.** The pooled pool defaults to `QueryExecModeCacheDescribe`, because a
  pooler in transaction mode may run consecutive statements on different server connections, which
  breaks the named prepared statements of pgx's default mode. The direct pool keeps the pgx default.
  Each role's mode can be overridden.
- **Scale to zero.** The pool floor, `MinConns`, is 0 by default and 0 is a valid value. Idle
  connections are closed after a short time, one minute by default, so an idle pool holds none.
  The library starts no background work that touches the database, and with a floor of 0 `Connect`
  dials nothing: a caller who wants to fail fast calls `Ping`. A floor above 0 makes the pool dial
  in the background to reach it, which the caller asked for. A readiness check that pings the database on every
  probe keeps a scale-to-zero compute awake, which the documentation says.
- **Health and lifecycle without siblings.** The pool offers `Ping(ctx) error`, the shape of a
  readiness check, and the application registers it; the project imports neither `daemon` nor
  `httpserver`. It owns no **Runner**, and the caller closes the pool. It retries no connection; a
  caller wraps `Connect` in a `resilience` policy when it wants one.
- **A transaction helper.** `InTx` commits when its function returns nil, rolls back on an error or
  a panic and re-raises the panic, and joins a failed rollback to the original error, but
  for one that a cancelled context left without a connection. It retries nothing and uses no
  savepoints.
- **Migrations are forward only.** A **Migration** is a file `<version>_<name>.sql` in an `fs.FS`
  the caller passes, the version a zero-padded integer. It runs in one transaction together with its
  **Migration ledger** entry, or, marked `-- migrate:no-transaction`, outside one and is recorded
  after it succeeds. There is no reverse Migration.
- **The ledger.** The **Migration ledger** is the table `vpg.migrations_ledger`: version, name, the
  SHA-256 of the file and the time it was applied. `vpg` is the schema the platform owns in a
  consumer's database; the runner creates it and always schema-qualifies, never relying on
  `search_path`. The schema name can be overridden; the table name cannot.
- **Refusals.** The runner applies nothing and reports when an applied Migration's file has a
  different checksum, when an applied version has no file, or when a pending file's version is below
  the highest applied one.
- **Concurrency.** A run holds a Postgres advisory lock on a direct connection for its whole
  length, so instances starting together serialise and the later ones find nothing pending. A
  failed Migration rolls back and stops the run; those before it stay applied.
- **State.** `Status` reports each known Migration as applied or pending, and any drift, takes no
  lock and writes nothing, and treats a missing ledger as every Migration pending. `Migrate` returns
  the Migrations it applied.
- **Testable without a database.** Reading and ordering the files, the checksums, planning and
  drift detection are pure and sit behind a ledger interface with an in-memory fake; only the
  executor needs Postgres. Tests that need a database are gated by environment variables and run in
  a job of `ci-test.yml` against Postgres and PgBouncer in transaction mode, which fails unless the
  expected tests report a pass, since a skipped test exits 0.

## Considered options

- **A package of `commons`.** pgx would reach every project that requires `commons`.
- **Migrations as a project of their own.** Its consumers need the same driver and the same direct
  connection configuration, so it would release in lockstep with `postgres` and give consumers a
  second version to track.
- **Wrapping golang-migrate or goose.** Each brings its own dependency graph and file conventions, a
  second driver layer beneath pgx, and none of the drift checks above.
- **Down migrations.** A rollback of production data is code that runs only in an emergency and is
  never exercised; a mistake is corrected by the next Migration.
- **Migrations written in Go.** They cannot be read as plain SQL and tie schema history to compiled code.
- **An ORM, or a query interface of our own.** It would add a module graph to consumers who write
  plain SQL, abstract the transaction and locking control the outbox needs, and stop a consumer
  attaching the tool they choose.
- **One URL serving both roles whichever it is.** A pooled URL alone would send the migration
  runner's session advisory lock through the pooler, where lock and unlock can land on different
  server connections.
- **One URL with the pooled host derived from it.** It works for one provider by rewriting the string.
- **A mode flag over one URL.** It cannot express two hosts and invites migrating through the pooler,
  where advisory locks and `SET` are unsafe.
- **`SimpleProtocol` for the pooled pool.** It sends parameters as text and loses type fidelity.
- **No lock, relying on the ledger's unique version.** Two runners both execute a Migration and one
  fails on the ledger insert after its DDL ran.
- **A lock table.** A crashed run leaves the lock behind; an advisory lock goes with its session.
- **Requiring `resilience` for connection retries, or shipping a Runner in `postgres`.** Each
  would put a sibling, and for the Runner `update`, `filelock` and `x/crypto`, into every consumer.
- **Testing the pooled path against plain Postgres.** It passes while the failure under a pooler
  goes undetected.

## Consequences

- **A new project needs its entries.** A component in `.lydite/components.yml`, a `gomod` entry in
  `.gt-repo.yaml` followed by `gt repo sync`, a `use` line in `go.work`, and an entry in
  vipengele/go-vanity's registry, merged after the project's `go.mod` is on `main` and before its
  first release (ADR-0047).
- **The CI job changes a shared file.** Editing `ci-test.yml` selects every project in the pull
  request that adds it.
- **pgx's transitive modules fall under the licence allowlist** of `.lydite/config.yml`.
