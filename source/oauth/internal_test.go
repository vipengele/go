package oauth

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"go.vipengele.org/httpclient"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestPostReturnsTheStatusAndBodyOfASuccessOnly(t *testing.T) {
	full := strings.Repeat("a", maxResponseBytes)

	for name, tc := range map[string]struct {
		status   int
		body     io.Reader
		sendErr  error
		cancel   bool
		ok       bool
		tooLarge bool
	}{
		"the last success status": {status: 299, body: strings.NewReader("a"), ok: true},
		"after the last success":  {status: 300, body: strings.NewReader("a")},
		"the largest body":        {status: 200, body: strings.NewReader(full), ok: true},
		"a byte too many":         {status: 200, body: strings.NewReader(full + "a"), tooLarge: true},
		"failed send":             {sendErr: errors.New("no route")},
		"refusal":                 {status: 400, body: strings.NewReader(`{"error":"invalid_grant"}`)},
		"unreadable body":         {status: 200, body: iotest.ErrReader(errors.New("cut"))},
		"body the context cut":    {status: 200, body: iotest.ErrReader(context.Canceled), cancel: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			c, err := New(Config{
				AuthorizationURL: "https://provider.example/authorize",
				TokenURL:         "https://provider.example/token",
				ClientID:         "client-id",
			}, WithTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				// Some providers answer in a form unless they are asked for JSON.
				if got := req.Header.Get("Accept"); got != "application/json" {
					t.Errorf("Accept = %q, want application/json", got)
				}

				if tc.cancel {
					cancel()
				}

				if tc.sendErr != nil {
					return nil, tc.sendErr
				}

				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(tc.body)}, nil
			})))
			if err != nil {
				t.Fatal(err)
			}

			status, body, err := c.post(ctx, c.cfg.TokenURL, map[string][]string{})
			if tc.ok {
				if err != nil || status != tc.status || len(body) == 0 {
					t.Errorf("post = %d, %d bytes, %v, want status %d with the body", status, len(body), err, tc.status)
				}

				return
			}

			if err == nil || status != 0 || body != nil {
				t.Errorf("post = %d, %d bytes, %v, want an error alone", status, len(body), err)
			}

			var large *httpclient.ResponseTooLargeError
			if errors.As(err, &large) != tc.tooLarge {
				t.Errorf("post: %v, want a ResponseTooLargeError: %t", err, tc.tooLarge)
			}
		})
	}
}

func TestParseSecondsTakesWhatADurationHolds(t *testing.T) {
	// 9223372036 seconds are the most a time.Duration holds.
	for raw, want := range map[string]int64{
		"1": 1, `"3600"`: 3600, "9223372036": 9223372036,
		"9223372037": 0, "0": 0, "-1": 0, "1.5": 0, "99999999999999999999": 0, "true": 0, `"soon"`: 0,
	} {
		if got, ok := parseSeconds([]byte(raw)); got != want || ok != (want != 0) {
			t.Errorf("parseSeconds(%s) = %d, %t, want %d", raw, got, ok, want)
		}
	}
}

// A recorder does not guess a type from the body, as a server does for a page that names none.
func TestAPageNamesItsTypeAndLength(t *testing.T) {
	w := httptest.NewRecorder()
	page(w, http.StatusOK, "text")

	if got, want := w.Result().Header.Get("Content-Type"), "text/html; charset=utf-8"; got != want {
		t.Errorf("Content-Type = %q, want %q", got, want)
	}

	want := "<!doctype html><html lang=\"en\"><meta charset=\"utf-8\"><title>Sign-in</title><p>text</p></html>\n"
	if got := w.Body.String(); got != want || w.Result().Header.Get("Content-Length") != strconv.Itoa(len(want)) {
		t.Errorf("page = %q with Content-Length %s, want %q", got, w.Result().Header.Get("Content-Length"), want)
	}
}

// slowListener accepts no connection and takes a second to close.
type slowListener struct{ closed chan struct{} }

func (l *slowListener) Accept() (net.Conn, error) {
	<-l.closed

	return nil, net.ErrClosed
}

func (l *slowListener) Close() error {
	time.Sleep(time.Second)
	close(l.closed)

	return nil
}

func (l *slowListener) Addr() net.Addr { return &net.TCPAddr{} }

// On one processor the goroutine of Serve first runs when wait blocks, so the server is closed before
// Serve has registered the listener, and Serve is left to close it.
func TestWaitEndsWithNoCodeOnceTheListenerIsClosed(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))

	errOpen := errors.New("no browser")

	for name, tc := range map[string]struct {
		openErr error
		cancel  bool
		want    error
	}{
		"open fails":                     {errOpen, false, errOpen},
		"open fails as the context ends": {errOpen, true, context.Canceled},
		"the context ends":               {nil, true, context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				listener := &slowListener{closed: make(chan struct{})}
				h := &callbackHandler{state: "state", result: make(chan callbackResult, 1)}

				code, err := h.wait(ctx, listener, time.Minute, func() error {
					if tc.cancel {
						cancel()
					}

					return tc.openErr
				})
				if code != "" || !errors.Is(err, tc.want) {
					t.Errorf("wait = %q, %v, want no code and %v", code, err, tc.want)
				}

				select {
				case <-listener.closed:
				default:
					t.Error("wait returned before the listener was closed")
				}
			})
		})
	}
}
