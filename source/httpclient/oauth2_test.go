package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/httpclient/httpclienttest"
)

const authOrigin = "https://api.test"

// authWaitLimit bounds every poll of these tests, so a condition never reached fails the test
// instead of hanging it.
const authWaitLimit = 10 * time.Second

// fakeSource is a TokenSource that hands out tok-1, tok-2, … in call order, each living lifetime
// on clock (no expiry when lifetime is zero). Call n fails with errs[n-1] when that is non-nil.
// While gate is non-nil, a call blocks until gate is closed or its context ends, returning the
// context's error.
type fakeSource struct {
	clock    *clocktest.Manual
	lifetime time.Duration
	errs     []error
	gate     chan struct{}

	calls atomic.Int32
}

func (s *fakeSource) Token(ctx context.Context) (Token, error) {
	n := int(s.calls.Add(1))

	if s.gate != nil {
		select {
		case <-s.gate:
		case <-ctx.Done():
			return Token{}, ctx.Err()
		}
	}

	if n <= len(s.errs) && s.errs[n-1] != nil {
		return Token{}, s.errs[n-1]
	}

	tok := Token{AccessToken: fmt.Sprintf("tok-%d", n)}
	if s.lifetime > 0 {
		tok.Expiry = s.clock.Now().Add(s.lifetime)
	}

	return tok, nil
}

func (s *fakeSource) count() int { return int(s.calls.Load()) }

// countingStore is a memory TokenStore that counts its Loads and fails them with loadErr, and its
// Saves with saveErr, when set.
type countingStore struct {
	TokenStore

	loadErr error
	saveErr error
	loads   atomic.Int32
}

func newCountingStore() *countingStore {
	return &countingStore{TokenStore: NewMemoryTokenStore()}
}

func (s *countingStore) Load(ctx context.Context) (Token, bool, error) {
	s.loads.Add(1)

	if s.loadErr != nil {
		return Token{}, false, s.loadErr
	}

	return s.TokenStore.Load(ctx)
}

func (s *countingStore) Save(ctx context.Context, t Token) error {
	if s.saveErr != nil {
		return s.saveErr
	}

	return s.TokenStore.Save(ctx, t)
}

// newAuth returns the auth Filter on src, bound to authOrigin on clk unless opts say otherwise,
// wrapped around a scripted Transport of steps.
func newAuth(t *testing.T, src TokenSource, clk *clocktest.Manual, opts []OAuth2Option, steps ...httpclienttest.Step) (Transport, *httpclienttest.Transport) {
	t.Helper()

	f, err := OAuth2(src, append([]OAuth2Option{WithOAuth2BoundOrigin(authOrigin), WithOAuth2Clock(clk)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}

	tr := httpclienttest.New(t, steps...)

	return f.Wrap(tr), tr
}

func newAuthRequest(t *testing.T, ctx context.Context, method, rawURL string, body io.Reader) *http.Request {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		t.Fatal(err)
	}

	return req
}

// roundTripStatus sends a GET of rawURL through tr and returns its status, closing the body.
func roundTripStatus(t *testing.T, tr Transport, rawURL string) int {
	t.Helper()

	resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, rawURL, nil))
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}

	_ = resp.Body.Close()

	return resp.StatusCode
}

// sentAuthorization returns the Authorization headers of the recorded requests, in call order.
func sentAuthorization(tr *httpclienttest.Transport) []string {
	var out []string
	for _, r := range tr.Requests() {
		out = append(out, r.Header.Get("Authorization"))
	}

	return out
}

// waitUntil polls cond until it holds, failing the test after authWaitLimit.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(authWaitLimit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s not reached within %v", what, authWaitLimit)
		}

		runtime.Gosched()
	}
}

func assertSent(t *testing.T, tr *httpclienttest.Transport, want ...string) {
	t.Helper()

	got := sentAuthorization(tr)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("Authorization sent = %q, want %q", got, want)
	}
}

func TestOAuth2FilterIsNamedAuthAtOrderAuth(t *testing.T) {
	t.Parallel()

	f, err := OAuth2(&fakeSource{})
	if err != nil {
		t.Fatal(err)
	}

	if f.Name() != "auth" || f.Order() != OrderAuth {
		t.Fatalf("Name, Order = %q, %d, want auth, %d", f.Name(), f.Order(), OrderAuth)
	}
}

func TestOAuth2RefusesConfiguration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		source TokenSource
		opts   []OAuth2Option
		field  string
	}{
		{"nil source", nil, nil, "Source"},
		{"nil store", &fakeSource{}, []OAuth2Option{WithOAuth2Store(nil)}, "Store"},
		{"nil clock", &fakeSource{}, []OAuth2Option{WithOAuth2Clock(nil)}, "Clock"},
		{"zero margin", &fakeSource{}, []OAuth2Option{WithOAuth2RefreshMargin(0)}, "RefreshMargin"},
		{"negative margin", &fakeSource{}, []OAuth2Option{WithOAuth2RefreshMargin(-time.Second)}, "RefreshMargin"},
		{"zero timeout", &fakeSource{}, []OAuth2Option{WithOAuth2RefreshTimeout(0)}, "RefreshTimeout"},
		{"negative timeout", &fakeSource{}, []OAuth2Option{WithOAuth2RefreshTimeout(-time.Second)}, "RefreshTimeout"},
		{"unparsable origin", &fakeSource{}, []OAuth2Option{WithOAuth2BoundOrigin("https://api.test/%zz")}, "BoundOrigin"},
		{"non-http origin", &fakeSource{}, []OAuth2Option{WithOAuth2BoundOrigin("ftp://api.test")}, "BoundOrigin"},
		{"relative origin", &fakeSource{}, []OAuth2Option{WithOAuth2BoundOrigin("/api")}, "BoundOrigin"},
		{"origin without host", &fakeSource{}, []OAuth2Option{WithOAuth2BoundOrigin("https://")}, "BoundOrigin"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f, err := OAuth2(tt.source, tt.opts...)

			var cfgErr *ConfigError
			if !errors.As(err, &cfgErr) || cfgErr.Field != tt.field {
				t.Fatalf("OAuth2() = %v, %v, want a *ConfigError for %s", f, err, tt.field)
			}
		})
	}
}

func TestOAuth2ReusesTheTokenUntilTheMargin(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(retryStart())
		src := &fakeSource{clock: clk, lifetime: 10 * time.Minute}
		tr, wire := newAuth(t, src, clk, nil,
			httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))

		roundTripStatus(t, tr, authOrigin+"/a")

		clk.Advance(10*time.Minute - 30*time.Second - time.Nanosecond)
		roundTripStatus(t, tr, authOrigin+"/b")
		synctest.Wait()

		if src.count() != 1 {
			t.Fatalf("token calls before the margin = %d, want 1", src.count())
		}

		clk.Advance(time.Nanosecond)
		roundTripStatus(t, tr, authOrigin+"/c")
		synctest.Wait()

		if src.count() != 2 {
			t.Fatalf("token calls inside the margin = %d, want 2", src.count())
		}

		roundTripStatus(t, tr, authOrigin+"/d")

		assertSent(t, wire, "Bearer tok-1", "Bearer tok-1", "Bearer tok-1", "Bearer tok-2")
	})
}

func TestOAuth2RefreshesAShortLivedTokenAtHalfItsLifetime(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(retryStart())
		src := &fakeSource{clock: clk, lifetime: 50 * time.Second}
		tr, wire := newAuth(t, src, clk, nil,
			httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))

		roundTripStatus(t, tr, authOrigin+"/a")

		clk.Advance(25*time.Second - time.Nanosecond)
		roundTripStatus(t, tr, authOrigin+"/b")
		synctest.Wait()

		if src.count() != 1 {
			t.Fatalf("token calls before half the lifetime = %d, want 1", src.count())
		}

		clk.Advance(time.Nanosecond)
		roundTripStatus(t, tr, authOrigin+"/c")
		synctest.Wait()
		roundTripStatus(t, tr, authOrigin+"/d")

		assertSent(t, wire, "Bearer tok-1", "Bearer tok-1", "Bearer tok-1", "Bearer tok-2")
	})
}

func TestOAuth2NeverRefreshesATokenWithoutExpiryBeforeA401(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(retryStart())
		src := &fakeSource{clock: clk}
		tr, wire := newAuth(t, src, clk, nil, httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))

		roundTripStatus(t, tr, authOrigin+"/a")
		clk.Advance(1000 * time.Hour)
		roundTripStatus(t, tr, authOrigin+"/b")
		synctest.Wait()

		if src.count() != 1 {
			t.Fatalf("token calls = %d, want 1", src.count())
		}

		assertSent(t, wire, "Bearer tok-1", "Bearer tok-1")
	})
}

func TestOAuth2ConcurrentRequestsMakeOneTokenCall(t *testing.T) {
	t.Parallel()

	const n = 20

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk, lifetime: time.Hour, gate: make(chan struct{})}
	store := newCountingStore()

	steps := make([]httpclienttest.Step, n)
	for i := range steps {
		steps[i] = httpclienttest.Respond(200, "")
	}

	tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store)}, steps...)

	errs := make(chan error, n)
	for range n {
		go func() {
			resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/x", nil))
			if err == nil {
				_ = resp.Body.Close()
			}
			errs <- err
		}()
	}

	// Every request has read the empty store, so each needs a token while the one call is held.
	waitUntil(t, "every request loading the store", func() bool { return store.loads.Load() == n })
	waitUntil(t, "the token call", func() bool { return src.count() == 1 })
	close(src.gate)

	for range n {
		if err := <-errs; err != nil {
			t.Fatalf("RoundTrip: %v", err)
		}
	}

	if src.count() != 1 {
		t.Fatalf("token calls = %d, want 1", src.count())
	}

	for _, got := range sentAuthorization(wire) {
		if got != "Bearer tok-1" {
			t.Fatalf("Authorization = %q, want Bearer tok-1", got)
		}
	}
}

func TestOAuth2WaiterCancellationLeavesTheRefreshToTheOthers(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk, lifetime: time.Hour, gate: make(chan struct{})}
	store := newCountingStore()
	tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store)}, httpclienttest.Respond(200, ""))

	first, cancel := context.WithCancel(context.Background())
	firstErr := make(chan error, 1)

	go func() {
		_, err := tr.RoundTrip(newAuthRequest(t, first, http.MethodGet, authOrigin+"/a", nil))
		firstErr <- err
	}()

	waitUntil(t, "the token call", func() bool { return src.count() == 1 })

	secondErr := make(chan error, 1)

	go func() {
		resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/b", nil))
		if err == nil {
			_ = resp.Body.Close()
		}
		secondErr <- err
	}()

	waitUntil(t, "the second request loading the store", func() bool { return store.loads.Load() == 2 })

	cancel()

	if err := <-firstErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("first RoundTrip = %v, want context.Canceled", err)
	}

	close(src.gate)

	if err := <-secondErr; err != nil {
		t.Fatalf("second RoundTrip = %v, want nil", err)
	}

	if src.count() != 1 {
		t.Fatalf("token calls = %d, want 1", src.count())
	}

	assertSent(t, wire, "Bearer tok-1")
}

func TestOAuth2RefreshFailsWhenItsTimeoutElapses(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk, gate: make(chan struct{})}
	tr, _ := newAuth(t, src, clk, []OAuth2Option{WithOAuth2RefreshTimeout(5 * time.Second)})

	errc := make(chan error, 1)

	go func() {
		_, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/a", nil))
		errc <- err
	}()

	waitUntil(t, "the token call", func() bool { return src.count() == 1 && clk.Pending() == 1 })
	clk.Advance(5 * time.Second)

	err := <-errc

	var endpoint *TokenEndpointError
	if !errors.As(err, &endpoint) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RoundTrip = %v, want a *TokenEndpointError matching context.DeadlineExceeded", err)
	}
}

func TestOAuth2RefreshTimeoutOverATransportCancellationMatchesDeadlineExceeded(t *testing.T) {
	t.Parallel()

	const endpointURL = "https://idp.test/token"

	clk := clocktest.New(retryStart())
	blocked := make(chan struct{})
	idp := TransportFunc(func(req *http.Request) (*http.Response, error) {
		close(blocked)
		<-req.Context().Done()

		return nil, context.Canceled
	})

	src, err := ClientCredentials(endpointURL, "id", "secret", WithClientCredentialsTransport(idp), WithClientCredentialsClock(clk))
	if err != nil {
		t.Fatal(err)
	}

	tr, _ := newAuth(t, src, clk, []OAuth2Option{WithOAuth2RefreshTimeout(5 * time.Second)})

	errc := make(chan error, 1)

	go func() {
		_, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/a", nil))
		errc <- err
	}()

	<-blocked
	waitUntil(t, "the refresh timer", func() bool { return clk.Pending() == 1 })
	clk.Advance(5 * time.Second)

	err = <-errc

	var endpoint *TokenEndpointError
	if !errors.As(err, &endpoint) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RoundTrip = %v, want a *TokenEndpointError matching context.DeadlineExceeded", err)
	}
}

// saveBlockingStore is a memory TokenStore whose first Save blocks until release is closed,
// ignoring its context.
type saveBlockingStore struct {
	TokenStore

	release chan struct{}
	saves   atomic.Int32
}

func (s *saveBlockingStore) Save(ctx context.Context, t Token) error {
	if s.saves.Add(1) == 1 {
		<-s.release
	}

	return s.TokenStore.Save(ctx, t)
}

func TestOAuth2RefreshTimeoutEndsARefreshWhoseSaveIgnoresItsContext(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk, lifetime: time.Hour}
	store := &saveBlockingStore{TokenStore: NewMemoryTokenStore(), release: make(chan struct{})}

	tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store), WithOAuth2RefreshTimeout(5 * time.Second)},
		httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))

	errc := make(chan error, 1)

	go func() {
		_, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/a", nil))
		errc <- err
	}()

	waitUntil(t, "the blocked Save", func() bool { return store.saves.Load() == 1 && clk.Pending() == 1 })
	clk.Advance(5 * time.Second)

	var endpoint *TokenEndpointError
	if err := <-errc; !errors.As(err, &endpoint) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RoundTrip = %v, want a *TokenEndpointError matching context.DeadlineExceeded", err)
	}

	statusc := make(chan int, 1)

	go func() { statusc <- roundTripStatus(t, tr, authOrigin+"/b") }()

	// The second refresh waits for the worker the blocked Save holds.
	waitUntil(t, "the second refresh timer", func() bool { return clk.Pending() == 1 })

	if src.count() != 1 {
		t.Fatalf("token calls while the Save is blocked = %d, want 1", src.count())
	}

	close(store.release)

	if status := <-statusc; status != 200 {
		t.Fatalf("status = %d, want 200", status)
	}

	roundTripStatus(t, tr, authOrigin+"/c")

	if src.count() != 2 {
		t.Fatalf("token calls = %d, want 2", src.count())
	}

	assertSent(t, wire, "Bearer tok-2", "Bearer tok-2")
}

// ignoringSource is a TokenSource that hands out tok-1, tok-2, … in call order, with no expiry. Its
// first call blocks until release is closed, ignoring its context.
type ignoringSource struct {
	release chan struct{}
	calls   atomic.Int32
}

func (s *ignoringSource) Token(context.Context) (Token, error) {
	n := s.calls.Add(1)
	if n == 1 {
		<-s.release
	}

	return Token{AccessToken: fmt.Sprintf("tok-%d", n)}, nil
}

// savingStore is a memory TokenStore that records the access tokens it is asked to save.
type savingStore struct {
	TokenStore

	mu    sync.Mutex
	saved []string
}

func (s *savingStore) Save(ctx context.Context, t Token) error {
	s.mu.Lock()
	s.saved = append(s.saved, t.AccessToken)
	s.mu.Unlock()

	return s.TokenStore.Save(ctx, t)
}

func (s *savingStore) savedTokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.saved...)
}

// timeOutFirstRefresh sends a request through tr, whose first token call src holds, and advances
// clk past the refresh timeout of 5 seconds, failing the test unless the request fails with it.
func timeOutFirstRefresh(t *testing.T, tr Transport, src *ignoringSource, clk *clocktest.Manual) {
	t.Helper()

	errc := make(chan error, 1)

	go func() {
		_, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/a", nil))
		errc <- err
	}()

	waitUntil(t, "the blocked token call", func() bool { return src.calls.Load() == 1 && clk.Pending() == 1 })
	clk.Advance(5 * time.Second)

	if err := <-errc; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RoundTrip = %v, want an error matching context.DeadlineExceeded", err)
	}
}

func TestOAuth2DoesNotSaveATokenTheSourceReturnsAfterTheTimeout(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &ignoringSource{release: make(chan struct{})}
	store := &savingStore{TokenStore: NewMemoryTokenStore()}
	tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store), WithOAuth2RefreshTimeout(5 * time.Second)},
		httpclienttest.Respond(200, ""))

	timeOutFirstRefresh(t, tr, src, clk)
	close(src.release)

	roundTripStatus(t, tr, authOrigin+"/b")

	if got := store.savedTokens(); len(got) != 1 || got[0] != "tok-2" {
		t.Fatalf("saved = %q, want [tok-2]", got)
	}

	assertSent(t, wire, "Bearer tok-2")
}

func TestOAuth2RefreshDoesNotCallTheSourceWhileATimedOutOneRuns(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &ignoringSource{release: make(chan struct{})}
	tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2RefreshTimeout(5 * time.Second)}, httpclienttest.Respond(200, ""))

	timeOutFirstRefresh(t, tr, src, clk)

	// The second refresh times out waiting for the worker the first token call holds, and never
	// calls the source.
	errc := make(chan error, 1)

	go func() {
		_, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/b", nil))
		errc <- err
	}()

	waitUntil(t, "the second refresh timer", func() bool { return clk.Pending() == 1 })
	clk.Advance(5 * time.Second)

	if err := <-errc; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second RoundTrip = %v, want an error matching context.DeadlineExceeded", err)
	}

	close(src.release)

	roundTripStatus(t, tr, authOrigin+"/c")

	if n := src.calls.Load(); n != 2 {
		t.Fatalf("token calls = %d, want 2", n)
	}

	assertSent(t, wire, "Bearer tok-2")
}

// sendAuth sends a GET of rawURL through tr in a goroutine and returns the channel its error arrives
// on, closing the body of a response.
func sendAuth(t *testing.T, tr Transport, rawURL string) <-chan error {
	t.Helper()

	errc := make(chan error, 1)

	go func() {
		resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, rawURL, nil))
		if err == nil {
			_ = resp.Body.Close()
		}

		errc <- err
	}()

	return errc
}

func TestOAuth2RefreshAbandonsAWorkerHeldForThreeTimeouts(t *testing.T) {
	t.Parallel()

	const timeout = 5 * time.Second

	tests := []struct {
		name     string
		start    time.Duration // when the last refresh starts, after the first took the worker
		abandons bool
	}{
		{"one nanosecond before three timeouts", 3*timeout - time.Nanosecond, false},
		{"at three timeouts", 3 * timeout, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				clk := clocktest.New(retryStart())
				src := &ignoringSource{release: make(chan struct{})}
				store := &savingStore{TokenStore: NewMemoryTokenStore()}
				var steps []httpclienttest.Step
				if tc.abandons {
					steps = append(steps, httpclienttest.Respond(200, ""))
				}

				tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store), WithOAuth2RefreshTimeout(timeout)}, steps...)

				// The first refresh takes the worker, and its token call never returns while it
				// runs.
				errc := sendAuth(t, tr, authOrigin+"/a")
				synctest.Wait()
				clk.Advance(timeout)

				if err := <-errc; !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("first RoundTrip = %v, want an error matching context.DeadlineExceeded", err)
				}

				// A refresh starting before three timeouts waits for the worker and fails at its
				// own timeout.
				errc = sendAuth(t, tr, authOrigin+"/b")
				synctest.Wait()
				clk.Advance(timeout)

				if err := <-errc; !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("second RoundTrip = %v, want an error matching context.DeadlineExceeded", err)
				}

				if n := src.calls.Load(); n != 1 {
					t.Fatalf("token calls while the worker is held = %d, want 1", n)
				}

				clk.Advance(tc.start - 2*timeout)

				errc = sendAuth(t, tr, authOrigin+"/c")
				synctest.Wait()

				if !tc.abandons {
					clk.Advance(timeout)

					if err := <-errc; !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("last RoundTrip = %v, want an error matching context.DeadlineExceeded", err)
					}

					if n := src.calls.Load(); n != 1 {
						t.Fatalf("token calls = %d, want 1", n)
					}

					close(src.release)
					synctest.Wait()

					return
				}

				if err := <-errc; err != nil {
					t.Fatalf("last RoundTrip = %v, want it to succeed", err)
				}

				assertSent(t, wire, "Bearer tok-2")

				// The abandoned token call returns: its token is never saved.
				close(src.release)
				synctest.Wait()

				if got := store.savedTokens(); len(got) != 1 || got[0] != "tok-2" {
					t.Fatalf("saved = %q, want [tok-2]", got)
				}

				if tok, ok, _ := store.Load(context.Background()); !ok || tok.AccessToken != "tok-2" {
					t.Fatalf("stored = %q, %v, want tok-2", tok.AccessToken, ok)
				}
			})
		})
	}
}

// gatedSource is a TokenSource that hands out tok-1, tok-2, … in call order, with no expiry. Call n
// blocks until gates[n-1] is closed, ignoring its context, when there is such a gate.
type gatedSource struct {
	gates []chan struct{}
	calls atomic.Int32
}

func newGatedSource(n int) *gatedSource {
	s := &gatedSource{}
	for range n {
		s.gates = append(s.gates, make(chan struct{}))
	}

	return s
}

func (s *gatedSource) Token(context.Context) (Token, error) {
	n := int(s.calls.Add(1))
	if n <= len(s.gates) {
		<-s.gates[n-1]
	}

	return Token{AccessToken: fmt.Sprintf("tok-%d", n)}, nil
}

// expectTimeout fails the test unless errc delivers an error matching context.DeadlineExceeded.
func expectTimeout(t *testing.T, what string, errc <-chan error) {
	t.Helper()

	if err := <-errc; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%s RoundTrip = %v, want an error matching context.DeadlineExceeded", what, err)
	}
}

func TestOAuth2RefreshCountsTheWorkerHeldFromWhenItTookTheSlot(t *testing.T) {
	t.Parallel()

	const timeout = 4 * time.Second

	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(retryStart())
		src := newGatedSource(2)
		tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2RefreshTimeout(timeout)}, httpclienttest.Respond(200, ""))

		errc := sendAuth(t, tr, authOrigin+"/a")
		synctest.Wait()
		clk.Advance(timeout)
		expectTimeout(t, "first", errc)

		// The second refresh waits for the worker, and takes it half a timeout later, when the first
		// token call returns.
		errc = sendAuth(t, tr, authOrigin+"/b")
		synctest.Wait()
		clk.Advance(timeout / 2)
		close(src.gates[0])
		synctest.Wait()

		if n := src.calls.Load(); n != 2 {
			t.Fatalf("token calls once the worker is free = %d, want 2", n)
		}

		clk.Advance(timeout / 2)
		expectTimeout(t, "second", errc)

		// One nanosecond before three timeouts after the second refresh took the worker, though more
		// than three after it started, the third refresh waits for it.
		clk.Advance(3*timeout - timeout/2 - time.Nanosecond)

		errc = sendAuth(t, tr, authOrigin+"/c")
		synctest.Wait()
		clk.Advance(timeout)
		expectTimeout(t, "third", errc)

		if n := src.calls.Load(); n != 2 {
			t.Fatalf("token calls before three timeouts of holding = %d, want 2", n)
		}

		if err := <-sendAuth(t, tr, authOrigin+"/d"); err != nil {
			t.Fatalf("fourth RoundTrip = %v, want it to succeed", err)
		}

		assertSent(t, wire, "Bearer tok-3")

		close(src.gates[1])
		synctest.Wait()
	})
}

func TestOAuth2RefreshNeverAbandonsAWorkerInsideASave(t *testing.T) {
	t.Parallel()

	const timeout = 5 * time.Second

	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(retryStart())
		src := &fakeSource{clock: clk, lifetime: time.Hour}
		store := &saveBlockingStore{TokenStore: NewMemoryTokenStore(), release: make(chan struct{})}
		tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store), WithOAuth2RefreshTimeout(timeout)},
			httpclienttest.Respond(200, ""))

		errc := sendAuth(t, tr, authOrigin+"/a")
		synctest.Wait()
		clk.Advance(timeout)
		expectTimeout(t, "first", errc)

		// Long past three timeouts, the refresh waits for the Save and fails at its own timeout.
		clk.Advance(10 * timeout)

		errc = sendAuth(t, tr, authOrigin+"/b")
		synctest.Wait()
		clk.Advance(timeout)
		expectTimeout(t, "second", errc)

		if n := src.count(); n != 1 {
			t.Fatalf("token calls while the Save is blocked = %d, want 1", n)
		}

		if n := store.saves.Load(); n != 1 {
			t.Fatalf("saves while the Save is blocked = %d, want 1", n)
		}

		close(store.release)
		synctest.Wait()

		if err := <-sendAuth(t, tr, authOrigin+"/c"); err != nil {
			t.Fatalf("third RoundTrip = %v, want it to succeed", err)
		}

		if n := src.count(); n != 1 {
			t.Fatalf("token calls = %d, want 1", n)
		}

		assertSent(t, wire, "Bearer tok-1")
	})
}

func TestOAuth2RefreshAbandonsOneWorkerAtATime(t *testing.T) {
	t.Parallel()

	const timeout = 5 * time.Second

	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(retryStart())
		src := newGatedSource(2)
		store := &savingStore{TokenStore: NewMemoryTokenStore()}
		tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store), WithOAuth2RefreshTimeout(timeout)},
			httpclienttest.Respond(200, ""))

		errc := sendAuth(t, tr, authOrigin+"/a")
		synctest.Wait()
		clk.Advance(timeout)
		expectTimeout(t, "first", errc)

		// At three timeouts the second refresh abandons the first, and its own token call hangs.
		clk.Advance(2 * timeout)

		errc = sendAuth(t, tr, authOrigin+"/b")
		synctest.Wait()

		if n := src.calls.Load(); n != 2 {
			t.Fatalf("token calls once the first worker is abandoned = %d, want 2", n)
		}

		clk.Advance(timeout)
		expectTimeout(t, "second", errc)

		// The second refresh has held its worker four timeouts, but the abandoned first one still
		// runs, so the third refresh waits.
		clk.Advance(3 * timeout)

		errc = sendAuth(t, tr, authOrigin+"/c")
		synctest.Wait()
		clk.Advance(timeout)
		expectTimeout(t, "third", errc)

		if n := src.calls.Load(); n != 2 {
			t.Fatalf("token calls while an abandoned worker runs = %d, want 2", n)
		}

		// Once the abandoned token call returns, the next refresh abandons the second worker.
		close(src.gates[0])
		synctest.Wait()

		if err := <-sendAuth(t, tr, authOrigin+"/d"); err != nil {
			t.Fatalf("fourth RoundTrip = %v, want it to succeed", err)
		}

		assertSent(t, wire, "Bearer tok-3")

		close(src.gates[1])
		synctest.Wait()

		if got := store.savedTokens(); len(got) != 1 || got[0] != "tok-3" {
			t.Fatalf("saved = %q, want [tok-3]", got)
		}
	})
}

// swappableStore is a memory TokenStore a test can replace the token of, or empty.
type swappableStore struct {
	mu  sync.Mutex
	tok Token
	set bool
}

func (s *swappableStore) Load(context.Context) (Token, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.tok, s.set, nil
}

func (s *swappableStore) Save(_ context.Context, t Token) error {
	s.put(t)

	return nil
}

func (s *swappableStore) put(t Token) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.tok, s.set = t, true
}

func (s *swappableStore) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.tok, s.set = Token{}, false
}

func TestOAuth2RefreshesWhenTheStoredTokenOfAnotherWriterIsRejected(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}
	store := &swappableStore{}
	tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store)},
		httpclienttest.Respond(200, ""), httpclienttest.Respond(401, ""), httpclienttest.Respond(200, ""))

	roundTripStatus(t, tr, authOrigin+"/a")
	store.put(Token{AccessToken: "other"})

	if got := roundTripStatus(t, tr, authOrigin+"/b"); got != 200 {
		t.Fatalf("status = %d, want 200", got)
	}

	assertSent(t, wire, "Bearer tok-1", "Bearer other", "Bearer tok-2")
}

func TestOAuth2RefreshesWhenTheStoreIsEmptiedAfterARefresh(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}
	store := &swappableStore{}
	tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store)},
		httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))

	roundTripStatus(t, tr, authOrigin+"/a")
	store.clear()
	roundTripStatus(t, tr, authOrigin+"/b")

	assertSent(t, wire, "Bearer tok-1", "Bearer tok-2")
}

// forgettingStore is a TokenStore that keeps nothing: every Load finds it empty.
type forgettingStore struct{}

func (forgettingStore) Load(context.Context) (Token, bool, error) { return Token{}, false, nil }

func (forgettingStore) Save(context.Context, Token) error { return nil }

func TestOAuth2SendsTheRefreshedTokenWhenTheStoreDoesNotKeepIt(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk, errs: []error{nil, errors.New("a second token call")}}
	tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(forgettingStore{})}, httpclienttest.Respond(200, ""))

	roundTripStatus(t, tr, authOrigin+"/a")

	if src.count() != 1 {
		t.Fatalf("token calls = %d, want 1", src.count())
	}

	assertSent(t, wire, "Bearer tok-1")
}

func TestOAuth2MaximalMarginDoesNotRefreshEveryRequest(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(retryStart())
		src := &fakeSource{clock: clk, lifetime: time.Hour}
		tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2RefreshMargin(math.MaxInt64)},
			httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))

		roundTripStatus(t, tr, authOrigin+"/a")
		roundTripStatus(t, tr, authOrigin+"/b")
		synctest.Wait()

		if src.count() != 1 {
			t.Fatalf("token calls = %d, want 1", src.count())
		}

		assertSent(t, wire, "Bearer tok-1", "Bearer tok-1")
	})
}

func TestOAuth2FailedRefreshInsideTheMarginLeavesRequestsTheValidToken(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(retryStart())
		refused := &TokenRefusedError{Endpoint: "https://auth.test/token", StatusCode: 400, Code: "invalid_grant"}
		src := &fakeSource{clock: clk, lifetime: 10 * time.Minute, errs: []error{nil, refused, refused, refused}}
		tr, wire := newAuth(t, src, clk, nil,
			httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))

		roundTripStatus(t, tr, authOrigin+"/a")

		clk.Advance(10*time.Minute - 15*time.Second)

		// A failed refresh is not kept: each request inside the margin starts another.
		for want := 2; want <= 3; want++ {
			roundTripStatus(t, tr, authOrigin+"/b")
			synctest.Wait()

			if src.count() != want {
				t.Fatalf("token calls inside the margin = %d, want %d", src.count(), want)
			}
		}

		clk.Advance(15 * time.Second)

		resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/c", nil))

		var got *TokenRefusedError
		if resp != nil || !errors.As(err, &got) {
			t.Fatalf("RoundTrip at expiry = %v, %v, want a nil response and a *TokenRefusedError", resp, err)
		}

		roundTripStatus(t, tr, authOrigin+"/d")

		assertSent(t, wire, "Bearer tok-1", "Bearer tok-1", "Bearer tok-1", "Bearer tok-5")
	})
}

func TestOAuth2RequestsInsideTheMarginShareARefreshWithoutWaiting(t *testing.T) {
	t.Parallel()

	const n = 20

	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(retryStart())
		src := &fakeSource{clock: clk, lifetime: time.Hour, gate: make(chan struct{})}
		store := &swappableStore{}
		store.put(Token{AccessToken: "stored", Expiry: clk.Now().Add(29 * time.Second)})

		steps := make([]httpclienttest.Step, n+1)
		want := make([]string, n+1)
		for i := range steps {
			steps[i], want[i] = httpclienttest.Respond(200, ""), "Bearer stored"
		}
		want[n] = "Bearer tok-1"

		tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store)}, steps...)

		var errcs []<-chan error
		for range n {
			errcs = append(errcs, sendAuth(t, tr, authOrigin+"/a"))
		}

		synctest.Wait()

		sent, calls := wire.Calls(), src.count()
		close(src.gate)

		for _, errc := range errcs {
			if err := <-errc; err != nil {
				t.Fatalf("RoundTrip = %v, want it to succeed", err)
			}
		}

		if sent != n || calls != 1 {
			t.Fatalf("sends, token calls while the refresh is held = %d, %d, want %d, 1", sent, calls, n)
		}

		synctest.Wait()
		roundTripStatus(t, tr, authOrigin+"/b")

		if src.count() != 1 {
			t.Fatalf("token calls = %d, want 1", src.count())
		}

		assertSent(t, wire, want...)
	})
}

func TestOAuth2RequestsWaitForAHungRefreshOnlyOnceTheTokenExpires(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(retryStart())
		src := &fakeSource{clock: clk, gate: make(chan struct{})}
		store := &swappableStore{}
		store.put(Token{AccessToken: "stored", Expiry: clk.Now().Add(29 * time.Second)})
		tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store)},
			httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))

		first := sendAuth(t, tr, authOrigin+"/a")
		synctest.Wait()

		clk.Advance(29*time.Second - time.Nanosecond)

		second := sendAuth(t, tr, authOrigin+"/b")
		synctest.Wait()

		clk.Advance(time.Nanosecond)

		// The token has expired, so this request waits for the refresh the first one started, which
		// times out a second later.
		third := sendAuth(t, tr, authOrigin+"/c")
		synctest.Wait()

		select {
		case err := <-third:
			t.Errorf("RoundTrip at expiry = %v before the refresh ended, want it to wait", err)
		default:
			clk.Advance(time.Second)
			expectTimeout(t, "third", third)
		}

		for _, errc := range []<-chan error{first, second} {
			if err := <-errc; err != nil {
				t.Errorf("RoundTrip before the expiry = %v, want it to succeed", err)
			}
		}

		if src.count() != 1 {
			t.Errorf("token calls = %d, want 1", src.count())
		}

		assertSent(t, wire, "Bearer stored", "Bearer stored")
	})
}

func TestOAuth2ARejectedTokenInsideTheMarginWaitsForTheRefresh(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(retryStart())
		src := &fakeSource{clock: clk, gate: make(chan struct{})}
		store := &swappableStore{}
		store.put(Token{AccessToken: "stored", Expiry: clk.Now().Add(time.Hour)})
		tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store)},
			httpclienttest.Respond(401, ""), httpclienttest.Respond(200, ""))

		// The body cannot be sent again, so the 401 marks the token rejected.
		resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodPost, authOrigin+"/a", io.NopCloser(strings.NewReader("payload"))))
		if err != nil {
			t.Fatal(err)
		}

		_ = resp.Body.Close()

		clk.Advance(time.Hour - 10*time.Second)

		errc := sendAuth(t, tr, authOrigin+"/b")
		synctest.Wait()

		sent := wire.Calls()
		close(src.gate)

		if err := <-errc; err != nil {
			t.Fatalf("RoundTrip = %v, want it to succeed", err)
		}

		if sent != 1 {
			t.Fatalf("sends while the refresh is held = %d, want 1", sent)
		}

		assertSent(t, wire, "Bearer stored", "Bearer tok-1")
	})
}

func TestOAuth2StoreErrorsFailTheRequest(t *testing.T) {
	t.Parallel()

	loadErr := errors.New("load failed")
	saveErr := errors.New("save failed")

	tests := []struct {
		name  string
		store *countingStore
		want  error
	}{
		{"load", &countingStore{TokenStore: NewMemoryTokenStore(), loadErr: loadErr}, loadErr},
		{"save", &countingStore{TokenStore: NewMemoryTokenStore(), saveErr: saveErr}, saveErr},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			clk := clocktest.New(retryStart())
			tr, _ := newAuth(t, &fakeSource{clock: clk}, clk, []OAuth2Option{WithOAuth2Store(tt.store)})

			body := newTrackedBody("payload")

			resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodPost, authOrigin+"/a", body))
			if resp != nil || !errors.Is(err, tt.want) {
				t.Fatalf("RoundTrip = %v, %v, want a nil response and %v", resp, err, tt.want)
			}

			if !body.closed.Load() {
				t.Fatal("request body not closed")
			}
		})
	}
}

func TestOAuth2SendsNoTokenToAnotherOrigin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		url  string
		host string
	}{
		{"another host", "https://other.test/a", ""},
		{"another scheme", "http://api.test/a", ""},
		{"another port", "https://api.test:8443/a", ""},
		{"a Host override", authOrigin + "/a", "other.test"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			clk := clocktest.New(retryStart())
			src := &fakeSource{clock: clk}
			tr, wire := newAuth(t, src, clk, nil, httpclienttest.Respond(401, "denied"))

			req := newAuthRequest(t, context.Background(), http.MethodGet, tt.url, nil)
			req.Host = tt.host
			req.Header.Set("Authorization", "Basic caller")

			resp, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}

			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()

			if resp.StatusCode != 401 || string(body) != "denied" {
				t.Fatalf("response = %d %q, want the 401 untouched", resp.StatusCode, body)
			}

			if src.count() != 0 || wire.Calls() != 1 {
				t.Fatalf("token calls, sends = %d, %d, want 0, 1", src.count(), wire.Calls())
			}

			assertSent(t, wire, "Basic caller")
		})
	}
}

func TestOAuth2MatchesTheOriginWithDefaultPortAndCase(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	tr, wire := newAuth(t, &fakeSource{clock: clk}, clk, nil, httpclienttest.Respond(200, ""))

	roundTripStatus(t, tr, "HTTPS://API.test:443/a")

	assertSent(t, wire, "Bearer tok-1")
}

func TestOAuth2WithoutOriginOrBaseURLIsAConfigError(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}

	f, err := OAuth2(src, WithOAuth2Clock(clk))
	if err != nil {
		t.Fatal(err)
	}

	wire := httpclienttest.New(t)
	body := newTrackedBody("payload")

	resp, err := f.Wrap(wire).RoundTrip(newAuthRequest(t, context.Background(), http.MethodPost, authOrigin+"/a", body))

	var cfgErr *ConfigError
	if resp != nil || !errors.As(err, &cfgErr) || cfgErr.Field != "BoundOrigin" {
		t.Fatalf("RoundTrip = %v, %v, want a nil response and a *ConfigError for BoundOrigin", resp, err)
	}

	if !body.closed.Load() {
		t.Fatal("request body not closed")
	}

	if src.count() != 0 {
		t.Fatalf("token calls = %d, want 0", src.count())
	}
}

func TestOAuth2SharedByTwoClientsSendsNoTokenFromTheSecond(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}

	f, err := OAuth2(src, WithOAuth2Clock(clk))
	if err != nil {
		t.Fatal(err)
	}

	wire := httpclienttest.New(t, httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))

	first, err := New(WithBaseURL(authOrigin), WithEngine(wire), WithFilter(f))
	if err != nil {
		t.Fatal(err)
	}

	second, err := New(WithBaseURL("https://other.test"), WithEngine(wire), WithFilter(f))
	if err != nil {
		t.Fatal(err)
	}

	if err := first.Get("/a").Do(context.Background()); err != nil {
		t.Fatal(err)
	}

	if err := second.Get("/b").Do(context.Background()); err != nil {
		t.Fatal(err)
	}

	assertSent(t, wire, "Bearer tok-1", "")

	if src.count() != 1 {
		t.Fatalf("token calls = %d, want 1", src.count())
	}
}

func TestOAuth2BindsTheClientsBaseURLWhenAnAttrEditsTheBaseURLAttribute(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}

	f, err := OAuth2(src, WithOAuth2Clock(clk))
	if err != nil {
		t.Fatal(err)
	}

	wire := httpclienttest.New(t, httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))

	first, err := New(WithBaseURL(authOrigin), WithEngine(wire), WithFilter(f))
	if err != nil {
		t.Fatal(err)
	}

	edit := func(a *Attributes) {
		if u, ok := BaseURL(a); ok {
			u.Host = "other.test"
		}
	}

	if err := first.Get("/a").Attr(edit).Do(context.Background()); err != nil {
		t.Fatal(err)
	}

	second, err := New(WithBaseURL("https://other.test"), WithEngine(wire), WithFilter(f))
	if err != nil {
		t.Fatal(err)
	}

	if err := second.Get("/b").Do(context.Background()); err != nil {
		t.Fatal(err)
	}

	assertSent(t, wire, "Bearer tok-1", "")
}

func TestOAuth2DoesNotBindToTheBaseURLOfAnotherClientOnASharedContext(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}

	f, err := OAuth2(src, WithOAuth2Clock(clk))
	if err != nil {
		t.Fatal(err)
	}

	wire := httpclienttest.New(t, httpclienttest.Respond(200, ""))

	withBase, err := New(WithBaseURL(authOrigin), WithEngine(wire))
	if err != nil {
		t.Fatal(err)
	}

	withoutBase, err := New(WithEngine(wire), WithFilter(f))
	if err != nil {
		t.Fatal(err)
	}

	ctx := WithAttributes(context.Background())

	if err := withBase.Get("/a").Do(ctx); err != nil {
		t.Fatal(err)
	}

	err = withoutBase.Get(authOrigin + "/b").Do(ctx)

	var cfgErr *ConfigError
	if !errors.As(err, &cfgErr) || cfgErr.Field != "BoundOrigin" {
		t.Fatalf("Do = %v, want a *ConfigError for BoundOrigin", err)
	}

	if src.count() != 0 {
		t.Fatalf("token calls = %d, want 0", src.count())
	}
}

func TestOAuth2DoesNotBindToTheBaseURLOfAClientSendingInsideTheChain(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}

	f, err := OAuth2(src, WithOAuth2Clock(clk))
	if err != nil {
		t.Fatal(err)
	}

	otherWire := httpclienttest.New(t, httpclienttest.Respond(200, ""))

	withBase, err := New(WithBaseURL(authOrigin), WithEngine(otherWire))
	if err != nil {
		t.Fatal(err)
	}

	nested := NewFilter("nested", OrderAuth-1, func(next Transport) Transport {
		return TransportFunc(func(req *http.Request) (*http.Response, error) {
			if err := withBase.Get("/a").Do(req.Context()); err != nil {
				return nil, err
			}

			return next.RoundTrip(req)
		})
	})

	wire := httpclienttest.New(t)

	withoutBase, err := New(WithEngine(wire), WithFilter(nested), WithFilter(f))
	if err != nil {
		t.Fatal(err)
	}

	err = withoutBase.Get(authOrigin + "/b").Do(context.Background())

	var cfgErr *ConfigError
	if !errors.As(err, &cfgErr) || cfgErr.Field != "BoundOrigin" {
		t.Fatalf("Do = %v, want a *ConfigError for BoundOrigin", err)
	}

	if src.count() != 0 {
		t.Fatalf("token calls = %d, want 0", src.count())
	}

	assertSent(t, otherWire, "")
	assertSent(t, wire)
}

func TestOAuth2DoesNotBindToTheBaseURLOfAClientSendingConcurrentlyOnASharedContext(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}

	f, err := OAuth2(src, WithOAuth2Clock(clk))
	if err != nil {
		t.Fatal(err)
	}

	var bearers atomic.Int32

	engine := TransportFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "" {
			bearers.Add(1)
		}

		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})

	withBase, err := New(WithBaseURL(authOrigin), WithEngine(engine))
	if err != nil {
		t.Fatal(err)
	}

	withoutBase, err := New(WithEngine(engine), WithFilter(f))
	if err != nil {
		t.Fatal(err)
	}

	ctx := WithAttributes(context.Background())

	const rounds = 200

	var (
		wg      sync.WaitGroup
		unbound atomic.Int32
	)

	errs := make(chan error, rounds)

	for i := range rounds {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if i%2 == 0 {
				if err := withBase.Get("/a").Do(ctx); err != nil {
					errs <- err
				}

				return
			}

			var cfgErr *ConfigError
			if err := withoutBase.Get(authOrigin + "/b").Do(ctx); errors.As(err, &cfgErr) && cfgErr.Field == "BoundOrigin" {
				unbound.Add(1)
			} else {
				errs <- fmt.Errorf("Do without a base URL = %w, want a *ConfigError for BoundOrigin", err)
			}
		}()
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatal(err)
	}

	if got := unbound.Load(); got != rounds/2 {
		t.Fatalf("BoundOrigin errors = %d, want %d", got, rounds/2)
	}

	if src.count() != 0 || bearers.Load() != 0 {
		t.Fatalf("token calls = %d, requests with a token = %d, want 0 and 0", src.count(), bearers.Load())
	}
}

func TestOAuth2ReplacesTheAuthorizationHeaderOnAClone(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	tr, wire := newAuth(t, &fakeSource{clock: clk}, clk, nil, httpclienttest.Respond(200, ""))

	req := newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/a", nil)
	req.Header.Set("Authorization", "Bearer caller")
	req.Header.Set("X-Request", "kept")
	// net/http sends a header under the key it is stored with, so a lowercase key is a second
	// Authorization header unless it is removed too.
	lower := "authorization"
	req.Header[lower] = []string{"Basic lower"}

	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	sent := wire.Requests()[0].Header
	if got := sent.Values("Authorization"); len(got) != 1 || got[0] != "Bearer tok-1" {
		t.Fatalf("sent Authorization = %q, want [Bearer tok-1]", got)
	}

	if _, ok := sent[lower]; ok {
		t.Fatal("sent request keeps the lowercase authorization key")
	}

	if got := sent.Get("X-Request"); got != "kept" {
		t.Fatalf("sent X-Request = %q, want kept", got)
	}

	if req.Header.Get("Authorization") != "Bearer caller" || req.Header[lower][0] != "Basic lower" {
		t.Fatalf("caller's request header changed: %v", req.Header)
	}
}

func TestOAuth2UsesAReplacementStore(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	store := NewMemoryTokenStore()

	if err := store.Save(context.Background(), Token{AccessToken: "seeded"}); err != nil {
		t.Fatal(err)
	}

	src := &fakeSource{clock: clk}
	tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store)},
		httpclienttest.Respond(200, ""), httpclienttest.Respond(401, ""), httpclienttest.Respond(200, ""))

	roundTripStatus(t, tr, authOrigin+"/a")
	roundTripStatus(t, tr, authOrigin+"/b")

	assertSent(t, wire, "Bearer seeded", "Bearer seeded", "Bearer tok-1")

	if tok, ok, _ := store.Load(context.Background()); !ok || tok.AccessToken != "tok-1" {
		t.Fatalf("store holds %v, %v, want tok-1", tok, ok)
	}
}

func TestOAuth2Replays401OnceWithAFreshToken(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}
	tr, wire := newAuth(t, src, clk, nil, httpclienttest.Respond(401, ""), httpclienttest.Respond(200, ""))

	if got := roundTripStatus(t, tr, authOrigin+"/a"); got != 200 {
		t.Fatalf("status = %d, want 200", got)
	}

	assertSent(t, wire, "Bearer tok-1", "Bearer tok-2")
}

func TestOAuth2ReturnsTheReplays401(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}
	tr, wire := newAuth(t, src, clk, nil, httpclienttest.Respond(401, "first"), httpclienttest.Respond(401, "second"))

	resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/a", nil))
	if err != nil {
		t.Fatal(err)
	}

	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != 401 || string(body) != "second" {
		t.Fatalf("response = %d %q, want the replay's 401", resp.StatusCode, body)
	}

	if wire.Calls() != 2 || src.count() != 2 {
		t.Fatalf("sends, token calls = %d, %d, want 2, 2", wire.Calls(), src.count())
	}
}

func TestOAuth2DoesNotReplayAStreamedBody(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}
	tr, wire := newAuth(t, src, clk, nil, httpclienttest.Respond(401, "denied"))

	req := newAuthRequest(t, context.Background(), http.MethodPost, authOrigin+"/a", io.NopCloser(strings.NewReader("payload")))
	if req.GetBody != nil {
		t.Fatal("request has a GetBody")
	}

	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != 401 || string(body) != "denied" {
		t.Fatalf("response = %d %q, want the 401 untouched", resp.StatusCode, body)
	}

	if wire.Calls() != 1 || src.count() != 1 {
		t.Fatalf("sends, token calls = %d, %d, want 1, 1", wire.Calls(), src.count())
	}
}

func TestOAuth2ReturnsThe401WhenGetBodyFails(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}
	tr, wire := newAuth(t, src, clk, nil, httpclienttest.Respond(401, "denied"))

	req := newAuthRequest(t, context.Background(), http.MethodPost, authOrigin+"/a", strings.NewReader("payload"))
	req.GetBody = func() (io.ReadCloser, error) { return nil, errors.New("cannot reopen") }

	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != 401 || string(body) != "denied" {
		t.Fatalf("response = %d %q, want the 401 readable", resp.StatusCode, body)
	}

	if wire.Calls() != 1 || src.count() != 1 {
		t.Fatalf("sends, token calls = %d, %d, want 1, 1", wire.Calls(), src.count())
	}
}

func TestOAuth2RefreshesATokenA401RejectedWhenGetBodyFails(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}
	tr, wire := newAuth(t, src, clk, nil, httpclienttest.Respond(401, ""), httpclienttest.Respond(200, ""))

	req := newAuthRequest(t, context.Background(), http.MethodPost, authOrigin+"/a", strings.NewReader("payload"))
	req.GetBody = func() (io.ReadCloser, error) { return nil, errors.New("cannot reopen") }

	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	roundTripStatus(t, tr, authOrigin+"/b")

	assertSent(t, wire, "Bearer tok-1", "Bearer tok-2")
}

func TestOAuth2ReplaysAPostWithAReplayableBody(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	tr, wire := newAuth(t, &fakeSource{clock: clk}, clk, nil, httpclienttest.Respond(401, ""), httpclienttest.Respond(201, ""))

	resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodPost, authOrigin+"/a", strings.NewReader("payload")))
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if resp.StatusCode != 201 {
		t.Fatalf("status = %d, want 201", resp.StatusCode)
	}

	bodies := wire.Bodies()
	if len(bodies) != 2 || string(bodies[0]) != "payload" || string(bodies[1]) != "payload" {
		t.Fatalf("bodies = %q, want payload twice", bodies)
	}

	assertSent(t, wire, "Bearer tok-1", "Bearer tok-2")
}

func TestOAuth2ForcedRefreshFailureReturnsTheTokenError(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	refused := &TokenRefusedError{Endpoint: "https://auth.test/token", StatusCode: 401}
	tr, _ := newAuth(t, &fakeSource{clock: clk, errs: []error{nil, refused}}, clk, nil, httpclienttest.Respond(401, ""))

	resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/a", nil))

	var got *TokenRefusedError
	if resp != nil || !errors.As(err, &got) {
		t.Fatalf("RoundTrip = %v, %v, want a nil response and a *TokenRefusedError", resp, err)
	}
}

func TestOAuth2Concurrent401sMakeOneTokenCall(t *testing.T) {
	t.Parallel()

	const n = 10

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk, gate: make(chan struct{})}
	store := newCountingStore()

	if err := store.Save(context.Background(), Token{AccessToken: "stale"}); err != nil {
		t.Fatal(err)
	}

	// Every first send precedes every replay, since each replay waits for the held token call.
	steps := make([]httpclienttest.Step, 0, 2*n)
	for range n {
		steps = append(steps, httpclienttest.Respond(401, ""))
	}

	for range n {
		steps = append(steps, httpclienttest.Respond(200, ""))
	}

	tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store)}, steps...)

	var wg sync.WaitGroup

	statuses := make(chan int, n)
	for range n {
		wg.Go(func() {
			resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/x", nil))
			if err != nil {
				t.Errorf("RoundTrip: %v", err)

				return
			}

			_ = resp.Body.Close()
			statuses <- resp.StatusCode
		})
	}

	waitUntil(t, "every 401 loading the store", func() bool { return store.loads.Load() == 2*n })
	waitUntil(t, "the token call", func() bool { return src.count() == 1 })
	close(src.gate)
	wg.Wait()
	close(statuses)

	for status := range statuses {
		if status != 200 {
			t.Fatalf("status = %d, want 200", status)
		}
	}

	if src.count() != 1 {
		t.Fatalf("token calls = %d, want 1", src.count())
	}

	sent := sentAuthorization(wire)
	for i, got := range sent {
		want := "Bearer stale"
		if i >= n {
			want = "Bearer tok-1"
		}

		if got != want {
			t.Fatalf("send %d Authorization = %q, want %q", i, got, want)
		}
	}
}

// wrapAuth returns the auth Filter on src, bound to authOrigin on clk unless opts say otherwise,
// wrapped around next.
func wrapAuth(t *testing.T, src TokenSource, clk *clocktest.Manual, next Transport, opts ...OAuth2Option) Transport {
	t.Helper()

	f, err := OAuth2(src, append([]OAuth2Option{WithOAuth2BoundOrigin(authOrigin), WithOAuth2Clock(clk)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}

	return f.Wrap(next)
}

func TestOAuth2ReturnsA401FromARedirectedHopToAnotherOrigin(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}

	var sends atomic.Int32

	tr := wrapAuth(t, src, clk, TransportFunc(func(req *http.Request) (*http.Response, error) {
		sends.Add(1)

		hop, err := http.NewRequestWithContext(req.Context(), http.MethodGet, "https://api.test:8443/b", nil)
		if err != nil {
			return nil, err
		}

		return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader("hop")), Request: hop}, nil
	}))

	resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/a", nil))
	if err != nil {
		t.Fatal(err)
	}

	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != 401 || string(body) != "hop" {
		t.Fatalf("response = %d %q, want the hop's 401 untouched", resp.StatusCode, body)
	}

	if sends.Load() != 1 || src.count() != 1 {
		t.Fatalf("sends, token calls = %d, %d, want 1, 1", sends.Load(), src.count())
	}
}

func TestOAuth2RefreshesATokenA401RejectedWithoutAReplay(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}
	tr, wire := newAuth(t, src, clk, nil,
		httpclienttest.Respond(401, ""), httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))

	resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodPost, authOrigin+"/a", io.NopCloser(strings.NewReader("payload"))))
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if resp.StatusCode != 401 {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}

	roundTripStatus(t, tr, authOrigin+"/b")

	if src.count() != 2 {
		t.Fatalf("token calls = %d, want 2", src.count())
	}

	roundTripStatus(t, tr, authOrigin+"/c")

	if src.count() != 2 {
		t.Fatalf("token calls after the refresh = %d, want 2", src.count())
	}

	assertSent(t, wire, "Bearer tok-1", "Bearer tok-2", "Bearer tok-2")
}

func TestOAuth2ReplayClosesThe401WithoutReadingIt(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())

	var sends atomic.Int32

	denied := &blockingBody{closed: make(chan struct{})}

	tr := wrapAuth(t, &fakeSource{clock: clk}, clk, TransportFunc(func(*http.Request) (*http.Response, error) {
		if sends.Add(1) == 1 {
			return &http.Response{StatusCode: http.StatusUnauthorized, Body: denied}, nil
		}

		select {
		case <-denied.closed:
		default:
			return nil, errors.New("the 401 body was not closed before the replay")
		}

		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))

	done := make(chan int, 1)

	go func() {
		resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/a", nil))
		if err != nil {
			t.Errorf("RoundTrip: %v", err)
			done <- 0

			return
		}

		_ = resp.Body.Close()
		done <- resp.StatusCode
	}()

	select {
	case status := <-done:
		if status != 200 {
			t.Fatalf("status = %d, want 200", status)
		}
	case <-time.After(authWaitLimit):
		t.Fatalf("replay not done within %v", authWaitLimit)
	}
}

func TestOAuth2SendsNoTokenToAnOpaqueURL(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}
	tr, wire := newAuth(t, src, clk, nil, httpclienttest.Respond(200, ""))

	req := newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/a", nil)
	req.URL.Opaque = "//other.test/a"

	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if src.count() != 0 {
		t.Fatalf("token calls = %d, want 0", src.count())
	}

	assertSent(t, wire, "")
}

// newTrailerRequest returns a POST to the bound origin with a chunked body that sets its predeclared
// X-Checksum trailer at its end, and a GetBody that opens it again.
func newTrailerRequest(t *testing.T) *http.Request {
	t.Helper()

	req := newAuthRequest(t, context.Background(), http.MethodPost, authOrigin+"/a", nil)
	req.Trailer = http.Header{"X-Checksum": nil}
	req.Body = io.NopCloser(&trailerBody{data: strings.NewReader("payload"), trailer: req.Trailer})
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(&trailerBody{data: strings.NewReader("payload"), trailer: req.Trailer}), nil
	}
	req.ContentLength = -1

	return req
}

func TestOAuth2SendsTheTrailerTheBodySets(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())

	var sum string

	tr := wrapAuth(t, &fakeSource{clock: clk}, clk, TransportFunc(func(req *http.Request) (*http.Response, error) {
		if _, err := io.ReadAll(req.Body); err != nil {
			return nil, err
		}

		sum = req.Trailer.Get("X-Checksum")

		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))

	resp, err := tr.RoundTrip(newTrailerRequest(t))
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if sum != "sum" {
		t.Fatalf("trailer X-Checksum sent = %q, want sum", sum)
	}
}

func TestOAuth2DoesNotReplayARequestDeclaringTrailers(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}
	tr, wire := newAuth(t, src, clk, nil, httpclienttest.Respond(401, "denied"))

	resp, err := tr.RoundTrip(newTrailerRequest(t))
	if err != nil {
		t.Fatal(err)
	}

	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != 401 || string(body) != "denied" {
		t.Fatalf("response = %d %q, want the 401 untouched", resp.StatusCode, body)
	}

	if wire.Calls() != 1 || src.count() != 1 {
		t.Fatalf("sends, token calls = %d, %d, want 1, 1", wire.Calls(), src.count())
	}
}

// contextSource is a TokenSource that hands out one token with no expiry and records the context of
// its call.
type contextSource struct {
	mu  sync.Mutex
	ctx context.Context
}

func (s *contextSource) Token(ctx context.Context) (Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.ctx = ctx

	return Token{AccessToken: "tok-1"}, nil
}

func TestOAuth2RefreshEndsItsContextWhenItCompletes(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &contextSource{}
	tr, _ := newAuth(t, src, clk, nil, httpclienttest.Respond(200, ""))

	roundTripStatus(t, tr, authOrigin+"/a")

	src.mu.Lock()
	ctx := src.ctx
	src.mu.Unlock()

	if ctx == nil || ctx.Err() == nil {
		t.Fatal("the refresh's context is still live after the refresh completed")
	}

	if clk.Pending() != 0 {
		t.Fatalf("pending timers = %d, want 0", clk.Pending())
	}
}

func TestOAuth2RefreshKeepsTheContextsValuesButNotItsAttributes(t *testing.T) {
	t.Parallel()

	type traceKey struct{}

	src := &contextSource{}
	tr, _ := newAuth(t, src, clocktest.New(retryStart()), nil, httpclienttest.Respond(200, ""))

	ctx := WithAttributes(context.WithValue(context.Background(), traceKey{}, "trace"))

	resp, err := tr.RoundTrip(newAuthRequest(t, ctx, http.MethodGet, authOrigin+"/a", nil))
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	src.mu.Lock()
	defer src.mu.Unlock()

	if got := src.ctx.Value(traceKey{}); got != "trace" {
		t.Errorf("context value in the refresh = %v, want trace", got)
	}

	// A Client the source sends through records its attempts and circuit state on the Attributes of
	// its context, which on the request's own set would pass for the request's.
	if got := AttributesFrom(src.ctx); got == nil || got == AttributesFrom(ctx) {
		t.Errorf("Attributes in the refresh = %p, want a set other than the request's %p", got, AttributesFrom(ctx))
	}
}

func TestOAuth2ReturnsA401FromARedirectedHopToTheBoundOrigin(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}

	var (
		mu   sync.Mutex
		sent []string
	)

	tr := wrapAuth(t, src, clk, TransportFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		sent = append(sent, req.Header.Get("Authorization"))
		n := len(sent)
		mu.Unlock()

		if n > 1 {
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		}

		hop, err := http.NewRequestWithContext(req.Context(), http.MethodGet, authOrigin+"/b", nil)
		if err != nil {
			return nil, err
		}

		hop.Response = &http.Response{StatusCode: http.StatusFound}

		return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader("hop")), Request: hop}, nil
	}))

	req := newAuthRequest(t, context.Background(), http.MethodPost, authOrigin+"/a", strings.NewReader("payload"))
	if req.GetBody == nil {
		t.Fatal("request has no GetBody")
	}

	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != 401 || string(body) != "hop" {
		t.Fatalf("response = %d %q, want the hop's 401 untouched", resp.StatusCode, body)
	}

	if src.count() != 1 {
		t.Fatalf("token calls = %d, want 1", src.count())
	}

	// The token the hop's 401 answered is marked rejected, so the next request refreshes.
	roundTripStatus(t, tr, authOrigin+"/c")

	mu.Lock()
	defer mu.Unlock()

	if strings.Join(sent, "|") != "Bearer tok-1|Bearer tok-2" {
		t.Fatalf("Authorization sent = %q, want [Bearer tok-1 Bearer tok-2]", sent)
	}
}

// trailerDeletingBody yields data, then deletes X-Checksum from trailer as it reports EOF.
type trailerDeletingBody struct {
	data    io.Reader
	trailer http.Header
}

func (b *trailerDeletingBody) Read(p []byte) (int, error) {
	n, err := b.data.Read(p)
	if errors.Is(err, io.EOF) {
		delete(b.trailer, "X-Checksum")
	}

	return n, err
}

func TestOAuth2DoesNotReplayARequestWhoseBodyRemovesItsDeclaredTrailer(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}

	var sent []string

	tr := wrapAuth(t, src, clk, TransportFunc(func(req *http.Request) (*http.Response, error) {
		sent = append(sent, req.Header.Get("Authorization"))

		if req.Body != nil {
			if _, err := io.ReadAll(req.Body); err != nil {
				return nil, err
			}
		}

		if len(sent) == 1 {
			return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody}, nil
		}

		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))

	req := newAuthRequest(t, context.Background(), http.MethodPost, authOrigin+"/a", nil)
	req.Trailer = http.Header{"X-Checksum": nil}
	req.Body = io.NopCloser(&trailerDeletingBody{data: strings.NewReader("payload"), trailer: req.Trailer})
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(&trailerDeletingBody{data: strings.NewReader("payload"), trailer: req.Trailer}), nil
	}
	req.ContentLength = -1

	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if resp.StatusCode != 401 || len(sent) != 1 {
		t.Fatalf("status, sends = %d, %d, want 401, 1", resp.StatusCode, len(sent))
	}

	roundTripStatus(t, tr, authOrigin+"/b")

	if strings.Join(sent, "|") != "Bearer tok-1|Bearer tok-2" {
		t.Fatalf("Authorization sent = %q, want [Bearer tok-1 Bearer tok-2]", sent)
	}
}

func TestOAuth2KeepsEveryTokenA401RejectedWithoutAReplay(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}
	store := &swappableStore{}
	store.put(Token{AccessToken: "stored-1"})

	held := make(chan struct{})
	release := make(chan struct{})

	var (
		mu   sync.Mutex
		sent []string
	)

	tr := wrapAuth(t, src, clk, TransportFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		sent = append(sent, req.Header.Get("Authorization"))
		mu.Unlock()

		if req.URL.Path == "/c" {
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		}

		if req.URL.Path == "/a" {
			close(held)
			<-release
		}

		return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody}, nil
	}), WithOAuth2Store(store))

	streamed := func(path string) *http.Request {
		return newAuthRequest(t, context.Background(), http.MethodPost, authOrigin+path, io.NopCloser(strings.NewReader("payload")))
	}

	first := make(chan int, 1)

	go func() {
		resp, err := tr.RoundTrip(streamed("/a"))
		if err != nil {
			t.Errorf("first RoundTrip: %v", err)
			first <- 0

			return
		}

		_ = resp.Body.Close()
		first <- resp.StatusCode
	}()

	<-held
	store.put(Token{AccessToken: "stored-2"})

	// The 401 to stored-2 is marked first, then the one to stored-1.
	resp, err := tr.RoundTrip(streamed("/b"))
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	close(release)

	if status := <-first; status != 401 {
		t.Fatalf("first status = %d, want 401", status)
	}

	roundTripStatus(t, tr, authOrigin+"/c")

	mu.Lock()
	defer mu.Unlock()

	if strings.Join(sent, "|") != "Bearer stored-1|Bearer stored-2|Bearer tok-1" {
		t.Fatalf("Authorization sent = %q, want [Bearer stored-1 Bearer stored-2 Bearer tok-1]", sent)
	}
}

// hookedStore is a swappableStore whose first Load runs hook before it reads.
type hookedStore struct {
	*swappableStore

	hook   func()
	hooked atomic.Bool
}

func (s *hookedStore) Load(ctx context.Context) (Token, bool, error) {
	if s.hooked.CompareAndSwap(false, true) {
		s.hook()
	}

	return s.swappableStore.Load(ctx)
}

// loadHookedStore is a swappableStore whose first Load reads, then runs hook, and returns what it
// read.
type loadHookedStore struct {
	*swappableStore

	hook   func()
	hooked atomic.Bool
}

func (s *loadHookedStore) Load(ctx context.Context) (Token, bool, error) {
	tok, ok, err := s.swappableStore.Load(ctx)
	if s.hooked.CompareAndSwap(false, true) {
		s.hook()
	}

	return tok, ok, err
}

func TestOAuth2RereadsTheStoreWhenARefreshEndsAfterItsLoad(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}
	store := &loadHookedStore{swappableStore: &swappableStore{}}
	tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store)},
		httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))

	// The second request reads the empty store, and the first request then refreshes tok-1 before
	// the second looks for a refresh in progress.
	store.hook = func() { roundTripStatus(t, tr, authOrigin+"/a") }

	roundTripStatus(t, tr, authOrigin+"/b")

	if src.count() != 1 {
		t.Fatalf("token calls = %d, want 1", src.count())
	}

	assertSent(t, wire, "Bearer tok-1", "Bearer tok-1")
}

func TestOAuth2RereadsTheStoreWhenARefreshEndsBeforeItsLoad(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}
	store := &hookedStore{swappableStore: &swappableStore{}}
	tr, wire := newAuth(t, src, clk, []OAuth2Option{WithOAuth2Store(store)},
		httpclienttest.Respond(200, ""), httpclienttest.Respond(200, ""))

	// Between the second request's generation sample and its Load, the first request refreshes
	// tok-1 and the store is then emptied.
	store.hook = func() {
		roundTripStatus(t, tr, authOrigin+"/a")
		store.clear()
	}

	roundTripStatus(t, tr, authOrigin+"/b")

	if src.count() != 2 {
		t.Fatalf("token calls = %d, want 2", src.count())
	}

	assertSent(t, wire, "Bearer tok-1", "Bearer tok-2")
}

func TestOAuth2RefreshAtOfAnObtainedToken(t *testing.T) {
	t.Parallel()

	obtained := retryStart()

	// want is the refresh instant for a lifetime: half of it when it is at most twice the margin,
	// and otherwise the margin before the Expiry, taken in time so no Duration overflows.
	want := func(lifetime, margin time.Duration) time.Time {
		if lifetime <= margin || lifetime-margin <= margin {
			return obtained.Add(lifetime / 2)
		}

		return obtained.Add(lifetime).Add(-margin)
	}

	for _, margin := range []time.Duration{time.Nanosecond, 30 * time.Second, math.MaxInt64} {
		lifetimes := []time.Duration{
			math.MinInt64, -time.Hour, -1, 0, 1, 2, 3,
			margin - 1, margin, margin + 1, 2*margin - 1, 2 * margin, 2*margin + 1, 2*margin + 2, time.Hour, math.MaxInt64,
		}

		for _, lifetime := range lifetimes {
			tok := Token{AccessToken: "tok", Expiry: obtained.Add(lifetime)}
			a := &oauth2Auth{cfg: oauth2Config{margin: margin}, last: tok, obtained: obtained, hasLast: true}

			if got, w := a.refreshAtLocked(tok), want(lifetime, margin); !got.Equal(w) {
				t.Errorf("margin %v, lifetime %v: refreshAt = %v, want %v", margin, lifetime, got, w)
			}
		}
	}
}

func TestOAuth2EndedContextFailsBeforeTheTokenCall(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}
	tr, wire := newAuth(t, src, clk, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	body := newTrackedBody("payload")
	resp, err := tr.RoundTrip(newAuthRequest(t, ctx, http.MethodPost, authOrigin+"/a", body))

	if resp != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("RoundTrip = %v, %v, want a nil response and context.Canceled", resp, err)
	}

	if src.count() != 0 || wire.Calls() != 0 {
		t.Errorf("token calls, sends = %d, %d, want none", src.count(), wire.Calls())
	}

	if !body.closed.Load() {
		t.Error("the request body was not closed")
	}
}

func TestOAuth2ReturnsTheTransportError(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	cause := errors.New("connection reset")
	tr := wrapAuth(t, &fakeSource{clock: clk}, clk, TransportFunc(func(*http.Request) (*http.Response, error) {
		return nil, cause
	}))

	resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/a", nil))
	if resp != nil || !errors.Is(err, cause) {
		t.Fatalf("RoundTrip = %v, %v, want a nil response and the transport's error", resp, err)
	}
}

func TestOAuth2NilResponseIsAnError(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	tr := wrapAuth(t, &fakeSource{clock: clk}, clk, TransportFunc(func(*http.Request) (*http.Response, error) {
		return nil, nil //nolint:nilnil // a Transport breaking its contract
	}))

	resp, err := tr.RoundTrip(newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/a", nil))
	if resp != nil || err == nil || err.Error() != errNilResponse().Error() {
		t.Fatalf("RoundTrip = %v, %v, want a nil response and the nil-response error", resp, err)
	}
}

func TestOAuth2ForcedRefreshFailureClosesTheReopenedBody(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	refused := &TokenRefusedError{Endpoint: "https://auth.test/token", StatusCode: 401}
	tr, wire := newAuth(t, &fakeSource{clock: clk, errs: []error{nil, refused}}, clk, nil, httpclienttest.Respond(401, ""))

	reopened := newTrackedBody("payload")
	req := newAuthRequest(t, context.Background(), http.MethodPost, authOrigin+"/a", strings.NewReader("payload"))
	req.GetBody = func() (io.ReadCloser, error) { return reopened, nil }

	resp, err := tr.RoundTrip(req)

	var got *TokenRefusedError
	if resp != nil || !errors.As(err, &got) {
		t.Fatalf("RoundTrip = %v, %v, want a nil response and a *TokenRefusedError", resp, err)
	}

	if !reopened.closed.Load() || reopened.read.Load() != 0 {
		t.Errorf("reopened body closed, bytes read = %v, %d, want closed unread", reopened.closed.Load(), reopened.read.Load())
	}

	if wire.Calls() != 1 {
		t.Errorf("sends = %d, want 1", wire.Calls())
	}
}

func TestOAuth2SendsATokenOnARequestWithoutHeaders(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	tr, wire := newAuth(t, &fakeSource{clock: clk}, clk, nil, httpclienttest.Respond(200, ""))

	req := newAuthRequest(t, context.Background(), http.MethodGet, authOrigin+"/a", nil)
	req.Header = nil

	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	assertSent(t, wire, "Bearer tok-1")

	if req.Header != nil {
		t.Errorf("the caller's request gained headers %v", req.Header)
	}
}

func TestOAuth2ReplaysA401WithTheTokenAnotherWriterStored(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(retryStart())
	src := &fakeSource{clock: clk}
	store := &swappableStore{}

	var (
		mu   sync.Mutex
		sent []string
	)

	tr := wrapAuth(t, src, clk, TransportFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		sent = append(sent, req.Header.Get("Authorization"))
		first := len(sent) == 1
		mu.Unlock()

		status := http.StatusOK
		if first {
			store.put(Token{AccessToken: "other"})

			status = http.StatusUnauthorized
		}

		return &http.Response{StatusCode: status, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
	}), WithOAuth2Store(store))

	if got := roundTripStatus(t, tr, authOrigin+"/a"); got != http.StatusOK {
		t.Fatalf("status = %d, want 200", got)
	}

	mu.Lock()
	defer mu.Unlock()

	if strings.Join(sent, "|") != "Bearer tok-1|Bearer other" {
		t.Fatalf("Authorization sent = %q, want tok-1 then other", sent)
	}

	if src.count() != 1 {
		t.Errorf("token calls = %d, want 1", src.count())
	}
}
