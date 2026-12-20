// Package postgres gives a service connections to a Postgres database over pgx.
//
// A database has two endpoints, the pooled one, reached through a connection pooler that shares
// server connections between clients, and the direct one, which gives each client its own server
// connection. The pooled endpoint carries application traffic; the direct endpoint carries what
// needs a real session. A pool is a *pgxpool.Pool, which the caller owns and closes.
//
// # Roles
//
// A Role is what a pool is for. Pooled is application traffic, served by the Config's Pooled URL.
// Direct is work that needs a real session, such as a session advisory lock, served only by the
// Direct URL. The fallback runs one way: when Pooled is empty the Direct URL serves the pooled
// role too, and a Pooled URL alone never serves the direct role, which fails with a *ConfigError.
// Connect returns the pool of one role, sized by that role's PoolConfig, and Config.ConnConfig
// returns the connection configuration the role's pool dials with. Connect takes Options after
// the role: WithQueryTracer sets a pgx.QueryTracer on every connection of the pool, and without it
// the pool is untraced.
//
// # Scale to zero
//
// The floor MinConns is 0 unless set, and 0 is valid: the pool dials only when a connection is
// acquired, and it closes a connection above the floor once it has idled for MaxConnIdleTime, one
// minute unless set. An idle pool then holds no connection and a scale-to-zero database can
// sleep. A floor above 0 makes the pool dial in the background to reach it, which keeps the
// database awake.
//
// pool.Stat() reports pool telemetry, the connections held and the acquires made, and says nothing
// about whether the database is reachable: at a floor of 0 a cold pool for a reachable database
// and a pool for an unreachable one have the same counters. Reachability comes from Ping, under
// Readiness.
//
// # Readiness
//
// A service that registers a readiness check uses (*pgxpool.Pool).Ping, which acquires a
// connection and pings the server. Connect dials nothing at a floor of 0, so a pool for an
// unreachable database is returned without error; Ping is where that surfaces. A readiness check
// calls Ping with a context that has a deadline (context.WithTimeout), so Ping returns promptly
// when the database is slow or unreachable. That deadline does not reach the connection Ping
// starts: the pool resolves the hostname and dials in a background constructor, bounded by the
// role's ConnectTimeout (the URL's connect_timeout, or pgx's two minutes, when it is zero), and
// that connection holds its pool slot until it finishes.
//
// A multi-host URL has one entry per host, and sslmode=prefer and allow add a second entry per
// host, TLS and plaintext, each resolved separately. pgx resolves every entry, one after another,
// before the first dial, each lookup bounded by ConnectTimeout, so a host is looked up twice under
// prefer or allow, and a stalled lookup of a backup host delays the connection to a healthy
// primary by up to 2 x ConnectTimeout, one per stalled entry. Each entry then yields one attempt
// per address its lookup returns, and an attempt gets a fresh ConnectTimeout unless it targets the
// same address as the attempt before it: the TLS and plaintext attempts of sslmode=prefer at a
// single-address host share one deadline, while a host resolving to N addresses takes up to N dial
// deadlines, 2N under sslmode=prefer and allow, where prefer runs the TLS attempts at the host's
// addresses before the plaintext ones and allow runs the plaintext ones first, and
// target_session_attrs=prefer-standby adds one more. A construction can therefore hold its pool
// slot for up to the lookups plus the dial deadlines times ConnectTimeout.
//
// Each Ping wakes a scale-to-zero compute, so the probe interval decides how long the database
// stays awake. Probe rarely, or keep database reachability out of readiness when the service can
// start without it.
//
// # TLS
//
// The library passes the connection string to pgx unchanged, and pgx selects each TLS setting
// from the connection string, then a service file (PGSERVICE or service=), then the PG*
// environment variables (PGSSLMODE, PGSSLROOTCERT and others), then its defaults. A URL that names
// no sslmode therefore inherits PGSSLMODE or the service file's setting, so an inherited
// sslmode=disable applies silently, unless an inherited sslrootcert=system forces verify-full.
// Only when none of them sets sslmode does pgx follow libpq and use prefer, which accepts an
// unverified server certificate and falls back to plaintext when the server does not offer TLS.
// Within a URL the last sslmode wins, and the query parameter ssl=true, pgx's alias for
// sslmode=require, replaces an earlier sslmode when it follows it. A URL parameter that is present
// but empty (sslmode=) still replaces PGSSLMODE and the service file's value, and pgx then uses
// prefer.
//
// From the selected settings pgx then derives the effective policy. sslrootcert=system, from the
// URL, the service file or PGSSLROOTCERT, forces verify-full whatever sslmode says, disable
// included. sslnegotiation=direct turns prefer into require. require with an sslrootcert behaves
// as verify-ca, and pgx takes an sslrootcert from the user's default root.crt
// (~/.postgresql/root.crt, %APPDATA%\postgresql\root.crt on Windows) when that file exists. These
// rules apply to TCP hosts: for a host that is a Unix-domain socket directory pgx, like libpq,
// ignores every TLS setting, sslrootcert=system included, and connects without TLS.
//
// A remote endpoint's URL carries exactly one sslmode=verify-full, with a value and no ssl
// parameter, which overrides an inherited PGSSLMODE, with sslrootcert or the system roots trusting
// the server's CA. sslmode=disable is for loopback test databases only.
//
// # Transactions
//
// InTx runs a function in a transaction on a pool or a connection. It commits when the function
// returns nil and rolls back when it returns an error or panics. It retries nothing and uses no
// savepoints.
//
// # sqlc and ORMs
//
// pgx's own interfaces are the ones sqlc generates for with its pgx/v5 driver, which takes the
// pool directly. A library built on database/sql attaches through stdlib.OpenDBFromPool from
// github.com/jackc/pgx/v5/stdlib, which wraps the pool in a *sql.DB that borrows its connections.
// The pool stays the caller's: closing the *sql.DB does not close it.
package postgres
