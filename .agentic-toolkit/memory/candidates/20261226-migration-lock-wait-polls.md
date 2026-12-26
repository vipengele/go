---
about: "the Migration runner polls pg_try_advisory_lock because a session blocked in pg_advisory_lock holds a snapshot"
saw:
  - source/postgres/migrate/runner.go
  - source/postgres/migrate/runner_session_test.go
---

`Runner.lock` (source/postgres/migrate/runner.go) waits by trying `pg_try_advisory_lock` every `lockPollInterval`.
A statement blocked in `pg_advisory_lock` keeps its snapshot, and `CREATE INDEX CONCURRENTLY` in the run holding the
lock waits for every older snapshot, so the two deadlock (40P01) and the index can be left invalid. Between two tries
the waiting session holds no snapshot. `TestMigrateBuildsAnIndexConcurrentlyWhileAnotherRunWaits`
(source/postgres/migrate/runner_session_test.go) fails with 40P01 against a blocking wait.

It follows that `lock_timeout` and `statement_timeout` do not end the wait; only the context does, as the doc comment of
`Runner.Migrate` says.
