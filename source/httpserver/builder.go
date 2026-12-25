package httpserver

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/securityctx"
	"go.vipengele.org/host"
)

// Timeouts are the timeouts of the server Build builds, each set on the http.Server field of the
// same name: ReadHeader on ReadHeaderTimeout, Read on ReadTimeout, Write on WriteTimeout and Idle
// on IdleTimeout. A zero field keeps the default.
type Timeouts struct {
	ReadHeader time.Duration
	Read       time.Duration
	Write      time.Duration
	Idle       time.Duration
}

// Builder configures the *http.Server that Build returns. Every method returns the Builder, so
// calls chain. A method given a value it rejects records the error, and from then on every method
// is a no-op, a valid value included, and Build returns that first error.
//
// A Builder is not safe for concurrent use. Build may be called more than once; each call returns
// a fresh server that shares no mutable state with another: each has its own handler chain, lists
// and *tls.Config, as TLS describes. The callbacks and other reference values a *tls.Config holds
// are shared, and stay the caller's. A Builder that HostedBy has been called on is built once per
// Host.
type Builder struct {
	handler      http.Handler
	err          error
	logger       *logging.Logger
	loggerSet    bool
	hostedBy     *host.Host
	addr         string
	tls          *tls.Config
	hosts        []string
	origins      []string
	openPaths    []string
	handlers     []ErrorHandler
	authFactory  func(*Binding) Authenticator
	timeouts     Timeouts
	maxBodyBytes int64
	cacheControl string
	cors         *CORSOptions
}

// New returns a Builder of a server that serves handler behind the middleware of this package. A
// nil handler is reported by Build as ErrNilHandler. A handler that implements ServerConfigurer
// configures the server at Build.
func New(handler http.Handler) *Builder {
	return &Builder{
		handler: handler,
		logger:  logging.Discard(),
		timeouts: Timeouts{
			ReadHeader: DefaultReadHeaderTimeout,
			Read:       DefaultReadTimeout,
			Write:      DefaultWriteTimeout,
			Idle:       DefaultIdleTimeout,
		},
		maxBodyBytes: DefaultMaxBodyBytes,
		cacheControl: "no-store",
	}
}

// fail records err as the Builder's error unless one is recorded already.
func (b *Builder) fail(err error) *Builder {
	if b.err == nil {
		b.err = err
	}
	return b
}

// Logger sets the logger of the server and of every middleware Build installs. Without it they
// log nowhere, or, on a Builder HostedBy has been called on, to the Host's logger. A nil logger is
// an error.
func (b *Builder) Logger(logger *logging.Logger) *Builder {
	if b.err != nil {
		return b
	}
	if logger == nil {
		return b.fail(errors.New("httpserver: nil logger"))
	}
	b.logger = logger
	b.loggerSet = true
	return b
}

// HostedBy has Build add the server to h, as NewService(srv), so h starts it, drains it and stops
// it. The drain has the grace period of h, which all its members share. A nil h is an error, and a
// later HostedBy replaces h. Serve is an error on such a Builder.
//
// Without Logger, the server logs to h.Logger() as it is when Build is called. That is the logger
// of the step given to h.ConfigureLogging only once the step has returned, so call Build inside an
// h.Configure step, which Run calls after it. Before Run it is the logger of host.WithLogger, or
// else logging.Default(). Configuration stays the application's: it reads it with host.Config and
// passes the values to the Builder.
//
// Build adds the server before Run, from a Configure step, or while a Task of h runs, as Host.Add
// describes; adding to a running h with no Task running stops it with host.ErrLateAdd.
//
// Every Build adds a Service named "http", and the names of a Host's members are unique, so build
// such a Builder once per Host. Build a second server, or one that belongs in a host.Group, without
// HostedBy, and add it with NewService, naming it with WithName.
func (b *Builder) HostedBy(h *host.Host) *Builder {
	if b.err != nil {
		return b
	}
	if h == nil {
		return b.fail(errors.New("httpserver: nil host"))
	}
	b.hostedBy = h
	return b
}

// Addr sets the address the server listens on, the http.Server Addr. Without it the address is
// empty, which ListenAndServe binds as ":http", every interface.
func (b *Builder) Addr(addr string) *Builder {
	if b.err != nil {
		return b
	}
	b.addr = addr
	return b
}

// TLS sets the TLSConfig of the server to a clone of cfg, its MinVersion raised to TLS 1.2 when
// lower; cfg itself is never changed. The clone is taken when TLS is called, and every Build
// clones it again, so each server has its own *tls.Config with its own NextProtos, CipherSuites,
// CurvePreferences and Certificates slices, its own ClientCAs and RootCAs pools and its own
// NameToCertificate map, every entry of which points into storage the server owns: at an element
// of its own Certificates, or at its own copy of a certificate held outside them. Every other
// reference value cfg holds is shared between the servers and stays owned by the caller: the
// callbacks such as GetCertificate and VerifyPeerCertificate, the private keys and leaf
// certificates inside Certificates and those NameToCertificate copies, KeyLogWriter, session
// caches, session ticket keys and the session state behind WrapSession and UnwrapSession.
//
// When cfg has a GetConfigForClient, the server calls a wrapper of it on every handshake: a
// non-nil config the callback returns with no error is shallow-cloned with Config.Clone and served
// with its MinVersion raised to TLS 1.2 when lower, so the floor holds for it too. The callback's
// own config is never changed, but its slices, pools and maps are shared with the served clone and
// stay the callback's. An error from the callback is returned as it is, with a nil config.
//
// A resumed handshake does not run VerifyPeerCertificate. How session tickets are issued and
// accepted, by the session ticket keys, WrapSession and UnwrapSession of cfg and of each config
// GetConfigForClient returns, follows crypto/tls and is the caller's: a config that sets no keys of
// its own uses the ones crypto/tls selects for it, and servers built from one Builder, or configs
// GetConfigForClient returns, can resume each other's sessions. Servers and configs with different
// client-authorisation policies therefore enforce them in VerifyConnection, keep their ticket keys
// and session state apart, or set SessionTicketsDisabled on each.
//
// A nil cfg is an error. The server must be served with ServeTLS or ListenAndServeTLS, whose empty
// file arguments take the certificate from cfg; Serve and ListenAndServe serve plain HTTP whatever
// TLSConfig holds. Build does not check that cfg holds a certificate.
func (b *Builder) TLS(cfg *tls.Config) *Builder {
	if b.err != nil {
		return b
	}
	if cfg == nil {
		return b.fail(errors.New("httpserver: nil tls config"))
	}
	clone := cloneTLS(cfg)
	clone.MinVersion = max(clone.MinVersion, tls.VersionTLS12)
	if get := clone.GetConfigForClient; get != nil {
		clone.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			result, err := get(hello)
			if err != nil || result == nil {
				return nil, err
			}
			served := result.Clone()
			served.MinVersion = max(served.MinVersion, tls.VersionTLS12)
			return served, nil
		}
	}
	b.tls = clone
	return b
}

// cloneTLS returns a clone of cfg that shares no slice, certificate pool or NameToCertificate map
// with it. Config.Clone alone copies the slice headers and pool and map pointers, so an element
// written through one config, or a certificate added to its pool, would show in the other.
// NameToCertificate is rebuilt so that every entry points into storage the clone owns: an entry
// pointing at an element of cfg.Certificates points at the same element of the clone's, so
// replacing a certificate of the clone does not leave SNI clients served the original one. An
// entry pointing elsewhere points at a copy of that certificate, one copy per distinct pointer,
// so entries that alias one certificate in cfg alias one certificate in the clone and no two
// clones share it.
func cloneTLS(cfg *tls.Config) *tls.Config {
	clone := cfg.Clone()
	clone.NextProtos = slices.Clone(cfg.NextProtos)
	clone.CipherSuites = slices.Clone(cfg.CipherSuites)
	clone.CurvePreferences = slices.Clone(cfg.CurvePreferences)
	clone.Certificates = slices.Clone(cfg.Certificates)
	if cfg.ClientCAs != nil {
		clone.ClientCAs = cfg.ClientCAs.Clone()
	}
	if cfg.RootCAs != nil {
		clone.RootCAs = cfg.RootCAs.Clone()
	}
	if names := cfg.NameToCertificate; names != nil { //nolint:staticcheck // a caller may still set the deprecated map, and the clone must not point into cfg
		index := make(map[*tls.Certificate]int, len(cfg.Certificates))
		for i := range cfg.Certificates {
			index[&cfg.Certificates[i]] = i
		}
		copies := make(map[*tls.Certificate]*tls.Certificate)
		rebound := make(map[string]*tls.Certificate, len(names))
		for name, cert := range names {
			if i, ok := index[cert]; ok {
				rebound[name] = &clone.Certificates[i]
				continue
			}
			if cert == nil {
				rebound[name] = nil
				continue
			}
			owned, ok := copies[cert]
			if !ok {
				c := *cert
				owned = &c
				copies[cert] = owned
			}
			rebound[name] = owned
		}
		clone.NameToCertificate = rebound //nolint:staticcheck // see above
	}
	return clone
}

// AllowedHosts adds hosts to those AllowHosts lets through, beyond localhost and IP literals. It
// may be called more than once; the lists add up.
func (b *Builder) AllowedHosts(hosts ...string) *Builder {
	if b.err != nil {
		return b
	}
	b.hosts = append(b.hosts, hosts...)
	return b
}

// AllowedOrigins adds origins to those AllowOrigins lets through, and those CORS answers when it is
// configured. Without it, every request that carries an Origin header is refused. It may be called
// more than once; the lists add up.
func (b *Builder) AllowedOrigins(origins ...string) *Builder {
	if b.err != nil {
		return b
	}
	b.origins = append(b.origins, origins...)
	return b
}

// Authenticator has the server answer 401 to every request the authenticator rejects, except on
// the paths UnauthenticatedPaths lists, or the requests a ServerConfigurer opens, and except where
// the authenticator implements UnauthenticatedResponder and answers the request itself, which raises no Rejection and sends no
// WWW-Authenticate header unless the responder sets one. fn is the factory of the authenticator: Build calls it
// once per server, after every check of the Builder passes, with a Binding through which the
// authenticator configures that server; Static wraps an authenticator that needs nothing from it.
// The Binding is sealed right after fn returns, so fn must wait for every goroutine that registers
// through it before it returns; see Binding.
// A later Authenticator or BearerTokenFunc replaces fn. A nil fn is an error, and so is a nil
// authenticator returned by fn, which Build reports as ErrNilAuthenticator. Authenticate runs
// before the body limit applies, so an authenticator that reads the body must bound the read
// itself, for example with http.MaxBytesReader.
func (b *Builder) Authenticator(fn func(*Binding) Authenticator) *Builder {
	if b.err != nil {
		return b
	}
	if fn == nil {
		return b.fail(fmt.Errorf("%w factory", ErrNilAuthenticator))
	}
	b.authFactory = fn
	return b
}

// BearerTokenFunc is Authenticator(Static(BearerToken(token, principal))). A nil token is an
// error, and so is a principal securityctx.Validate refuses, a nil one included, whose error the one Build
// returns wraps.
func (b *Builder) BearerTokenFunc(token func() string, principal securityctx.Principal) *Builder {
	if b.err != nil {
		return b
	}
	if token == nil {
		return b.fail(errors.New("httpserver: nil bearer token func"))
	}
	if err := securityctx.Validate(principal); err != nil {
		return b.fail(fmt.Errorf("httpserver: bearer token principal: %w", err))
	}
	b.authFactory = Static(BearerToken(token, principal))
	return b
}

// UnauthenticatedPaths adds paths the authenticator skips, matched as RequireAuth matches them:
// only a request whose path is canonical, with no escaping such as "%2F" and already cleaned,
// matches, so "/x/../livez" needs credentials where "/livez" does not. They have no effect without
// Authenticator or BearerTokenFunc, as then no path is authenticated. It may be called more than
// once; the lists add up.
//
// They are ignored when the handler decides itself: when it is a ServerConfigurer whose
// HandlerConfig has an Unauthenticated predicate, that predicate alone says which requests skip
// authentication, and a path listed here needs credentials unless it opens it. On a server with an
// authenticator, Build logs a Warn naming the ignored paths.
func (b *Builder) UnauthenticatedPaths(paths ...string) *Builder {
	if b.err != nil {
		return b
	}
	b.openPaths = append(b.openPaths, paths...)
	return b
}

// ErrorHandler adds h to the chain of error handlers that answer every rejection the server
// makes, as Reject describes, ahead of the built-in envelope handler. It may be called more than
// once; handlers of equal order are tried in the order they were added, ahead of those
// a ServerConfigurer returns, which are ahead of those the authenticator factory adds. A nil h is
// an error.
func (b *Builder) ErrorHandler(h ErrorHandler) *Builder {
	if b.err != nil {
		return b
	}
	if h == nil {
		return b.fail(errNilErrorHandler)
	}
	b.handlers = append(b.handlers, h)
	return b
}

// Timeouts overrides the server's timeouts, each non-zero field of t replacing its default. A
// negative field is an error.
func (b *Builder) Timeouts(t Timeouts) *Builder {
	if b.err != nil {
		return b
	}
	fields := []struct {
		name string
		d    time.Duration
		dst  *time.Duration
	}{
		{"read header", t.ReadHeader, &b.timeouts.ReadHeader},
		{"read", t.Read, &b.timeouts.Read},
		{"write", t.Write, &b.timeouts.Write},
		{"idle", t.Idle, &b.timeouts.Idle},
	}
	for _, f := range fields {
		if f.d < 0 {
			return b.fail(fmt.Errorf("httpserver: %s timeout must not be negative, got %v", f.name, f.d))
		}
	}
	for _, f := range fields {
		if f.d > 0 {
			*f.dst = f.d
		}
	}
	return b
}

// MaxBodyBytes sets the most bytes of a request body a handler may read; a read past it fails as
// LimitBody describes. A limit that is zero or negative is an error.
func (b *Builder) MaxBodyBytes(n int64) *Builder {
	if b.err != nil {
		return b
	}
	if n <= 0 {
		return b.fail(fmt.Errorf("httpserver: max body bytes must be positive, got %d", n))
	}
	b.maxBodyBytes = n
	return b
}

// CacheControl sets the Cache-Control value SecureHeaders puts on every response, "no-store"
// without it. An empty value leaves the header to the handlers. A refusal answered by Reject stays
// "no-store" whatever the value. A value holding a control character is an error.
//
// The value is set on every response, successful authenticated ones included, and the kit adds
// neither "private" nor "Vary: Authorization, Cookie". A value a shared cache may store
// ("max-age" without "private", "public", "s-maxage") lets a CDN or reverse proxy serve one
// user's response to another. A server that authenticates keeps "no-store", uses a value
// containing "private", or passes an empty value and sets Cache-Control and Vary in its handlers.
func (b *Builder) CacheControl(value string) *Builder {
	if b.err != nil {
		return b
	}
	if strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return b.fail(fmt.Errorf("httpserver: cache control %q holds a control character", value))
	}
	b.cacheControl = value
	return b
}

// CORS has the server answer CORS for the origins of AllowedOrigins, as described on CORSOptions:
// it echoes a listed origin, never "*", with "Vary: Origin", answers a preflight from a listed
// origin with 204 before authentication, and grants only the methods and headers opts lists. Build
// fails unless AllowedOrigins lists at least one origin, none of them "*", and opts.Methods at
// least one method, whether AllowedOrigins is called before CORS or after it. A later CORS
// replaces opts. A negative MaxAge is an error. CORS sets "Vary: Origin" with Add, so a handler that
// sets Vary replaces it and must add "Origin" itself, or use Add, when it makes responses cacheable.
func (b *Builder) CORS(opts CORSOptions) *Builder {
	if b.err != nil {
		return b
	}
	if opts.MaxAge < 0 {
		return b.fail(fmt.Errorf("httpserver: cors max age must not be negative, got %v", opts.MaxAge))
	}
	opts = opts.clone()
	b.cors = &opts
	return b
}

// Build returns a new *http.Server that serves the handler behind the middleware of this package,
// outermost first: the step that stores the error handler chain and the logger for Reject,
// RequestID, Recover, Log, SecureHeaders, AllowHosts, AllowOrigins, the CORS handling when CORS is
// configured, RequireAuth when an authenticator is configured, and LimitBody. CORS sits behind
// AllowOrigins, so a request from an unlisted origin is refused before it, and ahead of
// RequireAuth, so a preflight is answered without credentials being looked at. Every middleware
// and the server's ErrorLog, at Warn level, log to the logger of Logger, or of the Host as HostedBy
// describes. RequestID runs ahead of
// Recover so a panic's log record carries the ID, and the ID header, like the Access-Control-*
// headers and the "Vary: Origin" of the CORS handling, survives the header clear of Recover's 500.
//
// Unconfigured, the server has ReadHeaderTimeout DefaultReadHeaderTimeout, ReadTimeout
// DefaultReadTimeout, WriteTimeout DefaultWriteTimeout, IdleTimeout DefaultIdleTimeout,
// MaxHeaderBytes DefaultMaxHeaderBytes and a request body limit of DefaultMaxBodyBytes, serves
// plain HTTP and authenticates nothing. BaseContext is left nil, so the caller may set it before
// serving.
//
// DisableGeneralOptionsHandler is set, so a request of `OPTIONS *` goes through the middleware
// chain like any other and reaches the handler, instead of net/http answering it with 200 before
// the chain runs.
//
// Without TLS, whatever method later serves the server, every Build logs a Warn when the address
// of Addr is reachable beyond loopback, as CheckListener describes; with TLS it logs none.
//
// Build logs its warnings with ctx.
//
// Build returns ErrNilHandler for a nil handler, otherwise the first error a method recorded, and
// otherwise, when CORS is configured, an error for an empty AllowedOrigins, an origin of "*" or
// empty CORSOptions.Methods. Only then does it call the authenticator factory, once, and it fails
// with ErrNilAuthenticator when the factory returns nil, or a nil value of a pointer, map, slice,
// func or chan type, and with the first error of a value the factory gave the Binding. An error
// the factory records on the Builder, by calling one of its setters with a value it rejects, fails
// that Build too, and takes precedence over ErrNilAuthenticator and a Binding error, so that Build
// and every later one report the same error. Build uses the Builder's values as they are when the factory is called. A
// panic in the factory propagates out of Build.
//
// When the handler given to New is a ServerConfigurer, Build then calls its ConfigureServer, once,
// with ctx, and serves the Handler it returns. Build fails with the error ConfigureServer returns,
// wrapped, with an error matching ErrNilHandler for a nil Handler, and with an error for a nil entry
// in ErrorHandlers. A panic in ConfigureServer propagates out of Build. When the HandlerConfig has
// an Unauthenticated predicate, it alone decides which requests skip authentication, and every
// path of Builder.UnauthenticatedPaths and Binding.UnauthenticatedPaths is ignored, which, with an
// authenticator and at least one path listed, Build logs as one Warn carrying the paths; without a
// predicate those paths apply. The middleware and their order are the same either way.
//
// On a Builder HostedBy has been called on, a Build that succeeds also adds NewService of the
// server to the Host, as its last step, so a Build that fails adds nothing.
func (b *Builder) Build(ctx context.Context) (*http.Server, error) {
	if b.handler == nil {
		return nil, ErrNilHandler
	}
	if b.err != nil {
		return nil, b.err
	}
	if b.cors != nil {
		if err := validateCORS(b.origins, *b.cors); err != nil {
			return nil, err
		}
	}

	var (
		maxBodyBytes = b.maxBodyBytes
		cacheControl = b.cacheControl
		timeouts     = b.timeouts
		addr         = b.addr
		logger       = b.logger
		hostedBy     = b.hostedBy
		hosts        = slices.Clone(b.hosts)
		origins      = slices.Clone(b.origins)
		paths        = slices.Clone(b.openPaths)
		handlers     = slices.Clone(b.handlers)
		tlsSnapshot  = b.tls
		corsOptions  = b.cors
	)
	if hostedBy != nil && !b.loggerSet {
		logger = hostedBy.Logger()
	}
	var (
		auth          Authenticator
		boundHandlers []ErrorHandler
	)
	if b.authFactory != nil {
		a, boundPaths, fromBinding, err := bind(b.authFactory)
		if b.err != nil {
			return nil, b.err
		}
		if err != nil {
			return nil, err
		}
		auth = a
		paths = append(paths, boundPaths...)
		boundHandlers = fromBinding
	}

	config, err := configure(ctx, b.handler, ServerInfo{Authenticated: auth != nil, Logger: logger})
	if err != nil {
		return nil, err
	}
	handlers = slices.Concat(handlers, config.ErrorHandlers, boundHandlers)
	open := config.Unauthenticated
	if open == nil {
		open = openPaths(paths)
	}

	var tlsConfig *tls.Config
	if tlsSnapshot != nil {
		tlsConfig = cloneTLS(tlsSnapshot)
	}

	h := LimitBody(maxBodyBytes)(config.Handler)
	if auth != nil {
		h = requireAuth(auth, open)(h)
	}
	if corsOptions != nil {
		h = cors(slices.Clone(origins), *corsOptions)(h)
	}
	h = AllowOrigins(slices.Clone(origins)...)(h)
	h = AllowHosts(slices.Clone(hosts)...)(h)
	h = SecureHeaders(cacheControl)(h)
	h = Log(logger)(h)
	h = Recover(logger)(h)
	h = requestID()(h)
	h = withErrorChain(newErrorChain(handlers, logger))(h)

	if tlsConfig == nil && exposedBeyondLoopback(addr) {
		warnPlainHTTP(ctx, logger, addr)
	}
	if auth != nil && config.Unauthenticated != nil && len(paths) > 0 {
		logger.WarnContext(ctx, "http server ignores the listed unauthenticated paths: the handler decides which requests skip authentication", slog.Any("paths", paths))
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           h,
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: timeouts.ReadHeader,
		ReadTimeout:       timeouts.Read,
		WriteTimeout:      timeouts.Write,
		IdleTimeout:       timeouts.Idle,
		MaxHeaderBytes:    DefaultMaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),

		DisableGeneralOptionsHandler: true,
	}
	if hostedBy != nil {
		hostedBy.Add(NewService(srv))
	}
	return srv, nil
}

// Serve builds the server and serves it on its Addr until ctx ends, then drains it within grace,
// as the package-level Serve does. A Build error is returned before anything is bound. On a Builder
// HostedBy has been called on it is an error, with nothing bound or added to the Host, which serves
// the server itself; a nil handler and a recorded error are reported ahead of it, as Build does.
func (b *Builder) Serve(ctx context.Context, grace time.Duration) error {
	// Build fails for a nil handler or a recorded error, and so adds nothing to the Host.
	if b.hostedBy != nil && b.handler != nil && b.err == nil {
		return errors.New("httpserver: a hosted builder is served by its Host: call Build")
	}
	srv, err := b.Build(ctx)
	if err != nil {
		return err
	}
	return Serve(ctx, srv, grace)
}
