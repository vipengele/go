package openapi

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/commons/logging/logtest"
	"go.vipengele.org/httpserver"
)

const lateDocument = `{
	"/json":{"post":{"requestBody":{"content":{"application/json":{}}},"responses":{"204":{"description":"d"}}}},
	"/raw":{"post":{"requestBody":{"content":{"text/plain":{}}},"responses":{"204":{"description":"d"}}}}}`

// lateServer serves handler on /json, and a raw handler that reads its body on /raw, over real
// connections, which alone have deadlines.
func lateServer(
	t *testing.T, api func(*API) *API, timeouts httpserver.Timeouts, handler Handler[any, any],
) (address string, logs *logtest.Recorder) {
	t.Helper()
	raw := Operation{method: "POST", path: "/raw", endpoint: func(
		w http.ResponseWriter, r *http.Request, _ *input, _ *Declaration,
	) error {
		if _, err := io.ReadAll(r.Body); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}}
	logs = logtest.New()
	a := api(apiOf(apiDocument(lateDocument)).Handle(raw, POST("/json", handler)))
	srv, err := httpserver.New(a).Logger(logging.Wrap(logs, logging.HandlerOptions{})).Timeouts(timeouts).Build(t.Context())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	server := httptest.NewUnstartedServer(nil)
	server.Config = srv
	server.Start()
	t.Cleanup(server.Close)
	return server.Listener.Addr().String(), logs
}

// exchange sends the parts of one request, pause apart, and returns everything the server sends.
func exchange(t *testing.T, address, path, contentType string, pause time.Duration, framing string, parts ...string) string {
	t.Helper()
	var dialer net.Dialer
	conn, err := dialer.DialContext(t.Context(), "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	head := "POST " + path + " HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\nContent-Type: " +
		contentType + "\r\n" + framing + "\r\n\r\n"
	for i, part := range append([]string{head}, parts...) {
		if i > 1 {
			time.Sleep(pause)
		}
		if _, err := io.WriteString(conn, part); err != nil {
			t.Fatal(err)
		}
	}
	answer, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	return string(answer)
}

func noAnswer(context.Context, *Request[any]) (*Response[any], error) {
	return &Response[any]{Status: http.StatusNoContent}, nil
}

func asIs(a *API) *API { return a }

func TestABodyThatDoesNotArriveInTimeIsAnswered408(t *testing.T) {
	const limit = 200 * time.Millisecond
	short := func(a *API) *API { return a.BodyTimeout(limit) }
	// The Read and Write timeouts of one length end together, so the answer needs its own write deadline.
	equal := httpserver.Timeouts{Read: limit, Write: limit}
	for name, test := range map[string]struct {
		api                        func(*API) *API
		timeouts                   httpserver.Timeouts
		path, contentType, framing string
		sent                       []string
	}{
		"of a known length":            {short, httpserver.Timeouts{}, "/json", "application/json", "Content-Length: 9", []string{"{"}},
		"of no length, with nothing":   {short, httpserver.Timeouts{}, "/json", "application/json", "Transfer-Encoding: chunked", nil},
		"of no length, with a part":    {short, httpserver.Timeouts{}, "/json", "application/json", "Transfer-Encoding: chunked", []string{"1\r\n{\r\n"}},
		"read by the handler":          {short, httpserver.Timeouts{}, "/raw", "text/plain", "Content-Length: 9", []string{"a"}},
		"with a shorter Read timeout":  {asIs, equal, "/json", "application/json", "Content-Length: 9", []string{"{"}},
		"with Read and Write timeouts": {short, equal, "/json", "application/json", "Content-Length: 9", []string{"{"}},
	} {
		t.Run(name, func(t *testing.T) {
			address, logs := lateServer(t, test.api, test.timeouts, noAnswer)
			answer := exchange(t, address, test.path, test.contentType, 0, test.framing, test.sent...)
			if !strings.HasPrefix(answer, "HTTP/1.1 408 ") || !strings.Contains(answer, "application/problem+json") ||
				!strings.Contains(answer, `"code":"request_timeout"`) {
				t.Errorf("answer = %q, want a 408 request_timeout problem", answer)
			}
			// The record is written once the answer is sent.
			deadline := time.Now().Add(5 * time.Second)
			for !logged408(logs) && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if !logged408(logs) {
				t.Errorf("no access record of a 408 in %v", logs.Records())
			}
		})
	}
}

func logged408(logs *logtest.Recorder) bool {
	return slices.ContainsFunc(logs.Records(), func(record logtest.Record) bool {
		return record.Message == "http request" && fmt.Sprint(record.Attrs["status"]) == "408"
	})
}

func TestABodyTimeoutLongerThanTheReadAndWriteTimeoutsIsKept(t *testing.T) {
	address, _ := lateServer(t, func(a *API) *API { return a.BodyTimeout(5 * time.Second) },
		httpserver.Timeouts{Read: 100 * time.Millisecond, Write: 100 * time.Millisecond}, noAnswer)
	answer := exchange(t, address, "/json", "application/json", 300*time.Millisecond, "Content-Length: 2", "{", "}")
	if !strings.HasPrefix(answer, "HTTP/1.1 204 ") {
		t.Errorf("answer = %q, want a 204", answer)
	}
}

func TestTheBodyTimeoutDoesNotCancelAHandlerOnceTheBodyHasArrived(t *testing.T) {
	const limit = 100 * time.Millisecond
	for name, framing := range map[string][2]string{
		"of a known length": {"Content-Length: 2", "{}"},
		"of no length":      {"Transfer-Encoding: chunked", "2\r\n{}\r\n0\r\n\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			var canceled error
			address, _ := lateServer(t, func(a *API) *API { return a.BodyTimeout(limit) }, httpserver.Timeouts{},
				func(ctx context.Context, req *Request[any]) (*Response[any], error) {
					time.Sleep(3 * limit)
					canceled = ctx.Err()
					return noAnswer(ctx, req)
				})
			answer := exchange(t, address, "/json", "application/json", 0, framing[0], framing[1])
			if !strings.HasPrefix(answer, "HTTP/1.1 204 ") || canceled != nil {
				t.Errorf("answer = %q, context error = %v, want a 204 and none", answer, canceled)
			}
		})
	}
}

func TestTheDefaultBodyTimeout(t *testing.T) {
	for _, test := range []struct{ set, read, want time.Duration }{
		{0, 0, 30 * time.Second},
		{0, time.Minute, 30 * time.Second},
		{0, time.Second, time.Second},
		{-1, 0, 30 * time.Second},
		{time.Minute, time.Second, time.Minute},
	} {
		if got := bodyTimeout(test.set, &http.Server{ReadTimeout: test.read, ReadHeaderTimeout: time.Second}); got != test.want {
			t.Errorf("bodyTimeout(%v, Read %v) = %v, want %v", test.set, test.read, got, test.want)
		}
	}
	if got := bodyTimeout(0, nil); got != DefaultBodyTimeout {
		t.Errorf("bodyTimeout(0, no server) = %v, want %v", got, DefaultBodyTimeout)
	}
}

// HTTP/2 resets the stream when its write deadline passes, so the answer needs that deadline moved before
// the read one passes.
func TestALateBodyIsAnswered408OverHTTP2(t *testing.T) {
	const limit = 200 * time.Millisecond
	srv, err := httpserver.New(apiOf(apiDocument(lateDocument)).Handle(
		POST("/json", noAnswer), Raw("POST", "/raw", http.NotFoundHandler()),
	)).Timeouts(httpserver.Timeouts{Read: limit, Write: limit}).Build(t.Context())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	server := httptest.NewUnstartedServer(nil)
	server.Config = srv
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	body, sending := io.Pipe()
	defer func() { _ = sending.Close() }()
	go func() { _, _ = io.WriteString(sending, "{") }()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/json", body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.ContentLength = 9
	request.Host = "localhost"
	answer, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = answer.Body.Close() }()
	if answer.ProtoMajor != 2 || answer.StatusCode != http.StatusRequestTimeout {
		t.Errorf("answer = %s %d, want HTTP/2 408", answer.Proto, answer.StatusCode)
	}
}

// deadlines is a writer that records how far off each write deadline it is given is.
type deadlines struct {
	http.ResponseWriter
	writes []time.Duration
}

func (*deadlines) SetReadDeadline(time.Time) error { return nil }
func (d *deadlines) SetWriteDeadline(at time.Time) error {
	d.writes = append(d.writes, time.Until(at).Round(time.Minute))
	return nil
}

func TestTheWriteTimeoutCountsAnewFromTheEndOfTheBody(t *testing.T) {
	for name, test := range map[string]struct {
		write time.Duration
		want  []time.Duration
	}{
		"with a Write timeout": {time.Hour, []time.Duration{3 * time.Hour, time.Hour}},
		"without one":          {0, nil},
	} {
		t.Run(name, func(t *testing.T) {
			w := &deadlines{}
			ctx := context.WithValue(t.Context(), http.ServerContextKey, &http.Server{WriteTimeout: test.write, ReadHeaderTimeout: time.Second})
			r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
			body := timedBody(w, r, io.NopCloser(strings.NewReader("{}")), 2*time.Hour)
			if _, err := io.ReadAll(body); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(w.writes, test.want) {
				t.Errorf("write deadlines = %v from now, want %v", w.writes, test.want)
			}
		})
	}
}
