package postgres

import (
	"context"
	"errors"
	"math"
	"net"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	pooledURL = "postgres://app:pooledsecret@pooler.example:6432/app?sslmode=disable"
	directURL = "postgres://app:directsecret@db.example:5432/app?sslmode=disable"
)

// assertConfigError fails unless err is a *ConfigError for role and field that holds no secret.
func assertConfigError(t *testing.T, err error, role Role, field string, secrets ...string) {
	t.Helper()

	var ce *ConfigError
	if !errors.As(err, &ce) {
		t.Fatalf("error = %v, want *ConfigError", err)
	}

	if ce.Role != role || ce.Field != field {
		t.Fatalf("error = %+v, want role %s and field %q", ce, role, field)
	}

	if !strings.Contains(err.Error(), role.String()) {
		t.Fatalf("error %q does not name the %s role", err, role)
	}

	for _, s := range secrets {
		if strings.Contains(err.Error(), s) {
			t.Fatalf("error %q contains %q", err, s)
		}
	}
}

func TestDirectAloneServesBothRoles(t *testing.T) {
	t.Parallel()

	cfg := Config{Direct: directURL}

	for _, role := range []Role{Pooled, Direct} {
		cc, err := cfg.ConnConfig(role)
		if err != nil {
			t.Fatalf("ConnConfig(%s) error = %v", role, err)
		}

		if cc.Host != "db.example" {
			t.Fatalf("ConnConfig(%s) host = %q, want the direct host", role, cc.Host)
		}
	}
}

func TestPooledServesOnlyThePooledRole(t *testing.T) {
	t.Parallel()

	cfg := Config{Pooled: pooledURL, Direct: directURL}

	cc, err := cfg.ConnConfig(Pooled)
	if err != nil || cc.Host != "pooler.example" {
		t.Fatalf("ConnConfig(pooled) = %v, %v, want the pooled host", cc, err)
	}

	cc, err = cfg.ConnConfig(Direct)
	if err != nil || cc.Host != "db.example" {
		t.Fatalf("ConnConfig(direct) = %v, %v, want the direct host", cc, err)
	}
}

func TestPooledAloneRefusesTheDirectRole(t *testing.T) {
	t.Parallel()

	cfg := Config{Pooled: pooledURL}

	if _, err := cfg.ConnConfig(Pooled); err != nil {
		t.Fatalf("ConnConfig(pooled) error = %v", err)
	}

	_, err := cfg.ConnConfig(Direct)
	assertConfigError(t, err, Direct, "Direct", pooledURL, "pooledsecret", "pooler.example")
}

func TestNoURLRefusesEveryRole(t *testing.T) {
	t.Parallel()

	for _, role := range []Role{Pooled, Direct} {
		_, err := Config{}.ConnConfig(role)
		assertConfigError(t, err, role, "Pooled, Direct")

		if !strings.Contains(err.Error(), "Pooled") || !strings.Contains(err.Error(), "Direct") {
			t.Fatalf("error %q does not name both URLs", err)
		}
	}
}

func TestUnknownRoleIsRefused(t *testing.T) {
	t.Parallel()

	_, err := Config{Direct: directURL}.ConnConfig(Role(0))
	assertConfigError(t, err, Role(0), "Role", directURL, "directsecret")
}

func TestEndpoint(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		cfg       Config
		role      Role
		wantField string
		wantURL   string
		errField  string
	}{
		"pooled over the pooled URL":  {Config{Pooled: pooledURL, Direct: directURL}, Pooled, "Pooled", pooledURL, ""},
		"pooled over the direct URL":  {Config{Direct: directURL}, Pooled, "Direct", directURL, ""},
		"direct over the direct URL":  {Config{Pooled: pooledURL, Direct: directURL}, Direct, "Direct", directURL, ""},
		"pooled with neither URL":     {Config{}, Pooled, "", "", "Pooled, Direct"},
		"direct with neither URL":     {Config{}, Direct, "", "", "Pooled, Direct"},
		"direct with the pooled only": {Config{Pooled: pooledURL}, Direct, "", "", "Direct"},
		"unknown role":                {Config{Pooled: pooledURL, Direct: directURL}, Role(0), "", "", "Role"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			field, url, err := tc.cfg.endpoint(tc.role)
			if field != tc.wantField || url != tc.wantURL {
				t.Fatalf("endpoint(%s) = %q, %q, want %q, %q", tc.role, field, url, tc.wantField, tc.wantURL)
			}

			if tc.errField == "" {
				if err != nil {
					t.Fatalf("endpoint(%s) error = %v", tc.role, err)
				}

				return
			}

			assertConfigError(t, err, tc.role, tc.errField, pooledURL, directURL, "pooledsecret", "directsecret")
		})
	}
}

func TestUnparsableURLIsNotInTheError(t *testing.T) {
	t.Parallel()

	for name, raw := range map[string]string{
		"bad port":           "postgres://app:hunter2secret@db.example:notaport/app",
		"bad host":           "postgres://app:hunter2secret@[::1/app",
		"bad escape":         "postgres://app:hunter2%zzsecret@db.example/app",
		"bad key value":      "host=db.example password=hunter2secret port=notaport",
		"unterminated quote": "host=db.example password='hunter2secret",
		"bad pool param":     "postgres://app:hunter2secret@db.example/app?pool_max_conns=x",
		"bad exec mode":      "postgres://app:hunter2secret@db.example/app?default_query_exec_mode=x",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := Config{Direct: raw}.ConnConfig(Direct)
			assertConfigError(t, err, Direct, "Direct", raw, "hunter2", "db.example")

			_, err = Config{Pooled: raw}.ConnConfig(Pooled)
			assertConfigError(t, err, Pooled, "Pooled", raw, "hunter2", "db.example")

			_, err = Config{Direct: raw}.poolConfig(Pooled)
			assertConfigError(t, err, Pooled, "Direct", raw, "hunter2", "db.example")
		})
	}
}

func TestQueryExecModeDefaultsByRole(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		cfg  Config
		role Role
		want pgx.QueryExecMode
	}{
		"pooled over the pooled URL": {Config{Pooled: pooledURL, Direct: directURL}, Pooled, pgx.QueryExecModeCacheDescribe},
		"pooled over the direct URL": {Config{Direct: directURL}, Pooled, pgx.QueryExecModeCacheDescribe},
		"direct":                     {Config{Direct: directURL}, Direct, pgx.QueryExecModeCacheStatement},
		"direct with the URL's mode": {
			Config{Direct: directURL + "&default_query_exec_mode=exec"}, Direct, pgx.QueryExecModeExec,
		},
		"pooled overridden": {
			Config{Pooled: pooledURL, PooledPool: PoolConfig{QueryExecMode: pgx.QueryExecModeExec}},
			Pooled, pgx.QueryExecModeExec,
		},
		"direct overridden": {
			Config{Direct: directURL, DirectPool: PoolConfig{QueryExecMode: pgx.QueryExecModeDescribeExec}},
			Direct, pgx.QueryExecModeDescribeExec,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cc, err := tc.cfg.ConnConfig(tc.role)
			if err != nil {
				t.Fatalf("ConnConfig error = %v", err)
			}

			if cc.DefaultQueryExecMode != tc.want {
				t.Fatalf("ConnConfig mode = %v, want %v", cc.DefaultQueryExecMode, tc.want)
			}

			pc, err := tc.cfg.poolConfig(tc.role)
			if err != nil {
				t.Fatalf("poolConfig error = %v", err)
			}

			if pc.ConnConfig.DefaultQueryExecMode != tc.want {
				t.Fatalf("poolConfig mode = %v, want %v", pc.ConnConfig.DefaultQueryExecMode, tc.want)
			}
		})
	}
}

func TestConnectTimeoutIsApplied(t *testing.T) {
	t.Parallel()

	cfg := Config{Direct: directURL + "&connect_timeout=7", DirectPool: PoolConfig{ConnectTimeout: 3 * time.Second}}

	cc, err := cfg.ConnConfig(Direct)
	if err != nil || cc.ConnectTimeout != 3*time.Second {
		t.Fatalf("ConnConfig = %v, %v, want a 3s connect timeout", cc, err)
	}

	cc, err = cfg.ConnConfig(Pooled)
	if err != nil || cc.ConnectTimeout != 7*time.Second {
		t.Fatalf("ConnConfig(pooled) = %v, %v, want the URL's 7s connect timeout", cc, err)
	}
}

func TestPoolDefaults(t *testing.T) {
	t.Parallel()

	url := directURL + "&pool_min_conns=3&pool_min_idle_conns=2&pool_max_conn_idle_time=1h&pool_max_conns=9"

	pc, err := Config{Direct: url}.poolConfig(Direct)
	if err != nil {
		t.Fatalf("poolConfig error = %v", err)
	}

	if pc.MinConns != 0 || pc.MinIdleConns != 0 {
		t.Fatalf("floor = %d, idle floor = %d, want 0 and 0", pc.MinConns, pc.MinIdleConns)
	}

	if want := int32(max(4, runtime.NumCPU())); pc.MaxConns != want {
		t.Fatalf("MaxConns = %d, want %d", pc.MaxConns, want)
	}

	if pc.MaxConnIdleTime != time.Minute {
		t.Fatalf("MaxConnIdleTime = %v, want 1m", pc.MaxConnIdleTime)
	}

	if pc.HealthCheckPeriod != time.Minute {
		t.Fatalf("HealthCheckPeriod = %v, want 1m", pc.HealthCheckPeriod)
	}
}

func TestPoolSettingsAreApplied(t *testing.T) {
	t.Parallel()

	cfg := Config{
		Direct: directURL,
		PooledPool: PoolConfig{
			MaxConns:          10,
			MinConns:          2,
			MaxConnIdleTime:   30 * time.Second,
			HealthCheckPeriod: 5 * time.Second,
		},
		DirectPool: PoolConfig{MaxConns: 3},
	}

	pc, err := cfg.poolConfig(Pooled)
	if err != nil {
		t.Fatalf("poolConfig(pooled) error = %v", err)
	}

	if pc.MaxConns != 10 || pc.MinConns != 2 || pc.MaxConnIdleTime != 30*time.Second ||
		pc.HealthCheckPeriod != 5*time.Second {
		t.Fatalf("pooled pool = max %d, min %d, idle %v, health %v",
			pc.MaxConns, pc.MinConns, pc.MaxConnIdleTime, pc.HealthCheckPeriod)
	}

	pc, err = cfg.poolConfig(Direct)
	if err != nil {
		t.Fatalf("poolConfig(direct) error = %v", err)
	}

	if pc.MaxConns != 3 || pc.MinConns != 0 || pc.MaxConnIdleTime != time.Minute {
		t.Fatalf("direct pool = max %d, min %d, idle %v", pc.MaxConns, pc.MinConns, pc.MaxConnIdleTime)
	}
}

func TestPoolSettingsAreValidated(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		pool  PoolConfig
		field string
	}{
		"negative MaxConns":          {PoolConfig{MaxConns: -1}, "MaxConns"},
		"negative MinConns":          {PoolConfig{MinConns: -1}, "MinConns"},
		"floor above ceiling":        {PoolConfig{MaxConns: 2, MinConns: 3}, "MinConns"},
		"floor above default":        {PoolConfig{MinConns: defaultMaxConns() + 1}, "MinConns"},
		"negative MaxConnIdleTime":   {PoolConfig{MaxConnIdleTime: -time.Second}, "MaxConnIdleTime"},
		"negative HealthCheckPeriod": {PoolConfig{HealthCheckPeriod: -time.Second}, "HealthCheckPeriod"},
		"negative ConnectTimeout":    {PoolConfig{ConnectTimeout: -time.Second}, "ConnectTimeout"},
		"unknown QueryExecMode":      {PoolConfig{QueryExecMode: pgx.QueryExecMode(99)}, "QueryExecMode"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := Config{Direct: directURL, DirectPool: tc.pool}.poolConfig(Direct)
			assertConfigError(t, err, Direct, "DirectPool."+tc.field, directURL, "directsecret")

			_, err = Config{Direct: directURL, PooledPool: tc.pool}.poolConfig(Pooled)
			assertConfigError(t, err, Pooled, "PooledPool."+tc.field, directURL, "directsecret")
		})
	}
}

func TestFloorAtTheDefaultCeilingIsAccepted(t *testing.T) {
	t.Parallel()

	pool := PoolConfig{MinConns: defaultMaxConns()}

	for _, cfg := range []Config{
		{Direct: directURL, DirectPool: pool, PooledPool: pool},
		{Direct: directURL + "&pool_max_conns=1", DirectPool: pool, PooledPool: pool},
	} {
		for _, role := range []Role{Pooled, Direct} {
			pc, err := cfg.poolConfig(role)
			if err != nil {
				t.Fatalf("poolConfig(%s) error = %v", role, err)
			}

			if pc.MinConns != defaultMaxConns() || pc.MaxConns != defaultMaxConns() {
				t.Fatalf("poolConfig(%s) = min %d, max %d, want both %d",
					role, pc.MinConns, pc.MaxConns, defaultMaxConns())
			}
		}
	}
}

func TestFloorAboveTheDefaultCeilingIsRefused(t *testing.T) {
	t.Parallel()

	pool := PoolConfig{MinConns: defaultMaxConns() + 1}
	cfg := Config{Direct: directURL, DirectPool: pool, PooledPool: pool}

	_, err := cfg.ConnConfig(Direct)
	assertConfigError(t, err, Direct, "DirectPool.MinConns", directURL, "directsecret")

	_, err = cfg.ConnConfig(Pooled)
	assertConfigError(t, err, Pooled, "PooledPool.MinConns", directURL, "directsecret")
}

func TestDefaultMaxConnsFor(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		cpus int
		want int32
	}{
		"one cpu":       {1, 4},
		"four cpus":     {4, 4},
		"five cpus":     {5, 5},
		"sixteen cpus":  {16, 16},
		"largest int32": {math.MaxInt32, math.MaxInt32},
	}

	if strconv.IntSize == 64 {
		// Held in a variable so the conversion is not a constant that overflows a 32-bit int.
		beyond := int64(math.MaxInt32)
		beyond++
		tests["beyond int32"] = struct {
			cpus int
			want int32
		}{int(beyond), math.MaxInt32}
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got := defaultMaxConnsFor(tc.cpus); got != tc.want {
				t.Fatalf("defaultMaxConnsFor(%d) = %d, want %d", tc.cpus, got, tc.want)
			}
		})
	}
}

func TestRoleString(t *testing.T) {
	t.Parallel()

	for role, want := range map[Role]string{Pooled: "pooled", Direct: "direct", Role(7): "Role(7)"} {
		if got := role.String(); got != want {
			t.Fatalf("Role(%d).String() = %q, want %q", int(role), got, want)
		}
	}
}

// TestConnectTimeoutReplacesTheDial checks that a role's connect timeout replaces the dial
// function the URL's connect_timeout installs with the DialContext of the dialer connectDialer
// builds for that timeout, and that no timeout leaves the very same dial function in place. It
// dials a loopback listener and reads the deadline the dial runs under, so a dialer built for any
// other timeout, or one the URL's connect_timeout caps, fails it. The no-timeout case installs a
// sentinel dial function and requires it to be the one left on the configuration.
func TestConnectTimeoutReplacesTheDial(t *testing.T) {
	t.Parallel()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen = %v", err)
	}

	t.Cleanup(func() { _ = ln.Close() })

	addr := ln.Addr().String()
	url := "postgres://app:directsecret@" + addr + "/app?sslmode=disable&connect_timeout=1"

	// dial runs the DialFunc of role's connection configuration against the listener, through a
	// connectDialer whose control hook records the deadline the dial runs under. It returns the
	// timeouts the dialers were built for and the recorded deadlines.
	dial := func(cfg Config) ([]time.Duration, []time.Time, time.Time) {
		var (
			built     []time.Duration
			deadlines []time.Time
		)

		wrap := func(d time.Duration) *net.Dialer {
			built = append(built, d)

			dialer := connectDialer(d)
			dialer.ControlContext = func(ctx context.Context, _, _ string, _ syscall.RawConn) error {
				deadline, ok := ctx.Deadline()
				if !ok {
					t.Errorf("dial context has no deadline")
				}

				deadlines = append(deadlines, deadline)

				return nil
			}

			return dialer
		}

		pc, err := cfg.poolConfigWith(Direct, wrap)
		if err != nil {
			t.Fatalf("poolConfigWith error = %v", err)
		}

		if pc.ConnConfig.DialFunc == nil {
			t.Fatalf("DialFunc is nil")
		}

		start := time.Now()

		conn, err := pc.ConnConfig.DialFunc(context.Background(), "tcp", addr)
		if err != nil {
			t.Fatalf("DialFunc error = %v", err)
		}

		_ = conn.Close()

		return built, deadlines, start
	}

	built, deadlines, start := dial(Config{Direct: url, DirectPool: PoolConfig{ConnectTimeout: 30 * time.Second}})

	if len(built) != 1 || built[0] != 30*time.Second {
		t.Fatalf("dialers built for %v, want [30s]", built)
	}

	if len(deadlines) != 1 {
		t.Fatalf("the built dialer ran %d times, want once", len(deadlines))
	}

	if got := deadlines[0].Sub(start); got <= 20*time.Second {
		t.Fatalf("dial deadline is %v after the start, want the 30s connect timeout", got)
	}

	cc, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatalf("ParseConfig = %v", err)
	}

	errKept := errors.New("the dial function already on the configuration ran")
	cc.DialFunc = func(context.Context, string, string) (net.Conn, error) { return nil, errKept }

	PoolConfig{}.applyConn(Direct, cc, func(d time.Duration) *net.Dialer {
		t.Errorf("a dialer was built for %v without a connect timeout", d)

		return connectDialer(d)
	})

	if _, err := cc.DialFunc(context.Background(), "tcp", addr); !errors.Is(err, errKept) {
		t.Fatalf("DialFunc error = %v, want the dial function already on the configuration", err)
	}

	kept, err := Config{Direct: url}.poolConfigWith(Direct, func(d time.Duration) *net.Dialer {
		t.Errorf("a dialer was built for %v without a connect timeout", d)

		return connectDialer(d)
	})
	if err != nil {
		t.Fatalf("poolConfigWith error = %v", err)
	}

	if kept.ConnConfig.DialFunc == nil {
		t.Fatalf("DialFunc is nil without a connect timeout")
	}

	if kept.ConnConfig.ConnectTimeout != time.Second {
		t.Fatalf("ConnectTimeout = %v, want the URL's 1s", kept.ConnConfig.ConnectTimeout)
	}
}

func TestDisabledCacheRefusesItsQueryExecMode(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		cfg   Config
		role  Role
		field string
		param string
	}{
		"pooled default with no description cache": {
			Config{Pooled: pooledURL + "&description_cache_capacity=0"}, Pooled, "PooledPool.QueryExecMode", "description_cache_capacity",
		},
		"pooled describe with no description cache": {
			Config{
				Pooled:     pooledURL + "&description_cache_capacity=0",
				PooledPool: PoolConfig{QueryExecMode: pgx.QueryExecModeCacheDescribe},
			}, Pooled, "PooledPool.QueryExecMode", "description_cache_capacity",
		},
		"pooled statement with no statement cache": {
			Config{
				Pooled:     pooledURL + "&statement_cache_capacity=0",
				PooledPool: PoolConfig{QueryExecMode: pgx.QueryExecModeCacheStatement},
			}, Pooled, "PooledPool.QueryExecMode", "statement_cache_capacity",
		},
		"direct default with no statement cache": {
			Config{Direct: directURL + "&statement_cache_capacity=0"}, Direct, "DirectPool.QueryExecMode", "statement_cache_capacity",
		},
		"pooled default with a negative description cache": {
			Config{Pooled: pooledURL + "&description_cache_capacity=-1"}, Pooled, "PooledPool.QueryExecMode", "description_cache_capacity",
		},
		"direct default with a negative statement cache": {
			Config{Direct: directURL + "&statement_cache_capacity=-1"}, Direct, "DirectPool.QueryExecMode", "statement_cache_capacity",
		},
		"pooled description cache above the limit": {
			Config{Pooled: pooledURL + "&description_cache_capacity=65537"}, Pooled, "Pooled", "description_cache_capacity",
		},
		"pooled statement cache above the limit": {
			Config{Pooled: pooledURL + "&statement_cache_capacity=65537"}, Pooled, "Pooled", "statement_cache_capacity",
		},
		"pooled role served by the direct URL with a cache above the limit": {
			Config{Direct: directURL + "&statement_cache_capacity=65537"}, Pooled, "Direct", "statement_cache_capacity",
		},
		"direct description cache above the limit": {
			Config{Direct: directURL + "&description_cache_capacity=65537"}, Direct, "Direct", "description_cache_capacity",
		},
		"direct exec with a statement cache above the limit": {
			Config{
				Direct:     directURL + "&statement_cache_capacity=65537",
				DirectPool: PoolConfig{QueryExecMode: pgx.QueryExecModeExec},
			}, Direct, "Direct", "statement_cache_capacity",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := tc.cfg.poolConfig(tc.role)
			assertConfigError(t, err, tc.role, tc.field, pooledURL, directURL, "pooledsecret", "directsecret", "example")
			assertReasonNames(t, err, tc.param)

			_, err = tc.cfg.ConnConfig(tc.role)
			assertConfigError(t, err, tc.role, tc.field, pooledURL, directURL, "pooledsecret", "directsecret", "example")
			assertReasonNames(t, err, tc.param)
		})
	}
}

// assertReasonNames fails unless err is a *ConfigError whose Reason names the URL parameter param,
// the only part of the refusal that tells a description cache from a statement cache.
func assertReasonNames(t *testing.T, err error, param string) {
	t.Helper()

	var ce *ConfigError
	if !errors.As(err, &ce) {
		t.Fatalf("error = %v, want a *ConfigError", err)
	}

	if !strings.Contains(ce.Reason, param) {
		t.Fatalf("Reason = %q, want it to name %s", ce.Reason, param)
	}
}

func TestDisabledCacheOfAnotherModeIsAccepted(t *testing.T) {
	t.Parallel()

	for name, cfg := range map[string]Config{
		"pooled exec with no caches": {
			Pooled:     pooledURL + "&description_cache_capacity=0&statement_cache_capacity=0",
			PooledPool: PoolConfig{QueryExecMode: pgx.QueryExecModeExec},
		},
		"pooled default with no statement cache": {Pooled: pooledURL + "&statement_cache_capacity=0"},
		"pooled caches at the limit": {
			Pooled: pooledURL + "&description_cache_capacity=65536&statement_cache_capacity=65536",
		},
		"direct caches at the limit": {
			Direct: directURL + "&description_cache_capacity=65536&statement_cache_capacity=65536",
		},
		"direct exec with no caches": {
			Direct:     directURL + "&description_cache_capacity=0&statement_cache_capacity=0",
			DirectPool: PoolConfig{QueryExecMode: pgx.QueryExecModeExec},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			role := Pooled
			if cfg.Pooled == "" {
				role = Direct
			}

			if _, err := cfg.poolConfig(role); err != nil {
				t.Fatalf("poolConfig error = %v", err)
			}
		})
	}
}

// A lookupCall is one call of a recording lookup: the host it was asked for, the deadline of its
// context and start, the time read once that deadline is read, so after the context was created.
type lookupCall struct {
	host     string
	start    time.Time
	deadline time.Time
	bounded  bool
}

// recordingLookup returns a lookup that sends each call to calls. With block it then waits until
// its context is done and returns the context's error; without it returns no address at once.
func recordingLookup(calls chan<- lookupCall, block bool) func(context.Context, string) ([]string, error) {
	return func(ctx context.Context, host string) ([]string, error) {
		deadline, bounded := ctx.Deadline()
		start := time.Now()
		calls <- lookupCall{host: host, start: start, deadline: deadline, bounded: bounded}

		if !block {
			return nil, nil
		}

		<-ctx.Done()

		return nil, ctx.Err()
	}
}

// assertDeadline fails unless call is a lookup of host whose context deadline is want after a time
// between before, read before the lookup was called, and call.start, read after its context was
// created. A context created with a timeout of want in that window has a deadline in
// [before+want, call.start+want], on the monotonic clock, so the bound needs no tolerance.
func assertDeadline(t *testing.T, call lookupCall, host string, before time.Time, want time.Duration) {
	t.Helper()

	if call.host != host {
		t.Fatalf("the original lookup received %q, want %q", call.host, host)
	}

	if !call.bounded {
		t.Fatalf("the lookup of %q has no deadline, want %v", host, want)
	}

	if lo, hi := before.Add(want), call.start.Add(want); call.deadline.Before(lo) || call.deadline.After(hi) {
		t.Fatalf("the lookup of %q has a deadline %v after the call and %v after its start, want %v",
			host, call.deadline.Sub(before), call.deadline.Sub(call.start), want)
	}
}

// lookupBoundedBy runs cc's lookup of host over a recording lookup that blocks, and fails unless
// it ends with context.DeadlineExceeded under a context whose deadline is want from the call. The
// caller's context expires only after lookupGuard, so an unbounded lookup fails rather than
// hanging the test; want stays below it.
func lookupBoundedBy(t *testing.T, cc *pgx.ConnConfig, calls <-chan lookupCall, host string, want time.Duration) {
	t.Helper()

	const lookupGuard = 5 * time.Second

	ctx, cancel := context.WithTimeout(context.Background(), lookupGuard)
	defer cancel()

	before := time.Now()

	_, err := cc.LookupFunc(ctx, host)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("LookupFunc error = %v, want context.DeadlineExceeded", err)
	}

	select {
	case call := <-calls:
		assertDeadline(t, call, host, before, want)
	default:
		t.Fatalf("the original lookup did not run")
	}
}

// noDialer fails the test when applyConn builds a dialer for a role with no connect timeout.
func noDialer(t *testing.T) func(time.Duration) *net.Dialer {
	t.Helper()

	return func(d time.Duration) *net.Dialer {
		t.Errorf("a dialer was built for %v without a connect timeout", d)

		return connectDialer(d)
	}
}

func TestConnectTimeoutBoundsTheLookup(t *testing.T) {
	t.Parallel()

	cc, err := pgx.ParseConfig(directURL)
	if err != nil {
		t.Fatalf("ParseConfig = %v", err)
	}

	calls := make(chan lookupCall, 1)
	cc.LookupFunc = recordingLookup(calls, true)

	PoolConfig{ConnectTimeout: 50 * time.Millisecond}.applyConn(Direct, cc, connectDialer)

	lookupBoundedBy(t, cc, calls, "db.example", 50*time.Millisecond)
}

func TestURLConnectTimeoutBoundsTheLookup(t *testing.T) {
	t.Parallel()

	cc, err := pgx.ParseConfig(directURL + "&connect_timeout=1")
	if err != nil {
		t.Fatalf("ParseConfig = %v", err)
	}

	calls := make(chan lookupCall, 1)
	cc.LookupFunc = recordingLookup(calls, true)

	PoolConfig{}.applyConn(Direct, cc, noDialer(t))

	lookupBoundedBy(t, cc, calls, "db.example", time.Second)
}

func TestConnectTimeoutOverridesTheURLForTheLookup(t *testing.T) {
	t.Parallel()

	cc, err := pgx.ParseConfig(directURL + "&connect_timeout=1")
	if err != nil {
		t.Fatalf("ParseConfig = %v", err)
	}

	calls := make(chan lookupCall, 1)
	cc.LookupFunc = recordingLookup(calls, true)

	PoolConfig{ConnectTimeout: 50 * time.Millisecond}.applyConn(Direct, cc, connectDialer)

	lookupBoundedBy(t, cc, calls, "db.example", 50*time.Millisecond)
}

func TestLookupWithoutAConnectTimeoutIsBoundedByPgxDefault(t *testing.T) {
	t.Parallel()

	// connect_timeout=0 in the URL is no timeout, and overrides any PGCONNECT_TIMEOUT the test
	// process inherits, which pgx reads as the URL's connect_timeout when the URL sets none.
	cc, err := pgx.ParseConfig(directURL + "&connect_timeout=0")
	if err != nil {
		t.Fatalf("ParseConfig = %v", err)
	}

	if cc.ConnectTimeout != 0 {
		t.Fatalf("ConnectTimeout = %v, want none from the URL", cc.ConnectTimeout)
	}

	calls := make(chan lookupCall, 1)
	cc.LookupFunc = recordingLookup(calls, false)

	PoolConfig{}.applyConn(Direct, cc, noDialer(t))

	before := time.Now()

	if _, err := cc.LookupFunc(context.Background(), "db.example"); err != nil {
		t.Fatalf("LookupFunc error = %v", err)
	}

	assertDeadline(t, <-calls, "db.example", before, defaultConnectTimeout)
}

// TestEachHostLookupIsBoundedFromItsOwnStart resolves a two-host URL the way pgx connects: every
// host is resolved, one after another, before the first dial, so a stalled lookup of the backup
// delays the dial of the primary by the connect timeout. The primary's lookup takes half the
// timeout, so a bound shared across the lookups leaves the backup's lookup only the other half
// and fails.
func TestEachHostLookupIsBoundedFromItsOwnStart(t *testing.T) {
	t.Parallel()

	const timeout = 200 * time.Millisecond

	cc, err := pgx.ParseConfig("postgres://app:secret@primary.example:5432,backup.example:5432/app?sslmode=disable")
	if err != nil {
		t.Fatalf("ParseConfig = %v", err)
	}

	calls := make(chan lookupCall, 2)
	primaryDone := make(chan time.Time, 1)
	instant := recordingLookup(calls, false)
	blocking := recordingLookup(calls, true)
	cc.LookupFunc = func(ctx context.Context, host string) ([]string, error) {
		if host == "primary.example" {
			_, _ = instant(ctx, host)
			time.Sleep(timeout / 2)
			primaryDone <- time.Now()

			return []string{"127.0.0.1"}, nil
		}

		return blocking(ctx, host)
	}

	PoolConfig{ConnectTimeout: timeout}.applyConn(Direct, cc, connectDialer)

	dialled := make(chan time.Time, 1)
	refused := errors.New("dial refused")
	cc.DialFunc = func(context.Context, string, string) (net.Conn, error) {
		dialled <- time.Now()

		return nil, refused
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	before := time.Now()

	if _, err := pgconn.ConnectConfig(ctx, &cc.Config); !errors.Is(err, refused) {
		t.Fatalf("ConnectConfig error = %v, want the refused dial", err)
	}

	primary, backup := <-calls, <-calls
	assertDeadline(t, primary, "primary.example", before, timeout)
	assertDeadline(t, backup, "backup.example", <-primaryDone, timeout)

	if gap := backup.deadline.Sub(primary.deadline); gap < timeout/2 {
		t.Fatalf("the backup's lookup expires %v after the primary's, want at least %v", gap, timeout/2)
	}

	if dial := <-dialled; dial.Before(backup.deadline) {
		t.Fatalf("the primary was dialled %v before the backup's lookup expired", backup.deadline.Sub(dial))
	}
}

func TestLookupTimeoutDefaultsToPgxBound(t *testing.T) {
	t.Parallel()

	for in, want := range map[time.Duration]time.Duration{
		0:               defaultConnectTimeout,
		3 * time.Second: 3 * time.Second,
	} {
		if got := lookupTimeout(in); got != want {
			t.Fatalf("lookupTimeout(%v) = %v, want %v", in, got, want)
		}
	}

	if defaultConnectTimeout != 2*time.Minute {
		t.Fatalf("defaultConnectTimeout = %v, want pgx's 2m", defaultConnectTimeout)
	}
}

func TestBoundedLookupWithoutALookupUsesTheResolver(t *testing.T) {
	t.Parallel()

	addrs, err := boundedLookup(nil, time.Second)(context.Background(), "127.0.0.1")
	if err != nil || len(addrs) != 1 || addrs[0] != "127.0.0.1" {
		t.Fatalf("lookup of 127.0.0.1 = %v, %v, want [127.0.0.1]", addrs, err)
	}
}
