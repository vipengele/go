package postgres

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Connect returns a pool for role over the URL that serves it, configured by the role's
// PoolConfig. The pool is the caller's, who closes it.
//
// With a floor of 0 Connect dials nothing and the pool dials only when a connection is acquired,
// so a configuration that cannot reach the database still returns a pool; a caller who wants to
// fail fast calls Ping. A floor above 0 makes the pool dial in the background to reach it. It
// fails with a *ConfigError when no URL serves role, the URL cannot be parsed or a setting is
// refused.
//
// An Option receives the pool configuration after the role's settings are validated and applied.
// The options in this package (WithQueryTracer) set only the tracer; an Option that changes pool
// settings bypasses the Config's validation.
func Connect(ctx context.Context, cfg Config, role Role, opts ...Option) (*pgxpool.Pool, error) {
	pc, err := cfg.poolConfig(role)
	if err != nil {
		return nil, err
	}

	for _, opt := range opts {
		opt(pc)
	}

	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		return nil, fmt.Errorf("postgres: %s role: create pool: %w", role, err)
	}

	cfg.logger().LogAttrs(ctx, slog.LevelDebug, "postgres: pool created",
		slog.String("role", role.String()),
		slog.Int("max_conns", int(pc.MaxConns)),
		slog.Int("min_conns", int(pc.MinConns)),
	)

	return pool, nil
}

// Option adjusts the pgxpool configuration Connect builds, after the role's settings are
// validated. An Option that changes pool settings bypasses the Config's validation.
type Option func(*pgxpool.Config)

// WithQueryTracer sets t as the tracer of every connection of the pool, so it sees each query,
// batch, copy, prepare and connect the pool runs. Without it the pool is untraced. The migration
// runner opens its own connection and is not traced.
func WithQueryTracer(t pgx.QueryTracer) Option {
	return func(pc *pgxpool.Config) {
		pc.ConnConfig.Tracer = t
	}
}

// poolConfig returns the pgxpool configuration of role: the URL that serves it, parsed, with the
// role's PoolConfig replacing the URL's pool_ parameters. The URL's pool_min_idle_conns is
// replaced by 0, so MinConns alone sets the floor.
func (c Config) poolConfig(role Role) (*pgxpool.Config, error) {
	return c.poolConfigWith(role, connectDialer)
}

// poolConfigWith is poolConfig with newDialer building the dialer of a role's ConnectTimeout.
func (c Config) poolConfigWith(role Role, newDialer func(time.Duration) *net.Dialer) (*pgxpool.Config, error) {
	field, url, err := c.endpoint(role)
	if err != nil {
		return nil, err
	}

	p := c.pool(role)
	if err := p.validate(role); err != nil {
		return nil, err
	}

	pc, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, unparsable(role, field)
	}

	p.applyConn(role, pc.ConnConfig, newDialer)

	if err := checkCache(role, field, pc.ConnConfig); err != nil {
		return nil, err
	}

	if p.MaxConns > 0 {
		pc.MaxConns = p.MaxConns
	} else {
		pc.MaxConns = defaultMaxConns()
	}

	if p.MinConns > pc.MaxConns {
		return nil, &ConfigError{
			Role:   role,
			Field:  poolField(role) + ".MinConns",
			Reason: "is above the default MaxConns",
		}
	}

	pc.MinConns = p.MinConns
	pc.MinIdleConns = 0

	pc.MaxConnIdleTime = defaultMaxConnIdleTime
	if p.MaxConnIdleTime > 0 {
		pc.MaxConnIdleTime = p.MaxConnIdleTime
	}

	pc.HealthCheckPeriod = defaultHealthCheckPeriod
	if p.HealthCheckPeriod > 0 {
		pc.HealthCheckPeriod = p.HealthCheckPeriod
	}

	return pc, nil
}

// maxCacheCapacity is the largest description or statement cache capacity, in entries per
// connection, a URL may set. pgx builds an LRU cache for every positive capacity whatever the
// query exec mode and uses the capacity as an allocation hint, so a huge value allocates eagerly
// on each connection.
const maxCacheCapacity = 1 << 16

// checkCache refuses a cache capacity above maxCacheCapacity, and a query exec mode whose cache
// the URL disables. pgx allocates a cache only for a capacity above zero, so a capacity of zero or
// below lets Connect and Ping succeed and each later query fail. A capacity above the limit is the
// URL's setting whatever the mode, so its refusal names field, the endpoint holding the URL; a
// disabled cache is refused against the role's QueryExecMode.
func checkCache(role Role, field string, cc *pgx.ConnConfig) error {
	disabled := func(cache, param string) error {
		return &ConfigError{
			Role:   role,
			Field:  poolField(role) + ".QueryExecMode",
			Reason: "needs a " + cache + " cache, and the URL sets " + param + " to 0 or below",
		}
	}

	tooLarge := func(param string) error {
		return &ConfigError{
			Role:   role,
			Field:  field,
			Reason: param + " is above the limit of " + strconv.Itoa(maxCacheCapacity) + " entries",
		}
	}

	switch {
	case cc.DescriptionCacheCapacity > maxCacheCapacity:
		return tooLarge("description_cache_capacity")
	case cc.StatementCacheCapacity > maxCacheCapacity:
		return tooLarge("statement_cache_capacity")
	case cc.DefaultQueryExecMode == pgx.QueryExecModeCacheDescribe && cc.DescriptionCacheCapacity <= 0:
		return disabled("description", "description_cache_capacity")
	case cc.DefaultQueryExecMode == pgx.QueryExecModeCacheStatement && cc.StatementCacheCapacity <= 0:
		return disabled("statement", "statement_cache_capacity")
	}

	return nil
}
