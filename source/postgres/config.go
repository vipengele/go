package postgres

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net"
	"runtime"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// defaultMaxConnIdleTime is how long a connection stays idle in a pool before it is closed, so an
// idle pool holds no connection and a scale-to-zero database can sleep.
const defaultMaxConnIdleTime = time.Minute

// defaultConnectTimeout is pgx's own bound on a pool's connection when neither the role nor the URL
// sets a connect timeout.
const defaultConnectTimeout = 2 * time.Minute

// defaultHealthCheckPeriod is pgx's own default period of a pool's health check.
const defaultHealthCheckPeriod = time.Minute

// defaultMaxConns is pgx's own default ceiling of a pool on this host: the larger of 4 and the
// number of CPUs.
func defaultMaxConns() int32 {
	return defaultMaxConnsFor(runtime.NumCPU())
}

// defaultMaxConnsFor is the larger of 4 and cpus, capped at the largest int32 so the conversion
// cannot overflow.
func defaultMaxConnsFor(cpus int) int32 {
	return int32(min(max(4, cpus), math.MaxInt32))
}

// A Role is what a pool is for, and it decides the endpoint the pool reaches.
type Role int

const (
	// Pooled is the role of application traffic. It is served by the Pooled URL, through a
	// connection pooler that may run consecutive statements on different server connections, or
	// by the Direct URL when no Pooled URL is set.
	Pooled Role = iota + 1

	// Direct is the role of work that needs a real session, such as a session advisory lock. Only
	// the Direct URL serves it, so it never runs through a pooler.
	Direct
)

// String returns the name of the role, "pooled" or "direct".
func (r Role) String() string {
	switch r {
	case Pooled:
		return "pooled"
	case Direct:
		return "direct"
	default:
		return fmt.Sprintf("Role(%d)", int(r))
	}
}

// Config says how to reach a database and how to size the pool of each role. Its zero value holds
// no URL, so every role fails until one is set; every other zero field takes the default
// documented on it.
type Config struct {
	// Pooled is the connection string of the pooled endpoint. It serves only the pooled role.
	Pooled string

	// Direct is the connection string of the direct endpoint. It serves the direct role, and the
	// pooled role when Pooled is empty.
	Direct string

	// PooledPool configures the pool of the pooled role, whichever URL serves it.
	PooledPool PoolConfig

	// DirectPool configures the pool of the direct role.
	DirectPool PoolConfig

	// Logger receives what Connect reports. Nil discards it.
	Logger *slog.Logger
}

// PoolConfig configures the pool of one role. Its fields replace the URL's matching pool_
// parameters, and a zero field takes the default documented on it. A negative value is refused.
type PoolConfig struct {
	// MaxConns is the most connections the pool holds. Zero is pgx's default, the larger of 4 and
	// the number of CPUs.
	MaxConns int32

	// MinConns is the floor the pool keeps open, and 0 is a valid floor: the pool then dials only
	// when a connection is acquired and holds none once they have idled out. A floor above 0 makes
	// the pool dial in the background to reach it. It is at most MaxConns.
	MinConns int32

	// MaxConnIdleTime is how long a connection above the floor stays idle before the pool closes
	// it. Zero is one minute.
	MaxConnIdleTime time.Duration

	// HealthCheckPeriod is how often the pool closes connections that have idled out or outlived
	// their lifetime. Zero is pgx's default, one minute.
	HealthCheckPeriod time.Duration

	// ConnectTimeout bounds the connection to each resolved address: the TCP dial, TLS and
	// startup. The same bound limits hostname resolution, which runs in the pool's background
	// constructor and not on the context of the Ping or Acquire call. A multi-host URL has one
	// entry per host, and sslmode=prefer and allow add a second entry per host, TLS and plaintext,
	// each resolved separately. pgx resolves every entry, one after another, before the first
	// dial, each lookup bounded by ConnectTimeout, so a host is looked up twice under prefer or
	// allow, and a stalled lookup of a backup host delays the connection to a healthy primary by
	// up to 2 x ConnectTimeout, one per stalled entry. Each entry then yields one attempt per
	// address its lookup returns, and an attempt gets a fresh ConnectTimeout unless it targets
	// the same address as the attempt before it, so the TLS and plaintext attempts of
	// sslmode=prefer at a single-address host share one deadline. A host resolving to N addresses
	// takes up to N dial deadlines, 2N under sslmode=prefer and allow, where prefer runs the TLS
	// attempts at the host's addresses before the plaintext ones and allow runs the plaintext
	// ones first, and target_session_attrs=prefer-standby adds one more. A construction can
	// therefore hold its pool slot for up to the lookups plus the dial deadlines times
	// ConnectTimeout. A caller's deadline makes Ping or Acquire return, but does not stop a
	// construction already started, which holds its pool slot until the lookups and the dials
	// finish. Zero keeps the URL's connect_timeout, and with none the pool bounds each at pgx's two
	// minutes.
	ConnectTimeout time.Duration

	// QueryExecMode is how a query is sent. Zero is the role's default: QueryExecModeCacheDescribe
	// for the pooled role, which holds no named prepared statement on the server connection, and
	// for the direct role the mode the URL names, pgx's QueryExecModeCacheStatement when it names
	// none. A mode that needs a cache the URL disables is refused: QueryExecModeCacheDescribe with
	// description_cache_capacity=0 or below, QueryExecModeCacheStatement with
	// statement_cache_capacity=0 or below. Either capacity above 65536 entries per connection is
	// refused whatever the mode, since pgx allocates a cache of that size on every connection.
	QueryExecMode pgx.QueryExecMode
}

// A ConfigError is a configuration that cannot give a pool for a role. It names the role and the
// setting and never holds a URL, which can carry a password. A caller matches it with errors.As,
// also when it is wrapped.
type ConfigError struct {
	// Role is the role that was asked for.
	Role Role

	// Field names the setting that is wrong, such as "Direct" or "PooledPool.MinConns".
	Field string

	// Reason says why the setting is refused.
	Reason string
}

// Error describes the refused setting.
func (e *ConfigError) Error() string {
	return fmt.Sprintf("postgres: %s role: %s: %s", e.Role, e.Field, e.Reason)
}

// ConnConfig returns the connection configuration of role: the URL that serves it, parsed, with
// the role's ConnectTimeout and QueryExecMode applied. It is the configuration each connection of
// the role's pool is dialled with, so the URL's pool_ parameters are read as pool settings and
// never sent to the server. It fails with a *ConfigError when no URL serves role, the URL cannot
// be parsed or a setting of the role's PoolConfig is refused.
func (c Config) ConnConfig(role Role) (*pgx.ConnConfig, error) {
	pc, err := c.poolConfig(role)
	if err != nil {
		return nil, err
	}

	return pc.ConnConfig, nil
}

// endpoint returns the name of the field holding the URL that serves role, and the URL. The
// fallback runs one way: Direct serves the pooled role when Pooled is empty, and Pooled never
// serves the direct role.
func (c Config) endpoint(role Role) (string, string, error) {
	switch role {
	case Pooled:
		switch {
		case c.Pooled != "":
			return "Pooled", c.Pooled, nil
		case c.Direct != "":
			return "Direct", c.Direct, nil
		default:
			return "", "", &ConfigError{Role: role, Field: "Pooled, Direct", Reason: "neither URL is set"}
		}
	case Direct:
		switch {
		case c.Direct != "":
			return "Direct", c.Direct, nil
		case c.Pooled != "":
			return "", "", &ConfigError{
				Role:   role,
				Field:  "Direct",
				Reason: "not set, and the Pooled URL does not serve the direct role",
			}
		default:
			return "", "", &ConfigError{Role: role, Field: "Pooled, Direct", Reason: "neither URL is set"}
		}
	default:
		return "", "", &ConfigError{Role: role, Field: "Role", Reason: "unknown role"}
	}
}

// pool returns the pool configuration of role.
func (c Config) pool(role Role) PoolConfig {
	if role == Direct {
		return c.DirectPool
	}

	return c.PooledPool
}

// poolField returns the name of the Config field holding the pool configuration of role.
func poolField(role Role) string {
	if role == Direct {
		return "DirectPool"
	}

	return "PooledPool"
}

// logger returns the Logger, or one that discards everything when it is nil.
func (c Config) logger() *slog.Logger {
	if c.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}

	return c.Logger
}

// validate refuses a negative setting and a floor above the ceiling.
func (p PoolConfig) validate(role Role) error {
	refuse := func(name, reason string) error {
		return &ConfigError{Role: role, Field: poolField(role) + "." + name, Reason: reason}
	}

	switch {
	case p.MaxConns < 0:
		return refuse("MaxConns", "is negative")
	case p.MinConns < 0:
		return refuse("MinConns", "is negative")
	case p.MaxConns > 0 && p.MinConns > p.MaxConns:
		return refuse("MinConns", "is above MaxConns")
	case p.MaxConnIdleTime < 0:
		return refuse("MaxConnIdleTime", "is negative")
	case p.HealthCheckPeriod < 0:
		return refuse("HealthCheckPeriod", "is negative")
	case p.ConnectTimeout < 0:
		return refuse("ConnectTimeout", "is negative")
	case p.QueryExecMode < 0 || p.QueryExecMode > pgx.QueryExecModeSimpleProtocol:
		return refuse("QueryExecMode", "is not a pgx query exec mode")
	}

	return nil
}

// connectDialer returns a dialer whose TCP dial is bounded by timeout alone.
func connectDialer(timeout time.Duration) *net.Dialer {
	return &net.Dialer{Timeout: timeout}
}

// applyConn sets the role's ConnectTimeout and QueryExecMode on cc. A connect timeout also
// replaces cc.DialFunc with the DialContext of the dialer newDialer builds for it, since pgx
// bounds the TCP dial by a connect_timeout in the URL and the environment, which would otherwise
// cap an override larger than it. cc.LookupFunc is always bounded by the effective connect
// timeout, since pgx resolves the hostname before its connect timeout applies, on a pool
// constructor context that carries no cancellation of the caller's.
func (p PoolConfig) applyConn(role Role, cc *pgx.ConnConfig, newDialer func(time.Duration) *net.Dialer) {
	if p.ConnectTimeout > 0 {
		cc.ConnectTimeout = p.ConnectTimeout
		cc.DialFunc = newDialer(p.ConnectTimeout).DialContext
	}

	cc.LookupFunc = boundedLookup(cc.LookupFunc, lookupTimeout(cc.ConnectTimeout))

	switch {
	case p.QueryExecMode != 0:
		cc.DefaultQueryExecMode = p.QueryExecMode
	case role == Pooled:
		cc.DefaultQueryExecMode = pgx.QueryExecModeCacheDescribe
	}
}

// lookupTimeout returns the bound of a hostname resolution: the connect timeout in effect, or
// pgx's two-minute default when none is set.
func lookupTimeout(connectTimeout time.Duration) time.Duration {
	if connectTimeout > 0 {
		return connectTimeout
	}

	return defaultConnectTimeout
}

// boundedLookup returns a lookup that runs lookup, or the default resolver's when it is nil, under
// a context that expires after timeout.
func boundedLookup(lookup pgconn.LookupFunc, timeout time.Duration) pgconn.LookupFunc {
	if lookup == nil {
		lookup = net.DefaultResolver.LookupHost
	}

	return func(ctx context.Context, host string) ([]string, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		return lookup(ctx, host)
	}
}

// unparsable is the refusal of a URL that cannot be parsed. pgx's parse error is dropped, since
// its text and its fields can hold the URL and its password.
func unparsable(role Role, field string) error {
	return &ConfigError{Role: role, Field: field, Reason: "is not a valid connection string"}
}
