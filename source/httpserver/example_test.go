package httpserver_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	"go.vipengele.org/commons/execctx"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/securityctx"
	"go.vipengele.org/host"
	"go.vipengele.org/httpserver"
	"go.vipengele.org/httpserver/health"
)

// get requests url with the bearer token, when there is one, and returns the status.
func get(ctx context.Context, url, token string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	_, err = io.Copy(io.Discard, resp.Body)
	if closeErr := resp.Body.Close(); err == nil {
		err = closeErr
	}
	return resp.StatusCode, err
}

func serve(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/livez", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	mux.HandleFunc("/jobs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "[]")
	})

	srv, err := httpserver.New(mux).
		BearerTokenFunc(func() string { return "s3cret" }, securityctx.System("scheduler")).
		UnauthenticatedPaths("/livez").
		Build(context.Background())
	if err != nil {
		return err
	}
	ts := httptest.NewServer(srv.Handler)
	defer ts.Close()

	for _, c := range []struct{ path, token string }{
		{"/livez", ""},
		{"/jobs", ""},
		{"/jobs", "s3cret"},
	} {
		status, err := get(ctx, ts.URL+c.path, c.token)
		if err != nil {
			return err
		}
		fmt.Printf("GET %s with token %t: %d\n", c.path, c.token != "", status)
	}
	return nil
}

func Example() {
	// The probe path is open; every other path needs the bearer token.
	if err := serve(context.Background()); err != nil {
		fmt.Println("serve:", err)
	}
	// Output:
	// GET /livez with token false: 200
	// GET /jobs with token false: 401
	// GET /jobs with token true: 200
}

// A chain assembled by hand starts a unit of work for each request before RequireAuth, which
// establishes a security context and needs an execution context for it.
func ExampleRequireAuth() {
	jobs := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "[]")
	})
	auth := httpserver.RequireAuth(
		httpserver.BearerToken(func() string { return "s3cret" }, securityctx.System("scheduler")))
	unitOfWork := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, done := execctx.NewUnitOfWork(r.Context())
			defer done()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
	ts := httptest.NewServer(unitOfWork(auth(jobs)))
	defer ts.Close()

	for _, token := range []string{"s3cret", "wrong"} {
		status, err := get(context.Background(), ts.URL+"/jobs", token)
		fmt.Println(status, err)
	}
	// Output:
	// 200 <nil>
	// 401 <nil>
}

// orderNotFound answers the rejections of codeOrderNotFound with a plain-text body.
type orderNotFound struct{}

const codeOrderNotFound httpserver.Code = "order_not_found"

func (orderNotFound) Order() int { return 0 }

func (orderNotFound) Handles(_ *http.Request, rej *httpserver.Rejection) bool {
	return rej.Code == codeOrderNotFound
}

func (orderNotFound) Handle(_ *http.Request, rej *httpserver.Rejection, resp *httpserver.Response) {
	resp.Status(rej.Status)
	resp.Body("text/plain; charset=utf-8", []byte("no such order\n"))
}

// A handler of the application, ordered before ProblemDetails, answers its own code; every other
// rejection is problem details.
func ExampleBuilder_ErrorHandler() {
	mux := http.NewServeMux()
	mux.Handle("GET /orders/{id}", httpserver.Handler(func(_ http.ResponseWriter, _ *http.Request) error {
		return &httpserver.Rejection{Status: http.StatusNotFound, Code: codeOrderNotFound, Message: "order not found"}
	}))
	mux.Handle("GET /boom", httpserver.Handler(func(_ http.ResponseWriter, _ *http.Request) error {
		return errors.New("database down")
	}))

	srv, err := httpserver.New(mux).
		ErrorHandler(httpserver.ProblemDetails()).
		ErrorHandler(orderNotFound{}).
		Build(context.Background())
	if err != nil {
		fmt.Println("build:", err)
		return
	}
	for _, path := range []string{"/orders/7", "/boom"} {
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost"+path, nil))
		fmt.Printf("%s: %d %s\n", path, rec.Code, rec.Header().Get("Content-Type"))
	}
	// Output:
	// /orders/7: 404 text/plain; charset=utf-8
	// /boom: 500 application/problem+json
}

// SessionStore returns the ID of the user a session id belongs to, and an error for an id that
// names no valid session.
type SessionStore interface {
	User(ctx context.Context, id string) (string, error)
}

type noSessions struct{}

func (noSessions) User(context.Context, string) (string, error) {
	return "", errors.New("no such session")
}

// sessions authenticates by cookie. It knows its scheme and holds no reference to the server.
type sessions struct{ store SessionStore }

func (s *sessions) Authenticate(r *http.Request) (securityctx.Principal, error) {
	c, err := r.Cookie("sid")
	if err != nil {
		return securityctx.Principal{}, err
	}
	user, err := s.store.User(r.Context(), c.Value)
	if err != nil {
		return securityctx.Principal{}, err
	}
	return securityctx.User(user), nil
}

// Challenge is empty: a browser session has no WWW-Authenticate challenge.
func (s *sessions) Challenge() string { return "" }

// loginRedirect sends a browser to the login page and declines every other request.
type loginRedirect struct{ loginPath string }

func (loginRedirect) Order() int { return httpserver.OrderAuthenticator }

func (loginRedirect) Handles(r *http.Request, rej *httpserver.Rejection) bool {
	return rej.Code == httpserver.CodeUnauthenticated &&
		(r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		strings.Contains(r.Header.Get("Accept"), "text/html")
}

func (h loginRedirect) Handle(r *http.Request, _ *httpserver.Rejection, resp *httpserver.Response) {
	resp.Status(http.StatusSeeOther)
	loc := h.loginPath
	// next is sent only when it is a path on this site: one leading "/", never "//" or "/\",
	// which a browser reads as another host. The login page must apply the same test again.
	if next := r.URL.RequestURI(); strings.HasPrefix(next, "/") && !strings.HasPrefix(next, "//") && !strings.HasPrefix(next, `/\`) {
		loc += "?next=" + url.QueryEscape(next)
	}
	resp.Header().Set("Location", loc)
}

// newSessions is the factory the service passes to Builder.Authenticator.
func newSessions(store SessionStore) func(*httpserver.Binding) httpserver.Authenticator {
	return func(b *httpserver.Binding) httpserver.Authenticator {
		b.UnauthenticatedPaths("/login", "/callback")
		b.ErrorHandler(loginRedirect{loginPath: "/login"})
		return &sessions{store: store}
	}
}

// A session authenticator registers its own error handler: a browser GET without a session is
// redirected to the login page, and an API client gets problem details from ProblemDetails.
func ExampleBuilder_Authenticator() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "[]")
	})

	srv, err := httpserver.New(mux).
		Authenticator(newSessions(noSessions{})).
		ErrorHandler(httpserver.ProblemDetails()).
		Build(context.Background())
	if err != nil {
		fmt.Println("build:", err)
		return
	}
	for _, accept := range []string{"text/html", "application/json"} {
		req := httptest.NewRequest(http.MethodGet, "http://localhost/orders", nil)
		req.Header.Set("Accept", accept)
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, req)
		fmt.Printf("%s: %d %q %q\n", accept, rec.Code, rec.Header().Get("Location"), rec.Header().Get("Content-Type"))
	}
	// Output:
	// text/html: 303 "/login?next=%2Forders" ""
	// application/json: 401 "" "application/problem+json"
}

// redirectingSessions is a sessions authenticator that redirects a navigational GET to the login
// page itself, so it registers no error handler and needs no factory.
type redirectingSessions struct{ *sessions }

// RespondUnauthenticated answers a GET with a redirect and returns false for any other request,
// which then gets the 401 Rejection. It writes nothing before it returns false.
func (a redirectingSessions) RespondUnauthenticated(w http.ResponseWriter, r *http.Request, _ error) bool {
	if r.Method != http.MethodGet {
		return false
	}
	loc := "/login"
	// next is sent only when it is a path on this site: one leading "/", never "//" or "/\".
	if next := r.URL.RequestURI(); strings.HasPrefix(next, "/") && !strings.HasPrefix(next, "//") && !strings.HasPrefix(next, `/\`) {
		loc += "?next=" + url.QueryEscape(next)
	}
	http.Redirect(w, r, loc, http.StatusSeeOther)
	return true
}

// An Authenticator that implements UnauthenticatedResponder answers a request it rejects itself:
// here a GET is redirected to the login page and a POST gets the 401 from the error handler chain.
func ExampleUnauthenticatedResponder() {
	mux := http.NewServeMux()
	mux.HandleFunc("/orders", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "[]")
	})

	a := redirectingSessions{&sessions{store: noSessions{}}}
	srv, err := httpserver.New(mux).
		Authenticator(httpserver.Static(a)).
		ErrorHandler(httpserver.ProblemDetails()).
		Build(context.Background())
	if err != nil {
		fmt.Println("build:", err)
		return
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		req := httptest.NewRequest(method, "http://localhost/orders", nil)
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, req)
		fmt.Printf("%s: %d %q\n", method, rec.Code, rec.Header().Get("Location"))
	}
	// Output:
	// GET: 303 "/login?next=%2Forders"
	// POST: 401 ""
}

// ExampleServeListener serves a built server on a listener the caller bound, so the port is
// known, and stops it by cancelling the context: the server drains within the grace period and
// the call returns nil.
func ExampleServeListener() {
	mux := http.NewServeMux()
	mux.HandleFunc("/livez", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	srv, err := httpserver.New(mux).Build(context.Background())
	if err != nil {
		fmt.Println("build:", err)
		return
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println("listen:", err)
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- httpserver.ServeListener(ctx, srv, l, 5*time.Second) }()

	status, err := get(ctx, "http://"+l.Addr().String()+"/livez", "")
	if err != nil {
		fmt.Println("get:", err)
		return
	}
	fmt.Println("GET /livez:", status)

	cancel()
	fmt.Println("served:", <-served)
	// Output:
	// GET /livez: 200
	// served: <nil>
}

// A standalone service routes its API and the probes of the health package on one mux, and serves
// it until the context ends. The service here is served on a listener the example bound so the
// port is known; a service serving on its Addr ends the same chain with Builder.Serve.
func Example_service() {
	getOrder := func(w http.ResponseWriter, r *http.Request) error {
		if r.PathValue("id") != "7" {
			return &httpserver.Rejection{Status: http.StatusNotFound, Code: "order_not_found", Message: "order not found"}
		}
		_, err := io.WriteString(w, "order 7")
		return err
	}
	pingDB := func(context.Context) error { return nil }

	mux := http.NewServeMux()
	mux.Handle("GET /orders/{id}", httpserver.Handler(getOrder))
	checks := health.New()
	if err := checks.Add("db", pingDB, health.Readiness); err != nil {
		fmt.Println("add:", err)
		return
	}
	mux.Handle("/", checks.Handler()) // /livez, /readyz, /status

	logger := logging.Discard()
	srv, err := httpserver.New(mux).
		Addr(":8080").
		Logger(logger).
		ErrorHandler(httpserver.ProblemDetails()).
		Build(context.Background())
	if err != nil {
		fmt.Println("build:", err)
		return
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println("listen:", err)
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- httpserver.ServeListener(ctx, srv, l, 30*time.Second) }()

	for _, path := range []string{"/livez", "/readyz", "/orders/7", "/orders/8"} {
		status, err := get(ctx, "http://"+l.Addr().String()+path, "")
		if err != nil {
			fmt.Println("get:", err)
			return
		}
		fmt.Printf("GET %s: %d\n", path, status)
	}

	cancel()
	fmt.Println("served:", <-served)
	// Output:
	// GET /livez: 200
	// GET /readyz: 200
	// GET /orders/7: 200
	// GET /orders/8: 404
	// served: <nil>
}

// stopWhenReady reports the members that start and stop, and ends the run once all have started.
type stopWhenReady context.CancelFunc

func (stop stopWhenReady) Observe(_ context.Context, e host.Event) {
	switch e.Kind {
	case host.EventMemberStarted, host.EventMemberStopped:
		fmt.Println(e.Kind, e.Member)
	case host.EventReady:
		stop()
	}
}

// A hosted builder adds its server to the Host, which serves it until the run ends. A main leaves
// out Secondary and calls host.UseSignals, so that a signal ends the run.
func ExampleBuilder_HostedBy() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h, err := host.New(host.Secondary(), host.WithLogger(logging.Discard()), host.WithObserver(stopWhenReady(cancel)))
	if err != nil {
		fmt.Println("new:", err)
		return
	}
	h.Configure(func(h *host.Host) error {
		_, err := httpserver.New(http.NotFoundHandler()).HostedBy(h).Addr("127.0.0.1:0").Build(ctx)
		return err
	})

	fmt.Println("run:", h.Run(ctx))
	// Output:
	// member started http
	// member stopped http
	// run: <nil>
}
