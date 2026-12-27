package httpclient

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"go.vipengele.org/commons/clock"
)

const (
	// defaultOAuth2RefreshMargin is how long before its expiry an auth Filter replaces a token
	// when no margin is set.
	defaultOAuth2RefreshMargin = 30 * time.Second

	// defaultOAuth2RefreshTimeout bounds a token refresh when no timeout is set.
	defaultOAuth2RefreshTimeout = 30 * time.Second

	// oauth2AbandonAfter is how many refresh timeouts a refresh may hold the worker slot inside its
	// source call before the next refresh replaces the slot and calls the source and the store
	// without waiting for it.
	oauth2AbandonAfter = 3
)

// oauth2Config holds the settings OAuth2Options change.
type oauth2Config struct {
	store   TokenStore
	margin  time.Duration
	timeout time.Duration
	origin  *url.URL
	clock   clock.Clock
	errs    []error
}

// An OAuth2Option adjusts an auth Filter.
type OAuth2Option func(*oauth2Config)

// WithOAuth2Store sets the TokenStore the Filter keeps its token in. The default is a store of its
// own, NewMemoryTokenStore(); a store shared between Filters shares their token. A nil s is a
// *ConfigError.
func WithOAuth2Store(s TokenStore) OAuth2Option {
	return func(cfg *oauth2Config) {
		if s == nil {
			cfg.errs = append(cfg.errs, &ConfigError{Field: "Store", Reason: "is nil"})

			return
		}

		cfg.store = s
	}
}

// WithOAuth2RefreshMargin sets how long before its expiry the Filter starts to replace a token, 30
// seconds by default. A request sent before the replacement is obtained carries the old token, and
// waits for the replacement only once the old one has expired. A d of zero or less is a *ConfigError.
func WithOAuth2RefreshMargin(d time.Duration) OAuth2Option {
	return func(cfg *oauth2Config) {
		if d <= 0 {
			cfg.errs = append(cfg.errs, &ConfigError{Field: "RefreshMargin", Reason: "is not positive"})

			return
		}

		cfg.margin = d
	}
}

// WithOAuth2RefreshTimeout bounds each token refresh, the call of the TokenSource and the Save
// that follows it, 30 seconds by default, measured on the Filter's clock. A d of zero or less is a
// *ConfigError.
func WithOAuth2RefreshTimeout(d time.Duration) OAuth2Option {
	return func(cfg *oauth2Config) {
		if d <= 0 {
			cfg.errs = append(cfg.errs, &ConfigError{Field: "RefreshTimeout", Reason: "is not positive"})

			return
		}

		cfg.timeout = d
	}
}

// WithOAuth2BoundOrigin sets the origin the token is sent to: the scheme, host and port of
// rawURL, an absolute http or https URL; its path is ignored. Without it the Filter binds to the
// base URL of the Client that sends the first request through it. A URL that does not parse, or is
// not an absolute http or https URL with a host, is a *ConfigError.
func WithOAuth2BoundOrigin(rawURL string) OAuth2Option {
	return func(cfg *oauth2Config) {
		u, err := url.Parse(rawURL)
		if err != nil || (!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) || u.Host == "" {
			cfg.errs = append(cfg.errs, &ConfigError{Field: "BoundOrigin", Reason: "is not an absolute http or https URL"})

			return
		}

		cfg.origin = &url.URL{Scheme: u.Scheme, Host: u.Host}
	}
}

// WithOAuth2Clock sets the clock a token's expiry and the refresh timeout are measured on. The
// default is clock.System(). A nil c is a *ConfigError.
func WithOAuth2Clock(c clock.Clock) OAuth2Option {
	return func(cfg *oauth2Config) {
		if c == nil {
			cfg.errs = append(cfg.errs, &ConfigError{Field: "Clock", Reason: "is nil"})

			return
		}

		cfg.clock = c
	}
}

// OAuth2 returns a Filter, named "auth" and placed at OrderAuth, that sends each request to its
// bound origin with an OAuth2 bearer token obtained from source.
//
// A Filter holds one credential identity. Its store, its refresh in progress and the token its
// latest refresh obtained are shared by every request through it, whatever the request's context
// holds. The context values reach the source and the store for cancellation and tracing only and
// must not select credentials: a caller with several identities builds one Filter, and one Client,
// per identity.
//
// The bound origin is the scheme, host and port the token may be sent to: the one
// WithOAuth2BoundOrigin names, else that of the base URL (WithBaseURL) of the Client sending the
// first request through the Filter, which then stays bound for the Filter's lifetime. That base URL
// is read from the request's own context, so neither another Client sending on shared Attributes
// nor an Attr override of BaseURL steers it; a caller that needs another origin sets it with
// WithOAuth2BoundOrigin. A Filter serves
// one origin: a Client on another base URL sharing it sends its requests with no token. A request
// that reaches the Filter with no origin bound and no base URL fails with a *ConfigError, so a
// token is never bound to a host the caller did not choose. A request goes to the bound origin
// when its URL has the same scheme, compared without regard to case, and the same authority
// (hostname and effective port), and so has its Host when set, and its URL has no Opaque part.
// Any other request is passed on as it is, with no token and without starting a refresh, and its
// response, a 401 included, is returned as it is; an opaque request is refused by the Engine.
//
// A request to the bound origin is sent as a clone with its Authorization header, under any key
// that canonicalises to it, replaced by "Bearer <token>". The clone shares the request's Trailer
// map, as the Engine's own clone does, so trailer values the body sets at its end reach the wire.
// The token comes from the store (WithOAuth2Store) and is due for replacement from its Expiry less
// the refresh margin (WithOAuth2RefreshMargin);
// a token with a zero Expiry never expires and is replaced only after a 401. A token the Filter
// obtained whose lifetime, its Expiry less the time it was obtained, is not longer than twice the
// margin is due from half its lifetime instead. A store's Load error fails the request with
// that error.
//
// When the store holds no token, or one due for replacement, the Filter refreshes it: one call of
// source.Token, whose token is then saved to the store, however many requests need it at once. A
// request that finds a token due for replacement that has neither expired nor been rejected by a 401
// is sent with that token at once, and the refresh's outcome does not reach it. A request waits for
// the refresh only when the store holds no such token. A refresh can therefore still be running once
// every request has returned, and a process that exits then ends it (see TokenSource). The
// refresh runs apart from the request that starts it, bounded by the refresh timeout
// (WithOAuth2RefreshTimeout) on the Filter's clock and not by any request's context: its context is
// detached from the starting request's cancellation and keeps that context's values, for tracing
// only, except its Attributes, in place of which it has a set of its own, while the token it obtains
// serves every request through the Filter. An httptrace.ClientTrace among those values therefore sees
// the token call too, possibly while the request is sent. Each waiting request returns its own context's error when its
// context ends first, and the refresh goes on for the others. A source or Save error fails the
// refresh. A refresh still running when the timeout elapses fails at that moment, even when the
// source or Save ignores its context, with a *TokenEndpointError whose Err is the timeout's cause,
// matching context.DeadlineExceeded; whatever the source or Save returns afterwards is dropped. A
// token the source returns after the timeout is not saved, though a Save already called when the
// timeout elapses may still write its token to the store. The source and the store serve one
// refresh at a time: a refresh the timeout ended keeps the next one from calling them until they
// return, and a refresh still kept waiting when its own timeout elapses fails without calling
// either. A refresh starting once the one still calling the source has held it three refresh
// timeouts or more stops waiting for it and calls the source and the store itself, while no refresh
// it stopped waiting for earlier is still running, so a second source call that never returns while
// the first is still running stops every later refresh, as a Save that never returns does; a refresh
// that has called Save is always waited for. The source and every Save must
// therefore return promptly once their context is done. A failed refresh is not kept: a request
// waiting for it fails with its error and a nil response, and the next request that finds no token,
// or one due for replacement or rejected, tries again.
// The store is the only record of the current token: a request that finds it empty, or holding a
// token due for replacement or rejected, joins the refresh in progress, reads the store again
// when a refresh succeeded after its read and none is in progress, and otherwise refreshes, even
// when the Filter obtained another token earlier.
//
// A 401 from the bound origin, one whose response's Request, the final hop of any redirects, goes
// to the bound origin, is answered by sending the request once more, whatever its method, when no
// redirect was followed, its body is absent or GetBody opens it again and it declared no trailers
// when it was sent: with the token the store holds when it is another than the one the request was
// sent with, and otherwise with a token from a forced refresh, shared like any other by the
// requests that need it. The 401 response is closed, unread, before the request is sent again, and
// the response to that second send, a 401 included, is returned as it is. A 401 from another
// origin a redirect reached is returned as it is, with no refresh. A 401 to a redirected hop, or to a request whose body cannot be opened again, whose
// GetBody fails or that declared trailers is returned as it is, and the token it was sent with is
// marked rejected: the next request that finds a marked token in the store forces a refresh instead
// of sending it, and a successful refresh clears every mark. A forced refresh that fails returns
// its error and a nil response.
//
// It returns a *ConfigError when source is nil or an option refuses its value.
func OAuth2(source TokenSource, opts ...OAuth2Option) (Filter, error) {
	if source == nil {
		return nil, &ConfigError{Field: "Source", Reason: "is nil"}
	}

	cfg := oauth2Config{margin: defaultOAuth2RefreshMargin, timeout: defaultOAuth2RefreshTimeout}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	if len(cfg.errs) > 0 {
		return nil, cfg.errs[0]
	}

	if cfg.store == nil {
		cfg.store = NewMemoryTokenStore()
	}

	if cfg.clock == nil {
		cfg.clock = clock.System()
	}

	a := &oauth2Auth{source: source, cfg: cfg, origin: cfg.origin, worker: make(chan struct{}, 1)}

	return NewFilter("auth", OrderAuth, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			return a.roundTrip(next, req)
		})
	}), nil
}

// oauth2Auth is the state an auth Filter shares between the Transports it wraps.
type oauth2Auth struct {
	source TokenSource
	cfg    oauth2Config

	mu sync.Mutex
	// origin is the bound origin, nil until the first request binds it.
	origin *url.URL
	// last is the token the latest successful refresh obtained, at obtained, when hasLast.
	last     Token
	obtained time.Time
	hasLast  bool
	// generation counts the successful refreshes, so a request can tell whether one completed after
	// it read the store.
	generation uint64
	// flight is the refresh in progress, nil when none is.
	flight *tokenRefresh
	// rejected holds the access tokens 401s answered without a replay since the latest successful
	// refresh; a stored token carrying one is refreshed rather than sent.
	rejected map[string]struct{}
	// worker holds one slot, taken by the refresh calling the source and the store, so a refresh the
	// timeout ended that is still running keeps the next one from calling them until it returns or
	// has held the slot oauth2AbandonAfter refresh timeouts inside its source call. holding reports
	// that the refresh holding worker has recorded holderSince, the clock's time once it took the
	// slot; saving that it has called Save, after which it is never abandoned, so Saves stay
	// serialised. abandoned is the slot last replaced while its holder still runs, nil once that
	// holder releases it; no slot is replaced while it is set, so at most two refreshes are running
	// the source or the store at once.
	worker      chan struct{}
	holderSince time.Time
	holding     bool
	saving      bool
	abandoned   chan struct{}
}

// tokenRefresh is one refresh, shared by every request waiting on it. token, err and completed are
// written under oauth2Auth.mu, before done is closed. completed is set by whichever ends the refresh
// first, its own return or its timeout.
type tokenRefresh struct {
	done      chan struct{}
	token     Token
	err       error
	completed bool
}

// roundTrip sends req through next, with a token when it goes to the bound origin.
func (a *oauth2Auth) roundTrip(next Transport, req *http.Request) (*http.Response, error) {
	origin, err := a.boundOrigin(req)
	if err != nil {
		closeRequestBody(req)

		return nil, err
	}

	if !sameOrigin(origin, req) {
		return next.RoundTrip(req)
	}

	ctx := req.Context()
	if err := ctx.Err(); err != nil {
		closeRequestBody(req)

		return nil, err
	}

	tok, err := a.token(ctx, nil)
	if err != nil {
		closeRequestBody(req)

		return nil, err
	}

	// The body may change the Trailer map as it is sent, so whether req declares trailers is read
	// before it is.
	declared := len(req.Trailer) > 0

	resp, err := next.RoundTrip(withBearer(req, tok))
	if err != nil {
		return nil, err
	}

	if resp == nil {
		return nil, errNilResponse()
	}

	if resp.StatusCode != http.StatusUnauthorized ||
		resp.Request != nil && !sameOrigin(origin, resp.Request) {
		return resp, nil
	}

	return a.replay(next, req, resp, tok, declared)
}

// replay answers resp, the 401 to req sent with sent, by sending req once more with another token.
// It returns resp untouched, marking sent rejected, when req declares trailers, resp answers a
// redirected hop (net/http sets Response on every request it sends for a redirect it follows) or
// req's body cannot be opened again.
func (a *oauth2Auth) replay(next Transport, req *http.Request, resp *http.Response, sent Token, declared bool) (*http.Response, error) {
	if declared || resp.Request != nil && resp.Request.Response != nil ||
		req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
		a.reject(sent)

		return resp, nil
	}

	body := req.Body
	if req.Body != nil && req.Body != http.NoBody {
		var err error

		body, err = req.GetBody()
		if err != nil {
			a.reject(sent)

			return resp, nil
		}
	}

	if resp.Body != nil {
		closeQuietly(resp.Body)
	}

	tok, err := a.token(req.Context(), &sent)
	if err != nil {
		if body != nil {
			_ = body.Close()
		}

		return nil, err
	}

	again := withBearer(req, tok)
	again.Body = body

	return next.RoundTrip(again)
}

// reject marks tok as the token a 401 answered without a replay.
func (a *oauth2Auth) reject(tok Token) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.rejected == nil {
		a.rejected = map[string]struct{}{}
	}

	a.rejected[tok.AccessToken] = struct{}{}
}

// rejectedLocked reports whether tok carries an access token marked rejected. a.mu is held.
func (a *oauth2Auth) rejectedLocked(tok Token) bool {
	_, ok := a.rejected[tok.AccessToken]

	return ok
}

// boundOrigin returns the bound origin, binding the base URL of the Client sending req when none is
// bound yet, and a *ConfigError when none is bound and that Client has no base URL. The base URL is
// read from req's own context, never from its Attributes, which another Client sending on the same
// context or an Attr function can overwrite.
func (a *oauth2Auth) boundOrigin(req *http.Request) (*url.URL, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.origin != nil {
		return a.origin, nil
	}

	base, _ := req.Context().Value(requestBaseURLKey{}).(*url.URL)
	if base == nil {
		return nil, &ConfigError{Field: "BoundOrigin", Reason: "is not set and the request carries no base URL"}
	}

	a.origin = &url.URL{Scheme: base.Scheme, Host: base.Host}

	return a.origin, nil
}

// sameOrigin reports whether req goes to origin: its URL has origin's scheme, compared without
// regard to case, and origin's authority, and so has its HTTP authority, as hostAuthority gives it.
// A URL with an Opaque part never does: net/http writes the request target from that text, which
// the authority comparison does not see.
func sameOrigin(origin *url.URL, req *http.Request) bool {
	if req.URL == nil || req.URL.Opaque != "" {
		return false
	}

	return strings.EqualFold(origin.Scheme, req.URL.Scheme) && sameAuthority(origin, req.URL) &&
		sameAuthority(origin, hostAuthority(req))
}

// withBearer returns a clone of req whose Authorization header, under every key that canonicalises
// to it, is replaced by tok as a bearer credential.
func withBearer(req *http.Request, tok Token) *http.Request {
	out := req.Clone(req.Context())
	// Clone copies Trailer, and the body sets the trailer values at its end on req's map, so the
	// clone shares that map for them to be sent.
	out.Trailer = req.Trailer

	if out.Header == nil {
		out.Header = http.Header{}
	}

	deleteHeaders(out.Header, []string{"Authorization"})
	out.Header.Set("Authorization", "Bearer "+tok.AccessToken)

	return out
}

// token returns the token to send a request with. With a nil rejected it is the stored token while
// it has not expired, starting a refresh without waiting for it once that token is due for
// replacement, and otherwise one from a refresh. With rejected set, the token a 401 answered, it is a stored
// token other than rejected that has not expired, and otherwise one from a forced refresh. A stored
// token marked rejected is treated as rejected.
func (a *oauth2Auth) token(ctx context.Context, rejected *Token) (Token, error) {
	for {
		tok, done, err := a.tokenOnce(ctx, rejected)
		if done {
			return tok, err
		}
	}
}

// tokenOnce reads the store once and answers as token does, joining or starting a refresh when the
// stored token is due for replacement or does not serve, and waiting for it only when it does not
// serve. It reports false when a refresh succeeded after the store was read
// and none is in progress, so the caller reads the store again.
func (a *oauth2Auth) tokenOnce(ctx context.Context, rejected *Token) (Token, bool, error) {
	a.mu.Lock()
	generation := a.generation
	a.mu.Unlock()

	stored, ok, err := a.cfg.store.Load(ctx)
	if err != nil {
		return Token{}, true, err
	}

	if rejected == nil && ok {
		a.mu.Lock()
		marked := a.rejectedLocked(stored)
		a.mu.Unlock()

		if marked {
			rejected = &stored
		}
	}

	now := a.cfg.clock.Now()

	switch {
	case rejected == nil && ok && now.Before(a.refreshAt(stored)):
		return stored, true, nil
	case rejected != nil && ok && stored.AccessToken != rejected.AccessToken && unexpired(stored, now):
		return stored, true, nil
	}

	flight := a.join(ctx, generation)
	if flight == nil {
		return Token{}, false, nil
	}

	if rejected == nil && ok && unexpired(stored, now) {
		return stored, true, nil
	}

	select {
	case <-flight.done:
		return flight.token, true, flight.err
	case <-ctx.Done():
		return Token{}, true, ctx.Err()
	}
}

// join returns the refresh in progress, starting one when none is. When none is and a refresh has
// succeeded since generation, read before the caller's store Load, it returns nil: the answer the
// caller read may predate that refresh, and only the store says which token is current, so the
// caller reads it again rather than refreshing on a stale answer or sending a token the store may
// no longer hold.
func (a *oauth2Auth) join(ctx context.Context, generation uint64) *tokenRefresh {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.flight != nil {
		return a.flight
	}

	if a.generation != generation {
		return nil
	}

	flight := &tokenRefresh{done: make(chan struct{})}
	a.flight = flight

	// The refresh can run while the request is sent, so it has Attributes of its own: a Client the
	// source sends through would otherwise record its attempts and circuit state as the request's.
	go a.refresh(context.WithValue(context.WithoutCancel(ctx), attributesKey{}, &Attributes{}), flight)

	return flight
}

// refresh obtains a token from the source and saves it, under ctx bounded by the refresh timeout,
// and completes flight with the outcome. When the timeout elapses first, the timer ends ctx and
// completes flight with a *TokenEndpointError of the timeout's cause, both under a.mu, so a source or
// Save that ignores its context never holds the waiting requests, and the outcome refresh later
// reaches, whatever the source returned, is dropped. The source and
// the store are called only while refresh holds the worker slot, which a refresh the timeout ended
// keeps until they return: a refresh that cannot take the slot before its own timeout calls neither.
// A refresh that starts once the holder has held the slot oauth2AbandonAfter refresh timeouts
// without calling Save, while no earlier abandoned holder is still running, abandons it for a fresh
// slot. One source call that never returns stops refreshes for a bounded time only; a second one,
// made after the first was abandoned and also never returning, stops refreshes until the abandoned
// call returns, because no slot is replaced while an abandoned holder still runs. The abandoned
// holder releases its own slot, never the fresh one, and its token is not saved. A holder that has
// called Save is never abandoned: a Save that never returns stops refreshes until it does.
func (a *oauth2Auth) refresh(ctx context.Context, flight *tokenRefresh) {
	// The clock is read before a.mu is taken: a clock may run timer callbacks, which take a.mu.
	now := a.cfg.clock.Now()
	rctx, cancel := context.WithCancelCause(ctx)
	timeout := a.cfg.timeout
	stop := a.cfg.clock.AfterFunc(timeout, func() {
		a.mu.Lock()
		defer a.mu.Unlock()

		// rctx ends under a.mu as flight completes, so once rctx has ended refresh finds flight
		// completed and drops its own outcome.
		if a.flight == flight {
			cause := fmt.Errorf("httpclient: token refresh exceeded its timeout of %v: %w", timeout, context.DeadlineExceeded)
			cancel(cause)
			a.completeLocked(flight, Token{}, &TokenEndpointError{Err: cause})
		}
	})

	var (
		tok Token
		err error
	)

	w := a.workerSlot(now)

	select {
	case w <- struct{}{}:
		// A slot abandoned while this refresh waited for it is only ever released to a refresh whose
		// timeout has already ended it, which then calls neither the source nor the store.
		if rctx.Err() == nil {
			// The holder's time is read once the slot is taken, so the time a refresh waited for
			// it never counts towards abandoning it.
			took := a.cfg.clock.Now()
			a.hold(w, took)
			tok, err = a.obtain(rctx, flight, w)
		}

		a.release(w)
	case <-rctx.Done():
		// The timer has completed flight.
	}

	obtained := a.cfg.clock.Now()

	stop()
	cancel(nil)

	a.mu.Lock()
	defer a.mu.Unlock()

	if flight.completed {
		return
	}

	if err == nil {
		a.last, a.obtained, a.hasLast = tok, obtained, true
		a.generation++
		a.rejected = nil
	}

	a.completeLocked(flight, tok, err)
}

// workerSlot returns the worker slot for a refresh starting at now, replacing the slot with a fresh
// one when its holder took it oauth2AbandonAfter refresh timeouts or more before now, has not called
// Save and no slot replaced earlier is still held. The held time is divided rather than the timeout
// multiplied, which could overflow.
func (a *oauth2Auth) workerSlot(now time.Time) chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.holding && !a.saving && a.abandoned == nil && now.Sub(a.holderSince)/oauth2AbandonAfter >= a.cfg.timeout {
		a.abandoned = a.worker
		a.worker, a.holding = make(chan struct{}, 1), false
	}

	return a.worker
}

// hold records that the refresh that took w holds the worker slot since now, read after it took the
// slot. A refresh that has taken the slot but not yet recorded it is never abandoned.
func (a *oauth2Auth) hold(w chan struct{}, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.worker == w {
		a.holderSince, a.holding = now, true
	}
}

// release frees w, the slot the calling refresh took, leaving a fresh slot that replaced it as it is,
// and lets a slot be abandoned again once w is the abandoned one.
func (a *oauth2Auth) release(w chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.worker == w {
		a.holding, a.saving = false, false
	}

	if a.abandoned == w {
		a.abandoned = nil
	}

	<-w
}

// obtain calls the source and saves the token it returns, holding w. A token returned once the
// timeout has completed flight is not saved, and the timeout's cause is returned in place of the
// Save. Before the Save it marks the holder of w as saving, so the slot is never abandoned while
// the Save runs.
func (a *oauth2Auth) obtain(ctx context.Context, flight *tokenRefresh, w chan struct{}) (Token, error) {
	tok, err := a.source.Token(ctx)
	if err != nil {
		return tok, err
	}

	a.mu.Lock()
	late := flight.completed
	if !late && a.worker == w {
		a.saving = true
	}
	a.mu.Unlock()

	if late {
		return tok, context.Cause(ctx)
	}

	return tok, a.cfg.store.Save(ctx, tok)
}

// completeLocked ends flight with tok and err and releases its waiters. a.mu is held.
func (a *oauth2Auth) completeLocked(flight *tokenRefresh, tok Token, err error) {
	flight.token, flight.err, flight.completed = tok, err, true
	a.flight = nil
	close(flight.done)
}

// refreshAt returns when t is due for replacement.
func (a *oauth2Auth) refreshAt(t Token) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.refreshAtLocked(t)
}

// refreshAtLocked returns when t is due for replacement: never for a zero Expiry, at half its
// lifetime for a token the Filter obtained whose lifetime is not longer than twice the margin, and
// otherwise the margin before its Expiry. a.mu is held.
func (a *oauth2Auth) refreshAtLocked(t Token) time.Time {
	if t.Expiry.IsZero() {
		return farFuture()
	}

	if a.hasLast && a.last.AccessToken == t.AccessToken && a.last.Expiry.Equal(t.Expiry) {
		// Half the lifetime is the later of the two once the lifetime is at most twice the margin.
		// The margin is taken from a time, never from the lifetime, which it could overflow.
		lifetime := t.Expiry.Sub(a.obtained)
		half := a.obtained.Add(lifetime / 2)

		if !a.obtained.Add(lifetime).Add(-a.cfg.margin).After(half) {
			return half
		}
	}

	return t.Expiry.Add(-a.cfg.margin)
}

// unexpired reports whether t is valid at now: it has a zero Expiry or now is before it.
func unexpired(t Token, now time.Time) bool {
	return t.Expiry.IsZero() || now.Before(t.Expiry)
}

// farFuture returns a time after any a clock reads.
func farFuture() time.Time {
	return time.Unix(1<<62, 0)
}
