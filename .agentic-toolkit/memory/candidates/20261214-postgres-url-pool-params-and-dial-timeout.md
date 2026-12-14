---
about: "postgres resolves a role's pool through pgxpool.ParseConfig and overrides the URL's pool_ parameters, MinIdleConns and dial function, so a URL can neither raise the pool floor nor cap a larger ConnectTimeout"
saw:
  - source/postgres/connect.go
  - source/postgres/config.go
---

`Config.poolConfigWith` parses the role's URL with `pgxpool.ParseConfig` (never `pgx.ParseConfig`,
which would send a `pool_*` parameter to the server as a startup parameter) and then replaces
`MaxConns`, `MinConns`, `MinIdleConns` (forced to 0), `MaxConnIdleTime` and `HealthCheckPeriod`
with the role's `PoolConfig`. Without that, `pool_min_conns` in a URL raises the floor that a
`MinConns` of 0 guarantees, and a scale-to-zero database never sleeps
(`source/postgres/connect.go`, `poolConfigWith`).

pgx's `ParseConfig` also installs a dial function bounded by the URL's `connect_timeout` (or
`PGCONNECT_TIMEOUT`). `applyConn` therefore replaces `cc.DialFunc` whenever the role sets
`ConnectTimeout`; setting only `cc.ConnectTimeout` leaves an override larger than the URL's value
capped at the URL's value for the TCP dial (`source/postgres/config.go`, `applyConn`,
`connectDialer`; `TestConnectTimeoutReplacesTheDial` reads the deadline the dialer puts on its
`ControlContext`, since every `(*net.Dialer).DialContext` method value shares one code pointer).
