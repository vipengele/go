---
about: "postgres/migrate runs every Migration on one session: RESET ALL does not restore role, pg_has_role gives superusers every role, and the runner pins search_path for its own statements"
saw:
  - source/postgres/migrate/runner.go
  - source/postgres/migrate/pgledger.go
---

`resetSession` sends `SET SESSION AUTHORIZATION DEFAULT; RESET ALL; SET search_path = pg_catalog,
pg_temp` between Migrations and before each ledger entry (`source/postgres/migrate/runner.go`,
`resetSession`, `apply`). `RESET ALL` alone leaves `role` and `session_authorization` untouched
(both are `GUC_NO_RESET_ALL`); `SET SESSION AUTHORIZATION DEFAULT` restores both, including a role
set at connection time through a `role` or `options=-c role=` parameter
(`TestMigrationStartsAsTheStartupRole`). `DISCARD ALL` is unusable because it releases the session
advisory lock `Migrate` holds.

`verifyOwner` (`source/postgres/migrate/pgledger.go`) accepts a ledger schema or table only when its
owner is `current_user` (or `pg_database_owner` while `current_user` owns the database). It does not
use `pg_has_role`, which reports a superuser as a member of every role, nor `pg_auth_members`
membership, since any other member of a shared owner role could plant a trigger that fires as the
migrating role on every ledger INSERT. A group-owned ledger is reached by connecting with the role
set as a startup parameter.

The runner's own statements run under `search_path = pg_catalog, pg_temp` and a Migration's SQL
under the configured one (`RESET search_path` just before it in `apply`). Unqualified operators,
`now()` and the `text`/`timestamptz` column types are otherwise resolved through the search path,
and an `oid = regclass` comparison has no exact `pg_catalog` operator
(`TestRunnerStatementsAreNotCapturedThroughTheSearchPath`).
